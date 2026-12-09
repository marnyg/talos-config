"""Qwen3-VL's vision tower on MAX: an image in the prompt of the three text
encoders (Krea 2: 4B, Qwen-Image 2.1: 8B, MiniMax H3: 32B).

A port of ComfyUI v0.45.5 comfy/text_encoders/qwen35.py `Qwen35VisionModel`
with qwen3vl.py's DeepStack mergers, for one image:

- 16 px patches of the frame taken twice (temporal patch 2), in 2x2 block
  order, through a linear patch embedding;
- learned positions from a 48x48 table, bilinear to the image's grid, plus
  2D RoPE (rows on half of a head's pairs, columns on the other) in every
  block; 24 or 27 pre-norm blocks, 16 heads, tanh-GELU MLP;
- the merger: each 2x2 block of tokens to one row of the language model's
  width. DeepStack: the same from three earlier layers, which the language
  model adds to its hidden states at the image rows after its first three
  layers.

Everything the graph does not need to learn is NumPy here: the resize, the
patches, the interpolated positions, the RoPE tables, and the language
model's MRoPE position ids (`mrope_position_ids`).

The tower's weights are 16-bit in all three checkpoints (the language model
around it is quantized) and ComfyUI runs it in FP32; so does this. The tower
amplifies what is rounded on the way: in BF16 its merged rows are 7% from
ComfyUI's, in FP32 2%, and ComfyUI's own differ by 1.2% with and without
TF32 in cuDNN (its patch embedding is a Conv3d). ComfyUI interpolates the
positions in the table's BF16, which `position_embeddings` follows.
talos-config-e6rx.16.
"""
from __future__ import annotations

import math
import time
from pathlib import Path

import numpy as np
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.nn.sequential import ModuleList
from max.experimental.tensor import Tensor, TensorType
from max.graph.weights import WeightData, load_weights
from max.nn.attention.mask_config import MHAMaskVariant
from max.nn.kernels import flash_attention_gpu as _flash_attention_gpu
from max.pipelines.lib.bfloat16_utils import float32_to_bfloat16_as_uint16

flash_attention_gpu = F.functional(_flash_attention_gpu)

FP32 = DType.float32
CONFIGS = {  # width, MLP width, blocks, the blocks DeepStack taps
    "4b": (1024, 4096, 24, (5, 11, 17)),
    "8b": (1152, 4304, 27, (8, 16, 24)),
    "32b": (1152, 4304, 27, (8, 16, 24)),
}
HEADS, PATCH, MERGE, GRID = 16, 16, 2, 48
PATCH_DIM = 3 * 2 * PATCH * PATCH
MIN_PIXELS, MAX_PIXELS = 3136, 12845056
EPS = 1e-6
IMAGE_PAD = 151655  # <|image_pad|>: the one token the image's rows replace


# ---- host side ---------------------------------------------------------------

def smart_resize(height: int, width: int, factor: int = PATCH * MERGE) -> tuple[int, int]:
    """The Qwen2-VL processor's size: multiples of `factor`, pixel count in range."""
    h, w = round(height / factor) * factor, round(width / factor) * factor
    if h * w > MAX_PIXELS:
        beta = math.sqrt(height * width / MAX_PIXELS)
        h, w = max(factor, math.floor(height / beta / factor) * factor), max(factor, math.floor(width / beta / factor) * factor)
    elif h * w < MIN_PIXELS:
        beta = math.sqrt(MIN_PIXELS / (height * width))
        h, w = math.ceil(height * beta / factor) * factor, math.ceil(width * beta / factor) * factor
    return h, w


def resize_bilinear(image: np.ndarray, height: int, width: int) -> np.ndarray:
    """torch's F.interpolate(mode="bilinear", align_corners=False) of [H, W, C], no antialiasing."""
    if image.shape[:2] == (height, width):
        return image

    def taps(n_in: int, n_out: int):
        src = np.maximum((np.arange(n_out, dtype=np.float32) + np.float32(0.5)) * np.float32(n_in / n_out) - np.float32(0.5), 0)
        lo = np.minimum(src.astype(np.int64), n_in - 1)
        return lo, np.minimum(lo + 1, n_in - 1), (src - lo).astype(np.float32)

    y0, y1, fy = taps(image.shape[0], height)
    x0, x1, fx = taps(image.shape[1], width)
    fx = fx[None, :, None]
    rows = image[y0] * (1 - fy)[:, None, None] + image[y1] * fy[:, None, None]
    return (rows[:, x0] * (1 - fx) + rows[:, x1] * fx).astype(np.float32)


def resize_area(image: np.ndarray, height: int, width: int) -> np.ndarray:
    """torch's F.interpolate(mode="area") of [H, W, C] (adaptive average
    pooling: output pixel i is the mean of input pixels floor(i * in / out)
    up to ceil((i + 1) * in / out)), which is ComfyUI's "area" scaling."""
    def weights(n_in: int, n_out: int) -> np.ndarray:
        w = np.zeros((n_out, n_in), dtype=np.float32)
        for i in range(n_out):
            lo, hi = (i * n_in) // n_out, -((-(i + 1) * n_in) // n_out)
            w[i, lo:hi] = 1.0 / (hi - lo)
        return w

    image = np.asarray(image, dtype=np.float32)
    if image.shape[:2] == (height, width):
        return image
    rows = np.einsum("oi,iwc->owc", weights(image.shape[0], height), image)
    return np.einsum("oi,hic->hoc", weights(image.shape[1], width), rows).astype(np.float32)


def patchify(image: np.ndarray) -> tuple[np.ndarray, tuple[int, int]]:
    """Float image [H, W, 3] in [0, 1] -> (patches [gh * gw, 1536], (gh, gw)):
    ComfyUI's process_qwen2vl_images with Qwen3-VL's mean/std 0.5. The image
    goes to `smart_resize`'s size first, which is its own when the sides are
    multiples of 32."""
    image = np.asarray(image[..., :3], dtype=np.float32)
    image = resize_bilinear(image, *smart_resize(*image.shape[:2]))
    gh, gw = image.shape[0] // PATCH, image.shape[1] // PATCH
    x = ((image - np.float32(0.5)) / np.float32(0.5)).transpose(2, 0, 1)
    x = np.stack([x, x], axis=1)  # [C, T = 2, H, W]: the frame twice
    x = x.reshape(3, 2, gh // MERGE, MERGE, PATCH, gw // MERGE, MERGE, PATCH)
    x = x.transpose(2, 5, 3, 6, 0, 1, 4, 7)  # block row, block column, row and column in the block, then a patch
    return np.ascontiguousarray(x.reshape(gh * gw, PATCH_DIM)), (gh, gw)


def block_order(rows: np.ndarray, gh: int, gw: int) -> np.ndarray:
    """[gh * gw, ...] row-major -> the tower's order: 2x2 blocks row-major, row-major inside a block."""
    x = rows.reshape(gh // MERGE, MERGE, gw // MERGE, MERGE, *rows.shape[1:])
    return np.ascontiguousarray(x.transpose(0, 2, 1, 3, *range(4, x.ndim)).reshape(rows.shape))


def bf16_round(x: np.ndarray) -> np.ndarray:
    """float32 values rounded to the nearest bfloat16, as float32."""
    x = np.asarray(x, dtype=np.float32)
    return (float32_to_bfloat16_as_uint16(x.reshape(-1)).astype(np.uint32) << 16).view(np.float32).reshape(x.shape)


def position_embeddings(table: np.ndarray, gh: int, gw: int) -> np.ndarray:
    """fast_pos_embed_interpolate: the 48x48 table, bilinear over the grid, in
    block order. Weights, products and the running sum are BF16, as ComfyUI
    computes them in the table's dtype."""
    def axis(n: int):
        idx = np.linspace(0, GRID - 1, n, dtype=np.float32)
        lo = idx.astype(np.int64)
        return lo, np.minimum(lo + 1, GRID - 1), idx - lo

    y0, y1, fy = axis(gh)
    x0, x1, fx = axis(gw)
    table = table.reshape(GRID, GRID, -1)
    fy, fx = fy[:, None, None], fx[None, :, None]
    r = bf16_round
    out = r(table[y0][:, x0] * r((1 - fy) * (1 - fx)))
    out = r(out + r(table[y0][:, x1] * r((1 - fy) * fx)))
    out = r(out + r(table[y1][:, x0] * r(fy * (1 - fx))))
    out = r(out + r(table[y1][:, x1] * r(fy * fx)))
    return block_order(out.reshape(gh * gw, -1).astype(np.float32), gh, gw)


def rope_tables(gh: int, gw: int, head_dim: int) -> tuple[np.ndarray, np.ndarray]:
    """rot_pos_emb: cos/sin [gh * gw, head_dim / 2], a token's row on the first
    half of the pairs and its column on the second; pair i is (x[i], x[i + head_dim / 2])."""
    dim = head_dim // 2
    inv_freq = (1.0 / (10000.0 ** (np.arange(0, dim, 2, dtype=np.float32) / dim))).astype(np.float32)
    ys, xs = np.meshgrid(np.arange(gh, dtype=np.float32), np.arange(gw, dtype=np.float32), indexing="ij")
    ang = np.concatenate([ys.reshape(-1, 1) * inv_freq, xs.reshape(-1, 1) * inv_freq], axis=-1)
    ang = block_order(ang.astype(np.float32), gh, gw)
    return np.cos(ang), np.sin(ang)


def mrope_position_ids(seq: int, start: int, gh: int, gw: int) -> np.ndarray:
    """ComfyUI's qwen2vl_mrope_position_ids for one image: [3, seq] T/H/W
    positions. The image's rows start at `start` and number gh/2 * gw/2; they
    share one T, count rows on H and columns on W, and the text behind
    continues after the larger of the two."""
    mh, mw = gh // MERGE, gw // MERGE
    end = start + mh * mw
    pos = np.empty((3, seq), dtype=np.float32)
    pos[:, :start] = np.arange(start)
    pos[:, end:] = np.arange(start + max(mh, mw), start + max(mh, mw) + seq - end)
    pos[0, start:end] = start
    pos[1, start:end] = np.repeat(np.arange(start, start + mh), mw)
    pos[2, start:end] = np.tile(np.arange(start, start + mw), mh)
    return pos


def mrope_tables(position_ids: np.ndarray, head_dim: int = 128, theta: float = 5000000.0,
                 dims: tuple[int, int, int] = (24, 20, 20)) -> tuple[np.ndarray, np.ndarray]:
    """Qwen3-VL's interleaved MRoPE: cos/sin [seq, head_dim / 2] from [3, seq]
    (or [seq], text only) positions. Frequency i takes the T position, except
    i = 1, 4, 7... below 3 * dims[1], which take H, and i = 2, 5, 8... below
    3 * dims[2], W. Pair i is (x[i], x[i + head_dim / 2])."""
    position_ids = np.asarray(position_ids, dtype=np.float32)
    if position_ids.ndim == 1:
        position_ids = np.repeat(position_ids[None], 3, axis=0)
    inv_freq = (1.0 / (theta ** (np.arange(0, head_dim, 2, dtype=np.float32) / head_dim))).astype(np.float32)
    freqs = position_ids[:, :, None] * inv_freq[None, None, :]  # [3, seq, head_dim / 2]
    ang = freqs[0].copy()
    for axis in (1, 2):
        idx = slice(axis, dims[axis] * 3, 3)
        ang[:, idx] = freqs[axis][:, idx]
    return np.cos(ang), np.sin(ang)


# ---- graph -------------------------------------------------------------------

def layer_norm(x: Tensor, weight: Tensor, bias: Tensor) -> Tensor:
    x = x - F.mean(x, axis=-1)
    return x * F.rsqrt(F.mean(x * x, axis=-1) + EPS) * weight + bias


def linear(x: Tensor, weight: Tensor, bias: Tensor) -> Tensor:
    """x @ W.T + b in float32 proper. MAX runs a wide float32 matmul on TF32
    tensor cores, 10 mantissa bits of each operand (7.7e-4 from a float64
    product, no way to opt out; max's own minimax_music3 `split_matmul`), so
    x goes in as the part BF16 holds exactly plus the remainder. The weights
    are BF16 in the checkpoints: exact as they are."""
    hi = x.cast(DType.bfloat16).cast(FP32)
    return (hi @ weight.T) + ((x - hi) @ weight.T) + bias


# The functions below take a module's weights in the order of these names,
# which is also the order a streamed tower (max-h3/vision_stream.py) passes
# them as graph inputs.
BLOCK_KEYS = ("norm1.weight", "norm1.bias", "attn.qkv.weight", "attn.qkv.bias", "attn.proj.weight", "attn.proj.bias",
              "norm2.weight", "norm2.bias", "mlp.linear_fc1.weight", "mlp.linear_fc1.bias",
              "mlp.linear_fc2.weight", "mlp.linear_fc2.bias")
MERGER_KEYS = ("norm.weight", "norm.bias", "linear_fc1.weight", "linear_fc1.bias", "linear_fc2.weight", "linear_fc2.bias")


def attention(x: Tensor, cos: Tensor, sin: Tensor, dim: int, qkv_w: Tensor, qkv_b: Tensor,
              proj_w: Tensor, proj_b: Tensor) -> Tensor:
    """x [n, dim]; cos/sin [n, 1, head_dim / 2]."""
    n, head_dim = x.shape[0], dim // HEADS
    qkv = F.reshape(linear(x, qkv_w, qkv_b), [n, 3, HEADS, head_dim])

    def rope(t: Tensor) -> Tensor:  # [n, heads, head_dim], split halves
        re, im = t[..., :head_dim // 2], t[..., head_dim // 2:]
        return F.concat([re * cos - im * sin, re * sin + im * cos], axis=-1)

    q, k, v = (F.unsqueeze(t, 0) for t in (rope(qkv[:, 0]), rope(qkv[:, 1]), qkv[:, 2]))
    out = flash_attention_gpu(q, k, v, mask_variant=MHAMaskVariant.NULL_MASK, scale=math.sqrt(1.0 / head_dim))
    return linear(F.reshape(out, [n, dim]), proj_w, proj_b)


def block(x: Tensor, cos: Tensor, sin: Tensor, dim: int, *w: Tensor) -> Tensor:
    """A pre-norm block; `w` in BLOCK_KEYS order."""
    x = x + attention(layer_norm(x, w[0], w[1]), cos, sin, dim, *w[2:6])
    h = linear(layer_norm(x, w[6], w[7]), w[8], w[9])
    return x + linear(F.gelu(h, approximate="tanh"), w[10], w[11])


def merger(x: Tensor, post: bool, merged: int, *w: Tensor) -> Tensor:
    """Four tokens of a 2x2 block (consecutive rows, `merged` wide together)
    to one row of the language model's width; `w` in MERGER_KEYS order.
    `post`: DeepStack's, which norms the merged row instead of each token."""
    n, group = x.shape[0] // (MERGE * MERGE), MERGE * MERGE
    x = F.rebind(x, [n * group, merged // group])  # the token count is a multiple of four
    x = (layer_norm(F.reshape(x, [n, merged]), w[0], w[1]) if post
         else F.reshape(layer_norm(x, w[0], w[1]), [n, merged]))
    return linear(F.gelu(linear(x, w[2], w[3])), w[4], w[5])


def _weights(module: Module, keys: tuple[str, ...]) -> list[Tensor]:
    out = []
    for key in keys:
        value = module
        for part in key.split("."):
            value = getattr(value, part)
        out.append(value)
    return out


class Linear(Module[[Tensor], Tensor]):
    def __init__(self, n_in: int, n_out: int) -> None:
        self.weight = Tensor.zeros([n_out, n_in], dtype=FP32)
        self.bias = Tensor.zeros([n_out], dtype=FP32)

    def forward(self, x: Tensor) -> Tensor:
        return linear(x, self.weight, self.bias)


class Norm(Module[[Tensor], Tensor]):
    def __init__(self, dim: int) -> None:
        self.weight = Tensor.zeros([dim], dtype=FP32)
        self.bias = Tensor.zeros([dim], dtype=FP32)

    def forward(self, x: Tensor) -> Tensor:
        return layer_norm(x, self.weight, self.bias)


class Attention(Module[..., Tensor]):
    def __init__(self, dim: int) -> None:
        self.dim = dim
        self.qkv = Linear(dim, 3 * dim)
        self.proj = Linear(dim, dim)

    def forward(self, x: Tensor, cos: Tensor, sin: Tensor) -> Tensor:
        return attention(x, cos, sin, self.dim, *_weights(self, ("qkv.weight", "qkv.bias", "proj.weight", "proj.bias")))


class MLP(Module[[Tensor], Tensor]):
    def __init__(self, dim: int, hidden: int) -> None:
        self.linear_fc1 = Linear(dim, hidden)
        self.linear_fc2 = Linear(hidden, dim)

    def forward(self, x: Tensor) -> Tensor:
        return self.linear_fc2(F.gelu(self.linear_fc1(x), approximate="tanh"))


class Block(Module[..., Tensor]):
    def __init__(self, dim: int, hidden: int) -> None:
        self.dim = dim
        self.norm1, self.norm2 = Norm(dim), Norm(dim)
        self.attn, self.mlp = Attention(dim), MLP(dim, hidden)

    def forward(self, x: Tensor, cos: Tensor, sin: Tensor) -> Tensor:
        return block(x, cos, sin, self.dim, *_weights(self, BLOCK_KEYS))


class Merger(Module[[Tensor], Tensor]):
    def __init__(self, dim: int, out: int, post: bool) -> None:
        self.post, self.merged = post, dim * MERGE * MERGE
        self.norm = Norm(self.merged if post else dim)
        self.linear_fc1 = Linear(self.merged, self.merged)
        self.linear_fc2 = Linear(self.merged, out)

    def forward(self, x: Tensor) -> Tensor:
        return merger(x, self.post, self.merged, *_weights(self, MERGER_KEYS))


class Tower(Module[..., Tensor]):
    def __init__(self, dim: int, hidden: int, depth: int, taps: tuple[int, ...], out: int) -> None:
        self.dim, self.taps = dim, taps
        self.patch_embed = Linear(PATCH_DIM, dim)
        self.blocks = ModuleList([Block(dim, hidden) for _ in range(depth)])
        self.merger = Merger(dim, out, post=False)
        self.deepstack_merger_list = ModuleList([Merger(dim, out, post=True) for _ in taps])

    def input_types(self, device) -> tuple[TensorType, ...]:
        half = self.dim // HEADS // 2
        return (TensorType(FP32, ["tokens", PATCH_DIM], device),  # patches, 4 * merged rows
                TensorType(FP32, ["tokens", self.dim], device),   # interpolated positions
                TensorType(FP32, ["tokens", half], device),       # rope cos
                TensorType(FP32, ["tokens", half], device))       # rope sin

    def forward(self, patches: Tensor, positions: Tensor, cos: Tensor, sin: Tensor) -> Tensor:
        """-> [1 + taps, tokens / 4, out] FP32: the merged rows, then DeepStack's."""
        x = self.patch_embed(patches) + positions
        cos, sin = F.unsqueeze(cos, 1), F.unsqueeze(sin, 1)
        deep = []
        for i, block in enumerate(self.blocks):
            x = block(x, cos, sin)
            if i in self.taps:
                deep.append(self.deepstack_merger_list[self.taps.index(i)](x))
        return F.stack([self.merger(x), *deep], axis=0)


class VisionTower:
    """`size`: "4b", "8b" or "32b"; `prefix`: the tower's keys in the text
    encoder checkpoint ("model.visual." or "visual."); `out`: the language
    model's width."""

    def __init__(self, ckpt: Path, dev, size: str, out: int, prefix: str = "model.visual.") -> None:
        t0 = time.monotonic()
        dim, hidden, depth, taps = CONFIGS[size]
        self.dev, self.head_dim = dev, dim // HEADS
        sd = {}
        for key, w in load_weights([Path(ckpt)]).items():
            if not key.startswith(prefix) or key.endswith(".comfy_quant"):
                continue
            name, data = key[len(prefix):], w.data()
            if data.dtype != DType.bfloat16 and len(data.shape) > 1:
                raise NotImplementedError(f"{key} is {data.dtype}: Linear's exact product wants BF16 weights")
            if name in ("pos_embed.weight", "patch_embed.proj.weight"):
                value = np.from_dlpack(data.astype(FP32).data)
                if name == "pos_embed.weight":
                    self.positions = np.array(value)
                    continue
                # Conv3d over one 2 x 16 x 16 patch
                name, data = "patch_embed.weight", WeightData.from_numpy(
                    np.ascontiguousarray(value.reshape(dim, PATCH_DIM)), "patch_embed.weight")
            elif name == "patch_embed.proj.bias":
                name = "patch_embed.bias"
            sd[name] = data if data.dtype == FP32 else data.astype(FP32)
        with F.lazy():
            model = Tower(dim, hidden, depth, taps, out)
            model.to(dev)
        params = set(dict(model.parameters))
        if params ^ set(sd):
            raise KeyError(f"vision tower weights in {Path(ckpt).name}: missing {sorted(params - set(sd))[:6]}, "
                           f"unused {sorted(set(sd) - params)[:6]}")
        self.run = model.compile(*model.input_types(dev), weights=sd)
        print(f"vision tower ({size}: {depth} blocks of {dim}) ready in {time.monotonic() - t0:.1f}s", flush=True)

    def encode(self, image: np.ndarray) -> tuple[np.ndarray, np.ndarray, tuple[int, int]]:
        """Float image [H, W, 3] in [0, 1] -> (the image's rows for the language
        model [n, out], DeepStack's [3, n, out], the patch grid (gh, gw)); n = gh/2 * gw/2."""
        patches, (gh, gw) = patchify(image)
        cos, sin = rope_tables(gh, gw, self.head_dim)
        inputs = (patches, position_embeddings(self.positions, gh, gw), cos, sin)
        out = self.run(*(Tensor.from_dlpack(np.ascontiguousarray(x, dtype=np.float32)).to(self.dev)
                         for x in inputs)).to_numpy()
        return out[0], out[1:], (gh, gw)
