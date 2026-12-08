#!/usr/bin/env python3
"""text.py against ComfyUI (ref_text.py's .npz): token ids, embedding rows,
every layer's output, the conditioning; then the encode time.

    ./run.sh test_text.py --ref /tmp/h3-text-fox.npz [--layers 2]

A ref_pipeline.py --image --layers dump is a prompt about a picture: also
the language model's input rows, MRoPE ids and the DiT's tags.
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


def rows_report(out: np.ndarray, want: np.ndarray) -> str:
    """Where a conditioning's error sits: a picture's rows are not all equally stable."""
    out, want = out.reshape(-1, out.shape[-1]), want.reshape(-1, want.shape[-1])
    e = np.linalg.norm(out - want, axis=1) / np.linalg.norm(want, axis=1)
    calm = e < 0.1
    return (f"per row: median {np.median(e):.4f}, {int((~calm).sum())} of {len(e)} above 10% (worst {e.max():.2f}); "
            f"without those rel-L2 {rel(out[calm], want[calm]):.5f}")


def layers_report(taps: dict, out: np.ndarray, ref, context: str) -> None:
    for i in sorted({0, 1, 2, 3, 9, 24, 39, a.layers - 1} & set(taps)):
        print(f"  layer {i:2d}: rel-L2 {rel(taps[i], ref['layers'][i]):.5f} cosine {cosine(taps[i], ref['layers'][i]):.6f}")
    if a.layers == len(ref["layers"]):
        print(f"  conditioning: rel-L2 {rel(out, ref[context]):.5f} cosine {cosine(out, ref[context]):.6f}")


for path in a.ref:
    ref = np.load(path)
    if "vision_image" in ref:
        prompt, taps = str(ref["prompt"]), {}
        rows, positions, deepstack, tags, start, count = encoder.edit_rows(prompt, ref["vision_image"])
        want = ref["embeds"][0]
        picture = slice(start, start + count)
        text_rows = np.r_[0:start, start + count:len(rows)]
        print(f"{path}: {len(rows)} rows, the picture's {count} from {start} (ComfyUI: {len(want)}, "
              f"{int((ref['ids'] < 0).sum())} picture entry at {int(np.flatnonzero(ref['ids'] < 0)[0])}); "
              f"vision {encoder.times['vision']:.2f}s")
        print(f"  input rows: text rel-L2 {rel(rows[text_rows], want[text_rows]):.2e}, picture rel-L2 "
              f"{rel(rows[picture], want[picture]):.4f} cosine {cosine(rows[picture], want[picture]):.6f}")
        for i in range(len(deepstack)):
            print(f"  DeepStack {i}: rel-L2 {rel(deepstack[i, picture], ref['vision_deepstack'][i]):.4f}")
        print(f"  MRoPE ids max abs diff {np.abs(positions - ref['position_ids']).max():.0f}, "
              f"tags {'match' if np.array_equal(tags, ref['tags']) else 'DIFFER'}")
        t0 = time.monotonic()
        out = encoder.encode_rows(rows, positions, deepstack, tap=lambda i, x: taps.__setitem__(i, x.to_numpy()))
        print(f"  {a.layers} layers: {time.monotonic() - t0:.2f}s; pool free {dev.stats['free_memory'] / 2**30:.2f} GiB")
        if "layers" in ref:
            layers_report(taps, out, ref, "cond")
        elif a.layers == 50:
            print(f"  conditioning: rel-L2 {rel(out, ref['cond']):.5f} cosine {cosine(out, ref['cond']):.6f}")
        if a.layers == 50:
            print(f"  {rows_report(out, ref['cond'])}")
            for other in a.ref:
                if other != path:
                    print(f"  ComfyUI's own two runs ({other}): rel-L2 {rel(np.load(other)['cond'], ref['cond']):.5f}, "
                          f"{rows_report(np.load(other)['cond'], ref['cond'])}")
        # the same language model on ComfyUI's own rows: what the tower's difference costs
        out = encoder.encode_rows(want, ref["position_ids"], np.pad(
            ref["vision_deepstack"], ((0, 0), (start, len(rows) - start - count), (0, 0))))
        if a.layers == 50:
            print(f"  on ComfyUI's input rows and DeepStack: conditioning rel-L2 {rel(out, ref['cond']):.5f} "
                  f"cosine {cosine(out, ref['cond']):.6f}; {rows_report(out, ref['cond'])}")
        continue
    ids = encoder.tokenize(str(ref["prompt"]))
    print(f"{path}: {len(ids)} tokens, ids {'match' if ids == ref['ids'].tolist() else f'DIFFER: {ids} vs {ref}'}; "
          f"embedding rows rel-L2 {rel(encoder.embed_rows(ids), ref['embeds']):.2e}")
    taps = {}
    out = encoder.encode_ids(ids, tap=lambda i, x: taps.__setitem__(i, x.to_numpy()))
    layers_report(taps, out, ref, "context")
    for r in range(a.runs):
        t0 = time.monotonic()
        encoder.encode_ids(ids)
        print(f"  run {r}: encode {time.monotonic() - t0:.2f}s; pool free {dev.stats['free_memory'] / 2**30:.2f} GiB")
