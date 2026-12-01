#!/usr/bin/env python3
"""ComfyUI reference for the H3 text encoder (text.py's parity target):
token ids, the embedding rows, every layer's output and the conditioning,
for text-only prompts. ComfyUI venv, GPU free of MAX; one prompt a process
(the in-process encoder does not release its VRAM).

    ref_text.py --prompt "..." --out /tmp/h3-text-ref.npz
"""
import argparse
import os
import sys
import time

ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--te", default=os.path.expanduser(
    "~/disks/1TB-2024/ai/models/text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors"))
ap.add_argument("--prompt", required=True)
ap.add_argument("--out", required=True)
a = ap.parse_args()
sys.argv = sys.argv[:1] + ["--lowvram", "--reserve-vram", "4"]  # the 15.7 GB encoder does not fit whole
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402

import comfy.sd  # noqa: E402

clip = comfy.sd.load_clip([a.te], clip_type=comfy.sd.CLIPType.MINIMAX)
tokens = clip.tokenize(a.prompt, images=[], picture_label="Picture %d: ")
ids = [t[0] for t in tokens["qwen3vl_32b"][0]]
model = clip.cond_stage_model.qwen3vl_32b.transformer.model
layers, embeds = [], []
model.embed_tokens.register_forward_hook(lambda m, i, o: embeds.append(o.detach().float().cpu().numpy()))
for layer in model.layers:
    layer.register_forward_hook(lambda m, i, o: layers.append(o[0].detach().float().cpu().numpy()))
t0 = time.monotonic()
cond = clip.encode_from_tokens_scheduled(tokens)  # once: a second encode tries to load more and OOMs
torch.cuda.synchronize()
print(f"ComfyUI encode {len(ids)} tokens: {time.monotonic() - t0:.2f}s (includes the model load)")
context, extra = cond[0]
np.savez(a.out, prompt=a.prompt, ids=np.asarray(ids, dtype=np.int64), embeds=embeds[0][0],
         layers=np.concatenate(layers), context=context.float().cpu().numpy())
print(a.out, "ids", ids, "embeds", embeds[0].shape, "layers", np.concatenate(layers).shape,
      "context", tuple(context.shape), "dtype", context.dtype)
