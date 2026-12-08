"""The pieces around the Krea 2 DiT: sampler and VAE decode (MAX).

Mirrors what ComfyUI v0.45.5 does for the bench.py krea2_turbo graph:

- sampling: `ModelSamplingFlux` (shift 1.15) + `CONST` prediction, the
  `simple` scheduler and the `euler` sampler at cfg 1. With CONST the
  model output is the velocity, so an Euler step is x += v * (s' - s).
- latent format: Wan 2.1 (16 channels, per-channel mean/std).
- VAE: the Qwen-Image VAE (Wan 2.1 architecture) from MAX's own
  `autoencoder_kl_qwen_image`, with ComfyUI's checkpoint names mapped onto
  the diffusers names MAX expects. The encoder is for reference images
  (talos-config-e6rx.17).

Talos spike talos-config-j1kd, task talos-config-02g7.
"""
from __future__ import annotations

import math
import time
from pathlib import Path

import numpy as np
from max.dtype import DType
from max.engine import InferenceSession
from max.graph import DeviceRef, Graph, TensorType, ops
from max.graph.weights import load_weights

import krea2

# comfy/latent_formats.py Wan21
LATENTS_MEAN = np.array([
    -0.7571, -0.7089, -0.9113, 0.1075, -0.1745, 0.9653, -0.1517, 1.5508,
    0.4134, -0.0715, 0.5517, -0.3632, -0.1922, -0.9497, 0.2503, -0.2921,
], dtype=np.float32).reshape(1, 16, 1, 1)
LATENTS_STD = np.array([
    2.8184, 1.4541, 2.3275, 2.6558, 1.2196, 1.7708, 2.6052, 2.0743,
    3.2687, 2.1526, 2.8652, 1.5579, 1.6382, 1.1253, 2.8251, 1.9160,
], dtype=np.float32).reshape(1, 16, 1, 1)


def latent_out(latent: np.ndarray) -> np.ndarray:
    """Wan21.process_out: model-space latent -> VAE-space latent."""
    return latent * LATENTS_STD + LATENTS_MEAN


def latent_in(latent: np.ndarray) -> np.ndarray:
    """Wan21.process_in: VAE-space latent -> model-space latent."""
    return (latent - LATENTS_MEAN) / LATENTS_STD


# ---- sampler -------------------------------------------------------------

def flux_sigmas(steps: int, shift: float = 1.15, timesteps: int = 10000) -> np.ndarray:
    """`simple` scheduler over ModelSamplingFlux, float32 like torch."""
    t = np.arange(1, timesteps + 1, dtype=np.float32) / np.float32(timesteps)
    e = np.float32(math.exp(shift))
    table = e / (e + (np.float32(1.0) / t - np.float32(1.0)))
    ss = timesteps / steps
    sigs = [table[-(1 + int(x * ss))] for x in range(steps)] + [np.float32(0.0)]
    return np.array(sigs, dtype=np.float32)


def euler(velocity, x: np.ndarray, sigmas: np.ndarray, callback=None) -> np.ndarray:
    """k-diffusion sample_euler for a CONST (flow) model; velocity(x, sigma) -> v."""
    for i in range(len(sigmas) - 1):
        v = velocity(x, sigmas[i])
        if callback is not None:
            callback(i, x, x - v * sigmas[i])
        x = x + v * (sigmas[i + 1] - sigmas[i])
    return x


# ---- DiT -------------------------------------------------------------------

def load_dit(ckpt: Path, quant: str, dev, layers: int = 28, lora_rank: int = 0, lokr: dict | None = None,
             nibble_cache: Path | None = None, attn: str = "bf16"):
    """Compile Krea2DiT on `dev`; returns the compiled callable.

    lora_rank > 0 adds the LoRA side path (krea2.install_lora); `lokr`
    ({path: (a1, b1, a2, b2)}, lora.lokr_shapes) adds the LoKr path. With
    either, this returns (callable, lora.Packer) and the callable takes the
    packed inputs (LoRA A, B[, LoKr w1, w2]). `nibble_cache`: a directory
    for the NVFP4 checkpoint stored in MAX's nibble order (once), which
    saves the host copy of the codes MAX would keep (nvfp4.checkpoint).
    `attn`: "int8" runs the 28 blocks' attention on max-h3's INT8 kernel.
    """
    from max.experimental import functional as F

    t0 = time.monotonic()
    sd = {}
    source, swapped = krea2.nvfp4.checkpoint(ckpt, nibble_cache if quant.startswith("nvfp4") else None)
    for k, w in load_weights([source]).items():
        if k.startswith("blocks.") and int(k.split(".")[1]) >= layers:
            continue
        w = w.data()
        if quant.startswith("nvfp4"):
            w = krea2.prepare_nvfp4_weight(k, w, swapped)
        sd[k] = w
    sd = krea2.remap_keys(sd)
    with F.lazy():
        model = krea2.Krea2DiT(layers=layers, quant=quant, attn=attn)
        layout = krea2.install_lora(model, lora_rank, lokr) if (lora_rank or lokr) else {}
        model.to(dev)
    sd = {krea2.lora_weight_key(k, layout): v for k, v in sd.items()}
    params = set(dict(model.parameters))
    if params - set(sd):
        raise KeyError(f"DiT weights missing from {ckpt}: {sorted(params - set(sd))[:8]}")
    run = model.compile(*model.input_types(dev), weights=sd,
                        custom_extensions=([krea2.KERNELS] if quant != "fp8_scaled" else [])
                        + ([krea2.ATTN_KERNELS] if attn == "int8" else []))
    print(f"DiT ({quant}, {attn} attention, {layers} blocks{f', LoRA rank {lora_rank}' if lora_rank else ''}"
          f"{f', LoKr on {len(lokr)} layers' if lokr else ''}) ready in {time.monotonic() - t0:.1f}s")
    if layout:
        import lora

        return run, lora.Packer(layout, lora_rank, model.lora_sizes)
    return run


class DiTVelocity:
    """velocity(x, sigma) for the sampler: host latent in, host velocity out."""

    def __init__(self, run, dev, cond: np.ndarray, height: int, width: int, extra: tuple = ()) -> None:
        from max.experimental.tensor import Tensor

        self._tensor, self.run, self.dev = Tensor, run, dev
        self.h, self.w = height, width
        b, txt, _ = cond.shape
        cos, sin = krea2.rope_tables(txt, height // 2, width // 2)
        self.ctx = self._gpu(cond.reshape(b, txt, 12, 2560))
        self.cos, self.sin = self._gpu(cos), self._gpu(sin)
        self.extra = tuple(extra)  # e.g. the packed LoRA A, B (device tensors)
        self.times: list[float] = []

    def _gpu(self, arr):
        return self._tensor.from_dlpack(np.ascontiguousarray(arr, dtype=np.float32)).to(self.dev)

    def __call__(self, x: np.ndarray, sigma) -> np.ndarray:
        t0 = time.monotonic()
        temb = krea2.timestep_embedding(np.array([sigma], dtype=np.float32))
        out = self.run(self._gpu(krea2.patchify(x)), self.ctx, self._gpu(temb), self.cos, self.sin, *self.extra)
        v = krea2.unpatchify(out.to_numpy(), self.h, self.w)
        self.times.append(time.monotonic() - t0)
        return v


# ---- VAE -------------------------------------------------------------------

_RESNET = {"residual.0.": "norm1.", "residual.2.": "conv1.", "residual.3.": "norm2.",
           "residual.6.": "conv2.", "shortcut.": "conv_shortcut."}


def comfy_vae_decoder_key(key: str) -> str | None:
    """ComfyUI/Wan VAE checkpoint name -> MAX QwenImageDecoder3d name (None: unused)."""
    if key.startswith("conv2."):
        return "post_quant_conv." + key[len("conv2."):]
    if not key.startswith("decoder.") or ".time_conv." in key:
        return None
    k = key[len("decoder."):]
    for a, b in (("conv1.", "conv_in."), ("head.0.", "norm_out."), ("head.2.", "conv_out.")):
        if k.startswith(a):
            return b + k[len(a):]

    def resnet(prefix: str, rest: str) -> str:
        for a, b in _RESNET.items():
            if rest.startswith(a):
                return prefix + b + rest[len(a):]
        raise KeyError(key)

    part, idx, rest = k.split(".", 2)
    idx = int(idx)
    if part == "middle":
        if idx == 1:
            return "mid_block.attentions.0." + rest
        return resnet(f"mid_block.resnets.{idx // 2}.", rest)
    if part == "upsamples":
        level, j = divmod(idx, 4)
        if j == 3:
            return f"up_blocks.{level}.upsamplers.0.{rest}"
        return resnet(f"up_blocks.{level}.resnets.{j}.", rest)
    raise KeyError(key)


class VAEDecoder:
    """Qwen-Image VAE decoder, T=1: model latent [1,16,h,w] -> uint8 HWC image."""

    def __init__(self, ckpt: Path, dev, dtype: DType = DType.bfloat16) -> None:
        from max.pipelines.architectures.autoencoders.autoencoder_kl_qwen_image import (
            QwenImageDecoder3d,
            _transform_decoder_weights,
        )
        from max.pipelines.architectures.autoencoders.model_config import (
            AutoencoderKLQwenImageConfigBase,
        )

        t0 = time.monotonic()
        raw = {}
        for k, w in load_weights([Path(ckpt)]).items():
            name = comfy_vae_decoder_key(k)
            if name is not None:
                raw[name] = w.data()
        sd = _transform_decoder_weights(raw, dtype)
        device = DeviceRef.from_device(dev)
        decoder = QwenImageDecoder3d(AutoencoderKLQwenImageConfigBase(device=device, dtype=dtype))
        decoder.load_state_dict(sd, weight_alignment=1, strict=True)

        # Three graphs instead of one: each graph's activation arena is
        # allocated whole, and the single-graph one is 2.2 GiB at 1024²,
        # more than is left beside resident DiT + text encoder. Same math.
        def low(x):  # latent -> [B, 192, 4h, 4w]
            x = decoder.conv_in(decoder.post_quant_conv(ops.cast(x, dtype)))
            x = decoder.mid_block(x)
            return decoder.up_blocks[1](decoder.up_blocks[0](x))

        def head(x):  # [B, 96, 8h, 8w] -> RGB
            x = ops.silu(decoder.norm_out(decoder.up_blocks[3](x)))
            return ops.cast(decoder.conv_out(x), DType.float32)

        stages = [(DType.float32, 16, low), (dtype, 192, decoder.up_blocks[2]), (dtype, 96, head)]
        session = InferenceSession(devices=[dev])
        weights = decoder.state_dict()
        self.stages = []
        for i, (in_dtype, ch, fn) in enumerate(stages):
            with Graph(f"krea2_vae_decoder_{i}", input_types=(
                    TensorType(in_dtype, ["batch", ch, "height", "width"], device=device),)) as g:
                g.output(fn(g.inputs[0].tensor))
            self.stages.append(session.load(g, weights_registry=weights))
        self.dev = dev
        print(f"VAE decoder ready in {time.monotonic() - t0:.1f}s")

    def decode_float(self, latent: np.ndarray, vae_space: bool = False) -> np.ndarray:
        """Model-space latent -> float image [H, W, 3] in [0, 1] (ComfyUI's VAEDecode).

        `vae_space`: the latent already went through `latent_out` (as
        ComfyUI's sampler output does).
        """
        z = latent if vae_space else latent_out(latent)
        h, w = z.shape[-2:]
        if h * w > self.tile_above:
            out = self._tiled(z)
        else:
            out = self._decode(z)
        img = np.clip((np.clip(out, -1.0, 1.0) + 1.0) / 2.0, 0.0, 1.0)
        return img[0].transpose(1, 2, 0)

    tile_above = 128 * 128  # latent pixels; larger latents decode in tiles
    tile, overlap = 96, 16  # latent pixels (768 / 128 image pixels)

    def _tiled(self, z: np.ndarray) -> np.ndarray:
        """Overlapping tiles, linearly feathered across the overlap: bounds the
        activation arena (~2 GiB untiled at 1280²) by the tile size. Not
        bit-exact (each tile's mid-block attention sees only the tile)."""
        _, _, h, w = z.shape
        t, o = self.tile, self.overlap

        def starts(n):
            if n <= t:
                return [0]
            s = list(range(0, n - t, t - o))
            return s + [n - t]

        def ramp(n, first, last):  # weights along one axis of a tile, image pixels
            r = np.ones(n, dtype=np.float32)
            f = o * 8
            edge = (np.arange(f, dtype=np.float32) + 0.5) / f
            if not first:
                r[:f] = edge
            if not last:
                r[-f:] = edge[::-1]
            return r

        out = np.zeros((1, 3, h * 8, w * 8), dtype=np.float32)
        weight = np.zeros((h * 8, w * 8), dtype=np.float32)
        ys, xs = starts(h), starts(w)
        for y in ys:
            for x in xs:
                th, tw = min(t, h), min(t, w)
                tile = self._decode(z[:, :, y:y + th, x:x + tw])
                m = np.outer(ramp(th * 8, y == ys[0], y == ys[-1]), ramp(tw * 8, x == xs[0], x == xs[-1]))
                out[:, :, y * 8:(y + th) * 8, x * 8:(x + tw) * 8] += tile * m
                weight[y * 8:(y + th) * 8, x * 8:(x + tw) * 8] += m
                self.dev.synchronize()
        return out / weight

    def _decode(self, z: np.ndarray) -> np.ndarray:
        from max.driver import Buffer

        buf = Buffer.from_numpy(np.ascontiguousarray(z, dtype=np.float32)).to(self.dev)
        for stage in self.stages:
            buf = stage.execute(buf)[0]
        return buf.to_numpy()  # [1, 3, H, W], about [-1, 1]

    def decode(self, latent: np.ndarray) -> np.ndarray:
        return (self.decode_float(latent) * 255.0).round().clip(0, 255).astype(np.uint8)


# ---- VAE encoder (reference images) -----------------------------------------


def comfy_vae_encoder_key(key: str) -> str | None:
    """ComfyUI/Wan VAE checkpoint name -> MAX QwenImageEncoder3d name (None: unused)."""
    if key.startswith("conv1."):
        return "quant_conv." + key[len("conv1."):]
    if not key.startswith("encoder.") or ".time_conv." in key:
        return None  # decoder; time_conv never runs for a single image
    k = key[len("encoder."):]
    for a, b in (("conv1.", "conv_in."), ("head.0.", "norm_out."), ("head.2.", "conv_out.")):
        if k.startswith(a):
            return b + k[len(a):]

    def resnet(prefix: str, rest: str) -> str:
        for a, b in _RESNET.items():
            if rest.startswith(a):
                return prefix + b + rest[len(a):]
        raise KeyError(key)

    part, idx, rest = k.split(".", 2)
    idx = int(idx)
    if part == "middle":
        if idx == 1:
            return "mid_block.attentions.0." + rest
        return resnet(f"mid_block.resnets.{idx // 2}.", rest)
    if part == "downsamples":  # one flat list: two resnets a level, a downsampler after each but the last
        if rest.startswith("resample."):
            return f"down_blocks.{idx}.{rest}"
        return resnet(f"down_blocks.{idx}.", rest)
    raise KeyError(key)


class VAEEncoder:
    """Qwen-Image VAE encoder, T=1: image [H, W, 3] in [0, 1] (H, W multiples
    of 8) -> latent [1, 16, H/8, W/8], the distribution's mean as ComfyUI's
    VAEEncode returns it."""

    def __init__(self, ckpt: Path, dev, dtype: DType = DType.bfloat16) -> None:
        from max.pipelines.architectures.autoencoders.autoencoder_kl_qwen_image import (
            QwenImageEncoder3d,
            _transform_decoder_weights,
        )
        from max.pipelines.architectures.autoencoders.model_config import (
            AutoencoderKLQwenImageConfigBase,
        )

        t0 = time.monotonic()
        raw = {}
        for k, w in load_weights([Path(ckpt)]).items():
            name = comfy_vae_encoder_key(k)
            if name is not None:
                raw[name] = w.data()
        device = DeviceRef.from_device(dev)
        encoder = QwenImageEncoder3d(AutoencoderKLQwenImageConfigBase(device=device, dtype=dtype))
        encoder.load_state_dict(_transform_decoder_weights(raw, dtype), weight_alignment=1, strict=True)
        blocks = list(encoder.down_blocks)  # 96, 96, down | 192, 192, down | 384, 384, down | 384, 384

        def run(x, layers):
            for layer in layers:
                x = layer(x)
            return x

        def head(x):  # [B, 192, H/4, W/4] -> the mean, 16 of quant_conv's 32 channels
            x = encoder.mid_block(run(x, blocks[6:]))
            x = encoder.quant_conv(encoder.conv_out(ops.silu(encoder.norm_out(x))))
            return ops.cast(x[:, :16], DType.float32)

        # Graphs per level, as the decoder: the first holds 96 channels at full resolution.
        stages = [(DType.float32, 3, lambda x: run(encoder.conv_in(ops.cast(x, dtype)), blocks[:3])),
                  (dtype, 96, lambda x: run(x, blocks[3:6])), (dtype, 192, head)]
        session = InferenceSession(devices=[dev])
        weights = encoder.state_dict()
        self.stages = []
        for i, (in_dtype, ch, fn) in enumerate(stages):
            with Graph(f"krea2_vae_encoder_{i}", input_types=(
                    TensorType(in_dtype, ["batch", ch, "height", "width"], device=device),)) as g:
                g.output(fn(g.inputs[0].tensor))
            self.stages.append(session.load(g, weights_registry=weights))
        self.dev = dev
        print(f"VAE encoder ready in {time.monotonic() - t0:.1f}s")

    def encode(self, image: np.ndarray, vae_space: bool = False) -> np.ndarray:
        """Float image [H, W, 3] in [0, 1] -> model-space latent (`vae_space`:
        as the VAE returns it, before `latent_in`)."""
        from max.driver import Buffer

        h, w, _ = image.shape
        if h % 8 or w % 8:
            raise ValueError(f"image {w}x{h}: sides must be multiples of 8")
        x = np.ascontiguousarray(image.transpose(2, 0, 1)[None] * 2.0 - 1.0, dtype=np.float32)
        buf = Buffer.from_numpy(x).to(self.dev)
        for stage in self.stages:
            buf = stage.execute(buf)[0]
        z = buf.to_numpy()
        return z if vae_space else latent_in(z)
