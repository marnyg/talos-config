#!/usr/bin/env python3
"""vae.py against ComfyUI (ref_vae.py's .npz): one tile's raw decoder output
against ComfyUI's FP32 and fp16 runs, then the whole image.

    ./run.sh test_vae.py --ref /tmp/h3-vae-ref.npz [--png /tmp/out.png]
"""
import argparse
import os
import time

import numpy as np
from max.driver import Accelerator

import vae

ap = argparse.ArgumentParser()
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/vae/minimax_h3_image_vae_fp16.safetensors"))
ap.add_argument("--ref", required=True)
ap.add_argument("--resident", action="store_true", help="keep every block's weights on the GPU")
ap.add_argument("--batch", type=int, default=32, help="tiles per block call")
ap.add_argument("--runs", type=int, default=3)
ap.add_argument("--png")
a = ap.parse_args()


def rel(x, y):
    return float(np.linalg.norm(x - y) / np.linalg.norm(y))


def psnr(x, y):
    return float(10 * np.log10(1.0 / np.mean((x - y) ** 2)))


ref = np.load(a.ref)
dev = Accelerator()
decoder = vae.VAEDecoder(a.ckpt, dev, resident=a.resident, batch=a.batch)
tile = decoder.decode_tiles(ref["tile_in"][:, :, 0])
want32, want16 = ref["tile_fp32"][:, :, 0], ref["tile_fp16"][:, :, 0]
print(f"one tile, raw decoder output: vs ComfyUI FP32 rel-L2 {rel(tile, want32):.5f}, "
      f"vs ComfyUI fp16 {rel(tile, want16):.5f} (ComfyUI fp16 vs its FP32 {rel(want16, want32):.5f})")
for r in range(a.runs):
    t0 = time.monotonic()
    image = decoder.decode(ref["latent"])
    print(f"run {r}: decode {tuple(ref['latent'].shape[-2:])} latent -> {image.shape[1]}x{image.shape[0]} in "
          f"{time.monotonic() - t0:.2f}s (blocks {decoder.times['blocks']:.2f}s); "
          f"pool free {dev.stats['free_memory'] / 2**30:.2f} GiB")
print(f"image vs ComfyUI: PSNR {psnr(image, ref['image']):.1f} dB, max abs diff "
      f"{np.abs(image - ref['image']).max():.4f}, rel-L2 {rel(image, ref['image']):.5f}")
if a.png:
    from PIL import Image

    Image.fromarray((image * 255.0).round().clip(0, 255).astype(np.uint8)).save(a.png)
    print(a.png)
