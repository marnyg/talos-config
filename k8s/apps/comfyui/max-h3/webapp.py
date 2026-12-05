#!/usr/bin/env python3
"""MiniMax H3 Image on MAX: a small local playground with a generation queue.

    ./run.sh webapp.py            # http://127.0.0.1:8191 (PORT=... to change)

The server itself never touches the GPU. Jobs run in a GPU process
(h3_worker.py) that stays resident for one image size: the DiT, the VAE
decoder and, once a new prompt needs it, the streamed text tower. A re-roll
then costs its sampling and decode (~1.3 s at 1024x1536, ~2.5 s at 2048^2)
instead of a model load; conditionings are cached on disk. The process is
replaced when a job asks for another size (a second size's DiT in the same
process fragments the pool) and stopped after H3_WEB_IDLE seconds without
work (default 300), which gives the card back to other GPU users.
H3_WEB_POOL is the share of the free GPU memory MAX takes as its pool
(default 95: 13.5 GiB beside the desktop, where MAX's own default is 12.75). The first
job at a new size compiles the DiT for it (minutes cold, cached after). One
worker thread drains the queue; the page polls /queue. Images and their JSON
go to H3_WEB_OUT (default ~/disks/1TB-2024/ai/output/h3-max), outside the
repo. Local and unauthenticated: binds 127.0.0.1 only.
"""
import itertools
import json
import os
import random
import subprocess
import sys
import tempfile
import threading
import time
import traceback
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "max-common"))
import gallery  # noqa: E402  listing, delete and tags, shared by the playgrounds

PORT = int(os.environ.get("PORT", 8191))
HERE = Path(__file__).resolve().parent
AI = Path.home() / "disks/1TB-2024/ai"
M = AI / "models"
OUT = Path(os.environ.get("H3_WEB_OUT", AI / "output/h3-max"))
OUT.mkdir(parents=True, exist_ok=True)
READ = [Path(p) for p in os.environ.get("H3_WEB_READ", "").split(":") if p]
G = gallery.Gallery(OUT, READ)
HISTORY = 50             # finished jobs kept in /queue
COND = AI / "cache/h3-cond"  # prompt conditionings (.npy, ~0.5 MB each), shared by all jobs
NIBBLES = AI / "cache/max-nvfp4"  # the DiT checkpoint in MAX's nibble order (12.5 GB, written once)
SHIFT = 12.0             # MiniMaxH3SigmaShift: the 2-step pDMD recipe (talos-config-e6rx.10)
MAX_STEPS = 4            # the LoRA card's 2-4 step range
IDLE = float(os.environ.get("H3_WEB_IDLE", 300))  # seconds the models stay on the card after the last job
POOL = int(os.environ.get("H3_WEB_POOL", 95))     # % of the free GPU memory for MAX's pool
PATHS = dict(
    dit=M / "diffusion_models/minimax_h3_image_pdmd2_nvfp4_gridsr.safetensors",
    te=M / "text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors",
    vae=M / "vae/minimax_h3_image_vae_fp16.safetensors",
)

class Cancelled(Exception):
    pass


class Resident:
    """The GPU process: h3_worker.py, resident for one image size."""

    def __init__(self, width: int, height: int) -> None:
        self.size, self.ready = (width, height), False
        spec = dict(paths={k: str(v) for k, v in PATHS.items()}, width=width, height=height, shift=SHIFT,
                    attn="int8", cache=str(COND), pool_percent=POOL, nibble_cache=str(NIBBLES))
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as f:
            json.dump(spec, f)
            self.spec = f.name
        self.errors = tempfile.NamedTemporaryFile("w+", suffix=".log", delete=False)
        self.lock = threading.Lock()  # stdin: the worker thread sends jobs, an HTTP thread cancels
        self.proc = subprocess.Popen([sys.executable, str(HERE / "h3_worker.py"), self.spec], stdin=subprocess.PIPE,
                                     stdout=subprocess.PIPE, stderr=self.errors, text=True, bufsize=1)
        print(f"  GPU process {self.proc.pid} for {width}x{height}", flush=True)

    def send(self, msg: dict) -> None:
        with self.lock:
            try:
                self.proc.stdin.write(json.dumps(msg) + "\n")
                self.proc.stdin.flush()
            except (BrokenPipeError, ValueError):
                pass  # it died or was stopped; run() reports that

    def cancel(self, jid: int) -> None:
        """Between sampling steps or text layers once the models are loaded;
        a load or compile is not interruptible, so then the process goes."""
        if self.ready:
            self.send({"cancel": jid})
        else:
            self.proc.kill()

    def run(self, job: dict, png: Path) -> dict:
        """One job; returns its stage times. Raises when the process is gone."""
        p = job["params"]
        if not self.ready:
            job["phase"] = "loading the model"
        self.send(dict(id=job["id"], prompt=p["prompt"], seed=p["seed"], steps=p["steps"], png=str(png)))
        for line in self.proc.stdout:
            word, _, rest = line.rstrip("\n").partition(" ")
            if word == "READY":
                self.ready = True
            elif word == "PROGRESS":
                jid, _, at = rest.partition(" ")
                stage, _, step = at.partition("|")
                if int(jid) == job["id"]:
                    job["phase"], job["step"] = stage, int(step) if step else None
            elif word == "DONE":
                jid, _, times = rest.partition(" ")
                if int(jid) == job["id"]:
                    return json.loads(times)
            elif word == "CANCELLED":
                if int(rest) == job["id"]:
                    raise Cancelled()
            else:
                print("  " + line.rstrip("\n"), flush=True)
        self.proc.wait()
        if job.get("cancel"):
            raise Cancelled()
        self.errors.seek(0)
        text = self.errors.read()
        cut = text.rfind("Error")
        raise RuntimeError((text[cut:] if cut >= 0 else text[-300:]).strip()[:300] or f"exit {self.proc.returncode}")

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
        for path in (self.spec, self.errors.name):
            try:
                os.unlink(path)
            except OSError:
                pass


resident: Resident | None = None


def release() -> None:
    global resident
    with cv:
        gone, resident = resident, None
    if gone is not None:
        gone.stop()


def generate(job: dict) -> dict:
    """Runs on the worker thread: the job goes to the resident GPU process,
    which is started, or replaced, when the size is not the one it holds."""
    global resident
    p = job["params"]
    name = f"{int(time.time() * 1000)}_{p['seed']}.png"
    if resident is not None and (resident.size != (p["width"], p["height"]) or not resident.alive()):
        release()
    with cv:
        if job.get("cancel"):
            raise Cancelled()
        if resident is None:
            resident = Resident(p["width"], p["height"])
        gpu = resident
    try:
        times = gpu.run(job, OUT / name)
    except Cancelled:
        if not gpu.alive():
            release()
        raise
    except Exception:
        release()
        raise
    meta = dict(file=name, **{k: p[k] for k in ("prompt", "seed", "steps", "width", "height")},
                loras=[], tags=list(p.get("tags", [])), lora_notes=[], times=times,
                model="minimax-h3-image pdmd2 nvfp4")
    (OUT / (name + ".json")).write_text(json.dumps(meta))
    return meta


# ---- queue -------------------------------------------------------------------

jobs: dict[int, dict] = {}  # insertion-ordered
ids = itertools.count(1)
cv = threading.Condition()


def worker():
    idle_since = time.monotonic()
    while True:
        with cv:
            while not (job := next((j for j in jobs.values() if j["status"] == "queued"), None)):
                left = None if resident is None else IDLE - (time.monotonic() - idle_since)
                if left is not None and left <= 0:
                    break
                cv.wait(left)
            if job is not None:
                job["status"], job["started"] = "running", time.time()
        if job is None:
            release()
            print(f"  idle for {IDLE:.0f}s: GPU released", flush=True)
            continue
        try:
            meta = generate(job)
            status, extra = "done", {"meta": meta}
            print(f"[{meta['times']}] #{job['id']} seed {meta['seed']} {meta['width']}x{meta['height']} "
                  f"{meta['prompt'][:60]!r}", flush=True)
        except Cancelled:
            status, extra = "cancelled", {}
        except Exception as e:
            traceback.print_exc()
            status, extra = "error", {"error": f"{type(e).__name__}: {str(e)[:300]}"}
        with cv:
            job.update(status=status, finished=time.time(), phase=None, step=None, **extra)
            finished = [i for i, j in jobs.items() if j["status"] in ("done", "error", "cancelled")]
            for i in finished[:-HISTORY]:
                del jobs[i]
        idle_since = time.monotonic()


def public(job: dict) -> dict:
    return {k: v for k, v in job.items() if k != "cancel"}


def enqueue(params: dict, count: int) -> list[int]:
    new = []
    with cv:
        for i in range(count):
            seed = random.randrange(2**31) if params["seed"] < 0 else params["seed"] + i
            jid = next(ids)
            jobs[jid] = dict(id=jid, status="queued", created=time.time(), params={**params, "seed": seed})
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


def parse(req: dict) -> dict:
    prompt = str(req.get("prompt", "")).strip()
    if not prompt:
        raise ValueError("empty prompt")
    w, h = (max(512, min(2048, int(req.get(k, 1024)))) // 32 * 32 for k in ("width", "height"))
    if w * h > 2048 * 2048:
        raise ValueError(f"{w}x{h} is more than 2048x2048 pixels")
    return dict(prompt=prompt, seed=int(req.get("seed", -1)),
                steps=max(1, min(MAX_STEPS, int(req.get("steps", 2)))),
                width=w, height=h, tags=gallery.normalize_tags(req.get("tags")))


# ---- HTTP --------------------------------------------------------------------

class Handler(BaseHTTPRequestHandler):
    def _send(self, code, body, ctype="application/json"):
        if isinstance(body, (dict, list)):
            body = json.dumps(body)
        if isinstance(body, str):
            body = body.encode()
        try:
            self.send_response(code)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            pass  # the browser gave up on it (page reload, image scrolled away)

    def _json(self) -> dict:
        n = int(self.headers.get("Content-Length") or 0)
        return json.loads(self.rfile.read(n)) if n else {}

    def do_GET(self):
        if self.path == "/":
            return self._send(200, (HERE / "webapp.html").read_text(), "text/html; charset=utf-8")
        if self.path == "/list":
            return self._send(200, G.list())
        if self.path == "/queue":
            with cv:
                return self._send(200, [public(j) for j in jobs.values()])
        if self.path.startswith("/out/"):
            try:
                f = G.path(urllib.parse.unquote(self.path[5:]))
                if f is not None:
                    return self._send(200, f.read_bytes(), "image/png")
            except OSError:  # sealed meanwhile
                pass
        self._send(404, {"error": "not found"})

    def do_POST(self):
        try:
            req = self._json()
            if self.path == "/generate":
                return self._send(200, {"jobs": enqueue(parse(req), max(1, min(64, int(req.get("count", 1)))))})
            if self.path == "/cancel":
                return self._send(200, {"cancelled": cancel(req.get("id"))})
            if self.path == "/delete":
                return self._send(200, {"deleted": G.delete(str(req.get("file", "")))})
            if self.path == "/tags":
                return self._send(200, {"tags": G.set_tags(str(req.get("file", "")), req.get("tags", []))})
            if self.path == "/clear":  # drop finished jobs from the list
                with cv:
                    for i in [i for i, j in jobs.items() if j["status"] in ("done", "error", "cancelled")]:
                        del jobs[i]
                return self._send(200, {})
            self._send(404, {"error": "not found"})
        except ValueError as e:
            self._send(400, {"error": str(e)})
        except Exception as e:
            traceback.print_exc()
            self._send(500, {"error": f"{type(e).__name__}: {str(e)[:300]}"})

    def log_message(self, *a):
        pass


# The worker owns the main thread (model loads and compiles run where MAX's
# own entry points run them); HTTP is served from a background thread.
server = ThreadingHTTPServer(("127.0.0.1", PORT), Handler)
threading.Thread(target=server.serve_forever, daemon=True).start()
print(f"ready on http://127.0.0.1:{PORT}, images in {OUT}", flush=True)
try:
    worker()
except KeyboardInterrupt:
    pass
finally:
    release()
