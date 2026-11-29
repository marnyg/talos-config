#!/usr/bin/env python3
"""Krea 2 on MAX: a small local playground with a generation queue.

    ./run.sh webapp.py            # http://127.0.0.1:8190 (PORT=... to change)

DiT (with the LoRA side path) and VAE stay resident. The text encoder is
loaded per new prompt and evicted when the image is too large for it to
stay; encodings are cached. One worker thread drains the queue; the page
polls /queue. Images and their JSON metadata go to KREA2_WEB_OUT
(default ~/disks/1TB-2024/ai/output/krea2-max), outside the repo.
Local and unauthenticated: binds 127.0.0.1 only.
"""
import gc
import itertools
import json
import os
import random
import threading
import time
import traceback
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from PIL import Image

import lora
import pipeline
import text_encoder

PORT = int(os.environ.get("PORT", 8190))
HERE = Path(__file__).resolve().parent
AI = Path.home() / "disks/1TB-2024/ai"
M = AI / "models"
OUT = Path(os.environ.get("KREA2_WEB_OUT", AI / "output/krea2-max"))
OUT.mkdir(parents=True, exist_ok=True)
LORA_RANK = 64           # rank budget of the compiled side path (see lora.Packer.pack)
MAX_PIXELS = 1536 * 1536  # beside a desktop: 1792² only sometimes, 2048² never (5.4 GB DiT arena)
HISTORY = 50             # finished jobs kept in /queue

dev = Accelerator()
gib = lambda: f"{dev.stats['free_memory'] / 2**30:.2f} GiB free"  # noqa: E731
print("GPU", gib(), flush=True)

# ---- models ------------------------------------------------------------------

# DiT first: it is the big contiguous one.
dit, packer = pipeline.load_dit(M / "diffusion_models/krea2_turbo_nvfp4.safetensors", "nvfp4", dev,
                                lora_rank=LORA_RANK)
vae = pipeline.VAEDecoder(M / "vae/qwen_image_vae.safetensors", dev)
TE_PATH = M / "text_encoders/qwen3vl_4b_fp8_scaled.safetensors"
te = None
cond_cache: dict[str, np.ndarray] = {}
lora_state = {"key": None, "inputs": None, "notes": []}


_kinds: dict[tuple, str] = {}


def list_loras() -> dict[str, str]:
    """{name: adapter kind}, re-read on every call so new files on disk show
    up (kinds come from the safetensors header, cached per mtime). Skipped:
    the turbo LoRA (turns the *raw* model turbo; the base here already is)
    and style_reference (drives the reference-image path, not ported)."""
    out = {}
    for p in sorted((M / "loras").glob("krea2_*.safetensors")):
        if "turbo_lora" in p.stem or "style_reference" in p.stem:
            continue
        key = (p, p.stat().st_mtime_ns)
        if key not in _kinds:
            try:
                _kinds[key] = lora.adapter_kind(p)
            except Exception:
                _kinds[key] = "unreadable"
        out[p.stem] = _kinds[key]
    return out


def lora_file(name: str) -> Path:
    return M / f"loras/{name}.safetensors"


def lora_inputs(spec: tuple) -> tuple:
    """((name, strength), ...) -> packed device inputs; repacked when the
    selection or a selected file (mtime) changes."""
    key = tuple((n, s, lora_file(n).stat().st_mtime_ns) for n, s in spec)
    if key != lora_state["key"]:
        lora_state["inputs"] = None
        gc.collect()
        a_bits, b_bits, notes = packer.pack([(lora_file(n), s) for n, s in spec])
        for w in notes:
            print("  LoRA:", w, flush=True)
        lora_state.update(key=key, notes=notes,
                          inputs=(packer.to_device(a_bits, dev), packer.to_device(b_bits, dev)))
    return lora_state["inputs"]


def encode(prompt: str) -> np.ndarray:
    global te
    if prompt not in cond_cache:
        if te is None:
            te = text_encoder.Krea2TextEncoder(TE_PATH, dev)
        cond_cache[prompt] = te.encode(prompt)
        if len(cond_cache) > 256:
            cond_cache.pop(next(iter(cond_cache)))
    return cond_cache[prompt]


def evict_te() -> bool:
    global te
    if te is None:
        return False
    te = None
    gc.collect()
    dev.synchronize()
    print("  text encoder evicted to make room,", gib(), flush=True)
    return True


def is_oom(e: Exception) -> bool:
    return "cannot satisfy allocation" in str(e) or "OUT_OF_MEMORY" in str(e)


class Cancelled(Exception):
    pass


def generate(job: dict, save: bool = True) -> dict:
    """Runs on the worker thread only (the GPU is not shared)."""
    p, t = job["params"], {}

    def phase(name, step=None):
        if job.get("cancel"):
            raise Cancelled()
        job["phase"], job["step"] = name, step

    phase("LoRAs")
    t0 = time.monotonic()
    extra = lora_inputs(p["loras"])
    t["lora"] = time.monotonic() - t0
    phase("text encoder" if p["prompt"] not in cond_cache else "prompt")
    t0 = time.monotonic()
    cond = encode(p["prompt"])
    t["text"] = time.monotonic() - t0
    lh, lw = p["height"] // 8, p["width"] // 8
    if lh * lw > 96 * 96:  # above 768² the DiT never fits beside the encoder
        evict_te()
    noise = np.random.default_rng(p["seed"]).standard_normal((1, 16, lh, lw), dtype=np.float32)
    while True:
        try:
            gc.collect()
            dev.synchronize()  # reclaim what a previous (failed) run left pending
            velocity = pipeline.DiTVelocity(dit, dev, cond, lh, lw, extra)
            phase("sampling", 0)
            t0 = time.monotonic()
            latent = pipeline.euler(velocity, noise, pipeline.flux_sigmas(p["steps"]),
                                    callback=lambda i, x, d: phase("sampling", i + 1))
            t["sample"] = time.monotonic() - t0
            phase("decoding")
            t0 = time.monotonic()
            dev.synchronize()  # freed DiT activations are reclaimable only after a sync
            img = vae.decode(latent)
            dev.synchronize()
            t["vae"] = time.monotonic() - t0
            break
        except Cancelled:
            raise
        except Exception as e:
            if not (is_oom(e) and evict_te()):
                raise
    if not save:
        return {}
    name = f"{int(time.time() * 1000)}_{p['seed']}.png"
    Image.fromarray(img).save(OUT / name)
    meta = dict(file=name, **{k: p[k] for k in ("prompt", "seed", "steps", "width", "height")},
                loras=[list(x) for x in p["loras"]], lora_notes=lora_state["notes"] if p["loras"] else [],
                times={k: round(v, 2) for k, v in t.items()})
    (OUT / (name + ".json")).write_text(json.dumps(meta))
    return meta


# First executions set up ~1 GiB of persistent state: do them before the
# text encoder takes its 3.5 GiB, or the DiT's first step runs out.
_x = np.zeros((1, 16, 128, 128), dtype=np.float32)
pipeline.DiTVelocity(dit, dev, np.zeros((1, 16, 30720), dtype=np.float32), 128, 128, lora_inputs(()))(_x, 1.0)
dev.synchronize()
vae.decode(_x)
dev.synchronize()
generate({"params": dict(prompt="warm-up", seed=0, steps=1, width=1024, height=1024, loras=())}, save=False)
cond_cache.clear()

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
                    j["cancel"] = True  # checked between steps
                n += 1
    return n


def parse(req: dict) -> dict:
    prompt = str(req.get("prompt", "")).strip()
    if not prompt:
        raise ValueError("empty prompt")
    w, h = (max(256, min(2048, int(req.get(k, 1024)))) // 16 * 16 for k in ("width", "height"))
    if w * h > MAX_PIXELS:
        raise ValueError(f"{w}x{h} is {w * h / 1e6:.2f} MP; the GPU fits up to "
                         f"{MAX_PIXELS / 1e6:.2f} MP (1536x1536) beside the desktop")
    have = list_loras()
    missing = [n for n, _ in req.get("loras", []) if n not in have]
    if missing:
        raise ValueError(f"LoRA not on disk (any more): {missing}; press \u21bb")
    other = [f"{n} ({have[n]})" for n, _ in req.get("loras", []) if have[n] != "LoRA"]
    if other:
        raise ValueError(f"not a low-rank LoRA, cannot be applied: {', '.join(other)}")
    return dict(prompt=prompt, seed=int(req.get("seed", -1)), steps=max(1, min(50, int(req.get("steps", 8)))),
                width=w, height=h,
                loras=tuple((str(n), round(float(s), 3)) for n, s in req.get("loras", []) if float(s)))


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
            metas = [json.loads(p.read_text()) for p in sorted(OUT.glob("*.png.json"), reverse=True)]
            return self._send(200, metas)
        if self.path == "/loras":
            return self._send(200, list_loras())
        if self.path == "/queue":
            with cv:
                return self._send(200, [public(j) for j in jobs.values()])
        if self.path.startswith("/out/"):
            f = OUT / Path(self.path[5:]).name
            if f.suffix == ".png" and f.exists():
                return self._send(200, f.read_bytes(), "image/png")
        self._send(404, {"error": "not found"})

    def do_POST(self):
        try:
            req = self._json()
            if self.path == "/generate":
                return self._send(200, {"jobs": enqueue(parse(req), max(1, min(64, int(req.get("count", 1)))))})
            if self.path == "/cancel":
                return self._send(200, {"cancelled": cancel(req.get("id"))})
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


threading.Thread(target=worker, daemon=True).start()
print(f"ready on http://127.0.0.1:{PORT}  ({gib()}), images in {OUT}", flush=True)
ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
