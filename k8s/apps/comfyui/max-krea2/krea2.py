"""Krea 2 (K2) single-stream DiT on Modular MAX (module v3 API).

A port of ComfyUI's comfy/ldm/krea2/model.py (v0.45.5): text to image,
and with `refs` reference latents behind the image's tokens (a style
reference, talos-config-e6rx.21). Parameter names follow the Comfy-Org
single-file checkpoints so a state dict maps straight on, except the
nn.Sequential members, which `remap_keys` renames.

Everything the graph does not need to learn is computed on the host
and passed in (see `patchify`, `timestep_embedding` and `rope_tables`):
the patchified latent, timestep embedding and RoPE tables. Spike
talos-config-j1kd.
"""
from __future__ import annotations

import functools
import math
import operator
import sys
from pathlib import Path

import numpy as np
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Linear, Module
from max.experimental.nn.common_layers.quant_ops import (
    block_scales_interleave,
    dynamic_block_scaled_matmul,
    quantize_dynamic_block_scaled,
)
from max.experimental.nn.norm.rms_norm import rms_norm
from max.experimental.nn.sequential import ModuleList
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import WeightData
from max.nn.attention.mask_config import MHAMaskVariant
from max.nn.kernels import flash_attention_gpu as _flash_attention_gpu
from max.nn.kernels import quantize_dynamic_scaled_float8
from max.nn.quant_config import (
    InputScaleSpec,
    ScaleGranularity,
    ScaleOrigin,
    WeightScaleSpec,
)

flash_attention_gpu = F.functional(_flash_attention_gpu)
_quantize_fp8 = F.functional(quantize_dynamic_scaled_float8)
_INPUT_SCALE_SPEC = InputScaleSpec(
    granularity=ScaleGranularity.COLWISE,
    origin=ScaleOrigin.DYNAMIC,
    dtype=DType.float32,
)
_WEIGHT_SCALE_SPEC = WeightScaleSpec(
    granularity=ScaleGranularity.ROWWISE,
    dtype=DType.float32,
)

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "max-common"))
import nvfp4  # noqa: E402  shared with max-h3

BF16 = DType.bfloat16
KERNELS = Path(__file__).parent / "kernels"
ATTN_KERNELS = Path(__file__).resolve().parent.parent / "max-h3" / "kernels"  # h3_attn.mojo, for attn="int8"
HEAD_DIM = 128
SEQUENTIAL = {  # checkpoint (nn.Sequential index) -> attribute name here
    "tmlp.0.": "tmlp_in.", "tmlp.2.": "tmlp_out.", "tproj.1.": "tproj.",
    "txtmlp.0.": "txtmlp_norm.", "txtmlp.1.": "txtmlp_in.", "txtmlp.3.": "txtmlp_out.",
}


def remap_keys(sd: dict) -> dict:
    out = {}
    for k, v in sd.items():
        for a, b in SEQUENTIAL.items():
            if k.startswith(a):
                k = b + k[len(a):]
                break
        out[k] = v
    return out


class RMSNorm1p(Module[[Tensor], Tensor]):
    """RMSNorm whose stored `scale` is zero-centred: weight = 1 + scale."""

    scale: Tensor

    def __init__(self, dim: int, eps: float = 1e-5) -> None:
        self.scale = Tensor.zeros([dim], dtype=BF16)
        self.eps = eps

    def forward(self, x: Tensor) -> Tensor:
        return rms_norm(x, self.scale, self.eps, weight_offset=1.0, multiply_before_cast=True)


class ScaledFP8Linear(Module[[Tensor], Tensor]):
    """Bias-free Linear whose weight is stored as FP8 with one scalar scale
    (Comfy `fp8_scaled`). The weight stays FP8 in memory and is widened to
    bf16 for the matmul — the same thing ComfyUI does for these layers."""

    weight: Tensor
    weight_scale: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim], dtype=DType.float8_e4m3fn)
        self.weight_scale = Tensor.zeros([], dtype=DType.float32)

    def forward(self, x: Tensor) -> Tensor:
        w = self.weight.cast(BF16) * self.weight_scale.cast(BF16)
        return x @ w.T


def make_linear(in_dim: int, out_dim: int, quant: str, full_precision: bool = False) -> Module:
    if quant == "nvfp4":
        # Comfy's checkpoint quantizes activations for QKV and MLP gate/up,
        # but keeps BF16 activations for attention gate/output and MLP down.
        if full_precision:
            return RuntimeDequantNVFP4Linear(in_dim, out_dim)
        return NativeNVFP4Linear(in_dim, out_dim)
    if quant == "nvfp4_fused":
        # The pre-optimization mixed model: packed weights all the way into
        # the tensor-core kernel. ~6x slower per W4A16 projection, but no
        # transient BF16 weight.
        if full_precision:
            return MojoTensorCoreNVFP4Linear(in_dim, out_dim)
        return NativeNVFP4Linear(in_dim, out_dim)
    if quant == "fp8_rt":
        return RuntimeDequantFP8Linear(in_dim, out_dim)
    if quant == "nvfp4_mojo_tc":
        return MojoTensorCoreNVFP4Linear(in_dim, out_dim)
    if quant == "fp8_scaled":
        return ScaledFP8Linear(in_dim, out_dim)
    if quant == "fp8_mojo":
        return MojoScaledFP8Linear(in_dim, out_dim)
    if quant == "fp8_mojo_fused":
        return MojoFusedFP8Linear(in_dim, out_dim)
    if quant == "fp8_mojo_tc":
        return MojoTensorCoreFP8Linear(in_dim, out_dim)
    if quant == "fp8_mojo_direct":
        return MojoDirectFP8Linear(in_dim, out_dim)
    if quant == "bf16":
        return Linear(in_dim, out_dim, bias=False)
    raise NotImplementedError(quant)


class MojoScaledFP8Linear(Module[[Tensor], Tensor]):
    """ScaledFP8Linear with dequantization implemented as a Mojo custom op."""

    weight: Tensor
    weight_scale: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim], dtype=DType.float8_e4m3fn)
        self.weight_scale = Tensor.zeros([], dtype=DType.float32)

    def forward(self, x: Tensor) -> Tensor:
        w = F.custom(
            "krea2_fp8_dequant",
            device=self.weight.device,
            values=[self.weight, F.reshape(self.weight_scale, [1])],
            out_types=[TensorType(BF16, self.weight.shape, self.weight.device)],
        )[0]
        return x @ w.T


class MojoFusedFP8Linear(Module[[Tensor], Tensor]):
    """Experimental Mojo tiled GEMM; no full BF16 weight is materialized.

    The MAX 26.7 kernel currently requires M, N and K divisible by 32 and
    uses scalar FP32 accumulation rather than tensor cores.
    """

    weight: Tensor
    weight_scale: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim], dtype=DType.float8_e4m3fn)
        self.weight_scale = Tensor.zeros([], dtype=DType.float32)

    def forward(self, x: Tensor) -> Tensor:
        lead = list(x.shape[:-1])
        m = functools.reduce(operator.mul, lead)
        x_2d = F.reshape(x, [m, x.shape[-1]]).cast(BF16)
        y = F.custom(
            "krea2_fp8_linear",
            device=x.device,
            values=[x_2d, self.weight, F.reshape(self.weight_scale, [1])],
            out_types=[TensorType(BF16, [m, self.weight.shape[0]], x.device)],
        )[0]
        return F.reshape(y, [*lead, self.weight.shape[0]])


class MojoTensorCoreFP8Linear(MojoFusedFP8Linear):
    """Fused Mojo linear using BF16 tensor cores with FP32 accumulation."""

    def forward(self, x: Tensor) -> Tensor:
        lead = list(x.shape[:-1])
        m = functools.reduce(operator.mul, lead)
        x_2d = F.reshape(x, [m, x.shape[-1]]).cast(BF16)
        y = F.custom(
            "krea2_fp8_linear_tc",
            device=x.device,
            values=[x_2d, self.weight, F.reshape(self.weight_scale, [1])],
            out_types=[TensorType(BF16, [m, self.weight.shape[0]], x.device)],
        )[0]
        return F.reshape(y, [*lead, self.weight.shape[0]])


class MojoDirectFP8Linear(MojoFusedFP8Linear):
    """FP8 activation/weight tensor-core GEMM with dynamic token scales."""

    def forward(self, x: Tensor) -> Tensor:
        lead = list(x.shape[:-1])
        m = functools.reduce(operator.mul, lead)
        x_2d = F.reshape(x, [m, x.shape[-1]]).cast(BF16)
        x_fp8, x_scales = _quantize_fp8(
            x_2d,
            _INPUT_SCALE_SPEC,
            _WEIGHT_SCALE_SPEC,
            scales_type=DType.float32,
            out_type=DType.float8_e4m3fn,
        )
        y = F.custom(
            "krea2_fp8_mma",
            device=x.device,
            values=[x_fp8, self.weight],
            out_types=[TensorType(DType.float32, [m, self.weight.shape[0]], x.device)],
        )[0]
        y = y * F.reshape(x_scales, [m, 1]) * self.weight_scale
        return F.reshape(y.cast(BF16), [*lead, self.weight.shape[0]])


class NativeNVFP4Linear(Module[[Tensor], Tensor]):
    """MAX's native NVFP4 W4A4 matmul with dynamic per-block input scales."""

    weight: Tensor
    weight_scale: Tensor
    weight_scale_2: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim // 2], dtype=DType.uint8)
        self.weight_scale = Tensor.zeros([out_dim, in_dim // 16], dtype=DType.float8_e4m3fn)
        self.weight_scale_2 = Tensor.zeros([], dtype=DType.float32)

    def forward(self, x: Tensor) -> Tensor:
        lead = list(x.shape[:-1])
        m = functools.reduce(operator.mul, lead)
        x_2d = F.reshape(x, [m, x.shape[-1]]).cast(BF16)
        # MAX requires tensor_sf on the host, so Comfy's dynamic global
        # activation scale cannot be fed through this API in a device graph.
        # A unit global scale represents the same real values before
        # rounding, but changes both FP8 scales and FP4 codes; normalized
        # DiT activations stay well in range. Full-model parity measures it.
        x_fp4, x_scales = quantize_dynamic_block_scaled(
            x_2d,
            tensor_sf=1.0,
            sf_vector_size=16,
            scales_type=DType.float8_e4m3fn,
            out_type=DType.uint8,
        )
        scales = block_scales_interleave(self.weight_scale, sf_vector_size=16)
        y = dynamic_block_scaled_matmul(
            x_fp4,
            self.weight,
            x_scales,
            scales,
            tensor_sf=1.0,
            sf_vector_size=16,
            out_type=BF16,
        )
        # Match the native epilogue's FP32 global-scale multiply, then
        # immediately restore BF16 before downstream RMSNorms. Leaving y in
        # FP32 both doubles its footprint and hits a MAX 26.7 dtype error.
        y = (y.cast(DType.float32) * self.weight_scale_2).cast(BF16)
        return F.reshape(y, [*lead, self.weight.shape[0]])


class MojoDequantNVFP4Linear(Module[[Tensor], Tensor]):
    """NVFP4 weight-only dequantization followed by cuBLAS BF16 GEMM."""

    weight: Tensor
    weight_scale: Tensor
    weight_scale_2: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim // 2], dtype=DType.uint8)
        self.weight_scale = Tensor.zeros([out_dim, in_dim // 16], dtype=DType.float8_e4m3fn)
        self.weight_scale_2 = Tensor.zeros([], dtype=DType.float32)

    def forward(self, x: Tensor) -> Tensor:
        w = F.custom(
            "krea2_nvfp4_dequant",
            device=self.weight.device,
            values=[self.weight, self.weight_scale, F.reshape(self.weight_scale_2, [1])],
            out_types=[TensorType(BF16, [self.weight.shape[0], x.shape[-1]], x.device)],
        )[0]
        return x.cast(BF16) @ w.T


def matmul_transposed(x: Tensor, w: Tensor) -> Tensor:
    """`x @ w.T` for a weight computed in the forward pass.

    MAX folds `w.T` only for bound weights; for a runtime `w` it copies the
    whole matrix first (1.3 ms per 100M values on the 5070 Ti). The custom op
    hands the transpose to the GEMM instead.
    """
    return F.custom(
        "krea2_matmul_bt",
        device=x.device,
        values=[x, w],
        out_types=[TensorType(BF16, [x.shape[0], w.shape[0]], x.device)],
    )[0]


class RuntimeDequantNVFP4Linear(MojoDequantNVFP4Linear):
    """W4A16: per-forward Mojo dequantization, then cuBLAS BF16 GEMM.

    The dequant op takes a never-read slice of `x`. That runtime dependency
    stops MAX folding the BF16 weight into model setup, so it is a transient
    of one projection (192 MiB at most) instead of resident for all layers.
    """

    def forward(self, x: Tensor) -> Tensor:
        lead = list(x.shape[:-1])
        m = functools.reduce(operator.mul, lead)
        x_2d = F.reshape(x, [m, x.shape[-1]]).cast(BF16)
        w = F.custom(
            "krea2_nvfp4_dequant_rt",
            device=x.device,
            values=[self.weight, self.weight_scale,
                    F.reshape(self.weight_scale_2, [1]), x_2d[:1, :1]],
            out_types=[TensorType(BF16, [self.weight.shape[0], x.shape[-1]], x.device)],
        )[0]
        return F.reshape(matmul_transposed(x_2d, w), [*lead, self.weight.shape[0]])


class RuntimeDequantFP8Linear(MojoScaledFP8Linear):
    """fp8_scaled: per-forward Mojo dequantization, then cuBLAS BF16 GEMM."""

    def forward(self, x: Tensor) -> Tensor:
        lead = list(x.shape[:-1])
        m = functools.reduce(operator.mul, lead)
        x_2d = F.reshape(x, [m, x.shape[-1]]).cast(BF16)
        w = F.custom(
            "krea2_fp8_dequant_rt",
            device=x.device,
            values=[self.weight, F.reshape(self.weight_scale, [1]), x_2d[:1, :1]],
            out_types=[TensorType(BF16, self.weight.shape, x.device)],
        )[0]
        return F.reshape(matmul_transposed(x_2d, w), [*lead, self.weight.shape[0]])


class MojoTensorCoreNVFP4Linear(Module[[Tensor], Tensor]):
    """Weight-only NVFP4 dequantization fused into the BF16 tensor-core GEMM."""

    weight: Tensor
    weight_scale: Tensor
    weight_scale_2: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim // 2], dtype=DType.uint8)
        self.weight_scale = Tensor.zeros([out_dim, in_dim // 16], dtype=DType.float8_e4m3fn)
        self.weight_scale_2 = Tensor.zeros([], dtype=DType.float32)

    def forward(self, x: Tensor) -> Tensor:
        lead = list(x.shape[:-1])
        m = functools.reduce(operator.mul, lead)
        x_2d = F.reshape(x, [m, x.shape[-1]]).cast(BF16)
        y = F.custom(
            "krea2_nvfp4_linear_tc",
            device=x.device,
            values=[x_2d, self.weight, self.weight_scale, F.reshape(self.weight_scale_2, [1])],
            out_types=[TensorType(BF16, [m, self.weight.shape[0]], x.device)],
        )[0]
        return F.reshape(y, [*lead, self.weight.shape[0]])


class SwiGLU(Module[[Tensor], Tensor]):
    def __init__(self, dim: int, multiplier: int, quant: str, multiple: int = 128) -> None:
        mlp = int(2 * dim / 3) * multiplier
        mlp = multiple * ((mlp + multiple - 1) // multiple)
        self.dim, self.hidden = dim, mlp
        self.gate = make_linear(dim, mlp, quant)
        self.up = make_linear(dim, mlp, quant)
        self.down = make_linear(mlp, dim, quant, full_precision=True)

    def forward(self, x: Tensor) -> Tensor:
        return self.down(F.silu(self.gate(x)) * self.up(x))


class QKNorm(Module[..., tuple[Tensor, Tensor]]):
    def __init__(self, dim: int) -> None:
        self.qnorm = RMSNorm1p(dim)
        self.knorm = RMSNorm1p(dim)

    def forward(self, q: Tensor, k: Tensor) -> tuple[Tensor, Tensor]:
        return self.qnorm(q), self.knorm(k)


def apply_rope_graph(x: Tensor, cos: Tensor, sin: Tensor) -> Tensor:
    """x: [B, L, H, D]; cos/sin: [L, D/2]. Pairs are (x[2i], x[2i+1]).

    Computed in x's own dtype (BF16). The FP32 version doubles q/k/v's
    transient footprint, which at 1024^2 is the difference between fitting
    and not fitting on a 16 GB card.
    """
    b, l, h, d = x.shape
    dtype = x.dtype
    x = F.reshape(x, [b, l, h, d // 2, 2])
    x0, x1 = x[..., 0], x[..., 1]
    cos = F.unsqueeze(F.unsqueeze(cos.cast(dtype), 0), 2)
    sin = F.unsqueeze(F.unsqueeze(sin.cast(dtype), 0), 2)
    out = F.stack([cos * x0 - sin * x1, sin * x0 + cos * x1], axis=-1)
    return F.reshape(out, [b, l, h, d])


def apply_rope(x: Tensor, cos: Tensor, sin: Tensor) -> Tensor:
    """`apply_rope_graph` as one Mojo kernel, bit-identical to it.

    The graph form is eight passes over q and over k per block: 1.4 ms at
    1024^2 against 6.3 ms for the attention itself.
    """
    return F.custom(
        "krea2_rope", device=x.device, values=[x, cos, sin],
        out_types=[TensorType(x.dtype, x.shape, x.device)],
    )[0]


def int8_attention(q: Tensor, k: Tensor, v: Tensor) -> Tensor:
    """max-h3's INT8 attention (its kernels/h3_attn.mojo, SageAttention
    style: q/k Hadamard-rotated and quantized per token, v per channel,
    s8 tensor-core MMAs, FP32 online softmax) on [1, S, H, 128] BF16 q/k/v,
    softmax scale 1/sqrt(128), no mask -> [S, H * 128] BF16. The call is
    max-h3/h3.py's `int8_attention`."""
    seq, heads = q.shape[1], q.shape[2]
    padded = (seq + 63) // 64 * 64
    dev = q.device
    q8, qs, k8, ks, vt, vs, _, _ = F.custom(
        "h3_attn_prep", device=dev, values=[q, k, v],
        out_types=[
            TensorType(DType.int8, [heads, seq, HEAD_DIM], dev),
            TensorType(DType.float32, [heads, seq], dev),
            TensorType(DType.int8, [heads, padded, HEAD_DIM], dev),
            TensorType(DType.float32, [heads, padded], dev),
            TensorType(DType.int8, [heads, HEAD_DIM, padded], dev),
            TensorType(DType.float32, [heads, HEAD_DIM], dev),
            TensorType(DType.float32, [heads, HEAD_DIM], dev),  # scratch: K mean
            TensorType(DType.float32, [heads, (seq + 127) // 128, 2, HEAD_DIM], dev),  # scratch
        ],
    )
    return F.custom(
        "h3_int8_attention", device=dev, values=[q8, qs, k8, ks, vt, vs],
        out_types=[TensorType(BF16, [seq, heads * HEAD_DIM], dev)],
    )[0]


class Attention(Module[..., Tensor]):
    """GQA + per-head QK-norm + RoPE + sigmoid-gated output. `attn`:
    "bf16" is MAX's flash attention, "int8" `int8_attention` (batch 1)."""

    def __init__(self, dim: int, heads: int, kvheads: int, quant: str, attn: str = "bf16") -> None:
        self.dim, self.heads, self.kvheads, self.int8 = dim, heads, kvheads, attn == "int8"
        # bf16 and fp8_scaled stay pure MAX graph: the baseline to beat.
        self.kernel_rope = quant not in ("bf16", "fp8_scaled")
        self.wq = make_linear(dim, HEAD_DIM * heads, quant)
        self.wk = make_linear(dim, HEAD_DIM * kvheads, quant)
        self.wv = make_linear(dim, HEAD_DIM * kvheads, quant)
        self.gate = make_linear(dim, dim, quant, full_precision=True)
        self.qknorm = QKNorm(HEAD_DIM)
        self.wo = make_linear(dim, dim, quant, full_precision=True)

    def forward(self, x: Tensor, rope: tuple[Tensor, Tensor] | None = None) -> Tensor:
        b, l, dim = x.shape
        q = F.reshape(self.wq(x), [b, l, self.heads, HEAD_DIM])
        k = F.reshape(self.wk(x), [b, l, self.kvheads, HEAD_DIM])
        v = F.reshape(self.wv(x), [b, l, self.kvheads, HEAD_DIM])
        gate = self.gate(x)
        q, k = self.qknorm(q, k)
        if rope is not None:
            rotate = apply_rope if self.kernel_rope else apply_rope_graph
            q, k = rotate(q, *rope), rotate(k, *rope)
        if self.kvheads != self.heads:
            rep = self.heads // self.kvheads
            k = F.repeat_interleave(k, rep, axis=2)
            v = F.repeat_interleave(v, rep, axis=2)
        if self.int8:
            out = F.reshape(int8_attention(q, k, v), [1, l, dim])  # the kernel is batch 1
        else:
            out = F.reshape(flash_attention_gpu(q, k, v, mask_variant=MHAMaskVariant.NULL_MASK,
                                                scale=math.sqrt(1.0 / HEAD_DIM)), [b, l, dim])
        return self.wo(out * F.sigmoid(gate))


class TextFusionBlock(Module[[Tensor], Tensor]):
    def __init__(self, dim: int, heads: int, kvheads: int, multiplier: int, quant: str) -> None:
        self.prenorm = RMSNorm1p(dim)
        self.postnorm = RMSNorm1p(dim)
        self.attn = Attention(dim, heads, kvheads, quant)
        self.mlp = SwiGLU(dim, multiplier, quant)

    def forward(self, x: Tensor) -> Tensor:
        x = x + self.attn(self.prenorm(x))
        return x + self.mlp(self.postnorm(x))


class TextFusionTransformer(Module[[Tensor], Tensor]):
    """[B, seq, layers, dim] hidden-state stack -> [B, seq, dim]."""

    def __init__(self, layers: int, dim: int, heads: int, kvheads: int, multiplier: int, quant: str) -> None:
        self.layerwise_blocks = ModuleList(
            [TextFusionBlock(dim, heads, kvheads, multiplier, quant) for _ in range(2)])
        self.projector = Linear(layers, 1, bias=False)
        self.refiner_blocks = ModuleList(
            [TextFusionBlock(dim, heads, kvheads, multiplier, quant) for _ in range(2)])

    def forward(self, x: Tensor) -> Tensor:
        b, l, n, d = x.shape
        x = F.reshape(x, [b * l, n, d])  # attend across the tapped layers, per token
        for blk in self.layerwise_blocks:
            x = blk(x)
        x = F.reshape(x, [b, l, n, d]).permute([0, 1, 3, 2])
        x = F.reshape(self.projector(x), [b, l, d])
        for blk in self.refiner_blocks:
            x = blk(x)
        return x


class Modulation6(Module[[Tensor], list[Tensor]]):
    lin: Tensor

    def __init__(self, dim: int) -> None:
        self.lin = Tensor.zeros([6 * dim], dtype=BF16)

    def forward(self, vec: Tensor) -> list[Tensor]:
        return F.chunk(vec + self.lin, 6, axis=-1)


class SingleStreamBlock(Module[..., Tensor]):
    def __init__(self, dim: int, heads: int, kvheads: int, multiplier: int, quant: str, attn: str = "bf16") -> None:
        self.mod = Modulation6(dim)
        self.prenorm = RMSNorm1p(dim)
        self.postnorm = RMSNorm1p(dim)
        self.attn = Attention(dim, heads, kvheads, quant, attn)
        self.mlp = SwiGLU(dim, multiplier, quant)

    def forward(self, x: Tensor, vec: Tensor, rope: tuple[Tensor, Tensor],
                zero: tuple[Tensor, object] | None = None) -> Tensor:
        """`zero`: (the modulation vector of t = 0, the row the reference
        tokens start at): rows from there on are modulated by it
        (ComfyUI's `timestep_zero_index`)."""
        prescale, preshift, pregate, postscale, postshift, postgate = self.mod(vec)
        if zero is None:
            x = x + pregate * self.attn((1 + prescale) * self.prenorm(x) + preshift, rope)
            return x + postgate * self.mlp((1 + postscale) * self.postnorm(x) + postshift)
        ref, n = self.mod(zero[0]), zero[1]
        shape = list(x.shape)

        def rows(t: Tensor, main, other) -> Tensor:
            return F.rebind(F.concat([main(t[:, :n, :]), other(t[:, n:, :])], axis=1), shape)

        h = rows(self.prenorm(x), lambda t: (1 + prescale) * t + preshift, lambda t: (1 + ref[0]) * t + ref[1])
        x = x + rows(self.attn(h, rope), lambda t: pregate * t, lambda t: ref[2] * t)
        h = rows(self.postnorm(x), lambda t: (1 + postscale) * t + postshift, lambda t: (1 + ref[3]) * t + ref[4])
        return x + rows(self.mlp(h), lambda t: postgate * t, lambda t: ref[5] * t)


class LastModulation(Module[[Tensor], tuple[Tensor, Tensor]]):
    lin: Tensor

    def __init__(self, dim: int) -> None:
        self.lin = Tensor.zeros([2, dim], dtype=BF16)

    def forward(self, t: Tensor) -> tuple[Tensor, Tensor]:
        out = t + F.unsqueeze(self.lin, 0)  # [B, 1, dim] + [1, 2, dim]
        return out[:, 0:1, :], out[:, 1:2, :]


class LastLayer(Module[..., Tensor]):
    def __init__(self, dim: int, out_dim: int) -> None:
        self.norm = RMSNorm1p(dim)
        self.linear = Linear(dim, out_dim, bias=True)
        self.modulation = LastModulation(dim)

    def forward(self, x: Tensor, t: Tensor) -> Tensor:
        scale, shift = self.modulation(t)
        return self.linear((1 + scale) * self.norm(x) + shift)


class Krea2DiT(Module[..., Tensor]):
    def __init__(self, features: int = 6144, tdim: int = 256, txtdim: int = 2560, heads: int = 48,
                 kvheads: int = 12, multiplier: int = 4, layers: int = 28, patch: int = 2, channels: int = 16,
                 txtlayers: int = 12, txtheads: int = 20, txtkvheads: int = 20, quant: str = "fp8_scaled",
                 attn: str = "bf16", refs: bool = False) -> None:
        """`refs`: reference tokens behind the image's in the sequence, at
        their own positions and modulated at t = 0 (a style reference,
        ComfyUI's ref_latents with `index_timestep_zero`): two more inputs,
        a graph of its own."""
        self.features, self.tdim, self.txtdim, self.txtlayers = features, tdim, txtdim, txtlayers
        self.refs = refs
        self.lora_sizes = None  # (A, B) flat input sizes once install_lora() ran
        self.in_dim = channels * patch * patch
        self.first = Linear(self.in_dim, features, bias=True)
        self.blocks = ModuleList(
            [SingleStreamBlock(features, heads, kvheads, multiplier, quant, attn) for _ in range(layers)])
        self.tmlp_in = Linear(tdim, features)
        self.tmlp_out = Linear(features, features)
        self.txtfusion = TextFusionTransformer(txtlayers, txtdim, txtheads, txtkvheads, multiplier, quant)
        self.txtmlp_norm = RMSNorm1p(txtdim)
        self.txtmlp_in = Linear(txtdim, features)
        self.txtmlp_out = Linear(features, features)
        self.last = LastLayer(features, self.in_dim)
        self.tproj = Linear(features, features * 6)

    def input_types(self, device) -> tuple[TensorType, ...]:
        return (
            TensorType(DType.float32, ["batch", "img_len", self.in_dim], device),  # patchified latent
            TensorType(DType.float32, ["batch", "txt_len", self.txtlayers, self.txtdim], device),  # hidden states
            TensorType(DType.float32, ["batch", self.tdim], device),                # sinusoid timestep embedding
            TensorType(DType.float32, ["seq_len", HEAD_DIM // 2], device),          # rope cos, text then image
            TensorType(DType.float32, ["seq_len", HEAD_DIM // 2], device),          # rope sin
        ) + ((
            TensorType(DType.float32, ["batch", "ref_len", self.in_dim], device),   # patchified reference latent
            TensorType(DType.float32, ["batch", self.tdim], device),                # timestep embedding of t = 0
        ) if self.refs else ()
        ) + tuple(TensorType(BF16, [n], device) for n in (self.lora_sizes or ()))  # packed LoRA A, B[, LoKr w1, w2]

    def forward(self, img: Tensor, context: Tensor, temb: Tensor, rope_cos: Tensor, rope_sin: Tensor,
                *rest: Tensor) -> Tensor:
        ref, temb0 = rest[:2] if self.refs else (None, None)
        lora_a, lora_b, lokr_w1, lokr_w2 = (*rest[2 if self.refs else 0:], None, None, None, None)[:4]
        # float32 at the graph boundary, bf16 inside: a cast outside a compiled
        # graph goes through MAX's eager compile pool.
        _LORA.update(a=lora_a, b=lora_b, w1=lokr_w1, w2=lokr_w2)  # read by LoraLinear while this traces
        img, context, temb = img.cast(BF16), context.cast(BF16), temb.cast(BF16)
        img_len = img.shape[1]
        if ref is not None:
            img = F.concat([img, ref.cast(BF16)], axis=1)
        img = self.first(img)

        def time(temb: Tensor) -> tuple[Tensor, Tensor]:
            t = self.tmlp_out(F.gelu(self.tmlp_in(F.unsqueeze(temb, 1)), approximate="tanh"))  # [B, 1, features]
            return t, self.tproj(F.gelu(t, approximate="tanh"))

        t, tvec = time(temb)
        context = self.txtfusion(context)
        context = self.txtmlp_out(F.gelu(self.txtmlp_in(self.txtmlp_norm(context)), approximate="tanh"))
        txt_len = context.shape[1]
        x = F.concat([context, img], axis=1)
        x = F.rebind(x, [x.shape[0], rope_cos.shape[0], self.features])
        zero = None if ref is None else (time(temb0.cast(BF16))[1], txt_len + img_len)
        for blk in self.blocks:
            x = blk(x, tvec, (rope_cos, rope_sin), zero)
        if ref is not None:
            return self.last(x[:, txt_len:txt_len + img_len, :], t).cast(DType.float32)
        return self.last(x, t)[:, txt_len:, :].cast(DType.float32)


# ---- LoRA: a low-rank side path, weights as graph inputs -----------------
#
# y = W x + B (A x). Not merged into W: most weights are NVFP4, and merging
# means dequantize, add, requantize. The A/B of every targeted projection
# are packed into two flat BF16 graph inputs at fixed offsets with a fixed
# rank budget R, so switching LoRAs or strengths is an upload, not a
# recompile; LoRAs stack by taking disjoint rank rows, and unused rows are
# zero. Per target, A is stored transposed [in, R] and B as [R, out]
# (strength folded in), so the graph needs no transposes.

_LORA: dict[str, Tensor | None] = {}

# LoKr (LyCORIS Kronecker): dW = kron(w1, w2), w1 [a1, b1] small, w2 [a2, b2]
# full, out = a1 a2, in = b1 b2. Not low-rank (rank 64 keeps ~20% of a real
# one), so it gets its own path: with x as [b1, b2] (row-major),
# kron(w1, w2) x = vec(w1 X w2^T), i.e. two small batched GEMMs per
# projection. w1 (strength folded in) [a1, b1] and w2 [a2, b2] are packed
# as stored into two more flat inputs. The layout is fixed by the factor
# shapes, so a graph serves every LoKr with that factorization.


class LoraLinear(Module[[Tensor], Tensor]):
    def __init__(self, base: Module, rank: int, a_off: int, b_off: int, n_in: int, n_out: int,
                 lokr: tuple[int, int, int, int, int, int] | None = None) -> None:
        self.base = base
        self.rank, self.a_off, self.b_off, self.n_in, self.n_out = rank, a_off, b_off, n_in, n_out
        # (w1 offset, w2 offset, a1, b1, a2, b2), or zeros: no LoKr path
        self.k1_off, self.k2_off, self.a1, self.b1, self.a2, self.b2 = lokr or (0, 0, 0, 0, 0, 0)

    def forward(self, x: Tensor) -> Tensor:
        y = self.base(x)
        r, n_in, n_out = self.rank, self.n_in, self.n_out
        lead = list(x.shape[:-1])
        m = functools.reduce(operator.mul, lead)
        x2 = F.reshape(x, [m, n_in]).cast(BF16)
        d = None
        if r:
            a = F.reshape(_LORA["a"][self.a_off:self.a_off + n_in * r], [n_in, r])
            b = F.reshape(_LORA["b"][self.b_off:self.b_off + r * n_out], [r, n_out])
            d = (x2 @ a) @ b
        if self.a1:
            # w1 first (tiny, broadcast over tokens), then one GEMM against w2
            # in [N, K] layout with the transpose inside the GEMM: no permute,
            # and no transposed copy of the runtime w2 (MAX makes one for
            # `x @ w.T`, ~1.2 GB per forward over all layers here).
            a1, b1, a2, b2 = self.a1, self.b1, self.a2, self.b2
            w1 = F.reshape(_LORA["w1"][self.k1_off:self.k1_off + a1 * b1], [a1, b1])
            w2 = F.reshape(_LORA["w2"][self.k2_off:self.k2_off + a2 * b2], [a2, b2])
            z = w1 @ F.reshape(x2, [m, b1, b2])                                  # [m, a1, b2]
            k = F.reshape(matmul_transposed(F.reshape(z, [m * a1, b2]), w2), [m, n_out])
            d = k if d is None else d + k
        if d is None:
            return y
        return y + F.reshape(d, [*lead, n_out]).cast(y.dtype)


def lora_targets(model: "Krea2DiT"):
    """(path, parent, attr, in, out) of every projection a Krea 2 LoRA can touch."""
    def block(prefix, blk):
        at, mlp = blk.attn, blk.mlp
        kv = at.kvheads * HEAD_DIM
        for name, n_in, n_out in (("wq", at.dim, at.heads * HEAD_DIM), ("wk", at.dim, kv), ("wv", at.dim, kv),
                                  ("gate", at.dim, at.dim), ("wo", at.dim, at.dim)):
            yield f"{prefix}.attn.{name}", at, name, n_in, n_out
        for name, n_in, n_out in (("gate", mlp.dim, mlp.hidden), ("up", mlp.dim, mlp.hidden),
                                  ("down", mlp.hidden, mlp.dim)):
            yield f"{prefix}.mlp.{name}", mlp, name, n_in, n_out

    for i, blk in enumerate(model.blocks):
        yield from block(f"blocks.{i}", blk)
    for kind in ("layerwise_blocks", "refiner_blocks"):
        for i, blk in enumerate(getattr(model.txtfusion, kind)):
            yield from block(f"txtfusion.{kind}.{i}", blk)
    f, txt = model.features, model.txtdim
    yield "first", model, "first", model.in_dim, f
    yield "tmlp_in", model, "tmlp_in", model.tdim, f
    yield "tmlp_out", model, "tmlp_out", f, f
    yield "tproj", model, "tproj", f, 6 * f
    yield "txtmlp_in", model, "txtmlp_in", txt, f
    yield "txtmlp_out", model, "txtmlp_out", f, f
    yield "txtfusion.projector", model.txtfusion, "projector", model.txtlayers, 1
    yield "last.linear", model.last, "linear", f, model.in_dim


def install_lora(model: "Krea2DiT", rank: int, lokr: dict | None = None) -> dict[str, tuple]:
    """Wrap every target in LoraLinear (call inside F.lazy(), before .to()).

    `lokr`: {path: (a1, b1, a2, b2)} adds the Kronecker path to those
    targets. Returns the layout {path: (a_off, b_off, in, out, lokr)}, lokr
    being (w1_off, w2_off, a1, b1, a2, b2) or None, for the host packer.
    Parameter paths gain a `.base`: remap checkpoints with `lora_weight_key`.
    """
    layout, a, b, k1, k2 = {}, 0, 0, 0, 0
    targets = list(lora_targets(model))
    unknown = set(lokr or ()) - {t[0] for t in targets}
    if unknown:
        raise KeyError(f"LoKr targets this model does not have: {sorted(unknown)[:4]}")
    for path, parent, attr, n_in, n_out in targets:
        kr = None
        if lokr and path in lokr:
            a1, b1, a2, b2 = lokr[path]
            if (a1 * a2, b1 * b2) != (n_out, n_in):
                raise ValueError(f"LoKr {path}: {a1}x{b1} (x) {a2}x{b2} is not {n_out}x{n_in}")
            kr = (k1, k2, a1, b1, a2, b2)
            k1, k2 = k1 + a1 * b1, k2 + a2 * b2
        setattr(parent, attr, LoraLinear(getattr(parent, attr), rank, a, b, n_in, n_out, kr))
        layout[path] = (a, b, n_in, n_out, kr)
        a, b = a + n_in * rank, b + rank * n_out
    model.lora_sizes = (a, b) + ((k1, k2) if lokr else ())
    return layout


def lora_weight_key(key: str, layout: dict) -> str:
    """Checkpoint key -> parameter path once its module is LoRA-wrapped."""
    module, param = key.rsplit(".", 1)
    return f"{module}.base.{param}" if module in layout else key


# ---- host side ---------------------------------------------------------

def prepare_nvfp4_weight(name: str, value: WeightData, swapped: bool = False) -> WeightData:
    """Comfy's packed NVFP4 weight/scales -> low nibble first, row-major
    [N, K/16] block scales (the dequant kernels index them by row and
    column; NativeNVFP4Linear re-interleaves). ../max-common/nvfp4.py.
    `swapped`: the file is an nvfp4.swapped_checkpoint."""
    return nvfp4.prepare(name, value, scales="row-major", swapped=swapped)


def timestep_embedding(t: np.ndarray, dim: int = 256, max_period: float = 10000.0,
                       time_factor: float = 1000.0) -> np.ndarray:
    half = dim // 2
    freqs = np.exp(-math.log(max_period) * np.arange(half, dtype=np.float32) / half)
    args = (time_factor * t.astype(np.float32))[:, None] * freqs[None]
    return np.concatenate([np.cos(args), np.sin(args)], axis=-1).astype(np.float32)


def rope_tables(txt_len: int, h: int, w: int, theta: float = 1000.0,
                refs: tuple[tuple[int, int], ...] = ()) -> tuple[np.ndarray, np.ndarray]:
    """cos/sin [rows, HEAD_DIM/2]: text at (0,0,0), image at (0, y, x), then
    reference n (1, 2, ...) of `refs` ((h, w) in tokens) at (n, y, x)."""
    axes = [HEAD_DIM - 12 * (HEAD_DIM // 16), 6 * (HEAD_DIM // 16), 6 * (HEAD_DIM // 16)]
    pos = np.zeros((txt_len + h * w + sum(rh * rw for rh, rw in refs), 3), dtype=np.float32)
    row = txt_len
    for index, (gh, gw) in enumerate(((h, w), *refs)):
        ys, xs = np.meshgrid(np.arange(gh), np.arange(gw), indexing="ij")
        pos[row:row + gh * gw] = np.stack([np.full(gh * gw, index), ys.reshape(-1), xs.reshape(-1)], axis=-1)
        row += gh * gw
    ang = []
    for i, d in enumerate(axes):
        omega = 1.0 / (theta ** np.linspace(0, (d - 2) / d, d // 2, dtype=np.float64))
        ang.append(pos[:, i:i + 1].astype(np.float64) * omega[None])
    ang = np.concatenate(ang, axis=-1)
    return np.cos(ang).astype(np.float32), np.sin(ang).astype(np.float32)


def patchify(x: np.ndarray, p: int = 2) -> np.ndarray:
    """[B, C, H, W] -> [B, (H/p)(W/p), C*p*p], feature order (c, ph, pw)."""
    b, c, h, w = x.shape
    x = x.reshape(b, c, h // p, p, w // p, p).transpose(0, 2, 4, 1, 3, 5)
    return x.reshape(b, (h // p) * (w // p), c * p * p)


def unpatchify(x: np.ndarray, h: int, w: int, p: int = 2) -> np.ndarray:
    b, _, f = x.shape
    c = f // (p * p)
    x = x.reshape(b, h // p, w // p, c, p, p).transpose(0, 3, 1, 4, 2, 5)
    return x.reshape(b, c, h, w)
