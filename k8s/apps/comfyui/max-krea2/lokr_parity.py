#!/usr/bin/env python3
"""How close a LoKr merged into the checkpoint (merge_lokr.py) comes to the
exact LoKr path: the same prompts, seeds and noise through each model, the
final latents and images compared. Each model is its own process (one DiT
fits the card).

    ./run.sh lokr_parity.py encode --out /tmp/lokr/conds.npz
    ./run.sh lokr_parity.py run --conds /tmp/lokr/conds.npz --out /tmp/lokr/side.npz --lora krea2_snofs_krea_v1_6
    ./run.sh lokr_parity.py run --conds /tmp/lokr/conds.npz --out /tmp/lokr/merged.npz \
        --ckpt ~/disks/1TB-2024/ai/models/diffusion_models/krea2_turbo_nvfp4+krea2_snofs_krea_v1_6@1.safetensors
    ./run.sh lokr_parity.py run --conds /tmp/lokr/conds.npz --out /tmp/lokr/base.npz
    ./run.sh lokr_parity.py compare /tmp/lokr/side.npz /tmp/lokr/merged.npz /tmp/lokr/base.npz

`run` builds the playground's graph (LoRA side path of rank 64, zero inputs
without a LoRA) on --attn; the LoKr model exists on bf16 attention only.
`compare` reports every further file against the first.
"""
import argparse
import gc
import os
import time
from pathlib import Path

import numpy as np

AI = Path(os.path.expanduser("~/disks/1TB-2024/ai"))
MODELS = AI / "models"
PROMPTS = [
    "a red fox sitting in fresh snow at dawn, soft golden light",
    "portrait photo of a woman in her thirties laughing, freckles, window light, shallow depth of field",
    "a man in a rain jacket walking a dog on a wet city street at night, neon reflections",
    "two friends sitting on a beach at sunset, seen from behind, candid photo",
    "an old fisherman mending a net on a wooden pier, overcast morning, detailed hands",
    "a wooden table with a bowl of ramen, chopsticks, steam, overhead shot",
]
ap = argparse.ArgumentParser()
sub = ap.add_subparsers(dest="cmd", required=True)
p = sub.add_parser("encode")
p.add_argument("--out", required=True)
p.add_argument("--clip", default=str(MODELS / "text_encoders/qwen3vl_4b_fp8_scaled.safetensors"))
p = sub.add_parser("run")
p.add_argument("--conds", required=True)
p.add_argument("--out", required=True)
p.add_argument("--ckpt", default=str(MODELS / "diffusion_models/krea2_turbo_nvfp4.safetensors"))
p.add_argument("--lora", action="append", default=[], metavar="NAME[:STRENGTH]")
p.add_argument("--attn", default="bf16", choices=("bf16", "int8"))
p.add_argument("--seeds", type=int, nargs="+", default=[1, 2])
p.add_argument("--width", type=int, default=768)
p.add_argument("--height", type=int, default=768)
p.add_argument("--steps", type=int, default=8)
p.add_argument("--png", help="directory for the images, <prompt>_<seed>.png")
p = sub.add_parser("compare")
p.add_argument("files", nargs="+")
a = ap.parse_args()


def cosine(x, y):
    x, y = x.astype(np.float64).ravel(), y.astype(np.float64).ravel()
    return float(x @ y / (np.linalg.norm(x) * np.linalg.norm(y)))


if a.cmd == "compare":
    ref = np.load(a.files[0])
    keys = sorted(k for k in ref.files if k.startswith("latent_"))
    for other in a.files[1:]:
        o = np.load(other)
        cos = [cosine(ref[k], o[k]) for k in keys]
        psnr = [10 * np.log10(1.0 / max(float(((ref[k.replace("latent", "image")] - o[k.replace("latent", "image")]) ** 2).mean()), 1e-12))
                for k in keys]
        print(f"{Path(other).stem} vs {Path(a.files[0]).stem}, {len(keys)} images: final latent cosine {np.mean(cos):.4f} "
              f"({min(cos):.4f} .. {max(cos):.4f}), image PSNR {np.mean(psnr):.1f} dB ({min(psnr):.1f} .. {max(psnr):.1f})")
        print("   per image:", " ".join(f"{c:.3f}" for c in cos))
    raise SystemExit(0)

from max.driver import Accelerator  # noqa: E402

import pipeline  # noqa: E402

dev = Accelerator()
if a.cmd == "encode":
    import text_encoder

    te = text_encoder.Krea2TextEncoder(Path(a.clip), dev)
    np.savez(a.out, **{f"cond_{i}": te.encode(prompt) for i, prompt in enumerate(PROMPTS)})
    print("wrote", a.out)
    raise SystemExit(0)

import lora  # noqa: E402

conds = np.load(a.conds)
loras = []
for spec in a.lora:
    name, _, strength = spec.partition(":")
    loras.append((MODELS / f"loras/{name}.safetensors", float(strength or 1.0)))
lokr = next((lora.lokr_shapes(f) for f, _ in loras if lora.adapter_kind(f) == "LoKr"), None)
run, packer = pipeline.load_dit(Path(a.ckpt), "nvfp4", dev, lora_rank=64, lokr=lokr, nibble_cache=AI / "cache/max-nvfp4",
                                attn=a.attn)
bits, notes = packer.pack(loras)
for note in notes:
    print("LoRA:", note)
extra = tuple(packer.to_device(x, dev) for x in bits)
# As the playground's worker: the first execution sets up persistent state, and at the job's size it
# does not fit beside the LoKr model; at 512² it does.
pipeline.DiTVelocity(run, dev, np.zeros((1, 16, 30720), dtype=np.float32), 64, 64, extra)(
    np.zeros((1, 16, 64, 64), dtype=np.float32), 1.0)
lh, lw = a.height // 8, a.width // 8
sigmas = pipeline.flux_sigmas(a.steps)
latents, times = {}, []
for i in range(len(PROMPTS)):
    velocity = pipeline.DiTVelocity(run, dev, conds[f"cond_{i}"], lh, lw, extra)
    for seed in a.seeds:
        noise = np.random.default_rng(seed).standard_normal((1, 16, lh, lw), dtype=np.float32)
        gc.collect()
        dev.synchronize()  # what the run before freed is reclaimable only after a sync
        t0 = time.monotonic()
        latents[f"{i}_{seed}"] = pipeline.euler(velocity, noise * sigmas[0], sigmas)
        times.append(time.monotonic() - t0)
        print(f"  prompt {i} seed {seed}: {times[-1]:.2f}s", flush=True)
    del velocity
print(f"sampling: median {np.median(times):.2f}s for {a.steps} steps at {a.width}x{a.height}; {dev.stats['free_memory'] / 2**30:.2f} GiB free")
del extra, run  # the VAE's arena does not fit beside the LoKr model and its inputs
gc.collect()
dev.synchronize()
vae = pipeline.VAEDecoder(Path(MODELS / "vae/qwen_image_vae.safetensors"), dev)
out = {}
for key, latent in latents.items():
    image = vae.decode_float(latent)
    out[f"latent_{key}"], out[f"image_{key}"] = latent, image.astype(np.float32)
    if a.png:
        from PIL import Image

        Path(a.png).mkdir(parents=True, exist_ok=True)
        Image.fromarray((image * 255.0).round().clip(0, 255).astype(np.uint8)).save(Path(a.png) / f"{key}.png")
np.savez(a.out, **out)
print("wrote", a.out)
