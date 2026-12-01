#!/usr/bin/env python3
"""H3 Image end to end on MAX: prompt -> PNG. No ComfyUI in the loop.

    ./run.sh generate.py --prompt "a red fox in fresh snow" --seed 1 --out /tmp/fox.png

Several --prompt / --seed values render every combination; the three models
are loaded one after another (pipeline.render). With --inputs (a
comfy_inputs.py .npz) the prompt and noise are ComfyUI's, so the image and
the conditioning can be compared with ComfyUI's render.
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
ap.add_argument("--width", type=int, default=2048)
ap.add_argument("--height", type=int, default=2048)
ap.add_argument("--steps", type=int, default=2)
ap.add_argument("--shift", type=float, default=12.0)
ap.add_argument("--attn", choices=("bf16", "int8"), default="int8")
ap.add_argument("--out", default="/tmp/h3.png", help="with several images: name-<n>.png")
a = ap.parse_args()
if not a.prompt and not a.inputs:
    ap.error("give --prompt or --inputs")

jobs = [dict(prompt=p, seed=s) for p in a.prompt or [] for s in a.seed or [0]]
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
stem, ext = os.path.splitext(a.out)
for n, (job, image, st) in enumerate(zip(jobs, images, stats)):
    path = a.out if len(jobs) == 1 else f"{stem}-{n}{ext}"
    Image.fromarray(image).save(path)
    print(f"{path}: {image.shape[1]}x{image.shape[0]}, seed {job['seed']}: sample {st['sample']:.2f}s, "
          f"decode {st['decode']:.2f}s", flush=True)
print(f"total {time.monotonic() - t0:.0f}s (text {stats[-1]['text']:.1f}s)")
