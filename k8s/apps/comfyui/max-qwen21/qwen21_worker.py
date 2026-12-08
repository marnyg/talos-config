#!/usr/bin/env python3
"""Qwen-Image 2.1 for the playground: its GPU process (the protocol and the
loop are ../max-common/worker.py; ../max-common/playground.py starts it).

Holds one DiT for as long as it lives, as the spec says: the checkpoint
with the Turbo LoRA merged in and no LoRA side path (0.32 s a step at
1024², where the side path makes it 0.40), for jobs that select the Turbo
LoRA alone at strength 1; or the plain checkpoint with the side path, whose
inputs are packed from a job's selection (repacked when it or a selected
file changes). The VAE stays too, and the text encoder while it fits: it is
evicted when a run needs its room and reloaded for the next new prompt;
encodings are cached.

A run that fails on the card ends the process (a failed first execution
leaves the compiled model unusable), except an out-of-memory with the text
encoder still loaded: that evicts it and tries again.
"""
import gc
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "max-common"))
import worker  # noqa: E402

spec = worker.start()

import numpy as np  # noqa: E402
from max.driver import Accelerator  # noqa: E402
from PIL import Image  # noqa: E402

import pipeline  # noqa: E402
import text_encoder  # noqa: E402

TE_RESIDENT_TOKENS = 64 * 64  # image tokens up to which the text encoder (3.7 GiB) stays beside the DiT

dev = Accelerator()
gib = lambda: f"{dev.stats['free_memory'] / 2**30:.2f} GiB free"  # noqa: E731
print("GPU", gib(), flush=True)

REFS = spec.get("refs", 0)  # 1: the graph for edits (a reference image in every job)
if spec["merged"]:
    dit, packer = pipeline.load_dit(Path(spec["dit"]), dev, nibble_cache=Path(spec["nibble_cache"]), refs=REFS), None
else:
    dit, packer = pipeline.load_dit(Path(spec["dit"]), dev, lora_rank=spec["lora_rank"],
                                    nibble_cache=Path(spec["nibble_cache"]), refs=REFS)
te = None
cond_cache: dict = {}  # prompt, or (prompt, image file, width, height) -> conditioning, or (conditioning, slot)
ref_cache: dict = {}   # (image file, width, height) -> the reference's latent
lora_state = {"key": None, "inputs": None, "notes": []}


def lora_file(name: str) -> Path:
    return Path(spec["loras"]) / f"{name}.safetensors"


def lora_inputs(selection: tuple) -> tuple:
    """((name, strength), ...) -> packed device inputs; repacked when the
    selection or a selected file (mtime) changes. None for the merged
    checkpoint: it has no side path."""
    if packer is None:
        return ()
    key = tuple((n, s, lora_file(n).stat().st_mtime_ns) for n, s in selection)
    if key != lora_state["key"]:
        lora_state.update(key=None, inputs=None)
        gc.collect()
        bits, notes = packer.pack([(lora_file(n), s) for n, s in selection])
        for w in notes:
            print("  LoRA:", w, flush=True)
        lora_state.update(key=key, notes=notes, inputs=tuple(packer.to_device(x, dev) for x in bits))
    return lora_state["inputs"]


def encode(prompt: str) -> np.ndarray:
    global te
    if prompt not in cond_cache:
        if te is None:
            te = text_encoder.Qwen21TextEncoder(Path(spec["te"]), dev)
        cond_cache[prompt] = te.encode(prompt)
        if len(cond_cache) > 256:
            cond_cache.pop(next(iter(cond_cache)))
    return cond_cache[prompt]


def reference(job: dict) -> np.ndarray:
    """An edit's reference image (a name beside the output) at the job's size."""
    image = Image.open(Path(job["png"]).parent / job["image"]).convert("RGB")
    if image.size != (job["width"], job["height"]):
        image = image.resize((job["width"], job["height"]), Image.LANCZOS)
    return np.asarray(image, dtype=np.float32) / 255.0


def encode_edit(job: dict) -> tuple[np.ndarray, int, np.ndarray]:
    """-> (conditioning, the image's slot in it, the reference's latent)."""
    global te
    key = (job["image"], job["width"], job["height"])
    if (job["prompt"], *key) not in cond_cache:
        if te is None:
            te = text_encoder.Qwen21TextEncoder(Path(spec["te"]), dev)
        cond_cache[(job["prompt"], *key)] = te.encode_edit(job["prompt"], reference(job))
        if len(cond_cache) > 256:
            cond_cache.pop(next(iter(cond_cache)))
    while key not in ref_cache:
        encoder = None
        try:
            encoder = pipeline.VAEEncoder(Path(spec["vae"]), dev)
            ref_cache[key] = encoder.encode(reference(job))
        except Exception as e:  # its first stage holds 96 channels at full size
            if not (is_oom(e) and evict_te()):
                raise
        del encoder
        gc.collect()
        dev.synchronize()
        if len(ref_cache) > 16:
            ref_cache.pop(next(iter(ref_cache)))
    return *cond_cache[(job["prompt"], *key)], ref_cache[key]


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


def render(job: dict, progress) -> tuple[np.ndarray, dict, list[str]]:
    """A job -> the image, its stage times and what the LoRAs' packing noted."""
    t = {}
    selection = tuple((n, s) for n, s in job["loras"])
    lh, lw = job["height"] // 16, job["width"] // 16
    t0 = time.monotonic()
    if bool(job.get("image")) != bool(REFS):
        raise worker.Failed("this process runs edits only" if REFS else "this process runs no edits")
    if REFS:
        progress("text encoder, image")
        cond, slot, ref = encode_edit(job)
        edit = dict(ref=ref, slot=slot)  # the encoder stays while it fits: the retry below evicts it
    else:
        progress("text encoder" if job["prompt"] not in cond_cache else "prompt")
        cond, edit = encode(job["prompt"]), {}
        if lh * lw > TE_RESIDENT_TOKENS:
            evict_te()  # the DiT's activations at this size do not fit beside it
    t["text"] = time.monotonic() - t0
    progress("LoRAs")
    t0 = time.monotonic()
    try:
        extra = lora_inputs(selection)
    except (ValueError, KeyError, OSError) as e:  # a file this model cannot take, or gone
        raise worker.Failed(f"LoRA: {e}") from e
    t["lora"] = time.monotonic() - t0
    noise = np.random.default_rng(job["seed"]).standard_normal((1, 64, lh, lw), dtype=np.float32)
    sigmas = pipeline.flux_sigmas(job["steps"], pipeline.shift_mu(lh * lw))
    while True:
        try:
            gc.collect()
            dev.synchronize()  # reclaim what a previous (cancelled) run left pending
            velocity = pipeline.DiTVelocity(dit, dev, cond, lh, lw, extra, **edit)
            progress("sampling", 0)
            t0 = time.monotonic()
            latent = pipeline.euler(velocity, noise * sigmas[0], sigmas,
                                    callback=lambda i, x, d: progress("sampling", i + 1))
            t["sample"] = time.monotonic() - t0
            progress("decoding")
            t0 = time.monotonic()
            dev.synchronize()  # freed DiT activations are reclaimable only after a sync
            img = vae.decode(latent)
            dev.synchronize()
            t["vae"] = time.monotonic() - t0
            break
        except worker.Cancelled:
            raise
        except Exception as e:
            if not (is_oom(e) and evict_te()):
                raise
    notes = ["merged into the checkpoint (grid-sr)"] if spec["merged"] else lora_state["notes"] if selection else []
    return img, {k: round(v, 2) for k, v in t.items()}, notes


def run(job: dict, progress) -> dict:
    img, times, notes = render(job, progress)
    Image.fromarray(img).save(job["png"], compress_level=3)  # a third of level 6's time, 6% more bytes
    return dict(times=times, lora_notes=notes)


# First executions set up persistent state: run them before the text encoder
# takes its room, the DiT's alone first, then a whole job at the size most
# will have (its prompt is not one: no encoder yet).
x = np.zeros((1, 64, 64, 64), dtype=np.float32)
warm = dict(prompt="warm-up", seed=0, steps=1, width=1024, height=1024, loras=[])
warm_edit = dict(ref=x, slot=8) if REFS else {}
pipeline.DiTVelocity(dit, dev, np.zeros((1, 16, 4096), dtype=np.float32), 64, 64, lora_inputs(()), **warm_edit)(x, 1.0)
dev.synchronize()
vae = pipeline.VAEDecoder(Path(spec["vae"]), dev)
vae.tile_above = spec["vae_tile"]
if REFS:  # a whole edit's job from the caches: no encoders yet
    warm["image"] = "warm-up"
    cond_cache[("warm-up", "warm-up", 1024, 1024)] = (np.zeros((1, 16, 4096), dtype=np.float32), 8)
    ref_cache[("warm-up", 1024, 1024)] = x
    render(warm, lambda *a: None)
else:
    cond_cache["warm-up"] = np.zeros((1, 16, 4096), dtype=np.float32)
    render(warm, lambda *a: None)
cond_cache.clear()
ref_cache.clear()
print("resident:", "Turbo-merged checkpoint," if spec["merged"] else "side-path model,",
      "for edits," if REFS else "", gib(), flush=True)
worker.serve(run)
