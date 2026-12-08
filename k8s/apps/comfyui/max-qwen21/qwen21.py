"""Qwen-Image 2.1 DiT on Modular MAX (module v3 API).

A port of ComfyUI's comfy/ldm/qwen_image21/model.py (v0.45.5): text to
image, and with `refs=1` an edit with one reference image (below); no
ControlNet, batch 1. Parameter names
follow the Comfy single-file checkpoints (the fused `img_mlp.gate_up` layout)
so a state dict maps straight on; `remap_keys` renames the two nn.Sequential
members.

The model is one stream of [text | image] rows through 32 blocks that share
one modulation. Text rows are a causal prefix modulated at t = 0: they attend
to earlier text only and do not depend on the step, the image rows attend to
everything. ComfyUI caches the prefix's K/V over a sampling run; here every
step runs the whole sequence in one graph (a second graph would hold a second
copy of the weights) and the text rows get their own causal attention.

How a projection runs is read from the checkpoint, per layer (`layer_kinds`):

- NVFP4 (uint8 codes): W4A4 on MAX's native block-scaled matmul behind
  max-h3's Comfy-exact activation quantizer (`NVFP4Linear`), or with
  `w4a16` max-krea2's per-forward dequantization + cuBLAS;
- FP8 (E4M3 + one scale): max-krea2's per-forward dequantization + cuBLAS;
- BF16: a plain Linear.

A reference image (`Qwen21DiT(refs=1)`, talos-config-e6rx.19) is its VAE
latent spliced into the text at the slot the text encoder reports: rows
[text | reference | text | image]. Reference rows are prefix rows as text is
(t = 0, never sampled) and see everything up to their own end; text behind
the reference sees it. Flash attention's causal mask has no offset, so those
few text rows go through `masked_attention` with a bias from the host.

The Mojo kernels are max-krea2's and max-h3's (`KERNELS`). The host computes
what the graph does not need to learn: latent rows, the sinusoid timestep
rows and the RoPE tables. Task talos-config-e6rx.13.
"""
from __future__ import annotations

import json
import math
import sys
from pathlib import Path
from typing import Any, NamedTuple

import numpy as np
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Linear, Module
from max.experimental.nn.common_layers.quant_ops import dynamic_block_scaled_matmul
from max.experimental.nn.norm.rms_norm import rms_norm
from max.experimental.nn.sequential import ModuleList
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import WeightData
from max.nn.attention.mask_config import MHAMaskVariant
from max.nn.kernels import flash_attention_gpu as _flash_attention_gpu
from max.pipelines.lib.bfloat16_utils import float32_to_bfloat16_as_uint16

HERE = Path(__file__).resolve().parent
sys.path.append(str(HERE.parent / "max-common"))
sys.path.append(str(HERE.parent / "max-krea2"))
import krea2  # noqa: E402  FP8/NVFP4 dequant linears, RoPE and GEMM kernels
import nvfp4  # noqa: E402  shared with max-krea2 and max-h3

flash_attention_gpu = F.functional(_flash_attention_gpu)

BF16 = DType.bfloat16
FP32 = DType.float32
KERNELS = [krea2.KERNELS, HERE.parent / "max-h3" / "kernels"]
DIM = 4096
HEADS = 32
HEAD_DIM = 128
MLP = 3 * DIM
IN_CHANNELS = 64
TEXT_DIM = 4096
TIME_DIM = 256
AXES = (16, 56, 56)  # RoPE dims per position axis (index, row, column)
EPS = 1e-6
NVFP4_RANGE = 448.0 * 6.0  # E4M3 max * E2M1 max
# checkpoint name -> attribute path here (nn.Sequential / ModuleList members)
SEQUENTIAL = {"modulation.1.": "modulation.", ".attn.to_out.0.": ".attn.to_out."}


def remap_key(key: str) -> str:
    for a, b in SEQUENTIAL.items():
        key = key.replace(a, b)
    return key


def layer_kinds(ckpt: Path) -> dict[str, str]:
    """{module path: "nvfp4" | "fp8" | "bf16"} from the safetensors header."""
    with open(ckpt, "rb") as f:
        header = json.loads(f.read(int.from_bytes(f.read(8), "little")))
    kinds = {"U8": "nvfp4", "F8_E4M3": "fp8", "BF16": "bf16"}
    out = {}
    for key, info in header.items():
        if key.endswith(".weight") and len(info["shape"]) == 2:
            if info["dtype"] not in kinds:
                raise ValueError(f"{Path(ckpt).name}: {key} is {info['dtype']}, not NVFP4, FP8 or BF16")
            out[remap_key(key)[:-len(".weight")]] = kinds[info["dtype"]]
    return out


class NVFP4Linear(Module[[Tensor], Tensor]):
    """NVFP4 W4A4 on [M, K] rows: max-h3's activation quantizer
    (kernels/h3_nvfp4.mojo, Comfy's dynamic per-tensor scale
    g = bf16(amax|x| / (448 * 6))), then MAX's native block-scaled matmul.
    `weight_scale_2` and g are applied after it in FP32, as Comfy's epilogue
    does. See max-h3/README.md "NVFP4 (W4A4)"."""

    weight: Tensor
    weight_scale: Tensor
    weight_scale_2: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim // 2], dtype=DType.uint8)
        self.weight_scale = Tensor.zeros(
            [out_dim // 128, in_dim // 64, 32, 4, 4], dtype=DType.float8_e4m3fn)
        self.weight_scale_2 = Tensor.zeros([], dtype=FP32)

    def forward(self, x: Tensor) -> Tensor:
        m, k = x.shape[0], x.shape[1]
        x = x.cast(BF16)
        g = F.custom("h3_nvfp4_scale", device=x.device, values=[x],
                     out_types=[TensorType(FP32, [1 + 1024], x.device)])[0]
        x_fp4, x_scales = F.custom(
            "h3_nvfp4_quant", device=x.device, values=[x, g],
            out_types=[
                TensorType(DType.uint8, [m, k // 2], x.device),
                TensorType(DType.float8_e4m3fn, [(m + 127) // 128, k // 64, 32, 4, 4], x.device),
            ],
        )
        y = dynamic_block_scaled_matmul(
            x_fp4, self.weight, x_scales, self.weight_scale,
            tensor_sf=1.0, sf_vector_size=16, out_type=BF16,
        )
        return (y.cast(FP32) * (self.weight_scale_2 * g[0])).cast(BF16)


def make_linear(in_dim: int, out_dim: int, kind: str, w4a16: bool = False) -> Module:
    if kind == "nvfp4":
        return krea2.RuntimeDequantNVFP4Linear(in_dim, out_dim) if w4a16 else NVFP4Linear(in_dim, out_dim)
    if kind == "fp8":
        return krea2.RuntimeDequantFP8Linear(in_dim, out_dim)
    if kind == "bf16":
        return Linear(in_dim, out_dim, bias=False)
    raise NotImplementedError(kind)


class RMSNorm(Module[[Tensor], Tensor]):
    weight: Tensor

    def __init__(self, dim: int) -> None:
        self.weight = Tensor.zeros([dim], dtype=BF16)

    def forward(self, x: Tensor) -> Tensor:
        return rms_norm(x, self.weight, EPS)


class ZeroCenteredRMSNorm(Module[[Tensor], Tensor]):
    """RMSNorm whose stored weight is scale - 1, applied in FP32."""

    weight: Tensor

    def __init__(self, dim: int) -> None:
        self.weight = Tensor.zeros([dim], dtype=BF16)

    def forward(self, x: Tensor) -> Tensor:
        return rms_norm(x, self.weight, EPS, weight_offset=1.0, multiply_before_cast=True)


def adaln(x: Tensor, scale: Tensor) -> Tensor:
    """LayerNorm(x) * (1 + scale), no affine and no shift; FP32 inside."""
    x = x.cast(FP32)
    x = x - F.mean(x, axis=-1)
    var = F.mean(x * x, axis=-1)
    return (x * F.rsqrt(var + EPS) * (1.0 + scale.cast(FP32))).cast(BF16)


class TextProjection(Module[[Tensor], Tensor]):
    def __init__(self, kinds: dict[str, str]) -> None:
        self.text_norm = ZeroCenteredRMSNorm(TEXT_DIM)
        self.in_layer = make_linear(TEXT_DIM, DIM, kinds["txt_in.in_layer"])
        self.out_layer = make_linear(DIM, DIM, kinds["txt_in.out_layer"])

    def forward(self, x: Tensor) -> Tensor:
        return self.out_layer(F.gelu(self.in_layer(self.text_norm(x)), approximate="tanh"))


class TimestepEmbedder(Module[[Tensor], Tensor]):
    def __init__(self, kinds: dict[str, str]) -> None:
        prefix = "time_text_embed.timestep_embedder."
        self.linear_1 = make_linear(TIME_DIM, DIM, kinds[prefix + "linear_1"])
        self.linear_2 = make_linear(DIM, DIM, kinds[prefix + "linear_2"])

    def forward(self, x: Tensor) -> Tensor:
        return self.linear_2(F.silu(self.linear_1(x)))


class TimestepProjEmbeddings(Module[[Tensor], Tensor]):
    def __init__(self, kinds: dict[str, str]) -> None:
        self.timestep_embedder = TimestepEmbedder(kinds)

    def forward(self, x: Tensor) -> Tensor:
        return self.timestep_embedder(x)


class Prefix(NamedTuple):
    """The rows in front of the target image: text, or with a reference
    text | reference | text (all Dims)."""
    text: Any                   # text rows in front (all of the text without a reference)
    ref: Any = None             # reference rows
    after: Any = None           # text rows behind the reference
    bias: Tensor | None = None  # [after, text + ref + after] added to their scores: 0 up to the row itself, else -inf

    @property
    def rows(self):
        return self.text if self.ref is None else self.text + self.ref + self.after


def masked_attention(q: Tensor, k: Tensor, v: Tensor, bias: Tensor, scale: float) -> Tensor:
    """q [1, n, H, D], k and v [1, m, H, D], bias [n, m] -> [1, n, H, D]:
    the scores as a matrix, for a mask flash attention does not have."""
    scores = F.permute(q[0], [1, 0, 2]) @ F.permute(k[0], [1, 2, 0])  # [H, n, m]
    weights = F.softmax(scores.cast(FP32) * scale + bias, axis=-1).cast(BF16)
    return F.unsqueeze(F.permute(weights @ F.permute(v[0], [1, 0, 2]), [1, 0, 2]), 0)


class Attention(Module[..., Tensor]):
    def __init__(self, prefix: str, kinds: dict[str, str], w4a16: bool) -> None:
        for name in ("to_q", "to_k", "to_v", "to_out"):
            setattr(self, name, make_linear(DIM, DIM, kinds[f"{prefix}.{name}"], w4a16))
        self.norm_q = RMSNorm(HEAD_DIM)
        self.norm_k = RMSNorm(HEAD_DIM)

    def forward(self, x: Tensor, prefix: Prefix, rope: tuple[Tensor, Tensor]) -> Tensor:
        seq, txt_len = x.shape[0], prefix.text
        q = F.reshape(self.to_q(x), [1, seq, HEADS, HEAD_DIM])
        k = F.reshape(self.to_k(x), [1, seq, HEADS, HEAD_DIM])
        v = F.reshape(self.to_v(x), [1, seq, HEADS, HEAD_DIM])
        q = krea2.apply_rope(self.norm_q(q), *rope)
        k = krea2.apply_rope(self.norm_k(k), *rope)
        scale = math.sqrt(1.0 / HEAD_DIM)
        # Block-causal: image rows see every key; text rows only earlier text.
        if prefix.ref is None:
            out = flash_attention_gpu(q, k, v, mask_variant=MHAMaskVariant.NULL_MASK, scale=scale)
        txt = flash_attention_gpu(q[:, :txt_len], k[:, :txt_len], v[:, :txt_len],
                                  mask_variant=MHAMaskVariant.CAUSAL_MASK, scale=scale)
        if prefix.ref is None:
            out = F.concat([txt, out[:, txt_len:]], axis=1)
            return self.to_out(F.reshape(out, [seq, DIM]))
        # text | reference | text | image: the reference sees up to its own
        # end, the text behind it up to each row, the image everything.
        end, rows = txt_len + prefix.ref, prefix.rows
        ref = flash_attention_gpu(q[:, txt_len:end], k[:, :end], v[:, :end],
                                  mask_variant=MHAMaskVariant.NULL_MASK, scale=scale)
        after = masked_attention(q[:, end:rows], k[:, :rows], v[:, :rows], prefix.bias, scale)
        img = flash_attention_gpu(q[:, rows:], k, v, mask_variant=MHAMaskVariant.NULL_MASK, scale=scale)
        out = F.rebind(F.concat([txt, ref, after, img], axis=1), [1, seq, HEADS, HEAD_DIM])
        return self.to_out(F.reshape(out, [seq, DIM]))


class SwiGLUFeedForward(Module[[Tensor], Tensor]):
    """`gate_up` is [gate; up] in one GEMM (the 265-tensor Comfy layout)."""

    def __init__(self, prefix: str, kinds: dict[str, str], w4a16: bool) -> None:
        self.gate_up = make_linear(DIM, 2 * MLP, kinds[f"{prefix}.gate_up"], w4a16)
        self.out = make_linear(MLP, DIM, kinds[f"{prefix}.out"], w4a16)

    def forward(self, x: Tensor) -> Tensor:
        gate, up = F.chunk(self.gate_up(x), 2, axis=-1)
        return self.out(F.silu(gate) * up)


class TransformerBlock(Module[..., Tensor]):
    def __init__(self, prefix: str, kinds: dict[str, str], w4a16: bool) -> None:
        self.attn = Attention(f"{prefix}.attn", kinds, w4a16)
        self.img_mlp = SwiGLUFeedForward(f"{prefix}.img_mlp", kinds, w4a16)

    def forward(self, x: Tensor, mod: tuple[Tensor, ...], prefix: Prefix, rope: tuple[Tensor, Tensor]) -> Tensor:
        scale1, gate1, scale2, gate2 = mod
        x = x + self.attn(adaln(x, scale1), prefix, rope) * gate1
        return x + self.img_mlp(adaln(x, scale2)) * gate2


class LastLayer(Module[..., Tensor]):
    def __init__(self, kinds: dict[str, str]) -> None:
        self.linear = make_linear(DIM, DIM, kinds["norm_out.linear"])

    def forward(self, x: Tensor, temb: Tensor) -> Tensor:
        return adaln(x, self.linear(F.silu(temb)))


class Qwen21DiT(Module[..., Tensor]):
    """`kinds` is `layer_kinds(checkpoint)`; `w4a16` runs the NVFP4 block
    projections weight-only (BF16 activations), for isolating W4A4 noise.
    `refs`: reference images in the sequence, 0 or 1 (a graph each)."""

    def __init__(self, kinds: dict[str, str], layers: int = 32, w4a16: bool = False, refs: int = 0) -> None:
        if refs not in (0, 1):
            raise NotImplementedError("one reference image at most")
        self.refs = refs
        self.lora_sizes: tuple[int, int] | None = None  # (A, B) flat input sizes once install_lora() ran
        self.img_in = make_linear(IN_CHANNELS, DIM, kinds["img_in"])
        self.txt_in = TextProjection(kinds)
        self.time_text_embed = TimestepProjEmbeddings(kinds)
        self.modulation = make_linear(DIM, 4 * DIM, kinds["modulation"])
        self.transformer_blocks = ModuleList(
            [TransformerBlock(f"transformer_blocks.{i}", kinds, w4a16) for i in range(layers)])
        self.norm_out = LastLayer(kinds)
        self.proj_out = make_linear(DIM, IN_CHANNELS, kinds["proj_out"])

    def input_types(self, device) -> tuple[TensorType, ...]:
        return (
            TensorType(FP32, ["img_len", IN_CHANNELS], device),   # latent rows, row-major
            TensorType(FP32, ["txt_len", TEXT_DIM], device),      # text encoder states
            TensorType(FP32, [2, TIME_DIM], device),              # sinusoid of [t, 0]
            TensorType(FP32, ["seq_len", HEAD_DIM // 2], device),  # rope cos, text then image
            TensorType(FP32, ["seq_len", HEAD_DIM // 2], device),  # rope sin
        ) + ((
            TensorType(FP32, ["ref_len", IN_CHANNELS], device),   # reference latent rows; `context` is the text in front
            TensorType(FP32, ["after_len", TEXT_DIM], device),    # text encoder states behind the reference
            TensorType(FP32, ["after_len", "prefix_len"], device),  # Prefix.bias
        ) if self.refs else ()) + tuple(TensorType(BF16, [n], device) for n in (self.lora_sizes or ()))  # packed LoRA A, B

    def forward(self, img: Tensor, context: Tensor, temb: Tensor, rope_cos: Tensor, rope_sin: Tensor,
                *rest: Tensor) -> Tensor:
        ref, after, bias = rest[:3] if self.refs else (None, None, None)
        lora_a, lora_b = rest[3 if self.refs else 0:] or (None, None)
        _LORA.update(a=lora_a, b=lora_b)  # read by LoraLinear while this traces
        img_len = img.shape[0]
        if ref is None:
            txt = self.txt_in(context.cast(BF16))
            prefix = Prefix(txt.shape[0])
            x = F.concat([txt, self.img_in(img.cast(BF16))], axis=0)
        else:  # the text projection sees the text whole, as ComfyUI's does
            rows = context.shape[0] + ref.shape[0] + after.shape[0]
            prefix = Prefix(context.shape[0], ref.shape[0], after.shape[0], F.rebind(bias, [after.shape[0], rows]))
            txt = self.txt_in(F.concat([context, after], axis=0).cast(BF16))
            x = F.concat([txt[:prefix.text], self.img_in(ref.cast(BF16)), txt[prefix.text:],
                          self.img_in(img.cast(BF16))], axis=0)
        txt_len = prefix.rows
        x = F.rebind(x, [rope_cos.shape[0], DIM])
        # One modulation for every block. Row 0 is the sampled t (image
        # rows), row 1 is t = 0 (text rows); gates go through tanh.
        temb = self.time_text_embed(temb.cast(BF16))
        scale1, gate1, scale2, gate2 = F.chunk(self.modulation(F.silu(temb)), 4, axis=-1)

        def rows(p: Tensor) -> Tensor:
            return F.concat([F.broadcast_to(p[1:2], [txt_len, DIM]),
                             F.broadcast_to(p[0:1], [img_len, DIM])], axis=0)

        mod = tuple(F.rebind(rows(p), x.shape) for p in (scale1, F.tanh(gate1), scale2, F.tanh(gate2)))
        for block in self.transformer_blocks:
            x = block(x, mod, prefix, (rope_cos, rope_sin))
        x = self.norm_out(x[txt_len:], temb[0:1])
        return self.proj_out(x).cast(FP32)


# ---- LoRA: a low-rank side path, weights as graph inputs -------------------
#
# y = W x + B (A x), as max-krea2 does it (see its README): the A/B of every
# targeted projection are packed into two flat BF16 graph inputs at fixed
# offsets under a rank budget R, so the Turbo LoRA and any others are an
# upload, not a recompile, and the 4-bit weights are never requantized
# (ComfyUI's LoraLoaderBypassModelOnly is the same math). A is stored
# transposed [in, R], B as [R, out]. A LoRA addresses `img_mlp.gate_layer`
# and `img_mlp.proj`, the two halves of this layout's fused `gate_up`: that
# one wrapper carries both and concatenates their outputs.

_LORA: dict[str, Tensor | None] = {}


class LoraLinear(Module[[Tensor], Tensor]):
    def __init__(self, base: Module, rank: int, parts: list[tuple[int, int, int, int]]) -> None:
        self.base = base
        self.rank, self.parts = rank, parts  # (a_off, b_off, in, out) per output slice

    def forward(self, x: Tensor) -> Tensor:
        y = self.base(x)
        r, x = self.rank, x.cast(BF16)
        deltas = []
        for a_off, b_off, n_in, n_out in self.parts:
            a = F.reshape(_LORA["a"][a_off:a_off + n_in * r], [n_in, r])
            b = F.reshape(_LORA["b"][b_off:b_off + r * n_out], [r, n_out])
            deltas.append((x @ a) @ b)
        d = deltas[0] if len(deltas) == 1 else F.concat(deltas, axis=-1)
        return y + d.cast(y.dtype)


def install_lora(model: Qwen21DiT, rank: int) -> dict[str, tuple]:
    """Wrap every block projection in LoraLinear (inside F.lazy(), before
    .to()). Returns the packer's layout {LoRA module path: (a_off, b_off,
    in, out, None)}; wrapped parameters gain a `.base` (`lora_weight_key`)."""
    layout, a, b = {}, 0, 0

    def wrap(parent, attr, prefix, halves):
        nonlocal a, b
        parts = []
        for name, n_in, n_out in halves:
            layout[f"{prefix}.{name}"] = (a, b, n_in, n_out, None)
            parts.append((a, b, n_in, n_out))
            a, b = a + n_in * rank, b + rank * n_out
        setattr(parent, attr, LoraLinear(getattr(parent, attr), rank, parts))

    for i, block in enumerate(model.transformer_blocks):
        prefix = f"transformer_blocks.{i}"
        for name in ("to_q", "to_k", "to_v", "to_out"):
            wrap(block.attn, name, f"{prefix}.attn", [(name, DIM, DIM)])
        wrap(block.img_mlp, "gate_up", f"{prefix}.img_mlp", [("gate_layer", DIM, MLP), ("proj", DIM, MLP)])
        wrap(block.img_mlp, "out", f"{prefix}.img_mlp", [("out", MLP, DIM)])
    model.lora_sizes = (a, b)
    return layout


def lora_weight_key(key: str, lora: bool) -> str:
    """Parameter path of a (remapped) checkpoint key once install_lora() ran."""
    module, param = key.rsplit(".", 1)
    if lora and module.startswith("transformer_blocks.") and ".norm_" not in module:
        return f"{module}.base.{param}"
    return key


# ---- host side -------------------------------------------------------------

def prepare_weight(name: str, value: WeightData, w4a16: bool = False, swapped: bool = False) -> WeightData:
    """One checkpoint tensor -> what its layer binds: NVFP4 codes low nibble
    first, block scales as the native matmul's rank-5 tensor (W4A4) or
    row-major (the W4A16 dequant kernel). ../max-common/nvfp4.py.
    `swapped`: the file is an nvfp4.swapped_checkpoint."""
    return nvfp4.prepare(name, value, scales="row-major" if w4a16 else "rank5", swapped=swapped)


def bf16_round(x) -> np.ndarray:
    """float32 values rounded to the nearest bfloat16, as float32."""
    bits = float32_to_bfloat16_as_uint16(np.asarray(x, dtype=np.float32).reshape(-1))
    return (bits.astype(np.uint32) << 16).view(np.float32).reshape(np.shape(x))


def model_timestep(sigma: float) -> np.float32:
    """The t the DiT embeds: ComfyUI rounds sigma * 1000, then that / 1000,
    to the compute dtype (bf16), as the Qwen pipeline does."""
    t1000 = bf16_round(np.float32(sigma) * np.float32(1000.0))
    return bf16_round(t1000 / np.float32(1000.0))[()]


def timestep_rows(sigma: float) -> np.ndarray:
    """[2, 256]: the sinusoid embedding of the sampled t and of t = 0."""
    return krea2.timestep_embedding(np.array([model_timestep(sigma), 0.0], dtype=np.float32), TIME_DIM)


def rope_tables(txt_len: int, h: int, w: int, theta: float = 10000.0,
                ref: tuple[int, int] | None = None, slot: int = 0) -> tuple[np.ndarray, np.ndarray]:
    """cos/sin [rows, 64]. Text token i sits at (i, i, i); the image at the
    index behind the text with rows and columns centred on 0. A reference
    (`ref`: its latent height and width) sits `slot` text rows in: rows are
    then text | reference | text | image, the reference takes max(h, w)
    indices, and its grid is centred on the image's (half a token where the
    parities differ)."""
    def grid(index: int, gh: int, gw: int) -> np.ndarray:
        ys = np.arange(gh) - (gh - gh // 2) + 0.5 * (gh % 2 - h % 2)
        xs = np.arange(gw) - (gw - gw // 2) + 0.5 * (gw % 2 - w % 2)
        ys, xs = np.meshgrid(ys, xs, indexing="ij")
        return np.stack([np.full(gh * gw, index, dtype=np.float64), ys.reshape(-1), xs.reshape(-1)], axis=-1)

    def text(first: int, count: int) -> np.ndarray:
        return np.repeat(np.arange(first, first + count, dtype=np.float64)[:, None], 3, axis=1)

    if ref is None:
        pos = np.concatenate([text(0, txt_len), grid(txt_len, h, w)])
    else:
        behind = slot + max(ref)
        pos = np.concatenate([text(0, slot), grid(slot, *ref), text(behind, txt_len - slot),
                              grid(behind + txt_len - slot, h, w)])
    ang = []
    for i, d in enumerate(AXES):
        omega = 1.0 / (theta ** np.linspace(0, (d - 2) / d, d // 2, dtype=np.float64))
        ang.append(pos[:, i:i + 1] * omega[None])
    ang = np.concatenate(ang, axis=-1)
    return np.cos(ang).astype(np.float32), np.sin(ang).astype(np.float32)


def prefix_bias(slot: int, ref_len: int, after: int) -> np.ndarray:
    """Prefix.bias: text row j behind the reference sees the `slot` rows of
    text in front, the reference and the text up to itself."""
    bias = np.full((after, slot + ref_len + after), -np.inf, dtype=np.float32)
    bias[np.tril_indices(after, k=slot + ref_len, m=slot + ref_len + after)] = 0.0
    return bias


def to_rows(x: np.ndarray) -> np.ndarray:
    """[1, 64, H, W] -> [H*W, 64]."""
    return np.ascontiguousarray(x[0].reshape(x.shape[1], -1).T, dtype=np.float32)


def from_rows(rows: np.ndarray, h: int, w: int) -> np.ndarray:
    """[H*W, 64] -> [1, 64, H, W]."""
    return np.ascontiguousarray(rows.T.reshape(1, rows.shape[1], h, w), dtype=np.float32)
