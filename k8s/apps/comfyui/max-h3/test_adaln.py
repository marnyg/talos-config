#!/usr/bin/env python3
"""The AdaLN kernels against the per-token graph ops they replace.

Real `adaln_proj` weights from a ref_dump.py export, a random mix of all six
table rows (two time levels x three modalities) and row magnitudes from 1e-3
to 1e5, the range the residual stream covers by mid-depth. Both kernels must
match the graph expressions bit for bit.
"""
import argparse
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import load_weights

import h3

BF16, FP32 = DType.bfloat16, DType.float32
ap = argparse.ArgumentParser()
ap.add_argument("--weights", default="/tmp/h3-unquantized-50.safetensors")
ap.add_argument("--blocks", type=int, nargs="*", default=[0, 1, 24, 49])
ap.add_argument("--rows", type=int, default=384)
a = ap.parse_args()
weights = load_weights([Path(a.weights)])
table_host = np.array(weights["adaln_t_table"].data().to_buffer().to_numpy(), copy=True)
dev = Accelerator()
S = a.rows


class Both(Module[..., tuple[Tensor, ...]]):
    def __init__(self) -> None:
        self.adaln_proj = h3.AdaLNProj(6, 3)

    def forward(self, x: Tensor, y: Tensor, t_emb: Tensor, rows: Tensor) -> tuple[Tensor, ...]:
        x, y = x.cast(BF16), y.cast(BF16)
        table = self.adaln_proj(t_emb)
        chunks = [F.gather(v, rows, axis=0).cast(BF16) for v in F.chunk(table, 6, axis=-1)]
        graph_affine = x * (1.0 + chunks[1]) + chunks[0]
        graph_gated = x + y * chunks[2]
        return (graph_affine.cast(FP32), h3.adaln_affine(x, table, rows, scale=1, shift=0).cast(FP32),
                graph_gated.cast(FP32), h3.adaln_gated_add(x, y, table, rows, gate=2).cast(FP32))


rng = np.random.default_rng(0)
# Residual-stream magnitudes grow with depth; sweep them per row.
magnitude = np.exp(rng.uniform(np.log(1e-3), np.log(1e5), size=(S, 1))).astype(np.float32)
x = rng.standard_normal((S, h3.HIDDEN), dtype=np.float32) * magnitude
y = rng.standard_normal((S, h3.HIDDEN), dtype=np.float32) * magnitude[::-1]
t_emb = h3.adaln_curve(table_host, [0.25, 0.999])
rows = rng.integers(0, 6, size=S, dtype=np.int64)
for block in a.blocks:
    sd = {f"adaln_proj.linear.{name}": weights[f"blocks.{block}.adaln_proj.linear.{name}"].data()
          for name in ("weight", "bias")}
    with F.lazy():
        model = Both()
        model.to(dev)
    run = model.compile(
        TensorType(FP32, [S, h3.HIDDEN], dev), TensorType(FP32, [S, h3.HIDDEN], dev),
        TensorType(FP32, [2, 8], dev), TensorType(DType.int64, [S], dev),
        weights=sd, custom_extensions=[h3.KERNELS],
    )
    graph_affine, affine, graph_gated, gated = (
        t.to_numpy() for t in run(*(Tensor.from_dlpack(v).to(dev) for v in (x, y, t_emb, rows))))
    report = [f"blocks.{block}:"]
    for name, graph, kernel in (("affine", graph_affine, affine), ("gated_add", graph_gated, gated)):
        differ = graph.view(np.uint32) != kernel.view(np.uint32)
        report.append(f"{name} {int(differ.sum())}/{differ.size} differ")
        if differ.any():
            i = tuple(np.argwhere(differ)[0])
            report.append(f"(first at {i}: graph {graph[i]!r} kernel {kernel[i]!r})")
    print("  ".join(report))
    assert "(first at" not in " ".join(report), "AdaLN kernel differs from the graph ops"
print("PASS adaln")
