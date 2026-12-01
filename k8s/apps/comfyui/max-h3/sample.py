#!/usr/bin/env python3
"""H3 Image sampling on MAX: the DiT graph in ComfyUI's Euler loop.

The MAX side of ref_sample.py: same noise, context and schedule, the same
host arithmetic (bf16 model input and output, CONST denoising, Euler), and
per-step parity against its .npz. Without --ref it samples synthetic inputs
at --latent/--txt. NVFP4 checkpoints only (every weight comes from --ckpt).
"""
import argparse
import os
import statistics

import numpy as np
from max.driver import Accelerator

import h3
import pipeline

ap = argparse.ArgumentParser()
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/diffusion_models/minimax_h3_image_pdmd2_nvfp4_gridsr.safetensors"))
ap.add_argument("--attn", choices=("bf16", "int8"), default="bf16", help="DiT attention kernel")
ap.add_argument("--quant", choices=("nvfp4", "nvfp4_unit"), default="nvfp4")
ap.add_argument("--ref", help=".npz from ref_sample.py")
ap.add_argument("--inputs", help=".npz from comfy_inputs.py: real context + KSampler noise")
ap.add_argument("--layers", type=int, default=50)
ap.add_argument("--latent", type=int, default=128)
ap.add_argument("--txt", type=int, default=256)
ap.add_argument("--steps", type=int, default=2)
ap.add_argument("--shift", type=float, default=12.0, help="0: the checkpoint's PDD grid")
ap.add_argument("--runs", type=int, default=2, help="sample this many times (first includes warm-up)")
ap.add_argument("--save", help="write the final latent .npy")
ap.add_argument("--static-text", action="store_true",
                help="compile for this prompt's length only (default: any length)")
a = ap.parse_args()

ref = np.load(a.ref) if a.ref else None
text_tags = None  # per-token AdaLN modality tags of the text (default: all 1)
dev = Accelerator()
if ref is not None:
    noise, context, sigmas = ref["noise"], ref["context"], ref["sigmas"]
elif a.inputs:
    _inputs = np.load(a.inputs)
    noise, context = _inputs["noise"], _inputs["context"]
    text_tags = _inputs["tags"]
    sigmas = pipeline.flow_sigmas(a.steps, a.shift) if a.shift else h3.PDD_SIGMAS
else:
    rng = np.random.default_rng(0)
    noise = rng.standard_normal((1, 24, 1, a.latent, a.latent), dtype=np.float32)
    context = rng.standard_normal((1, a.txt, 5120), dtype=np.float32) * 3.0
    sigmas = pipeline.flow_sigmas(a.steps, a.shift) if a.shift else h3.PDD_SIGMAS
if a.shift and ref is not None:
    mine = pipeline.flow_sigmas(len(sigmas) - 1, a.shift)
    print("sigmas", sigmas.tolist(), "ours", "identical" if np.array_equal(mine, sigmas) else mine.tolist())

dit = pipeline.DiT(a.ckpt, dev, latent_hw=tuple(noise.shape[-2:]), layers=a.layers, quant=a.quant, attn=a.attn,
                   text_rows=context.shape[1] if a.static_text else None)
if ref is not None:
    p = dit.prepare(noise, context, sigmas[0], sigmas, text_tags)
    if not np.array_equal(p["position_ids"], ref["position_ids"]):
        raise AssertionError("packed layout differs from Comfy's")


def metrics(candidate, expected):
    cos = float((candidate * expected).sum() / (np.linalg.norm(candidate) * np.linalg.norm(expected)))
    return f"cosine {cos:.6f} rel-L2 {np.linalg.norm(candidate - expected) / np.linalg.norm(expected):.4f}"


for r in range(a.runs):
    def report(i, out):
        note = f"  vs Comfy {metrics(out, ref['outs'][i])}" if ref is not None and r == a.runs - 1 else ""
        print(f"run {r} step {i}: sigma {float(sigmas[i]):.6f} -> {float(sigmas[i + 1]):.6f}  "
              f"{dit.times[-1] * 1e3:.0f} ms{note}", flush=True)

    x = dit.sample(noise, context, sigmas, text_tags, callback=report)
    print(f"run {r}: sampling {sum(dit.times):.2f} s ({len(dit.times)} forwards, "
          f"median {statistics.median(dit.times) * 1e3:.0f} ms)")
if ref is not None:
    print(f"final latent vs Comfy: {metrics(x, ref['final'])}")
if a.save:
    np.save(a.save, x)
print(f"pool free after sampling {dev.stats['free_memory'] / 2**30:.2f} GiB")
