#!/usr/bin/env python3
"""h3_attn_prep + h3_int8_attention against MAX's BF16 flash attention and an
FP32 NumPy reference, and timing, at H3's shape (56 heads x 128).

Synthetic q/k/v with what makes INT8 attention hard: a few outlier
channels, a shared key offset (what the K-mean shift removes) and scores
sharp enough that rows are far from uniform."""
import argparse
import statistics
import time

import numpy as np
from max.driver import Accelerator, Buffer
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor, TensorType
from max.pipelines.lib.bfloat16_utils import float32_to_bfloat16_as_uint16

import h3

ap = argparse.ArgumentParser()
ap.add_argument("--seq", type=int, default=4352)
ap.add_argument("--heads", type=int, default=56)
ap.add_argument("--runs", type=int, default=20)
ap.add_argument("--check-rows", type=int, default=256, help="rows checked against FP32 NumPy")
ap.add_argument("--load", help="real q/k/v .npz from comfy_dump_qkv.py instead of synthetic data")
ap.add_argument("--mode", type=int, default=0, help="kernel ablation: 1 QK only, 2 QK + softmax")
ap.add_argument("--save", help="write q, k, v, rows and the FP32 reference to this .npz (for comfy_attn.py)")
a = ap.parse_args()
S, H, D = a.seq, a.heads, 128
dev = Accelerator()
rng = np.random.default_rng(0)


def bf16(x):
    bits = float32_to_bfloat16_as_uint16(np.ascontiguousarray(x, dtype=np.float32))
    return Tensor(storage=Buffer.from_numpy(bits).to(dev).view(DType.bfloat16, bits.shape))


def to_f32(bits16):
    return (bits16.astype(np.uint32) << 16).view(np.float32)


chan = np.ones(D, np.float32)
chan[rng.choice(D, 6, replace=False)] = 6.0  # outlier channels
q = rng.standard_normal((1, S, H, D), dtype=np.float32) * chan * 1.5
k = rng.standard_normal((1, S, H, D), dtype=np.float32) * chan * 1.5 + rng.standard_normal((1, 1, H, D)).astype(np.float32) * 3
v = rng.standard_normal((1, S, H, D), dtype=np.float32) * chan
if a.load:
    _d = np.load(a.load)
    q, k, v = _d["q"], _d["k"], _d["v"]
    S, H = q.shape[1], q.shape[2]
# round to bf16 once so every path sees the same inputs
q, k, v = (to_f32(float32_to_bfloat16_as_uint16(x)) for x in (q, k, v))
SP = (S + 63) // 64 * 64


class Int8Attn(Module[..., Tensor]):
    def forward(self, q, k, v):
        return h3.int8_attention(q, k, v, mode=a.mode)


class Prep(Module[..., Tensor]):
    def forward(self, q, k, v):
        seq, heads = S, H
        outs = F.custom("h3_attn_prep", device=q.device, values=[q, k, v], out_types=[
            TensorType(DType.int8, [heads, seq, D], q.device), TensorType(DType.float32, [heads, seq], q.device),
            TensorType(DType.int8, [heads, SP, D], q.device), TensorType(DType.float32, [heads, SP], q.device),
            TensorType(DType.int8, [heads, D, SP], q.device), TensorType(DType.float32, [heads, D], q.device),
            TensorType(DType.float32, [heads, D], q.device),
            TensorType(DType.float32, [heads, (seq + 127) // 128, 2, D], q.device)])
        return outs[5]


class FlashAttn(Module[..., Tensor]):
    def forward(self, q, k, v):
        out = h3.flash_attention_gpu(q, k, v, mask_variant=h3.MHAMaskVariant.NULL_MASK, scale=D ** -0.5)
        return F.reshape(out, [S, H * D])


t = TensorType(DType.bfloat16, [1, S, H, D], dev)
runs = {}
for name, cls in (("int8", Int8Attn), ("int8 prep", Prep), ("bf16 flash", FlashAttn)):
    with F.lazy():
        m = cls()
    runs[name] = m.compile(t, t, t, custom_extensions=[h3.KERNELS])
ins = [bf16(x) for x in (q, k, v)]
outs = {}
for name, run in runs.items():
    for _ in range(3):
        out = run(*ins)
    dev.synchronize()
    times = []
    for _ in range(a.runs):
        out = None
        t0 = time.perf_counter()
        out = run(*ins)
        dev.synchronize()
        times.append((time.perf_counter() - t0) * 1e3)
    print(f"{name:10} [1,{S},{H},{D}]: {statistics.median(times):.3f} ms (min {min(times):.3f})", flush=True)
    if name == "int8 prep":
        continue
    raw = out.driver_tensor.to(__import__("max.driver", fromlist=["CPU"]).CPU()).view(DType.uint16, (S, H * D)).to_numpy()
    outs[name] = to_f32(raw).reshape(S, H, D)

rows = rng.choice(S, min(a.check_rows, S), replace=False)
ref = np.empty((len(rows), H, D), np.float32)
for hh in range(H):
    sc = (q[0, rows, hh] @ k[0, :, hh].T) * D ** -0.5
    p = np.exp(sc - sc.max(axis=1, keepdims=True))
    ref[:, hh] = (p / p.sum(axis=1, keepdims=True)) @ v[0, :, hh]


def metrics(x, y):
    return (f"cosine {float((x * y).sum() / np.linalg.norm(x) / np.linalg.norm(y)):.6f} "
            f"rel-L2 {np.linalg.norm(x - y) / np.linalg.norm(y):.5f}")


for name, out in outs.items():
    print(f"{name:10} vs FP32 NumPy ({len(rows)} rows): {metrics(out[rows], ref)}")
print(f"int8 vs bf16 flash (all rows): {metrics(outs['int8'], outs['bf16 flash'])}")
if a.save:
    np.savez(a.save, q=q, k=k, v=v, rows=rows, ref=ref)
