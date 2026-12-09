#!/usr/bin/env python3
"""ComfyUI end-to-end Krea 2 reference for the MAX pipeline (ComfyUI venv).

Runs the bench.py krea2_turbo graph (CLIPLoader type krea2 -> CLIPTextEncode
-> KSampler euler/simple cfg 1 -> VAEDecode) through ComfyUI's Python API
and saves every intermediate the MAX side needs or is compared against:

  cond      [1, seq, 12*2560]  text conditioning (DiT context)
  noise     [1, 16, H/8, W/8]  initial noise (torch CPU RNG, seed)
  sigmas    [steps + 1]        the simple-scheduler sigmas
  x, denoised [steps, 1, 16, H/8, W/8]  sampler state per step
  samples   [1, 16, H/8, W/8]  final latent in VAE space (the sampler
                               already applied Wan21.process_out)
  image     [H, W, 3] uint8    decoded image (also written as PNG)

With --image (a style reference, talos-config-e6rx.21; ComfyUI's template
image_krea2_turbo_int8_image_style_reference: the krea2_style_reference LoRA
-> TextEncodeQwenImageEditPlus with the picture -> FluxKontextMultiReference
LatentMethod index_timestep_zero -> ModelSamplingFlux 1.15 / 0.5):

  vl_image    [h, w, 3]   the picture as the text encoder gets it (384² of area)
  ref_image   [h, w, 3]   as the VAE gets it (1024² of area, sides multiples of 8)
  ref_latent  [1, 16, h/8, w/8]  its latent as the DiT gets it (model space)
  tokens      the token ids, -1 where the picture's rows go; template_end
  vision_patches, vision_grid, vision_merged, vision_deepstack
  embeds, position_ids    the language model's input rows and MRoPE ids

    ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --out /tmp/krea2-e2e.npz
    ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --image style.png --lora krea2_style_reference \
        --prompt "a white yeti with horns reading a book" --out /tmp/krea2-style.npz
"""
import argparse
import os
import sys
import time

AI = os.path.expanduser("~/disks/1TB-2024/ai")
ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=f"{AI}/ComfyUI")
ap.add_argument("--unet", default=f"{AI}/models/diffusion_models/krea2_turbo_nvfp4.safetensors")
ap.add_argument("--clip", default=f"{AI}/models/text_encoders/qwen3vl_4b_fp8_scaled.safetensors")
ap.add_argument("--vae", default=f"{AI}/models/vae/qwen_image_vae.safetensors")
ap.add_argument("--prompt", default="a red fox sitting in fresh snow at dawn, soft golden light, detailed fur")
ap.add_argument("--seed", type=int, default=42)
ap.add_argument("--width", type=int, default=1024)
ap.add_argument("--height", type=int, default=1024)
ap.add_argument("--steps", type=int, default=8)
ap.add_argument("--lora", action="append", default=[], metavar="NAME[:STRENGTH]",
                help="LoraLoaderModelOnly, name under models/loras (repeatable)")
ap.add_argument("--lora-mode", choices=("merge", "bypass"), default="merge",
                help="merge: LoraLoaderModelOnly, which requantizes the NVFP4 weights it touches (rounding noise of "
                     "its own). bypass: LoraLoaderBypassModelOnly, the adapter beside the weights, which is what "
                     "the MAX side path computes")
ap.add_argument("--image", help="style reference picture (use with --lora krea2_style_reference)")
ap.add_argument("--no-tf32", action="store_true", help="cuDNN and matmul without TF32")
ap.add_argument("--cond-only", action="store_true", help="only encode the prompt (no DiT, no VAE)")
ap.add_argument("--out", required=True)
a = ap.parse_args()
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
import comfy.sd  # noqa: E402
import comfy.utils  # noqa: E402

torch.set_grad_enabled(False)
if a.no_tf32:
    torch.backends.cudnn.allow_tf32 = torch.backends.cuda.matmul.allow_tf32 = False

out = {"seed": np.array(a.seed), "prompt": np.array(a.prompt)}

t0 = time.monotonic()
clip = comfy.sd.load_clip(ckpt_paths=[a.clip], clip_type=comfy.sd.CLIPType.KREA2)
if a.image:
    import node_helpers
    from comfy_extras.nodes_qwen import TextEncodeQwenImageEditPlus

    lm = clip.cond_stage_model.qwen3vl_4b.transformer
    visual_forward, lm_forward, tokenize = lm.visual.forward, lm.model.forward, clip.tokenize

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

    def record_tokens(text, images=(), **kw):
        tokens = tokenize(text, images=images, **kw)
        out["tokens"] = np.array([t[0] if isinstance(t[0], int) else -1 for t in tokens["qwen3vl_4b"][0]],
                                 dtype=np.int64)
        out["vl_image"] = images[0][0].float().cpu().numpy()
        return tokens

    lm.visual.forward, lm.model.forward, clip.tokenize = record_visual, record_lm, record_tokens
    ref = torch.from_numpy(np.asarray(Image.open(a.image).convert("RGB"), dtype=np.float32) / 255.0)[None]
    ref_vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(a.vae))
    encode = ref_vae.encode

    def record_encode(pixels, *args, **kw):
        out["ref_image"] = pixels[0].float().cpu().numpy()
        return encode(pixels, *args, **kw)

    ref_vae.encode = record_encode
    positive = TextEncodeQwenImageEditPlus.execute(clip, a.prompt, vae=ref_vae, image1=ref).args[0]
    # FluxKontextMultiReferenceLatentMethod
    positive = node_helpers.conditioning_set_values(positive, {"reference_latents_method": "index_timestep_zero"})
    out["ref_latent_vae"] = positive[0][1]["reference_latents"][0].float().cpu().numpy()
    lm.visual.forward = lm.model.forward = clip.tokenize = None
    del ref_vae, lm
else:
    tokens = clip.tokenize(a.prompt)
    positive = clip.encode_from_tokens_scheduled(tokens)
    out["tokens"] = np.array([t for t, _ in tokens["qwen3vl_4b"][0]], dtype=np.int64)
cond = positive[0][0]
out["cond"] = cond.float().cpu().numpy()
print(f"text encode: {time.monotonic() - t0:.1f}s cond {tuple(cond.shape)} extra {list(positive[0][1])}")
del clip
if a.cond_only:
    np.savez(a.out, **out)
    sys.exit(0)

negative = [[torch.zeros_like(cond), {k: v for k, v in positive[0][1].items()}]]  # ConditioningZeroOut
if "pooled_output" in negative[0][1] and negative[0][1]["pooled_output"] is not None:
    negative[0][1]["pooled_output"] = torch.zeros_like(negative[0][1]["pooled_output"])

model = comfy.sd.load_diffusion_model(a.unet)
for spec in a.lora:  # LoraLoaderModelOnly
    name, _, strength = spec.partition(":")
    lora_sd = comfy.utils.load_torch_file(f"{AI}/models/loras/{name.removesuffix('.safetensors')}.safetensors")
    load = comfy.sd.load_bypass_lora_for_models if a.lora_mode == "bypass" else comfy.sd.load_lora_for_models
    model, _ = load(model, None, lora_sd, float(strength or 1.0), 0)
out["lora"] = np.array(",".join(a.lora))
out["lora_mode"] = np.array(a.lora_mode)
if a.image:
    from comfy_extras.nodes_model_advanced import ModelSamplingFlux

    model = ModelSamplingFlux().patch(model, 1.15, 0.5, a.width, a.height)[0]
    dit = model.model.diffusion_model
    dit_forward = dit._forward

    def record_refs(x, timesteps, context, attention_mask=None, ref_latents=None, transformer_options={}, **kw):
        if "ref_latent" not in out:
            out["ref_latent"] = ref_latents[0].float().cpu().numpy().reshape(1, 16, *ref_latents[0].shape[-2:])
            out["ref_method"] = np.array(str(kw.get("ref_latents_method")))
        return dit_forward(x, timesteps, context, attention_mask, ref_latents, transformer_options, **kw)

    dit._forward = record_refs
latent = torch.zeros([1, 4, a.height // 8, a.width // 8])  # EmptyLatentImage
latent = comfy.sample.fix_empty_latent_channels(model, latent)
noise = comfy.sample.prepare_noise(latent, a.seed)
xs, dens = [], []


def callback(step, x0, x, total):
    xs.append(x.float().cpu().numpy())
    dens.append(x0.float().cpu().numpy())


t0 = time.monotonic()
samples = comfy.sample.sample(model, noise, a.steps, 1.0, "euler", "simple", positive, negative, latent,
                              denoise=1.0, seed=a.seed, callback=callback, disable_pbar=True)
print(f"sample: {time.monotonic() - t0:.1f}s latent {tuple(samples.shape)}")
ms = model.get_model_object("model_sampling")
import comfy.samplers  # noqa: E402
out["sigmas"] = comfy.samplers.calculate_sigmas(ms, "simple", a.steps).float().numpy()
out["noise"] = noise.float().numpy().squeeze(2)
out["x"] = np.stack(xs).squeeze(3)
out["denoised"] = np.stack(dens).squeeze(3)
out["samples"] = samples.float().cpu().numpy().squeeze(2)
del model

vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(a.vae))
t0 = time.monotonic()
image = vae.decode(samples)  # [1, (1,) H, W, 3] in [0, 1]
image = image.reshape(-1, *image.shape[-3:])[0].float().cpu().numpy()
print(f"vae decode: {time.monotonic() - t0:.1f}s image {image.shape}")
out["image_f"] = image
out["image"] = (image * 255.0).round().clip(0, 255).astype(np.uint8)
np.savez(a.out, **out)
Image.fromarray(out["image"]).save(os.path.splitext(a.out)[0] + ".png")
print("wrote", a.out)
