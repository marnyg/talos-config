#!/usr/bin/env python3
"""One compile for every prompt length (talos-config-e6rx.11): the DiT
compiled with symbolic text rows against a compile pinned to each length,
on the same inputs. Expected: bit-identical final latents.

    ./run.sh test_text_len.py --layers 4 --latent 32 --txt 1 21 64 300
"""
import argparse
import os
import time

import numpy as np
from max.driver import Accelerator

import pipeline

ap = argparse.ArgumentParser()
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/diffusion_models/minimax_h3_image_pdmd2_nvfp4_gridsr.safetensors"))
ap.add_argument("--attn", choices=("bf16", "int8"), default="int8")
ap.add_argument("--layers", type=int, default=4)
ap.add_argument("--latent", type=int, default=32)
ap.add_argument("--txt", type=int, nargs="+", default=[1, 21, 64, 300])
ap.add_argument("--no-static", action="store_true", help="only run the lengths through the one compile")
a = ap.parse_args()

dev = Accelerator()
rng = np.random.default_rng(0)
noise = rng.standard_normal((1, 24, 1, a.latent, a.latent), dtype=np.float32)
sigmas = pipeline.flow_sigmas(2, 12.0)
contexts = {n: rng.standard_normal((1, n, 5120), dtype=np.float32) * 3.0 for n in a.txt}
kw = dict(latent_hw=(a.latent, a.latent), layers=a.layers, attn=a.attn)
dit = pipeline.DiT(a.ckpt, dev, **kw)
got = {}
for n in a.txt:
    t0 = time.monotonic()
    got[n] = dit.sample(noise, contexts[n], sigmas)
    print(f"{n:4d} text rows: {(time.monotonic() - t0) * 1e3:.0f} ms for 2 steps "
          f"(forwards {' '.join(f'{t * 1e3:.0f}' for t in dit.times)} ms)", flush=True)
if a.no_static:
    raise SystemExit
del dit
bad = 0
for n in a.txt:
    static = pipeline.DiT(a.ckpt, dev, text_rows=n, **kw)
    want = static.sample(noise, contexts[n], sigmas)
    del static
    same = np.array_equal(got[n], want)
    bad += not same
    print(f"{n:4d} text rows: {'bit-identical' if same else 'DIFFERS'} "
          f"(rel-L2 {np.linalg.norm(got[n] - want) / np.linalg.norm(want):.2e})", flush=True)
raise SystemExit(1 if bad else 0)
