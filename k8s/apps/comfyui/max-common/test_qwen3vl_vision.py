#!/usr/bin/env python3
"""qwen3vl_vision.py against ComfyUI: the host-side patches and MRoPE ids, and
the tower's merged and DeepStack rows, from a dump with `ref_image`,
`vision_patches`, `vision_merged`, `vision_deepstack`, `position_ids`,
`embeds` (max-qwen21/ref_pipeline.py --image; max-h3's, where the tower's
copy of the picture is `vision_image`).

    (cd ../max-qwen21 && ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --image in.png --out /tmp/q21-edit.npz)
    ./run.sh test_qwen3vl_vision.py --ref /tmp/q21-edit.npz --size 8b \
        --ckpt ~/disks/1TB-2024/ai/models/text_encoders/qwen3vl_8b_w4a8.safetensors
    ./run.sh test_qwen3vl_vision.py --ref /tmp/h3-edit.npz --size 32b --prefix visual. \
        --ckpt ~/disks/1TB-2024/ai/models/text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors
"""
import argparse
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator

import qwen3vl_vision as vision

ap = argparse.ArgumentParser()
ap.add_argument("--ref", required=True)
ap.add_argument("--ckpt", required=True)
ap.add_argument("--size", default="8b", choices=tuple(vision.CONFIGS))
ap.add_argument("--prefix", default="model.visual.")
a = ap.parse_args()
ref = np.load(a.ref)
image = ref["vision_image"] if "vision_image" in ref else ref["ref_image"]


def compare(name: str, got: np.ndarray, want: np.ndarray) -> None:
    cos = float((got * want).sum() / np.linalg.norm(got) / np.linalg.norm(want))
    print(f"{name}: cosine {cos:.6f}, relative error {np.linalg.norm(got - want) / np.linalg.norm(want):.4f}")


patches, (gh, gw) = vision.patchify(image)
print(f"grid {gh}x{gw}, ComfyUI's {ref['vision_grid'].tolist()}; patches max abs diff "
      f"{np.abs(patches - ref['vision_patches']).max():.1e}")
want = ref["position_ids"]
rows = gh * gw // 4
start = int(np.flatnonzero(np.diff(want[0]) == 0)[0])  # the image's rows share one T position
print(f"MRoPE ids (image rows from {start}): max abs diff "
      f"{np.abs(vision.mrope_position_ids(want.shape[1], start, gh, gw) - want).max():.0f}")

dev = Accelerator()
tower = vision.VisionTower(Path(a.ckpt).expanduser(), dev, a.size, out=ref["vision_merged"].shape[-1], prefix=a.prefix)
print("after load", dev.stats)
for _ in range(2):
    t0 = time.monotonic()
    merged, deepstack, _ = tower.encode(image)
    dt = time.monotonic() - t0
print(f"{merged.shape[0]} rows, warm {dt:.2f}s")
compare("merged", merged, ref["vision_merged"])
for i in range(len(deepstack)):
    compare(f"DeepStack {i}", deepstack[i], ref["vision_deepstack"][i])
compare("the image's rows in the language model's input", merged, ref["embeds"][0, start:start + rows])
