#!/usr/bin/env python3
"""One H3 Image job in its own process (called by webapp.py).

    h3_job.py <spec.json>

A fresh process per job: a previous job's compiled DiT leaves pool memory
fragmented (a 2048² job after a 1024² one ran out of memory in one process,
while a fresh process runs it). The process prints
    PROGRESS <stage>|[step]     before each stage and after each sampling step
    LOG <text>                  for the console
    DONE <json>                 last line, on success
and writes the PNG to spec["png"]. The conditioning of a prompt is cached as
.npy in spec["cache"], so a repeat prompt skips the text tower.
"""
import hashlib
import json
import sys
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from PIL import Image

import pipeline


def main() -> None:
    spec = json.loads(Path(sys.argv[1]).read_text())
    prompt = spec["prompt"]
    cache = Path(spec["cache"])
    cache.mkdir(parents=True, exist_ok=True)
    cached = cache / (hashlib.sha256(prompt.encode()).hexdigest()[:24] + ".npy")
    contexts = {prompt: np.load(cached)} if cached.exists() else {}

    def progress(stage, step=None):
        print(f"PROGRESS {stage}|{'' if step is None else step}", flush=True)

    dev = Accelerator()
    paths = {k: Path(v) for k, v in spec["paths"].items()}
    images, stats, contexts = pipeline.render(
        paths, dev, [dict(prompt=prompt, seed=spec["seed"])], width=spec["width"], height=spec["height"],
        steps=spec["steps"], shift=spec["shift"], attn=spec["attn"],
        log=lambda m: print(f"LOG {m}", flush=True), contexts=contexts, progress=progress)
    if not cached.exists():
        np.save(cached, contexts[prompt])
    Image.fromarray(images[0]).save(spec["png"])
    times = dict(text=round(stats[-1]["text"], 2), sample=round(stats[0]["sample"], 2),
                 vae=round(stats[0]["decode"], 2))
    print("DONE " + json.dumps(times), flush=True)


if __name__ == "__main__":
    main()
