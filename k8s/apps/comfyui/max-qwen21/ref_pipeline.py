#!/usr/bin/env python3
"""ComfyUI end-to-end Qwen-Image 2.1 Turbo reference for the MAX pipeline
(ComfyUI venv).

Runs the model card's Turbo text-to-image workflow through ComfyUI's Python
API (CLIPLoader type qwen_image -> TextEncodeQwenImage21 -> the Turbo
LoRA beside the weights -> ModelSamplingFlux -> KSampler euler/simple
cfg 1 -> VAEDecode) and saves every intermediate the MAX side needs or is
compared against:

  cond      [1, seq, 4096]      text conditioning (DiT context), tokens
  noise     [1, 64, H/16, W/16] initial noise (torch CPU RNG, seed)
  sigmas    [steps + 1]
  x, denoised [steps, 1, 64, H/16, W/16]  sampler state per step
  samples   [1, 64, H/16, W/16] final latent in VAE space (the sampler
                                already applied QwenImage21.process_out)
  image_f   [H, W, C] float, image [H, W, 3] uint8 (also written as PNG)

With --image (an edit: the image goes to the text encoder's vision tower
and, VAE-encoded, into the DiT's sequence at its slot in the text; the
output takes the reference's size):

  ref_image   [h, w, 3] float     the reference as resized (--resolution)
  ref_latent  [1, 64, h/16, w/16] its latent in model space, as the DiT gets it
  image_slots [1]                 text rows in front of it
  vision_patches, vision_grid, vision_merged, vision_deepstack
                                  the vision tower's input and outputs
  embeds, position_ids            the language model's input rows and MRoPE ids

    ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --out /tmp/q21-e2e.npz
"""
import argparse
import os
import sys
import time

AI = os.path.expanduser("~/disks/1TB-2024/ai")
ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=f"{AI}/ComfyUI")
ap.add_argument("--unet", default=f"{AI}/models/diffusion_models/qwen-image-2.1-step90000-NVFP4-comfy.safetensors")
ap.add_argument("--clip", default=f"{AI}/models/text_encoders/qwen3vl_8b_w4a8.safetensors")
ap.add_argument("--vae", default=f"{AI}/models/vae/qwen_image_2.1_vae_bf16.safetensors")
ap.add_argument("--prompt", default="a red fox sitting in fresh snow at dawn, soft golden light, detailed fur")
ap.add_argument("--seed", type=int, default=42)
ap.add_argument("--width", type=int, default=1024)
ap.add_argument("--height", type=int, default=1024)
ap.add_argument("--steps", type=int, default=4)
ap.add_argument("--lora", action="append", metavar="NAME[:STRENGTH]",
                help="name under models/loras (repeatable; default: the 4-step Turbo LoRA; "
                     "pass --lora none for no LoRA)")
ap.add_argument("--lora-mode", choices=("exact", "bypass", "merge"), default="exact",
                help="exact: forward hooks, y += s * B @ A @ x on all 224 modules. bypass: "
                     "LoraLoaderBypassModelOnly, which in v0.45.5 skips the 64 gate_layer/proj adapters "
                     "of the fused gate_up. merge: LoraLoaderModelOnly, which requantizes NVFP4 weights")
ap.add_argument("--image", help="reference image: an edit (TextEncodeQwenImage21 with the VAE and one image)")
ap.add_argument("--resolution", type=int, default=1024, help="the node's: the reference is resized to about this squared")
ap.add_argument("--cond-only", action="store_true", help="only encode the prompt (no DiT, no VAE)")
ap.add_argument("--no-tf32", action="store_true",
                help="cuDNN and matmul without TF32 (torch lets cuDNN use it by default: the vision tower's patch "
                     "embedding is a Conv3d, and what TF32 rounds there is 2% of the tower's output)")
ap.add_argument("--out", required=True)
a = ap.parse_args()
if a.lora is None:
    a.lora = ["chatrlabs-omni-turbo-4step-fp32"]
a.lora = [x for x in a.lora if x != "none"]
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)
# torch JIT-compiles some ops with triton, which finds libcuda by running
# /sbin/ldconfig; NixOS has neither (../run.sh does the same for the server).
if not os.path.exists("/sbin/ldconfig") and os.path.exists("/run/opengl-driver/lib/libcuda.so.1"):
    os.environ.setdefault("TRITON_LIBCUDA_PATH", "/run/opengl-driver/lib")

import numpy as np  # noqa: E402
import torch  # noqa: E402
from PIL import Image  # noqa: E402

import comfy.sample  # noqa: E402
import comfy.samplers  # noqa: E402
import comfy.sd  # noqa: E402
import comfy.utils  # noqa: E402

torch.set_grad_enabled(False)
if a.no_tf32:
    torch.backends.cudnn.allow_tf32 = torch.backends.cuda.matmul.allow_tf32 = False

out = {"seed": np.array(a.seed), "prompt": np.array(a.prompt)}

t0 = time.monotonic()
clip = comfy.sd.load_clip(ckpt_paths=[a.clip], clip_type=comfy.sd.CLIPType.QWEN_IMAGE)
if a.image:
    from comfy_extras.nodes_qwen import TextEncodeQwenImage21

    lm = clip.cond_stage_model.qwen3vl_8b.transformer
    visual, visual_forward, lm_forward = lm.visual, lm.visual.forward, lm.model.forward

    def record_visual(x, grid, **kw):
        merged, deepstack = visual_forward(x, grid, **kw)
        out.update(vision_patches=x.float().cpu().numpy(), vision_grid=grid.cpu().numpy(),
                   vision_merged=merged.float().cpu().numpy(),
                   vision_deepstack=torch.stack(deepstack).float().cpu().numpy())
        return merged, deepstack

    def record_lm(x, *args, embeds=None, position_ids=None, **kw):
        if embeds is not None and position_ids is not None and "embeds" not in out:
            out.update(embeds=embeds.float().cpu().numpy(), position_ids=position_ids.float().cpu().numpy())
        return lm_forward(x, *args, embeds=embeds, position_ids=position_ids, **kw)

    visual.forward, lm.model.forward = record_visual, record_lm
    ref = torch.from_numpy(np.asarray(Image.open(a.image).convert("RGB"), dtype=np.float32) / 255.0)[None]
    ref_vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(a.vae))
    positive, _, edit_latent = TextEncodeQwenImage21.execute(
        clip, a.prompt, "", vae=ref_vae, resolution=a.resolution, images={"image_1": ref}).result
    a.height, a.width = edit_latent["samples"].shape[-2] * 16, edit_latent["samples"].shape[-1] * 16
    out["image_slots"] = np.array(positive[0][1]["image_slots"])
    # the node's resize, for the MAX side to start from the same pixels
    out["ref_image"] = comfy.utils.common_upscale(ref.movedim(-1, 1), a.width, a.height, "lanczos",
                                                  "disabled").movedim(1, -1)[0].numpy()
    del ref_vae
else:
    tokens = clip.tokenize(a.prompt, images=[], keep_vision=True, prevent_empty_text=True)  # TextEncodeQwenImage21
    positive = clip.encode_from_tokens_scheduled(tokens)
    out["tokens"] = np.array([t[0] for t in tokens["qwen3vl_8b"][0]], dtype=np.int64)
cond = positive[0][0]
out["cond"] = cond.float().cpu().numpy()
print(f"text encode: {time.monotonic() - t0:.1f}s cond {tuple(cond.shape)} extra {list(positive[0][1])}")
del clip
if a.cond_only:
    np.savez(a.out, **out)
    sys.exit(0)

model = comfy.sd.load_diffusion_model(a.unet)
if a.image:
    dit = model.model.diffusion_model
    build_sequence = dit.build_sequence

    def record_sequence(x, context, ref_latents, image_slots):
        if "ref_latent" not in out:
            out["ref_latent"] = ref_latents[0].float().cpu().numpy()
            assert list(image_slots) == out["image_slots"].tolist(), image_slots
        return build_sequence(x, context, ref_latents, image_slots)

    dit.build_sequence = record_sequence


def hook_lora(dit, lora_sd, strength):
    """The adapter beside the weights on every module it names, as diffusers
    applies it. A LoRA addresses gate_layer and proj, the halves of the
    fused gate_up; `out` is reached through comfy.ops.linear_input_act, which
    does not call the module, so the MLP runs unfused."""
    import torch.nn.functional as F

    import comfy.ldm.qwen_image21.model as qm

    def swiglu(self, x):
        gate, up = self.gate_up(x).chunk(2, dim=-1)
        return self.out(F.silu(gate) * up)

    qm.SwiGLUFeedForward.forward = swiglu
    lsd = {k.removeprefix("transformer.").removeprefix("diffusion_model."): v.float().cuda()
           for k, v in lora_sd.items()}

    def delta(x, name):
        return ((x.float() @ lsd[f"{name}.lora_A.weight"].T) @ lsd[f"{name}.lora_B.weight"].T) * strength

    hooked = 0
    for name, module in dit.named_modules():
        names = [name]
        if name.endswith(".img_mlp.gate_up"):
            names = [name[:-len("gate_up")] + half for half in ("gate_layer", "proj")]
        if f"{names[0]}.lora_A.weight" not in lsd:
            continue
        module.register_forward_hook(
            lambda module, args, output, names=names:
            output + torch.cat([delta(args[0], n) for n in names], dim=-1).to(output.dtype))
        hooked += len(names)
    print(f"LoRA hooks: {hooked} of {sum(k.endswith('lora_A.weight') for k in lsd)} adapters")


for spec in a.lora:
    name, _, strength = spec.partition(":")
    lora_sd = comfy.utils.load_torch_file(f"{AI}/models/loras/{name.removesuffix('.safetensors')}.safetensors")
    if a.lora_mode == "exact":
        hook_lora(model.model.diffusion_model, lora_sd, float(strength or 1.0))
    elif a.lora_mode == "bypass":  # LoraLoaderBypassModelOnly
        model, _ = comfy.sd.load_bypass_lora_for_models(model, None, lora_sd, float(strength or 1.0), 0)
    else:  # LoraLoaderModelOnly
        model, _ = comfy.sd.load_lora_for_models(model, None, lora_sd, float(strength or 1.0), 0)
out["lora"] = np.array(",".join(a.lora))
out["lora_mode"] = np.array(a.lora_mode)

from comfy_extras.nodes_model_advanced import ModelSamplingFlux  # noqa: E402

# the workflow's node: max_shift is the 1024x1024 value, so any size lands on the scheduler's mu line
model = ModelSamplingFlux().patch(model, 0.6935483870967742, 0.5, a.width, a.height)[0]
latent = torch.zeros([1, 64, a.height // 16, a.width // 16])  # TextEncodeQwenImage21's latent output
noise = comfy.sample.prepare_noise(latent, a.seed)
xs, dens = [], []


def callback(step, x0, x, total):
    xs.append(x.float().cpu().numpy())
    dens.append(x0.float().cpu().numpy())


t0 = time.monotonic()
samples = comfy.sample.sample(model, noise, a.steps, 1.0, "euler", "simple", positive, positive, latent,
                              denoise=1.0, seed=a.seed, callback=callback, disable_pbar=True)
print(f"sample: {time.monotonic() - t0:.1f}s latent {tuple(samples.shape)}")
t0 = time.monotonic()
samples = comfy.sample.sample(model, noise, a.steps, 1.0, "euler", "simple", positive, positive, latent,
                              denoise=1.0, seed=a.seed, disable_pbar=True)
print(f"sample again (warm): {time.monotonic() - t0:.2f}s")
ms = model.get_model_object("model_sampling")
out["sigmas"] = comfy.samplers.calculate_sigmas(ms, "simple", a.steps).float().numpy()
out["noise"] = noise.float().numpy()
out["x"] = np.stack(xs)
out["denoised"] = np.stack(dens)
out["samples"] = samples.float().cpu().numpy()
del model

vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(a.vae))
t0 = time.monotonic()
image = vae.decode(samples)  # [1, H, W, C] in [0, 1]
image = image.reshape(-1, *image.shape[-3:])[0].float().cpu().numpy()
print(f"vae decode: {time.monotonic() - t0:.1f}s image {image.shape}")
out["image_f"] = image
out["image"] = (image[..., :3] * 255.0).round().clip(0, 255).astype(np.uint8)
np.savez(a.out, **out)
Image.fromarray(out["image"]).save(os.path.splitext(a.out)[0] + ".png")
print("wrote", a.out)
