"""Block weights as graph inputs, held on the host and uploaded when used.

The H3 Image DiT leaves under 1 GiB of a 16 GB card at 2048^2. The VAE
decoder (0.8 GB) and the Qwen3-VL-32B text tower (13 GiB packed) therefore
do not sit on the GPU: each is a stack of identical blocks, so one block is
compiled with its weights as *inputs* and the stack runs by uploading one
block's weights at a time (`BlockWeights.device`). The GPU then holds one
block, not the model; the price is a PCIe copy of the weights per run.
`resident=True` uploads everything once instead (a card with room).

talos-config-e6rx.12.
"""
from __future__ import annotations

import ctypes
import os
import threading

import numpy as np
from max.driver import Buffer
from max.dtype import DType
from max.experimental.tensor import Tensor


def bf16_bits(x: np.ndarray) -> np.ndarray:
    """float -> BF16 bit patterns (uint16), round to nearest even."""
    bits = np.ascontiguousarray(x, dtype=np.float32).view(np.uint32)
    return ((bits + (((bits >> 16) & 1) + 0x7FFF)) >> 16).astype(np.uint16)


def upload(raw: np.ndarray, dtype: DType, dev) -> Tensor:
    """Host bytes (uint8 / uint16 bit patterns / float32 / int64) -> a device
    tensor of `dtype` with the array's shape. No conversion: `dtype` only
    renames same-width bits (uint16 -> bfloat16, uint8 -> float8_e4m3fn)."""
    buf = Buffer.from_numpy(np.ascontiguousarray(raw))
    if buf.dtype != dtype:
        buf = buf.view(dtype, raw.shape)
    return Tensor.from_dlpack(buf).to(dev)


def prefetch(path, chunk: int = 64 << 20) -> threading.Thread:
    """Bring a checkpoint into the page cache from a background thread.

    The loaders read through an mmap, and their page faults fetch a cold
    file at ~100 MB/s from a SATA SSD that does 237 MB/s sequentially. This
    reads ahead of them: sendfile to /dev/null is the kernel's sequential
    read path without a copy, so a file already in the cache costs ~1 s."""
    def run() -> None:
        try:
            with open(path, "rb", buffering=0) as f, open(os.devnull, "wb", buffering=0) as null:
                os.posix_fadvise(f.fileno(), 0, 0, os.POSIX_FADV_SEQUENTIAL)
                offset = 0
                while (sent := os.sendfile(null.fileno(), f.fileno(), offset, chunk)) > 0:
                    offset += sent
        except OSError:
            pass

    thread = threading.Thread(target=run, daemon=True)
    thread.start()
    return thread


def forget(path) -> int:
    """Unmap this process's resident pages of a read-only mmapped checkpoint;
    returns the bytes of address space covered.

    Once a model is on the card, the pages its loader read stay mapped and
    referenced, and the kernel then prefers to evict any other file's
    cache, e.g. the text tower's 12.8 GiB the next prompt needs. Unmapped,
    they are ordinary page cache, evicted oldest first. Any later read of
    the mapping faults its pages back in."""
    libc = ctypes.CDLL(None, use_errno=True)
    real, covered = os.path.realpath(path), 0
    with open("/proc/self/maps") as maps:
        for line in maps:
            parts = line.split(None, 5)
            if len(parts) == 6 and parts[5].rstrip("\n") == real and parts[1].startswith("r-"):
                start, end = (int(x, 16) for x in parts[0].split("-"))
                if libc.madvise(ctypes.c_void_p(start), ctypes.c_size_t(end - start), 4) == 0:  # MADV_DONTNEED
                    covered += end - start
    return covered


class BlockWeights:
    """`blocks[i]` is one block's inputs in graph order: (host array, dtype)."""

    def __init__(self, blocks: list[list[tuple[np.ndarray, DType]]], dev, resident: bool = False) -> None:
        self.blocks, self.dev = blocks, dev
        self.bytes = sum(a.nbytes for block in blocks for a, _ in block)
        self._device = [self._upload(i) for i in range(len(blocks))] if resident else None

    def __len__(self) -> int:
        return len(self.blocks)

    def _upload(self, i: int, positions=None) -> list[Tensor]:
        block = self.blocks[i]
        return [upload(*block[j], self.dev) for j in (range(len(block)) if positions is None else positions)]

    def device(self, i: int, positions=None) -> list[Tensor]:
        """Block i's inputs on the device, or only those at `positions`."""
        if self._device is None:
            return self._upload(i, positions)
        return self._device[i] if positions is None else [self._device[i][j] for j in positions]
