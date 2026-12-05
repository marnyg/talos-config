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

`swapped_checkpoint` stores a checkpoint once with the nibbles already in
MAX's order. The swap otherwise makes a host copy of every code tensor
(9 GiB for H3 Image), and MAX keeps what it was given for as long as the
model lives; from the stored copy the weights are views of the file's
mmap, which the kernel can drop and read back.
"""
from __future__ import annotations

import hashlib
import json
import os
import shutil
import struct
from pathlib import Path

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


def prepare(name: str, value: WeightData, scales: str, swapped: bool = False) -> WeightData:
    """One checkpoint tensor; `scales` is "rank5" or "row-major". Tensors
    that are not NVFP4 codes or block scales pass through unchanged.
    `swapped`: the checkpoint is a `swapped_checkpoint`, its codes already
    low nibble first."""
    if name.endswith(".weight") and value.dtype == DType.uint8:
        return value if swapped else swap_nibbles(value)
    if name.endswith(".weight_scale") and value.dtype == DType.float8_e4m3fn:
        return {"rank5": scales_rank5, "row-major": scales_row_major}[scales](name, value)
    return value


def swapped_checkpoint(ckpt: Path, cache_dir: Path, log=print, chunk: int = 64 << 20) -> Path:
    """The path of a copy of safetensors file `ckpt` in `cache_dir` whose
    NVFP4 code tensors (uint8 `*.weight`, the ones `prepare` swaps) are
    stored low nibble first; written on first use and whenever `ckpt`
    changes (path, size or mtime). Same header and layout, so everything
    else reads as from the original. Raises OSError when `cache_dir` has
    no room for it, ValueError when the file has no such tensors."""
    ckpt = Path(ckpt).resolve()
    stat = ckpt.stat()
    tag = hashlib.sha256(f"{ckpt}:{stat.st_size}:{stat.st_mtime_ns}".encode()).hexdigest()[:12]
    out = Path(cache_dir) / f"{ckpt.stem}.swapped-{tag}.safetensors"
    if out.exists() and out.stat().st_size == stat.st_size:
        return out
    with open(ckpt, "rb") as f:
        (header_size,) = struct.unpack("<Q", f.read(8))
        header = json.loads(f.read(header_size))
    base = 8 + header_size
    spans = sorted((base + v["data_offsets"][0], base + v["data_offsets"][1]) for k, v in header.items()
                   if k != "__metadata__" and v["dtype"] == "U8" and k.endswith(".weight"))
    if not spans:
        raise ValueError(f"{ckpt.name} has no NVFP4 code tensors")
    out.parent.mkdir(parents=True, exist_ok=True)
    for stale in out.parent.glob(f"{ckpt.stem}.swapped-*"):
        stale.unlink()
    if shutil.disk_usage(out.parent).free < stat.st_size + (8 << 30):
        raise OSError(f"no room in {out.parent} for a {stat.st_size / 2**30:.1f} GiB nibble-swapped copy of {ckpt.name}")
    log(f"storing {ckpt.name} nibble-swapped in {out.parent} (once; {stat.st_size / 2**30:.1f} GiB, {len(spans)} tensors)")
    tmp = out.with_name(out.name + ".tmp")
    buf = bytearray(chunk)
    with open(ckpt, "rb", buffering=0) as src, open(tmp, "wb", buffering=0) as dst:
        os.posix_fadvise(src.fileno(), 0, 0, os.POSIX_FADV_SEQUENTIAL)
        pos = 0

        def copy(end: int, swap: bool) -> None:
            nonlocal pos
            while pos < end:
                view = memoryview(buf)[:min(chunk, end - pos)]
                got = src.readinto(view)
                if not got:
                    raise OSError(f"{ckpt} is shorter than its header says")
                part = np.frombuffer(view[:got], dtype=np.uint8)
                dst.write(((part << np.uint8(4)) | (part >> np.uint8(4))) if swap else part)
                pos += got

        for start, end in spans:
            copy(start, False)
            copy(end, True)
        copy(stat.st_size, False)
        os.fsync(dst.fileno())
        os.posix_fadvise(src.fileno(), 0, 0, os.POSIX_FADV_DONTNEED)  # the original is not read again
    os.replace(tmp, out)
    return out


def checkpoint(ckpt: Path, cache_dir: Path | None, log=print) -> tuple[Path, bool]:
    """(file to load, whether it is a swapped copy): the `swapped_checkpoint`
    when `cache_dir` is given and it can be had, else `ckpt` as it is."""
    if cache_dir is not None:
        try:
            return swapped_checkpoint(ckpt, cache_dir, log), True
        except (OSError, ValueError) as e:
            log(f"loading {Path(ckpt).name} as it is: {e}")
    return Path(ckpt), False
