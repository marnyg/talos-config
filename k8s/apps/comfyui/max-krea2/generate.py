#!/usr/bin/env python3
"""Krea 2 text-to-image on MAX: sampler + DiT + VAE decode.

    ./run.sh generate.py --prompt "a red fox in fresh snow" --seed 1 --out /tmp/fox.png

The text encoder (3.5 GiB) and the DiT do not fit the desktop's GPU
together, so the prompt is encoded first and the encoder freed before the
DiT loads. --cond takes the conditioning from a ComfyUI dump instead.

    # reference (ComfyUI venv), then the MAX image and its parity:
    ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --out /tmp/krea2-e2e.npz
    ./run.sh generate.py --ref /tmp/krea2-e2e.npz --out /tmp/krea2-max.png
    ./run.sh generate.py --cond /tmp/krea2-e2e.npz --ref /tmp/krea2-e2e.npz --out /tmp/krea2-max.png
    # a style reference (ComfyUI: ref_pipeline.py --image style.png --lora krea2_style_reference ...)
    ./run.sh generate.py --image style.png --lora krea2_style_reference --prompt "a white yeti reading" --out /tmp/y.png
    ./run.sh generate.py --ref /tmp/krea2-style.npz --image ref --lora krea2_style_reference --out /tmp/style-max.png
    ./run.sh generate.py --ref /tmp/krea2-style.npz --ref-latent --lora krea2_style_reference --out /tmp/style-dit.png
    # VAE alone, on ComfyUI's final latent:
    ./run.sh generate.py --ref /tmp/krea2-e2e.npz --vae-only --out /tmp/krea2-max-vae.png
"""
import argparse
import gc
import os
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from PIL import Image

import pipeline

MODELS = Path(os.path.expanduser("~/disks/1TB-2024/ai/models"))
ap = argparse.ArgumentParser()
ap.add_argument("--prompt", help="default: the --ref prompt")
ap.add_argument("--cond", help=".npz with `cond` [1, seq, 30720] (ref_pipeline.py) instead of --prompt")
ap.add_argument("--clip", default=str(MODELS / "text_encoders/qwen3vl_4b_fp8_scaled.safetensors"))
ap.add_argument("--ref", help="ref_pipeline.py dump: reuse its noise and compare every stage")
ap.add_argument("--quant", default="nvfp4", choices=("nvfp4", "nvfp4_fused", "fp8_rt", "fp8_mojo_tc"))
ap.add_argument("--ckpt", help="DiT checkpoint (default: the krea2_turbo file matching --quant)")
ap.add_argument("--attn", default="bf16", choices=("bf16", "int8"),
                help="the 28 blocks' attention: MAX's BF16 flash attention, or max-h3's INT8 kernel")
ap.add_argument("--vae", default=str(MODELS / "vae/qwen_image_vae.safetensors"))
ap.add_argument("--seed", type=int, default=0, help="numpy noise seed when --ref is not given")
ap.add_argument("--width", type=int, default=1024)
ap.add_argument("--height", type=int, default=1024)
ap.add_argument("--steps", type=int, default=8)
ap.add_argument("--lora", action="append", default=[], metavar="NAME[:STRENGTH]",
                help="LoRA or (one) LoKr: file, or name under models/loras (repeatable)")
ap.add_argument("--lora-rank", type=int, default=64, help="rank budget of the LoRA side path")
ap.add_argument("--vae-only", action="store_true", help="decode the reference's final latent only")
ap.add_argument("--image", help="style reference picture (with --lora krea2_style_reference); `ref`: the --ref dump's")
ap.add_argument("--ref-latent", action="store_true",
                help="a style reference on the --ref dump's conditioning and reference latent (DiT parity)")
ap.add_argument("--init", help="img2img (talos-config-e6rx.22): start from this picture instead of from noise")
ap.add_argument("--denoise", type=float, default=0.6,
                help="with --init, ComfyUI's KSampler denoise: the last --steps of steps / denoise sigmas")
ap.add_argument("--out", required=True, help="output PNG")
a = ap.parse_args()
if not a.ckpt:
    name = "krea2_turbo_nvfp4" if a.quant.startswith("nvfp4") else "krea2_turbo_fp8_scaled"
    a.ckpt = MODELS / f"diffusion_models/{name}.safetensors"
ref = np.load(a.ref) if a.ref else None


def cosine(x, y):
    x, y = x.astype(np.float64).ravel(), y.astype(np.float64).ravel()
    return float(x @ y / (np.linalg.norm(x) * np.linalg.norm(y)))


def image_report(img_f, img_u8):
    if ref is None:
        return
    d = img_f - ref["image_f"]
    psnr = 10 * np.log10(1.0 / max(float((d ** 2).mean()), 1e-12))
    print(f"image vs ComfyUI: PSNR {psnr:.2f} dB, mean|d| {np.abs(d).mean() * 255:.2f}/255, "
          f"max|d| {np.abs(img_u8.astype(int) - ref['image'].astype(int)).max()}/255")


dev = Accelerator()
print("device", dev, dev.stats)

if a.vae_only:
    vae = pipeline.VAEDecoder(Path(a.vae), dev)
    for i in range(2):
        t0 = time.monotonic()
        img_f = vae.decode_float(ref["samples"], vae_space=True)
        print(f"decode {i}: {time.monotonic() - t0:.2f}s")
    img = (img_f * 255.0).round().clip(0, 255).astype(np.uint8)
    image_report(img_f, img)
    Image.fromarray(img).save(a.out)
    print("wrote", a.out)
    raise SystemExit(0)

t_start = time.monotonic()
style = None  # the reference latent, model space
if a.ref_latent:
    cond, style = ref["cond"].astype(np.float32), ref["ref_latent"]
elif a.cond:
    cond = np.load(a.cond)["cond"].astype(np.float32)
else:
    import text_encoder

    prompt = a.prompt or (str(ref["prompt"]) if ref is not None else None)
    if not prompt:
        raise SystemExit("need --prompt, --cond or --ref")
    if a.image:
        vl_image, ref_image = ((ref["vl_image"], ref["ref_image"]) if a.image == "ref"
                               else text_encoder.style_images(Image.open(a.image)))
        picture = text_encoder.picture_rows(Path(a.clip), dev, vl_image)
    te = text_encoder.Krea2TextEncoder(Path(a.clip), dev)
    t0 = time.monotonic()
    cond = te.encode_style(prompt, picture) if a.image else te.encode(prompt)
    print(f"text encode {time.monotonic() - t0:.2f}s, {cond.shape[1]} tokens")
    del te
    gc.collect()  # frees its 3.5 GiB before the DiT loads
    if ref is not None and cond.shape == ref["cond"].shape:
        print(f"cond cos vs ComfyUI {cosine(cond, ref['cond']):.6f}")
    if a.image:
        encoder = pipeline.VAEEncoder(Path(a.vae), dev)
        t0 = time.monotonic()
        style = encoder.encode(ref_image)
        print(f"VAE encode {time.monotonic() - t0:.2f}s, reference latent {style.shape[-1]}x{style.shape[-2]}")
        del encoder
        gc.collect()
        if ref is not None and "ref_latent" in ref:
            print(f"reference latent cos vs ComfyUI {cosine(style, ref['ref_latent']):.6f}")
lh, lw = a.height // 8, a.width // 8
if ref is not None:
    noise = ref["noise"]
    if noise.shape[-2:] != (lh, lw):
        raise SystemExit(f"--ref noise is {noise.shape[-2:]}, not {(lh, lw)}: pass the matching --width/--height")
else:
    noise = np.random.default_rng(a.seed).standard_normal((1, 16, lh, lw), dtype=np.float32)

sigmas = pipeline.flux_sigmas(a.steps)
if ref is not None:
    print("sigmas max|d| vs ComfyUI:", float(np.abs(sigmas - ref["sigmas"]).max()))
init = None
if a.init:
    sigmas = pipeline.flux_sigmas(int(a.steps / a.denoise))[-(a.steps + 1):]
    encoder = pipeline.VAEEncoder(Path(a.vae), dev)
    picture = Image.open(a.init).convert("RGB").resize((a.width, a.height), Image.LANCZOS)
    init = encoder.encode(np.asarray(picture, dtype=np.float32) / 255.0)
    del encoder
    gc.collect()
    print(f"img2img: denoise {a.denoise}, sigmas {np.round(sigmas, 4).tolist()}")

extra = ()
if a.lora:
    import lora

    loras = []
    for spec in a.lora:
        name, _, strength = spec.partition(":")
        path = Path(name) if Path(name).exists() else MODELS / f"loras/{name.removesuffix('.safetensors')}.safetensors"
        loras.append((path, float(strength or 1.0)))
    lokr = next((lora.lokr_shapes(p) for p, _ in loras if lora.adapter_kind(p) == "LoKr"), None)
    run, packer = pipeline.load_dit(Path(a.ckpt), a.quant, dev, lora_rank=a.lora_rank, lokr=lokr, attn=a.attn,
                                    refs=style is not None)
    bits, warnings = packer.pack(loras)
    for w in warnings:
        print("LoRA:", w)
    extra = tuple(packer.to_device(x, dev) for x in bits)
else:
    run = pipeline.load_dit(Path(a.ckpt), a.quant, dev, attn=a.attn, refs=style is not None)
vae = pipeline.VAEDecoder(Path(a.vae), dev)
if style is not None:
    # The graph's first execution allocates its arena twice over, and at
    # this sequence (the image's tokens and the reference's) that is 6 GB:
    # run it small first, as the worker does.
    small = np.zeros((1, 16, 64, 64), dtype=np.float32)
    pipeline.DiTVelocity(run, dev, np.zeros((1, 16, 30720), dtype=np.float32), 64, 64, extra, ref=small)(small, 1.0)
    dev.synchronize()
velocity = pipeline.DiTVelocity(run, dev, cond, lh, lw, extra, ref=style)


def report(i, x, denoised):
    if ref is not None:
        print(f"  step {i}: sigma {sigmas[i]:.4f}  x cos {cosine(x, ref['x'][i]):.6f}  "
              f"denoised cos {cosine(denoised, ref['denoised'][i]):.6f}")


# Noise scaling for CONST at sigma_0 = 1 on an empty latent: x = noise.
x0 = noise.astype(np.float32) * sigmas[0]
if init is not None:  # CONST.noise_scaling: sigma * noise + (1 - sigma) * latent
    x0 = x0 + (np.float32(1.0) - sigmas[0]) * init
velocity(x0, sigmas[0])  # warm-up: first execution of a fresh graph pays setup
velocity.times.clear()
t0 = time.monotonic()
latent = pipeline.euler(velocity, x0, sigmas, callback=report)
t_sample = time.monotonic() - t0
t0 = time.monotonic()
img_f = vae.decode_float(latent)
t_vae = time.monotonic() - t0
img = (img_f * 255.0).round().clip(0, 255).astype(np.uint8)
print(f"sample {t_sample:.2f}s ({a.steps} steps, median {np.median(velocity.times):.3f} s/step), "
      f"VAE decode {t_vae:.2f}s")
if ref is not None:
    print(f"final latent cos {cosine(pipeline.latent_out(latent), ref['samples']):.6f}")
image_report(img_f, img)
Image.fromarray(img).save(a.out)
print(f"wrote {a.out} ({time.monotonic() - t_start:.1f}s wall incl. loading)")
