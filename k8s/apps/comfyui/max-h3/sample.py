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
import time
from pathlib import Path

import numpy as np
from max.driver import Accelerator
from max.experimental import functional as F
from max.experimental.tensor import Tensor
from max.graph.weights import load_weights

import h3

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
a = ap.parse_args()

PROJ = ("attn.qkv_proj", "attn.out_proj", "mlp.fc1", "mlp.fc2")
META = (".comfy_quant", ".attn.comfy_attention.config")
HOST = ("adaln_t_table", "rope.inv_freq", "final_layer.video_out.weight", "final_layer.video_out.bias")


def bf16_round(x: np.ndarray) -> np.ndarray:
    """float32 -> nearest BF16 (ties to even), kept as float32."""
    bits = np.ascontiguousarray(x, dtype=np.float32).view(np.uint32)
    bits = (bits + (((bits >> 16) & 1) + 0x7FFF)) & np.uint32(0xFFFF0000)
    return bits.view(np.float32)


def flow_sigmas(steps: int, shift: float) -> np.ndarray:
    """ComfyUI's `simple` scheduler over ModelSamplingDiscreteFlow(shift), in float32."""
    t = (np.arange(1, 1001, dtype=np.float32) / np.float32(1000)) * np.float32(1000)
    t = t / np.float32(1000)
    s = np.float32(shift)
    table = (s * t / (np.float32(1) + (s - np.float32(1)) * t)).astype(np.float32)
    ss = len(table) / steps
    return np.array([table[-(1 + int(x * ss))] for x in range(steps)] + [0.0], dtype=np.float32)


ref = np.load(a.ref) if a.ref else None
text_tags = None  # per-token AdaLN modality tags of the text (default: all 1)
dev = Accelerator()
t0 = time.monotonic()
weights = load_weights([Path(a.ckpt)])
host = {k: np.array(weights[k].data().to_buffer().to_numpy(), copy=True) for k in HOST}
sd = {}
for key, value in weights.items():
    if key in HOST or key.endswith(META):
        continue
    if key.startswith("blocks.") and int(key.split(".")[1]) >= a.layers:
        continue
    if key.startswith("blocks.") and any(n in key for n in PROJ):
        sd[key] = h3.prepare_nvfp4_weight(key, value.data())
    else:
        sd[key] = value.data()

if ref is not None:
    noise, context, sigmas = ref["noise"], ref["context"], ref["sigmas"]
elif a.inputs:
    _inputs = np.load(a.inputs)
    noise, context = _inputs["noise"], _inputs["context"]
    text_tags = _inputs["tags"]
    sigmas = flow_sigmas(a.steps, a.shift) if a.shift else h3.PDD_SIGMAS
else:
    rng = np.random.default_rng(0)
    noise = rng.standard_normal((1, 24, 1, a.latent, a.latent), dtype=np.float32)
    context = rng.standard_normal((1, a.txt, 5120), dtype=np.float32) * 3.0
    sigmas = flow_sigmas(a.steps, a.shift) if a.shift else h3.PDD_SIGMAS
if a.shift and ref is not None:
    mine = flow_sigmas(len(sigmas) - 1, a.shift)
    print("sigmas", sigmas.tolist(), "ours", "identical" if np.array_equal(mine, sigmas) else mine.tolist())


def prepare(x, sigma):
    return h3.prepare_inputs(bf16_round(x), context, float(sigma), sigmas, host["adaln_t_table"],
                             host["rope.inv_freq"], host["final_layer.video_out.weight"],
                             host["final_layer.video_out.bias"], text_token_tags=text_tags)


p = prepare(noise, sigmas[0])
if ref is not None and not np.array_equal(p["position_ids"], ref["position_ids"]):
    raise AssertionError("packed layout differs from Comfy's")
with F.lazy():
    model = h3.H3ImageDiT(layers=a.layers, quant=a.quant, attn=a.attn)
    model.to(dev)
missing, extra = set(dict(model.parameters)) - set(sd), set(sd) - set(dict(model.parameters))
if missing or extra:
    raise RuntimeError(f"missing {sorted(missing)[:6]} extra {sorted(extra)[:6]}")
run = model.compile(*model.input_types(dev, visual_rows=p["visual"].shape[0], text_rows=p["context"].shape[0],
                                       time_levels=p["t_emb"].shape[0], target_rows=p["target_indices"].shape[0]),
                    weights=sd, custom_extensions=[h3.KERNELS])
print(f"load + compile {time.monotonic() - t0:.0f}s; pool free {dev.stats['free_memory'] / 2**30:.2f} GiB", flush=True)

NAMES = ("visual", "context", "t_emb", "mod_indices", "target_indices", "rope_cos", "rope_sin", "pdd_weight", "pdd_bias")


def gpu(array):
    return Tensor.from_dlpack(np.ascontiguousarray(array)).to(dev)


def metrics(candidate, expected):
    cos = float((candidate * expected).sum() / (np.linalg.norm(candidate) * np.linalg.norm(expected)))
    return f"cosine {cos:.6f} rel-L2 {np.linalg.norm(candidate - expected) / np.linalg.norm(expected):.4f}"


h, w = noise.shape[-2:]
for r in range(a.runs):
    x = noise * sigmas[0]
    inputs = [gpu(p[n]) for n in NAMES]  # layout/RoPE/indices/context fixed for the run
    times = []
    for i in range(len(sigmas) - 1):
        s, s_next = np.float32(sigmas[i]), np.float32(sigmas[i + 1])
        step = prepare(x, s)
        for j in (0, 2, 7, 8):  # visual, t_emb, PDD head
            inputs[j] = gpu(step[NAMES[j]])
        t1 = time.monotonic()
        result = run(*inputs)
        dev.synchronize()
        times.append(time.monotonic() - t1)
        out = bf16_round(h3.unpatchify(result.to_numpy(), h, w))
        result = None
        denoised = x - out * s
        x = x + ((x - denoised) / s) * (s_next - s)
        note = f"  vs Comfy {metrics(out, ref['outs'][i])}" if ref is not None and r == a.runs - 1 else ""
        print(f"run {r} step {i}: sigma {float(s):.6f} -> {float(s_next):.6f}  {times[-1] * 1e3:.0f} ms{note}", flush=True)
    print(f"run {r}: sampling {sum(times):.2f} s ({len(times)} forwards, median {statistics.median(times) * 1e3:.0f} ms)")
if ref is not None:
    print(f"final latent vs Comfy: {metrics(x, ref['final'])}")
if a.save:
    np.save(a.save, x)
