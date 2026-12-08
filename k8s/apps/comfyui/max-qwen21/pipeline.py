"""The pieces around the Qwen-Image 2.1 DiT: sampler and VAE decode (MAX).

Mirrors ComfyUI v0.45.5 for the model card's Turbo workflow:

- sampling: ModelSamplingFlux with the resolution's shift, the `simple`
  scheduler, `euler`, cfg 1, the Turbo LoRA as an adapter beside the
  weights. With CONST prediction the model output is the velocity, so an
  Euler step is x += v * (s' - s).
- latent format: 64 channels at 1/16, per-channel mean/std.
- VAE: the Qwen-Image 2.1 VAE. ComfyUI runs it as its Wan 2.2 VAE class
  with temporal kernel 1 and no patchify; for one image that is a 2D
  network, built here from the blocks of MAX's Qwen-Image VAE plus the
  Wan 2.2 shortcuts: "DupUp" around each upsampling stage of the decoder,
  "AvgDown" around each downsampling stage of the encoder (reference
  images, talos-config-e6rx.17).

Task talos-config-e6rx.13.
"""
from __future__ import annotations

import math
import time
from pathlib import Path

import numpy as np
from max.graph.weights import load_weights

import qwen21

# comfy/latent_formats.py QwenImage21
LATENTS_MEAN = np.array([
    0.5126, 0.7721, -0.0631, 1.3506, -0.7855, -2.1025, -0.3458, 1.3722,
    1.8873, -1.7177, -0.6510, 0.2732, 0.7562, -0.6163, -1.0277, 3.8363,
    2.0210, 0.0472, 0.9320, 2.0087, 2.4954, -0.1391, -1.4249, 1.8464,
    -0.5236, 1.2826, 3.7046, -1.3035, 2.7286, -1.4518, -1.9036, -1.9955,
    -0.0342, -1.0265, -0.7636, 3.0555, 0.0746, -3.0751, -0.1076, 1.7376,
    -1.0914, -1.9435, -0.2784, -1.3680, 0.4809, -0.4433, 0.3764, 0.5729,
    -2.0595, 1.0960, -1.3260, -2.0211, -5.0179, 0.5275, 4.0162, 1.8505,
    0.3026, 1.9373, 1.4937, 0.2632, 0.5547, -1.7121, -0.1562, 0.0304,
], dtype=np.float32).reshape(1, 64, 1, 1)
LATENTS_STD = np.array([
    3.2001, 3.2936, 3.4321, 3.0091, 3.1061, 4.0379, 4.0705, 3.7910,
    3.0785, 3.6500, 3.9308, 3.0904, 2.8778, 3.7675, 3.7320, 5.0756,
    3.2864, 4.0397, 3.1317, 4.0443, 2.9249, 3.9454, 3.0988, 4.2489,
    3.4896, 3.8513, 3.9323, 3.4719, 3.7498, 4.2830, 3.5694, 4.2467,
    3.9037, 3.2947, 5.0770, 3.5075, 3.2700, 3.4767, 2.8063, 5.1125,
    3.5327, 4.7833, 3.1286, 4.1819, 3.8527, 3.8312, 3.5605, 4.3875,
    3.9624, 4.0168, 3.5643, 4.0550, 5.5614, 4.2963, 4.4080, 3.4959,
    3.8747, 3.7608, 3.5735, 3.1490, 3.7662, 3.6746, 3.4563, 3.8161,
], dtype=np.float32).reshape(1, 64, 1, 1)


def latent_out(latent: np.ndarray) -> np.ndarray:
    """QwenImage21.process_out: model-space latent -> VAE-space latent."""
    return latent * LATENTS_STD + LATENTS_MEAN


def latent_in(latent: np.ndarray) -> np.ndarray:
    """QwenImage21.process_in: VAE-space latent -> model-space latent."""
    return (latent - LATENTS_MEAN) / LATENTS_STD


def reference_image(image, resolution: int = 1024) -> np.ndarray:
    """A PIL image -> float [H, W, 3] in [0, 1] as ComfyUI's
    TextEncodeQwenImage21 sizes a reference: about resolution x resolution
    pixels at its aspect ratio, sides multiples of 32, lanczos. The text
    encoder's vision tower and the VAE both take this, and the edit comes out
    at this size."""
    from PIL import Image

    image = image.convert("RGB")
    ratio = image.width / image.height
    width = max(32, round(math.sqrt(resolution * resolution * ratio) / 32) * 32)
    height = max(32, round(math.sqrt(resolution * resolution / ratio) / 32) * 32)
    if (width, height) != image.size:
        image = image.resize((width, height), Image.LANCZOS)
    return np.asarray(image, dtype=np.float32) / 255.0


# ---- sampler -------------------------------------------------------------


def shift_mu(image_tokens: int) -> float:
    """The scheduler's mu: 0.5 at 256 image tokens to 0.9 at 8192 (the
    diffusers pipeline's `calculate_shift`; ComfyUI's ModelSamplingFlux node
    with max_shift 0.6935 is the same line). 1024x1024 is 4096 tokens."""
    return 0.5 + (image_tokens - 256) * (0.9 - 0.5) / (8192 - 256)


def flux_sigmas(steps: int, shift: float, timesteps: int = 10000) -> np.ndarray:
    """ComfyUI's `simple` scheduler over ModelSamplingFlux, float32 like
    torch: sigma = e^shift / (e^shift + 1/t - 1) at t = 1, 1 - 1/steps, ...,
    then 0. These are the diffusers scheduler's sigmas with
    `shift_terminal=None`, which the Turbo LoRAs were distilled for."""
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

def load_dit(ckpt: Path, dev, layers: int = 32, lora_rank: int = 0, w4a16: bool = False,
             nibble_cache: Path | None = None, refs: int = 0):
    """Compile Qwen21DiT on `dev`; returns the compiled callable.

    lora_rank > 0 adds the LoRA side path (qwen21.install_lora): this then
    returns (callable, lora.Packer) and the callable takes the packed LoRA
    A and B after its other inputs. `refs=1` is the graph for an edit with
    one reference image (three more inputs, see DiTVelocity). `nibble_cache`: a directory for an NVFP4
    checkpoint stored in MAX's nibble order (once), which saves the host
    copy of the codes MAX would keep (nvfp4.checkpoint).
    """
    from max.experimental import functional as F

    t0 = time.monotonic()
    kinds = qwen21.layer_kinds(ckpt)
    sd = {}
    source, swapped = qwen21.nvfp4.checkpoint(ckpt, nibble_cache)
    for k, w in load_weights([source]).items():
        if k.endswith(".comfy_quant"):
            continue
        if k.startswith("transformer_blocks.") and int(k.split(".")[1]) >= layers:
            continue
        key = qwen21.lora_weight_key(qwen21.remap_key(k), bool(lora_rank))
        sd[key] = qwen21.prepare_weight(k, w.data(), w4a16, swapped)
    with F.lazy():
        model = qwen21.Qwen21DiT(kinds, layers=layers, w4a16=w4a16, refs=refs)
        layout = qwen21.install_lora(model, lora_rank) if lora_rank else {}
        model.to(dev)
    params = set(dict(model.parameters))
    if params ^ set(sd):
        raise KeyError(f"DiT weights in {Path(ckpt).name}: missing {sorted(params - set(sd))[:6]}, "
                       f"unused {sorted(set(sd) - params)[:6]}")
    run = model.compile(*model.input_types(dev), weights=sd, custom_extensions=qwen21.KERNELS)
    quant = "+".join(sorted({v for k, v in kinds.items() if k.startswith("transformer_blocks.0.")}))
    print(f"DiT ({quant}{' W4A16' if w4a16 else ''}, {layers} blocks{', one reference' if refs else ''}"
          f"{f', LoRA rank {lora_rank}' if lora_rank else ''}) ready in {time.monotonic() - t0:.1f}s")
    if layout:
        import lora

        return run, lora.Packer(layout, lora_rank, model.lora_sizes)
    return run


class DiTVelocity:
    """velocity(x, sigma) for the sampler: host latent in, host velocity out.

    `ref` (with a `load_dit(refs=1)` graph): a reference image's model-space
    latent [1, 64, h, w], spliced into the text `slot` rows in (the text
    encoder's image slot)."""

    def __init__(self, run, dev, cond: np.ndarray, height: int, width: int, extra: tuple = (),
                 ref: np.ndarray | None = None, slot: int = 0) -> None:
        from max.experimental.tensor import Tensor

        self._tensor, self.run, self.dev = Tensor, run, dev
        self.h, self.w = height, width
        cond = cond.reshape(-1, qwen21.TEXT_DIM)
        self.refs: tuple = ()
        if ref is None:
            cos, sin = qwen21.rope_tables(cond.shape[0], height, width)
        else:
            if not 0 < slot < cond.shape[0]:
                raise ValueError(f"image slot {slot}: text is expected on both sides of the reference")
            rows = qwen21.to_rows(ref)
            cos, sin = qwen21.rope_tables(cond.shape[0], height, width, ref=ref.shape[-2:], slot=slot)
            self.refs = (self._gpu(rows), self._gpu(cond[slot:]),
                         self._gpu(qwen21.prefix_bias(slot, len(rows), cond.shape[0] - slot)))
            cond = cond[:slot]
        self.ctx, self.cos, self.sin = self._gpu(cond), self._gpu(cos), self._gpu(sin)
        self.extra = self.refs + tuple(extra)  # then the packed LoRA A, B (device tensors)
        self.times: list[float] = []

    def _gpu(self, arr):
        return self._tensor.from_dlpack(np.ascontiguousarray(arr, dtype=np.float32)).to(self.dev)

    def __call__(self, x: np.ndarray, sigma) -> np.ndarray:
        t0 = time.monotonic()
        out = self.run(self._gpu(qwen21.to_rows(x)), self.ctx, self._gpu(qwen21.timestep_rows(float(sigma))),
                       self.cos, self.sin, *self.extra)
        v = qwen21.from_rows(out.to_numpy(), self.h, self.w)
        self.times.append(time.monotonic() - t0)
        return v


# ---- VAE -------------------------------------------------------------------

_RESNET = {"residual.0.": "norm1.", "residual.2.": "conv1.", "residual.3.": "norm2.",
           "residual.6.": "conv2.", "shortcut.": "conv_shortcut."}
VAE_DIMS = (1152, 1152, 1152, 576, 288, 144)  # 144 * [8, 8, 8, 4, 2, 1]: mid, then each stage's output
VAE_TIME_UP = (True, True, True, False)       # temporal factor of each upsampling stage's shortcut


def comfy_vae_decoder_key(key: str) -> str | None:
    """ComfyUI checkpoint name -> name in `Decoder` below (None: unused)."""
    if key.startswith("conv2."):
        return "post_quant_conv." + key[len("conv2."):]
    if not key.startswith("decoder.") or ".time_conv." in key:
        return None  # encoder; time_conv never runs for a single image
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
    if part == "middle":
        if int(idx) == 1:
            return "mid_block.attentions.0." + rest
        return resnet(f"mid_block.resnets.{int(idx) // 2}.", rest)
    if part == "upsamples":  # upsamples.<stage>.upsamples.<j>.*: three resnets, then the upsampler
        _, j, rest = rest.split(".", 2)
        if int(j) == 3:
            return f"up_blocks.{idx}.upsamplers.0.{rest}"
        return resnet(f"up_blocks.{idx}.resnets.{j}.", rest)
    raise KeyError(key)


def dup_up(x, out_ch: int, factor_t: int):
    """Wan 2.2 DupUp3D for one frame (ComfyUI's `first_chunk`), 2x spatial:
    every channel repeated, the repeats laid out as (time, row, column)
    offsets of the output channels, the last time offset kept. No weights.
    x: [B, C, H, W] -> [B, out_ch, 2H, 2W]."""
    from max.graph import ops

    b, c, h, w = x.shape
    repeats = out_ch * factor_t * 4 // int(c)
    # repeat_interleave on the channel axis, as a broadcast
    x = ops.reshape(ops.broadcast_to(ops.reshape(x, [b, c, 1, h, w]), [b, c, repeats, h, w]),
                    [b, out_ch, factor_t, 2, 2, h, w])
    x = ops.squeeze(x[:, :, factor_t - 1:factor_t], 2)        # [B, out, 2, 2, H, W]
    return ops.reshape(ops.permute(x, [0, 1, 4, 2, 5, 3]), [b, out_ch, h * 2, w * 2])


class VAEDecoder:
    """Qwen-Image 2.1 VAE decoder: model latent [1, 64, h, w] -> image
    [16h, 16w, 3]. The VAE emits RGBA; alpha is dropped."""

    def __init__(self, ckpt: Path, dev, dtype=None) -> None:
        from max.dtype import DType
        from max.engine import InferenceSession
        from max.graph import DeviceRef, Graph, TensorType, ops
        from max.nn.conv import Conv2d
        from max.nn.layer import LayerList, Module
        from max.pipelines.architectures.autoencoders.autoencoder_kl_qwen_image import (
            MidBlock,
            NCHWRMSNorm,
            UpBlock,
            _transform_decoder_weights,
        )

        t0 = time.monotonic()
        dtype = dtype or DType.bfloat16
        device = DeviceRef.from_device(dev)

        def conv(k, n_in, n_out):
            return Conv2d(kernel_size=k, in_channels=n_in, out_channels=n_out, dtype=dtype, padding=k // 2,
                          device=device, has_bias=True, permute=True)

        class Decoder(Module):
            def __init__(self) -> None:
                super().__init__()
                d = VAE_DIMS
                self.post_quant_conv = conv(1, 64, 64)
                self.conv_in = conv(3, 64, d[0])
                self.mid_block = MidBlock(d[0], dtype=dtype, device=device)
                self.up_blocks = LayerList([
                    UpBlock(d[i], d[i + 1], 3, upsample_out_ch=d[i + 1] if i < 4 else None, dtype=dtype, device=device)
                    for i in range(5)])
                self.norm_out = NCHWRMSNorm(d[5], dtype=dtype, device=device)
                self.conv_out = conv(3, d[5], 4)

            def stage(self, i: int, x):
                y = self.up_blocks[i](x)
                return y + dup_up(x, VAE_DIMS[i + 1], 2 if VAE_TIME_UP[i] else 1) if i < 4 else y

            def __call__(self, x):
                raise NotImplementedError  # run as the graphs below

        raw = {}
        for k, w in load_weights([Path(ckpt)]).items():
            name = comfy_vae_decoder_key(k)
            if name is not None:
                raw[name] = w.data()
        decoder = Decoder()
        decoder.load_state_dict(_transform_decoder_weights(raw, dtype), weight_alignment=1, strict=True)

        # Several graphs instead of one: each graph's activation arena is
        # allocated whole, and it is the sum of what the graph ever holds.
        def low(x):  # latent -> [1152, 4h, 4w]
            x = decoder.conv_in(decoder.post_quant_conv(ops.cast(x, dtype)))
            return decoder.stage(1, decoder.stage(0, decoder.mid_block(x)))

        def head(x):  # [288, 16h, 16w] -> RGBA
            x = ops.silu(decoder.norm_out(decoder.stage(4, x)))
            return ops.cast(decoder.conv_out(x), DType.float32)

        stages = [(DType.float32, 64, low), (dtype, VAE_DIMS[2], lambda x: decoder.stage(2, x)),
                  (dtype, VAE_DIMS[3], lambda x: decoder.stage(3, x)), (dtype, VAE_DIMS[4], head)]
        session = InferenceSession(devices=[dev])
        weights = decoder.state_dict()
        self.stages = []
        for i, (in_dtype, ch, fn) in enumerate(stages):
            with Graph(f"qwen21_vae_decoder_{i}", input_types=(
                    TensorType(in_dtype, ["batch", ch, "height", "width"], device=device),)) as g:
                g.output(fn(g.inputs[0].tensor))
            self.stages.append(session.load(g, weights_registry=weights))
        self.dev = dev
        print(f"VAE decoder ready in {time.monotonic() - t0:.1f}s")

    def decode_float(self, latent: np.ndarray, vae_space: bool = False) -> np.ndarray:
        """Model-space latent -> float image [H, W, 3] in [0, 1] (ComfyUI's
        VAEDecode, RGB of its RGBA). `vae_space`: the latent already went
        through `latent_out` (as ComfyUI's sampler output does)."""
        z = latent if vae_space else latent_out(latent)
        h, w = z.shape[-2:]
        out = self._tiled(z) if h * w > self.tile_above else self._decode(z)
        img = np.clip((out + 1.0) / 2.0, 0.0, 1.0)  # [1, 4, H, W] from about [-1, 1]
        return img[0, :3].transpose(1, 2, 0)

    tile_above = 64 * 64    # latent pixels (1024² images); larger latents decode in tiles
    tile, overlap = 48, 8   # latent pixels (768 / 128 image pixels)

    def _decode(self, z: np.ndarray) -> np.ndarray:
        from max.driver import Buffer

        buf = Buffer.from_numpy(np.ascontiguousarray(z, dtype=np.float32)).to(self.dev)
        for stage in self.stages:
            buf = stage.execute(buf)[0]
        return buf.to_numpy()

    def _tiled(self, z: np.ndarray) -> np.ndarray:
        """Overlapping tiles, linearly feathered across the overlap, as
        max-krea2 decodes: the last stages hold 288 channels at full
        resolution (0.9 GB a tensor at 1280²), so the untiled arena outgrows
        the card. Not bit-exact: each tile's mid-block attention sees only
        the tile. (The model card warns of streaks from diffusers' tiling,
        which does not feather.)"""
        _, _, h, w = z.shape
        t, o, f = self.tile, self.overlap, 16

        def starts(n):
            if n <= t:
                return [0]
            return list(range(0, n - t, t - o)) + [n - t]

        def ramp(n, first, last):  # weights along one axis of a tile, image pixels
            r = np.ones(n, dtype=np.float32)
            edge = (np.arange(o * f, dtype=np.float32) + 0.5) / (o * f)
            if not first:
                r[:o * f] = edge
            if not last:
                r[-o * f:] = edge[::-1]
            return r

        out = np.zeros((1, 4, h * f, w * f), dtype=np.float32)
        weight = np.zeros((h * f, w * f), dtype=np.float32)
        ys, xs = starts(h), starts(w)
        for y in ys:
            for x in xs:
                th, tw = min(t, h), min(t, w)
                tile = self._decode(z[:, :, y:y + th, x:x + tw])
                m = np.outer(ramp(th * f, y == ys[0], y == ys[-1]), ramp(tw * f, x == xs[0], x == xs[-1]))
                out[:, :, y * f:(y + th) * f, x * f:(x + tw) * f] += tile * m
                weight[y * f:(y + th) * f, x * f:(x + tw) * f] += m
                self.dev.synchronize()
        return out / weight

    def decode(self, latent: np.ndarray) -> np.ndarray:
        return (self.decode_float(latent) * 255.0).round().clip(0, 255).astype(np.uint8)


# ---- VAE encoder (reference images) -----------------------------------------

VAE_ENC_DIMS = (96, 96, 192, 384, 768, 768)   # 96 * [1, 1, 2, 4, 8, 8]: conv_in, then each stage's output
VAE_TIME_DOWN = (False, True, True, True)     # temporal factor of each downsampling stage's shortcut


def comfy_vae_encoder_key(key: str) -> str | None:
    """ComfyUI checkpoint name -> name in `Encoder` below (None: unused)."""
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
    if part == "middle":
        if int(idx) == 1:
            return "mid_block.attentions.0." + rest
        return resnet(f"mid_block.resnets.{int(idx) // 2}.", rest)
    if part == "downsamples":  # downsamples.<stage>.downsamples.<j>.*: two resnets, then the downsampler
        _, j, rest = rest.split(".", 2)
        if int(j) == 2:
            return f"down_blocks.{idx}.downsamplers.0.{rest}"
        return resnet(f"down_blocks.{idx}.resnets.{j}.", rest)
    raise KeyError(key)


def avg_down(x, out_ch: int, factor_t: int):
    """Wan 2.2 AvgDown3D for one frame, 2x spatial: each channel's 2x2 mean.
    With a temporal factor of 2 the one frame is padded with a zero frame in
    front and every (channel, time) pair is an output channel, so the output
    alternates a zero channel and a pooled one. No weights.
    x: [B, C, H, W] -> [B, out_ch, H/2, W/2]."""
    from max.graph import ops

    b, c, h, w = x.shape
    assert out_ch == int(c) * factor_t, (out_ch, c, factor_t)  # groups of 2x2: one (channel, time) each
    h2, w2 = h // 2, w // 2
    x = ops.permute(ops.reshape(x.rebind([b, c, h2 * 2, w2 * 2]), [b, c, h2, 2, w2, 2]), [0, 1, 2, 4, 3, 5])
    x = ops.reshape(ops.mean(ops.reshape(x, [b, c, h2, w2, 4]), axis=-1), [b, c, h2, w2])
    if factor_t == 1:
        return x
    return ops.reshape(ops.stack([x * 0, x], axis=2), [b, out_ch, h2, w2])


class VAEEncoder:
    """Qwen-Image 2.1 VAE encoder: image [H, W, 3] in [0, 1] (H, W multiples
    of 16) -> latent [1, 64, H/16, W/16], the distribution's mean as ComfyUI's
    VAEEncode returns it. The VAE takes RGBA; alpha is opaque."""

    def __init__(self, ckpt: Path, dev, dtype=None) -> None:
        from max.dtype import DType
        from max.engine import InferenceSession
        from max.graph import DeviceRef, Graph, TensorType, ops
        from max.nn.conv import Conv2d
        from max.nn.layer import LayerList, Module
        from max.pipelines.architectures.autoencoders.autoencoder_kl_qwen_image import (
            DownBlock,
            MidBlock,
            NCHWRMSNorm,
            _transform_decoder_weights,
        )

        t0 = time.monotonic()
        dtype = dtype or DType.bfloat16
        device = DeviceRef.from_device(dev)

        def conv(k, n_in, n_out):
            return Conv2d(kernel_size=k, in_channels=n_in, out_channels=n_out, dtype=dtype, padding=k // 2,
                          device=device, has_bias=True, permute=True)

        class Encoder(Module):
            def __init__(self) -> None:
                super().__init__()
                d = VAE_ENC_DIMS
                self.conv_in = conv(3, 4, d[0])
                self.down_blocks = LayerList([
                    DownBlock(d[i], d[i + 1], 2, add_downsample=i < 4, dtype=dtype, device=device)
                    for i in range(5)])
                self.mid_block = MidBlock(d[5], dtype=dtype, device=device)
                self.norm_out = NCHWRMSNorm(d[5], dtype=dtype, device=device)
                self.conv_out = conv(3, d[5], 128)
                self.quant_conv = conv(1, 128, 128)

            def stage(self, i: int, x):
                y = self.down_blocks[i](x)
                return y + avg_down(x, VAE_ENC_DIMS[i + 1], 2 if VAE_TIME_DOWN[i] else 1) if i < 4 else y + x

            def __call__(self, x):
                raise NotImplementedError  # run as the graphs below

        raw = {}
        for k, w in load_weights([Path(ckpt)]).items():
            name = comfy_vae_encoder_key(k)
            if name is not None:
                raw[name] = w.data()
        encoder = Encoder()
        encoder.load_state_dict(_transform_decoder_weights(raw, dtype), weight_alignment=1, strict=True)

        # Graphs per stage, as the decoder: the first stages hold 96 channels
        # at full resolution.
        def head(x):  # [384, H/8, W/8] -> the mean, 64 of quant_conv's 128 channels
            x = encoder.mid_block(encoder.stage(4, encoder.stage(3, x)))
            x = encoder.quant_conv(encoder.conv_out(ops.silu(encoder.norm_out(x))))
            return ops.cast(x[:, :64], DType.float32)

        stages = [(DType.float32, 4, lambda x: encoder.stage(0, encoder.conv_in(ops.cast(x, dtype)))),
                  (dtype, VAE_ENC_DIMS[1], lambda x: encoder.stage(1, x)),
                  (dtype, VAE_ENC_DIMS[2], lambda x: encoder.stage(2, x)),
                  (dtype, VAE_ENC_DIMS[3], head)]
        session = InferenceSession(devices=[dev])
        weights = encoder.state_dict()
        self.stages = []
        for i, (in_dtype, ch, fn) in enumerate(stages):
            with Graph(f"qwen21_vae_encoder_{i}", input_types=(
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
        if h % 16 or w % 16:
            raise ValueError(f"image {w}x{h}: sides must be multiples of 16")
        x = np.ones((1, 4, h, w), dtype=np.float32)  # alpha 1: 2 * 1 - 1
        x[0, :3] = image.transpose(2, 0, 1) * 2.0 - 1.0
        buf = Buffer.from_numpy(x).to(self.dev)
        for stage in self.stages:
            buf = stage.execute(buf)[0]
        z = buf.to_numpy()
        return z if vae_space else latent_in(z)
