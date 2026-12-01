#!/usr/bin/env python3
"""Bake a LoRA into an NVFP4 H3 Image checkpoint.

Run with ComfyUI's venv. MAX cannot hold a 2 GB LoRA beside the 12.5 GB
NVFP4 DiT at 2048^2 (1 GiB free), so the pDMD 2-step LoRA is merged offline.
Every other tensor and the metadata are copied from the base file.

--method comfy: ComfyUI's own patcher, so the result is bit-identical to
  what ComfyUI runs for base + LoRA: dequantize, add strength * B @ A,
  requantize with a *recalculated* per-tensor scale and key-seeded
  stochastic rounding (ops.py set_weight). The new scale drops the
  checkpoint's calibrated one (0.00073 vs 0.00128 on blocks.0.out_proj), so
  the dequantized values are off the new grid and the rounding adds ~17%
  relative weight noise, against a LoRA delta of ~0.16% of the weight.
--method grid-sr (default): keep the checkpoint's per-tensor and block
  scales. The base weight is on that grid already; each code moves to a
  neighbour only with probability (delta / step), so the delta survives in
  expectation (97% on that layer) at ~1.7% weight noise. Round-to-nearest
  on the same grid would drop almost all of the delta (it is far below
  half a step). Seeded per weight key.
BF16 weights (the token refiner) get W + delta rounded to BF16 either way,
as ComfyUI does.

    merge_lora.py --base <nvfp4.safetensors> --lora <lora.safetensors> --out <merged.safetensors>
"""
import argparse
import json
import os
import sys
import time

ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--base", required=True)
ap.add_argument("--lora", required=True)
ap.add_argument("--strength", type=float, default=1.0)
ap.add_argument("--out", required=True)
ap.add_argument("--limit", type=int, help="patch only the first N weights (smoke test)")
ap.add_argument("--method", choices=("grid-sr", "comfy"), default="grid-sr")
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import zlib  # noqa: E402

import torch  # noqa: E402
from safetensors import safe_open  # noqa: E402
from safetensors.torch import save_file  # noqa: E402

import comfy.sd  # noqa: E402
import comfy.utils  # noqa: E402
from comfy.quant_ops import QuantizedTensor  # noqa: E402

GRID = torch.tensor([0, .5, 1, 1.5, 2, 3, 4, 6], device="cuda")


def unblock(scales, n, k):
    """cuBLAS-tiled block scales [n, k/16] (bytes) -> row-major FP32."""
    return (scales.view(torch.uint8).reshape(n // 128, k // 64, 32, 4, 4).permute(0, 3, 2, 1, 4)
            .reshape(n, k // 16).contiguous().view(torch.float8_e4m3fn).float())


def grid_sr(weight, scales, scale_2, delta, seed, rows=2048):
    """Comfy-packed NVFP4 codes (element 2i in the high nibble) of
    dequant(weight) + delta on the same grid, stochastically rounded.
    In row chunks: the index math on a whole fc1 (154M values) needs ~8 GB."""
    n, k = weight.shape[0], weight.shape[1] * 2
    step_all = unblock(scales, n, k)
    gen = torch.Generator(device="cuda").manual_seed(seed)
    out = torch.empty_like(weight)
    for r in range(0, n, rows):
        w = weight[r:r + rows]
        step = step_all[r:r + rows].repeat_interleave(16, 1) * scale_2.float()
        codes = torch.stack([w >> 4, w & 0xF], -1).reshape(w.shape[0], k).long()
        value = GRID[codes & 7] * torch.where(codes >= 8, -1.0, 1.0) + delta[r:r + rows] / step
        a = value.abs().clamp(max=6.0)
        hi = torch.searchsorted(GRID, a).clamp(1, 7)
        lo = hi - 1
        up = torch.rand(a.shape, device="cuda", generator=gen) < (a - GRID[lo]) / (GRID[hi] - GRID[lo])
        idx = torch.where(up, hi, lo)
        idx |= torch.where((value < 0) & (idx > 0), 8, 0)
        idx = idx.to(torch.uint8).reshape(w.shape[0], k // 2, 2)
        out[r:r + rows] = (idx[..., 0] << 4) | idx[..., 1]
    return out


t0 = time.monotonic()
replace = {}
lora = {}
with safe_open(a.lora, "pt", device="cpu") as f:
    for k in f.keys():
        lora[k] = f.get_tensor(k)
targets = sorted({k[len("diffusion_model."):].rsplit(".lora_", 1)[0] for k in lora if ".lora_A." in k})
if a.limit:
    targets = targets[:a.limit]

if a.method == "comfy":
    model = comfy.sd.load_diffusion_model(a.base)
    patched, _ = comfy.sd.load_lora_for_models(model, None, lora, a.strength, 0)
    keys = sorted(patched.patches)
    print(f"loaded in {time.monotonic() - t0:.0f}s; {len(keys)} patched weights", flush=True)
    keys = [k for k in keys if k[len("diffusion_model."):-len(".weight")] in targets]
    for i, key in enumerate(keys):
        # The weight ComfyUI would compute for sampling, kept on the host.
        w = patched.patch_weight_to_device(key, device_to=torch.device("cuda"), return_weight=True)
        name = key[len("diffusion_model."):-len(".weight")]
        if isinstance(w, QuantizedTensor):
            # Serialize through the layer's own state_dict code.
            module = comfy.utils.get_attr(patched.model, key[:-len(".weight")])
            original = module.weight
            module.weight = torch.nn.Parameter(w, requires_grad=False)
            sd = module.state_dict(prefix=f"{name}.")
            module.weight = original
            for k, v in sd.items():
                if not k.endswith(".comfy_quant"):
                    replace[k] = v.detach().to("cpu").contiguous()
        else:
            replace[f"{name}.weight"] = w.detach().to("cpu").contiguous()
        del w
        if (i + 1) % 20 == 0 or i + 1 == len(keys):
            print(f"  {i + 1}/{len(keys)} merged", flush=True)
else:
    with safe_open(a.base, "pt", device="cuda") as f:
        for i, name in enumerate(targets):
            A = lora[f"diffusion_model.{name}.lora_A.weight"].cuda().float()
            B = lora[f"diffusion_model.{name}.lora_B.weight"].cuda().float()
            alpha_key = f"diffusion_model.{name}.alpha"
            alpha = float(lora[alpha_key]) if alpha_key in lora else A.shape[0]
            delta = (B @ A) * (a.strength * alpha / A.shape[0])
            weight = f.get_tensor(f"{name}.weight")
            if weight.dtype == torch.uint8:
                replace[f"{name}.weight"] = grid_sr(
                    weight, f.get_tensor(f"{name}.weight_scale"), f.get_tensor(f"{name}.weight_scale_2"),
                    delta, zlib.crc32(name.encode())).cpu()
            else:
                replace[f"{name}.weight"] = (weight.float() + delta).to(weight.dtype).cpu()
            del A, B, delta, weight
            if (i + 1) % 20 == 0 or i + 1 == len(targets):
                print(f"  {i + 1}/{len(targets)} merged", flush=True)

out = {}
with safe_open(a.base, "pt", device="cpu") as f:
    metadata = dict(f.metadata() or {})
    for k in f.keys():
        out[k] = f.get_tensor(k)
for k, v in replace.items():
    if k not in out:
        raise KeyError(f"merged tensor {k} is not in the base checkpoint")
    if out[k].shape != v.shape or out[k].dtype != v.dtype:
        raise ValueError(f"{k}: base {out[k].dtype}{tuple(out[k].shape)} vs merged {v.dtype}{tuple(v.shape)}")
    out[k] = v
metadata["merged_lora"] = json.dumps({
    "lora": os.path.basename(a.lora), "strength": a.strength, "weights": len(targets), "method": a.method,
})
save_file(out, a.out, metadata=metadata)
print(f"wrote {a.out}: {len(replace)} tensors replaced, {time.monotonic() - t0:.0f}s")
