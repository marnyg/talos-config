#!/usr/bin/env python3
"""MAX Qwen-Image 2.1 VAE encoder vs ComfyUI's VAEEncode
(../max-common/ref_vae_encode.py dump).

    ~/disks/1TB-2024/ai/venv/bin/python ../max-common/ref_vae_encode.py \\
        --vae qwen_image_2.1_vae_bf16 --image in.png --width 1024 --height 768 --out /tmp/qwen21-vae-enc.npz
    ./run.sh test_vae_encoder.py --ref /tmp/qwen21-vae-enc.npz
"""
import argparse
import os
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from max.dtype import DType

import pipeline

ap = argparse.ArgumentParser()
ap.add_argument("--ref", required=True)
ap.add_argument("--ckpt", default=os.path.expanduser("~/disks/1TB-2024/ai/models/vae/qwen_image_2.1_vae_bf16.safetensors"))
ap.add_argument("--fp32", action="store_true", help="run the encoder in float32 (default bfloat16, as ComfyUI)")
a = ap.parse_args()
ref = np.load(a.ref)

dev = Accelerator()
enc = pipeline.VAEEncoder(Path(a.ckpt), dev, DType.float32 if a.fp32 else DType.bfloat16)
print("after load", dev.stats)
for _ in range(2):
    t0 = time.monotonic()
    z = enc.encode(ref["image_f"], vae_space=True)
    dt = time.monotonic() - t0
r = ref["latent"].reshape(z.shape)  # ComfyUI keeps a frame axis for the Wan 2.1 class
cos = float((z * r).sum() / np.linalg.norm(z) / np.linalg.norm(r))
print(f"image {ref['image_f'].shape} -> latent {z.shape}, warm {dt:.2f}s")
print(f"vs ComfyUI: cosine {cos:.6f}, relative error {np.linalg.norm(z - r) / np.linalg.norm(r):.4f}, "
      f"max abs {np.abs(z - r).max():.3f} (reference std {r.std():.2f})")
