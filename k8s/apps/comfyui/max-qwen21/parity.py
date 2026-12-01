#!/usr/bin/env python3
"""Run the MAX DiT on the inputs ref_dump.py saved and compare.

    ./run.sh parity.py --layers 2 --ref /tmp/q21-ref-2.npz
    ./run.sh parity.py --layers 32 --latent 64 --txt 128 --runs 5   # timing only
"""
import argparse
import os
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator

import pipeline

MODELS = os.path.expanduser("~/disks/1TB-2024/ai/models")
ap = argparse.ArgumentParser()
ap.add_argument("--ckpt", default=f"{MODELS}/diffusion_models/qwen-image-2.1-step90000-NVFP4-comfy.safetensors")
ap.add_argument("--layers", type=int, default=2)
ap.add_argument("--w4a16", action="store_true", help="NVFP4 weights, BF16 activations (ref_dump.py --w4a16)")
ap.add_argument("--ref", help="reference .npz; omit for a synthetic-shape benchmark")
ap.add_argument("--latent", type=int, default=64, help="latent H = W without --ref (64 = 1024 px)")
ap.add_argument("--txt", type=int, default=128, help="text tokens without --ref")
ap.add_argument("--runs", type=int, default=3)
ap.add_argument("--lora", metavar="FILE[:STRENGTH]", help="LoRA side path (rank budget --lora-rank)")
ap.add_argument("--lora-rank", type=int, default=64)
ap.add_argument("--save", help="save the output as .npy")
a = ap.parse_args()

dev = Accelerator()
print("device", dev, dev.stats)
extra = ()
if a.lora:
    path, _, strength = a.lora.partition(":")
    run, packer = pipeline.load_dit(Path(a.ckpt), dev, layers=a.layers, lora_rank=a.lora_rank, w4a16=a.w4a16)
    bits, warnings = packer.pack([(Path(path), float(strength or 1.0))])
    print("LoRA warnings:", warnings)
    extra = tuple(packer.to_device(x, dev) for x in bits)
else:
    run = pipeline.load_dit(Path(a.ckpt), dev, layers=a.layers, w4a16=a.w4a16)
print(dev.stats)

if a.ref:
    ref = np.load(a.ref)
    x, ctx, t = ref["x"], ref["context"], float(ref["t"][0])
else:
    rng = np.random.default_rng(0)
    x = rng.standard_normal((1, 64, a.latent, a.latent), dtype=np.float32)
    ctx = rng.standard_normal((1, a.txt, 4096), dtype=np.float32) * 3.0
    t = 0.7
h, w = x.shape[-2:]
print(f"input: latent {h}x{w}, text {ctx.shape[1]}, t {t}")
velocity = pipeline.DiTVelocity(run, dev, ctx, h, w, extra)
for i in range(a.runs):
    out = velocity(x, t)
    print(f"run {i}: {velocity.times[-1]:.3f}s")
if a.save:
    np.save(a.save, out)

print("max ", out.shape, "mean", out.mean(), "std", out.std())
if a.ref:
    r = ref["out"]
    cosim = float((out * r).sum() / (np.linalg.norm(out) * np.linalg.norm(r)))
    print("ref ", r.shape, "mean", r.mean(), "std", r.std())
    print(f"cosine {cosim:.6f}  rel-L2 {np.linalg.norm(out - r) / np.linalg.norm(r):.4f}  max|d| {np.abs(out - r).max():.3f}")
