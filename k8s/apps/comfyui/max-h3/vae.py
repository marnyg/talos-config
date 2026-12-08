"""MiniMax H3 Image VAE decoder on MAX.

A port of ComfyUI v0.45.5 comfy/ldm/minimax/vae.py for `MiniMaxH3ImageVAE`
decoding one image: a 1x1 post-quant conv, then a 24-block ViT (1024 wide,
16 heads of 64, 2D split-half RoPE over 32 of a head's channels, RMS
pre-norms, gated-SiLU FFN, per-channel residual scales) over 16x16-latent
tiles of 256 tokens + 4 register tokens + 1 zero token, 16x16 RGB per token.

ComfyUI always decodes this VAE in 256 px tiles (64 px minimum overlap,
linear blends); `tiled_decode` is that code in NumPy. So the graph has one
shape, [tiles, 261, 1024], and all tiles of an image go through a block
together.

The block is compiled with its weights as inputs (stream.py): the decoder
is 0.8 GB and the DiT leaves less than that at 2048^2. BF16 where ComfyUI
runs fp16; the embedding and the output head are FP32.

The encoder (`VAEEncoder`, reference images, talos-config-e6rx.17) is the
other half of that file: a causal 3D conv net which for one frame is a 2D
one (a conv's last temporal slice), GroupNorm + SiLU, reflect padding, four
2x downsamples, also over 256 px tiles; ComfyUI conditions on a posterior
sample drawn with torch's seed-42 noise, reproduced here.

talos-config-e6rx.12.
"""
from __future__ import annotations

import math
import time
from pathlib import Path

import numpy as np
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.nn.norm.rms_norm import rms_norm
from max.experimental.tensor import Tensor, TensorType
from max.driver import Buffer
from max.graph.weights import WeightData, load_weights
from max.nn.attention.mask_config import MHAMaskVariant
from max.nn.kernels import flash_attention_gpu as _flash_attention_gpu

import stream

flash_attention_gpu = F.functional(_flash_attention_gpu)

BF16, FP32 = DType.bfloat16, DType.float32
DIM, HEADS, DIM_HEAD = 1024, 16, 64
ROPE_HALF = 16  # rotated pairs (i, i + 16); channels 32:64 pass through
TILE = 16  # latent pixels
PATCH = 16  # image pixels per latent pixel
TOKENS = TILE * TILE
SEQ = TOKENS + 5  # + 4 register tokens + 1 zero token
EPS = 1e-5
TILE_OVERLAP_MIN = 64  # image pixels

# comfy/ldm/minimax/vae.py
LATENTS_MEAN = np.array([
    0.858090341091156, -0.9606591463088989, 1.0661640167236328, -0.5090325474739075,
    -0.2727581858634949, -1.3675414323806763, -0.2553254961967468, -0.26907554268836975,
    -0.5376840829849243, -0.0464097298681736, 0.6657370328903198, 0.19690127670764923,
    -0.5460608005523682, -0.4035342037677765, -0.23683024942874908, 0.25928452610969543,
    -0.30133944749832153, 0.211341992020607, -1.1206848621368408, 0.3581933379173279,
    -0.04225143790245056, 0.2604829967021942, 0.22864092886447906, 0.7056031823158264,
], dtype=np.float32)
LATENTS_STD = np.array([
    1.2223774194717407, 1.2767263650894165, 1.68317747116088865, 1.7549455165863037,
    1.5636216402053833, 2.194143533706665, 0.96531379222869875, 1.05698859691619875,
    0.841948926448822, 0.7729952931404114, 1.8955937623977661, 0.946841835975647,
    0.7996809482574463, 0.44988900423049925, 0.7197399735450745, 0.69362932443618775,
    2.961095094680786, 2.7694199085235595, 3.0496184825897215, 2.1088054180145265,
    3.276226282119751, 3.1627357006073, 2.28168129920959475, 2.6127843856811525,
], dtype=np.float32)
PIXEL_MEAN = np.array([0.485, 0.456, 0.406], dtype=np.float32)
PIXEL_STD = np.array([0.229, 0.224, 0.225], dtype=np.float32)

# One block's weights in graph-input order. Matrices are uploaded transposed
# ([in, out]): `x @ w.T` on a runtime weight copies the matrix first.
BLOCK_WEIGHTS = (
    "norm1.weight", "attn.to_qkv.weight", "attn.to_qkv.bias", "attn.to_out.weight", "attn.to_out.bias",
    "scale1", "norm2.weight", "ff.w1.weight", "ff.w1.bias", "ff.w2.weight", "ff.w2.bias", "scale2",
)
BLOCK_SHAPES = ([DIM], [DIM, 3 * DIM], [3 * DIM], [DIM, DIM], [DIM], [DIM], [DIM],
                [DIM, 8 * DIM], [8 * DIM], [4 * DIM, DIM], [DIM], [DIM])


def _rope(x: Tensor, cos: Tensor, sin: Tensor) -> Tensor:
    """x [B, S, heads, 64]; cos/sin [S, 16]."""
    cos = F.reshape(cos.cast(x.dtype), [1, SEQ, 1, ROPE_HALF])
    sin = F.reshape(sin.cast(x.dtype), [1, SEQ, 1, ROPE_HALF])
    first, second = x[..., :ROPE_HALF], x[..., ROPE_HALF:2 * ROPE_HALF]
    return F.concat([first * cos - second * sin, first * sin + second * cos, x[..., 2 * ROPE_HALF:]], axis=-1)


class Block(Module[..., Tensor]):
    """One decoder TransformerBlock; every weight is an input."""

    qk_ones: Tensor  # the q/k RMSNorms have no weight

    def __init__(self) -> None:
        self.qk_ones = Tensor.zeros([DIM_HEAD], dtype=BF16)

    def input_types(self, device) -> tuple[TensorType, ...]:
        return (
            TensorType(BF16, ["tiles", SEQ, DIM], device),
            TensorType(FP32, [SEQ, ROPE_HALF], device),
            TensorType(FP32, [SEQ, ROPE_HALF], device),
        ) + tuple(TensorType(BF16, shape, device) for shape in BLOCK_SHAPES)

    def forward(
        self, x: Tensor, cos: Tensor, sin: Tensor, norm1: Tensor, qkv_w: Tensor, qkv_b: Tensor,
        out_w: Tensor, out_b: Tensor, scale1: Tensor, norm2: Tensor, w1_w: Tensor, w1_b: Tensor,
        w2_w: Tensor, w2_b: Tensor, scale2: Tensor,
    ) -> Tensor:
        tiles = x.shape[0]
        rows = tiles * SEQ
        x = F.reshape(x, [rows, DIM])
        # Per head, the 192 outputs are [q | k | v].
        qkv = F.reshape(rms_norm(x, norm1, EPS) @ qkv_w + qkv_b, [tiles, SEQ, HEADS, 3 * DIM_HEAD])
        q, k, v = qkv[..., :DIM_HEAD], qkv[..., DIM_HEAD:2 * DIM_HEAD], qkv[..., 2 * DIM_HEAD:]
        q = _rope(rms_norm(q, self.qk_ones, EPS), cos, sin)
        k = _rope(rms_norm(k, self.qk_ones, EPS), cos, sin)
        attn = flash_attention_gpu(q, k, v, mask_variant=MHAMaskVariant.NULL_MASK,
                                   scale=math.sqrt(1.0 / DIM_HEAD))
        x = x + (F.reshape(attn, [rows, DIM]) @ out_w + out_b) * scale1
        gate, up = F.chunk(rms_norm(x, norm2, EPS) @ w1_w + w1_b, 2, axis=-1)
        x = x + ((F.silu(gate) * up) @ w2_w + w2_b) * scale2
        return F.reshape(x, [tiles, SEQ, DIM])


class Embed(Module[[Tensor], Tensor]):
    """Latent tile tokens [tiles, 256, 24] -> [tiles, 261, 1024]: the 1x1
    post-quant conv, the patch embedding, the register and zero tokens. FP32."""

    post_weight: Tensor
    post_bias: Tensor
    embed_weight: Tensor
    embed_bias: Tensor
    suffix: Tensor

    def __init__(self) -> None:
        self.post_weight = Tensor.zeros([24, 24], dtype=FP32)
        self.post_bias = Tensor.zeros([24], dtype=FP32)
        self.embed_weight = Tensor.zeros([DIM, 24], dtype=FP32)
        self.embed_bias = Tensor.zeros([DIM], dtype=FP32)
        self.suffix = Tensor.zeros([SEQ - TOKENS, DIM], dtype=FP32)

    def forward(self, z: Tensor) -> Tensor:
        tiles = z.shape[0]
        x = F.reshape(z, [tiles * TOKENS, 24]) @ self.post_weight.T + self.post_bias
        x = F.reshape(x @ self.embed_weight.T + self.embed_bias, [tiles, TOKENS, DIM])
        suffix = F.broadcast_to(F.reshape(self.suffix, [1, SEQ - TOKENS, DIM]), [tiles, SEQ - TOKENS, DIM])
        return F.concat([x, suffix], axis=1).cast(BF16)


class Head(Module[[Tensor], Tensor]):
    """LayerNorm + projection of the 256 image tokens, in FP32."""

    norm_weight: Tensor
    norm_bias: Tensor
    proj_weight: Tensor
    proj_bias: Tensor

    def __init__(self) -> None:
        self.norm_weight = Tensor.zeros([DIM], dtype=FP32)
        self.norm_bias = Tensor.zeros([DIM], dtype=FP32)
        self.proj_weight = Tensor.zeros([3 * PATCH * PATCH, DIM], dtype=FP32)
        self.proj_bias = Tensor.zeros([3 * PATCH * PATCH], dtype=FP32)

    def forward(self, x: Tensor) -> Tensor:
        x = x[:, :TOKENS, :].cast(FP32)
        x = F.layer_norm(x, self.norm_weight, self.norm_bias, EPS)
        return x @ self.proj_weight.T + self.proj_bias


def rope_tables() -> tuple[np.ndarray, np.ndarray]:
    """ComfyUI's RotaryEmbeddingND(32, base 100, 2 axes) over a 16x16 tile's
    token ids, as it computes them: ids in fp16, angles in FP32, table in fp16.
    The 5 suffix tokens sit at the origin."""
    coords = (np.arange(TILE, dtype=np.float16) + np.float16(0.5)) / np.float16(TILE)
    coords = (np.float16(2.0) * coords - np.float16(1.0)).astype(np.float32)
    ids = np.stack(np.meshgrid(coords, coords, indexing="ij"), axis=-1).reshape(TOKENS, 2)
    ids = np.concatenate([ids, np.zeros((SEQ - TOKENS, 2), dtype=np.float32)])
    inv_freq = np.float32(1.0) / np.power(np.float32(100.0), np.arange(0, 1, 2 * 2 / 32, dtype=np.float32))
    angles = (np.float32(2.0 * math.pi) * ids[:, :, None] * inv_freq[None, None, :]).reshape(SEQ, ROPE_HALF)
    return (np.cos(angles).astype(np.float16).astype(np.float32),
            np.sin(angles).astype(np.float16).astype(np.float32))


def split_tiles(length: int, tile: int = TILE * PATCH) -> tuple[list[int], list[int]]:
    """MiniMaxH3VideoVAE.split_tiles: tile starts and the overlaps between
    neighbours, in image pixels (multiples of 16)."""
    if tile >= length:
        return [0], []
    n = math.ceil(length / tile)
    while True:
        overlaps = [TILE_OVERLAP_MIN] * (n - 1)
        remaining = tile * n - sum(overlaps) - length
        if remaining >= 0:
            break
        n += 1
    for i in range(remaining // PATCH):
        overlaps[i % (n - 1)] += PATCH
    starts = [0]
    for overlap in overlaps:
        starts.append(starts[-1] + tile - overlap)
    return starts, overlaps


def _blend(a: np.ndarray, b: np.ndarray, extent: int, axis: int) -> np.ndarray:
    """MiniMaxH3VideoVAE.blend: the last `extent` of a faded into the first of b."""
    extent = min(a.shape[axis], b.shape[axis], extent)
    shape = [1] * a.ndim
    shape[axis] = extent
    weight_b = (np.arange(extent, dtype=np.float32) / np.float32(extent)).reshape(shape)
    tail = np.take(a, range(a.shape[axis] - extent, a.shape[axis]), axis=axis)
    head = np.take(b, range(extent), axis=axis)
    blended = tail * (np.float32(1.0) - weight_b) + head * weight_b
    if extent < b.shape[axis]:
        return np.concatenate([blended, np.take(b, range(extent, b.shape[axis]), axis=axis)], axis=axis)
    return blended


def blend_tiles(tiles: np.ndarray, height: int, width: int) -> np.ndarray:
    """MiniMaxH3VideoVAE.tiled_decode's canvas: `tiles` [rows * cols, 3, 256, 256]
    in row-major order -> [3, height, width]. A tile blends against its
    neighbours as already blended."""
    y_idx, y_overlap = split_tiles(height)
    x_idx, x_overlap = split_tiles(width)
    size = TILE * PATCH
    canvas = np.empty((3, height, width), dtype=np.float32)
    strip = None
    out_y = 0
    for i in range(len(y_idx)):
        new_strip = None
        left_tail = None
        out_x = 0
        for j in range(len(x_idx)):
            tile = tiles[i * len(x_idx) + j]
            if i > 0:
                tile = _blend(strip[:, :, x_idx[j]:x_idx[j] + size], tile, y_overlap[i - 1], axis=-2)
            if j > 0:
                tile = _blend(left_tail, tile, x_overlap[j - 1], axis=-1)
            if j < len(x_idx) - 1:
                left_tail = tile[:, :, -x_overlap[j]:].copy()
                tile = tile[:, :, :-x_overlap[j]]
            if i < len(y_idx) - 1:
                if new_strip is None:
                    new_strip = np.empty((3, y_overlap[i], width), dtype=np.float32)
                new_strip[:, :, out_x:out_x + tile.shape[-1]] = tile[:, -y_overlap[i]:, :]
                tile = tile[:, :-y_overlap[i], :]
            canvas[:, out_y:out_y + tile.shape[-2], out_x:out_x + tile.shape[-1]] = tile
            tile_height = tile.shape[-2]
            out_x += tile.shape[-1]
        strip = new_strip
        out_y += tile_height
    return canvas


class VAEDecoder:
    """H3 Image latent [1, 24, 1, h, w] (h, w >= 16) -> float image [H, W, 3] in [0, 1]."""

    def __init__(self, ckpt: Path, dev, resident: bool = False, batch: int = 8) -> None:
        t0 = time.monotonic()
        self.dev, self.batch = dev, batch
        sd = {k: w.data().to_buffer().to_numpy() for k, w in load_weights([Path(ckpt)]).items()
              if k.startswith(("decoder.", "post_quant_conv."))}
        f32 = {k: np.array(v, dtype=np.float32) for k, v in sd.items() if ".transformer_blocks." not in k}
        layers = 1 + max(int(k.split(".")[2]) for k in sd if k.startswith("decoder.transformer_blocks."))
        blocks = []
        for i in range(layers):
            block = []
            for name in BLOCK_WEIGHTS:
                value = np.asarray(sd[f"decoder.transformer_blocks.{i}.{name}"], dtype=np.float32)
                if value.ndim == 2:
                    value = value.T
                block.append((stream.bf16_bits(value), BF16))
            blocks.append(block)
        self.weights = stream.BlockWeights(blocks, dev, resident=resident)

        def weight(value: np.ndarray, dtype: DType) -> WeightData:
            raw = stream.bf16_bits(value) if dtype == BF16 else np.ascontiguousarray(value, dtype=np.float32)
            return WeightData(Buffer.from_numpy(raw).view(dtype, raw.shape), "", dtype, raw.shape)

        with F.lazy():
            embed, block, head = Embed(), Block(), Head()
            for module in (embed, block, head):
                module.to(dev)
        self.embed = embed.compile(TensorType(FP32, ["tiles", TOKENS, 24], dev), weights={
            "post_weight": weight(f32["post_quant_conv.weight"].reshape(24, 24), FP32),
            "post_bias": weight(f32["post_quant_conv.bias"], FP32),
            "embed_weight": weight(f32["decoder.x_embedder.weight"], FP32),
            "embed_bias": weight(f32["decoder.x_embedder.bias"], FP32),
            "suffix": weight(np.concatenate([f32["decoder.register_tokens"].reshape(4, DIM),
                                             np.zeros((1, DIM), dtype=np.float32)]), FP32),
        })
        self.block = block.compile(*block.input_types(dev),
                                   weights={"qk_ones": weight(np.ones(DIM_HEAD, np.float32), BF16)})
        self.head = head.compile(TensorType(BF16, ["tiles", SEQ, DIM], dev), weights={
            "norm_weight": weight(f32["decoder.norm_out.weight"], FP32),
            "norm_bias": weight(f32["decoder.norm_out.bias"], FP32),
            "proj_weight": weight(f32["decoder.proj_out.weight"], FP32),
            "proj_bias": weight(f32["decoder.proj_out.bias"], FP32),
        })
        cos, sin = rope_tables()
        self.cos, self.sin = stream.upload(cos, FP32, dev), stream.upload(sin, FP32, dev)
        self.times: dict[str, float] = {}
        print(f"VAE decoder ({layers} blocks, {self.weights.bytes / 2**20:.0f} MiB "
              f"{'resident' if resident else 'streamed'}) ready in {time.monotonic() - t0:.1f}s", flush=True)

    def decode_tiles(self, z: np.ndarray) -> np.ndarray:
        """[N, 24, 16, 16] VAE-space latent tiles -> the decoder's raw [N, 3, 256, 256]."""
        n = z.shape[0]
        tokens = np.ascontiguousarray(z.reshape(n, 24, TOKENS).transpose(0, 2, 1), dtype=np.float32)
        t0 = time.monotonic()
        xs = [self.embed(stream.upload(tokens[i:i + self.batch], FP32, self.dev)) for i in range(0, n, self.batch)]
        for i in range(len(self.weights)):
            weights = self.weights.device(i)
            for j in range(len(xs)):
                xs[j] = self.block(xs[j], self.cos, self.sin, *weights)
                # Executions are queued: unsynchronized, every chunk's 86 MB
                # arena is alive at once (1.3 GB for the 121 tiles of 2048^2),
                # which does not fit beside a resident DiT.
                self.dev.synchronize()
        out = np.concatenate([self.head(x).to_numpy() for x in xs])
        self.times["blocks"] = time.monotonic() - t0
        out = out.reshape(n, TILE, TILE, 3, PATCH, PATCH).transpose(0, 3, 1, 4, 2, 5)
        return np.ascontiguousarray(out).reshape(n, 3, TILE * PATCH, TILE * PATCH)

    def decode(self, latent: np.ndarray) -> np.ndarray:
        t0 = time.monotonic()
        if latent.ndim != 5 or latent.shape[:3] != (1, 24, 1) or min(latent.shape[-2:]) < TILE:
            raise ValueError(f"expected a [1, 24, 1, h >= 16, w >= 16] latent, got {latent.shape}")
        z = latent[0, :, 0] * LATENTS_STD[:, None, None] + LATENTS_MEAN[:, None, None]
        height, width = z.shape[-2] * PATCH, z.shape[-1] * PATCH
        ys, xs = split_tiles(height)[0], split_tiles(width)[0]
        tiles = np.stack([z[:, y // PATCH:y // PATCH + TILE, x // PATCH:x // PATCH + TILE]
                          for y in ys for x in xs])
        image = blend_tiles(self.decode_tiles(tiles), height, width)
        image = np.clip(image * PIXEL_STD[:, None, None] + PIXEL_MEAN[:, None, None], 0.0, 1.0)
        self.times["total"] = time.monotonic() - t0
        return np.ascontiguousarray(image.transpose(1, 2, 0))


# ---- encoder (reference images) ---------------------------------------------

ENC_CH = (128, 256, 256, 512, 512, 1024)  # a level's width; levels 0-3 end in a 2x downsample
ENC_DOWN = 4
ENCODE_SEED = 42  # comfy/ldm/minimax/vae.py IMAGE_ENCODE_SEED


def torch_randn(seed: int, shape) -> np.ndarray:
    """torch.randn(shape, generator=torch.Generator().manual_seed(seed)) on
    the CPU in float32, for 16 values or more: MT19937 seeded as torch seeds
    it, a 24-bit uniform per value, then Box-Muller over blocks of 16 (value
    j with value j + 8); a tail shorter than 16 redraws the last 16."""
    n = int(np.prod(shape))
    if n < 16:
        raise ValueError("torch draws fewer than 16 values another way")
    state = np.random.RandomState(seed)

    def uniform(count: int) -> np.ndarray:
        raw = state.randint(0, 2**32, size=count, dtype=np.uint64).astype(np.uint32)
        return (raw & np.uint32((1 << 24) - 1)).astype(np.float32) * np.float32(2.0**-24)

    def box_muller(block: np.ndarray) -> None:
        radius = np.sqrt(np.float32(-2.0) * np.log(np.float32(1.0) - block[:, :8]))
        theta = np.float32(2.0 * math.pi) * block[:, 8:]
        block[:, :8], block[:, 8:] = radius * np.cos(theta), radius * np.sin(theta)

    out = uniform(n)
    box_muller(out[:n - n % 16].reshape(-1, 16))
    if n % 16:
        out[n - 16:] = uniform(16)
        box_muller(out[n - 16:].reshape(1, 16))
    return out.reshape(shape)


def blend_moments(tiles: np.ndarray, height: int, width: int) -> np.ndarray:
    """MiniMaxH3VideoVAE.tiled_encode's assembly: `tiles` [rows * cols, C, 16, 16]
    in row-major order -> [C, height / 16, width / 16]. Unlike the decoder's
    canvas, a tile blends against its neighbours as they were encoded."""
    y_idx, y_overlap = split_tiles(height)
    x_idx, x_overlap = split_tiles(width)
    y_overlap, x_overlap = [o // PATCH for o in y_overlap], [o // PATCH for o in x_overlap]
    cols = len(x_idx)
    rows = []
    for i in range(len(y_idx)):
        row = []
        for j in range(cols):
            tile = tiles[i * cols + j]
            if i > 0:
                tile = _blend(tiles[(i - 1) * cols + j], tile, y_overlap[i - 1], axis=-2)
            if j > 0:
                tile = _blend(tiles[i * cols + j - 1], tile, x_overlap[j - 1], axis=-1)
            if i < len(y_idx) - 1:
                tile = tile[:, :-y_overlap[i], :]
            if j < cols - 1:
                tile = tile[:, :, :-x_overlap[j]]
            row.append(tile)
        rows.append(np.concatenate(row, axis=-1))
    return np.concatenate(rows, axis=-2)


class VAEEncoder:
    """Float image [H, W, 3] in [0, 1] (H, W multiples of 16, 256 or more)
    -> H3 Image latent [1, 24, 1, H / 16, W / 16], normalized as the DiT
    takes it and `VAEDecoder.decode` does (ComfyUI's VAEEncode)."""

    def __init__(self, ckpt: Path, dev, dtype: DType = BF16, batch: int = 4) -> None:
        from max.engine import InferenceSession
        from max.graph import DeviceRef, Graph, ops
        from max.graph import TensorType as GraphTensorType
        from max.nn.conv import Conv2d
        from max.nn.layer import LayerList
        from max.nn.layer import Module as GraphModule
        from max.nn.norm.group_norm import GroupNorm

        t0 = time.monotonic()
        self.dev, self.batch = dev, batch
        device = DeviceRef.from_device(dev)
        size = TILE * PATCH

        def conv(k: int, n_in: int, n_out: int, stride: int = 1):
            return Conv2d(kernel_size=k, in_channels=n_in, out_channels=n_out, dtype=dtype, stride=stride,
                          padding=0, device=device, has_bias=True, permute=True)

        def norm(n: int):
            return GroupNorm(32, n, eps=1e-6, device=device)

        def reflect(x, top: int, bottom: int, left: int, right: int):
            return ops.pad(x, [0, 0, 0, 0, top, bottom, left, right], mode="reflect")

        def norm_conv(norm, conv, x):  # CausalConv3d(x, pre_norm=norm) for a 3x3 kernel
            return conv(reflect(ops.silu(norm(x)), 1, 1, 1, 1))

        class Res(GraphModule):
            def __init__(self, n_in: int, n_out: int) -> None:
                super().__init__()
                self.norm1, self.conv1 = norm(n_in), conv(3, n_in, n_out)
                self.norm2, self.conv2 = norm(n_out), conv(3, n_out, n_out)
                self.shortcut = n_in != n_out
                if self.shortcut:
                    self.nin_shortcut = conv(1, n_in, n_out)

            def __call__(self, x):
                h = norm_conv(self.norm1, self.conv1, x)
                if self.shortcut:
                    x = self.nin_shortcut(x)
                return norm_conv(self.norm2, self.conv2, h) + x

        class Down(GraphModule):
            def __init__(self, n: int) -> None:
                super().__init__()
                self.conv = conv(3, n, n, stride=2)

            def __call__(self, x):
                return self.conv(reflect(x, 0, 1, 0, 1))

        class Level(GraphModule):
            def __init__(self, n_in: int, n_out: int, down: bool) -> None:
                super().__init__()
                self.block = LayerList([Res(n_in, n_out), Res(n_out, n_out)])
                self.down = down
                if down:
                    self.downsample = Down(n_out)

            def __call__(self, x):
                x = self.block[1](self.block[0](x))
                return self.downsample(x) if self.down else x

        class Encoder(GraphModule):
            def __init__(self) -> None:
                super().__init__()
                self.conv_in = conv(3, 3, ENC_CH[0])
                self.down = LayerList([Level(ENC_CH[max(i - 1, 0)], n, i < ENC_DOWN) for i, n in enumerate(ENC_CH)])
                self.norm_out, self.conv_out = norm(ENC_CH[-1]), conv(3, ENC_CH[-1], 48)

            def __call__(self, x):
                x = self.conv_in(reflect(x, 1, 1, 1, 1))
                for level in self.down:
                    x = level(x)
                return norm_conv(self.norm_out, self.conv_out, x)

        class Net(GraphModule):
            def __init__(self) -> None:
                super().__init__()
                self.encoder, self.quant_conv = Encoder(), conv(1, 48, 48)

            def __call__(self, x):
                return ops.cast(self.quant_conv(self.encoder(ops.cast(x, dtype))), FP32)

        weights = {}
        for key, w in load_weights([Path(ckpt)]).items():
            if not key.startswith(("encoder.", "quant_conv.")):
                continue
            value = np.array(w.data().to_buffer().to_numpy(), dtype=np.float32)
            if value.ndim == 5:  # one frame: the causal padding is zeros, only the last temporal slice sees it
                value = value[:, :, -1]
            data = WeightData.from_numpy(np.ascontiguousarray(value), key)
            weights[key] = data if ".norm" in key or dtype == FP32 else data.astype(dtype)
        net = Net()
        net.load_state_dict(weights, weight_alignment=1, strict=True)
        with Graph("h3_vae_encoder", input_types=(GraphTensorType(FP32, ["tiles", 3, size, size], device=device),)) as g:
            g.output(net(g.inputs[0].tensor))
        self.model = InferenceSession(devices=[dev]).load(g, weights_registry=net.state_dict())
        self.times: dict[str, float] = {}
        print(f"VAE encoder ready in {time.monotonic() - t0:.1f}s", flush=True)

    def moments(self, image: np.ndarray) -> np.ndarray:
        """[H, W, 3] in [0, 1] -> the posterior's [48, H / 16, W / 16]: mean, log variance."""
        height, width, _ = image.shape
        size = TILE * PATCH
        if height % PATCH or width % PATCH or min(height, width) < size:
            raise ValueError(f"image {width}x{height}: sides must be multiples of {PATCH}, {size} or more")
        x = ((image - PIXEL_MEAN) / PIXEL_STD).transpose(2, 0, 1)
        ys, xs = split_tiles(height)[0], split_tiles(width)[0]
        tiles = np.ascontiguousarray(np.stack([x[:, y:y + size, c:c + size] for y in ys for c in xs]), dtype=np.float32)
        out = []
        for i in range(0, len(tiles), self.batch):
            out.append(self.model.execute(Buffer.from_numpy(tiles[i:i + self.batch]).to(self.dev))[0].to_numpy())
        return blend_moments(np.concatenate(out), height, width)

    def encode(self, image: np.ndarray) -> np.ndarray:
        t0 = time.monotonic()
        moments = self.moments(image)
        mean, logvar = moments[:24], moments[24:]
        noise = torch_randn(ENCODE_SEED, (1, 24, 1, *mean.shape[-2:]))[0, :, 0]
        z = mean + np.exp(np.float32(0.5) * np.clip(logvar, -30.0, 20.0)) * noise
        z = (z - LATENTS_MEAN[:, None, None]) / LATENTS_STD[:, None, None]
        self.times["total"] = time.monotonic() - t0
        return np.ascontiguousarray(z[None, :, None], dtype=np.float32)
