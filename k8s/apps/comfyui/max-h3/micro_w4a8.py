#!/usr/bin/env python3
"""Time the W4A8 projection stages on real H3 weights at any row count.

test_w4a8.py proves the stages correct at M=64 against Comfy. This script
answers where a DiT block's time goes at a real sequence length: it runs one
block's four projections (or one named layer) on synthetic activations and
reports each stage separately. `--save`/`--compare` check a kernel change
bit-for-bit against an earlier run of the same command.
"""
import argparse
import os
import statistics
import time
import zlib
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import load_weights

KERNELS = Path(__file__).parent / "kernels"
BF16 = DType.bfloat16
FP32 = DType.float32
BLOCK_LAYERS = ("attn.qkv_proj", "attn.out_proj", "mlp.fc1", "mlp.fc2")

ap = argparse.ArgumentParser()
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/diffusion_models/minimax_h3_image_pruned_w4a8.safetensors"))
ap.add_argument("--layer", action="append",
                help="e.g. blocks.0.mlp.fc1; default: the four projections of blocks.0")
ap.add_argument("--rows", type=int, default=320, help="sequence length M")
ap.add_argument("--stage", choices=("full", "linear", "prep"), action="append",
                help="full = rotate+quantize+MMA, linear = MMA only, prep = rotate+quantize")
ap.add_argument("--runs", type=int, default=30)
ap.add_argument("--save", help="write every full-stage output to this .npz")
ap.add_argument("--compare", help="require bit equality with a --save file")
a = ap.parse_args()
layers = a.layer or [f"blocks.0.{name}" for name in BLOCK_LAYERS]
stages = a.stage or ["prep", "linear", "full"]
weights = load_weights([Path(a.ckpt)])
dev = Accelerator()
M = a.rows


def custom(name, values, types):
    return F.custom(name, device=dev, values=values, out_types=types)


class Stage(Module[..., Tensor]):
    def __init__(self, stage: str, k: int, n: int) -> None:
        self.stage, self.k, self.n = stage, k, n

    def prep(self, x):
        return custom("h3_convrot_quant", [x.cast(BF16)], [
            TensorType(DType.int8, [M, self.k], dev), TensorType(FP32, [M], dev)])

    def forward(self, *args):
        if self.stage == "prep":
            return self.prep(args[0])[0]
        if self.stage == "linear":
            xq, xs, w, s, cb, channel = args
        else:
            x, w, s, cb, channel = args
            xq, xs = self.prep(x)
        out = custom("h3_w4a8_linear", [xq, xs, w, s, cb, channel],
                     [TensorType(BF16, [M, self.n], dev)])[0]
        # NumPy has no BF16, and a cast outside the graph needs MAX's eager
        # compile pool; `full` therefore times one extra M x N cast.
        return out.cast(FP32) if self.stage == "full" else out


def gpu(value):
    if isinstance(value, np.ndarray):
        value = np.ascontiguousarray(value)
    return Tensor.from_dlpack(value).to(dev)


def measure(run, inputs):
    for _ in range(3):
        result = run(*inputs)
    dev.synchronize()
    times = []
    for _ in range(a.runs):
        result = None
        t0 = time.perf_counter()
        result = run(*inputs)
        dev.synchronize()
        times.append((time.perf_counter() - t0) * 1e3)
    return result, statistics.median(times), min(times)


saved = {}
expected = np.load(a.compare) if a.compare else None
totals = dict.fromkeys(stages, 0.0)
for layer in layers:
    # Seeded by name, so any --layer subset reproduces the same activations.
    rng = np.random.default_rng(zlib.crc32(layer.encode()))
    packed = [weights[f"{layer}.{suffix}"].data() for suffix in
              ("weight", "weight_s_rel", "weight_codebook", "weight_s_channel")]
    n, k = int(packed[0].shape[0]), int(packed[0].shape[1]) * 2
    x = rng.standard_normal((M, k), dtype=np.float32) * 2.0
    weight_types = (
        TensorType(DType.int8, [n, k // 2], dev),
        TensorType(DType.float8_e4m3fn, [n, k // 16], dev),
        TensorType(FP32, [16], dev),
        TensorType(FP32, [n], dev),
    )
    weight_inputs = [gpu(value) for value in packed]
    report = [f"{layer} M={M} K={k} N={n}:"]
    quantized = None
    for stage in ("prep", "linear", "full"):
        if stage not in stages and not (stage == "prep" and "linear" in stages):
            continue
        if stage == "prep":
            types = (TensorType(FP32, [M, k], dev),)
            inputs = [gpu(x)]
        elif stage == "linear":
            types = (TensorType(DType.int8, [M, k], dev), TensorType(FP32, [M], dev), *weight_types)
            inputs = [*quantized, *weight_inputs]
        else:
            types = (TensorType(FP32, [M, k], dev), *weight_types)
            inputs = [gpu(x), *weight_inputs]
        with F.lazy():
            model = Stage(stage, k, n)
        if stage == "prep":
            # Second graph returns both outputs so `linear` can consume them.
            class Both(Stage):
                def forward(self, x):
                    return self.prep(x)
            with F.lazy():
                both = Both(stage, k, n)
            quantized = list(both.compile(*types, custom_extensions=[KERNELS])(*inputs))
            if stage not in stages:
                continue
        run = model.compile(*types, custom_extensions=[KERNELS])
        result, median, best = measure(run, inputs)
        totals[stage] += median
        report.append(f"{stage} {median:.3f} ms (min {best:.3f})")
        if stage == "full":
            got = result.to_numpy()
            saved[layer] = got
            if expected is not None:
                np.testing.assert_array_equal(got, expected[layer])
                report.append("bit-exact vs --compare")
    print("  ".join(report), flush=True)
print("total:", "  ".join(f"{stage} {value:.3f} ms" for stage, value in totals.items()))
if a.save:
    np.savez(a.save, **saved)
