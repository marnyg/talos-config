#!/usr/bin/env python3
"""Where Comfy's H3 Image DiT forward spends its time, per CUDA kernel.

Run with ComfyUI's venv. Builds the first --layers blocks from a checkpoint
(the W4A8 or a mixed/NVFP4 one), runs the quantized path at a real shape and
prints torch.profiler's kernel table grouped into projections / attention /
the rest, scaled to the full 50 blocks. The MAX side is micro_w4a8.py and
profile_ops.py.
"""
import argparse
import json
import os
import statistics
import sys

ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/diffusion_models/minimax_h3_image_pruned_w4a8.safetensors"))
ap.add_argument("--layers", type=int, default=4)
ap.add_argument("--latent", type=int, default=128, help="latent H=W; 128 = 2048x2048")
ap.add_argument("--txt", type=int, default=256)
ap.add_argument("--runs", type=int, default=5)
ap.add_argument("--top", type=int, default=25)
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import torch  # noqa: E402
from safetensors import safe_open  # noqa: E402
from torch.profiler import ProfilerActivity, profile  # noqa: E402

import comfy.ldm.minimax.model as hm  # noqa: E402
import comfy.ops  # noqa: E402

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

ops = comfy.ops.mixed_precision_ops(compute_dtype=torch.bfloat16, full_precision_mm=False)
model = hm.MiniMaxH3ImageModel(
    num_layers=a.layers, adaln_curve_grid=1025, time_embed_dim=8,
    pdd_sigmas=config["pdd_sigmas"], pdd_steps=int(config["pdd_steps"]),
    dtype=torch.bfloat16, device="cuda", operations=ops,
)
print(model.load_state_dict(sd, strict=True))
model.requires_grad_(False)
model.eval()
formats = {getattr(m, "quant_format", None) for m in model.modules()} - {None}
attn = {str(getattr(m, "attention_method", getattr(m, "comfy_attention", None)))
        for m in model.modules() if m.__class__.__name__.endswith("Attention")}
print("quant formats", formats, "attention", attn)

g = torch.Generator().manual_seed(0)
x = torch.randn(1, 24, 1, a.latent, a.latent, generator=g).cuda().bfloat16()
context = (torch.randn(1, a.txt, 5120, generator=g) * 3.0).cuda().bfloat16()
layout = hm.PackedLayout(a.txt, 1, a.latent, a.latent, 0, refs=[])
payload = {"layout": layout, "refs": [], "cond_video_latents": []}
options = {"sample_sigmas": torch.tensor(config["pdd_sigmas"], device="cuda")}
t = torch.tensor([750.0], device="cuda")


def fwd():
    return model(x, t, context, transformer_options=options, minimax_payload=payload)


with torch.inference_mode():
    for _ in range(2):
        fwd()
    torch.cuda.synchronize()
    times = []
    for _ in range(a.runs):
        s, e = torch.cuda.Event(True), torch.cuda.Event(True)
        s.record()
        fwd()
        e.record()
        e.synchronize()
        times.append(s.elapsed_time(e))
    with profile(activities=[ProfilerActivity.CUDA]) as prof:
        fwd()
        torch.cuda.synchronize()

med = statistics.median(times)
tokens = a.txt + (a.latent // 2) ** 2
print(f"{a.layers} blocks, {tokens} tokens: forward median {med:.1f} ms "
      f"-> ~{med / a.layers:.2f} ms/block, ~{med / a.layers * 50:.0f} ms for 50 (refiner etc. not scaled)")

kernels = {}
for ev in prof.key_averages():
    if ev.device_type.name == "CUDA" or getattr(ev, "self_device_time_total", 0):
        us = getattr(ev, "self_device_time_total", None) or ev.self_cuda_time_total
        if us:
            kernels[ev.key] = (us, ev.count)
total = sum(us for us, _ in kernels.values())


def group(name):
    n = name.lower()
    if any(s in n for s in ("attn", "attention", "flash", "fmha", "sage")):
        return "attention"
    if any(s in n for s in ("gemm", "mma", "matmul", "cutlass", "int8", "fp4", "nvfp4", "quant", "rotat",
                            "hadamard", "sm90", "sm100", "sm120", "cublas")):
        return "projection/quant"
    return "other"


groups = {}
for name, (us, _) in kernels.items():
    groups[group(name)] = groups.get(group(name), 0) + us
print(f"profiled one forward: {total / 1e3:.1f} ms of kernels")
for k, us in sorted(groups.items(), key=lambda kv: -kv[1]):
    print(f"  {k:18} {us / 1e3:8.2f} ms  {us / total * 100:5.1f}%  ~{us / 1e3 / a.layers:.2f} ms/block")
print(f"top {a.top} kernels:")
for name, (us, count) in sorted(kernels.items(), key=lambda kv: -kv[1][0])[:a.top]:
    print(f"  {us / 1e3:8.2f} ms  x{count:<4} [{group(name)[:4]}] {name[:110]}")
