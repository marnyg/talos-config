#!/usr/bin/env python3
"""ComfyUI's H3 Image sampling loop on fixed inputs, for sample.py.

Run with ComfyUI's venv. Euler on the flow schedule of a MiniMaxH3SigmaShift
model (ModelSamplingAV + CONST, `simple` scheduler) or, with --shift 0, on the
checkpoint's own PDD grid: the arithmetic of comfy/k_diffusion sample_euler
and CONST, with the model fed bf16(x) and its output rounded to BF16 as
ModelBase.apply_model / MiniMaxH3ImageModel do. Fixed noise and Qwen-like
context; no text encoder or VAE. Saves every step's model output and the
final latent.
"""
import argparse
import json
import os
import statistics
import sys
import time

ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--ckpt", required=True)
ap.add_argument("--layers", type=int, default=50)
ap.add_argument("--latent", type=int, default=128, help="latent H=W; 128 = 2048x2048")
ap.add_argument("--txt", type=int, default=256)
ap.add_argument("--steps", type=int, default=2)
ap.add_argument("--shift", type=float, default=12.0, help="0: the checkpoint's PDD grid (stock 6-step)")
ap.add_argument("--seed", type=int, default=0)
ap.add_argument("--w4a16", action="store_true", help="BF16 activations (dequantized weights): the 4-bit-activation-free yardstick")
ap.add_argument("--attn-bf16", action="store_true", help="ComfyUI's default attention instead of the checkpoint's comfy_kitchen_int8")
ap.add_argument("--out", required=True)
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402
from safetensors import safe_open  # noqa: E402

import comfy.ldm.minimax.model as hm  # noqa: E402
import comfy.model_sampling as ms  # noqa: E402
import comfy.ops  # noqa: E402
import comfy.samplers as cs  # noqa: E402

with safe_open(a.ckpt, "pt", device="cpu") as f:
    config = json.loads(f.metadata()["config"])["transformer"]
sd = {}
with safe_open(a.ckpt, "pt", device="cuda") as f:
    for key in f.keys():
        if key.startswith("blocks.") and int(key.split(".")[1]) >= a.layers:
            continue
        value = f.get_tensor(key)
        if key.endswith((".comfy_quant", ".attn.comfy_attention.config")):
            value = value.cpu()
        sd[key] = value
model = hm.MiniMaxH3ImageModel(
    num_layers=a.layers, adaln_curve_grid=1025, time_embed_dim=8,
    pdd_sigmas=config["pdd_sigmas"], pdd_steps=int(config["pdd_steps"]),
    dtype=torch.bfloat16, device="cuda",
    operations=comfy.ops.mixed_precision_ops(compute_dtype=torch.bfloat16, full_precision_mm=a.w4a16),
)
print(model.load_state_dict(sd, strict=True))
del sd
model.requires_grad_(False)
model.eval()
if a.attn_bf16:
    _attention = hm.optimized_attention

    def _bf16_attention(*args, preferred_attention=None, **kw):
        return _attention(*args, **kw)
    hm.optimized_attention = _bf16_attention

if a.shift:
    class Sampling(ms.ModelSamplingAV, ms.CONST):
        pass
    sampling = Sampling(None)
    sampling.set_parameters(shift=a.shift, audio_shift=3.0)
    sigmas = cs.simple_scheduler(sampling, a.steps)
else:
    sigmas = torch.tensor(config["pdd_sigmas"], dtype=torch.float32)
print("sigmas", sigmas.tolist())

g = torch.Generator().manual_seed(a.seed)
noise = torch.randn(1, 24, 1, a.latent, a.latent, generator=g)
context = torch.randn(1, a.txt, 5120, generator=g) * 3.0
layout = hm.PackedLayout(a.txt, 1, a.latent, a.latent, 0, refs=[])
payload = {"layout": layout, "refs": [], "cond_video_latents": []}
options = {"sample_sigmas": sigmas.cuda()}
ctx = context.cuda().bfloat16()

x = noise.cuda() * sigmas[0]  # CONST.noise_scaling with an empty latent
outs, times = [], []
with torch.inference_mode():
    for i in range(len(sigmas) - 1):
        s, s_next = float(sigmas[i]), float(sigmas[i + 1])
        torch.cuda.synchronize()
        t0 = time.monotonic()
        out = model(x.bfloat16(), torch.tensor([s * 1000.0], device="cuda"), ctx,
                    transformer_options=options, minimax_payload=payload).float()
        torch.cuda.synchronize()
        times.append(time.monotonic() - t0)
        outs.append(out.cpu().numpy())
        denoised = x - out * s
        d = (x - denoised) / s
        x = x + d * (s_next - s)
        print(f"step {i}: sigma {s:.6f} -> {s_next:.6f}  {times[-1] * 1e3:.0f} ms  out std {out.std().item():.4f}")
print(f"sampling: {sum(times):.2f} s ({len(times)} steps, median {statistics.median(times) * 1e3:.0f} ms)")
np.savez(a.out, noise=noise.numpy(), context=context.numpy(), sigmas=sigmas.numpy(),
         outs=np.stack(outs), final=x.cpu().numpy(), position_ids=layout.position_ids.numpy())
print("saved", a.out)
