#!/usr/bin/env python3
"""Real sampling inputs from ComfyUI for sample.py --inputs (one prompt per
process is safest: the in-process encoder does not release its VRAM): the prompt's
text conditioning (MiniMaxH3ImageConditioning, before condition_proj /
refiner, which the MAX graph runs) and KSampler's seeded noise. ComfyUI venv.

    comfy_inputs.py --prompt "..." --seed 1000 --out /tmp/x.npz
"""
import argparse
import os
import sys

ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--te", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors"))
ap.add_argument("--vae", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/vae/minimax_h3_image_vae_fp16.safetensors"))
ap.add_argument("--prompt", action="append", required=True)
ap.add_argument("--seed", type=int, action="append", required=True)
ap.add_argument("--size", type=int, default=2048)
ap.add_argument("--out", action="append", required=True)
a = ap.parse_args()
sys.argv = sys.argv[:1] + ["--lowvram", "--reserve-vram", "4"]  # the 15.7 GB encoder does not fit whole
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402

import comfy.sample  # noqa: E402
import comfy.sd  # noqa: E402
import comfy.utils  # noqa: E402
from comfy_extras.nodes_minimax_h3 import MiniMaxH3ImageConditioning  # noqa: E402

clip = comfy.sd.load_clip([a.te], clip_type=comfy.sd.CLIPType.MINIMAX)
vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(a.vae))
for prompt, seed, out in zip(a.prompt, a.seed, a.out):
    cond, latent = MiniMaxH3ImageConditioning.execute(clip, prompt, a.size, a.size, vae=vae).args
    context, extra = cond[0]
    unexpected = sorted(set(extra) - {"pooled_output", "minimax_token_tags"})
    if unexpected:
        print("note: conditioning extras not passed to MAX:", unexpected)
    tags = extra.get("minimax_token_tags")
    tags = (np.asarray(tags.cpu() if hasattr(tags, "cpu") else tags, dtype=np.int64).reshape(-1)
            if tags is not None else np.ones(context.shape[1], np.int64))
    noise = comfy.sample.prepare_noise(latent["samples"], seed)
    np.savez(out, context=context.float().cpu().numpy(), noise=noise.float().numpy(), tags=tags,
             seed=seed, prompt=prompt)
    print(f"  text token tags: {np.unique(tags, return_counts=True)}")
    print(f"{out}: context {tuple(context.shape)}, noise {tuple(noise.shape)}")
