#!/usr/bin/env python3
"""The per-forward dequant kernels must equal the elementwise ones bit for bit.

`krea2_*_dequant` are one-line-per-weight `foreach` ops and serve as the
reference; `krea2_*_dequant_rt` are the table-driven kernels the full model
runs every forward. Compared over whole real layers, including the sign of
zero.
"""
import os
import sys
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import load_weights

import krea2

MODELS = Path(os.path.expanduser("~/disks/1TB-2024/ai/models/diffusion_models"))
BF16 = DType.bfloat16
which = sys.argv[1] if len(sys.argv) >= 2 else ""
layers = sys.argv[2:] or ["blocks.0.attn.wk", "blocks.3.attn.wo", "blocks.27.mlp.down"]
if which not in ("nvfp4", "fp8"):
    raise SystemExit(f"usage: {sys.argv[0]} nvfp4|fp8 [layer ...]")
ckpt = "krea2_turbo_nvfp4.safetensors" if which == "nvfp4" else "krea2_turbo_fp8_scaled.safetensors"
weights = load_weights([MODELS / ckpt])
dev = Accelerator()


class Both(Module[[Tensor], tuple[Tensor, Tensor]]):
    def __init__(self, n: int, k: int) -> None:
        self.n, self.k = n, k
        if which == "nvfp4":
            self.lin = krea2.RuntimeDequantNVFP4Linear(k, n)
        else:
            self.lin = krea2.RuntimeDequantFP8Linear(k, n)

    def forward(self, anchor: Tensor) -> tuple[Tensor, Tensor]:
        lin, out = self.lin, [TensorType(BF16, [self.n, self.k], dev)]
        if which == "nvfp4":
            values = [lin.weight, lin.weight_scale, F.reshape(lin.weight_scale_2, [1])]
        else:
            values = [lin.weight, F.reshape(lin.weight_scale, [1])]
        reference = F.custom(f"krea2_{which}_dequant", device=dev, values=values, out_types=out)[0]
        runtime = F.custom(f"krea2_{which}_dequant_rt", device=dev,
                           values=[*values, anchor.cast(BF16)], out_types=out)[0]
        return reference.cast(DType.float32), runtime.cast(DType.float32)


for layer in layers:
    sd = {}
    suffixes = ("weight", "weight_scale", "weight_scale_2") if which == "nvfp4" else ("weight", "weight_scale")
    for suffix in suffixes:
        value = weights[f"{layer}.{suffix}"].data()
        sd[f"lin.{suffix}"] = krea2.prepare_nvfp4_weight(f"{layer}.{suffix}", value) if which == "nvfp4" else value
    n, k = (int(d) for d in sd["lin.weight"].shape)
    if which == "nvfp4":
        k *= 2
    with F.lazy():
        model = Both(n, k)
        model.to(dev)
    run = model.compile(TensorType(DType.float32, [1, 1], dev), weights=sd,
                        custom_extensions=[krea2.KERNELS])
    anchor = Tensor.from_dlpack(np.zeros((1, 1), dtype=np.float32)).to(dev)
    t0 = time.monotonic()
    reference, runtime = (t.to_numpy() for t in run(anchor))
    elapsed = time.monotonic() - t0
    same = np.array_equal(reference.view(np.uint32), runtime.view(np.uint32))
    print(f"{which} {layer} [{n}x{k}]: {'bit-exact' if same else 'MISMATCH'}, "
          f"{int((reference.view(np.uint32) != runtime.view(np.uint32)).sum())} differing, "
          f"{np.count_nonzero(reference)} nonzero ({elapsed:.2f}s)")
    assert same
print("PASS", which)
