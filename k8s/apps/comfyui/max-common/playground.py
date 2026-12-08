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

One thread drains the queue; the page polls /queue. Every model's images
go to one folder, PLAYGROUND_OUT (default ~/disks/1TB-2024/ai/output/
playground, outside the repo), each with a JSON beside it that holds its
settings and which model made it. A job that fails leaves that JSON too,
with `error` and no image: the gallery shows it as failed and the page can
queue it again as it was (/generate with `retry`: the failed entry goes to
the trash once the new job has an image, or a failure of its own).
PLAYGROUND_READ are further folders the
gallery shows, ":"-separated and searched recursively: by default the tomb
in OUT/vault, which is only readable while unsealed (`vault/vault unseal`);
a sealed one is skipped. Local and unauthenticated: binds 127.0.0.1 only.
"""
import base64
import hashlib
import io
import itertools
import json
import os
import random
import re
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

PORT = int(os.environ.get("PORT", 8190))
HERE = Path(__file__).resolve().parent
HISTORY = 50  # finished jobs kept in /queue
ERROR = 2000  # characters kept of a failed job's error (MAX's out-of-memory message is ~1100; the page shortens)
IDLE = float(os.environ.get("PLAYGROUND_IDLE", 300))  # seconds a model stays on the card after the last job
MODELS = models.all_models()
OUT = Path(os.environ.get("PLAYGROUND_OUT", models.AI / "output/playground"))
OUT.mkdir(parents=True, exist_ok=True)
G = gallery.Gallery(OUT, [Path(p) for p in os.environ.get("PLAYGROUND_READ", str(OUT / "vault/mnt")).split(":") if p])
# What "model" in an image's JSON may still say: the three separate
# playgrounds' JSON, which images in the tomb keep. Krea 2's and
# Qwen-Image 2.1's had no such field (the folder said it, and the tomb was
# Krea 2's); H3's described its checkpoint.
LEGACY = {None: "krea2", "minimax-h3-image pdmd2 nvfp4": "h3"}
FINISHED = ("done", "error", "cancelled")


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


INPUTS = "inputs"  # under OUT: the reference images of edits, named by content


def source(image: str) -> tuple[str, tuple[int, int]]:
    """A job's reference image -> (its name under OUT, its size). `image` is
    an upload (a data: URL), a gallery image's token, or a name this
    returned before (a reused job). Stored by content, so a job keeps its
    source when the gallery image it came from is deleted."""
    from PIL import Image

    if re.fullmatch(INPUTS + r"/[0-9a-f]{16}\.png", str(image)):
        path = OUT / image
        if not path.exists():
            raise ValueError("the source image is gone")
    else:
        if str(image).startswith("data:"):
            data = base64.b64decode(image.partition(",")[2])
        else:
            f = G.path(str(image))
            if f is None or not f.exists():
                raise ValueError("no such image to edit")
            data = f.read_bytes()
        try:
            picture = Image.open(io.BytesIO(data)).convert("RGB")
        except Exception as e:
            raise ValueError(f"not an image: {e}") from e
        path = OUT / INPUTS / (hashlib.sha256(data).hexdigest()[:16] + ".png")
        if not path.exists():
            path.parent.mkdir(exist_ok=True)
            picture.save(path)
    with Image.open(path) as picture:
        return f"{INPUTS}/{path.name}", picture.size


def save(name: str, p: dict, more: dict) -> dict:
    """The JSON beside the image `name`: the job's settings and `more`."""
    meta = dict(file=name, model=p["model"],
                **{k: p[k] for k in ("prompt", "seed", "steps", "width", "height", "loras", "tags")},
                **({"image": p["image"]} if p.get("image") else {}),
                lora_notes=[]) | more
    (OUT / (name + ".json")).write_text(json.dumps(meta))
    return meta


def failed(job: dict, name: str, error: str) -> dict:
    """What a failed job leaves: the JSON its image would have had, with
    `error`, and no image. The gallery lists it, so the prompt is not lost
    and the job can be queued again."""
    try:
        (OUT / name).unlink(missing_ok=True)  # what a dying process had written of it
        return dict(error=error, meta=save(name, job["params"], dict(error=error)))
    except OSError as e:  # the disk: the job is still reported
        print(f"  no JSON for failed job #{job['id']}: {e}", flush=True)
        return dict(error=error)


def superseded(job: dict) -> None:
    """A job queued again from a failed one replaces it: the failed entry
    goes to the trash once this job has left an entry of its own."""
    old = job.get("retry")
    try:
        if old and G.failed(old):
            G.delete(old)
    except OSError as e:
        print(f"  failed entry {old} stays: {e}", flush=True)


def generate(job: dict, name: str) -> dict:
    """Runs on the queue thread: the job goes to the resident GPU process,
    which is started, or replaced, when it is not one that runs this job.
    The image is OUT/name."""
    global resident
    p = job["params"]
    model = MODELS[p["model"]]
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
        result = gpu.run(job, OUT / name)
    except (Cancelled, JobFailed):
        if not gpu.alive():
            release()
        raise
    except Exception:
        release()
        raise
    return save(name, p, dict(checkpoint=model.checkpoint(gpu.spec)) | result)


def listed(meta: dict) -> dict:
    """A gallery entry as the page gets it: `model` is one of MODELS, or
    None for an image whose JSON does not say (it has none, or only tags)."""
    model = None if meta.get("nometa") else LEGACY.get(meta.get("model"), meta.get("model"))
    if model in MODELS:
        meta = MODELS[model].relabel(dict(meta, model=model))
    return dict(meta, model=meta["model"] if meta.get("model") in MODELS else None)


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
        name = f"{int(time.time() * 1000)}_{job['params']['seed']}.png"
        try:
            meta = generate(job, name)
            status, extra = "done", {"meta": meta}
            print(f"[{meta['times']}] #{job['id']} {meta['model']} seed {meta['seed']} "
                  f"{meta['width']}x{meta['height']} {meta['prompt'][:60]!r}", flush=True)
        except Cancelled:
            status, extra = "cancelled", {}
        except JobFailed as e:
            status, extra = "error", failed(job, name, str(e)[:ERROR])
        except Exception as e:
            traceback.print_exc()
            status, extra = "error", failed(job, name, f"{type(e).__name__}: {str(e)[:ERROR]}")
        if extra.get("meta"):
            superseded(job)
        with cv:
            job.update(status=status, finished=time.time(), phase=None, step=None, **extra)
            finished = [i for i, j in jobs.items() if j["status"] in FINISHED]
            for i in finished[:-HISTORY]:
                del jobs[i]
            idle_since = time.monotonic()


def public(job: dict) -> dict:
    return {k: v for k, v in job.items() if k != "cancel"}


def gpu_status() -> dict | None:
    """Called with cv held: which model holds the card, and for how long
    still when no job is running."""
    if resident is None:
        return None
    busy = any(j["status"] == "running" for j in jobs.values())
    return dict(model=resident.model.id, variant=resident.model.variant(resident.spec),
                release=None if busy else max(0, round(IDLE - (time.monotonic() - idle_since))))


def enqueue(params: dict, count: int, retry: str | None = None) -> list[int]:
    """`retry`: the failed entry (its file name) these jobs replace."""
    new = []
    with cv:
        for i in range(count):
            seed = random.randrange(2**31) if params["seed"] < 0 else params["seed"] + i
            jid = next(ids)
            jobs[jid] = dict(id=jid, status="queued", created=time.time(), params={**params, "seed": seed},
                             **({"retry": retry} if retry else {}))
            new.append(jid)
        cv.notify()
    return new


def cancel(jid: int | None) -> int:
    """One job, or every queued and running one (jid None)."""
    n = 0
    with cv:
        for j in jobs.values():
            if (jid is None or j["id"] == jid) and j["status"] in ("queued", "running"):
                if j["status"] == "queued":
                    j.update(status="cancelled", finished=time.time())
                else:
                    j["cancel"] = True
                    if resident is not None:
                        resident.cancel(j["id"])
                n += 1
    return n


# ---- HTTP --------------------------------------------------------------------

class Handler(BaseHTTPRequestHandler):
    def _send(self, code, body, ctype="application/json", store=False):
        """`store`: the browser may keep it. Not by default: a prompt, a tag
        or an image out of the tomb must not land in a cache on disk."""
        if isinstance(body, (dict, list)):
            body = json.dumps(body)
        if isinstance(body, str):
            body = body.encode()
        try:
            self.send_response(code)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
            if not store:
                self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            pass  # the browser gave up on it (page reload, image scrolled away)

    def _json(self) -> dict:
        n = int(self.headers.get("Content-Length") or 0)
        return json.loads(self.rfile.read(n)) if n else {}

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
            if path == "/models":
                return self._send(200, [m.describe() for m in MODELS.values()])
            if path == "/list":
                return self._send(200, [listed(meta) for meta in G.list()])
            if path == "/loras":
                return self._send(200, self._model(query.get("model")).loras())
            if path == "/queue":
                with cv:
                    return self._send(200, dict(jobs=[public(j) for j in jobs.values()], gpu=gpu_status()))
            if path.startswith("/in/") and re.fullmatch(r"[0-9a-f]{16}\.png", path[4:]):  # an edit's source
                try:
                    return self._send(200, (OUT / INPUTS / path[4:]).read_bytes(), "image/png", store=True)
                except OSError:
                    pass
            if path.startswith("/out/"):
                try:
                    token = urllib.parse.unquote(path[5:])
                    f = G.path(token)
                    if f is not None:  # OUT's own images may be cached; a read folder's ("@...") not
                        return self._send(200, f.read_bytes(), "image/png", store=not token.startswith("@"))
                except OSError:  # sealed meanwhile
                    pass
            self._send(404, {"error": "not found"})
        except ValueError as e:
            self._send(400, {"error": str(e)})

    def do_POST(self):
        global release_asked
        try:
            req = self._json()
            if self.path == "/generate":
                model = self._model(req.get("model"))
                params = model.parse(req)
                if req.get("image"):
                    if not model.edits:
                        raise ValueError(f"{model.label} here takes no image")
                    params = model.edit(params, *source(req["image"]))
                retry = req.get("retry") if isinstance(req.get("retry"), str) else None
                return self._send(200, {"jobs": enqueue(params, max(1, min(64, int(req.get("count", 1)))), retry)})
            if self.path == "/cancel":
                return self._send(200, {"cancelled": cancel(req.get("id"))})
            if self.path == "/delete":
                return self._send(200, {"deleted": G.delete(str(req.get("file", "")))})
            if self.path == "/tags":
                return self._send(200, {"tags": G.set_tags(str(req.get("file", "")), req.get("tags", []))})
            if self.path == "/clear":  # drop finished jobs from the list
                with cv:
                    for i in [i for i, j in jobs.items() if j["status"] in FINISHED]:
                        del jobs[i]
                return self._send(200, {})
            if self.path == "/release":  # give the card back now rather than after IDLE; waits for a running job
                with cv:
                    release_asked = resident is not None
                    cv.notify()
                return self._send(200, {})
            self._send(404, {"error": "not found"})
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
print(f"ready on http://127.0.0.1:{PORT}, images in {OUT}, also shown: {':'.join(map(str, G.read))}", flush=True)
try:
    worker()
except KeyboardInterrupt:
    pass
finally:
    release()
