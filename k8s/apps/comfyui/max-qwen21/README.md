# Qwen-Image 2.1 (ChatR Labs Omni + 4-step Turbo) on MAX/Mojo

Task `talos-config-e6rx.13`, 2026-12-01. The [max-krea2](../max-krea2/README.md)
setup for
[chatrlabs/Qwen-Image-2.1-Uncensored-Omni-Quantized](https://huggingface.co/chatrlabs/Qwen-Image-2.1-Uncensored-Omni-Quantized):
their rank-128 Omni adapter merged into Qwen-Image 2.1 (step 90000), with
the **4-step Turbo LoRA** at strength 1, 4 steps, CFG 1. Prompt to PNG
entirely on MAX: text encoder, DiT, sampler, VAE, and a playground.

| Piece | File | Against ComfyUI v0.45.5 |
|---|---|---|
| DiT, 32 blocks, NVFP4 W4A4 / FP8 W8A16 | `qwen21.py` | cosine 0.9965 (NVFP4, 1024², one forward) |
| Turbo LoRA (any LoRAs) beside the weights | `qwen21.install_lora`, `lora.py` | 2 blocks: 0.999908 with the LoRA |
| Qwen3-VL-8B text encoder, W4A8 | `text_encoder.py` | tokens identical, cosine 0.998 |
| Qwen-Image 2.1 VAE decoder (64 ch, 16x, RGBA) | `pipeline.py` | PSNR 63 dB on ComfyUI's latent |
| sampler: flux shift by size, `simple`, Euler | `pipeline.py` | sigmas identical |
| prompt to PNG | `generate.py` | final latent cosine 0.991, same picture |
| playground with a queue | `qwen21_worker.py` under `../max-common/playground.py` | |

Models (tier 2 in `../models.txt`, `fetch_models.py 2`): the Omni
`NVFP4-comfy` (4.2 GB) and `FP8-comfy` (7.1 GB) DiTs, the Turbo LoRA
(0.7 GB), and the stock Qwen-Image 2.1 VAE and `qwen3vl_8b_w4a8` encoder
from `Comfy-Org/Qwen-Image-2.1`. Same venv as max-krea2
(`../max-krea2/setup.sh`), MAX 26.7; Mojo kernels are max-krea2's and
max-h3's, loaded from there (`qwen21.KERNELS`).

## Use

```sh
(cd ../max-common && ./run.sh playground.py)    # http://127.0.0.1:8190, local only; QWEN21_DIT=fp8 for the FP8 DiT
./run.sh generate.py --prompt "a red fox in fresh snow at dawn" --seed 1 --out /tmp/fox.png
```

`generate.py` defaults to the model card's Turbo settings (NVFP4 DiT, Turbo
LoRA at 1, 4 steps, 1024²); `--quant fp8`, `--lora NAME[:S]` (repeatable,
`none` drops the Turbo LoRA), `--width/--height` in multiples of 16. Seeds
use NumPy's RNG, so a seed does not reproduce ComfyUI's image; `--ref`
reuses a ComfyUI dump's noise and prompt.

The playground is `../max-common/playground.py`
([README](../max-common/README.md)): one page for this model, Krea 2 and
H3 Image. This model runs there in `qwen21_worker.py`, a GPU process that
keeps a DiT, the VAE and, up to 1024², the text encoder resident;
encodings are cached. The DiT is the Turbo-merged checkpoint without a
LoRA side path for jobs that select the Turbo LoRA alone at strength 1,
else the plain one with a rank-128 LoRA budget (the Turbo LoRA and as much
again, exact); see "Turbo LoRA merged" below. Each is its own process.
Images and settings go to `~/disks/1TB-2024/ai/output/playground`.
Measured on the RTX 5070 Ti beside the desktop, NVFP4, 4 steps:

| | sampling | VAE | new prompt |
|---|---:|---:|---:|
| 1024² | 1.55 s (1.28 s on the merged checkpoint, below) | 0.96 s (tiled, so the encoder stays) | 0.02 s |
| 1536² | 4.6 s | 2.2 s | +8 s (encoder evicted, reloaded for the next one) |

A process starts in ~20 s with MAX's compile cache and the page cache
warm, and its first job loads the text encoder (8 s) and, on the side
path, packs the LoRAs (4-14 s); the first-ever compile of the rank-128 DiT
graph takes ~4.5 min, the encoder and VAE ~1 min each.

## The DiT (`qwen21.py`)

A port of `comfy/ldm/qwen_image21/model.py`, text-to-image only (no
reference latents, ControlNet or batching). One stream of `[text | image]`
rows through 32 blocks that share a single modulation; text rows are a
causal prefix modulated at t = 0, image rows see everything. ComfyUI caches
the prefix's K/V across steps; here every step runs the whole sequence in one
graph (a second graph would hold a second copy of the weights), and the
text rows get their own causal flash attention, the image rows a full one.
Each projection's kind is read from the checkpoint:

- **NVFP4** (192 block projections; the rest of the file is BF16): W4A4 on
  MAX's native block-scaled matmul behind max-h3's Comfy-exact activation
  quantizer (`h3_nvfp4_scale`/`h3_nvfp4_quant`, dynamic per-tensor scale),
  bound as stored apart from the nibble order (`../max-common/nvfp4.py`).
  `--w4a16` (parity) dequantizes per forward instead (max-krea2's kernel).
- **FP8** (all 229 linears): max-krea2's per-forward dequant + cuBLAS,
  i.e. W8A16. ComfyUI runs these W8A8 (FP8 activations).

RoPE is max-krea2's kernel (same adjacent-pair layout, axes 16/56/56,
theta 10000, image positions centred). The timestep is rounded through
bf16 as ComfyUI does (`model_timestep`).

Parity (`ref_dump.py` in the ComfyUI venv writes the reference, `parity.py`
compares; seeded inputs, t = 0.7), cosine / rel-L2:

| | MAX | ComfyUI |
|---|---:|---:|
| NVFP4, 2 blocks, vs ComfyUI W4A4 | 0.993675 / 0.112 | (W4A4 vs its own W4A16: 0.9929 / 0.120) |
| NVFP4 `--w4a16`, 2 blocks, vs ComfyUI W4A16 | 0.999909 / 0.015 | |
| the same with the Turbo LoRA (exact hooks in ComfyUI) | 0.999908 / 0.015 | |
| NVFP4, 32 blocks, 1024² + 128 text tokens | 0.996457 / 0.084 | |
| FP8, 2 blocks, vs ComfyUI's default W8A8 | 0.998028 / 0.064 | |
| FP8, 2 blocks, vs ComfyUI with BF16 activations | 0.999922 / 0.013 | |

Two W4A4 runs differ by about as much as W4A4 differs from W4A16 (4-bit
activation rounding is the format's noise floor, as for H3).

Speed, one forward at 1024² (4096 image + 128 text tokens), warm:

| | MAX | ComfyUI (`ref_dump.py --benchmark`) |
|---|---:|---:|
| NVFP4 | 0.32 s | 0.294 s |
| NVFP4 + Turbo LoRA (rank 64 side path) | 0.40 s | |
| FP8 (cosine 0.9973 / 0.074 vs ComfyUI W8A8) | 0.87 s | 0.363 s |

FP8 is 2.4x slower than ComfyUI: per-forward dequantization + BF16 cuBLAS
moves a full BF16 copy of every weight each step, while ComfyUI runs FP8
tensor-core GEMMs; MAX 26.7's own dynamic-FP8 matmul was slower still on
Krea (max-krea2 README). NVFP4 is the default for that reason.

The LoRA side path costs 25% here (Krea: 5%): 224 targets with 4096-wide
inputs, BF16 graph matmuls, and the `gate_up` deltas concatenated. For the
default configuration the Turbo LoRA is merged instead (next section).

### Turbo LoRA merged (`talos-config-wt50`, 2026-12-05)

```sh
M=~/disks/1TB-2024/ai/models
~/disks/1TB-2024/ai/venv/bin/python ../max-h3/merge_lora.py \
    --base $M/diffusion_models/qwen-image-2.1-step90000-NVFP4-comfy.safetensors \
    --lora $M/loras/chatrlabs-omni-turbo-4step-fp32.safetensors \
    --out $M/diffusion_models/qwen-image-2.1-step90000-NVFP4-comfy-turbo4-gridsr.safetensors   # 27 s
./run.sh generate.py --ckpt $M/diffusion_models/qwen-image-2.1-step90000-NVFP4-comfy-turbo4-gridsr.safetensors \
    --lora none --prompt "a red fox in fresh snow at dawn" --out /tmp/fox.png
```

max-h3's grid-sr merge (the checkpoint's calibrated scales kept, a code
moved to its neighbour with probability delta/step), which reads this
LoRA's names and writes `gate_layer` and `proj` into the two row halves of
`gate_up`. The playground runs a job on the merged checkpoint, without the
side path, when its selection is exactly the Turbo LoRA at strength 1 (the
page's default), and on the plain checkpoint with the side path for
anything else. Each is its own GPU process (a switch is ~30 s with the
page cache warm), and the queue runs the jobs the resident one can take
first. `QWEN21_WEB_MERGED=0` turns the merged one off.

| 1024², 4 steps | side path | merged |
|---|---:|---:|
| a step | 0.40 s | 0.32 s |
| sampling | 1.60 s | 1.28 s |
| playground job (sampling + tiled VAE + PNG) | 3.2 s | 2.4 s |
| final latent vs ComfyUI's exact LoRA (fox, seed 42), cosine | 0.9906 | 0.9865 |
| image vs the same, PSNR | 25.7 dB | 24.1 dB |

The merged model is not the side-path model with noise on top; it draws a
slightly different picture. Over 6 prompts x 2 seeds the two final latents
agree at cosine 0.949 on average (0.81 to 0.985; two seeds of one prompt:
0.74), images at 18.3 dB. Side by side the composition is the same and
neither is the sharper or cleaner one, lettering included (looked at, not
measured).

## LoRAs (`lora.py`)

max-krea2's side path: `y = W x + B (A x)`, every A/B packed into two flat
BF16 graph inputs under a rank budget, so switching LoRAs or strengths is an
upload, not a recompile; within the budget they stack exactly, above it each
layer gets the best rank-R approximation of the summed delta
(max-krea2's `lora.Packer`, reused). The NVFP4 weights are never touched.
A Qwen-Image 2.1 LoRA addresses `img_mlp.gate_layer` and `img_mlp.proj`, the
two halves of the fused `gate_up` in the Comfy files: that wrapper carries
both and concatenates their deltas. Diffusers/PEFT, ComfyUI and kohya names.

**ComfyUI v0.45.5 drops part of this LoRA in bypass mode.**
`LoraLoaderBypassModelOnly` (what the model card's own Turbo workflow uses)
logs `NOT LOADED` for all 64 `gate_layer`/`proj` adapters on the fused
`gate_up` and applies only the other 160 of 224; `LoraLoaderModelOnly`
(merge) maps the halves but requantizes NVFP4 weights. With the full LoRA
(exact forward hooks, `ref_pipeline.py --lora-mode exact`, the default) the
4-step image is a different, cleaner picture than bypass mode's for the same
seed; MAX matches the exact one. Benchmarks against ComfyUI's bypass path
compare a partly applied LoRA.

## Text encoder (`text_encoder.py`)

`qwen3vl_8b_w4a8` (ComfyUI `asym_w4a8_int8`: 4-bit codebook weights with
grouped FP8 scales, activations rotated by a 256-wide Hadamard and quantized
to INT8 per token), run by max-h3's `h3_convrot_quant` + `h3_w4a8_linear`
kernels inside MAX's encoder-only Qwen3, 36 layers, last hidden state
without the final norm, system turn cut off. The INT8 embedding table
(stored Hadamard-rotated, `int8_tensorwise` + ConvRot) stays on the host;
a prompt's rows are dequantized and rotated back there. 3.7 GiB on the GPU,
22 ms per prompt warm, ready in ~9 s. Text-only Qwen3-VL MRoPE is plain RoPE
(theta 5e6). No `(text:1.2)` weight syntax. With an image: [Edits](#edits-a-reference-image-e6rx19).

## VAE (`pipeline.VAEDecoder`)

ComfyUI runs the Qwen-Image 2.1 VAE as its Wan 2.2 class with temporal
kernel 1 and no patchify: for one image a 2D network (dims 1152, 1152,
1152, 576, 288, 144). Built from MAX's Qwen-Image VAE blocks plus the
Wan 2.2 "DupUp" shortcut around each upsampling stage (a weightless channel
to space shuffle, `dup_up`), as four graphs. 63 dB against ComfyUI on its
latent, 0.45 s at 1024². The last stages hold 288 channels at full
resolution, so above 1024² (the playground: above 768²) it decodes in
overlapping 768 px tiles feathered over 128 px (56 dB against untiled at
1024²; no visible seams at 1536²). Untiled at 1024² is 0.44 s against
0.98 s, but it asks for a 3.8 GB arena and evicts the text encoder even
beside the merged DiT (2.3 GB to be had after a synchronize).

`pipeline.VAEEncoder` is the other direction, for reference images:
[max-common](../max-common/README.md#vae-encoders-e6rx17).

## Edits: a reference image (`e6rx.19`)

```sh
./run.sh generate.py --image in.png --prompt "replace the fox with a grey wolf wearing a red scarf" --out /tmp/edit.png
```

ComfyUI's `TextEncodeQwenImage21` with one image, on MAX end to end. The
image is resized to about 1024² at its own shape (sides multiples of 32,
`pipeline.reference_image`) and goes two ways:

- **text encoder** (`text_encoder.encode_edit`): the prompt gets
  `<image1><|vision_start|><|image_pad|><|vision_end|>` in front, the pad
  token becomes the vision tower's rows
  ([max-common](../max-common/README.md#vision-tower-e6rx16)), positions run
  over Qwen3-VL's three MRoPE axes, DeepStack's rows are added after the
  first three layers. RoPE cos/sin and DeepStack are graph inputs, so text
  only prompts use the same graph (plain positions, zeros). The image's rows
  are cut from the conditioning; where they were is the slot.
- **DiT** (`Qwen21DiT(refs=1)`, a graph of its own): the image's VAE latent
  at the slot, rows text | reference | text | image. The reference is prefix
  like the text (t = 0), sees everything up to its own end, and the text
  behind it sees it. Flash attention's causal mask has no offset, so those
  few text rows are a matrix attention with a bias from the host
  (`masked_attention`, `prefix_bias`); the reference and the image rows are
  flash attention with fewer queries than keys.

Against ComfyUI v0.45.5 (832x1248 from a 1024x1536 image, NVFP4 DiT, Turbo
LoRA, 4 steps, `ref_pipeline.py --image`, then `generate.py --ref X --image ref`):

| | |
|---|---|
| reference latent | cosine 0.99985 |
| conditioning, image slot | cosine 0.9984 (text only: 0.9987), slot equal |
| final latent / image | cosine 0.9985 / PSNR 32.0 dB: the same picture |
| DiT alone, on ComfyUI's conditioning and latent (`--ref-latent`) | cosine 0.9985 / 32.3 dB |
| text encoder with the image | 1.7 s (the tower 1.5 s) |
| a step | 0.91 s (text to image at 1024²: 0.39 s) |
| 4 steps | 3.7 s; ComfyUI 4.5 s warm with its prefix cache |

The prefix does not depend on the step, and ComfyUI computes its keys and
values once a run. Here every step runs the whole sequence (one graph, one
copy of the weights), which is the 2.3x a step. One reference image, not
ComfyUI's sixteen. First compile of the edit graph: 4.7 min.

The conditioning and final rows are re-measured 2026-12-08, with the vision
tower's matmuls in float32 proper
([max-common](../max-common/README.md#vision-tower-e6rx16)): its rows went
from 2.1% to 0.01% off ComfyUI's float32, and the edit from 0.9983 /
31.6 dB to the numbers above. The rest of the table is from before.

## Reproduce

```sh
PY=~/disks/1TB-2024/ai/venv/bin/python   # ComfyUI's venv
$PY ref_dump.py --layers 2 --out /tmp/q21-ref-2.npz && ./run.sh parity.py --layers 2 --ref /tmp/q21-ref-2.npz
$PY ref_dump.py --layers 2 --w4a16 --lora ~/disks/1TB-2024/ai/models/loras/chatrlabs-omni-turbo-4step-fp32.safetensors \
    --out /tmp/q21-ref-2-lora.npz
./run.sh parity.py --layers 2 --w4a16 --ref /tmp/q21-ref-2-lora.npz \
    --lora ~/disks/1TB-2024/ai/models/loras/chatrlabs-omni-turbo-4step-fp32.safetensors
$PY ref_dump.py --layers 32 --latent 64 --txt 128 --benchmark 5 --out /tmp/q21-ref-32.npz
./run.sh parity.py --layers 32 --ref /tmp/q21-ref-32.npz --runs 5
$PY ref_pipeline.py --out /tmp/q21-e2e.npz              # 1024², 4 steps, exact Turbo LoRA, seed 42
./run.sh test_text_encoder.py --ref /tmp/q21-e2e.npz
./run.sh generate.py --ref /tmp/q21-e2e.npz --vae-only --out /tmp/q21-vae.png
./run.sh generate.py --ref /tmp/q21-e2e.npz --out /tmp/q21-max.png
```

End to end (fox prompt, seed 42, 1024², 4 steps): sampling 1.68 s on MAX
(0.40 s a step); ComfyUI 1.35 s warm in bypass mode (160 of 224 adapters),
2.6 s with exact Python hooks (not a fair speed comparison). Final latent
cosine 0.991, image PSNR 25.7 dB: the same picture.

## Limits

- No CFG (the Turbo LoRA's point is CFG 1; the bare merge wants 35 steps at
  CFG 5). Edits take one reference image and recompute its rows every step.
- 1536² is the largest size measured; the 8 GB cluster GPUs are untested.
- The `int8_convrot` DiT and text encoder are not ported (the encoder file is
  in the manifest; `text_encoder.py` refuses it).
- Every new prompt length is a new text-row count; the graphs take it as a
  symbolic dimension, so no recompile.
