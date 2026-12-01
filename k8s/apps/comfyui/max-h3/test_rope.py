#!/usr/bin/env python3
"""h3_qk_norm_rope against the graph's q_norm/k_norm + apply_rope, and timing."""
import statistics
import time

import numpy as np
from max.driver import CPU, Accelerator, Buffer
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor, TensorType
from max.pipelines.lib.bfloat16_utils import float32_to_bfloat16_as_uint16

import h3

S, H, D = 4352, h3.HEADS, h3.HEAD_DIM
dev = Accelerator()
rng = np.random.default_rng(0)


def bf16(x):
    bits = float32_to_bfloat16_as_uint16(np.ascontiguousarray(x, dtype=np.float32))
    return Tensor(storage=Buffer.from_numpy(bits).to(dev).view(DType.bfloat16, bits.shape))


class Graph(Module[..., tuple[Tensor, Tensor]]):
    def forward(self, qkv, qw, kw, cos, sin):
        q, k, _ = F.chunk(qkv, 3, axis=-1)
        q = h3.rms_norm(F.reshape(q, [1, S, H, D]), qw, 1e-5)
        k = h3.rms_norm(F.reshape(k, [1, S, H, D]), kw, 1e-5)
        return h3.apply_rope(q, cos, sin), h3.apply_rope(k, cos, sin)


class Fused(Module[..., tuple[Tensor, Tensor]]):
    def forward(self, qkv, qw, kw, cos, sin):
        return h3.qk_norm_rope(qkv, qw, kw, cos, sin)


types = (TensorType(DType.bfloat16, [S, 3 * H * D], dev), TensorType(DType.bfloat16, [D], dev),
         TensorType(DType.bfloat16, [D], dev), TensorType(DType.float32, [S, 48], dev),
         TensorType(DType.float32, [S, 48], dev))
ang = rng.uniform(0, 60, (S, 48)).astype(np.float32)
ins = [bf16(rng.standard_normal((S, 3 * H * D), dtype=np.float32) * 3), bf16(rng.uniform(0.5, 2, D)),
       bf16(rng.uniform(0.5, 2, D)), Tensor.from_dlpack(np.cos(ang)).to(dev), Tensor.from_dlpack(np.sin(ang)).to(dev)]
res = {}
for name, cls in (("graph", Graph), ("fused", Fused)):
    with F.lazy():
        m = cls()
    run = m.compile(*types, custom_extensions=[h3.KERNELS])
    for _ in range(3):
        out = run(*ins)
    dev.synchronize()
    times = []
    for _ in range(20):
        out = None
        t0 = time.perf_counter()
        out = run(*ins)
        dev.synchronize()
        times.append((time.perf_counter() - t0) * 1e3)
    res[name] = [t.driver_tensor.to(CPU()).view(DType.uint16, (S * H * D,)).to_numpy() for t in out]
    print(f"{name}: {statistics.median(times):.3f} ms")
for i, n in enumerate("qk"):
    g, f = res["graph"][i], res["fused"][i]
    gf = (g.astype(np.uint32) << 16).view(np.float32)
    ff = (f.astype(np.uint32) << 16).view(np.float32)
    print(f"{n}: bit-identical {np.mean(g == f):.6f}, max |d| {np.abs(gf - ff).max():.4g}, rel-L2 {np.linalg.norm(gf - ff) / np.linalg.norm(gf):.2e}")
