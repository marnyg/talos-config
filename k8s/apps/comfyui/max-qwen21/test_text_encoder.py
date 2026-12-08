#!/usr/bin/env python3
"""MAX Qwen3-VL-8B text encoder against ComfyUI's conditioning.

    ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --cond-only --out /tmp/q21-cond.npz
    ./run.sh test_text_encoder.py --ref /tmp/q21-cond.npz

With a reference image (the dump of ref_pipeline.py --image): the language
model's input rows and positions, then the conditioning and the image slot.

    ./run.sh test_text_encoder.py --ref /tmp/q21-edit.npz
"""
import argparse
import os
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator

import text_encoder

ap = argparse.ArgumentParser()
ap.add_argument("--ref", required=True, help="ref_pipeline.py dump (cond, tokens, prompt)")
ap.add_argument("--clip", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/text_encoders/qwen3vl_8b_w4a8.safetensors"))
a = ap.parse_args()
ref = np.load(a.ref)
dev = Accelerator()
te = text_encoder.Qwen21TextEncoder(Path(a.clip), dev)
if "ref_image" in ref:
    _, rows, positions, _, start, count = te.edit_rows(str(ref["prompt"]), ref["ref_image"])
    want = ref["embeds"][0]
    text = np.r_[0:start, start + count:len(rows)]
    print(f"rows {rows.shape} ref {want.shape}; text rows max abs diff {np.abs(rows[text] - want[text]).max():.1e}; "
          f"position ids max abs diff {np.abs(positions - ref['position_ids']).max():.0f}")
    for i in range(3):
        t0 = time.monotonic()
        cond, slot = te.encode_edit(str(ref["prompt"]), ref["ref_image"])
        print(f"encode {i}: {time.monotonic() - t0:.3f}s", dev.stats)
    print("image slot", slot, "ref", ref["image_slots"].tolist())
else:
    tokens = te.tokenize(str(ref["prompt"]))
    print("tokens identical:", tokens == ref["tokens"].tolist(), len(tokens))
    for i in range(3):
        t0 = time.monotonic()
        cond = te.encode(str(ref["prompt"]))
        print(f"encode {i}: {time.monotonic() - t0:.3f}s", dev.stats)
r = ref["cond"]
print("shape", cond.shape, "ref", r.shape)
x, y = cond.astype(np.float64).ravel(), r.astype(np.float64).ravel()
print(f"cosine {x @ y / np.linalg.norm(x) / np.linalg.norm(y):.6f}  rel-L2 {np.linalg.norm(x - y) / np.linalg.norm(y):.4f}")
per_tok = [float(np.dot(cond[0, i], r[0, i]) / np.linalg.norm(cond[0, i]) / np.linalg.norm(r[0, i]))
           for i in range(r.shape[1])]
print("per-token cosine min", min(per_tok), "mean", np.mean(per_tok))
