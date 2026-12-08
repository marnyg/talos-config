#!/usr/bin/env python3
"""ComfyUI end-to-end MiniMax H3 Image reference for the MAX pipeline, text
to image or an edit (ComfyUI venv; talos-config-e6rx.20).

The stock graph through ComfyUI's Python API: CLIPLoader type minimax ->
MiniMaxH3ImageConditioning (with --image: the picture as image_1, and the
VAE) -> [MiniMaxH3SigmaShift] -> KSampler euler/simple cfg 1 -> VAEDecode.
Every intermediate the MAX side needs or is compared against:

  cond      [1, seq, 5120]        text conditioning (before condition_proj)
  tags      [seq]                 AdaLN modality per text row (vision block: 0)
  noise     [1, 24, 1, H/16, W/16]
  sigmas    [steps + 1]
  x, denoised [steps, ...]        sampler state per step
  samples   [1, 24, 1, H/16, W/16] final latent
  image_f, image                  the decoded picture (also written as PNG)

With --image:

  ref_image    [h, w, 3]  the picture as the VAE got it (short edge in 1024..2048)
  vision_image [h, w, 3]  as Qwen3-VL got it (short edge 1024)
  ref_latent   [1, 24, 1, h/16, w/16]  the reference latent, as the DiT's payload holds it
  ref_rows     [n, 96]    its rows as the DiT embeds them: 0.999 latent + 0.001 seeded noise
  ids          the token ids, -1 where the image's rows go
  vision_patches, vision_grid, vision_merged, vision_deepstack
  embeds, position_ids            the language model's input rows and MRoPE ids
  layers       [50, seq, 5120] with --layers: every language model layer's output

    ~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --image in.png \
        --prompt "Replace the fox in Picture 1 with a grey wolf" --out /tmp/h3-edit.npz
"""
import argparse
import gc
import os
import sys
import time

AI = os.path.expanduser("~/disks/1TB-2024/ai")
ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=f"{AI}/ComfyUI")
ap.add_argument("--unet", default=f"{AI}/models/diffusion_models/minimax_h3_image_pdmd2_nvfp4_gridsr.safetensors",
                help="default: the 2-step pDMD merge the playground runs; the stock model is "
                     "MiniMax-H3-Image-ComfyUI-NVFP4 with --shift 0 --steps 6")
ap.add_argument("--clip", default=f"{AI}/models/text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors")
ap.add_argument("--vae", default=f"{AI}/models/vae/minimax_h3_image_vae_fp16.safetensors")
ap.add_argument("--prompt", default="a red fox sitting in fresh snow at dawn, soft golden light, detailed fur")
ap.add_argument("--image", help="reference picture: an edit of it (<Picture 1> for the model)")
ap.add_argument("--seed", type=int, default=42)
ap.add_argument("--width", type=int, default=0, help="0: the reference's size, or 2048 without one")
ap.add_argument("--height", type=int, default=0)
ap.add_argument("--steps", type=int, default=2)
ap.add_argument("--shift", type=float, default=12.0, help="MiniMaxH3SigmaShift; 0: the checkpoint's own PDD grid")
ap.add_argument("--layers", action="store_true", help="also save every language model layer's output")
ap.add_argument("--cond-only", action="store_true", help="only the conditioning (no DiT, no decode)")
ap.add_argument("--no-tf32", action="store_true", help="cuDNN and matmul without TF32")
ap.add_argument("--attn-bf16", action="store_true",
                help="the DiT with ComfyUI's default attention instead of the checkpoint's comfy_kitchen_int8: "
                     "how far ComfyUI is from itself")
ap.add_argument("--reserve-vram", default="7", help="GiB ComfyUI keeps free of weights: the 15.7 GB encoder is "
                "loaded in part, and a picture's ~1000 rows need more room than the 4 a text prompt gets by with")
ap.add_argument("--out", required=True)
a = ap.parse_args()
sys.argv = sys.argv[:1] + ["--reserve-vram", a.reserve_vram]  # not --lowvram: that puts the encoder on the CPU
sys.path.insert(0, a.comfy)
if not os.path.exists("/sbin/ldconfig") and os.path.exists("/run/opengl-driver/lib/libcuda.so.1"):
    os.environ.setdefault("TRITON_LIBCUDA_PATH", "/run/opengl-driver/lib")

import comfy.options  # noqa: E402

comfy.options.enable_args_parsing()  # without it ComfyUI ignores sys.argv (main.py does this)

import numpy as np  # noqa: E402
import torch  # noqa: E402
from PIL import Image  # noqa: E402

import comfy.model_management as mm  # noqa: E402
import comfy.sample  # noqa: E402
import comfy.samplers  # noqa: E402
import comfy.sd  # noqa: E402
import comfy.utils  # noqa: E402
import comfy_extras.nodes_minimax_h3 as nodes_h3  # noqa: E402

import logging  # noqa: E402

logging.basicConfig(level=logging.INFO, force=True)  # ComfyUI says how much of a model it loaded
torch.set_grad_enabled(False)
if a.no_tf32:
    torch.backends.cudnn.allow_tf32 = torch.backends.cuda.matmul.allow_tf32 = False

out = {"seed": np.array(a.seed), "prompt": np.array(a.prompt)}
t0 = time.monotonic()
clip = comfy.sd.load_clip([a.clip], clip_type=comfy.sd.CLIPType.MINIMAX)
vae = comfy.sd.VAE(sd=comfy.utils.load_torch_file(a.vae))
lm = clip.cond_stage_model.qwen3vl_32b.transformer
images = None
if a.image:
    visual_forward, lm_forward = lm.visual.forward, lm.model.forward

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

    lm.visual.forward, lm.model.forward = record_visual, record_lm
    ref = torch.from_numpy(np.asarray(Image.open(a.image).convert("RGB"), dtype=np.float32) / 255.0)[None]
    images = {"image_1": ref}
    # what the node hands the two consumers, for the MAX side to start from the same pixels
    size = (ref.shape[2], ref.shape[1])
    out["vision_image"] = nodes_h3._resize_to(ref, nodes_h3._size_short_edge(
        *size, nodes_h3.IMAGE_REF_SHORT_EDGE, nodes_h3.IMAGE_REF_SHORT_EDGE))[0].numpy()
    out["ref_image"] = nodes_h3._resize_to(ref, nodes_h3._size_short_edge(
        *size, nodes_h3.IMAGE_REF_SHORT_EDGE, nodes_h3.IMAGE_REF_VAE_MAX_SHORT_EDGE))[0].numpy()
    tokens = clip.tokenize(a.prompt, images=[torch.from_numpy(out["vision_image"])[None]], picture_label="Picture %d: ")
    out["ids"] = np.array([t[0] if isinstance(t[0], int) else -1 for t in tokens["qwen3vl_32b"][0]], dtype=np.int64)
layers = []
if a.layers:
    for layer in lm.model.layers:
        layer.register_forward_hook(lambda m, i, o: layers.append(o[0].detach().float().cpu().numpy()))
positive, latent = nodes_h3.MiniMaxH3ImageConditioning.execute(
    clip, a.prompt, a.width, a.height, vae=vae, images=images).args
latent = latent["samples"]
a.height, a.width = latent.shape[-2] * 16, latent.shape[-1] * 16
cond, extra = positive[0]
out["cond"] = cond.float().cpu().numpy()
tags = extra.get("minimax_token_tags")
out["tags"] = (np.asarray(tags.cpu(), dtype=np.int64).reshape(-1) if tags is not None
               else np.ones(cond.shape[1], np.int64))
if layers:
    out["layers"] = np.concatenate(layers)
if a.image:
    out["ref_latent"] = extra["minimax_refs"][0]["latent"].float().cpu().numpy()
print(f"conditioning: {time.monotonic() - t0:.1f}s cond {tuple(cond.shape)}, "
      f"tags {dict(zip(*np.unique(out['tags'], return_counts=True)))}, extra {sorted(extra)}, "
      f"output {a.width}x{a.height}", flush=True)
lm.visual.forward = lm.model.forward = None
del clip, lm, vae
mm.unload_all_models()
gc.collect()
mm.soft_empty_cache(True)
if a.cond_only:
    np.savez(a.out, **out)
    sys.exit(0)

model = comfy.sd.load_diffusion_model(a.unet)
if a.shift:
    model = nodes_h3.MiniMaxH3SigmaShift.execute(model, a.shift, 3.0).args[0]
dit = model.model.diffusion_model
if a.attn_bf16:
    import comfy.ldm.minimax.model as hm

    _attention = hm.optimized_attention
    hm.optimized_attention = lambda *args, preferred_attention=None, **kw: _attention(*args, **kw)
cond_video_rows = dit._cond_video_rows


def record_rows(payload, device):
    rows = cond_video_rows(payload, device)
    if rows is not None and "ref_rows" not in out:
        out["ref_rows"] = rows.float().cpu().numpy()
    return rows


dit._cond_video_rows = record_rows
noise = comfy.sample.prepare_noise(latent, a.seed)
xs, dens = [], []


def callback(step, x0, x, total):
    xs.append(x.float().cpu().numpy())
    dens.append(x0.float().cpu().numpy())


t0 = time.monotonic()
samples = comfy.sample.sample(model, noise, a.steps, 1.0, "euler", "simple", positive, positive, latent,
                              denoise=1.0, seed=a.seed, callback=callback, disable_pbar=True)
print(f"sample: {time.monotonic() - t0:.1f}s latent {tuple(samples.shape)}", flush=True)
t0 = time.monotonic()
samples = comfy.sample.sample(model, noise, a.steps, 1.0, "euler", "simple", positive, positive, latent,
                              denoise=1.0, seed=a.seed, disable_pbar=True)
print(f"sample again (warm): {time.monotonic() - t0:.2f}s", flush=True)
out["sigmas"] = comfy.samplers.calculate_sigmas(model.get_model_object("model_sampling"), "simple", a.steps).float().numpy()
out["noise"] = noise.float().numpy()
out["x"] = np.stack(xs)
out["denoised"] = np.stack(dens)
out["samples"] = samples.float().cpu().numpy()
del model, dit
mm.unload_all_models()
gc.collect()
mm.soft_empty_cache(True)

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
