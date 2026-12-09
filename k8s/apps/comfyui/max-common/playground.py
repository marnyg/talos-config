#!/usr/bin/env python3
"""The MAX playground: Krea 2, Qwen-Image 2.1 and MiniMax H3 Image behind
one local page, one generation queue and one gallery.

    ./run.sh playground.py        # http://127.0.0.1:8190 (PORT=... to change)

The server itself never touches the GPU. MAX takes the whole card, so one
model is on it at a time: a job runs in that model's GPU process
(../max-*/*_worker.py, models.py says which and with what spec; worker.py
is the protocol), which stays resident so that the next job costs its
sampling and decode, not a load. The process is replaced when a job needs
another one (another model, or what models.py lists per model) and stopped
after PLAYGROUND_IDLE seconds without work (default 300), which gives the
card back to other GPU users. Since a replacement is a model load (tens of
seconds), queued jobs the resident process can run go first, then the
oldest. A process that fails takes its job with it and the next job starts
a fresh one.

One thread drains the queue; the page polls /queue.

Users, and what the server keeps of them. A user is a key: the browser
has a wallet (MetaMask) sign one fixed message and derives an X25519 key
from the signature (seal.js). The server gets the public half at /login
and answers with a session token sealed to it (sealed.py), so a session is
proof of the private half; every request but the page, /models and /login
carries the token. Whatever a job leaves is sealed to its user's key
before it is written, under PLAYGROUND_OUT/users/<uid>/ (gallery.py;
PLAYGROUND_OUT defaults to ~/disks/1TB-2024/ai/output/playground, outside
the repo): the image, the JSON with its settings and which model made it,
and an edit's reference image. Only that user's browser opens them, so
the gallery, the tags and "edit this image" are the page's work. A job
that fails leaves that JSON too, with `error` and no image: the gallery
shows it as failed and the page can queue it again as it was (/generate
with `retry`: the failed entry goes to the trash once the new job has an
image, or a failure of its own).

What sealing does not cover: the server makes the images, so it has every
prompt, reference image and result in the clear while a job waits and
runs. That is in memory, and, for the files a GPU process reads and
writes (its PNG, an edit's reference), in PLAYGROUND_TMP (default: a fresh
directory in /dev/shm, removed on exit), never under PLAYGROUND_OUT. A job
that has ended is kept as its sealed JSON only. A user sees their own
jobs, and anyone else's waiting or running one as a place in the queue.
Binds 127.0.0.1 only: who may reach it, and use the card, is for whatever
is put in front of it.
"""
import base64
import hashlib
import io
import itertools
import json
import os
import random
import secrets
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import traceback
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import gallery
import models
import sealed

PORT = int(os.environ.get("PORT", 8190))
HERE = Path(__file__).resolve().parent
HISTORY = 50  # finished jobs kept in /queue
ERROR = 2000  # characters kept of a failed job's error (MAX's out-of-memory message is ~1100; the page shortens)
IDLE = float(os.environ.get("PLAYGROUND_IDLE", 300))  # seconds a model stays on the card after the last job
MODELS = models.all_models()
OUT = Path(os.environ.get("PLAYGROUND_OUT", models.AI / "output/playground"))
OUT.mkdir(parents=True, exist_ok=True)
G = gallery.Gallery(OUT)
# The only place a prompt's image or an edit's reference is a file in the clear: memory, and gone with the server.
TMP = Path(tempfile.mkdtemp(prefix="playground-", dir=os.environ.get("PLAYGROUND_TMP")
                            or ("/dev/shm" if os.path.isdir("/dev/shm") else None)))
FINISHED = ("done", "error", "cancelled")
MAX_BODY = 64 << 20  # bytes of a request: an edit's reference image comes as a data: URL
SESSION = 12 * 3600  # seconds a session lasts after its last request
MAX_SESSIONS = 4096


class Unauthorized(Exception):
    pass


class User:
    """A key, and what is derived from it: the folder name, the place of
    the user's files in TMP."""

    def __init__(self, pub: bytes) -> None:
        self.pub, self.id = pub, sealed.uid(pub)
        self.tmp = TMP / self.id

    def seal(self, data: bytes | dict) -> bytes:
        return sealed.seal(self.pub, json.dumps(data).encode() if isinstance(data, dict) else data)


sessions: dict[str, list] = {}  # sha256 of a token -> [user, time of the last request]; insertion-ordered
sessions_lock = threading.Lock()


def login(key) -> bytes:
    """A new session for the key `key` (hex): its token, sealed to the key.
    Who cannot open that has no session, so naming someone else's key gets
    nothing."""
    try:
        user = User(bytes.fromhex(str(key)))
        token = secrets.token_hex(32)
        blob = user.seal(token.encode())
    except Exception as e:  # not hex, not 32 bytes, not a point
        raise ValueError("not a key") from e
    now = time.time()
    with sessions_lock:
        for t in [t for t, (_, used) in sessions.items() if now - used > SESSION]:
            del sessions[t]
        while len(sessions) >= MAX_SESSIONS:  # the oldest logins: mostly ones never opened
            del sessions[next(iter(sessions))]
        sessions[hashlib.sha256(token.encode()).hexdigest()] = [user, now]
    return blob


def session(authorization: str | None) -> User:
    scheme, _, token = (authorization or "").partition(" ")
    now = time.time()
    with sessions_lock:
        entry = sessions.get(hashlib.sha256(token.encode()).hexdigest()) if scheme == "Bearer" else None
        if entry is None or now - entry[1] > SESSION:
            raise Unauthorized()
        entry[1] = now
        return entry[0]


class Cancelled(Exception):
    pass


class JobFailed(Exception):
    """The worker turned the job down and is still there."""


class Process:
    """A model's GPU process, resident with one spec."""

    def __init__(self, model: models.Model, spec: dict) -> None:
        self.model, self.spec, self.ready = model, spec, False
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as f:
            json.dump(spec, f)
            self.spec_file = f.name
        self.errors = tempfile.NamedTemporaryFile("w+", suffix=".log", delete=False)
        self.lock = threading.Lock()  # stdin: the queue thread sends jobs, an HTTP thread cancels
        self.proc = subprocess.Popen([sys.executable, str(model.worker), self.spec_file], cwd=model.worker.parent,
                                     stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=self.errors, text=True,
                                     bufsize=1)
        print(f"  GPU process {self.proc.pid}: {model.worker.name}", flush=True)

    def send(self, msg: dict) -> None:
        with self.lock:
            try:
                self.proc.stdin.write(json.dumps(msg) + "\n")
                self.proc.stdin.flush()
            except (BrokenPipeError, ValueError):
                pass  # it died or was stopped; run() reports that

    def cancel(self, jid: int) -> None:
        """At the job's next progress report once the models are loaded; a
        load or compile is not interruptible, so then the process goes."""
        if self.ready:
            self.send({"cancel": jid})
        else:
            self.proc.kill()

    def run(self, job: dict, png: Path) -> dict:
        """One job; returns what the worker reports for the image's JSON.
        Raises RuntimeError when the process is gone."""
        if not self.ready:
            job["phase"] = "loading the model"
        self.send(dict(job["params"], id=job["id"], png=str(png)))
        for line in self.proc.stdout:
            word, _, rest = line.rstrip("\n").partition(" ")
            if word in ("PROGRESS", "DONE", "CANCELLED", "FAILED"):
                jid, _, rest = rest.partition(" ")
                if jid != str(job["id"]):
                    continue  # an earlier job's
            if word == "READY":
                self.ready = True
            elif word == "LOADING" and not self.ready:
                job["phase"] = rest
            elif word == "PROGRESS":
                stage, _, step = rest.partition("|")
                job["phase"], job["step"] = stage, int(step) if step else None
            elif word == "DONE":
                return json.loads(rest)
            elif word == "CANCELLED":
                raise Cancelled()
            elif word == "FAILED":
                raise JobFailed(json.loads(rest))
            else:
                print("  " + line.rstrip("\n"), flush=True)
        self.proc.wait()
        if job.get("cancel"):
            raise Cancelled()
        self.errors.seek(0)
        text = self.errors.read()
        sys.stderr.write(text[-4000:])
        cut = text.rfind("Error")
        oom = "out of GPU memory: " if "cannot satisfy allocation" in text or "OUT_OF_MEMORY" in text else ""
        raise RuntimeError(oom + (text[cut:] if cut >= 0 else text[-300:]).strip()[:ERROR] or f"exit {self.proc.returncode}")

    def alive(self) -> bool:
        return self.proc.poll() is None

    def stop(self) -> None:
        """Closing stdin ends it; the card is free when this returns."""
        with self.lock:
            try:
                self.proc.stdin.close()
            except OSError:
                pass
        try:
            self.proc.wait(timeout=20)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait()
        self.errors.close()
        for path in (self.spec_file, self.errors.name):
            try:
                os.unlink(path)
            except OSError:
                pass


resident: Process | None = None


def release() -> None:
    global resident
    with cv:
        gone, resident = resident, None
    if gone is not None:
        gone.stop()


def serves(process: Process | None, params: dict) -> bool:
    model = MODELS[params["model"]]
    return process is not None and process.model is model and process.alive() and model.serves(process.spec, params)


INPUTS = "inputs"  # in a user's folder, and in a user's TMP: the reference images of edits, named by content
sources = threading.Lock()  # a reference image arriving for a job, or leaving TMP after the last one of it


def source(image: str, user: User) -> tuple[str, tuple[int, int]]:
    """A job's reference image -> (its name in the user's folder, its size).
    `image` is a data: URL: an upload, or what the page opened of the
    user's gallery (an image, a stored reference). It is kept sealed by
    content, so a job keeps its source when the gallery image it came from
    is deleted, and in the clear in TMP for the GPU process, until the
    last job of it has ended (`forget`). Called with `sources` held, until
    the job is queued."""
    from PIL import Image

    if not str(image).startswith("data:"):
        raise ValueError("an image comes with the request, as a data: URL")
    try:
        picture = Image.open(io.BytesIO(base64.b64decode(image.partition(",")[2]))).convert("RGB")
    except Exception as e:
        raise ValueError(f"not an image: {e}") from e
    png = io.BytesIO()
    picture.save(png, "PNG")
    # by the pixels (the page sends a stored reference back as this PNG), and by the key: the name alone
    # does not tell who reads the disk which picture it is
    name = hashlib.sha256(user.pub + png.getvalue()).hexdigest()[:16] + ".png"
    plain = user.tmp / INPUTS / name
    plain.parent.mkdir(parents=True, exist_ok=True)
    plain.write_bytes(png.getvalue())
    if G.input(user.id, name) is None:
        G.put_input(user.id, name, user.seal(png.getvalue()))
    return f"{INPUTS}/{name}", picture.size


def forget(user: User, image: str | None) -> None:
    """A job of `image` has ended: the reference leaves TMP unless another
    job of the user's is still to use it."""
    if not image:
        return
    with sources, cv:
        if not any(j["status"] not in FINISHED and j["user"].id == user.id and j["params"].get("image") == image
                   for j in jobs.values()):
            (user.tmp / image).unlink(missing_ok=True)


def save(job: dict, name: str, more: dict, png: bytes | None = None) -> dict:
    """What a job leaves in its user's folder, sealed: the JSON of the image
    `name` (the job's settings and `more`, as the model has the page see
    them) and the image, if there is one. Returns the JSON's content."""
    p, user = job["params"], job["user"]
    meta = MODELS[p["model"]].relabel(
        dict(file=name, model=p["model"],
             **{k: p[k] for k in ("prompt", "seed", "steps", "width", "height", "loras", "tags")},
             **({"image": p["image"]} if p.get("image") else {}),
             lora_notes=[]) | more)
    G.put(user.id, name, user.seal(meta), None if png is None else user.seal(png))
    return meta


def superseded(job: dict) -> None:
    """A job queued again from a failed one replaces it: the failed entry
    goes to the trash once this job has left an entry of its own."""
    old, uid = job.get("retry"), job["user"].id
    try:
        if old and G.failed(uid, old):
            G.delete(uid, old)
    except OSError as e:
        print(f"  failed entry {old} stays: {e}", flush=True)


def generate(job: dict, name: str) -> dict:
    """Runs on the queue thread: the job goes to the resident GPU process,
    which is started, or replaced, when it is not one that runs this job.
    The process writes the image into the user's TMP; it is sealed from
    there."""
    global resident
    p = job["params"]
    model = MODELS[p["model"]]
    plain = job["user"].tmp / name
    plain.parent.mkdir(parents=True, exist_ok=True)
    if resident is not None and not serves(resident, p):
        job["phase"] = "freeing the GPU"
        release()
    with cv:
        if job.get("cancel"):
            raise Cancelled()
        if resident is None:
            resident = Process(model, model.spec(p))
        gpu = resident
    try:
        try:
            result = gpu.run(job, plain)
        except (Cancelled, JobFailed):
            if not gpu.alive():
                release()
            raise
        except Exception:
            release()
            raise
        return save(job, name, dict(checkpoint=model.checkpoint(gpu.spec)) | result, plain.read_bytes())
    finally:
        plain.unlink(missing_ok=True)  # also what a dying process had written of it


# ---- queue -------------------------------------------------------------------

jobs: dict[int, dict] = {}  # insertion-ordered
ids = itertools.count(1)
cv = threading.Condition()
idle_since = time.monotonic()
release_asked = False


def next_job() -> dict | None:
    """Called with cv held. A job the resident process runs as it is, before
    one that costs a model load; the oldest of either."""
    queued = [j for j in jobs.values() if j["status"] == "queued"]
    return next((j for j in queued if serves(resident, j["params"])), queued[0] if queued else None)


def worker():
    global idle_since, release_asked
    while True:
        with cv:
            while not (job := next_job()):
                left = None if resident is None else IDLE - (time.monotonic() - idle_since)
                if left is not None and (left <= 0 or release_asked):
                    break
                cv.wait(left)
            release_asked = False
            if job is not None:
                job["status"], job["started"] = "running", time.time()
        if job is None:
            release()
            print("  GPU released", flush=True)
            continue
        p, user = job["params"], job["user"]
        name = file = f"{int(time.time() * 1000)}_{p['seed']}.png"
        try:
            record = generate(job, name)
            status = "done"
            print(f"[{record['times']}] #{job['id']} user {user.id[:8]} {record['model']} seed {record['seed']} "
                  f"{record['width']}x{record['height']}", flush=True)
        except Cancelled:
            status, record, file = "cancelled", p, None
        except Exception as e:
            status = "error"
            if isinstance(e, JobFailed):
                error = str(e)[:ERROR]
            else:
                traceback.print_exc()
                error = f"{type(e).__name__}: {str(e)[:ERROR]}"
            # What a failed job leaves: the JSON its image would have had, with `error`, and no image.
            # The gallery lists it, so the prompt is not lost and the job can be queued again.
            try:
                record = save(job, name, dict(error=error))
            except OSError as disk:  # the job is still reported
                print(f"  no JSON for failed job #{job['id']}: {disk}", flush=True)
                record, file = p | dict(error=error), None
        if file:
            superseded(job)
        with cv:
            finish(job, status, record, file)
            finished = [i for i, j in jobs.items() if j["status"] in FINISHED]
            for i in finished[:-HISTORY]:
                del jobs[i]
            idle_since = time.monotonic()
        forget(user, p.get("image"))


def finish(job: dict, status: str, left: dict, file: str | None = None) -> None:
    """Called with cv held. A job that has ended keeps nothing in the
    clear: `left` (its image's JSON, which is `file` in the gallery; else
    its settings) stays sealed to its user, for the page's queue."""
    del job["params"]
    job.update(status=status, finished=time.time(), phase=None, step=None, file=file,
               sealed=base64.b64encode(job["user"].seal(left)).decode())


def public(job: dict, user: User) -> dict:
    """A job as `user` gets it: their own (`mine`; once it has ended, what
    it left, sealed), someone else's as a place in the queue."""
    if job["user"].id != user.id:
        return dict(id=job["id"], status=job["status"], model=job["params"]["model"])
    return {k: v for k, v in job.items() if k not in ("cancel", "user")} | dict(mine=True)


def gpu_status() -> dict | None:
    """Called with cv held: which model holds the card, and for how long
    still when no job is running."""
    if resident is None:
        return None
    busy = any(j["status"] == "running" for j in jobs.values())
    return dict(model=resident.model.id, variant=resident.model.variant(resident.spec),
                release=None if busy else max(0, round(IDLE - (time.monotonic() - idle_since))))


def enqueue(params: dict, count: int, user: User, retry: str | None = None) -> list[int]:
    """`retry`: the failed entry (its file name) these jobs replace."""
    new = []
    with cv:
        for i in range(count):
            seed = random.randrange(2**31) if params["seed"] < 0 else params["seed"] + i
            jid = next(ids)
            jobs[jid] = dict(id=jid, status="queued", created=time.time(), params={**params, "seed": seed},
                             user=user, **({"retry": retry} if retry else {}))
            new.append(jid)
        cv.notify()
    return new


def cancel(jid: int | None, user: User) -> int:
    """One job of the user's, or every queued and running one (jid None)."""
    n, images = 0, []
    with cv:
        for j in jobs.values():
            if (jid is None or j["id"] == jid) and j["user"].id == user.id and j["status"] in ("queued", "running"):
                if j["status"] == "queued":
                    images.append(j["params"].get("image"))
                    finish(j, "cancelled", j["params"])
                else:
                    j["cancel"] = True
                    if resident is not None:
                        resident.cancel(j["id"])
                n += 1
    for image in images:
        forget(user, image)
    return n


# ---- HTTP --------------------------------------------------------------------

class Handler(BaseHTTPRequestHandler):
    def _send(self, code, body, ctype="application/json", store=False):
        """`store`: the browser may keep it (a sealed image, which a name
        always means the same of). Nothing else: the queue has other
        people's job counts in it, and a listing is new each time."""
        if isinstance(body, (dict, list)):
            body = json.dumps(body)
        if isinstance(body, str):
            body = body.encode()
        try:
            self.send_response(code)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "private, max-age=604800, immutable" if store else "no-store")
            self.end_headers()
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            pass  # the browser gave up on it (page reload, image scrolled away)

    def _json(self) -> dict:
        n = int(self.headers.get("Content-Length") or 0)
        if n > MAX_BODY:
            raise ValueError(f"a request of {n >> 20} MiB: {MAX_BODY >> 20} at most")
        return json.loads(self.rfile.read(n)) if n else {}

    def _user(self) -> User:
        return session(self.headers.get("Authorization"))

    def _model(self, mid) -> models.Model:
        if mid not in MODELS:
            raise ValueError(f"no such model: {mid!r}")
        return MODELS[mid]

    def do_GET(self):
        try:
            path, _, query = self.path.partition("?")
            query = dict(urllib.parse.parse_qsl(query))
            if path == "/":
                return self._send(200, (HERE / "playground.html").read_text(), "text/html; charset=utf-8")
            if path in ("/seal.js", "/seal-soft.js"):
                return self._send(200, (HERE / path[1:]).read_text(), "text/javascript; charset=utf-8")
            if path == "/models":
                return self._send(200, [m.describe() for m in MODELS.values()])
            user = self._user()
            if path == "/list":
                return self._send(200, [dict(e, sealed=base64.b64encode(e["sealed"]).decode()) for e in G.list(user.id)])
            if path == "/loras":
                return self._send(200, self._model(query.get("model")).loras())
            if path == "/queue":
                with cv:
                    return self._send(200, dict(gpu=gpu_status(), jobs=[
                        public(j, user) for j in jobs.values()
                        if j["user"].id == user.id or j["status"] not in FINISHED]))
            # sealed, for the page to open: an image, an edit's source
            blob = (G.image(user.id, path[5:]) if path.startswith("/out/")
                    else G.input(user.id, path[4:]) if path.startswith("/in/") else None)
            if blob is not None:
                return self._send(200, blob, "application/octet-stream", store=True)
            self._send(404, {"error": "not found"})
        except Unauthorized:
            self._send(401, {"error": "no session"})
        except ValueError as e:
            self._send(400, {"error": str(e)})

    def do_POST(self):
        global release_asked
        try:
            req = self._json()
            if self.path == "/login":
                return self._send(200, {"sealed": base64.b64encode(login(req.get("key"))).decode()})
            user = self._user()
            if self.path == "/generate":
                model = self._model(req.get("model"))
                params = model.parse(req)
                retry = req.get("retry") if gallery.NAME.fullmatch(str(req.get("retry"))) else None
                with sources:
                    if req.get("image"):
                        if not model.edits:
                            raise ValueError(f"{model.label} here takes no image")
                        params = model.edit(params, *source(req["image"], user))
                    return self._send(200, {"jobs": enqueue(params, max(1, min(64, int(req.get("count", 1)))),
                                                            user, retry)})
            if self.path == "/cancel":
                return self._send(200, {"cancelled": cancel(req.get("id"), user)})
            if self.path == "/delete":
                return self._send(200, {"deleted": G.delete(user.id, str(req.get("file", "")))})
            if self.path == "/meta":  # an entry's settings, sealed again by the page: its tags changed
                G.set_meta(user.id, str(req.get("file", "")), base64.b64decode(str(req.get("sealed", ""))))
                return self._send(200, {})
            if self.path == "/clear":  # drop the user's finished jobs from the list
                with cv:
                    for i in [i for i, j in jobs.items() if j["status"] in FINISHED and j["user"].id == user.id]:
                        del jobs[i]
                return self._send(200, {})
            if self.path == "/release":  # give the card back now rather than after IDLE; waits for a running job
                with cv:
                    release_asked = resident is not None
                    cv.notify()
                return self._send(200, {})
            self._send(404, {"error": "not found"})
        except Unauthorized:
            self._send(401, {"error": "no session"})
        except ValueError as e:
            self._send(400, {"error": str(e)})
        except Exception as e:
            traceback.print_exc()
            self._send(500, {"error": f"{type(e).__name__}: {str(e)[:300]}"})

    def log_message(self, *a):
        pass


# The queue owns the main thread; HTTP is served from a background thread.
def interrupt(*_):
    raise KeyboardInterrupt


# A plain `kill` ends it as Ctrl+C does: the GPU process stopped, its files removed.
signal.signal(signal.SIGTERM, interrupt)
server = ThreadingHTTPServer(("127.0.0.1", PORT), Handler)
threading.Thread(target=server.serve_forever, daemon=True).start()
print(f"ready on http://127.0.0.1:{PORT}, sealed images in {G.root}, in the clear only {TMP}", flush=True)
try:
    worker()
except KeyboardInterrupt:
    pass
finally:
    release()
    shutil.rmtree(TMP, ignore_errors=True)
