#!/usr/bin/env python3
"""vae.VAEEncoder against ComfyUI's VAEEncode (../max-common/ref_vae_encode.py dump).

    ~/disks/1TB-2024/ai/venv/bin/python ../max-common/ref_vae_encode.py \
        --vae minimax_h3_image_vae_fp16 --image in.png --width 1024 --height 768 --out /tmp/h3-vae-enc.npz
    ./run.sh test_vae_encoder.py --ref /tmp/h3-vae-enc.npz
"""
import argparse
import os
import time

import numpy as np
from max.driver import Accelerator
from max.dtype import DType

import vae

ap = argparse.ArgumentParser()
ap.add_argument("--ref", required=True)
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/vae/minimax_h3_image_vae_fp16.safetensors"))
ap.add_argument("--fp32", action="store_true", help="run the encoder in float32 (default bfloat16; ComfyUI runs fp16)")
ap.add_argument("--batch", type=int, default=4)
a = ap.parse_args()
ref = np.load(a.ref)


def compare(name: str, got: np.ndarray, want: np.ndarray) -> None:
    cos = float((got * want).sum() / np.linalg.norm(got) / np.linalg.norm(want))
    print(f"{name}: cosine {cos:.6f}, relative error {np.linalg.norm(got - want) / np.linalg.norm(want):.4f}, "
          f"max abs {np.abs(got - want).max():.3f} (reference std {want.std():.2f})")


noise = vae.torch_randn(vae.ENCODE_SEED, ref["noise"].shape)
print(f"torch_randn vs torch: max abs {np.abs(noise - ref['noise']).max():.1e}")
dev = Accelerator()
enc = vae.VAEEncoder(a.ckpt, dev, DType.float32 if a.fp32 else DType.bfloat16, batch=a.batch)
print("after load", dev.stats)
for _ in range(2):
    t0 = time.monotonic()
    moments = enc.moments(ref["image_f"])
    dt = time.monotonic() - t0
want = ref["moments"][0, :, 0]
print(f"image {ref['image_f'].shape} -> moments {moments.shape}, warm {dt:.2f}s")
compare("mean", moments[:24], want[:24])
compare("log variance", moments[24:], want[24:])
compare("latent (the posterior sample, normalized)", enc.encode(ref["image_f"]), ref["latent"])
