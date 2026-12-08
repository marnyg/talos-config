#!/usr/bin/env python3
"""ComfyUI reference for the MAX VAE encoders (ComfyUI venv): VAEEncode of
one image with any of the three models' VAEs (comfy.sd.VAE picks the class
from the file).

  image_f  [H, W, 3] float32 in [0, 1]: the pixels that were encoded (the
           input resized to --width x --height, lanczos)
  latent   VAE-space latent as VAE.encode returns it, before the latent
           format's process_in ([1, C, h, w], or [1, C, 1, h, w] for H3)
  moments, noise  H3 only: the encoder's [1, 48, 1, h, w] mean | log variance
           (its own 256 px tiling and blending) and the seed-42 noise its
           posterior sample is drawn with; `latent` is that sample,
           normalized by the VAE's per-channel mean/std

    ~/disks/1TB-2024/ai/venv/bin/python ref_vae_encode.py \
        --vae qwen_image_2.1_vae_bf16 --image in.png --out /tmp/q21-vae-enc.npz
"""
import argparse
import os
import sys

AI = os.path.expanduser("~/disks/1TB-2024/ai")
ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=f"{AI}/ComfyUI")
ap.add_argument("--vae", required=True, help="name under models/vae (without .safetensors) or a path")
ap.add_argument("--image", required=True)
ap.add_argument("--width", type=int, default=1024)
ap.add_argument("--height", type=int, default=1024)
ap.add_argument("--fp32", action="store_true", help="run the VAE in float32 (default: the dtype ComfyUI picks)")
ap.add_argument("--out", required=True)
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402
from PIL import Image  # noqa: E402

import comfy.sd  # noqa: E402
import comfy.utils  # noqa: E402

path = a.vae if os.path.exists(a.vae) else f"{AI}/models/vae/{a.vae}.safetensors"
img = Image.open(a.image).convert("RGB").resize((a.width, a.height), Image.LANCZOS)
image_f = np.asarray(img, dtype=np.float32) / 255.0
vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(path), dtype=torch.float32 if a.fp32 else None)
model, extra = vae.first_stage_model, {}
if hasattr(model, "_adaptive_encode"):  # H3: keep what the posterior sample is made of
    inner = model._adaptive_encode

    def record(x):
        moments = inner(x)
        extra["moments"] = moments.float().cpu().numpy()
        return moments

    model._adaptive_encode = record
with torch.inference_mode():
    latent = vae.encode(torch.from_numpy(image_f)[None]).float().cpu().numpy()
if extra:
    import comfy.ldm.minimax.vae as h3_vae

    shape = (*extra["moments"].shape[:1], extra["moments"].shape[1] // 2, *extra["moments"].shape[2:])
    extra["noise"] = torch.randn(shape, generator=torch.Generator().manual_seed(h3_vae.IMAGE_ENCODE_SEED)).numpy()
np.savez(a.out, image_f=image_f, latent=latent, **extra)
print(f"{os.path.basename(path)}: {vae.first_stage_model.__class__.__name__} dtype {vae.vae_dtype}, "
      f"image {image_f.shape} -> latent {latent.shape}, mean {latent.mean():.4f} std {latent.std():.4f}")
