#!/usr/bin/env python3
"""Comfy's NVFP4 activation quantization on hard inputs, for test_nvfp4_quant.py.

Run with ComfyUI's venv. Rows of 16-value blocks whose magnitudes span
1e-4..1e3, so E4M3 block scales both saturate and go subnormal.
"""
import os
import sys

sys.argv = sys.argv[:1]
sys.path.insert(0, os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
import numpy as np  # noqa: E402
import torch  # noqa: E402

import comfy.quant_ops as qo  # noqa: E402

out = {}
for name, (m, k) in {"a": (4352, 5376), "b": (320, 14336), "c": (100, 7168)}.items():
    g = torch.Generator().manual_seed(m)
    mag = 10 ** (torch.rand(m, k // 16, 1, generator=g) * 7 - 4)
    x = (torch.randn(m, k // 16, 16, generator=g) * mag).reshape(m, k).cuda().bfloat16()
    q, params = qo.TensorCoreNVFP4Layout.quantize(x)
    out[f"{name}_x"] = x.float().cpu().numpy()
    out[f"{name}_g"] = params.scale.float().reshape(1).cpu().numpy()
    out[f"{name}_q"] = q.cpu().numpy()  # high nibble first
    out[f"{name}_s"] = params.block_scale.view(torch.uint8).cpu().numpy()
    print(name, tuple(x.shape), "g", out[f"{name}_g"], "q", q.shape, "s", tuple(params.block_scale.shape))
np.savez("/tmp/h3-nvfp4-quant-ref.npz", **out)
