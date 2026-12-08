"""Qwen3-VL-32B's vision tower, streamed: a picture in the prompt of H3's
text tower (text.py `encode_edit`, talos-config-e6rx.20).

../max-common/qwen3vl_vision.py's tower with its weights as graph inputs:
one block is compiled and the 27 run through it, each uploaded as the
checkpoint stores it (BF16, views of the mmap) and cast to FP32 in the
graph, the same way text.py runs the language model's layers. Resident and
in FP32 the tower is 2.2 GB, which the card does not have beside the DiT;
this way it holds one block (61 MB in FP32) and the activations, and the
host holds nothing but page cache. Four graphs: the patch embedding, a
block, the merger and DeepStack's merger (run three times).
"""
from __future__ import annotations

import time
from pathlib import Path

import numpy as np
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import load_weights

import qwen3vl_vision as vision  # ../max-common, on the path once text.py or h3.py is imported
import stream

BF16, FP32 = DType.bfloat16, DType.float32


class Graph(Module[..., Tensor]):
    """`inputs` FP32 activations, then `shapes` BF16 weights; fn(*activations, *weights as FP32)."""

    def __init__(self, fn, inputs: list[list], shapes: list[list[int]]) -> None:
        self.fn, self.inputs, self.shapes = fn, inputs, shapes

    def input_types(self, device) -> tuple[TensorType, ...]:
        return (*(TensorType(FP32, shape, device) for shape in self.inputs),
                *(TensorType(BF16, shape, device) for shape in self.shapes))

    def forward(self, *args: Tensor) -> Tensor:
        n = len(self.inputs)
        return self.fn(*args[:n], *(w.cast(FP32) for w in args[n:]))


class StreamedVisionTower:
    """`encode` as qwen3vl_vision.VisionTower's."""

    def __init__(self, ckpt: Path, dev, size: str = "32b", out: int = 5120, prefix: str = "visual.") -> None:
        t0 = time.monotonic()
        dim, hidden, depth, self.taps = vision.CONFIGS[size]
        self.dev, self.head_dim = dev, dim // vision.HEADS
        self._checkpoint = weights = load_weights([Path(ckpt)])  # keeps the mmap the views point into

        def bits(key: str, shape=None) -> tuple[np.ndarray, DType]:
            data = weights[prefix + key].data()
            if data.dtype != BF16:
                raise NotImplementedError(f"{prefix}{key} is {data.dtype}: the tower's exact product wants BF16 weights")
            raw = data.to_buffer().view(DType.uint16).to_numpy()
            return raw.reshape(shape or [int(d) for d in data.shape]), BF16

        def group(base: str, keys) -> list[tuple[np.ndarray, DType]]:
            return [bits(base + key) for key in keys]

        table = bits("pos_embed.weight")[0]
        self.positions = (table.astype(np.uint32) << 16).view(np.float32)
        # Conv3d over one 2 x 16 x 16 patch: a linear layer
        embed = [[bits("patch_embed.proj.weight", [dim, vision.PATCH_DIM]), bits("patch_embed.proj.bias")]]
        blocks = [group(f"blocks.{i}.", vision.BLOCK_KEYS) for i in range(depth)]
        mergers = [group("merger.", vision.MERGER_KEYS)]
        deep = [group(f"deepstack_merger_list.{i}.", vision.MERGER_KEYS) for i in range(len(self.taps))]
        self.embed, self.blocks, self.merger, self.deep = (
            stream.BlockWeights(b, dev) for b in (embed, blocks, mergers, deep))
        half, merged = self.head_dim // 2, dim * vision.MERGE * vision.MERGE
        tokens = ["tokens", dim]

        def shapes(block) -> list[list[int]]:
            return [list(a.shape) for a, _ in block]

        parts = (
            Graph(lambda patches, positions, w, b: vision.linear(patches, w, b) + positions,
                  [["tokens", vision.PATCH_DIM], tokens], shapes(embed[0])),
            Graph(lambda x, cos, sin, *w: vision.block(x, F.unsqueeze(cos, 1), F.unsqueeze(sin, 1), dim, *w),
                  [tokens, ["tokens", half], ["tokens", half]], shapes(blocks[0])),
            Graph(lambda x, *w: vision.merger(x, False, merged, *w), [tokens], shapes(mergers[0])),
            Graph(lambda x, *w: vision.merger(x, True, merged, *w), [tokens], shapes(deep[0])),
        )
        with F.lazy():
            for part in parts:
                part.to(dev)
        self.run_embed, self.run_block, self.run_merger, self.run_deep = (
            part.compile(*part.input_types(dev)) for part in parts)
        print(f"vision tower ({size}: {depth} blocks of {dim}, "
              f"{sum(w.bytes for w in (self.embed, self.blocks, self.merger, self.deep)) / 2**30:.1f} GiB streamed) "
              f"ready in {time.monotonic() - t0:.1f}s", flush=True)

    def _run(self, graph, weights: stream.BlockWeights, i: int, *inputs):
        out = graph(*inputs, *weights.device(i))
        # As in text.py: what an execution held is reusable after the second synchronize.
        self.dev.synchronize()
        self.dev.synchronize()
        return out

    def encode(self, image: np.ndarray) -> tuple[np.ndarray, np.ndarray, tuple[int, int]]:
        """Float image [H, W, 3] in [0, 1] -> (the image's rows for the language
        model [n, out], DeepStack's [3, n, out], the patch grid (gh, gw)); n = gh/2 * gw/2."""
        patches, (gh, gw) = vision.patchify(image)
        cos, sin = vision.rope_tables(gh, gw, self.head_dim)
        patches, positions, cos, sin = (
            stream.upload(np.ascontiguousarray(a, dtype=np.float32), FP32, self.dev)
            for a in (patches, vision.position_embeddings(self.positions, gh, gw), cos, sin))
        x = self._run(self.run_embed, self.embed, 0, patches, positions)
        del patches, positions
        deep = []
        for i in range(len(self.blocks)):
            x = self._run(self.run_block, self.blocks, i, x, cos, sin)
            if i in self.taps:
                deep.append(self._run(self.run_deep, self.deep, self.taps.index(i), x).to_numpy())
        merged = self._run(self.run_merger, self.merger, 0, x).to_numpy()
        return merged, np.stack(deep), (gh, gw)
