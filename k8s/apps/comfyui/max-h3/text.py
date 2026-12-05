"""MiniMax H3 text conditioning on MAX: the Qwen3-VL-32B text tower.

A port of ComfyUI v0.45.5 comfy/text_encoders/minimax.py for a text-only
prompt: the raw prompt tokens (Qwen2 BPE, no chat template, no special
tokens) through the first 50 layers of Qwen3-VL-32B; the conditioning is
the last layer's output, unnormalized, [1, tokens, 5120]. Text-only
positions are equal on the three MRoPE axes, so the interleaved MRoPE is
plain 1D RoPE (theta 5e6). The vision tower and DeepStack are not ported:
no reference images.

The checkpoint is NVFP4 with full-precision matmuls (W4A16): a projection
is `x @ dequant(W).T`, o_proj and down_proj with their AWQ
`pre_quant_scale` on the input. The token table is INT8 with a scale per
row and stays on the host.

**The tower never sits on the GPU.** It is 12.8 GiB packed and the DiT
leaves 0.75 GiB at 2048^2, so one layer is compiled with its weights as
inputs and the 50 layers stream through it (stream.py): a PCIe copy of the
whole tower per prompt (~17 GiB/s here), each BF16 weight alive for one
GEMM. A layer is three graphs run four times (attention, the MLP's gate and
up projections, its down projection) with a synchronize after each: memory
freed inside one execution is reusable only after the next synchronize, so
as one graph a layer held all ~1 GiB of its dequantized weights at once,
and that does not fit beside a resident DiT (h3_worker.py). Nor does it take host memory of its own: the layers are views of the
checkpoint's mmap, uploaded as stored (kernels/h3_text.mojo dequantizes
ComfyUI's layout), so the tower lives in the page cache and is re-read
from disk if the cache was needed for something else. The GEMM with the
transpose folded in is max-krea2's `krea2_matmul_bt`.

talos-config-e6rx.12.
"""
from __future__ import annotations

import math
import os
import time
from pathlib import Path

import numpy as np
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.nn.norm.rms_norm import rms_norm
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import load_weights

import stream

BF16, FP32, U8, FP8 = DType.bfloat16, DType.float32, DType.uint8, DType.float8_e4m3fn
HERE = Path(__file__).resolve().parent
KERNELS = [HERE / "kernels", HERE.parent / "max-krea2" / "kernels"]
TOKENIZER_DIR = Path(os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI/comfy/text_encoders/qwen25_tokenizer"))
HIDDEN, FFN = 5120, 25600
HEADS, KV_HEADS, HEAD_DIM = 64, 8, 128
EPS = 1e-6
ROPE_THETA = 5000000.0
PAD = 151643
# comfy/text_encoders/minimax.py: ids fixed by the released FL2VA/Ref2VA tokenizer
EXTRA_TOKENS = ["<d>", "</d>", "<|cutoff|>", "<|lyrics_start|>", "<|lyrics_end|>",
                "<|caption_start|>", "<|caption_end|>"]

# (name, out, in, has pre_quant_scale) in graph-input order.
PROJECTIONS = (
    ("self_attn.q_proj", HEADS * HEAD_DIM, HIDDEN, False),
    ("self_attn.k_proj", KV_HEADS * HEAD_DIM, HIDDEN, False),
    ("self_attn.v_proj", KV_HEADS * HEAD_DIM, HIDDEN, False),
    ("self_attn.o_proj", HIDDEN, HEADS * HEAD_DIM, True),
    ("mlp.gate_proj", FFN, HIDDEN, False),
    ("mlp.up_proj", FFN, HIDDEN, False),
    ("mlp.down_proj", HIDDEN, FFN, True),
)
NORMS = (("input_layernorm.weight", HIDDEN), ("self_attn.q_norm.weight", HEAD_DIM),
         ("self_attn.k_norm.weight", HEAD_DIM), ("post_attention_layernorm.weight", HIDDEN))


def layer_inputs() -> list[tuple[str, DType, list[int]]]:
    """One layer's weight inputs: (checkpoint suffix, dtype, shape)."""
    out = [(name, BF16, [dim]) for name, dim in NORMS]
    for name, n, k, pre in PROJECTIONS:
        if pre:
            out.append((f"{name}.pre_quant_scale", BF16, [k]))
        out += [(f"{name}.weight", U8, [n, k // 2]), (f"{name}.weight_scale", FP8, [n, k // 16]),
                (f"{name}.weight_scale_2", FP32, [1])]
    return out


def _linear(x: Tensor, weight: Tensor, scale: Tensor, scale_2: Tensor, after: Tensor) -> Tensor:
    """x @ dequant(W).T. `after` is the dequantization's never-read anchor
    input: any tensor computed before this projection may run, which orders
    the projections so that one BF16 weight is alive at a time."""
    w = F.custom(
        "h3_nvfp4_dequant_native", device=x.device, values=[weight, scale, scale_2, after[:1, :1]],
        out_types=[TensorType(BF16, [weight.shape[0], x.shape[1]], x.device)],
    )[0]
    return F.custom("krea2_matmul_bt", device=x.device, values=[x, w],
                    out_types=[TensorType(BF16, [x.shape[0], weight.shape[0]], x.device)])[0]


def _rope(x: Tensor, cos: Tensor, sin: Tensor) -> Tensor:
    """Split-half RoPE over the whole head: x [S, heads, 128] FP32, cos/sin [S, 64]."""
    half = HEAD_DIM // 2
    cos = F.reshape(cos, [x.shape[0], 1, half])
    sin = F.reshape(sin, [x.shape[0], 1, half])
    first, second = x[..., :half], x[..., half:]
    return F.concat([first * cos - second * sin, first * sin + second * cos], axis=-1)


# Positions in layer_inputs() of each graph's weights.
ATTENTION_WEIGHTS = (0, 1, 2, *range(4, 17))  # in/q/k norms, then q, k, v, o_pre, o
GATE_WEIGHTS = (3, 17, 18, 19)                # post-attention norm, then the projection
UP_WEIGHTS = (3, 20, 21, 22)
DOWN_WEIGHTS = (23, 24, 25, 26)               # down_pre, down


def _types(device, positions) -> tuple[TensorType, ...]:
    inputs = layer_inputs()
    return tuple(TensorType(inputs[i][1], inputs[i][2], device) for i in positions)


class Attention(Module[..., Tensor]):
    """A Qwen3 decoder layer's attention half: x -> x + o_proj(attention)."""

    def input_types(self, device) -> tuple[TensorType, ...]:
        return (
            TensorType(BF16, ["seq", HIDDEN], device),
            TensorType(FP32, ["seq", HEAD_DIM // 2], device),
            TensorType(FP32, ["seq", HEAD_DIM // 2], device),
            TensorType(FP32, ["seq", "seq"], device),  # additive causal mask
        ) + _types(device, ATTENTION_WEIGHTS)

    def forward(self, x: Tensor, cos: Tensor, sin: Tensor, mask: Tensor, *w: Tensor) -> Tensor:
        in_norm, q_norm, k_norm = w[:3]
        q_w, k_w, v_w = w[3:6], w[6:9], w[9:12]
        o_pre, o_w = w[12], w[13:16]
        seq = x.shape[0]
        group = HEADS // KV_HEADS

        h = rms_norm(x, in_norm, EPS)
        q = _linear(h, *q_w, after=h)
        k = _linear(h, *k_w, after=q)
        v = _linear(h, *v_w, after=k)
        q = rms_norm(F.reshape(q, [seq, HEADS, HEAD_DIM]), q_norm, EPS).cast(FP32)
        k = rms_norm(F.reshape(k, [seq, KV_HEADS, HEAD_DIM]), k_norm, EPS).cast(FP32)
        q, k = _rope(q, cos, sin), _rope(k, cos, sin)
        # Grouped-query attention in FP32: query head h reads key/value head h // 8.
        q = F.reshape(F.permute(q, [1, 0, 2]), [KV_HEADS, group, seq, HEAD_DIM])
        k = F.broadcast_to(F.reshape(F.permute(k, [1, 2, 0]), [KV_HEADS, 1, HEAD_DIM, seq]),
                           [KV_HEADS, group, HEAD_DIM, seq])
        v = F.broadcast_to(F.reshape(F.permute(F.reshape(v, [seq, KV_HEADS, HEAD_DIM]).cast(FP32), [1, 0, 2]),
                                     [KV_HEADS, 1, seq, HEAD_DIM]), [KV_HEADS, group, seq, HEAD_DIM])
        p = F.softmax((q @ k) * math.sqrt(1.0 / HEAD_DIM) + mask, axis=-1)
        attn = F.reshape(F.permute(F.reshape(p @ v, [HEADS, seq, HEAD_DIM]), [1, 0, 2]), [seq, HEADS * HEAD_DIM])
        attn = attn.cast(BF16)
        return x + _linear(attn * o_pre, *o_w, after=attn)


class MlpIn(Module[..., Tensor]):
    """gate_proj or up_proj of the post-attention norm: the same graph, run
    once with each projection's weights."""

    def input_types(self, device) -> tuple[TensorType, ...]:
        return (TensorType(BF16, ["seq", HIDDEN], device),) + _types(device, GATE_WEIGHTS)

    def forward(self, x: Tensor, post_norm: Tensor, *w: Tensor) -> Tensor:
        h = rms_norm(x, post_norm, EPS)
        return _linear(h, *w, after=h)


class MlpOut(Module[..., tuple[Tensor, Tensor]]):
    """x + down_proj(silu(gate) * up), and the same in FP32 for the host (an
    eager cast would compile a graph)."""

    def input_types(self, device) -> tuple[TensorType, ...]:
        return (
            TensorType(BF16, ["seq", HIDDEN], device),
            TensorType(BF16, ["seq", FFN], device),
            TensorType(BF16, ["seq", FFN], device),
        ) + _types(device, DOWN_WEIGHTS)

    def forward(self, x: Tensor, gate: Tensor, up: Tensor, down_pre: Tensor, *w: Tensor) -> tuple[Tensor, Tensor]:
        x = x + _linear((F.silu(gate) * up) * down_pre, *w, after=up)
        return x, x.cast(FP32)


def rope_tables(seq: int) -> tuple[np.ndarray, np.ndarray]:
    """llama.precompute_freqs_cis for positions 0..seq-1, in float32 as torch does."""
    inv_freq = np.float32(1.0) / np.power(
        np.float32(ROPE_THETA), np.arange(0, HEAD_DIM, 2, dtype=np.float32) / np.float32(HEAD_DIM))
    freqs = np.arange(seq, dtype=np.float32)[:, None] * inv_freq[None, :]
    return np.cos(freqs).astype(np.float32), np.sin(freqs).astype(np.float32)


class TextEncoder:
    def __init__(self, ckpt: Path, dev, layers: int = 50, resident: bool = False,
                 tokenizer_dir: Path = TOKENIZER_DIR) -> None:
        from transformers import Qwen2Tokenizer

        t0 = time.monotonic()
        self.dev = dev
        self.tokenizer = Qwen2Tokenizer.from_pretrained(str(tokenizer_dir))
        self.tokenizer.add_special_tokens({"additional_special_tokens": EXTRA_TOKENS})
        self._checkpoint = weights = load_weights([Path(ckpt)])  # keeps the mmap the views point into

        def view(key: str, raw: DType, shape: list[int]) -> np.ndarray:
            buffer = weights[key].data().to_buffer()
            return (buffer if buffer.dtype == raw else buffer.view(raw)).to_numpy().reshape(shape)

        self.embed = view("model.embed_tokens.weight", DType.int8, [-1, HIDDEN])
        self.embed_scale = np.array(view("model.embed_tokens.weight_scale", FP32, [-1, 1]))
        blocks = [[(view(f"model.layers.{i}.{name}", {BF16: DType.uint16, FP8: U8}.get(dtype, dtype), shape), dtype)
                   for name, dtype, shape in layer_inputs()] for i in range(layers)]
        self.weights = stream.BlockWeights(blocks, dev, resident=resident)
        with F.lazy():
            parts = Attention(), MlpIn(), MlpOut()
            for part in parts:
                part.to(dev)
        self.attention, self.mlp_in, self.mlp_out = (
            part.compile(*part.input_types(dev), custom_extensions=KERNELS) for part in parts)
        self.times: dict[str, float] = {}
        print(f"text encoder ({layers} layers, {self.weights.bytes / 2**30:.1f} GiB "
              f"{'resident' if resident else 'streamed'}) ready in {time.monotonic() - t0:.1f}s", flush=True)

    def _run(self, graph, layer: int, positions, *inputs):
        out = graph(*inputs, *self.weights.device(layer, positions))
        # The first synchronize waits for the execution, which is what lets
        # go of its weights and temporaries; they are reusable after another.
        self.dev.synchronize()
        self.dev.synchronize()
        return out

    def tokenize(self, prompt: str) -> list[int]:
        """ComfyUI's SDTokenizer with weights disabled: escaped parentheses
        become plain, the text is tokenized whole, an empty prompt is one pad."""
        text = prompt.replace("\\)", ")").replace("\\(", "(")
        return self.tokenizer(text)["input_ids"] or [PAD]

    def embed_rows(self, ids: list[int]) -> np.ndarray:
        idx = np.asarray(ids, dtype=np.int64)
        return self.embed[idx].astype(np.float32) * self.embed_scale[idx].astype(np.float32)

    def encode_ids(self, ids: list[int], tap=None) -> np.ndarray:
        """Token ids -> conditioning [1, tokens, 5120] float32. tap(i, x) gets
        every layer's output as an FP32 device tensor."""
        t0 = time.monotonic()
        seq = len(ids)
        cos, sin = rope_tables(seq)
        mask = np.triu(np.full((seq, seq), np.finfo(np.float32).min / 4, dtype=np.float32), 1)
        fixed = [stream.upload(a, FP32, self.dev) for a in (cos, sin, mask)]
        x = stream.upload(stream.bf16_bits(self.embed_rows(ids)), BF16, self.dev)
        for i in range(len(self.weights)):
            x = self._run(self.attention, i, ATTENTION_WEIGHTS, x, *fixed)
            gate = self._run(self.mlp_in, i, GATE_WEIGHTS, x)
            up = self._run(self.mlp_in, i, UP_WEIGHTS, x)
            x, x32 = self._run(self.mlp_out, i, DOWN_WEIGHTS, x, gate, up)
            del gate, up
            if tap is not None:
                tap(i, x32)
        out = x32.to_numpy()[None]
        self.times["encode"] = time.monotonic() - t0
        return out

    def encode(self, prompt: str) -> np.ndarray:
        return self.encode_ids(self.tokenize(prompt))
