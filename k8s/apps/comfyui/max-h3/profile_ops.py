#!/usr/bin/env python3
"""Time one H3 DiT block's pieces on MAX at a real sequence length.

The MAX side of comfy_profile.py: NVFP4 projections on real block-0
weights (micro_w4a8.py covers W4A8), flash attention, and q/k norm + RoPE.
Each piece is its own graph; synthetic activations, timings only.
"""
import argparse
import os
import statistics
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator, Buffer
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import load_weights
from max.pipelines.lib.bfloat16_utils import float32_to_bfloat16_as_uint16

import h3

ap = argparse.ArgumentParser()
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/diffusion_models/MiniMax-H3-Image-ComfyUI-NVFP4.safetensors"))
ap.add_argument("--rows", type=int, default=4352)
ap.add_argument("--runs", type=int, default=20)
ap.add_argument("--only", action="append", help="proj | attn | rope")
ap.add_argument("--unit", action="store_true", help="NVFP4 with unit activation scale (no amax pass)")
a = ap.parse_args()
dev = Accelerator()
M = a.rows
only = set(a.only or ["proj", "attn", "rope"])


def gpu(array):
    return Tensor.from_dlpack(np.ascontiguousarray(array)).to(dev)


def gpu_bf16(array):
    """BF16 device tensor without an eager cast (that needs a compile pool)."""
    bits = float32_to_bfloat16_as_uint16(np.ascontiguousarray(array, dtype=np.float32))
    return Tensor(storage=Buffer.from_numpy(bits).to(dev).view(DType.bfloat16, bits.shape))


def measure(run, inputs):
    for _ in range(3):
        out = run(*inputs)
    dev.synchronize()
    times = []
    for _ in range(a.runs):
        out = None
        t0 = time.perf_counter()
        out = run(*inputs)
        dev.synchronize()
        times.append((time.perf_counter() - t0) * 1e3)
    return statistics.median(times), min(times)


class Sum(Module[..., Tensor]):
    """Wrap a piece; reduce to a scalar so the result copy costs nothing."""

    def __init__(self, fn) -> None:
        self.fn = fn

    def forward(self, *xs):
        return F.mean(self.fn(*xs).cast(DType.float32))


rng = np.random.default_rng(0)
total = 0.0
if "proj" in only:
    weights = load_weights([Path(a.ckpt)])
    for name in ("attn.qkv_proj", "attn.out_proj", "mlp.fc1", "mlp.fc2"):
        key = f"blocks.0.{name}"
        n, k = (int(d) for d in weights[f"{key}.weight"].data().shape)
        k *= 2
        with F.lazy():
            lin = h3.NVFP4Linear(k, n, global_scale=not a.unit)
            model = Sum(lin)
            model.to(dev)
        sd = {f"fn.{s}": h3.prepare_nvfp4_weight(f"{key}.{s}", weights[f"{key}.{s}"].data())
              for s in ("weight", "weight_scale", "weight_scale_2")}
        run = model.compile(TensorType(DType.bfloat16, [M, k], dev), weights=sd,
                            custom_extensions=[h3.KERNELS])
        x = gpu_bf16(rng.standard_normal((M, k), dtype=np.float32))
        med, best = measure(run, [x])
        total += med
        print(f"nvfp4 {name:14} M={M} K={k} N={n}: {med:.3f} ms (min {best:.3f})  "
              f"{2 * M * k * n / med / 1e9:.0f} TFLOPS", flush=True)

if "attn" in only:
    def attn(q, k, v):
        return h3.flash_attention_gpu(q, k, v, mask_variant=h3.MHAMaskVariant.NULL_MASK,
                                      scale=(1.0 / h3.HEAD_DIM) ** 0.5)
    with F.lazy():
        model = Sum(attn)
    t = TensorType(DType.bfloat16, [1, M, h3.HEADS, h3.HEAD_DIM], dev)
    run = model.compile(t, t, t)
    qkv = [gpu_bf16(rng.standard_normal((1, M, h3.HEADS, h3.HEAD_DIM), dtype=np.float32))
           for _ in range(3)]
    med, best = measure(run, qkv)
    total += med
    flops = 4 * M * M * h3.HEAD_DIM * h3.HEADS
    print(f"flash attention bf16 [1,{M},{h3.HEADS},{h3.HEAD_DIM}]: {med:.3f} ms (min {best:.3f})  "
          f"{flops / med / 1e9:.0f} TFLOPS", flush=True)

if "rope" in only:
    def rope(q, k, cos, sin):
        q, k = h3.apply_rope(q, cos, sin), h3.apply_rope(k, cos, sin)
        return q + k  # keep both alive

    with F.lazy():
        model = Sum(rope)
    t = TensorType(DType.bfloat16, [1, M, h3.HEADS, h3.HEAD_DIM], dev)
    c = TensorType(DType.float32, [M, h3.ROPE_HALF], dev)
    run = model.compile(t, t, c, c)
    ins = [gpu_bf16(rng.standard_normal((1, M, h3.HEADS, h3.HEAD_DIM), dtype=np.float32))
           for _ in range(2)] + [gpu(rng.standard_normal((M, h3.ROPE_HALF), dtype=np.float32)) for _ in range(2)]
    med, best = measure(run, ins)
    total += med
    print(f"q/k RoPE (graph ops, + one add): {med:.3f} ms (min {best:.3f})", flush=True)

print(f"sum of measured pieces: {total:.2f} ms/block")
