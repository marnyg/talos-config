#!/usr/bin/env python3
"""Qwen-Image 2.1 on MAX: a small local playground with a generation queue.

    ./run.sh webapp.py            # http://127.0.0.1:8191 (PORT=... to change)

max-krea2's playground for this model. DiT, VAE and, while it fits, the
text encoder stay resident; the encoder is evicted when a run needs its
room and reloaded for the next new prompt; encodings are cached. The DiT is
one of two: the checkpoint with the Turbo LoRA merged in and no LoRA side
path (0.32 s a step at 1024², where the side path makes it 0.40), which
serves the page's default selection, the Turbo LoRA alone at strength 1;
or the plain checkpoint with the side path, loaded when a job selects
anything else and kept until no queued job needs it (a switch is a DiT
load). QWEN21_WEB_MERGED=0, the FP8 checkpoint or a missing merged file
leave only the second. One worker thread drains the queue; the page polls /queue.
Images and their JSON metadata go to QWEN21_WEB_OUT (default
~/disks/1TB-2024/ai/output/qwen21-max), outside the repo. QWEN21_DIT picks
the checkpoint: nvfp4 (default) or fp8. Local and unauthenticated: binds
127.0.0.1 only.
"""
import gc
import itertools
import json
import os
import random
import threading
import time
import sys
import traceback
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from PIL import Image

import lora
import pipeline
import text_encoder

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "max-common"))
import gallery  # noqa: E402  listing, delete and tags, shared by the playgrounds

PORT = int(os.environ.get("PORT", 8191))
HERE = Path(__file__).resolve().parent
AI = Path.home() / "disks/1TB-2024/ai"
M = AI / "models"
OUT = Path(os.environ.get("QWEN21_WEB_OUT", AI / "output/qwen21-max"))
OUT.mkdir(parents=True, exist_ok=True)
# Extra folders the gallery also shows (searched recursively; tags are the
# only write into them), ":"-separated, e.g. an unsealed tomb.
READ = [Path(p) for p in os.environ.get("QWEN21_WEB_READ", "").split(":") if p]
G = gallery.Gallery(OUT, READ)
DITS = {"nvfp4": "qwen-image-2.1-step90000-NVFP4-comfy", "fp8": "qwen-image-2.1-step90000-FP8-comfy"}
DIT_PATH = M / f"diffusion_models/{DITS[os.environ.get('QWEN21_DIT', 'nvfp4')]}.safetensors"
TE_PATH = M / "text_encoders/qwen3vl_8b_w4a8.safetensors"
TURBO = "chatrlabs-omni-turbo-4step-fp32"  # the page's default selection
LORA_RANK = 128          # rank budget of the compiled side path: the Turbo LoRA (64) and as much again
MAX_PIXELS = 1536 * 1536
TE_RESIDENT_TOKENS = 64 * 64  # image tokens up to which the text encoder (3.7 GiB) stays beside the DiT
HISTORY = 50             # finished jobs kept in /queue
NIBBLES = AI / "cache/max-nvfp4"  # the DiT checkpoint in MAX's nibble order (written once; ../max-common/nvfp4.py)

dev = Accelerator()
gib = lambda: f"{dev.stats['free_memory'] / 2**30:.2f} GiB free"  # noqa: E731
print("GPU", gib(), flush=True)

# ---- models ------------------------------------------------------------------

te = None
lora_state = {"key": None, "inputs": None, "notes": []}

# The Turbo LoRA merged into the NVFP4 checkpoint (README, "Turbo LoRA
# merged"): what a job with exactly this selection runs on, without the
# side path.
MERGED_PATH = M / "diffusion_models/qwen-image-2.1-step90000-NVFP4-comfy-turbo4-gridsr.safetensors"
MERGED_SELECTION = ((TURBO, 1.0),)
MERGED_OK = (os.environ.get("QWEN21_WEB_MERGED", "1") != "0" and os.environ.get("QWEN21_DIT", "nvfp4") == "nvfp4"
             and MERGED_PATH.exists())
model = {"dit": None, "packer": None, "merged": MERGED_OK}


def load_model(merged: bool) -> None:
    model.update(dit=None, packer=None)
    lora_state.update(key=None, inputs=None)
    evict_te()  # the DiT's first executions want the room
    gc.collect()
    dev.synchronize()
    if merged:
        model["dit"] = pipeline.load_dit(MERGED_PATH, dev, nibble_cache=NIBBLES)
    else:
        model["dit"], model["packer"] = pipeline.load_dit(DIT_PATH, dev, lora_rank=LORA_RANK, nibble_cache=NIBBLES)
    model["merged"] = merged
    # First execution, before the text encoder takes its room.
    x = np.zeros((1, 64, 64, 64), dtype=np.float32)
    pipeline.DiTVelocity(model["dit"], dev, np.zeros((1, 16, 4096), dtype=np.float32), 64, 64, lora_inputs(()))(x, 1.0)
    dev.synchronize()


cond_cache: dict[str, np.ndarray] = {}
_fits: dict[tuple, bool] = {}


def list_loras() -> dict[str, int]:
    """{name: rank} of the LoRA files that name this model's projections,
    re-read on every call so new files show up (headers cached per mtime)."""
    out = {}
    for p in sorted((M / "loras").glob("*.safetensors")):
        key = (p, p.stat().st_mtime_ns)
        if key not in _fits:
            _fits[key] = lora.fits(p) and lora.adapter_kind(p) == "LoRA" and lora.rank(p)
        if _fits[key]:
            out[p.stem] = _fits[key]
    return out


def lora_file(name: str) -> Path:
    return M / f"loras/{name}.safetensors"


def lora_inputs(spec: tuple) -> tuple:
    """((name, strength), ...) -> packed device inputs; repacked when the
    selection or a selected file (mtime) changes. None for the merged
    checkpoint, which has no side path."""
    if model["merged"]:
        return ()
    key = (id(model["dit"]),) + tuple((n, s, lora_file(n).stat().st_mtime_ns) for n, s in spec)
    if key != lora_state["key"]:
        lora_state.update(inputs=None)
        gc.collect()
        bits, notes = model["packer"].pack([(lora_file(n), s) for n, s in spec])
        for w in notes:
            print("  LoRA:", w, flush=True)
        lora_state.update(key=key, notes=notes, inputs=tuple(model["packer"].to_device(x, dev) for x in bits))
    return lora_state["inputs"]


def encode(prompt: str) -> np.ndarray:
    global te
    if prompt not in cond_cache:
        if te is None:
            te = text_encoder.Qwen21TextEncoder(TE_PATH, dev)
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

    # The merged checkpoint for the selection it is; back to it from the
    # side-path one only once no queued job needs that.
    merged = MERGED_OK and p["loras"] == MERGED_SELECTION and (model["merged"] or not side_path_queued())
    if model["dit"] is None or model["merged"] != merged:  # also: a failed run dropped it
        phase("loading the model" if model["dit"] is None else "switching the model")
        load_model(merged)
    phase("text encoder" if p["prompt"] not in cond_cache else "prompt")
    t0 = time.monotonic()
    cond = encode(p["prompt"])
    t["text"] = time.monotonic() - t0
    lh, lw = p["height"] // 16, p["width"] // 16
    if lh * lw > TE_RESIDENT_TOKENS:
        evict_te()  # the DiT's activations at this size do not fit beside it
    phase("LoRAs")
    t0 = time.monotonic()
    extra = lora_inputs(p["loras"])
    t["lora"] = time.monotonic() - t0
    noise = np.random.default_rng(p["seed"]).standard_normal((1, 64, lh, lw), dtype=np.float32)
    sigmas = pipeline.flux_sigmas(p["steps"], pipeline.shift_mu(lh * lw))
    while True:
        try:
            gc.collect()
            dev.synchronize()  # reclaim what a previous (failed) run left pending
            velocity = pipeline.DiTVelocity(model["dit"], dev, cond, lh, lw, extra)
            phase("sampling", 0)
            t0 = time.monotonic()
            latent = pipeline.euler(velocity, noise * sigmas[0], sigmas,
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
                # a failed first execution leaves the compiled model unusable
                # ("Model setup failed"): drop it, the next job reloads it
                model.update(dit=None, packer=None)
                lora_state.update(key=None, inputs=None)
                gc.collect()
                raise
    if not save:
        return {}
    name = f"{int(time.time() * 1000)}_{p['seed']}.png"
    Image.fromarray(img).save(OUT / name, compress_level=3)  # a third of level 6's time, 6% more bytes
    meta = dict(file=name, **{k: p[k] for k in ("prompt", "seed", "steps", "width", "height")},
                loras=[list(x) for x in p["loras"]], tags=list(p.get("tags", [])),
                lora_notes=(["merged into the checkpoint (grid-sr)"] if model["merged"]
                            else lora_state["notes"] if p["loras"] else []),
                times={k: round(v, 2) for k, v in t.items()})
    (OUT / (name + ".json")).write_text(json.dumps(meta))
    return meta


def side_path_queued() -> bool:
    with cv:
        return any(j["status"] == "queued" and j["params"]["loras"] != MERGED_SELECTION for j in jobs.values())


# First executions set up persistent state: run them before the text
# encoder takes its room, at the size most jobs will have. Then the text
# encoder, and for the side-path model the page's default LoRA selection
# packed and on the card: the first job used to wait for both (12-32 s and
# 4-14 s in the first jobs of 2026-12-01).
load_model(MERGED_OK)
vae = pipeline.VAEDecoder(M / "vae/qwen_image_2.1_vae_bf16.safetensors", dev)
vae.tile_above = int(os.environ.get("QWEN21_WEB_VAE_TILE", 48 * 48))  # tiles from 768² up: the untiled 1024² arena leaves no room for the encoder
START = MERGED_SELECTION if MERGED_OK or lora_file(TURBO).exists() else ()
cond_cache["warm-up"] = np.zeros((1, 16, 4096), dtype=np.float32)
generate({"params": dict(prompt="warm-up", seed=0, steps=1, width=1024, height=1024, loras=START)}, save=False)
cond_cache.clear()
encode("warm-up")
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
        raise ValueError(f"{w}x{h} is {w * h / 1e6:.2f} MP; the limit is {MAX_PIXELS / 1e6:.2f} MP (1536x1536)")
    have = list_loras()
    missing = [n for n, _ in req.get("loras", []) if n not in have]
    if missing:
        raise ValueError(f"LoRA not on disk (any more): {missing}; press \u21bb")
    return dict(prompt=prompt, seed=int(req.get("seed", -1)), steps=max(1, min(50, int(req.get("steps", 4)))),
                width=w, height=h, tags=gallery.normalize_tags(req.get("tags")),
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
            return self._send(200, G.list())
        if self.path == "/loras":
            return self._send(200, {"loras": list_loras(), "default": TURBO, "budget": LORA_RANK})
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


# The worker owns the main thread, so model loads and fresh compiles run
# where MAX's own entry points run them; HTTP is served from a background
# thread.
server = ThreadingHTTPServer(("127.0.0.1", PORT), Handler)
threading.Thread(target=server.serve_forever, daemon=True).start()
print(f"ready on http://127.0.0.1:{PORT}  ({gib()}), images in {OUT}", flush=True)
try:
    worker()
except KeyboardInterrupt:
    pass
