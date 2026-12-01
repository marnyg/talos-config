#!/usr/bin/env python3
"""ComfyUI GPU reference for the MAX Qwen-Image 2.1 DiT port (ComfyUI venv).

Builds comfy/ldm/qwen_image21 with the first --layers blocks of a quantized
checkpoint, runs one forward on seeded inputs and saves inputs and output.

    ~/disks/1TB-2024/ai/venv/bin/python ref_dump.py --layers 2 --out /tmp/q21-ref-2.npz
    ./run.sh parity.py --layers 2 --ref /tmp/q21-ref-2.npz
"""
import argparse
import os
import sys

MODELS = os.path.expanduser("~/disks/1TB-2024/ai/models")
ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--ckpt", default=f"{MODELS}/diffusion_models/qwen-image-2.1-step90000-NVFP4-comfy.safetensors")
ap.add_argument("--layers", type=int, default=2)
ap.add_argument("--latent", type=int, default=16, help="latent H = W (1024 px is 64)")
ap.add_argument("--txt", type=int, default=64)
ap.add_argument("--t", type=float, default=0.7)
ap.add_argument("--w4a16", action="store_true", help="dequantize every layer and keep BF16 activations")
ap.add_argument("--lora", metavar="FILE[:STRENGTH]",
                help="exact LoRA by forward hooks (y += s * B @ A @ x), the math of LoraLoaderBypassModelOnly")
ap.add_argument("--blocks", action="store_true", help="also save every block's output (`block_N`)")
ap.add_argument("--benchmark", type=int, default=0, metavar="N", help="time N forwards with CUDA events")
ap.add_argument("--out", required=True)
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402
import torch.nn.functional as F  # noqa: E402
from safetensors import safe_open  # noqa: E402

import comfy.ldm.qwen_image21.model as qm  # noqa: E402
import comfy.ops  # noqa: E402
import comfy.quant_ops  # noqa: E402  # registers the quantized layouts

sd = {}
with safe_open(a.ckpt, "pt", device="cpu") as f:
    for k in f.keys():
        if k.startswith("transformer_blocks.") and int(k.split(".")[1]) >= a.layers:
            continue
        t = f.get_tensor(k)
        # _load_quantized_module decodes comfy_quant with numpy(): keep it on the CPU
        sd[k] = t if k.endswith(".comfy_quant") else t.cuda()

operations = comfy.ops.mixed_precision_ops(compute_dtype=torch.bfloat16, full_precision_mm=a.w4a16)
m = qm.QwenImage21Transformer2DModel(num_layers=a.layers, dtype=torch.bfloat16, device="cuda", operations=operations)
print(m.load_state_dict(sd, strict=True))
m.eval()

if a.lora:
    import comfy.utils

    # comfy.ops.linear_input_act(self.out, ...) does not call `out` as a
    # module, so a hook on it would never fire: use the unfused form.
    def swiglu(self, x):
        gate, up = self.gate_up(x).chunk(2, dim=-1)
        return self.out(F.silu(gate) * up)

    qm.SwiGLUFeedForward.forward = swiglu
    path, _, strength = a.lora.partition(":")
    lsd = {k.removeprefix("transformer.").removeprefix("diffusion_model."): v.float().cuda()
           for k, v in comfy.utils.load_torch_file(path).items()}
    s = float(strength or 1.0)

    def delta(x, name):
        return ((x.float() @ lsd[f"{name}.lora_A.weight"].T) @ lsd[f"{name}.lora_B.weight"].T) * s

    hooked = 0
    for name, module in m.named_modules():
        if name.endswith(".img_mlp.gate_up"):
            base = name[:-len(".gate_up")]
            names = [f"{base}.gate_layer", f"{base}.proj"]
        else:
            names = [name]
        if f"{names[0]}.lora_A.weight" not in lsd:
            continue

        def hook(module, args, output, names=names):
            return output + torch.cat([delta(args[0], n) for n in names], dim=-1).to(output.dtype)

        module.register_forward_hook(hook)
        hooked += len(names)
    print("LoRA hooks:", hooked)

debug = {}
if a.blocks:
    for i, block in enumerate(m.transformer_blocks):
        block.register_forward_hook(
            lambda module, args, output, i=i: debug.__setitem__(f"block_{i}", output.float().cpu().numpy()))
    m.txt_in.register_forward_hook(
        lambda module, args, output: debug.__setitem__("txt_in", output.float().cpu().numpy()))

g = torch.Generator().manual_seed(0)
x = torch.randn(1, 64, a.latent, a.latent, generator=g)
ctx = torch.randn(1, a.txt, 4096, generator=g) * 3.0
t = torch.tensor([a.t])
inputs = (x.cuda().bfloat16(), t.cuda(), ctx.cuda().bfloat16())
with torch.inference_mode():
    out = m(*inputs)
print("out", tuple(out.shape), "mean", out.float().mean().item(), "std", out.float().std().item())
if a.benchmark:
    import statistics

    with torch.inference_mode():
        for _ in range(2):
            m(*inputs)
        torch.cuda.reset_peak_memory_stats()
        times = []
        for _ in range(a.benchmark):
            start, end = torch.cuda.Event(True), torch.cuda.Event(True)
            start.record()
            m(*inputs)
            end.record()
            end.synchronize()
            times.append(start.elapsed_time(end))
    print(f"ComfyUI forward: median {statistics.median(times):.1f} ms; min {min(times):.1f}; max {max(times):.1f}; "
          f"peak allocated {torch.cuda.max_memory_allocated() / 2**30:.3f} GiB")
np.savez(a.out, x=x.numpy(), context=ctx.numpy(), t=t.numpy(), out=out.float().cpu().numpy(), **debug)
