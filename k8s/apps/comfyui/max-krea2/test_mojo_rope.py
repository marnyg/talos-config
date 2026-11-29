#!/usr/bin/env python3
"""The fused RoPE kernel must equal the graph's BF16 RoPE bit for bit."""
import numpy as np
from max.driver import Accelerator
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor, TensorType

import krea2

BF16, FP32 = DType.bfloat16, DType.float32
dev = Accelerator()
for length, heads in ((320, 48), (4352, 12)):
    class Both(Module[..., tuple[Tensor, Tensor]]):
        def forward(self, x: Tensor, cos: Tensor, sin: Tensor) -> tuple[Tensor, Tensor]:
            x = x.cast(BF16)
            return (krea2.apply_rope_graph(x, cos, sin).cast(FP32),
                    krea2.apply_rope(x, cos, sin).cast(FP32))

    with F.lazy():
        model = Both()
    run = model.compile(
        TensorType(FP32, [1, length, heads, krea2.HEAD_DIM], dev),
        TensorType(FP32, [length, krea2.HEAD_DIM // 2], dev),
        TensorType(FP32, [length, krea2.HEAD_DIM // 2], dev),
        custom_extensions=[krea2.KERNELS],
    )
    rng = np.random.default_rng(length)
    x = rng.standard_normal((1, length, heads, krea2.HEAD_DIM), dtype=np.float32) * 3
    cos, sin = krea2.rope_tables(length - 256, 16, 16) if length == 320 else krea2.rope_tables(256, 64, 64)
    graph, kernel = (t.to_numpy() for t in run(*(Tensor.from_dlpack(v).to(dev) for v in (x, cos, sin))))
    same = np.array_equal(graph.view(np.uint32), kernel.view(np.uint32))
    print(f"L={length} H={heads}: {'bit-exact' if same else 'MISMATCH'}, "
          f"{int((graph != kernel).sum())} of {graph.size} differ")
    assert same
print("PASS rope")
