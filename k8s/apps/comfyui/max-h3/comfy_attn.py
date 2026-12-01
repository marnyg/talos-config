#!/usr/bin/env python3
"""ComfyUI's comfy_kitchen INT8 attention on test_attn.py --save inputs:
accuracy against the same FP32 reference, and timing. ComfyUI's venv."""
import statistics
import sys

import numpy as np
import torch
import comfy_kitchen

d = np.load(sys.argv[1])
q, k, v = (torch.from_numpy(d[n]).cuda().bfloat16().transpose(1, 2).contiguous() for n in ("q", "k", "v"))
for _ in range(3):
    out = comfy_kitchen.int8_attention(q, k, v)
torch.cuda.synchronize()
times = []
for _ in range(20):
    s, e = torch.cuda.Event(True), torch.cuda.Event(True)
    s.record()
    out = comfy_kitchen.int8_attention(q, k, v)
    e.record()
    e.synchronize()
    times.append(s.elapsed_time(e))
o = out.transpose(1, 2)[0].float().cpu().numpy()  # [S, H, D]
x, y = o[d["rows"]], d["ref"]
print(f"comfy_kitchen int8_attention {tuple(q.shape)}: {statistics.median(times):.3f} ms; vs FP32 NumPy: "
      f"cosine {float((x * y).sum() / np.linalg.norm(x) / np.linalg.norm(y)):.6f} "
      f"rel-L2 {np.linalg.norm(x - y) / np.linalg.norm(y):.5f}")
