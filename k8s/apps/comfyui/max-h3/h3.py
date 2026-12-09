"""MiniMax H3 Image DiT on Modular MAX (module v3 API).

This is a DiT-only port of ComfyUI's comfy/ldm/minimax/model.py. It supports
BF16-dequantized weights and packed W4A8 with custom Hadamard, dynamic-INT8
activation and fused signed-INT8 MMA kernels. Text encoding and VAE are outside
this package.

The host owns the packed layout, AdaLN curve lookup, partial split-half RoPE
tables and PDD head selection. The graph consumes already-patchified visual
rows in checkpoint order: [reference images | target image]. Text rows are
refined in the graph and prepended to those visual rows.

Spike talos-config-vnb4.
"""
from __future__ import annotations

import math
from pathlib import Path

import sys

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

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "max-common"))
import nvfp4  # noqa: E402  shared with max-krea2

flash_attention_gpu = F.functional(_flash_attention_gpu)

BF16 = DType.bfloat16
FP32 = DType.float32
KERNELS = Path(__file__).parent / "kernels"
HIDDEN = 5376
HEADS = 56
HEAD_DIM = 128
INNER = HEADS * HEAD_DIM
FFN = 14336
TEXT_DIM = 5120
PATCH_DIM = 24 * 1 * 2 * 2
ROPE_DIM = 96
ROPE_HALF = ROPE_DIM // 2
VISUAL_COND_TIMESTEP = 0.999
PDD_STEPS = 6
PDD_SIGMAS = np.array(
    [1.0, 0.9675236940383911, 0.8875485062599182, 0.75,
     0.5327739119529724, 0.23200887441635132, 0.0],
    dtype=np.float32,
)


class RMSNorm(Module[[Tensor], Tensor]):
    weight: Tensor

    def __init__(self, dim: int, eps: float = 1e-5) -> None:
        self.weight = Tensor.zeros([dim], dtype=BF16)
        self.eps = eps

    def forward(self, x: Tensor) -> Tensor:
        return rms_norm(x, self.weight, self.eps)


class FP32Linear(Module[[Tensor], Tensor]):
    weight: Tensor
    bias: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim], dtype=FP32)
        self.bias = Tensor.zeros([out_dim], dtype=FP32)

    def forward(self, x: Tensor) -> Tensor:
        return x @ self.weight.T + self.bias


class CurveLinear(Module[[Tensor], Tensor]):
    """The checkpoint's FP16-weight/BF16-bias curve projection, run in FP32."""

    weight: Tensor
    bias: Tensor

    def __init__(self, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, 8], dtype=DType.float16)
        self.bias = Tensor.zeros([out_dim], dtype=BF16)

    def forward(self, x: Tensor) -> Tensor:
        # MAX 26.7's GEMV fails for M=1, K=8, N=96768. Eight explicit
        # terms are tiny here and preserve the FP32 AdaLN projection.
        weight = self.weight.cast(FP32)
        out = self.bias.cast(FP32)
        for i in range(8):
            column = F.reshape(weight[:, i], [1, self.weight.shape[0]])
            out = out + x[:, i:i + 1] * column
        return out


def apply_rope(x: Tensor, cos: Tensor, sin: Tensor) -> Tensor:
    """Per-head partial split-half RoPE: rotate 96 of 128 channels.

    x is [1, S, heads, 128], cos/sin are [S, 48]. Pairs are (i, i+48),
    not adjacent pairs; channels 96:128 pass through unchanged.
    """
    seq = x.shape[1]
    cos = F.reshape(cos.cast(x.dtype), [1, seq, 1, ROPE_HALF])
    sin = F.reshape(sin.cast(x.dtype), [1, seq, 1, ROPE_HALF])
    first = x[..., :ROPE_HALF]
    second = x[..., ROPE_HALF:ROPE_DIM]
    rotated = F.concat(
        [first * cos - second * sin, first * sin + second * cos], axis=-1
    )
    return F.concat([rotated, x[..., ROPE_DIM:]], axis=-1)


class W4A8Linear(Module[[Tensor], Tensor]):
    """Canonical packed W4A8 projection with custom Mojo INT8 kernels."""

    weight: Tensor
    weight_s_rel: Tensor
    weight_s_channel: Tensor
    weight_codebook: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim // 2], dtype=DType.int8)
        self.weight_s_rel = Tensor.zeros(
            [out_dim, in_dim // 16], dtype=DType.float8_e4m3fn
        )
        self.weight_s_channel = Tensor.zeros([out_dim], dtype=FP32)
        self.weight_codebook = Tensor.zeros([16], dtype=FP32)

    def forward(self, x: Tensor) -> Tensor:
        m, k, n = x.shape[0], x.shape[1], self.weight.shape[0]
        xq, xs = F.custom(
            "h3_convrot_quant", device=x.device, values=[x],
            out_types=[
                TensorType(DType.int8, [m, k], x.device),
                TensorType(FP32, [m], x.device),
            ],
        )
        return F.custom(
            "h3_w4a8_linear", device=x.device,
            values=[xq, xs, self.weight, self.weight_s_rel,
                    self.weight_codebook, self.weight_s_channel],
            out_types=[TensorType(BF16, [m, n], x.device)],
        )[0]


# E4M3 max * E2M1 max: Comfy's per-tensor activation scale is amax / this.
NVFP4_RANGE = 448.0 * 6.0


class NVFP4Linear(Module[[Tensor], Tensor]):
    """NVFP4 W4A4: kernels/h3_nvfp4.mojo activation quantization, then MAX's
    native block-scaled matmul.

    Activations are quantized against Comfy's dynamic per-tensor scale
    g = bf16(amax|x| / (448 * 6)), so the FP8 block scales use their whole
    range (`global_scale`, the default). Without it g = 1 (max-krea2's
    choice): blocks above amax 2688 saturate and blocks under ~0.09 get
    subnormal scales; parity measures the difference. MAX's own
    quantize_dynamic_block_scaled is not used: it takes g only as a host
    constant and needs a few hundred MiB of free pool at launch, which the
    2048^2 model does not have.
    """

    weight: Tensor
    weight_scale: Tensor
    weight_scale_2: Tensor

    def __init__(self, in_dim: int, out_dim: int, global_scale: bool = True) -> None:
        self.global_scale = global_scale
        self.weight = Tensor.zeros([out_dim, in_dim // 2], dtype=DType.uint8)
        # Comfy's stored order is already MAX's rank-5 SF-atom layout.
        self.weight_scale = Tensor.zeros(
            [out_dim // 128, in_dim // 64, 32, 4, 4], dtype=DType.float8_e4m3fn)
        self.weight_scale_2 = Tensor.zeros([], dtype=FP32)

    def forward(self, x: Tensor) -> Tensor:
        m, k = x.shape[0], x.shape[1]
        x = x.cast(BF16)
        if self.global_scale:
            # g[0] = bf16(amax|x| / (448 * 6)) as Comfy computes it; the
            # rest of the tensor is the kernel's partial maxima. (F.max over
            # the flattened tensor took 1-1.6 ms per projection.)
            g = F.custom("h3_nvfp4_scale", device=x.device, values=[x],
                         out_types=[TensorType(FP32, [1 + 1024], x.device)])[0]
        else:
            g = F.reshape(F.constant(1.0, FP32, device=x.device), [1])
        x_fp4, x_scales = F.custom(
            "h3_nvfp4_quant", device=x.device, values=[x, g],
            out_types=[
                TensorType(DType.uint8, [m, k // 2], x.device),
                TensorType(DType.float8_e4m3fn, [(m + 127) // 128, k // 64, 32, 4, 4], x.device),
            ],
        )
        # No block_scales_interleave on the weight scales: on a bound weight
        # MAX folds it into setup and keeps a second copy of every layer's.
        y = dynamic_block_scaled_matmul(
            x_fp4, self.weight, x_scales, self.weight_scale,
            tensor_sf=1.0, sf_vector_size=16, out_type=BF16,
        )
        # The matmul's tensor_sf must be a host scalar; g and weight_scale_2
        # live on the device, so they are applied here, in FP32, as Comfy's
        # epilogue does.
        return (y.cast(FP32) * (self.weight_scale_2 * g[0])).cast(BF16)


def prepare_nvfp4_weight(name: str, value: WeightData, swapped: bool = False) -> WeightData:
    """Comfy's packed NVFP4 weight/scales -> what NVFP4Linear binds: low
    nibble first, block scales as the rank-5 tensor (../max-common/nvfp4.py).
    `swapped`: the file is an nvfp4.swapped_checkpoint."""
    return nvfp4.prepare(name, value, scales="rank5", swapped=swapped)


def qk_norm_rope(qkv: Tensor, q_weight: Tensor, k_weight: Tensor, cos: Tensor, sin: Tensor) -> tuple[Tensor, Tensor]:
    """q_norm/k_norm + apply_rope for both, straight from the fused qkv
    [S, 3 * INNER] output, in one kernel (kernels/h3_attn.mojo)."""
    t = TensorType(BF16, [1, qkv.shape[0], HEADS, HEAD_DIM], qkv.device)
    q, k = F.custom("h3_qk_norm_rope", device=qkv.device,
                    values=[qkv, q_weight, k_weight, cos, sin], out_types=[t, t])
    return q, k


def int8_attention(q: Tensor, k: Tensor, v: Tensor) -> Tensor:
    """INT8 attention (kernels/h3_attn.mojo) on [1, S, H, 128] BF16 q/k/v,
    softmax scale 1/sqrt(128), no mask -> [S, H * 128] BF16. S may be
    symbolic: the kernels read every shape at run time."""
    seq, heads = q.shape[1], q.shape[2]
    padded = (seq + 63) // 64 * 64
    dev = q.device
    q8, qs, k8, ks, vt, vs, _, _ = F.custom(
        "h3_attn_prep", device=dev, values=[q, k, v],
        out_types=[
            TensorType(DType.int8, [heads, seq, HEAD_DIM], dev),
            TensorType(FP32, [heads, seq], dev),
            TensorType(DType.int8, [heads, padded, HEAD_DIM], dev),
            TensorType(FP32, [heads, padded], dev),
            TensorType(DType.int8, [heads, HEAD_DIM, padded], dev),
            TensorType(FP32, [heads, HEAD_DIM], dev),
            TensorType(FP32, [heads, HEAD_DIM], dev),  # scratch: K mean
            TensorType(FP32, [heads, (seq + 127) // 128, 2, HEAD_DIM], dev),  # scratch
        ],
    )
    return F.custom(
        "h3_int8_attention", device=dev, values=[q8, qs, k8, ks, vt, vs],
        out_types=[TensorType(BF16, [seq, heads * HEAD_DIM], dev)],
    )[0]


def make_linear(in_dim: int, out_dim: int, quant: str) -> Module:
    if quant == "w4a8":
        return W4A8Linear(in_dim, out_dim)
    if quant in ("nvfp4", "nvfp4_unit"):
        return NVFP4Linear(in_dim, out_dim, global_scale=quant == "nvfp4")
    if quant == "bf16":
        return Linear(in_dim, out_dim, bias=False)
    raise NotImplementedError(quant)


class Attention(Module[..., Tensor]):
    def __init__(self, quant: str = "bf16", attn: str = "bf16") -> None:
        self.attn = attn  # "bf16": MAX flash attention; "int8": kernels/h3_attn.mojo
        self.heads = HEADS
        self.head_dim = HEAD_DIM
        self.qkv_proj = make_linear(HIDDEN, INNER * 3, quant)
        self.q_norm = RMSNorm(HEAD_DIM)
        self.k_norm = RMSNorm(HEAD_DIM)
        self.out_proj = make_linear(INNER, HIDDEN, quant)

    def forward(self, x: Tensor, rope: tuple[Tensor, Tensor] | None = None) -> Tensor:
        seq = x.shape[0]
        qkv = self.qkv_proj(x)
        if self.attn == "int8" and rope is not None:
            q, k = qk_norm_rope(qkv, self.q_norm.weight, self.k_norm.weight, *rope)
            v = F.reshape(F.chunk(qkv, 3, axis=-1)[2], [1, seq, HEADS, HEAD_DIM])
            return self.out_proj(int8_attention(q, k, v))
        q, k, v = F.chunk(qkv, 3, axis=-1)
        q = F.reshape(q, [1, seq, HEADS, HEAD_DIM])
        k = F.reshape(k, [1, seq, HEADS, HEAD_DIM])
        v = F.reshape(v, [1, seq, HEADS, HEAD_DIM])
        q, k = self.q_norm(q), self.k_norm(k)
        if rope is not None:
            q, k = apply_rope(q, *rope), apply_rope(k, *rope)
        if self.attn == "int8":
            return self.out_proj(int8_attention(q, k, v))
        out = flash_attention_gpu(
            q, k, v, mask_variant=MHAMaskVariant.NULL_MASK,
            scale=math.sqrt(1.0 / HEAD_DIM),
        )
        return self.out_proj(F.reshape(out, [seq, INNER]))


class MLP(Module[[Tensor], Tensor]):
    def __init__(self, quant: str = "bf16") -> None:
        self.fc1 = make_linear(HIDDEN, FFN * 2, quant)
        self.fc2 = make_linear(FFN, HIDDEN, quant)

    def forward(self, x: Tensor) -> Tensor:
        gate, up = F.chunk(self.fc1(x), 2, axis=-1)
        return self.fc2(F.silu(gate) * up)


class AdaLNProj(Module[[Tensor], Tensor]):
    """t_emb -> FP32 [time levels * modalities, expand * HIDDEN] table.

    Row `level * modalities + tag` holds `expand` HIDDEN-wide chunks. The
    table stays this small: `adaln_affine` and `adaln_gated_add` index it by
    token instead of gathering per-token copies.
    """

    def __init__(self, expand: int, modalities: int) -> None:
        self.expand = expand
        self.modalities = modalities
        self.linear = CurveLinear(expand * HIDDEN * modalities)

    def forward(self, t_emb: Tensor) -> Tensor:
        levels = t_emb.shape[0]
        x = self.linear(t_emb)  # no SiLU for curve-table checkpoints
        return F.reshape(x, [levels * self.modalities, self.expand * HIDDEN])


def adaln_affine(x: Tensor, table: Tensor, rows: Tensor, scale: int, shift: int) -> Tensor:
    """x * (1 + table[rows, scale chunk]) + table[rows, shift chunk], in BF16."""
    return F.custom(
        "h3_adaln_affine", device=x.device, values=[x, table, rows],
        out_types=[TensorType(BF16, x.shape, x.device)],
        parameters={"scale_chunk": scale, "shift_chunk": shift},
    )[0]


def adaln_gated_add(x: Tensor, y: Tensor, table: Tensor, rows: Tensor, gate: int) -> Tensor:
    """x + y * table[rows, gate chunk], in BF16."""
    return F.custom(
        "h3_adaln_gated_add", device=x.device, values=[x, y, table, rows],
        out_types=[TensorType(BF16, x.shape, x.device)],
        parameters={"gate_chunk": gate},
    )[0]


class RefinerBlock(Module[[Tensor], Tensor]):
    def __init__(self) -> None:
        self.norm1 = RMSNorm(HIDDEN)
        self.norm2 = RMSNorm(HIDDEN)
        self.attn = Attention()
        self.mlp = MLP()

    def forward(self, x: Tensor) -> Tensor:
        x = x + self.attn(self.norm1(x))
        return x + self.mlp(self.norm2(x))


class TokenRefiner(Module[[Tensor], Tensor]):
    def __init__(self) -> None:
        self.blocks = ModuleList([RefinerBlock() for _ in range(2)])
        self.final_norm = RMSNorm(HIDDEN)

    def forward(self, x: Tensor) -> Tensor:
        for block in self.blocks:
            x = block(x)
        return self.final_norm(x)


class DiTBlock(Module[..., Tensor]):
    def __init__(self, quant: str = "bf16", attn: str = "bf16") -> None:
        self.norm1 = RMSNorm(HIDDEN)
        self.norm2 = RMSNorm(HIDDEN)
        self.attn = Attention(quant, attn)
        self.mlp = MLP(quant)
        self.adaln_proj = AdaLNProj(6, 3)

    def forward(
        self, x: Tensor, t_emb: Tensor, mod_indices: Tensor,
        rope: tuple[Tensor, Tensor],
    ) -> Tensor:
        # Chunks: shift_msa, scale_msa, gate_msa, shift_mlp, scale_mlp, gate_mlp.
        table = self.adaln_proj(t_emb)
        h = adaln_affine(self.norm1(x), table, mod_indices, scale=1, shift=0)
        x = adaln_gated_add(x, self.attn(h, rope), table, mod_indices, gate=2)
        h = adaln_affine(self.norm2(x), table, mod_indices, scale=4, shift=3)
        return adaln_gated_add(x, self.mlp(h), table, mod_indices, gate=5)


class FinalLayer(Module[..., Tensor]):
    def __init__(self) -> None:
        self.norm = RMSNorm(HIDDEN)
        self.adaln_proj = AdaLNProj(2, 1)

    def forward(
        self, x: Tensor, t_emb: Tensor, target_indices: Tensor,
        pdd_weight: Tensor, pdd_bias: Tensor,
    ) -> Tensor:
        table = self.adaln_proj(t_emb)  # chunks: shift, scale
        h = adaln_affine(self.norm(x), table, target_indices, scale=1, shift=0)
        return h.cast(FP32) @ pdd_weight.T + pdd_bias


class TextRefiner(Module[[Tensor], Tensor]):
    """The text side of the DiT by itself: conditioning [rows, 5120] FP32 ->
    the rows the blocks take [rows, 5376], FP32 for the host (BF16 values).
    It does not depend on the step, and its weights are 1.5 GiB of BF16."""

    def __init__(self) -> None:
        self.condition_proj = Linear(TEXT_DIM, HIDDEN, bias=True)
        self.token_refiner = TokenRefiner()

    def input_types(self, device) -> tuple[TensorType, ...]:
        return (TensorType(FP32, ["text_rows", TEXT_DIM], device),)

    def forward(self, context: Tensor) -> Tensor:
        return self.token_refiner(self.condition_proj(context.cast(BF16))).cast(FP32)


class H3ImageDiT(Module[..., Tensor]):
    """`refined`: the context input is `TextRefiner`'s output instead of
    the conditioning, and the refiner is not part of this graph."""

    def __init__(self, layers: int = 2, quant: str = "bf16", attn: str = "bf16", refined: bool = False) -> None:
        self.refined = refined
        self.video_patch_proj = FP32Linear(PATCH_DIM, HIDDEN)
        if not refined:
            self.condition_proj = Linear(TEXT_DIM, HIDDEN, bias=True)
            self.token_refiner = TokenRefiner()  # 256 text tokens: BF16 attention
        self.blocks = ModuleList([DiTBlock(quant, attn) for _ in range(layers)])
        self.final_layer = FinalLayer()

    def input_types(
        self, device, visual_rows: int, text_rows: int | str, time_levels: int,
        target_rows: int,
    ) -> tuple[TensorType, ...]:
        """`text_rows` may be a name ("text_rows"): the graph then takes any
        prompt length. The packed-row inputs get a second symbol (MAX takes
        no expressions in a graph signature); forward() rebinds it to
        text_rows + visual_rows, which is checked at run time."""
        seq_rows = "seq_rows" if isinstance(text_rows, str) else text_rows + visual_rows
        return (
            TensorType(FP32, [visual_rows, PATCH_DIM], device),
            TensorType(FP32, [text_rows, HIDDEN if self.refined else TEXT_DIM], device),
            TensorType(FP32, [time_levels, 8], device),
            TensorType(DType.int64, [seq_rows], device),
            TensorType(DType.int64, [target_rows], device),
            TensorType(FP32, [seq_rows, ROPE_HALF], device),
            TensorType(FP32, [seq_rows, ROPE_HALF], device),
            TensorType(FP32, [PATCH_DIM, HIDDEN], device),
            TensorType(FP32, [PATCH_DIM], device),
        )

    def forward(
        self, visual: Tensor, context: Tensor, t_emb: Tensor,
        mod_indices: Tensor, target_indices: Tensor, rope_cos: Tensor,
        rope_sin: Tensor, pdd_weight: Tensor, pdd_bias: Tensor,
    ) -> Tensor:
        visual = self.video_patch_proj(visual).cast(BF16)
        context = context.cast(BF16)
        if not self.refined:
            context = self.token_refiner(self.condition_proj(context))
        text_rows = context.shape[0]
        x = F.concat([context, visual], axis=0)
        mod_indices = F.rebind(mod_indices, [x.shape[0]])
        rope_cos = F.rebind(rope_cos, [x.shape[0], ROPE_HALF])
        rope_sin = F.rebind(rope_sin, [x.shape[0], ROPE_HALF])
        for block in self.blocks:
            x = block(x, t_emb, mod_indices, (rope_cos, rope_sin))
        target = x[text_rows + visual.shape[0] - target_indices.shape[0]:]
        return -self.final_layer(target, t_emb, target_indices, pdd_weight, pdd_bias)


# ---- host-side packed layout, sigma and RoPE ---------------------------

def patchify(x: np.ndarray) -> np.ndarray:
    """[B,24,T,H,W] -> [B*T*(H/2)*(W/2),96], Comfy's (c,pt,ph,pw) order."""
    b, c, t, h, w = x.shape
    if t != 1 or h % 2 or w % 2:
        raise ValueError(f"initial image port expects [B,C,1,evenH,evenW], got {x.shape}")
    x = x.reshape(b, c, t, 1, h // 2, 2, w // 2, 2)
    x = x.transpose(0, 2, 4, 6, 1, 3, 5, 7)
    return np.ascontiguousarray(x.reshape(-1, c * 4), dtype=np.float32)


def unpatchify(rows: np.ndarray, h: int, w: int) -> np.ndarray:
    """One image's [tokens,96] -> [1,24,1,H,W]."""
    x = rows.reshape(1, h // 2, w // 2, 24, 1, 2, 2)
    x = x.transpose(0, 3, 4, 1, 5, 2, 6)
    return np.ascontiguousarray(x.reshape(1, 24, 1, h, w), dtype=np.float32)


def _axis_from_sqrt_area(dim: int, sqrt_area: float) -> np.ndarray:
    ratio = dim / sqrt_area
    n = dim // 2
    return (np.arange(n, dtype=np.float64) * (ratio / n) + (1.0 - ratio) / 2.0) * 32.0


def _frame_grid(h: int, w: int) -> np.ndarray:
    area = math.sqrt(h * w)
    hh, ww = np.meshgrid(
        _axis_from_sqrt_area(h, area), _axis_from_sqrt_area(w, area), indexing="ij"
    )
    return np.stack([hh.reshape(-1), ww.reshape(-1)], axis=-1)


def packed_layout(
    text_rows: int, target_h: int, target_w: int,
    refs: list[tuple[int, int]] | None = None,
) -> tuple[np.ndarray, list[tuple[int, int, str]]]:
    """Return float64 [S,3] positions and contiguous (start,stop,kind) segments."""
    refs = refs or []
    positions = [np.zeros((text_rows, 3), dtype=np.float64)]
    positions[0][:, 0] = np.arange(text_rows, dtype=np.float64)
    segments = [(0, text_rows, "text")]
    row = text_rows
    cursor = float(text_rows)
    for ref_h, ref_w in refs:
        frame = _frame_grid(ref_h, ref_w)
        pos = np.empty((frame.shape[0], 3), dtype=np.float64)
        pos[:, 0], pos[:, 1:] = cursor, frame
        positions.append(pos)
        segments.append((row, row + len(pos), "ref_img"))
        row += len(pos)
        cursor += 1.0
    frame = _frame_grid(target_h, target_w)
    pos = np.empty((frame.shape[0], 3), dtype=np.float64)
    pos[:, 0], pos[:, 1:] = cursor, frame
    positions.append(pos)
    segments.append((row, row + len(pos), "video"))
    return np.concatenate(positions), segments


def rope_tables(position_ids: np.ndarray, inv_freq: np.ndarray) -> tuple[np.ndarray, np.ndarray]:
    per_axis = position_ids.astype(np.float32)[..., None] * inv_freq.reshape(1, 1, -1)
    half = np.concatenate([per_axis[:, 0], per_axis[:, 1], per_axis[:, 2]], axis=-1)
    return np.cos(half).astype(np.float32), np.sin(half).astype(np.float32)


def reference_rows(latent: np.ndarray, noise: np.ndarray, aug: float = VISUAL_COND_TIMESTEP) -> np.ndarray:
    """Comfy's `_cond_video_rows`: a reference latent's rows, not rounded to
    BF16, with 0.1% of noise mixed in. `noise` [rows, 96] is torch's CPU
    randn seeded with the sampler's seed (vae.torch_randn)."""
    return (np.float32(aug) * patchify(latent) + np.float32(1.0 - aug) * noise).astype(np.float32)


def adaln_curve(table: np.ndarray, values: list[float]) -> np.ndarray:
    t = np.asarray(values, dtype=np.float32)
    pos = np.clip(t, 0.0, 1.0) * (table.shape[0] - 1)
    i0 = np.minimum(np.floor(pos).astype(np.int64), table.shape[0] - 2)
    frac = (pos - i0)[:, None]
    return (table[i0] * (1.0 - frac) + table[i0 + 1] * frac).astype(np.float32)


def pdd_head(
    weight: np.ndarray, bias: np.ndarray, sigma: float,
    sample_sigmas: np.ndarray, grid: np.ndarray = PDD_SIGMAS,
) -> tuple[np.ndarray, np.ndarray]:
    """Select/blend the PDD head bank exactly as Comfy's FinalLayer does."""
    n = len(grid) - 1
    i = int(np.argmin(np.abs(sample_sigmas - sigma)))
    sigma_next = float(sample_sigmas[min(i + 1, len(sample_sigmas) - 1)])
    start, stop = (min(range(n + 1), key=lambda k: abs(float(grid[k]) - s))
                   for s in (sigma, sigma_next))
    start = min(start, n - 1)
    stop = max(stop, start + 1)
    dt = np.asarray([grid[k] - grid[k + 1] for k in range(start, stop)], dtype=np.float32)
    weights = dt / np.sum(dt, dtype=np.float32)
    rows = weight.reshape(n, PATCH_DIM, HIDDEN)
    brows = bias.reshape(n, PATCH_DIM)
    first = max(start, 1)
    selected = weights[first - start:]
    return (
        np.ascontiguousarray(rows[0] + np.einsum("n,noi->oi", selected, rows[first:stop])),
        np.ascontiguousarray(brows[0] + np.einsum("n,no->o", selected, brows[first:stop])),
    )


def prepare_inputs(
    x: np.ndarray, context: np.ndarray, sigma: float, sample_sigmas: np.ndarray,
    adaln_table: np.ndarray, inv_freq: np.ndarray, pdd_weight: np.ndarray,
    pdd_bias: np.ndarray, refs: list[np.ndarray] | None = None,
    text_token_tags: np.ndarray | None = None, ref_rows: list[np.ndarray] | None = None,
) -> dict[str, np.ndarray]:
    """Build all dynamic graph inputs for one Comfy-compatible forward.

    `refs`: reference latents [..., h, w]. `ref_rows`: their rows as the DiT
    is to embed them (`reference_rows`), default the latents' own."""
    refs = refs or []
    if context.ndim == 3:
        if context.shape[0] != 1:
            raise ValueError("H3 supports batch size 1")
        context = context[0]
    text_rows = context.shape[0]
    target_h, target_w = x.shape[-2:]
    ref_shapes = [(r.shape[-2], r.shape[-1]) for r in refs]
    positions, segments = packed_layout(text_rows, target_h, target_w, ref_shapes)
    t = 1.0 - sigma
    ref_t = max(t, VISUAL_COND_TIMESTEP)
    unique_t = sorted({t} | ({ref_t} if refs else set()))
    t_row = {value: i for i, value in enumerate(unique_t)}
    mod_indices = np.empty(positions.shape[0], dtype=np.int64)
    for start, stop, kind in segments:
        if kind == "text":
            tags = (np.ones(stop - start, dtype=np.int64) if text_token_tags is None
                    else np.asarray(text_token_tags, dtype=np.int64))
            if tags.shape != (stop - start,):
                raise ValueError(f"text_token_tags must have {(stop - start,)}, got {tags.shape}")
            mod_indices[start:stop] = t_row[t] * 3 + tags
        else:
            level = ref_t if kind == "ref_img" else t
            mod_indices[start:stop] = t_row[level] * 3  # visual tag = 0
    visual = np.concatenate([*(ref_rows or (patchify(r) for r in refs)), patchify(x)])
    head_w, head_b = pdd_head(pdd_weight, pdd_bias, sigma, sample_sigmas)
    cos, sin = rope_tables(positions, inv_freq)
    return {
        "visual": visual,
        "context": np.ascontiguousarray(context, dtype=np.float32),
        "t_emb": adaln_curve(adaln_table, unique_t),
        "mod_indices": mod_indices,
        "target_indices": np.full(x.shape[-1] // 2 * (x.shape[-2] // 2), t_row[t], dtype=np.int64),
        "rope_cos": cos,
        "rope_sin": sin,
        "pdd_weight": head_w,
        "pdd_bias": head_b,
        "position_ids": positions,
        "unique_t": np.asarray(unique_t, dtype=np.float32),
    }
