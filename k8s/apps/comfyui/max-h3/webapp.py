#!/usr/bin/env python3
"""MiniMax H3 Image on MAX: a small local playground with a generation queue.

    ./run.sh webapp.py            # http://127.0.0.1:8191 (PORT=... to change)

Nothing stays resident between jobs: each job runs pipeline.render, which
loads the text tower (only for a prompt not yet encoded; conditionings are
cached here), then the DiT, then the VAE, releasing each before the next.
So the GPU is free between jobs. Each job runs in its own process
(h3_job.py): a previous job's memory state fragments the card, and a fresh
process is the reliable way to get the whole card back. The server itself
never touches the GPU. A job takes ~30 s warm; the first job at a new size
compiles the DiT for it (minutes cold, cached after). One worker thread
drains the queue; the page polls /queue. Images and their JSON go to
H3_WEB_OUT (default ~/disks/1TB-2024/ai/output/h3-max), outside the repo.
Local and unauthenticated: binds 127.0.0.1 only.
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
SHIFT = 12.0             # MiniMaxH3SigmaShift: the 2-step pDMD recipe (talos-config-e6rx.10)
MAX_STEPS = 4            # the LoRA card's 2-4 step range
PATHS = dict(
    dit=M / "diffusion_models/minimax_h3_image_pdmd2_nvfp4_gridsr.safetensors",
    te=M / "text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors",
    vae=M / "vae/minimax_h3_image_vae_fp16.safetensors",
)

class Cancelled(Exception):
    pass


def generate(job: dict) -> dict:
    """Runs on the worker thread: one h3_job.py process per job."""
    p = job["params"]
    stamp = f"{int(time.time() * 1000)}_{p['seed']}"
    name = stamp + ".png"
    spec = dict(paths={k: str(v) for k, v in PATHS.items()}, prompt=p["prompt"], seed=p["seed"],
                width=p["width"], height=p["height"], steps=p["steps"], shift=SHIFT, attn="int8",
                cache=str(COND), png=str(OUT / name))
    with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as f:
        json.dump(spec, f)
        spec_path = f.name
    errors = tempfile.NamedTemporaryFile("w+", suffix=".log", delete=False)
    times = None
    try:
        proc = subprocess.Popen([sys.executable, str(HERE / "h3_job.py"), spec_path],
                                stdout=subprocess.PIPE, stderr=errors, text=True, bufsize=1)
        with cv:
            job["proc"] = proc
            cancelled = job.get("cancel")
        if cancelled:
            proc.kill()
        for line in proc.stdout:
            line = line.rstrip("\n")
            if line.startswith("PROGRESS "):
                stage, _, step = line[len("PROGRESS "):].partition("|")
                job["phase"], job["step"] = stage, int(step) if step else None
            elif line.startswith("DONE "):
                times = json.loads(line[5:])
            elif line.startswith("LOG "):
                print("  " + line[4:], flush=True)
        code = proc.wait()
        if job.get("cancel"):
            raise Cancelled()
        if code != 0 or times is None:
            errors.seek(0)
            text = errors.read()
            cut = text.rfind("Error")
            raise RuntimeError((text[cut:] if cut >= 0 else text[-300:]).strip()[:300] or f"exit {code}")
    finally:
        errors.close()
        for path in (spec_path, errors.name):
            try:
                os.unlink(path)
            except OSError:
                pass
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
    while True:
        with cv:
            while not (job := next((j for j in jobs.values() if j["status"] == "queued"), None)):
                cv.wait()
            job["status"], job["started"] = "running", time.time()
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


def public(job: dict) -> dict:
    return {k: v for k, v in job.items() if k not in ("cancel", "proc")}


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
                    if j.get("proc") is not None:
                        j["proc"].kill()  # the job's process holds the GPU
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
