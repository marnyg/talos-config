#!/usr/bin/env python3
"""Real H3 attention inputs: q, k, v (after QK-norm and RoPE) of chosen DiT
blocks, captured from ComfyUI's forward at a real shape, for test_attn.py
--load. ComfyUI venv. Fixed noise/context as in ref_sample.py."""
import argparse
import json
import os
import sys

ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--ckpt", required=True)
ap.add_argument("--blocks", default="0,24,49", help="DiT block indices to capture")
ap.add_argument("--latent", type=int, default=128)
ap.add_argument("--txt", type=int, default=256)
ap.add_argument("--sigma", type=float, default=0.923077)
ap.add_argument("--out", required=True, help="prefix; writes <out>-b<N>.npz")
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402
from safetensors import safe_open  # noqa: E402

import comfy.ldm.minimax.model as hm  # noqa: E402
import comfy.ops  # noqa: E402

want = sorted(int(b) for b in a.blocks.split(","))
layers = want[-1] + 1
with safe_open(a.ckpt, "pt", device="cpu") as f:
    config = json.loads(f.metadata()["config"])["transformer"]
sd = {}
with safe_open(a.ckpt, "pt", device="cuda") as f:
    for key in f.keys():
        if key.startswith("blocks.") and int(key.split(".")[1]) >= layers:
            continue
        value = f.get_tensor(key)
        if key.endswith((".comfy_quant", ".attn.comfy_attention.config")):
            value = value.cpu()
        sd[key] = value
model = hm.MiniMaxH3ImageModel(
    num_layers=layers, adaln_curve_grid=1025, time_embed_dim=8,
    pdd_sigmas=config["pdd_sigmas"], pdd_steps=int(config["pdd_steps"]),
    dtype=torch.bfloat16, device="cuda",
    operations=comfy.ops.mixed_precision_ops(compute_dtype=torch.bfloat16, full_precision_mm=False))
print(model.load_state_dict(sd, strict=True))
del sd
model.requires_grad_(False)
model.eval()

seq = a.txt + (a.latent // 2) ** 2
calls = {"n": 0}
original = hm.optimized_attention


def capture(q, k, v, heads, **kw):
    if q.peek().shape[2] == seq:  # DiT blocks only (the refiner sees text alone)
        block = calls["n"]
        calls["n"] += 1
        if block in want:
            t = {n: x.peek()[0].transpose(0, 1).float().cpu().numpy()[None] for n, x in (("q", q), ("k", k), ("v", v))}
            np.savez(f"{a.out}-b{block}.npz", **t)
            print(f"block {block}: q {t['q'].shape} |q| max {np.abs(t['q']).max():.1f} |k| max {np.abs(t['k']).max():.1f} |v| max {np.abs(t['v']).max():.1f}", flush=True)
    return original(q, k, v, heads, **kw)


hm.optimized_attention = capture
g = torch.Generator().manual_seed(0)
noise = torch.randn(1, 24, 1, a.latent, a.latent, generator=g)
context = torch.randn(1, a.txt, 5120, generator=g) * 3.0
layout = hm.PackedLayout(a.txt, 1, a.latent, a.latent, 0, refs=[])
sigmas = torch.tensor([1.0, a.sigma, 0.0]) if a.sigma < 1 else torch.tensor([1.0, 0.0])
with torch.inference_mode():
    model(noise.cuda().bfloat16(), torch.tensor([a.sigma * 1000.0], device="cuda"), context.cuda().bfloat16(),
          transformer_options={"sample_sigmas": sigmas.cuda()},
          minimax_payload={"layout": layout, "refs": [], "cond_video_latents": []})
