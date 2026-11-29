#!/usr/bin/env python3
"""ComfyUI end-to-end Krea 2 reference for the MAX pipeline (ComfyUI venv).

Runs the bench.py krea2_turbo graph (CLIPLoader type krea2 -> CLIPTextEncode
-> KSampler euler/simple cfg 1 -> VAEDecode) through ComfyUI's Python API
and saves every intermediate the MAX side needs or is compared against:

  cond      [1, seq, 12*2560]  text conditioning (DiT context)
  noise     [1, 16, H/8, W/8]  initial noise (torch CPU RNG, seed)
  sigmas    [steps + 1]        the simple-scheduler sigmas
  x, denoised [steps, 1, 16, H/8, W/8]  sampler state per step
  samples   [1, 16, H/8, W/8]  final latent in VAE space (the sampler
                               already applied Wan21.process_out)
  image     [H, W, 3] uint8    decoded image (also written as PNG)

    ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --out /tmp/krea2-e2e.npz
"""
import argparse
import os
import sys
import time

AI = os.path.expanduser("~/disks/1TB-2024/ai")
ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=f"{AI}/ComfyUI")
ap.add_argument("--unet", default=f"{AI}/models/diffusion_models/krea2_turbo_nvfp4.safetensors")
ap.add_argument("--clip", default=f"{AI}/models/text_encoders/qwen3vl_4b_fp8_scaled.safetensors")
ap.add_argument("--vae", default=f"{AI}/models/vae/qwen_image_vae.safetensors")
ap.add_argument("--prompt", default="a red fox sitting in fresh snow at dawn, soft golden light, detailed fur")
ap.add_argument("--seed", type=int, default=42)
ap.add_argument("--width", type=int, default=1024)
ap.add_argument("--height", type=int, default=1024)
ap.add_argument("--steps", type=int, default=8)
ap.add_argument("--lora", action="append", default=[], metavar="NAME[:STRENGTH]",
                help="LoraLoaderModelOnly, name under models/loras (repeatable)")
ap.add_argument("--cond-only", action="store_true", help="only encode the prompt (no DiT, no VAE)")
ap.add_argument("--out", required=True)
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402
from PIL import Image  # noqa: E402

import comfy.sample  # noqa: E402
import comfy.sd  # noqa: E402
import comfy.utils  # noqa: E402

torch.set_grad_enabled(False)

out = {"seed": np.array(a.seed), "prompt": np.array(a.prompt)}

t0 = time.monotonic()
clip = comfy.sd.load_clip(ckpt_paths=[a.clip], clip_type=comfy.sd.CLIPType.KREA2)
tokens = clip.tokenize(a.prompt)
positive = clip.encode_from_tokens_scheduled(tokens)
cond = positive[0][0]
out["cond"] = cond.float().cpu().numpy()
out["tokens"] = np.array([t for t, _ in tokens["qwen3vl_4b"][0]], dtype=np.int64)
print(f"text encode: {time.monotonic() - t0:.1f}s cond {tuple(cond.shape)} extra {list(positive[0][1])}")
del clip
if a.cond_only:
    np.savez(a.out, **out)
    sys.exit(0)

negative = [[torch.zeros_like(cond), {k: v for k, v in positive[0][1].items()}]]  # ConditioningZeroOut
if "pooled_output" in negative[0][1] and negative[0][1]["pooled_output"] is not None:
    negative[0][1]["pooled_output"] = torch.zeros_like(negative[0][1]["pooled_output"])

model = comfy.sd.load_diffusion_model(a.unet)
for spec in a.lora:  # LoraLoaderModelOnly
    name, _, strength = spec.partition(":")
    lora_sd = comfy.utils.load_torch_file(f"{AI}/models/loras/{name.removesuffix('.safetensors')}.safetensors")
    model, _ = comfy.sd.load_lora_for_models(model, None, lora_sd, float(strength or 1.0), 0)
out["lora"] = np.array(",".join(a.lora))
latent = torch.zeros([1, 4, a.height // 8, a.width // 8])  # EmptyLatentImage
latent = comfy.sample.fix_empty_latent_channels(model, latent)
noise = comfy.sample.prepare_noise(latent, a.seed)
xs, dens = [], []


def callback(step, x0, x, total):
    xs.append(x.float().cpu().numpy())
    dens.append(x0.float().cpu().numpy())


t0 = time.monotonic()
samples = comfy.sample.sample(model, noise, a.steps, 1.0, "euler", "simple", positive, negative, latent,
                              denoise=1.0, seed=a.seed, callback=callback, disable_pbar=True)
print(f"sample: {time.monotonic() - t0:.1f}s latent {tuple(samples.shape)}")
ms = model.get_model_object("model_sampling")
import comfy.samplers  # noqa: E402
out["sigmas"] = comfy.samplers.calculate_sigmas(ms, "simple", a.steps).float().numpy()
out["noise"] = noise.float().numpy().squeeze(2)
out["x"] = np.stack(xs).squeeze(3)
out["denoised"] = np.stack(dens).squeeze(3)
out["samples"] = samples.float().cpu().numpy().squeeze(2)
del model

vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(a.vae))
t0 = time.monotonic()
image = vae.decode(samples)  # [1, (1,) H, W, 3] in [0, 1]
image = image.reshape(-1, *image.shape[-3:])[0].float().cpu().numpy()
print(f"vae decode: {time.monotonic() - t0:.1f}s image {image.shape}")
out["image_f"] = image
out["image"] = (image * 255.0).round().clip(0, 255).astype(np.uint8)
np.savez(a.out, **out)
Image.fromarray(out["image"]).save(os.path.splitext(a.out)[0] + ".png")
print("wrote", a.out)
