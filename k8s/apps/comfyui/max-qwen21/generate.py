#!/usr/bin/env python3
"""Qwen-Image 2.1 text-to-image on MAX: text encoder + sampler + DiT + VAE.

    ./run.sh generate.py --prompt "a red fox in fresh snow" --seed 1 --out /tmp/fox.png

Defaults are the model card's Turbo settings: the ChatR Labs Omni NVFP4 DiT
with the 4-step Turbo LoRA at strength 1, 4 steps, cfg 1 (no negative
prompt), euler on the shifted flow sigmas. `--lora none` drops the Turbo
LoRA (the merge alone wants ~35 steps and cfg 5, which this does not do).

    # reference (ComfyUI venv), then the MAX image and its parity:
    ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --out /tmp/q21-e2e.npz
    ./run.sh generate.py --ref /tmp/q21-e2e.npz --out /tmp/q21-max.png   # prompt + noise from the ref
    ./run.sh generate.py --cond /tmp/q21-e2e.npz --ref /tmp/q21-e2e.npz --out /tmp/q21-max.png
    # an edit: the image goes to the text encoder and, VAE-encoded, into the DiT
    ./run.sh generate.py --image in.png --prompt "make it a snowy winter night" --out /tmp/edit.png
    # against ComfyUI (ref_pipeline.py --image in.png --out /tmp/q21-edit.npz):
    ./run.sh generate.py --ref /tmp/q21-edit.npz --image ref --out /tmp/edit-max.png
    # VAE alone, on ComfyUI's final latent:
    ./run.sh generate.py --ref /tmp/q21-e2e.npz --vae-only --out /tmp/q21-max-vae.png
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
DITS = {"nvfp4": "qwen-image-2.1-step90000-NVFP4-comfy", "fp8": "qwen-image-2.1-step90000-FP8-comfy"}
TURBO = "chatrlabs-omni-turbo-4step-fp32"
ap = argparse.ArgumentParser()
ap.add_argument("--prompt", help="default: the --ref prompt")
ap.add_argument("--cond", help=".npz with `cond` [1, seq, 4096] (ref_pipeline.py) instead of --prompt")
ap.add_argument("--clip", default=str(MODELS / "text_encoders/qwen3vl_8b_w4a8.safetensors"))
ap.add_argument("--ref", help="ref_pipeline.py dump: reuse its noise and compare every stage")
ap.add_argument("--quant", default="nvfp4", choices=tuple(DITS))
ap.add_argument("--ckpt", help="DiT checkpoint (default: the ChatR Labs Omni file matching --quant)")
ap.add_argument("--vae", default=str(MODELS / "vae/qwen_image_2.1_vae_bf16.safetensors"))
ap.add_argument("--seed", type=int, default=0, help="numpy noise seed when --ref is not given")
ap.add_argument("--width", type=int, default=1024)
ap.add_argument("--height", type=int, default=1024)
ap.add_argument("--steps", type=int, default=4)
ap.add_argument("--lora", action="append", metavar="NAME[:STRENGTH]",
                help=f"LoRA file, or name under models/loras (repeatable; default {TURBO}; 'none' for no LoRA)")
ap.add_argument("--lora-rank", type=int, help="rank budget of the LoRA side path "
                "(default: the LoRAs' ranks summed, rounded up to a multiple of 64)")
ap.add_argument("--vae-only", action="store_true", help="decode the reference's final latent only")
ap.add_argument("--image", help="reference image: an edit. The output takes its size, resized to about "
                "--resolution squared; `ref` is the --ref dump's (already resized) image")
ap.add_argument("--resolution", type=int, default=1024)
ap.add_argument("--ref-latent", action="store_true",
                help="an edit on the --ref dump's conditioning, reference latent and image slot (DiT parity)")
ap.add_argument("--init", help="img2img (talos-config-e6rx.22): start from this picture instead of from noise")
ap.add_argument("--denoise", type=float, default=0.6,
                help="with --init, ComfyUI's KSampler denoise: the last --steps of steps / denoise sigmas")
ap.add_argument("--out", required=True, help="output PNG")
a = ap.parse_args()
if a.lora is None:
    a.lora = [TURBO]
a.lora = [x for x in a.lora if x != "none"]
if a.width % 16 or a.height % 16:
    raise SystemExit("--width and --height must be multiples of 16")
if not a.ckpt:
    a.ckpt = MODELS / f"diffusion_models/{DITS[a.quant]}.safetensors"
ref = np.load(a.ref) if a.ref else None


def cosine(x, y):
    x, y = x.astype(np.float64).ravel(), y.astype(np.float64).ravel()
    return float(x @ y / (np.linalg.norm(x) * np.linalg.norm(y)))


def image_report(img_f, img_u8):
    if ref is None:
        return
    d = img_f - ref["image_f"][..., :3]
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
        print(f"decode {i}: {time.monotonic() - t0:.2f}s", dev.stats)
    img = (img_f * 255.0).round().clip(0, 255).astype(np.uint8)
    image_report(img_f, img)
    Image.fromarray(img).save(a.out)
    print("wrote", a.out)
    raise SystemExit(0)

t_start = time.monotonic()
edit = {}
if a.ref_latent:
    cond = ref["cond"].astype(np.float32)
    edit = dict(ref=ref["ref_latent"], slot=int(ref["image_slots"][0]))
    a.height, a.width = ref["noise"].shape[-2] * 16, ref["noise"].shape[-1] * 16
elif a.cond:
    cond = np.load(a.cond)["cond"].astype(np.float32)
else:
    import text_encoder

    prompt = a.prompt or (str(ref["prompt"]) if ref is not None else None)
    if not prompt:
        raise SystemExit("need --prompt, --cond or --ref")
    te = text_encoder.Qwen21TextEncoder(Path(a.clip), dev)
    t0 = time.monotonic()
    if a.image:
        image = ref["ref_image"] if a.image == "ref" else pipeline.reference_image(Image.open(a.image), a.resolution)
        a.height, a.width = image.shape[:2]
        cond, slot = te.encode_edit(prompt, image)
        print(f"text encode {time.monotonic() - t0:.2f}s, {cond.shape[1]} tokens around the {a.width}x{a.height} image")
        del te
        gc.collect()
        encoder = pipeline.VAEEncoder(Path(a.vae), dev)
        t0 = time.monotonic()
        edit = dict(ref=encoder.encode(image), slot=slot)
        print(f"VAE encode {time.monotonic() - t0:.2f}s")
        del encoder
        if ref is not None and "ref_latent" in ref:
            print(f"image slot {slot} vs ComfyUI {ref['image_slots'].tolist()}, "
                  f"reference latent cos {cosine(edit['ref'], ref['ref_latent']):.6f}")
    else:
        cond = te.encode(prompt)
        print(f"text encode {time.monotonic() - t0:.2f}s, {cond.shape[1]} tokens")
        del te
    gc.collect()  # the encoder is freed before the DiT loads
    if ref is not None and cond.shape == ref["cond"].shape:
        print(f"cond cos vs ComfyUI {cosine(cond, ref['cond']):.6f}")
lh, lw = a.height // 16, a.width // 16
if ref is not None:
    noise = ref["noise"]
    if noise.shape[-2:] != (lh, lw):
        raise SystemExit(f"--ref noise is {noise.shape[-2:]}, not {(lh, lw)}: pass the matching --width/--height")
else:
    noise = np.random.default_rng(a.seed).standard_normal((1, 64, lh, lw), dtype=np.float32)

sigmas = pipeline.flux_sigmas(a.steps, pipeline.shift_mu(lh * lw))
if ref is not None:
    print("sigmas max|d| vs ComfyUI:", float(np.abs(sigmas - ref["sigmas"]).max()))
init = None
if a.init:
    sigmas = pipeline.flux_sigmas(int(a.steps / a.denoise), pipeline.shift_mu(lh * lw))[-(a.steps + 1):]
    encoder = pipeline.VAEEncoder(Path(a.vae), dev)
    picture = Image.open(a.init).convert("RGB").resize((a.width, a.height), Image.LANCZOS)
    init = encoder.encode(np.asarray(picture, dtype=np.float32) / 255.0)
    del encoder
    gc.collect()
    print(f"img2img: denoise {a.denoise}, sigmas {np.round(sigmas, 4).tolist()}")

extra = ()
if a.lora:
    loras = []
    for spec in a.lora:
        name, _, strength = spec.partition(":")
        path = Path(name) if Path(name).exists() else MODELS / f"loras/{name.removesuffix('.safetensors')}.safetensors"
        loras.append((path, float(strength or 1.0)))
    import lora

    run, packer = pipeline.load_dit(Path(a.ckpt), dev, refs=len(edit) // 2,
                                    lora_rank=a.lora_rank or lora.budget([p for p, _ in loras]))
    bits, warnings = packer.pack(loras)
    for w in warnings:
        print("LoRA:", w)
    extra = tuple(packer.to_device(x, dev) for x in bits)
else:
    run = pipeline.load_dit(Path(a.ckpt), dev, refs=len(edit) // 2)
vae = pipeline.VAEDecoder(Path(a.vae), dev)
velocity = pipeline.DiTVelocity(run, dev, cond, lh, lw, extra, **edit)


def report(i, x, denoised):
    if ref is not None:
        print(f"  step {i}: sigma {sigmas[i]:.4f}  x cos {cosine(x, ref['x'][i]):.6f}  "
              f"denoised cos {cosine(denoised, ref['denoised'][i]):.6f}")


# Noise scaling for CONST at sigma_0 = 1 on an empty latent: x = noise.
x0 = noise.astype(np.float32) * sigmas[0]
if init is not None:  # CONST.noise_scaling: sigma * noise + (1 - sigma) * latent
    x0 = x0 + (np.float32(1.0) - sigmas[0]) * init.reshape(x0.shape)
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
      f"VAE decode {t_vae:.2f}s", dev.stats)
if ref is not None:
    print(f"final latent cos {cosine(pipeline.latent_out(latent), ref['samples']):.6f}")
image_report(img_f, img)
Image.fromarray(img).save(a.out)
print(f"wrote {a.out} ({time.monotonic() - t_start:.1f}s wall incl. loading)")
