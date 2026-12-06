#!/usr/bin/env python3
"""Bake a LoKr into Krea 2's NVFP4 checkpoint, so that a job with it runs on
the plain model: no LoKr path, no 1.9 GB of LoKr inputs on the card.

Run with ComfyUI's venv (torch; the GPU for a minute, ~3 GB of it):

    ~/disks/1TB-2024/ai/venv/bin/python merge_lokr.py --lokr krea2_snofs_krea_v1_6
    # -> models/diffusion_models/krea2_turbo_nvfp4+krea2_snofs_krea_v1_6@1.safetensors,
    #    the name the playground looks for (max-common/models.py, Krea2.merged)

A LoKr delta is not small: for krea2_snofs_krea_v1_6 it is 0.5% to 38% of a
weight's norm (9.5% on average), up to several quantization steps a value. Moving the stored
4-bit codes (max-h3/merge_lora.py's grid-sr, made for a delta far below a
step) adds rounding noise on top of the checkpoint's own and clips what
the stored block scales cannot hold. So the merged weight is quantized
once, as the checkpoint was:

    W' = W_src + strength * kron(w1, w2)        W_src: the FP8-scaled checkpoint
    scale_2 = max|W'| / (6 * 448)               per tensor
    block scale = E4M3(max|block| / 6 / scale_2)   per 16 values of a row
    code = E2M1 round-to-nearest-even(W' / (block scale * scale_2))

That is the NVFP4 checkpoint's own quantizer: applied to W_src alone it
gives the stored block scales for 94-100% of the blocks and the stored
codes for ~95% of the values (the rest is where FP8's rounding of the
common source moved a value across a boundary). The result is as far from
W' as the checkpoint is from W_src; both are printed per run.

ComfyUI's LoKr math: a factor stored decomposed (`lokr_w1_a/_b`) is
multiplied out, and the delta is scaled by alpha / dim only then.
"""
import argparse
import json
import os
import time
from pathlib import Path

import torch
from safetensors import safe_open
from safetensors.torch import save_file

MODELS = Path(os.path.expanduser("~/disks/1TB-2024/ai/models"))
ap = argparse.ArgumentParser()
ap.add_argument("--lokr", required=True, help="LoKr file, or its name under models/loras")
ap.add_argument("--strength", type=float, default=1.0)
ap.add_argument("--base", default=str(MODELS / "diffusion_models/krea2_turbo_nvfp4.safetensors"))
ap.add_argument("--source", default=str(MODELS / "diffusion_models/krea2_turbo_fp8_scaled.safetensors"),
                help="the same model above 4 bits: FP8-scaled (weight * weight_scale) or unquantized")
ap.add_argument("--out", help="default: <base>+<lokr>@<strength>.safetensors beside the base")
ap.add_argument("--device", default="cuda" if torch.cuda.is_available() else "cpu")
ap.add_argument("--limit", type=int, help="merge only the first N weights (smoke test)")
a = ap.parse_args()
lokr_path = Path(a.lokr) if Path(a.lokr).exists() else MODELS / f"loras/{a.lokr.removesuffix('.safetensors')}.safetensors"
out_path = Path(a.out) if a.out else Path(a.base).with_name(f"{Path(a.base).stem}+{lokr_path.stem}@{a.strength:g}.safetensors")
dev = a.device

GRID = torch.tensor([0, .5, 1, 1.5, 2, 3, 4, 6], device=dev)
# Round-to-nearest-even onto E2M1 by |v|: ties at 0.25, 1.25, 2.5, 5 go down
# (to the even code), at 0.75, 1.75, 3.5 up; bucketize(right=False) puts a
# value equal to a bound below it, so the up-ties use the next float down.
_down = lambda x: float(torch.nextafter(torch.tensor(x), torch.tensor(0.0)))  # noqa: E731
RTN_BOUNDS = torch.tensor([0.25, _down(0.75), 1.25, _down(1.75), 2.5, _down(3.5), 5.0], device=dev)


def tiles(scales: torch.Tensor, n: int, k: int) -> torch.Tensor:
    """Row-major block scales [n, k/16] -> as stored: the cuBLAS tile order
    [n/128, k/64, 32, 4, 4], flattened (max-common/nvfp4.py)."""
    return (scales.view(torch.uint8).reshape(n // 128, 4, 32, k // 64, 4).permute(0, 3, 2, 1, 4)
            .reshape(n, k // 16).contiguous().view(torch.float8_e4m3fn))


def stored_tiles(scales: torch.Tensor, n: int, k: int) -> torch.Tensor:
    """Stored block scales -> row-major; `tiles` is the way back."""
    return (scales.view(torch.uint8).reshape(n // 128, k // 64, 32, 4, 4).permute(0, 3, 2, 1, 4)
            .reshape(n, k // 16).contiguous().view(torch.float8_e4m3fn))


def dequant(weight: torch.Tensor, scales: torch.Tensor, scale_2: torch.Tensor) -> torch.Tensor:
    """Comfy NVFP4 (two codes a byte, high nibble first) -> FP32 [n, k]."""
    n, k = weight.shape[0], weight.shape[1] * 2
    codes = torch.stack([weight >> 4, weight & 0xF], -1).reshape(n, k).long()
    step = stored_tiles(scales, n, k).float().repeat_interleave(16, 1) * scale_2.float()
    return GRID[codes & 7] * torch.where(codes >= 8, -1.0, 1.0) * step


def quantize(w: torch.Tensor) -> tuple[torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor]:
    """FP32 [n, k] -> (codes as stored, block scales as stored, scale_2, what they decode to)."""
    n, k = w.shape
    scale_2 = (w.abs().max() / (6 * 448)).float()
    block = (w.abs().reshape(n, k // 16, 16).amax(-1) / 6 / scale_2).to(torch.float8_e4m3fn)
    step = block.float().repeat_interleave(16, 1) * scale_2
    value = torch.where(step > 0, w / step, torch.zeros_like(w))
    idx = torch.bucketize(value.abs().clamp(max=6.0), RTN_BOUNDS)
    decoded = GRID[idx] * value.sign() * step
    idx |= torch.where((value < 0) & (idx > 0), 8, 0)
    idx = idx.to(torch.uint8).reshape(n, k // 2, 2)
    return (idx[..., 0] << 4) | idx[..., 1], tiles(block, n, k), scale_2.reshape(()), decoded


def source_weight(f, name: str) -> torch.Tensor:
    w = f.get_tensor(f"{name}.weight")
    if w.dtype == torch.float8_e4m3fn:  # ComfyUI's scaled FP8
        return w.float() * f.get_tensor(f"{name}.weight_scale").float()
    return w.float()


def lokr_delta(f, module: str) -> torch.Tensor:
    keys, dim = set(f.keys()), None

    def factor(n: int) -> torch.Tensor:
        nonlocal dim
        if f"{module}.lokr_w{n}" in keys:
            return f.get_tensor(f"{module}.lokr_w{n}").float()
        left, right = f.get_tensor(f"{module}.lokr_w{n}_a").float(), f.get_tensor(f"{module}.lokr_w{n}_b").float()
        dim = right.shape[0]
        return left @ right

    w1, w2 = factor(1), factor(2)
    scale = float(f.get_tensor(f"{module}.alpha")) / dim if (dim and f"{module}.alpha" in keys) else 1.0
    return torch.kron(w1, w2) * (a.strength * scale)


rel = lambda x, ref: float(x.norm() / ref.norm())  # noqa: E731
t0 = time.monotonic()
replace, stats = {}, []
with safe_open(a.base, "pt", device=dev) as fb, safe_open(a.source, "pt", device=dev) as fs, \
        safe_open(str(lokr_path), "pt", device=dev) as fl:
    modules = sorted({k.rsplit(".lokr_w", 1)[0] for k in fl.keys() if ".lokr_w" in k})
    if not modules:
        raise SystemExit(f"{lokr_path.name} has no LoKr factors")
    base_keys = set(fb.keys())
    targets = {m: m.removeprefix("diffusion_model.") for m in modules}
    absent = [n for n in targets.values() if f"{n}.weight" not in base_keys]
    if absent:
        raise SystemExit(f"{len(absent)} LoKr modules are not weights of {Path(a.base).name}, e.g. {absent[:3]}")
    for i, (module, name) in enumerate(list(targets.items())[:a.limit]):
        stored = fb.get_tensor(f"{name}.weight")
        src = source_weight(fs, name)
        delta = lokr_delta(fl, module)
        if delta.shape != src.shape:
            raise SystemExit(f"{name}: LoKr delta {tuple(delta.shape)} against a weight {tuple(src.shape)}")
        merged = src + delta
        if stored.dtype == torch.uint8:
            scales, scale_2 = fb.get_tensor(f"{name}.weight_scale"), fb.get_tensor(f"{name}.weight_scale_2")
            n, k = merged.shape
            if not torch.equal(tiles(stored_tiles(scales, n, k), n, k).view(torch.uint8), scales.view(torch.uint8)):
                raise SystemExit(f"{name}: block scale order does not round-trip")
            codes, new_scales, new_scale_2, decoded = quantize(merged)
            base = dequant(stored, scales, scale_2)
            stats.append((name, rel(delta, src), rel(base - src, src), rel(decoded - merged, src),
                          float(((decoded - base) * delta).sum() / (delta * delta).sum().clamp(min=1e-30))))
            replace[f"{name}.weight"] = codes.cpu()
            replace[f"{name}.weight_scale"] = new_scales.cpu()
            replace[f"{name}.weight_scale_2"] = new_scale_2.to(scale_2.dtype).cpu()
            del codes, new_scales, decoded, base, scales
        else:
            replace[f"{name}.weight"] = merged.to(stored.dtype).cpu()
        del stored, src, delta, merged
        if (i + 1) % 32 == 0 or i + 1 == len(targets):
            print(f"  {i + 1}/{len(targets)} merged, {time.monotonic() - t0:.0f}s", flush=True)

if stats:
    col = lambda j: torch.tensor([s[j] for s in stats])  # noqa: E731
    d, e_base, e_merged, kept = col(1), col(2), col(3), col(4)
    print(f"{len(stats)} NVFP4 weights; relative to each source weight's norm, mean (min .. max):\n"
          f"  LoKr delta                      {d.mean():.3f} ({d.min():.3f} .. {d.max():.3f})\n"
          f"  base checkpoint - source        {e_base.mean():.4f} ({e_base.min():.4f} .. {e_base.max():.4f})\n"
          f"  merged - (source + delta)       {e_merged.mean():.4f} ({e_merged.min():.4f} .. {e_merged.max():.4f})\n"
          f"  share of the delta in (merged - base): {kept.mean():.3f} ({kept.min():.3f} .. {kept.max():.3f})")
    worst = max(stats, key=lambda s: s[3] / s[2])
    print(f"  worst against its base: {worst[0]}, {worst[3]:.4f} vs {worst[2]:.4f}")

out = {}
with safe_open(a.base, "pt", device="cpu") as f:
    metadata = dict(f.metadata() or {})
    for k in f.keys():
        out[k] = f.get_tensor(k)
for k, v in replace.items():
    if out[k].shape != v.shape or out[k].dtype != v.dtype:
        raise ValueError(f"{k}: base {out[k].dtype}{tuple(out[k].shape)} vs merged {v.dtype}{tuple(v.shape)}")
    out[k] = v
metadata["merged_lokr"] = json.dumps({
    "lokr": lokr_path.name, "strength": a.strength, "weights": len(targets if a.limit is None else list(targets)[:a.limit]),
    "source": Path(a.source).name, "method": "requantized from source + delta",
})
tmp = out_path.with_name(out_path.name + ".tmp")
save_file(out, str(tmp), metadata=metadata)
os.replace(tmp, out_path)
print(f"wrote {out_path}: {len(replace)} tensors replaced, {time.monotonic() - t0:.0f}s")
