#!/usr/bin/env python3
"""text.py against ComfyUI (ref_text.py's .npz): token ids, embedding rows,
every layer's output, the conditioning; then the encode time.

    ./run.sh test_text.py --ref /tmp/h3-text-fox.npz [--layers 2]
"""
import argparse
import os
import time

import numpy as np
from max.driver import Accelerator

import text

ap = argparse.ArgumentParser()
ap.add_argument("--ckpt", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors"))
ap.add_argument("--ref", required=True, nargs="+")
ap.add_argument("--layers", type=int, default=50)
ap.add_argument("--runs", type=int, default=3)
a = ap.parse_args()


def rel(x, y):
    return float(np.linalg.norm(x - y) / np.linalg.norm(y))


def cosine(x, y):
    return float((x * y).sum() / (np.linalg.norm(x) * np.linalg.norm(y)))


dev = Accelerator()
encoder = text.TextEncoder(a.ckpt, dev, layers=a.layers)
print(f"pool free {dev.stats['free_memory'] / 2**30:.2f} GiB")
for path in a.ref:
    ref = np.load(path)
    ids = encoder.tokenize(str(ref["prompt"]))
    print(f"{path}: {len(ids)} tokens, ids {'match' if ids == ref['ids'].tolist() else f'DIFFER: {ids} vs {ref}'}; "
          f"embedding rows rel-L2 {rel(encoder.embed_rows(ids), ref['embeds']):.2e}")
    taps = {}
    out = encoder.encode_ids(ids, tap=lambda i, x: taps.__setitem__(i, x.to_numpy()))
    for i in sorted({0, 1, 2, 9, 24, 39, a.layers - 1} & set(taps)):
        print(f"  layer {i:2d}: rel-L2 {rel(taps[i], ref['layers'][i]):.5f} cosine {cosine(taps[i], ref['layers'][i]):.6f}")
    if a.layers == len(ref["layers"]):
        print(f"  conditioning: rel-L2 {rel(out, ref['context']):.5f} cosine {cosine(out, ref['context']):.6f}")
    for r in range(a.runs):
        t0 = time.monotonic()
        encoder.encode_ids(ids)
        print(f"  run {r}: encode {time.monotonic() - t0:.2f}s; pool free {dev.stats['free_memory'] / 2**30:.2f} GiB")
