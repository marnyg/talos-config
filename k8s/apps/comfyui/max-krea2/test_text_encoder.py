#!/usr/bin/env python3
"""MAX Krea 2 text encoder vs ComfyUI's conditioning (ref_pipeline.py dump).

    ./run.sh test_text_encoder.py --ref /tmp/krea2-e2e.npz
"""
import argparse
import gc
import os
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator

import text_encoder

ap = argparse.ArgumentParser()
ap.add_argument("--ref", required=True)
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/text_encoders/qwen3vl_4b_fp8_scaled.safetensors"))
a = ap.parse_args()
ref = np.load(a.ref)
prompt = str(ref["prompt"])

dev = Accelerator()
print("device", dev.stats)
te = text_encoder.Krea2TextEncoder(Path(a.ckpt), dev)
print("after load", dev.stats)
tokens = te.tokenize(prompt)
same = tokens == ref["tokens"].tolist()
print(f"tokens: {len(tokens)}, identical to ComfyUI: {same}")
if not same:
    print(" max ", tokens, "\n comfy", ref["tokens"].tolist())
for i in range(3):
    t0 = time.monotonic()
    cond = te.encode(prompt)
    print(f"encode {i}: {time.monotonic() - t0:.3f}s {cond.shape}")
r = ref["cond"]
if cond.shape != r.shape:
    raise SystemExit(f"shape {cond.shape} != ComfyUI {r.shape}")
pairs = [("all", cond, r)] + [
    (f"tap {t:2d}", cond[..., i * 2560:(i + 1) * 2560], r[..., i * 2560:(i + 1) * 2560])
    for i, t in enumerate(text_encoder.TAPS)]
for name, x, y in pairs:
    x, y = x.astype(np.float64).ravel(), y.astype(np.float64).ravel()
    print(f"{name}: cosine {x @ y / (np.linalg.norm(x) * np.linalg.norm(y)):.6f}  "
          f"rel-L2 {np.linalg.norm(x - y) / np.linalg.norm(y):.4f}")
np.savez("/tmp/krea2-max-cond.npz", cond=cond)
del te
gc.collect()
print("after del", dev.stats)
