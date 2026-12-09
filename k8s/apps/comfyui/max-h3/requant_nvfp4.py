#!/usr/bin/env python3
"""An H3 checkpoint's W6A8 (or W4A8) block projections requantized to
NVFP4, as an experiment for talos-config-e6rx.23: the video model
(minimax_h3_fl2va_pruned_w6a8, 14.9 GiB) does not fit a 16 GB card under
MAX, the image model in NVFP4 (11.7 GiB) does, and nobody publishes an
NVFP4 video checkpoint. Whether the video model survives 4 bits is a
question for ComfyUI before it is one for a port: write the file, run
bench.py h3_t2v on it (`--set h3_t2v.unet=<name>`), look at the video.

Run with ComfyUI's venv, the GPU free (~3 GB of it for a minute or two).
Every `blocks.N.{attn.qkv_proj,attn.out_proj,mlp.fc1,mlp.fc2}` weight is
dequantized by ComfyUI's own layout class and quantized once with plain
NVFP4 round-to-nearest (max-krea2/merge_lokr.py's quantizer, which
reproduces Krea 2's published NVFP4 file from its FP8 one):

    scale_2 = max|W| / (6 * 448)                 per tensor
    block scale = E4M3(max|block| / 6 / scale_2) per 16 values of a row
    code = E2M1 round-to-nearest-even(W / (block scale * scale_2))

No calibration: the published H3 *image* NVFP4 file moves codes beyond
that (61-71% of its bytes equal RTN's), and this does not. Everything else
(the text refiner, norms, AdaLN, heads) is copied as it is.

--lora merges a LoRA into the block weights before they are quantized
(W + strength * alpha / rank * B @ A, quantized once), which is what a MAX
port would run: ComfyUI's LoRA loader on an NVFP4 file requantizes with a
rounding noise of its own (merge_lora.py). The LoRA's other modules (the
text refiner's) are written as a LoRA file of their own beside it in
models/loras, `<out>.rest`, for ComfyUI's loader.

    requant_nvfp4.py --src minimax_h3_fl2va_pruned_w6a8 --out minimax_h3_fl2va_nvfp4_rtn
    requant_nvfp4.py --src minimax_h3_fl2va_pruned_w6a8 --out minimax_h3_fl2va_turbo8_nvfp4_rtn \
        --lora minimax_h3_fl2v_turbo_8step_v1.0_comfyui_bf16
"""
import argparse
import json
import os
import sys
import time

AI = os.path.expanduser("~/disks/1TB-2024/ai")
ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=f"{AI}/ComfyUI")
ap.add_argument("--src", required=True, help="name under models/diffusion_models, or a file")
ap.add_argument("--out", required=True, help="name under models/diffusion_models, or a file")
ap.add_argument("--lora", help="name under models/loras: merged into the block weights before quantizing")
ap.add_argument("--strength", type=float, default=1.0)
ap.add_argument("--limit", type=int, help="only the first N weights (smoke test)")
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)
if not os.path.exists("/sbin/ldconfig") and os.path.exists("/run/opengl-driver/lib/libcuda.so.1"):
    os.environ.setdefault("TRITON_LIBCUDA_PATH", "/run/opengl-driver/lib")


def model_file(name: str) -> str:
    return name if name.endswith(".safetensors") else f"{AI}/models/diffusion_models/{name}.safetensors"


import torch  # noqa: E402
from safetensors import safe_open  # noqa: E402
from safetensors.torch import save_file  # noqa: E402

import comfy.sd  # noqa: E402
from comfy.quant_ops import QuantizedTensor  # noqa: E402

torch.set_grad_enabled(False)
dev = "cuda"
GRID = torch.tensor([0, .5, 1, 1.5, 2, 3, 4, 6], device=dev)
_down = lambda x: float(torch.nextafter(torch.tensor(x), torch.tensor(0.0)))  # noqa: E731
RTN_BOUNDS = torch.tensor([0.25, _down(0.75), 1.25, _down(1.75), 2.5, _down(3.5), 5.0], device=dev)


def tiles(scales: torch.Tensor, n: int, k: int) -> torch.Tensor:
    """Row-major block scales [n, k/16] -> as stored: the cuBLAS tile order (max-common/nvfp4.py)."""
    return (scales.view(torch.uint8).reshape(n // 128, 4, 32, k // 64, 4).permute(0, 3, 2, 1, 4)
            .reshape(n, k // 16).contiguous().view(torch.float8_e4m3fn))


def quantize(w: torch.Tensor):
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


t0 = time.monotonic()
src, out_path = model_file(a.src), model_file(a.out)
patcher = comfy.sd.load_diffusion_model(src)
dit = patcher.model.diffusion_model
targets = [(name, mod) for name, mod in dit.named_modules()
           if name.startswith("blocks.") and isinstance(getattr(mod, "weight", None), QuantizedTensor)]
formats = sorted({getattr(mod, "quant_format", "?") for _, mod in targets})
print(f"{os.path.basename(src)}: {len(targets)} quantized block weights ({', '.join(formats)}), "
      f"loaded in {time.monotonic() - t0:.0f}s", flush=True)

lora, merged, deltas = None, set(), []
if a.lora:
    lora = safe_open(f"{AI}/models/loras/{a.lora.removesuffix('.safetensors')}.safetensors", "pt", device=dev)
    lora_keys = set(lora.keys())

replace, errors = {}, []
for i, (name, mod) in enumerate(targets[:a.limit]):
    w = mod.weight.data.to(dev).dequantize().float()
    key = f"diffusion_model.{name}"
    if lora is not None and f"{key}.lora_A.weight" in lora_keys:
        down, up = lora.get_tensor(f"{key}.lora_A.weight").float(), lora.get_tensor(f"{key}.lora_B.weight").float()
        alpha = float(lora.get_tensor(f"{key}.alpha")) if f"{key}.alpha" in lora_keys else down.shape[0]
        delta = (up @ down) * (a.strength * alpha / down.shape[0])
        deltas.append(float(delta.norm() / w.norm()))
        w += delta
        merged.add(key)
        del down, up, delta
    if i == 0:
        # what dequantize() returns has to be the weight a plain matmul takes (ConvRot undone)
        x = torch.randn(64, w.shape[1], device=dev)
        got = mod.to(dev)(x.bfloat16()).float()
        want = x @ w.T
        print(f"  {name}: the layer's own forward against x @ dequantize().T: rel-L2 "
              f"{float((got - want).norm() / want.norm()):.4f} (int8 activations: around 0.01)", flush=True)
        mod.to("cpu")
    n, k = w.shape
    if n % 128 or k % 64:
        raise SystemExit(f"{name}: {n}x{k} does not tile as NVFP4 block scales")
    codes, scales, scale_2, decoded = quantize(w)
    errors.append(float((decoded - w).norm() / w.norm()))
    replace[name] = (codes.cpu(), scales.cpu(), scale_2.cpu())
    del w, codes, scales, decoded
    if (i + 1) % 40 == 0 or i + 1 == len(targets):
        print(f"  {i + 1}/{len(targets)} requantized, {time.monotonic() - t0:.0f}s", flush=True)
err = torch.tensor(errors)
print(f"NVFP4 against the dequantized source, relative to each weight's norm: mean {err.mean():.4f} "
      f"({err.min():.4f} .. {err.max():.4f})")
if lora is not None:
    rest = {k: lora.get_tensor(k).cpu() for k in lora_keys if k.rsplit(".", 2)[0] not in merged
            and k.rsplit(".", 1)[0] not in merged}
    rest_path = f"{AI}/models/loras/{os.path.basename(out_path).removesuffix('.safetensors')}.rest.safetensors"
    save_file(rest, rest_path)
    d = torch.tensor(deltas)
    print(f"LoRA {a.lora}: merged into {len(merged)} block weights (delta {d.mean():.4f} of a weight's norm, "
          f"{d.min():.4f} .. {d.max():.4f}); {len({k.rsplit('.lora_', 1)[0] for k in rest if '.lora_' in k})} "
          f"other modules written to {rest_path}")
    del lora, rest
del patcher, dit, targets

quant = torch.frombuffer(bytearray(json.dumps({"format": "nvfp4"}).encode()), dtype=torch.uint8)
out = {}
with safe_open(src, "pt", device="cpu") as f:
    metadata = dict(f.metadata() or {})
    for key in f.keys():
        module, _, param = key.rpartition(".")
        if module in replace:
            if param in ("bias",):
                out[key] = f.get_tensor(key)
            continue  # weight, its scales and comfy_quant: written below
        out[key] = f.get_tensor(key)
for name, (codes, scales, scale_2) in replace.items():
    out[f"{name}.weight"], out[f"{name}.weight_scale"], out[f"{name}.weight_scale_2"] = codes, scales, scale_2
    out[f"{name}.comfy_quant"] = quant.clone()
metadata["requantized"] = json.dumps({"source": os.path.basename(src), "weights": len(replace),
                                      "method": "NVFP4 round-to-nearest, uncalibrated"})
tmp = out_path + ".tmp"
save_file(out, tmp, metadata=metadata)
os.replace(tmp, out_path)
print(f"wrote {out_path} ({os.path.getsize(out_path) / 2**30:.2f} GiB), {time.monotonic() - t0:.0f}s")
