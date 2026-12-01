"""ComfyUI NVFP4 checkpoint tensors -> MAX conventions, shared by max-krea2
and max-h3 (each imports it by putting this directory on sys.path).

Comfy stores an NVFP4 linear as `weight` (uint8 [N, K/2], two E2M1 codes a
byte, high nibble first), `weight_scale` (E4M3 [N, K/16] in the cuBLAS/TCGEN
tile order [N/128, K/64, 32, 4, 4], flattened) and `weight_scale_2` (FP32
scalar). MAX wants the low nibble first. The scales go one of two ways:

- "rank5": the same bytes as the rank-5 tensor MAX's
  dynamic_block_scaled_matmul takes (checked byte for byte against
  block_scales_interleave). Calling block_scales_interleave on a bound
  weight instead makes MAX keep a second copy of every layer's scales.
- "row-major": true [N, K/16] order, for kernels that index a scale by
  (row, column) - max-krea2's W4A16 dequantization kernels.

Nothing is dequantized or widened.
"""
from __future__ import annotations

import numpy as np
from max.driver import Buffer
from max.dtype import DType
from max.graph.weights import WeightData


def swap_nibbles(value: WeightData) -> WeightData:
    packed = value.to_buffer().view(DType.uint8).to_numpy()
    swapped = ((packed << np.uint8(4)) | (packed >> np.uint8(4))).astype(np.uint8)
    return WeightData(np.ascontiguousarray(swapped), value.name, value.dtype, value.shape)


def _tiles(name: str, value: WeightData) -> np.ndarray:
    rows, cols = map(int, value.shape)
    if rows % 128 or cols % 4:
        raise ValueError(f"NVFP4 scale shape is not 128x4 aligned: {name}: {value.shape}")
    return value.to_buffer().view(DType.uint8).to_numpy().reshape(rows // 128, cols // 4, 32, 4, 4)


def scales_rank5(name: str, value: WeightData) -> WeightData:
    tiles = np.ascontiguousarray(_tiles(name, value))
    return WeightData(Buffer.from_numpy(tiles).view(value.dtype, tiles.shape), value.name, value.dtype, tiles.shape)


def scales_row_major(name: str, value: WeightData) -> WeightData:
    rows, cols = map(int, value.shape)
    plain = np.ascontiguousarray(_tiles(name, value).transpose(0, 3, 2, 1, 4).reshape(rows, cols))
    return WeightData(Buffer.from_numpy(plain).view(value.dtype, (rows, cols)), value.name, value.dtype, value.shape)


def prepare(name: str, value: WeightData, scales: str) -> WeightData:
    """One checkpoint tensor; `scales` is "rank5" or "row-major". Tensors
    that are not NVFP4 codes or block scales pass through unchanged."""
    if name.endswith(".weight") and value.dtype == DType.uint8:
        return swap_nibbles(value)
    if name.endswith(".weight_scale") and value.dtype == DType.float8_e4m3fn:
        return {"rank5": scales_rank5, "row-major": scales_row_major}[scales](name, value)
    return value
