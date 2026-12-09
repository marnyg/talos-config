# Krea 2 on MAX/Mojo — spike

Spike `talos-config-j1kd`; optimization pass `5zih`; end-to-end pipeline
`02g7`. `generate.py` turns a prompt into a PNG entirely on MAX (see
[Text to image](#text-to-image)). `krea2.py`, the DiT, follows ComfyUI
v0.45.5 and supports its `fp8_scaled` and mixed `nvfp4` Krea checkpoints.
`--quant fp8_scaled` is pure MAX Python graph API; every other mode calls
custom Mojo kernels in `kernels/`.

| `--quant` | Weight-only projections (FP8, or NVFP4 W4A16) | 28 blocks, 1024² |
|---|---|---:|
| `nvfp4` | Mojo dequant per forward + cuBLAS; W4A4 layers MAX-native | **0.82 s** |
| `nvfp4_fused` | packed weights into a Mojo tensor-core GEMM; W4A4 native | 3.21 s |
| `nvfp4_mojo_tc` | the same fused GEMM for every layer (isolation) | |
| `fp8_rt` | Mojo dequant per forward + cuBLAS | does not fit beside a desktop |
| `fp8_mojo_tc` | FP8 weights into a Mojo tensor-core GEMM | 6.41 s |
| `fp8_scaled` | MAX graph dequant, folded into setup | does not fit |

ComfyUI's own DiT forward for the NVFP4 checkpoint at that shape takes
0.92 s on the same card (RTX 5070 Ti, desktop running).

## Text to image

### Playground

`../max-common/playground.py` ([README](../max-common/README.md)): one
page for this model, Qwen-Image 2.1 and H3 Image, with a queue and a
gallery. Krea 2 runs there in `krea2_worker.py`, a GPU process that keeps
the DiT (with the LoRA side path) and the VAE resident; the text encoder is
loaded per new prompt (~6 s) and encodings are cached, so re-rolls take
~7 s at 1024². Sizes up to 1536², any number of LoRAs, one LoKr (below;
merged into a checkpoint it is a model of its own, as fast).
Images and their settings go to `~/disks/1TB-2024/ai/output/playground`.

```sh
./run.sh generate.py --prompt "a red fox in fresh snow at dawn" --seed 1 --out /tmp/fox.png
```

The bench.py `krea2_turbo` graph, 1024², 8 steps: NVFP4 DiT, Qwen3-VL-4B
`fp8_scaled` text encoder, Qwen-Image VAE, all from `~/disks/1TB-2024/ai/models`.

| Stage | MAX | ComfyUI (`ref_pipeline.py`) |
|---|---:|---:|
| text encode (warm / first call) | 0.04 / 0.34 s | 1.8 s incl. load |
| sampling, 8 steps | 6.9 s (0.84 s/step) | 8.3 s |
| VAE decode | 0.22 s | 0.4 s |
| process wall, cold | 29 s | |

The wall time is loading: text encoder 6.4 s, DiT 9.7 s, VAE 3.3 s with
MAX's compile cache warm (the first-ever compile takes minutes). The
encoder (3.5 GiB: FP8 kept in memory, embedding table on the host) and
the DiT fit together only below ~1024²: at 1024² a DiT step needs a
1.22 GiB arena, and with DiT + VAE + encoder resident ~1 GiB short of that
beside a desktop (each graph's first execution also leaves ~1 GiB of
persistent state). So the prompt is encoded and the encoder freed (`del`
returns all of it) before sampling. A resident server keeps DiT + VAE and
reloads the encoder per new prompt (~6 s), caching encodings. The VAE
runs as three graphs because MAX allocates a graph's activation arena
whole (2.2 GiB at 1024² as one graph). Above 1024² it decodes in overlapping 768² tiles,
feathered across a 128 px overlap (51.8 dB against the untiled decode at
1024²): MAX keeps the DiT's activation arena reserved after a run, and
an untiled VAE needs ~1.9 GiB at 1280². With that, sizes up to 1536²
(2.4 MP) run beside the desktop; 1792² only sometimes, 2048² never
(the DiT asks for one 5.4 GB arena).

Pieces, each checked against ComfyUI v0.45.5 on the same prompt and noise:

- `text_encoder.py`: MAX's encoder-only Qwen3 (`qwen3_modulev3`), cut to
  the 35 layers the 12 taps need, projections swapped for
  `RuntimeDequantFP8Linear`. Text-only Qwen3-VL MRoPE is plain RoPE
  (theta 5e6). Tokens identical; conditioning cosine **0.99994**. MAX's
  `RotaryEmbedding` keeps its table on the CPU and `Module.to()` skips it,
  so `DeviceRope` moves it. No `(text:1.2)` weight syntax.
- `pipeline.py`: the `simple` scheduler over `ModelSamplingFlux` (shift
  1.15; sigmas within 6e-8 of ComfyUI's) and Euler on the velocity;
  Wan 2.1 latent mean/std; MAX's own Qwen-Image VAE decoder with
  ComfyUI's key names mapped (PSNR **52 dB** on ComfyUI's latent).
- `pipeline.VAEEncoder`, for reference images:
  [max-common](../max-common/README.md#vae-encoders-e6rx17).
- End to end against ComfyUI: final latent cosine **0.995**, image PSNR
  27.8 dB; the rest is the DiT's documented NVFP4 global-scale difference.
  The image is visibly the same picture.

```sh
~/disks/1TB-2024/ai/venv/bin/python ref_pipeline.py --out /tmp/krea2-e2e.npz
./run.sh test_text_encoder.py --ref /tmp/krea2-e2e.npz
./run.sh generate.py --ref /tmp/krea2-e2e.npz --vae-only --out /tmp/vae.png
./run.sh generate.py --ref /tmp/krea2-e2e.npz --out /tmp/max.png  # prompt + noise from the ref
```

### INT8 attention (`--attn int8`, the playground's default)

`talos-config-wt50`, 2026-12-05. The 28 blocks' attention on max-h3's
INT8 kernel (`../max-h3/kernels/h3_attn.mojo`, SageAttention style: its
README, "INT8 attention") instead of MAX's BF16 flash attention; the text
fusion blocks keep the latter. GQA's keys and values are repeated to 48
heads first, as before.

| 1024², no LoRA | BF16 flash | INT8 |
|---|---:|---:|
| a step, host round trip included (30 steps, twice each, alternating) | 808-814 ms | 755 ms |
| final latent vs ComfyUI (fox, its noise), cosine | 0.99478 | 0.99412 |
| image vs ComfyUI, PSNR | 27.80 dB | 27.85 dB |

7% off a step, and no further from ComfyUI than the BF16 path is. The two
paths' own images differ in detail: over 6 prompts x 2 seeds their final
latents agree at cosine 0.964 on average (0.927 to 0.995; two seeds of one
prompt: 0.74), images at 21.9 dB; side by side neither is the sharper one
(looked at, not measured). `KREA2_WEB_ATTN=bf16` puts the playground back.
Its LoKr model stays on BF16 attention: that graph is a 25 min, 42 GB
compile.

### LoRAs

```sh
./run.sh generate.py --prompt "neon drip style, a red fox in snow" \
    --lora krea2_neondrip:1.0 --lora krea2_softwatercolor:0.8 --out /tmp/x.png
```

Not merged into the weights: `krea2.install_lora` wraps every projection a
Krea 2 LoRA can touch (264 of them) in `y = W x + B (A x)`, with all A/B
packed into two flat BF16 graph inputs (`lora.py`) under a fixed rank
budget (`--lora-rank`, default 64). Switching LoRAs or strengths is an
upload, not a recompile. Any number of LoRAs: within the budget they
stack exactly; above it each layer gets the best rank-R approximation of
the summed delta (`lora.best_rank`, from K x K Gram matrices: 9 ms for the
largest layer). Three rank-32 style LoRAs keep >= 99.8% of the energy. Reads
diffusers/ai-toolkit, ComfyUI and kohya (`lora_down`/`lora_up`/`alpha`)
names; `diff_b` bias deltas are skipped with a warning.

- Cost: ~5% per step at rank 64 (0.876 vs 0.837 s, `generate.py`); first
  compile of the LoRA graph 7.7 min, then cached; A+B ~450 MB on the GPU.
- Exactness: against ComfyUI's 2-block W4A16 model with the LoRA added by
  forward hooks (`ref_dump_nvfp4.py --w4a16 --lora`, i.e. the exact math),
  the LoRA's contribution matches at cosine 0.97 / equal norm at strength
  4, and the residual equals the no-LoRA noise floor (`parity.py --lora`).
- ComfyUI itself is not the reference here: on NVFP4 layers it
  dequantizes, adds and stochastically requantizes. A rank-32 delta is
  ~0.8% of the weight, below one FP4 step, so the per-layer change it
  applies has cosine ~0.04 with the true delta (unbiased on average, so
  the style still shows). End to end the two images agree in style and
  composition, not numerically (latent cosine 0.87).

### LoKr

LyCORIS LoKr files (`lokr_w1`/`lokr_w2`, `dW = kron(w1, w2)`) are not
low-rank: for `krea2_snofs_krea_v1_6` (w1 4x4, w2 up to 4096x1536) the best
rank-64 approximation keeps ~20% of the delta's energy, rank 512 ~60%. So
they get their own exact path in `LoraLinear`: with x viewed as [b1, b2],
`kron(w1, w2) x = vec(w1 X w2^T)`, two batched GEMMs per projection, w1 and
w2 packed into two more flat graph inputs. A graph is compiled per factor
layout (`lora.lokr_shapes`), so every factor-4 Krea 2 LoKr shares one; one
LoKr at a time, any number of LoRAs alongside. ComfyUI's scaling: alpha/dim
only for decomposed factors, else 1.

- Exactness: against a dense `torch.kron` forward hook on ComfyUI's 2-block
  W4A16 model (`ref_dump_nvfp4.py --lora`), the LoKr contribution matches at
  cosine 0.996 with equal norm at strength 3 (0.92 at strength 1, where the
  delta is closer to the noise floor); the residual equals the no-adapter
  floor (`parity.py --lora`).
- Form: w1 first (a broadcast matmul over tokens), then one GEMM against
  w2 kept in [N, K] layout through `krea2_matmul_bt`, so neither a permute
  nor a transposed copy of the runtime w2 is made.
- Cost: LoKr inputs 1.9 GB on the GPU (w2 is 781M values), sampling 10.3 s
  for 8 steps at 1024² against ~7 s (+45%). First compile of the
  28-block LoKr graph ~25 min (mostly one core, ~42 GB RAM), then ~20 s.
- Memory: LoKr DiT 7.6 GB + inputs 1.9 GB leave no room for the text
  encoder (3.5 GB), so the playground encodes a new prompt with the
  adapter inputs released from the GPU meanwhile (their packed host copy is
  re-uploaded), and never keeps the encoder beside the LoKr model. Nor do
  they leave room for the VAE's 1.2 GB arena at 1024²: the inputs leave the
  card for the decode too (2026-12-05; until then such a job ran out of
  memory there). In the playground the LoKr model is its own GPU process,
  which also runs the jobs without a LoKr until the GPU is released
  (10.5 s against 6.6 s for 8 steps at 1024², with the plain model on INT8
  attention).

### LoKr merged into the checkpoint (`talos-config-e6rx.15`, 2026-12-06)

```sh
~/disks/1TB-2024/ai/venv/bin/python merge_lokr.py --lokr krea2_snofs_krea_v1_6   # --strength 1; 157 s
# -> models/diffusion_models/krea2_turbo_nvfp4+krea2_snofs_krea_v1_6@1.safetensors
```

The LoKr-capable model holds 9.1 GB and wants 2.3-2.8 GB more for the first
step at ~1 MP, which the card does not have beside a desktop that holds
2.6 GiB: with 12.00 GiB to MAX every such job ran out of memory, and each
failure is a dead process. A merged checkpoint is the plain model on
another file, and the playground lists it as a model of its own, "Krea 2
+ <LoKr>" (`Krea2Merged` in `../max-common/models.py`, found by the name
`<base>+<lokr>@<strength>.safetensors`): INT8 attention, any LoRAs on the
side path, no LoKr. Going between it and Krea 2 is a model load. The
same LoKr picked on Krea 2 (any strength) still takes the LoKr-capable
model. 7.3 GB a checkpoint, and as much again for its nibble-swapped
copy. `KREA2_WEB_MERGED=0` turns it off.

**The merge.** This LoKr's delta is 9.5% of a weight's norm on average
(0.5% to 38% over the 256 NVFP4 linears, all of which it touches), up to
several quantization steps a value, so max-h3's grid-sr (codes moved on the
stored grid, for a delta far below a step) is the wrong tool: on seven
layers it left the merged weight 0.10-0.16 of the weight's norm from the
ideal W + delta, where the checkpoint itself is 0.092-0.097 from W, and
rounding onto the stored block scales clips (up to 0.116). `merge_lokr.py`
quantizes W + delta once, with the checkpoint's own quantizer, from the
FP8-scaled checkpoint as W: per-tensor scale max|W|/(6*448), block scale
E4M3(max|block|/6/scale), codes round-to-nearest-even. That this is the
checkpoint's quantizer is measured, not assumed: applied to the FP8 weights
alone it reproduces the stored block scales for 94-100% of the blocks and
the stored codes for ~95% of the values.

| all 256 weights, relative to the weight's norm | mean (min .. max) |
|---|---:|
| NVFP4 checkpoint - FP8 weights | 0.0958 (0.0924 .. 0.0976) |
| merged checkpoint - (FP8 weights + delta) | 0.0940 (0.0904 .. 0.0991) |
| share of the delta in (merged - checkpoint) | 0.988 (0.952 .. 1.121) |

**Against the exact LoKr path** (`lokr_parity.py`: 6 prompts x 2 seeds,
768², 8 steps, same noise, BF16 attention unless noted; 768² is a size the
LoKr-capable model fits at here):

| final latents, images | cosine, mean (min .. max) | PSNR |
|---|---:|---:|
| merged vs the exact LoKr path | 0.904 (0.586 .. 0.992) | 20.4 dB |
| merged on INT8 attention vs the exact LoKr path | 0.895 (0.592 .. 0.990) | 19.9 dB |
| no LoKr vs the exact LoKr path | 0.741 (0.248 .. 0.905) | 13.8 dB |
| the base requantized the same way, no delta, vs the base | 0.949 (0.850 .. 0.993) | 22.1 dB |
| merged, INT8 vs BF16 attention | 0.950 (0.842 .. 0.995) | 23.2 dB |

The merged model draws the LoKr's picture, not the exact path's pixels: in
11 of 12 the composition and the LoKr's effect are the same with other
detail, in one (a portrait, cosine 0.59) the pose and background differ;
at thumbnail size neither is the better image. It is further from the exact path
than a re-rounding of the same weights is from itself (the last two rows):
the exact path adds an unrounded delta to rounded weights, the merge rounds
their sum, two different 4-bit models of one target. Not compared against
ComfyUI's own LoKr output.

| | exact LoKr path | merged |
|---|---:|---:|
| 8 steps at 768², BF16 attention | 5.78 s | 3.83 s |
| playground job, 1216x832 (re-roll) | runs out of memory | 6.6 s |
| playground job, 1536x1024 | | 11.5 s |

The MAX venv needs cuDNN for the VAE's convolutions (`nvidia-cudnn-cu13`,
pinned; `run.sh` puts it on the library path). Seeds use NumPy's RNG, so a
seed does not reproduce ComfyUI's image; `--ref` reuses its noise instead.

### Style reference (`talos-config-e6rx.21`, 2026-12-09)

```sh
./run.sh generate.py --image style.png --lora krea2_style_reference \
    --prompt "a white yeti with horns reading a book in a pine forest" --out /tmp/yeti.png
```

ComfyUI's `image_krea2_turbo_int8_image_style_reference` template on MAX:
the `krea2_style_reference` LoRA at strength 1, `TextEncodeQwenImageEditPlus`
with one picture, `FluxKontextMultiReferenceLatentMethod`
`index_timestep_zero`, euler/simple, 8 steps. The picture goes two ways,
both "area" scaled (`text_encoder.style_images`,
`qwen3vl_vision.resize_area`: 3e-7 from torch's):

- **into the prompt**, at 384² of area: the edit template with
  `Picture 1: <|vision_start|><|image_pad|><|vision_end|>` in front of the
  prompt, the pad token replaced by the 4B vision tower's rows (144 for a
  square; [max-common](../max-common/README.md#vision-tower-e6rx16)), MRoPE
  positions, DeepStack after the first three layers. The rows stay in the
  conditioning. The text encoder's graph takes RoPE cos/sin and DeepStack
  as inputs now, so text-only prompts use the same graph (plain positions,
  zeros): their conditioning is where it was, cosine 0.99994.
- **into the DiT's sequence**, at 1024² of area through the VAE encoder:
  its tokens follow the image's (`Krea2DiT(refs=True)`, a graph of its
  own), at RoPE positions (1, y, x), and every block modulates them with
  the vector of t = 0 instead of the step's. The last layer runs on the
  image's rows only.

The LoRA is 256 modules of rank 64: all 28 blocks and the four text-fusion
blocks, every one of them in the side path's layout (`lora.read` against
`install_lora`: none unknown, no key skipped). At the playground's rank
budget of 64 it is exact alone; with another LoRA beside it each layer
gets the best rank-64 approximation of the sum.

Against ComfyUI v0.45.5 (1024², a 1248² watercolor as the reference, seed
42; `ref_pipeline.py --image ... --lora krea2_style_reference --lora-mode
bypass`, then `generate.py --ref X --image ref`):

| | |
|---|---|
| the two scaled pictures, patches, MRoPE ids, tokens | equal (3e-7) |
| vision tower's rows / DeepStack | 0.36% / 0.02%, 0.9%, 0.5% against ComfyUI as it runs (its own TF32) |
| conditioning (168 rows, 144 of them the picture) | cosine 0.99961 |
| reference latent | cosine 0.999993 |
| step 0 / final latent / image | cosine 0.9987 / 0.9803 / PSNR 23.2 dB: the same picture |
| the DiT alone on ComfyUI's conditioning and latent (`--ref-latent`) | 0.9987 / 0.9804 / 23.3 dB |
| ComfyUI's own two LoRA loaders against each other (merge, which requantizes the NVFP4 weights, and bypass) | 0.9958 / 0.9520 / 19.6 dB |
| a step, BF16 attention | 2.0 s at 4096 + 4096 + 168 rows (text to image at 1024²: ~0.8 s) |

Compare with `--lora-mode bypass`: ComfyUI's default LoRA loader is
further from its own exact adapter than this port is.

In the playground (`Krea2.edits`, `spec["refs"]`, `krea2_worker.py`):
"image…" on Krea 2 is the style reference, the LoRA joins the job by
itself, and the size stays the selected one, 1 MP at most. With INT8
attention 8 steps at 1024² take 14.0 s (1.76 s a step; 1216x832: 13.8 s),
a new prompt or picture 13 to 21 s on top: the vision tower (1.55 GB in
FP32) and the language model (3.5 GiB) do not fit beside the DiT together,
so the tower is loaded, run and let go first, and the language model and
the VAE encoder leave again before sampling. A plain job after it, or the
other way round, is a model load. Not measured: more than 1 MP, another
LoRA beside the style one, a LoKr (refused), the merged-LoKr checkpoint
with a reference.

Not ComfyUI's: the reference's VAE copy has sides that are multiples of 16
(the node: of 8, and the DiT pads an odd latent); the sampler's shift stays
1.15 at every size (the template's ModelSamplingFlux moves it with the
size; equal at 1024²). One picture, not the node's three. The graph's
first execution allocates its arena twice, which at this sequence is 6 GB:
`generate.py` and the worker run it once at 512² first. First compile of
the graph with the LoRA side path: 8.7 min and 31 GiB of host memory, for
BF16 and for INT8 attention each (26 to 28 minutes of wall time when the
box was swapping).

## Reproduce

Requirements: `uv`, an NVIDIA GPU supported by MAX 26.7, and the Krea
checkpoint under `~/disks/1TB-2024/ai/models` (override with `--ckpt` in the
correctness tests). MAX and ComfyUI use separate venvs.

```sh
./setup.sh                 # MAX_VENV=/elsewhere is optional
./run.sh test_mojo_fp8.py --device gpu
./run.sh test_mojo_fused_fp8.py
./run.sh test_mojo_fused_fp8.py --tc
./run.sh test_mojo_direct_fp8.py
./run.sh test_mojo_nvfp4.py
./run.sh test_mojo_nvfp4.py --row 1024 --k-offset 1024
./run.sh test_mojo_dequant.py nvfp4   # per-forward dequant == elementwise op
./run.sh test_mojo_dequant.py fp8
./run.sh test_mojo_rope.py            # RoPE kernel == graph RoPE
```

`run.sh` exposes the venv's pinned cuBLAS to MAX. It does not borrow
libraries from ComfyUI. `requirements.in` records direct requirements;
`requirements.lock` is the full `uv pip freeze` of the tested environment.

## Projection benchmark and ComfyUI comparison

One real Krea MLP projection, `M=4352, K=6144, N=16384` (4096 image tokens
plus 256 text tokens), eight timed runs per process:

```sh
./run.sh micro_fp8.py bf16   # bound FP8 weight, MAX dequant + cuBLAS
./run.sh micro_fp8.py input  # runtime FP8 weight input + cuBLAS
./run.sh micro_fp8.py mojo   # custom Mojo dequant + cuBLAS
./run.sh micro_fp8.py runtime  # the same, dequantized on every forward
./run.sh micro_fp8.py fused  # custom Mojo scalar tiled GEMM
./run.sh micro_fp8.py tc     # custom Mojo BF16 tensor-core tiled GEMM
./run.sh micro_fp8.py direct # dynamic activation quant + direct FP8 MMA
./run.sh micro_fp8.py fp8    # MAX native dynamic-FP8 Ideogram layer
./run.sh profile_direct.py   # split quantization from direct FP8 MMA
~/disks/1TB-2024/ai/venv/bin/python micro_comfy.py  # ComfyUI comparison
```

Measured on the desktop RTX 5070 Ti with MAX 26.7.0 / Mojo 1.2.0. Times are
approximate medians. Allocation is MAX's before/after device-memory delta
for the compiled test, not just the raw weight file. The ComfyUI/PyTorch
row was measured separately in the ComfyUI venv with the same BF16 GEMM.

| Path | Time | Allocation delta |
|---|---:|---:|
| **ComfyUI/PyTorch BF16 GEMM** | **9.2–9.6 ms** | not measured |
| MAX dequant + cuBLAS (`bf16`) | 10.0 ms | 512 MiB |
| MAX runtime-weight input + cuBLAS (`input`) | 11–14 ms | **256 MiB** |
| Mojo dequant + cuBLAS (`mojo`) | 9.9 ms | 512 MiB |
| Mojo dequant per forward + cuBLAS (`runtime`) | **10.4 ms** | 256 MiB + 192 MiB transient |
| Mojo tensor-core fused GEMM (`tc`) | **~55 ms** (re-measured 2026-12-01; 36–38 ms when first recorded) | **256 MiB** |
| Mojo scalar fused GEMM (`fused`) | 953 ms | 256 MiB |
| Mojo direct FP8 MMA (`direct`) | 1.08 s | 256 MiB |
| MAX native dynamic FP8 (`fp8`) | 2.03 s | 256 MiB |

The optimization pass reduced `tc` from 112 ms to 36–38 ms by transposing B
during tensor-core fragment loads, using every block thread for tile copies,
and choosing a 64x32 warp tile. Larger/smaller blocks and K=64 were slower.
It remains about 6x slower than ComfyUI/PyTorch on this projection. The
2026-12-01 re-run (`micro_fp8.py tc`, 8 runs: 53.8–58.1 ms) does not match
the 36–38 ms recorded when the pass landed; the cause is not known yet.
`micro_comfy.py` runs the ComfyUI side and shares the exact NumPy input;
the optimized Mojo and ComfyUI output slices are bit-for-bit identical.

The custom elementwise operation is not a useful optimization: output and
speed are effectively unchanged and both dequant paths materialize BF16
weights. Runtime-weight inputs avoid that expansion in the microbenchmark,
but the full model currently binds its weights at compile time.

### NVFP4 projection

`krea2_turbo_nvfp4` mixes W4A4 (QKV and MLP gate/up) with W4A16 (attention
gate/output and MLP down), as marked by its `full_precision_matrix_mult`
metadata. Run the same real MLP projection through both forms:

```sh
./run.sh micro_nvfp4.py native  # MAX native W4A4
./run.sh micro_nvfp4.py mojo    # custom fused W4A16
./run.sh micro_nvfp4.py dequant # custom dequant + cuBLAS W4A16
./run.sh micro_nvfp4.py runtime # the same, dequantized on every forward
~/disks/1TB-2024/ai/venv/bin/python micro_comfy_nvfp4.py
```

| Path | Time | Allocation delta |
|---|---:|---:|
| ComfyUI NVFP4 W4A4 quant + GEMM | **1.5 ms** | not measured |
| MAX native NVFP4 W4A4 | **2.6 ms** | 256 MiB |
| ComfyUI W4A16 BF16 GEMM | 9–10 ms | not measured |
| MAX NVFP4 dequant + cuBLAS W4A16 (`dequant`) | 9.4 ms | 256 MiB |
| MAX NVFP4 dequant per forward + cuBLAS W4A16 (`runtime`) | **10.3 ms** | 256 MiB |
| Mojo fused NVFP4 W4A16 (`mojo`) | 58–62 ms | 256 MiB |

All three MAX W4A16 outputs are bit-identical to ComfyUI. MAX native W4A4 matches
ComfyUI's unit-global-scale result at cosine 0.999996. The checkpoint has no
static input scales, so ComfyUI normally recomputes a global activation scale;
MAX 26.7 requires that scale as a host scalar and cannot consume a computed
device scalar in this graph API. The port therefore uses unit global scale,
which changes FP8 scale and FP4 value rounding. Full-model parity below
quantifies the effect instead of hiding it.

### Dequantizing on every forward

`dequant` cannot be used in the full model: MAX folds any subgraph that
depends only on bound weights into setup, so every BF16 weight is
materialized at once and the model OOMs. That was the reason for the fused
kernels, which cost 6x the GEMM. The `runtime` path instead makes the
dequantization depend on the forward pass:

- `krea2_nvfp4_dequant_rt` / `krea2_fp8_dequant_rt` take one extra, never-read
  input, a 1x1 slice of the layer's activations. With a runtime dependency
  MAX cannot fold them, and each BF16 weight lives for one GEMM (192 MiB at
  most). `test_mojo_dequant.py` checks them bit for bit against the
  elementwise ops over whole layers.
- A dequantized weight is a function of one scale byte and one code (NVFP4)
  or of one byte (FP8). Each block of the kernel tabulates those once; the
  16384x6144 layer then dequantizes in 0.62 ms, against 7 ms for the
  elementwise op run per forward.
- `krea2_matmul_bt` calls MAX's own matmul with the transpose inside the
  GEMM. The graph's `x @ w.T` folds the transpose only for bound weights and
  copies a runtime `w` first: 1.3 ms for that layer.

The transposed GEMM is the one numerical change. At the 1024² shapes it is
bit-identical to `x @ w.T` for a block's three weight-only projections, and
the microbenchmark slice still equals ComfyUI's. In the two-block model at
320 tokens it is not: with `x @ w.T` in its place the output is the old one
(parity cosine 0.999766), with it 0.999809. Presumably cuBLAS's transposed
path sums in a different order at those shapes; not investigated further.

RoPE is one Mojo kernel as well in every mode except `fp8_scaled`
(`krea2_rope`, bit-identical to the graph form, `test_mojo_rope.py`): the
graph makes eight passes over q and k, 1.4 ms a block at 1024² next to
6.3 ms for the attention.

The mixed full model uses native W4A4 plus the `runtime` W4A16 path.
`nvfp4_fused` keeps the packed fused kernel for W4A16 (the previous default),
and `nvfp4_mojo_tc` uses it everywhere for isolation and debugging.

The fused kernels keep the full weight packed. Direct FP8 MMA does not help:
`profile_direct.py` puts activation quantization at ~0.2 ms and the MMA plus
scaling at ~1.1 s. Its correctness test uses an independent quantized-BF16
reference (cosine 0.99999845); MAX's native FP8 path is not the oracle.

Current limitations:

- GPU only; no tail handling. Scalar `fused` needs M/N/K divisible by 32;
  `tc` needs M/N divisible by 64 and K divisible by 32.
- The fused kernels are straightforward synchronous tile copies and BF16 MMA,
  not pipelined. The `runtime` paths avoid them rather than fix them.
- No automatic offload; only the euler/simple, cfg 1 text-to-image path.
- The FP8 full-model paths need the desktop's GPU footprint under ~1 GiB
  (see below); NVFP4 does not.

## DiT parity and full-model status

Generate a reference with ComfyUI's venv and compare two blocks in MAX:

```sh
~/disks/1TB-2024/ai/venv/bin/python ref_dump.py \
  --layers 2 --txt 64 --out /tmp/krea2-ref-2-txt64.npz
./run.sh parity.py --layers 2 --quant fp8_scaled \
  --ref /tmp/krea2-ref-2-txt64.npz
./run.sh parity.py --layers 2 --quant fp8_mojo_tc \
  --ref /tmp/krea2-ref-2-txt64.npz
```

On the shared reference, built-in MAX and `fp8_mojo_tc` both report cosine
0.999752 and relative L2 0.0226 against ComfyUI's FP32 output. Cached
execution measured 14 ms for built-in MAX and 49 ms for optimized Mojo,
down from 112 ms before the optimization pass. `fp8_rt` takes 18 ms at this
shape, more than built-in MAX: dequantizing every layer on each forward
costs the same at 320 tokens as at 4352. Its output agrees with
`fp8_scaled` at cosine 0.999992 (`fp8_mojo_tc`: 0.999993).

For NVFP4, `ref_dump_nvfp4.py` runs the actual quantized ComfyUI model on the
GPU (not an FP32 CPU approximation) and preserves its quantization metadata:

```sh
~/disks/1TB-2024/ai/venv/bin/python ref_dump_nvfp4.py \
  --layers 2 --txt 64 --out /tmp/krea2-nvfp4-ref-2.npz
./run.sh parity.py --layers 2 --quant nvfp4 \
  --ref /tmp/krea2-nvfp4-ref-2.npz
```

Two-block mixed NVFP4 parity is cosine 0.999809 / relative L2 0.0196 against
ComfyUI's normal dynamic-scale output (`nvfp4_fused`: 0.999766 / 0.0222), in
9 ms against 31 ms. The all-W4A16 isolation path reports 0.999972 against a
ComfyUI `--w4a16` reference.

## Full 28-block DiT at 1024²

```sh
./run.sh parity.py --layers 28 --quant fp8_mojo_tc \
    --latent 128 --txt 256 --runs 3 --save /tmp/krea2-full28.npy
```

Measured on the RTX 5070 Ti, warm, one denoising step (the DiT forward):

| | per step | 8-step image |
|---|---:|---:|
| MAX `fp8_mojo_tc`, 28 blocks, 1024² | 6.41 s | ~51 s |
| MAX `nvfp4_fused`, 28 blocks, 1024² | 3.21 s | ~26 s |
| **MAX mixed `nvfp4`, 28 blocks, 1024²** | **0.82 s** | ~6.5 s |
| ComfyUI Krea 2 `nvfp4`, DiT forward only | 0.92 s | |
| ComfyUI Krea 2 `fp8_scaled`, 1024², 8 steps | 0.95 s/it | 8.8 s |
| ComfyUI Krea 2 `nvfp4`, 1024², 8 steps | 0.90 s/it | 8.1 s |
| ComfyUI Krea 2 `int8_convrot`, 1024², 8 steps | 0.64 s/it | 6.2 s |

The ComfyUI `s/it` rows are whole sampler iterations from `bench.py` and the
totals include text encoding and VAE; the MAX rows and the "DiT forward only"
row (`ref_dump_nvfp4.py --benchmark 10`) time the same thing.

The step went 3.21 s -> 1.19 s with per-forward dequant + cuBLAS for the
W4A16 projections (the fused kernel was about 3.0 s of it), -> 0.95 s with a
dequant kernel that takes a 16-value scale group per thread, -> 0.86 s with
its table-driven version and the transpose inside the GEMM, -> 0.82 s with
the RoPE kernel. About 60% of what remains is the three W4A16 projections
(10.3 + 4.3 + 4.3 ms a block in the microbenchmark), which is cuBLAS at
~100 TFLOPS; the rest is mostly attention (6.3 ms) and MAX's native W4A4
matmuls (2.6 ms for each 6144 -> 16384 projection, where ComfyUI takes
1.5 ms).

Unlike FP8, NVFP4 fits with the desktop still running: with ~1.3 GiB already
in use, MAX starts with a 13.0 GiB pool and retains 5.25 GiB after model
setup. No desktop GPU processes need to be stopped.

`fp8_rt` does the same for the FP8 checkpoint. At 512² (`--latent 64`), the
largest shape that fits beside a desktop, a step takes **0.44 s** against
1.96 s for `fp8_mojo_tc` (outputs agree at cosine 0.999953: cuBLAS and the
fused kernel accumulate differently). At 1024² it asks for 1.97 GB of
activations on top of 12.27 GiB of weights and has not been run; the same
arithmetic that gives `fp8_mojo_tc` 1.34 GB applies, plus up to three
transient BF16 weights.

### Why it only just fits

MAX's device pool equals the free VRAM at `Accelerator` creation (verified:
a 2 GiB pre-allocation shrinks the pool 12.25 → 10.25 GiB). The FP8 weights
are **12.24 GiB and fully resident** — there is no weight offload in MAX 26.7
(`cpu_offload`/`weight_offload` do not exist; the only `offload` is the LLM
KV-cache tiering), and the VMM reports `reclaimable=0`, so nothing pages to
host. ComfyUI fits the same checkpoint by offloading layers; MAX cannot.

Consequently 1024² needs the desktop's GPU footprint under ~1 GiB:

```
desktop ≤ ~1.1 GiB  →  pool ≈ 13.5 GiB
weights                12.24 GiB
activations             1.25 GiB   (was 2.10 GiB before the two optimizations)
needed                ~13.49 GiB
```

The two footprint optimizations (BF16 RoPE, BF16 kernel output) took the
activation request from 2.24 GB to 1.34 GB, which is what made 1024²
reachable at all. Anything above 768² (`--latent 96`) failed before them.

### Full-model correctness

There is still no 28-block FP8 reference: `ref_dump.py` runs ComfyUI's model
in FP32 on the CPU, which at 28 blocks × 4096 tokens is hours. NVFP4 does
have a real full-model ComfyUI GPU reference:

```sh
~/disks/1TB-2024/ai/venv/bin/python ref_dump_nvfp4.py \
  --layers 28 --latent 128 --txt 256 --out /tmp/krea2-nvfp4-ref-28.npz
./run.sh parity.py --layers 28 --quant nvfp4 \
  --ref /tmp/krea2-nvfp4-ref-28.npz --runs 3
```

At 1024², MAX mixed NVFP4 reports cosine **0.993824** / relative L2 0.1298
against ComfyUI's normal dynamic-scale reference. Against ComfyUI's matching
`--unit-scale` reference it reports **0.997868** / 0.0899 (`nvfp4_fused`:
0.993576 / 0.1267 and 0.997914 / 0.0826). This is numerical
validation, not bit equality; the remaining difference includes the documented
global-scale restriction and accumulation/rounding differences across 28
blocks. For the whole pipeline around it, see [Text to image](#text-to-image).
