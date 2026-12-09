#!/usr/bin/env python3
"""Krea 2 for the playground: its GPU process (the protocol and the loop
are ../max-common/worker.py; ../max-common/playground.py starts it).

Holds one DiT for as long as it lives: the plain one, with the LoRA side
path, or, when spec["lokr"] names a LoKr file, the one with a LoKr path for
that file's factor layout. That one also runs jobs without a LoKr (zero
LoKr inputs; on bf16 attention, 10.5 s against 6.6 s for 8 steps at 1024²)
and any LoKr file of the same layout; another layout is another process.
A LoKr merged into the checkpoint (merge_lokr.py) is the plain model on
that file: spec["dit"] names it, and its jobs carry no LoKr.
The VAE stays too. The text encoder is loaded
per new prompt and evicted when the image is too large for it to stay;
encodings are cached. A LoRA selection is packed into the side path's
inputs, repacked when it or a selected file changes.

With spec["refs"] the DiT is the graph with reference tokens and every job
brings a style reference ("image", a name beside the output;
talos-config-e6rx.21): the picture goes into the prompt through the text
encoder's vision tower and, VAE-encoded, behind the image's tokens. The
krea2_style_reference LoRA is in such a job's selection (models.py).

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

import lora  # noqa: E402
import pipeline  # noqa: E402
import text_encoder  # noqa: E402

dev = Accelerator()
gib = lambda: f"{dev.stats['free_memory'] / 2**30:.2f} GiB free"  # noqa: E731
print("GPU", gib(), flush=True)

lokr = lora.lokr_shapes(Path(spec["lokr"])) if spec["lokr"] else None
if lokr:
    worker.say("LOADING loading the LoKr model (first time ever: ~25 min compile)")
# The LoKr model is on bf16 attention whatever the spec says: with the INT8
# kernel its graph is a 25 min, 42 GB compile of its own.
REFS = bool(spec.get("refs"))  # the graph for a style reference (one in every job)
dit, packer = pipeline.load_dit(Path(spec["dit"]), "nvfp4", dev, lora_rank=spec["lora_rank"], lokr=lokr,
                                nibble_cache=Path(spec["nibble_cache"]), attn="bf16" if lokr else spec["attn"],
                                refs=REFS)
vae = pipeline.VAEDecoder(Path(spec["vae"]), dev)
te = None
cond_cache: dict = {}  # prompt, or (prompt, picture) -> conditioning
ref_cache: dict[str, np.ndarray] = {}  # picture -> its reference latent
lora_state = {"key": None, "inputs": None, "bits": None, "notes": []}


def lora_file(name: str) -> Path:
    return Path(spec["loras"]) / f"{name}.safetensors"


def lora_inputs(selection: tuple) -> tuple:
    """((name, strength), ...) -> packed device inputs; repacked when the
    selection or a selected file (mtime) changes."""
    key = tuple((n, s, lora_file(n).stat().st_mtime_ns) for n, s in selection)
    if key != lora_state["key"]:
        lora_state.update(key=None, inputs=None, bits=None)
        gc.collect()
        bits, notes = packer.pack([(lora_file(n), s) for n, s in selection])
        for w in notes:
            print("  LoRA:", w, flush=True)
        lora_state.update(key=key, notes=notes, bits=bits)
    if lora_state["inputs"] is None:  # first use, or released for the encoder
        lora_state["inputs"] = tuple(packer.to_device(x, dev) for x in lora_state["bits"])
    return lora_state["inputs"]


def release_inputs() -> None:
    """Drop the adapter inputs from the GPU (1.9 GB with the LoKr path); the
    packed host copy stays, so lora_inputs() re-uploads them cheaply."""
    if lora_state["inputs"] is not None:
        lora_state["inputs"] = None
        gc.collect()
        dev.synchronize()


def encode(prompt: str) -> np.ndarray:
    global te
    if prompt not in cond_cache:
        if te is None:
            te = text_encoder.Krea2TextEncoder(Path(spec["te"]), dev)
        cond_cache[prompt] = te.encode(prompt)
        if len(cond_cache) > 256:
            cond_cache.pop(next(iter(cond_cache)))
    return cond_cache[prompt]


def style(job: dict) -> tuple[np.ndarray, np.ndarray]:
    """A job with a style reference -> (conditioning, the reference's latent)."""
    global te
    key = (job["prompt"], job["image"])
    if key not in cond_cache or job["image"] not in ref_cache:
        vl_image, ref_image = text_encoder.style_images(Image.open(Path(job["png"]).parent / job["image"]))
    if key not in cond_cache:
        evict_te()  # the vision tower first, alone: there is no room for both beside the DiT
        picture = text_encoder.picture_rows(Path(spec["te"]), dev, vl_image)
        te = text_encoder.Krea2TextEncoder(Path(spec["te"]), dev)
        cond_cache[key] = te.encode_style(job["prompt"], picture)
        if len(cond_cache) > 256:
            cond_cache.pop(next(iter(cond_cache)))
    while job["image"] not in ref_cache:
        encoder = None
        try:
            encoder = pipeline.VAEEncoder(Path(spec["vae"]), dev)
            ref_cache[job["image"]] = encoder.encode(ref_image)
        except Exception as e:
            if not (is_oom(e) and evict_te()):
                raise
        del encoder
        gc.collect()
        dev.synchronize()
        if len(ref_cache) > 16:
            ref_cache.pop(next(iter(ref_cache)))
    return cond_cache[key], ref_cache[job["image"]]


def evict_te() -> bool:
    global te
    if te is None:
        return False
    te = None
    gc.collect()
    dev.synchronize()
    print("  text encoder evicted to make room,", gib(), flush=True)
    return True


def decode(latent: np.ndarray) -> np.ndarray:
    """The VAE's arena at 1024² (1.2 GB) is more than the card has left
    beside the LoKr model and its inputs: those leave it for the decode."""
    if lokr:
        release_inputs()
    dev.synchronize()  # freed DiT activations are reclaimable only after a sync
    img = vae.decode(latent)
    dev.synchronize()
    return img


def is_oom(e: Exception) -> bool:
    return "cannot satisfy allocation" in str(e) or "OUT_OF_MEMORY" in str(e)


def run(job: dict, progress) -> dict:
    t = {}
    if bool(job.get("image")) != REFS:
        raise worker.Failed("this process is for " + ("style references: the job has no image" if REFS
                                                         else "text to image: the job has an image"))
    selection = tuple((n, s) for n, s in job["loras"])
    # Encode first: the encoder (3.5 GB) does not fit beside the LoKr model
    # plus the adapter inputs, so those leave the GPU while it runs.
    key = (job["prompt"], job["image"]) if REFS else job["prompt"]
    progress("text encoder" if key not in cond_cache else "prompt")
    t0 = time.monotonic()
    if key not in cond_cache and te is None:
        release_inputs()
    cond, ref = style(job) if REFS else (encode(job["prompt"]), None)
    t["text"] = time.monotonic() - t0
    lh, lw = job["height"] // 8, job["width"] // 8
    if lh * lw > 96 * 96 or lokr or REFS:
        evict_te()  # above 768² the DiT never fits beside it; the LoKr model and a reference's tokens never do
    progress("LoRAs")
    t0 = time.monotonic()
    try:
        lora_inputs(selection)
    except (ValueError, KeyError, OSError) as e:  # a file this model cannot take, or gone
        raise worker.Failed(f"LoRA: {e}") from e
    t["lora"] = time.monotonic() - t0
    noise = np.random.default_rng(job["seed"]).standard_normal((1, 16, lh, lw), dtype=np.float32)
    while True:
        try:
            gc.collect()
            dev.synchronize()  # reclaim what a previous (cancelled) run left pending
            velocity = pipeline.DiTVelocity(dit, dev, cond, lh, lw, lora_inputs(selection), ref=ref)
            progress("sampling", 0)
            t0 = time.monotonic()
            latent = pipeline.euler(velocity, noise, pipeline.flux_sigmas(job["steps"]),
                                    callback=lambda i, x, d: progress("sampling", i + 1))
            t["sample"] = time.monotonic() - t0
            progress("decoding")
            t0 = time.monotonic()
            del velocity  # and with it the adapter inputs it holds
            img = decode(latent)
            t["vae"] = time.monotonic() - t0
            break
        except worker.Cancelled:
            raise
        except Exception as e:
            if not (is_oom(e) and evict_te()):
                raise
    Image.fromarray(img).save(job["png"], compress_level=3)  # a third of level 6's time, 6% more bytes
    return dict(times={k: round(v, 2) for k, v in t.items()}, lora_notes=lora_state["notes"] if selection else [])


# First executions set up ~1 GiB of persistent state: run them before the
# text encoder takes its 3.5 GiB, or the DiT's first step runs out.
x = np.zeros((1, 16, 64, 64), dtype=np.float32)  # 512²: the state does not depend on size
pipeline.DiTVelocity(dit, dev, np.zeros((1, 16, 30720), dtype=np.float32), 64, 64, lora_inputs(()),
                     ref=x if REFS else None)(x, 1.0)
decode(np.zeros((1, 16, 128, 128), dtype=np.float32))
print("resident:", "LoKr model," if lokr else "plain model,", gib(), flush=True)
worker.serve(run)
