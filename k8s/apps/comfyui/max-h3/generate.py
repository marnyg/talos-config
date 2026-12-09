#!/usr/bin/env python3
"""H3 Image end to end on MAX: prompt -> PNG. No ComfyUI in the loop.

    ./run.sh generate.py --prompt "a red fox in fresh snow" --seed 1 --out /tmp/fox.png

Several --prompt / --seed values render every combination; the three models
are loaded one after another (pipeline.render). With --inputs (a
comfy_inputs.py .npz) the prompt and noise are ComfyUI's, so the image and
the conditioning can be compared with ComfyUI's render.

An edit (talos-config-e6rx.20): --image is <Picture 1> of the prompt, and
the output takes its size (short edge within 1024 to 2048) unless --width
and --height say otherwise.

    ./run.sh generate.py --image in.png --prompt "Replace the fox in <Picture 1> with a grey wolf" --out /tmp/edit.png
    # against ComfyUI (ref_pipeline.py --image in.png --out /tmp/h3-edit.npz): its prompt, pictures, noise
    ./run.sh generate.py --ref /tmp/h3-edit.npz --out /tmp/h3-edit-max.png
    # the DiT alone, on ComfyUI's conditioning and reference latent
    ./run.sh generate.py --ref /tmp/h3-edit.npz --ref-latent --out /tmp/h3-edit-dit.png
"""
import argparse
import os
import time

import numpy as np
from max.driver import Accelerator
from PIL import Image

import pipeline

MODELS = os.path.expanduser("~/disks/1TB-2024/ai/models")
ap = argparse.ArgumentParser()
ap.add_argument("--dit", default=f"{MODELS}/diffusion_models/minimax_h3_image_pdmd2_nvfp4_gridsr.safetensors")
ap.add_argument("--te", default=f"{MODELS}/text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors")
ap.add_argument("--vae", default=f"{MODELS}/vae/minimax_h3_image_vae_fp16.safetensors")
ap.add_argument("--prompt", action="append", help="repeatable")
ap.add_argument("--seed", type=int, action="append", help="NumPy noise seed (default 0); repeatable")
ap.add_argument("--inputs", action="append", help="comfy_inputs.py .npz: its prompt and ComfyUI's noise; repeatable")
ap.add_argument("--image", help="the picture to edit")
ap.add_argument("--ref", help="ref_pipeline.py .npz: its prompt, pictures, noise and sigmas, every stage compared")
ap.add_argument("--ref-latent", action="store_true", help="with --ref: ComfyUI's conditioning and reference latent too")
ap.add_argument("--init", help="img2img (talos-config-e6rx.22): start from this picture instead of from noise")
ap.add_argument("--denoise", type=float, default=0.6,
                help="with --init, ComfyUI's KSampler denoise: the last --steps of steps / denoise sigmas")
ap.add_argument("--width", type=int, help="default 2048, or the picture's reference size")
ap.add_argument("--height", type=int)
ap.add_argument("--steps", type=int, default=2)
ap.add_argument("--shift", type=float, default=12.0)
ap.add_argument("--attn", choices=("bf16", "int8"), default="int8")
ap.add_argument("--out", default="/tmp/h3.png", help="with several images: name-<n>.png")
a = ap.parse_args()
if not a.prompt and not a.inputs and not a.ref:
    ap.error("give --prompt, --inputs or --ref")


def cosine(x, y):
    x, y = np.asarray(x, np.float64).ravel(), np.asarray(y, np.float64).ravel()
    return float(x @ y / (np.linalg.norm(x) * np.linalg.norm(y)))


def rel(x, y):
    return float(np.linalg.norm(np.asarray(x, np.float64) - y) / np.linalg.norm(y))


picture = {}
if a.image:
    import text

    image = Image.open(a.image)
    picture = dict(vision_image=text.resized(image, text.vision_size(*image.size)),
                   ref_image=text.resized(image, text.reference_size(*image.size)))
    if not a.width:
        a.height, a.width = picture["ref_image"].shape[:2]
jobs = [dict(prompt=p, seed=s, **picture) for p in a.prompt or [] for s in a.seed or [0]]
ref = np.load(a.ref) if a.ref else None
if ref is not None:
    job = dict(prompt=str(ref["prompt"]), seed=int(ref["seed"]), noise=ref["noise"], sigmas=ref["sigmas"], states=[])
    if "ref_latent" in ref:
        job.update(dict(context=ref["cond"], tags=ref["tags"], ref=ref["ref_latent"]) if a.ref_latent
                   else dict(vision_image=ref["vision_image"], ref_image=ref["ref_image"]))
    elif a.ref_latent:
        job.update(context=ref["cond"], tags=ref["tags"])
    jobs = [job]
    a.height, a.width = ref["noise"].shape[-2] * 16, ref["noise"].shape[-1] * 16
    a.steps = len(ref["sigmas"]) - 1
a.width, a.height = a.width or 2048, a.height or 2048
if a.init:
    init_image = np.asarray(Image.open(a.init).convert("RGB").resize((a.width, a.height), Image.LANCZOS),
                            dtype=np.float32) / 255.0
    sigmas = pipeline.flow_sigmas(int(a.steps / a.denoise), a.shift)[-(a.steps + 1):]
    print(f"img2img: denoise {a.denoise}, sigmas {np.round(sigmas, 4).tolist()}")
    for job in jobs:
        job.update(init_image=init_image, sigmas=sigmas)
comfy = {}
for path in a.inputs or []:
    d = np.load(path)
    jobs.append(dict(prompt=str(d["prompt"]), seed=int(d["seed"]), noise=d["noise"]))
    comfy.setdefault(str(d["prompt"]), d["context"])

dev = Accelerator()
t0 = time.monotonic()
paths = dict(dit=a.dit, te=a.te, vae=a.vae)
images, stats, contexts = pipeline.render(paths, dev, jobs, width=a.width, height=a.height, steps=a.steps,
                                          shift=a.shift, attn=a.attn, log=lambda m: print(m, flush=True))
for prompt, context in contexts.items():
    if prompt in comfy:
        want = comfy[prompt]
        print(f"conditioning vs ComfyUI for {prompt[:40]!r}: rel-L2 "
              f"{np.linalg.norm(context - want) / np.linalg.norm(want):.4f} ({context.shape[1]} tokens)")
if ref is not None:
    job = jobs[0]
    if not a.ref_latent:
        if "ref_latent" in ref:
            print(f"conditioning vs ComfyUI: rel-L2 {rel(job['conditioning'], ref['cond']):.4f} cosine "
                  f"{cosine(job['conditioning'], ref['cond']):.6f} ({job['context'].shape[1]} rows), tags "
                  f"{'equal' if np.array_equal(job['tags'], ref['tags']) else 'DIFFER'}")
            print(f"reference latent vs ComfyUI: rel-L2 {rel(job['ref'], ref['ref_latent']):.4f} cosine "
                  f"{cosine(job['ref'], ref['ref_latent']):.6f}")
        else:
            context = contexts[job["prompt"]]
            print(f"conditioning vs ComfyUI: rel-L2 {rel(context, ref['cond']):.4f} cosine "
                  f"{cosine(context, ref['cond']):.6f}")
    for i, (x, denoised) in enumerate(job["states"]):
        print(f"  step {i}: sigma {ref['sigmas'][i]:.4f}  x cos {cosine(x, ref['x'][i]):.6f}  "
              f"denoised cos {cosine(denoised, ref['denoised'][i]):.6f}  {stats[0]['steps'][i]:.2f}s")
    print(f"final latent vs ComfyUI: cosine {cosine(job['latent'], ref['samples']):.6f} "
          f"rel-L2 {rel(job['latent'], ref['samples']):.4f}")
    d = images[0].astype(np.float32) / 255.0 - ref["image_f"][..., :3]
    print(f"image vs ComfyUI: PSNR {10 * np.log10(1.0 / max(float((d ** 2).mean()), 1e-12)):.2f} dB")
stem, ext = os.path.splitext(a.out)
for n, (job, image, st) in enumerate(zip(jobs, images, stats)):
    path = a.out if len(jobs) == 1 else f"{stem}-{n}{ext}"
    Image.fromarray(image).save(path)
    print(f"{path}: {image.shape[1]}x{image.shape[0]}, seed {job['seed']}: sample {st['sample']:.2f}s, "
          f"decode {st['decode']:.2f}s", flush=True)
print(f"total {time.monotonic() - t0:.0f}s (text {stats[-1]['text']:.1f}s)")
