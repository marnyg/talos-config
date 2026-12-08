"""What the Wan-family VAE ports share: Krea 2's Qwen-Image VAE (Wan 2.1
layout, max-krea2/pipeline.py) and the Qwen-Image 2.1 VAE (Wan 2.2 layout,
max-qwen21/pipeline.py), both built from MAX's Qwen-Image VAE blocks.

- `checkpoint_key`: ComfyUI's checkpoint names onto those blocks' names. The
  two layouts differ only in how a stage's resnets and resampler are listed,
  which each port says with its `stage`.
- `decode_tiled`: a latent decoded in overlapping tiles, feathered.

NumPy and strings only: no MAX.
"""
from __future__ import annotations

from collections.abc import Callable

import numpy as np

RESNET = {"residual.0.": "norm1.", "residual.2.": "conv1.", "residual.3.": "norm2.",
          "residual.6.": "conv2.", "shortcut.": "conv_shortcut."}
ENDS = (("conv1.", "conv_in."), ("head.0.", "norm_out."), ("head.2.", "conv_out."))
SIDES = {  # the half's prefix -> (its 1x1 conv at the latent, that conv's name in MAX, its stages)
    "decoder": ("conv2.", "post_quant_conv.", "upsamples"),
    "encoder": ("conv1.", "quant_conv.", "downsamples"),
}


def resnet_key(prefix: str, rest: str) -> str:
    """A residual block's member (`residual.2.weight`, `shortcut.bias`...) under `prefix`."""
    for a, b in RESNET.items():
        if rest.startswith(a):
            return prefix + b + rest[len(a):]
    raise KeyError(prefix + rest)


def checkpoint_key(key: str, side: str, stage: Callable[[int, str], str]) -> str | None:
    """ComfyUI checkpoint name -> the name in MAX's blocks for `side`
    ("decoder" or "encoder"); None for the other half and for `time_conv`,
    which never runs for a single image. `stage(index, rest)` names a key
    under the half's `upsamples.<index>.` or `downsamples.<index>.`."""
    quant, target, stages = SIDES[side]
    if key.startswith(quant):
        return target + key[len(quant):]
    if not key.startswith(side + ".") or ".time_conv." in key:
        return None
    k = key[len(side) + 1:]
    for a, b in ENDS:
        if k.startswith(a):
            return b + k[len(a):]
    part, idx, rest = k.split(".", 2)
    if part == "middle":
        if int(idx) == 1:
            return "mid_block.attentions.0." + rest
        return resnet_key(f"mid_block.resnets.{int(idx) // 2}.", rest)
    if part == stages:
        return stage(int(idx), rest)
    raise KeyError(key)


def decode_tiled(decode: Callable[[np.ndarray], np.ndarray], z: np.ndarray, tile: int, overlap: int, factor: int,
                 after_tile: Callable[[], None] = lambda: None) -> np.ndarray:
    """`z` [1, C, h, w] through `decode` (a latent [1, C, th, tw] -> an image
    [1, c, th * factor, tw * factor]) in tiles of `tile` latent pixels that
    overlap by `overlap`, linearly feathered across the overlap. This bounds
    the decoder's activation arena by the tile size. Not bit-exact against
    untiled: each tile's mid-block attention sees only the tile.
    `after_tile` runs after each tile (a device synchronize)."""
    _, _, h, w = z.shape
    t, o, f = tile, overlap, factor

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

    out = None
    weight = np.zeros((h * f, w * f), dtype=np.float32)
    ys, xs = starts(h), starts(w)
    for y in ys:
        for x in xs:
            th, tw = min(t, h), min(t, w)
            piece = decode(z[:, :, y:y + th, x:x + tw])
            if out is None:
                out = np.zeros((1, piece.shape[1], h * f, w * f), dtype=np.float32)
            m = np.outer(ramp(th * f, y == ys[0], y == ys[-1]), ramp(tw * f, x == xs[0], x == xs[-1]))
            out[:, :, y * f:(y + th) * f, x * f:(x + tw) * f] += piece * m
            weight[y * f:(y + th) * f, x * f:(x + tw) * f] += m
            after_tile()
    return out / weight
