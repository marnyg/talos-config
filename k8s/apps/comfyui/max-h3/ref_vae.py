#!/usr/bin/env python3
"""ComfyUI reference for the H3 Image VAE decoder (vae.py's parity target).
ComfyUI venv, GPU free of MAX.

    ref_vae.py /tmp/latent.npy --out /tmp/h3-vae-ref.npz

Writes the latent, ComfyUI's decoded image ([H, W, 3] float in [0, 1], its
own 256 px tiling and blending), and for the top-left 16x16 latent tile the
decoder's input and raw output in the VAE's fp16 and in float32.
"""
import argparse
import os
import sys
import time

ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--vae", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/vae/minimax_h3_image_vae_fp16.safetensors"))
ap.add_argument("--out", required=True)
ap.add_argument("latent", help="[1, 24, 1, H, W] .npy from sample.py --save")
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402

import comfy.sd  # noqa: E402
import comfy.utils  # noqa: E402

latent = torch.from_numpy(np.load(a.latent)).float()
vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(a.vae))
with torch.no_grad():
    vae.decode(latent[..., :16, :16])  # load + warm
    torch.cuda.synchronize()
    t0 = time.monotonic()
    image = vae.decode(latent)
    torch.cuda.synchronize()
    print(f"ComfyUI decode {tuple(latent.shape)} -> {tuple(image.shape)} in {time.monotonic() - t0:.2f}s "
          f"({vae.vae_dtype})")
    fsm = vae.first_stage_model
    dev = next(fsm.decoder.parameters()).device
    z = latent[..., :16, :16].to(dev)
    z = z * fsm.latents_std.view(1, -1, 1, 1, 1).to(z) + fsm.latents_mean.view(1, -1, 1, 1, 1).to(z)
    tile16 = fsm._decode_pixels(z.to(vae.vae_dtype)).float().cpu().numpy()
    fsm.float()
    tile32 = fsm._decode_pixels(z).cpu().numpy()
    tile_final = fsm._finalize_pixels(torch.from_numpy(tile32)).numpy()
np.savez(a.out, latent=latent.numpy(), image=image.float().cpu().numpy().reshape(image.shape[-3:]),
         tile_in=z.cpu().numpy(), tile_fp16=tile16, tile_fp32=tile32, tile_final=tile_final)
print(a.out, "image", image.shape, "tile", tile32.shape,
      "fp16 vs fp32 rel-L2", float(np.linalg.norm(tile16 - tile32) / np.linalg.norm(tile32)))
