# MiniMax H3 Image DiT on MAX/Mojo — spike

Spike `talos-config-vnb4`; follow-ups `l5km`, `qobn` and the optimization pass
`5zih`. This is a **DiT-only
port** of ComfyUI's `comfy/ldm/minimax/model.py`, not a text-to-image pipeline.
It uses fixed Qwen-like context and latent inputs; Qwen3-VL, VAE, video, LoRAs
and ControlNet remain out of scope.

Implemented in `h3.py` (NVFP4: see [below](#nvfp4-w4a4---quant-nvfp4)):

- the two-block text-token refiner and all 50 main DiT blocks;
- packed `[text | reference images | target image]` host layout, with a tested
  reference-image case;
- partial split-half 3D RoPE, per-token AdaLN modality/timestep rows, and the
  precomputed `[1025, 8]` AdaLN curve;
- FP32 input/output projection islands and the six-step PDD schedule outside
  the graph, including runtime head selection/blending;
- BF16-dequantized weights or canonical packed W4A8 weights with custom Mojo
  Hadamard, activation quantization and signed-INT8 tensor-core kernels;
- AdaLN modulation as two Mojo kernels that index each block's small
  `[time levels x modalities, 6 x hidden]` table by token.

MAX 26.7's AdaLN GEMV fails at `M=1, K=8, N=96768`, so `CurveLinear` uses eight
explicit FP32 multiply/add terms. MAX also lacks NVIDIA signed-INT8 MMA and its
typed `TensorCore` operand loaders reject INT8. `kernels/h3_w4a8.mojo` therefore
loads m16n8k32 fragments directly and emits
`mma.sync.aligned.m16n8k32.row.col.s32.s8.s8.s32` through `inlined_assembly`.
There is no full decoded weight workspace. A scaled epilogue applies
row/channel scales in FP32 and writes BF16 straight from the accumulator
registers.

The projection kernel (`w4a8_mma_kernel`) is built around getting data into
shared memory, which is what bounds it, not the MMA:

- activations, packed weights and group scales arrive by `cp.async`, one or two
  K steps ahead of use, into double-buffered tiles;
- a 256x64 block decodes its weight tile once per K step for all eight warps;
  `round(codebook * scale)` is a 256x16 table built once per block, so a
  weight decodes with one shared byte load;
- tiles stay row-major (`cp.async` is ~2x slower with scattered destinations)
  but each row's 16-byte chunks are stored XOR-swizzled, so one `ldmatrix`
  per MMA operand reads eight rows without bank conflicts;
- the block declares 512 threads per block while launching 256. That is a
  register budget: unhinted, the kernel takes enough registers that an SM
  holds one block instead of two.

Rows past M load as zero and are not written, so the sequence length needs no
alignment. ConvRot and activation quantization are one kernel
(`h3_convrot_quant`): a warp owns a 256-wide group and its lanes exchange
values through a private shared tile, so a row costs two block barriers.

## Reproduce

Requirements: `uv`, an NVIDIA GPU supported by MAX 26.7 (tested on the desktop
RTX 5070 Ti), ComfyUI's venv, and
`minimax_h3_image_pruned_w4a8.safetensors` under
`~/disks/1TB-2024/ai/models/diffusion_models`.

```sh
./setup.sh                 # MAX_VENV=/elsewhere is optional
./run.sh test_adaln.py     # AdaLN kernels == graph ops, needs a 50-block export
~/disks/1TB-2024/ai/venv/bin/python ref_dump.py \
  --layers 2 --latent 32 --txt 64 \
  --out /tmp/h3-ref-2.npz --weights /tmp/h3-bf16-2.safetensors
./run.sh parity.py --layers 2 --quant bf16 \
  --weights /tmp/h3-bf16-2.safetensors --ref /tmp/h3-ref-2.npz
./run.sh parity.py --layers 2 --quant w4a8 \
  --ckpt ~/disks/1TB-2024/ai/models/diffusion_models/minimax_h3_image_pruned_w4a8.safetensors \
  --weights /tmp/h3-bf16-2.safetensors --ref /tmp/h3-ref-2.npz
```

The two-block BF16 export is about 3 GB because it includes two main blocks
**and** the BF16 text refiner. The reference `.npz` contains both Comfy's
BF16-dequantized output and its actual W4A8 output, plus block intermediates.
`parity.py` checks that NumPy packed positions exactly equal Comfy's
`PackedLayout` before compiling. First compilation takes about one minute;
cached compilation is much faster.

Two main blocks, 64 text tokens + 256 image tokens, RTX 5070 Ti:

| Path | Warm forward | vs Comfy BF16, cosine / rel-L2 | vs Comfy W4A8, cosine / rel-L2 |
|---|---:|---:|---:|
| MAX BF16-dequantized | 8.3 ms | 0.99997985 / 0.00640 | 0.99997151 / 0.00760 |
| MAX packed W4A8 + fused Mojo | 6.6 ms | 0.99997294 / 0.00739 | 0.99996823 / 0.00799 |
| Comfy W4A8 | 7.52 ms | | |

The W4A8 path was 15 ms before the optimization pass, with these same
cosines to every printed digit. Fusing weight decode into the MMA reduced
setup allocation by about 0.8 GiB relative to the earlier workspace
implementation.

### Reference-image parity

```sh
~/disks/1TB-2024/ai/venv/bin/python ref_dump.py \
  --layers 2 --latent 32 --txt 64 --ref-latent 16 \
  --reference-mode w4a8 --export-mode unquantized \
  --out /tmp/h3-ref-2-image.npz --weights /tmp/h3-unquantized-2.safetensors
./run.sh parity.py --layers 2 --quant w4a8 \
  --ckpt ~/disks/1TB-2024/ai/models/diffusion_models/minimax_h3_image_pruned_w4a8.safetensors \
  --weights /tmp/h3-unquantized-2.safetensors --ref /tmp/h3-ref-2-image.npz
```

This 384-token case (64 text + 64 reference + 256 target) uses two AdaLN time
levels and reports cosine **0.99996841** / relative L2 **0.00799** against
Comfy's actual W4A8 path.

## One-projection W4A8 gate

Generate the real `blocks.0.attn.out_proj` reference (`M=64, K=7168, N=5376`)
and benchmark Comfy, then validate each Mojo stage independently:

```sh
~/disks/1TB-2024/ai/venv/bin/python ref_w4a8.py
for stage in dequant rotate quant prep mma mma-fused full; do
  ./run.sh test_w4a8.py --stage "$stage" --runs 8 || exit
done
```

Results:

| Check | Result |
|---|---|
| packed codebook/group-scale → INT8 weight | **bit-exact**, all 38.5M values |
| 256-wide regular-H4 Hadamard vs unfused reference | **bit-exact** |
| row activation quantization vs equally unfused reference | **bit-exact** |
| fused ConvRot + quantization kernel (`prep`) vs the same reference | **bit-exact** |
| signed INT8 × INT8 → INT32 MMA | **bit-exact**, every accumulator |
| fused packed decode → B registers → INT32 MMA | **bit-exact**, every accumulator |
| complete MAX/Mojo projection vs actual Comfy W4A8 | cosine **0.99999672**, rel-L2 **0.00369** |
| MAX/Mojo fused projection, synchronized | **0.165 ms** |
| Comfy W4A8, CUDA events | **0.183 ms** median |
| Comfy pre-dequantized BF16 GEMM, CUDA events | **0.107 ms** median |

History of that first row: 0.80 ms with a full INT8 weight workspace, 0.27 ms
decoding straight into B registers, 0.165 ms after the optimization pass
(0.144 ms of it the MMA kernel). Every step kept the INT32 accumulators
bit-exact.

### Where a block's time goes

`micro_w4a8.py` runs one block's four real projections at any sequence length
and reports the stages separately; `--save`/`--compare` check a kernel change
bit for bit against an earlier run. Before and after the pass (`linear` is
the MMA kernel alone, `full` adds ConvRot + quantization and one output cast):

```sh
./run.sh micro_w4a8.py --rows 320     # also 1280, 4352
```

| Rows | `linear` before | `linear` now | `full` before | `full` now |
|---:|---:|---:|---:|---:|
| 320 | 5.80 ms | 2.03 ms | 6.06 ms | 2.16 ms |
| 1280 | 21.8 ms | 4.41 ms | 23.2 ms | 5.59 ms |
| 4352 | 74.5 ms | 14.3 ms | 79.7 ms | 19.1 ms |

All twelve outputs are bit-identical to the previous kernels'. At 4352 rows
the MMA kernel runs at about 1.2e14 multiply-accumulates per second; with its
loads and decode stubbed out the same code reaches 1.8e14, so what is left is
activation traffic (every 64-column block re-reads its activation tile from
L2), not tensor-core throughput. Larger or differently shaped tiles all
measured slower on this card.

Activation quantization must reproduce two non-obvious Comfy details: the FP32
row scale is cast to BF16 before division, and the quotient is also cast to
BF16 before ties-to-even INT8 rounding. Weights clamp to `[-127, 127]` while
activations use `[-128, 127]`.

The full projection is not bit-exact because Comfy fuses rotation and
quantization without the separately materialized BF16 rotated tensor. An FP32
rotated-workspace variant was also measured and was slightly worse, so BF16 is
the default. `full-fp32` remains available as an exploratory comparison.

## Full 50-block DiT and PDD schedule

Generate the actual-W4A8 reference without creating a full BF16 checkpoint:

```sh
~/disks/1TB-2024/ai/venv/bin/python ref_dump.py \
  --layers 50 --latent 32 --txt 64 --reference-mode w4a8 \
  --export-mode unquantized --debug-blocks 2 --schedule \
  --out /tmp/h3-ref-50.npz --weights /tmp/h3-unquantized-50.safetensors
./run.sh parity.py --layers 50 --quant w4a8 \
  --ckpt ~/disks/1TB-2024/ai/models/diffusion_models/minimax_h3_image_pruned_w4a8.safetensors \
  --weights /tmp/h3-unquantized-50.safetensors \
  --ref /tmp/h3-ref-50.npz --runs 4 --schedule
```

At 64 text + 256 image tokens:

- MAX warm forward: **104 ms** (0.32 s before the optimization pass);
  compilation is 50–110 s.
- Comfy W4A8 median: **102.5 ms** over ten CUDA-event runs.
- MAX setup uses about **11.76 GiB** of its 13.0 GiB pool, leaving **1 GiB**.
  Comfy reports **13.12 GiB** peak allocated.
- Full forward cosine is **0.99209929** / relative L2 **0.125646**. This is a
  numerical comparison, not production-equivalent output.

Six-step PDD parity:

| Step | Sigma | Cosine | Relative L2 | Cosine before the pass |
|---:|---:|---:|---:|---:|
| 0 | 1.000000 | 0.99781471 | 0.06628 | 0.99827290 |
| 1 | 0.967524 | 0.99626201 | 0.08642 | 0.99285185 |
| 2 | 0.887549 | 0.99744606 | 0.07143 | 0.99718136 |
| 3 | 0.750000 | 0.99209929 | 0.12565 | 0.99363536 |
| 4 | 0.532774 | 0.99907064 | 0.04313 | 0.99906951 |
| 5 | 0.232009 | 0.99940950 | 0.03445 | 0.99940270 |

The projection and ConvRot kernels did not move these numbers: with only them
changed, all six cosines matched the old ones to every digit at 113 ms. The
AdaLN kernels did, and the cause is not pinned down. They are bit-identical
to the graph ops they replace in `test_adaln.py` and, evaluated side by side
on the real activations of a 15-block model, in every block and the final
layer. The full model nevertheless matches the old graph bit for bit only
through 14 blocks; at 15, one token's 96 outputs differ (1.4e-7 relative over
the whole output), and 35 more blocks of INT8 requantization amplify that to
the table above. Four steps moved toward Comfy and two away.

Execution results must be released before the next call; otherwise the next
forward can request a second workspace and OOM even at this small shape.
`parity.py` does that explicitly.

For the matching Comfy benchmark, add `--benchmark 10` to the 50-block
`ref_dump.py` command.

## 1024²- and 2048²-equivalent shapes

```sh
for latent in 64 128; do   # 1280 and 4352 tokens with 256 text tokens
  ~/disks/1TB-2024/ai/venv/bin/python ref_dump.py \
    --layers 50 --latent $latent --txt 256 --reference-mode w4a8 \
    --export-mode unquantized --benchmark 10 \
    --out /tmp/h3-ref-50-$latent.npz --weights /tmp/h3-unquantized-50.safetensors
  ./run.sh parity.py --layers 50 --quant w4a8 \
    --ckpt ~/disks/1TB-2024/ai/models/diffusion_models/minimax_h3_image_pruned_w4a8.safetensors \
    --weights /tmp/h3-unquantized-50.safetensors \
    --ref /tmp/h3-ref-50-$latent.npz --runs 5
done
```

| Tokens | MAX W4A8 | Comfy W4A8 | Cosine / rel-L2 vs Comfy | MAX pool free after runs |
|---:|---:|---:|---:|---:|
| 320 | 104 ms | 102.5 ms | 0.99209929 / 0.1256 | 768 MiB |
| 1280 (1024²) | 295 ms | 248.7 ms | 0.99611390 / 0.0881 | 512 MiB |
| 4352 (2048²) | 1209 ms | 868.1 ms | 0.99547076 / 0.0952 | 1 GiB |

Both columns are the DiT forward alone on the RTX 5070 Ti with the desktop
running (~1.3 GiB in use), Comfy with all weights resident.

Until the optimization pass these shapes did not run: the first forward
requested **18.76 GB in one allocation** at 4352 tokens (5.50 GB at 1280).
That was the AdaLN modulation. Gathering a block's table per token gives six
`[tokens, 5376]` BF16 tensors plus two `1 + scale` tensors, 86 016 bytes per
token and block, and since they depend only on graph inputs MAX computes all
50 blocks' worth in one primitive before the first block runs:
50 x 86 016 x 4352 = 18.7 GB. `adaln_affine` and `adaln_gated_add` read the
table by row index instead, so nothing per-token exists outside the residual
stream (`3yur` was opened for this).

## Three-GPU comparison

Measured **2026-11-28, before the optimization pass**, with the same
checkpoint and pinned MAX 26.7 / ComfyUI 0.45.5 / torch 2.14.1+cu130 stack.
Raw values are in `benchmarks/three-gpu.json`. The Ampere RTX 3070s pass the
direct-PTX fused MMA with bit-exact INT32 accumulators.

The MAX columns below are the old kernels. Only the desktop has been
re-measured (`benchmarks/optimization-pass.json`): 0.165 ms, 6.6 ms and
104 ms for the three tables. The new kernel uses `cp.async` and `ldmatrix`,
both available on Ampere, but its tile and register choices were tuned on
the 5070 Ti alone, and w1/w2 have not been re-run.

### Real projection (`M=64, K=7168, N=5376`)

| GPU | MAX W4A8 | Comfy W4A8 | Comfy BF16 GEMM |
|---|---:|---:|---:|
| RTX 5070 Ti | 0.27 ms | 0.183 ms | 0.107 ms |
| RTX 3070 (w2) | 0.575 ms | 0.940 ms | 0.345 ms |
| RTX 3070 Mobile (w1) | 1.294 ms | 1.400 ms | 0.348 ms |

### Two-block DiT (320 tokens)

| GPU | MAX W4A8 | Comfy W4A8 | Cosine | MAX pool free after runs |
|---|---:|---:|---:|---:|
| RTX 5070 Ti | 15 ms | 7.52 ms | 0.999968 | 10.25 GiB |
| RTX 3070 (w2) | 35 ms | 18.77 ms | 0.999969 | 4.50 GiB |
| RTX 3070 Mobile (w1) | 65 ms | 30.81 ms | 0.999968 | 4.75 GiB |

### Full 50-block DiT (320 tokens)

| GPU | MAX W4A8 | Comfy W4A8 | Compatibility |
|---|---:|---:|---|
| RTX 5070 Ti | 321 ms | 102.5 ms | Runs; six PDD steps measured |
| RTX 3070 (w2) | **Does not fit** | Runs with offload | 11.69 GiB packed weights exceed 8 GB; MAX has no offload |
| RTX 3070 Mobile (w1) | **Does not fit** | Runs with offload | Same resident-weight limit |

### Comfy full pipeline at 2048² (different scope)

These existing `bench.py` results include Qwen text encoding, sampling and VAE
decode; they are **not** comparable to the DiT-only microbenchmarks above.

| GPU | Total, 6 steps | Sampling | s/it | Peak VRAM |
|---|---:|---:|---:|---:|
| RTX 5070 Ti, quiet desktop | 6.44 s | 4.81 s | 0.769 | 15.18 GB |
| RTX 3070 (w2) | 15.78 s | 11.13 s | 1.739 | 7.36 GB |
| RTX 3070 Mobile (w1) | 42.67 s | 31.81 s | 4.887 | 7.36 GB |

Cluster reproduction: copy `max-h3` into the ComfyUI pods, create a separate
venv with `HOME=/data UV_CACHE_DIR=/data/.uv-cache`, install
`requirements.lock`, and set `MAX_VENV=/data/max-venv`. The scripts use
`/data/ComfyUI`, `/data/venv` and `/data/models` in the pods. No MAX component
is deployed by the normal ComfyUI manifests.

## NVFP4 (W4A4): `--quant nvfp4`

`talos-config-e6rx.10`, 2026-12-01. The community checkpoint
`BennyDaBall/MiniMax-H3-Image-ComfyUI-NVFP4`
(`MiniMax-H3-Image-ComfyUI-NVFP4.safetensors`, 12.5 GB, tier 2 in
`../models.txt`) quantizes all 200 block matrices to NVFP4, weights and
activations; the refiner stays BF16 as in the W4A8 file. Comfy runs it with
an sm120 block-scaled CUTLASS GEMM.

Where the time goes at 2048² (4352 tokens), per block, RTX 5070 Ti:

| | Comfy W4A8 | Comfy NVFP4 | MAX W4A8 | MAX NVFP4 |
|---|---:|---:|---:|---:|
| four projections incl. activation quantization | ~13.5 ms | ~7.3 ms | ~20 ms | **6.9 ms** |
| attention | 2.8 ms (INT8 SageAttention) | 2.7 ms | 6.1 ms (BF16 flash) | 6.1 ms |
| 50-block forward | 868 ms | 842 ms (min 763) | 1209 ms | **~785 ms** |

(`comfy_profile.py` for Comfy's per-kernel split, `profile_ops.py` and
`micro_w4a8.py` for MAX's.) Our W4A8 INT8 MMA reaches ~170 TOPS against
CUTLASS's ~290; MAX's native NVFP4 matmul runs at ~480-520 TFLOPS on these
shapes, level with Comfy's CUTLASS kernel. Attention is now the gap: the
checkpoint asks for `comfy_kitchen_int8` attention, which Comfy runs at
2.7 ms a block against MAX's BF16 flash attention at 6.1 ms (~89 TFLOPS,
about the card's BF16 rate with FP32 accumulation).

`NVFP4Linear` (`h3.py`) is MAX's `dynamic_block_scaled_matmul` with two
kernels of ours in front (`kernels/h3_nvfp4.mojo`):

- `h3_nvfp4_scale`: Comfy's per-tensor activation scale
  g = bf16(amax|x| / (448 x 6)), as 1024 partial maxima and a final block.
  The same thing as a graph `F.max` over the flattened tensor took 1-1.6 ms
  per projection.
- `h3_nvfp4_quant`: x / g into E4M3 block scales and E2M1 codes, written
  straight into the rank-5 scale layout with the padding rows zeroed.
  MAX's own `quantize_dynamic_block_scaled` is not used: it takes g only as
  a host constant, and it needs 256-512 MiB of free pool at every launch
  beyond its outputs (it fails with 256 MiB left, at any M), so the
  50-block model OOMed at 4352 tokens with 1-2 GiB free after setup.

The weights are bound as stored apart from the nibble order: Comfy's block
scales are already in the cuBLAS/TCGEN tile order that
`block_scales_interleave` produces (byte-identical), and calling that op on
bound weights made MAX keep a second copy of every layer's scales.
`weight_scale_2` and g are applied after the matmul in FP32: its
`tensor_sf` must be a host scalar.

`test_nvfp4_quant.py` checks the kernels against Comfy's `quantize_nvfp4`
on blocks spanning 1e-4..1e3 (`ref_nvfp4_quant.py` writes the reference):
g and every block scale byte-identical; decoded values exact at K=5376 and
7168. At K=14336 Comfy rounds exact 0.25 ties up, ~1e-4 of the codes,
where its other K paths and this kernel round to even. Where an E4M3 scale
underflows to 0 Comfy writes ±6 codes and this kernel 0; both decode to 0.

```sh
CK=~/disks/1TB-2024/ai/models/diffusion_models/MiniMax-H3-Image-ComfyUI-NVFP4.safetensors
~/disks/1TB-2024/ai/venv/bin/python ref_nvfp4_quant.py && ./run.sh test_nvfp4_quant.py
~/disks/1TB-2024/ai/venv/bin/python ref_dump.py --ckpt $CK --layers 50 --latent 32 --txt 64 \
  --reference-mode both --export-mode unquantized \
  --out /tmp/h3nv-ref-50-both.npz --weights /tmp/h3nv-unq.safetensors
./run.sh parity.py --layers 50 --quant nvfp4 --ckpt $CK --ref /tmp/h3nv-ref-50-both.npz
```

`parity.py --quant nvfp4` reads every weight from the checkpoint (no
export needed). Parity is judged against Comfy's BF16-activation result
(`out_bf16`, W4A16 with the same weights), because two W4A4 runs differ by
as much as W4A4 differs from W4A16: 4-bit activation rounding is the noise
floor of the format. At 320 tokens, cosine / rel-L2 against W4A16:

| | vs W4A16 | vs Comfy NVFP4 |
|---|---:|---:|
| Comfy NVFP4 | 0.9717 / 0.239 | |
| MAX `nvfp4` (these kernels) | 0.9658 / 0.261 | 0.9833 / 0.182 |
| MAX's `quantize_dynamic_block_scaled`, Comfy's g (superseded) | 0.9869 / 0.163 | 0.9740 / 0.228 |
| the same with g = 1 (max-krea2's choice; superseded) | 0.9812 / 0.213 | 0.9741 / 0.243 |

Reproducing Comfy's quantizer moved MAX toward Comfy's output and to about
Comfy's distance from W4A16. MAX's own quantizer lands closer to W4A16 on
these real activations although it agrees with ours on 99.96% of decoded
values on synthetic data at unit scale; why is not known (`nvfp4_unit`
now means g = 1 through `h3_nvfp4_quant`, not re-measured). The six PDD
steps against Comfy NVFP4: cosine 0.980, 0.979, 0.974, 0.983, 0.988, 0.991.
At 4352 tokens MAX against Comfy NVFP4 is 0.972 / 0.237. Warm forward at
320 tokens: 43 ms (Comfy NVFP4 78 ms). The full model leaves 1 GiB of pool
free at 4352 tokens with the desktop running.

## 2-step pDMD on NVFP4: `merge_lora.py`, `sample.py`

`talos-config-e6rx.10`, 2026-12-01. The pDMD 2-NFE LoRA
(`akhaliq/minimax-h3-image-pdmd-2step`, rank 128, alpha/rank 1) makes H3
Image a 2-4 step model on a plain flow schedule: MiniMaxH3SigmaShift 12,
`simple`, Euler. For the image model the shift only sets the sampler's
sigmas (2 steps: 1.0, 0.923077, 0); the DiT sees sigma directly and the
PDD head blending already follows `sample_sigmas`.

MAX cannot hold the 2 GB LoRA beside the DiT at 2048², so it is merged
offline (`merge_lora.py`, ComfyUI venv). The delta is ~0.16% of a weight's
norm, far below an NVFP4 step, which makes the merge the hard part:

- `--method comfy` is what ComfyUI does for base + LoRA (bit-identical):
  dequantize, add, requantize with a recalculated per-tensor scale and
  seeded stochastic rounding. The new scale drops the checkpoint's
  calibrated one, so the rounding adds ~17% relative weight noise.
- `--method grid-sr` (default) keeps the calibrated scales; a code moves
  to its neighbour with probability delta/step: ~1.7% weight noise, 97% of
  the delta kept in expectation (round-to-nearest would drop it).

`sample.py` runs ComfyUI's Euler loop (`ref_sample.py` is the reference:
bf16 model input/output, CONST denoising) around the DiT graph. At 2048²,
2 steps: 1.56 s of sampling (~780 ms a forward); ComfyUI's server takes
1.32 s (~0.56 s a step, its fused kitchen RMS/AdaLN/RoPE ops and INT8
attention). Against a BF16-activation run of the same weights, the final
latent is 0.536 rel-L2 for MAX and 0.546 for ComfyUI's W4A4: two-step
sampling amplifies the 4-bit activation floor, equally.

Images (ComfyUI, `bench.py h3_image_2step`, 3 prompts): without the LoRA
2 steps are blurry; both merges are sharp and coherent, but at 1:1 show a
regular crosshatch in fine texture (coarser for `comfy`), worst at 2 steps
and fading by 4, and `grid-sr` drew a dark frame around one image. The
6-step stock model has neither. **The LoRA's, not the merge's**: the BF16
DiT (`minimax_h3_image_pruned_bf16`, tier 3) + LoRA in ComfyUI, 2 steps,
same seeds, shows the same crosshatch and the same dark frame (2048²;
the LoRA card's answer is 3-4 steps or its upscale-and-re-noise detail
pass). Against that reference, PSNR of 512 px downscales over the 3
prompts: `grid-sr` 17.5 dB, `bf16-rtn` 16.4, no LoRA 15.1, `comfy` 11.5:
ComfyUI's own NVFP4 + LoRA path lands further from the BF16 result than
leaving the LoRA out.

`--method bf16-rtn` (W_bf16 + delta quantized once on the calibrated
scales) loses to `grid-sr` because the checkpoint's codes are not plain
RTN of the BF16 weights: only 61-71% of the stored bytes match RTN on the
same scales (its "Schur replay" calibration moves codes too), and
`grid-sr` keeps those codes.

## INT8 attention: `--attn int8`, `kernels/h3_attn.mojo`

`talos-config-e6rx.10`. MAX's flash attention is BF16 with FP32
accumulation, ~89 TFLOPS here (the card's rate for that): 5.8 ms a block at
4352 tokens. The checkpoint asks ComfyUI for `comfy_kitchen_int8`
(SageAttention-style) attention: 2.47 ms. Ours is the same idea:

- `h3_attn_prep` (0.6 ms): K minus its per-head mean (softmax-invariant);
  Q and K rotated by the same orthonormal 128-point Hadamard (dot products
  unchanged, outlier channels spread) and quantized per token; V per
  channel, transposed, keys permuted within 32-key groups so P.V takes P
  straight from the score registers.
- `h3_int8_attention` (2.8 ms): flash loop, 64 queries a block (4 warps x
  16 rows), 64-key tiles by cp.async, Q.K^T on s8 m16n8k32 MMA, FP32 online
  softmax, P as u8 against each tile's own row max, P.V on u8 x s8 MMA.
  `h3_qk_norm_rope` feeds it: q/k RMSNorm + split-half RoPE straight from
  the fused qkv output, 0.39 ms against 0.75 for the graph ops (84%
  bit-identical, the rest one BF16 ulp; ~6 ms a forward end to end).
  Where the time went, before tuning (temporary ablations, since removed):
  Q.K^T 1.15 ms, softmax 0.41, P.V 1.52 of the main kernel's 3.1.
  Tuning that mattered: ldmatrix.x4 and masking only the last tile
  (3.67 -> 3.41 ms), 64- not 128-query blocks. Did not matter: ex2.approx
  (already emitted), the magic-number int->float, register arrays as SIMD,
  s8 instead of u8 P.

`test_attn.py` (synthetic, or `--load` real q/k/v from
`comfy_dump_qkv.py`) against FP32 NumPy, with `comfy_attn.py` running
ComfyUI's kernel on the same inputs. rel-L2, 4352 tokens:

| q/k/v | MAX int8 | ComfyUI int8 | MAX bf16 flash |
|---|---:|---:|---:|
| synthetic, outlier channels + key offset | 1.83% | 2.38% | 0.15% |
| real, block 0 | 0.41% | 0.49% | 0.17% |
| real, block 24 | 0.75% | 0.96% | 0.17% |
| real, block 49 (\|k\| to 572, \|v\| to 1600) | 2.11% | 2.61% | 0.14% |

The Hadamard took the synthetic case from 4.1% to 1.83%. Through 50 blocks
any INT8 attention moves the output a lot: in ComfyUI itself, INT8 against
BF16 attention is 0.253 rel-L2 on one forward and 0.535 on the 2-step final
latent, the same size as MAX-vs-ComfyUI differences, so per-call accuracy
and images are the measures.

Real prompts end to end: `comfy_inputs.py` (ComfyUI's text encoder and
KSampler's seeded noise; one prompt per process), `sample.py --inputs`,
and the VAE of ComfyUI's server (at the time; `vae.py` replaces it, below).
2048², 2 steps,
NVFP4 + pDMD (grid-sr) + INT8 attention: **1.23-1.26 s of sampling, ~620 ms
a forward** with 21-28 text tokens; ComfyUI's server on the same: 1.32 s.
The images match ComfyUI's renders of the same seeds in composition and
detail, crosshatch included. Every new text length is a new graph shape
and a 2-4 minute compile.

## Remaining limitations

- The W4A8 projection kernels require N divisible by 64 and K divisible by
  256 (K at most 14336 for the fused ConvRot + quantization); NVFP4 needs K
  divisible by 64. M is free.
- W4A8 against Comfy's DiT forward: within 2% at 320 tokens, 1.19x slower
  at 1280 and 1.39x slower at 4352. All shapes show the accumulated
  numerical drift above (cosine 0.992–0.999 per forward). NVFP4: level with
  Comfy's NVFP4 at 4352 tokens; attention is the remaining gap.
- The full model fits a 16 GB card with about 1 GiB to spare and nothing
  offloaded; the 8 GB cards still cannot hold it.
- Not ported: video, ref2va, more than one reference image, iterative
  samplers other than Euler, LoRA at run time (merged offline only),
  ControlNet. ComfyUI remains the tool for those. One reference image, an
  edit, is [below](#edits-a-picture-in-the-prompt-and-in-the-sequence-talos-config-e6rx20).

## Playground: `h3_worker.py` (talos-config-e6rx.12)

    (cd ../max-common && ./run.sh playground.py)    # http://127.0.0.1:8190

`../max-common/playground.py` ([README](../max-common/README.md)): one
page, queue and gallery for this model, Krea 2 and Qwen-Image 2.1 (since
2026-12-05; this model's own `webapp.py` was where its design came from).
Here: size (multiples of 32, up to 2048²), steps (2 by default; 3-4 are the
LoRA card's alternatives). Images and JSON go to
`~/disks/1TB-2024/ai/output/playground`. The server never touches
the GPU; jobs go to one GPU process (`h3_worker.py`) that stays resident
for one image size: the DiT, the VAE
decoder and, from the first prompt that is not cached, the text tower
(`talos-config-wt50`, 2026-12-05; until then every job was its own process
and loaded everything). Conditionings are cached on disk under
`~/disks/1TB-2024/ai/cache/h3-cond`. Measured on the desktop:

| | one process per job | resident |
|---|---:|---:|
| re-roll, 1024x1536, 4 steps | 23.8 s | 1.26 s (sample 0.79, decode 0.33, PNG 0.13) |
| re-roll, 2048², 2 steps | ~25 s | 2.5 s (sample 1.22, decode 0.92, PNG 0.36) |
| new prompt, tower in the page cache | +9 s | +1.2 s (+7.5 s once per process: tokenizer and graphs; 20 s when the box is short of memory) |
| new prompt, tower read from disk (partly, mostly) | +37-128 s | +34-95 s (three runs) |
| first job of a process, checkpoint in the page cache | | 20-26 s |

The image of a seed is the same file's pixels as before (1024x1536, 4
steps, compared). What it took:

- **MAX's pool is 90% of the free GPU memory by default**, rounded down to
  its 256 MB pages (12.75 of 14.4 GiB here), and at 2048² the DiT leaves
  0.75 GiB of that: the VAE ran once beside it, then the DiT's next forward
  (a 1.15 GB arena) did not fit.
  `MODULAR_DEVICE_CONTEXT_MEMORY_MANAGER_SIZE_PERCENT=95` (the worker sets
  it; `H3_WEB_POOL`) makes it 13.5 GiB. With all three models at 2048²
  `nvidia-smi` then peaked at 15 561 of 16 303 MiB, so the desktop has
  ~0.7 GiB to grow into while such a job runs. The share outside the pool
  is not slack everywhere: max-krea2's playground at 97% got a 13.75 GiB
  budget it could not back (a 1.56 GB request refused with 2.5 GB
  "available"; its process holds more outside the pool, presumably
  cuDNN's workspaces), so that knob is set here only.
- **Memory freed inside an execution, or by a queued one, is reusable only
  after a `synchronize`.** The VAE queued all 16 chunks of a 2048² image
  per block (an 86 MB arena each), and a text layer as one graph held every
  dequantized weight it had used (~1 GiB). `vae.py` now synchronizes per
  chunk and `text.py` runs a layer as four executions; the conditioning is
  bit-identical to the one-graph layer's (3 prompts).
- Tried and dropped: `MODULAR_DEBUG=device-sync-mode` also makes the
  one-graph text layer fit, at +6% per image (sample 0.85 against 0.79 s);
  `..._MEMORY_MANAGER_VMM_PAGE_MB=32` (less memory trapped in half-used
  256 MB pages) slows the text tower from 0.1 to 0.65 s a layer.
- `stream.prefetch` reads a cold checkpoint ahead of the loader (the SATA
  SSD: 195 MB/s that way, ~100 MB/s through the loader's page faults). A
  process start with the DiT checkpoint cold took 63, 65 and 75 s with it,
  102 s without; one start while the box was swapping took 138 s.
- PNGs are written at zlib level 3 (0.36 s against 1.27 s at 2048², 6%
  larger).

The process is replaced when a job asks for another size (a second size's
DiT in the same process fragments the pool) and stopped after
`PLAYGROUND_IDLE` seconds without work (default 300), which frees the card for
other GPU users; the first job at a new size compiles the DiT for it
(minutes cold; cached afterwards). Cancel stops a job between sampling
steps or text layers and keeps the process; during a load it kills it.

**Host memory decides how often a load is cold**, and the DiT's weights
were most of it: MAX wants an NVFP4 code byte's nibbles the other way
round than ComfyUI stores them, the swap made a host copy of all 9 GiB of
codes, and MAX keeps what it was given for as long as the model lives. The
process sat at 9.3-11.2 GiB of anonymous memory; with the desktop's
~24 GiB of 61 the page cache then held the DiT checkpoint or the text
tower (12.8 GiB), not both, and a process start after a new prompt read
the DiT from disk (63-138 s instead of 20). Now the checkpoint is stored
once with the nibbles swapped (`../max-common/nvfp4.py`
`swapped_checkpoint`; 12.5 GB under `~/disks/1TB-2024/ai/cache/max-nvfp4`,
42 s to write, rewritten when the original changes) and the weights are
views of that file's mmap: 1.5 GiB anonymous, same pixels
(`talos-config-m8xe`). max-krea2's and max-qwen21's playgrounds load
their DiTs the same way (5.8 and 3.3 GiB of codes).

## Text encoder, VAE, and the whole pipeline on MAX (talos-config-e6rx.12)

- `text.py`: the Qwen3-VL-32B text tower, 50 layers, NVFP4 with W4A16
  matmuls (`kernels/h3_text.mojo` dequantizes ComfyUI's layout; the GEMM is
  max-krea2's `krea2_matmul_bt`). Text-only prompts here; with a picture,
  see "Edits" below. Against ComfyUI: token
  ids equal; layer 49 rel-L2 0.006, cosine 0.99999. A prompt takes ~1 s
  once the checkpoint is in the page cache.
- `vae.py`: the MiniMax-H3-Image VAE decoder, 24 blocks over 256 px tiles
  with ComfyUI's blending. Against ComfyUI: 57 dB PSNR on a 2048² image.
- `vae.VAEEncoder`, for reference images:
  [max-common](../max-common/README.md#vae-encoders-e6rx17). Its convolutions
  need cuDNN on the library path: `run.sh` is a link to max-common's, which
  has it (this folder's own copy did not).
- `pipeline.render`: one model resident at a time (text, then DiT, then
  VAE), in MAX's default pool. `generate.py --prompt ... --seed ...` runs
  it end to end, no ComfyUI. The playground's `h3_worker.py` keeps all
  three instead (above).
- `stream.py`: the text and VAE blocks stay on the host and upload per
  forward; the 32B tower costs about 47 s for two prompts (the checkpoint is
  read from disk when the page cache has evicted it).
- `ref_text.py`, `ref_vae.py`: the ComfyUI references the tests compare to.

Measured 2026-12-01, 2048², 2 steps, two ComfyUI-conditioned prompts:
text 47 s, sampling 1.3–1.6 s, decode 0.9 s per image.

## Edits: a picture in the prompt and in the sequence (`talos-config-e6rx.20`)

```sh
./run.sh generate.py --image in.png --out /tmp/edit.png \
    --prompt "Replace the red fox in <Picture 1> with a grey wolf wearing a red scarf"
```

ComfyUI's `MiniMaxH3ImageConditioning` with one image, on MAX end to end.
The picture goes two ways, each at its own size (lanczos, sides multiples
of 32; `text.vision_size`, `text.reference_size`):

- **into the prompt**, short edge 1024 (`text.encode_edit`): the rows are
  `Picture 1: `, `<|vision_start|>`, the vision tower's rows for the picture,
  `<|vision_end|>`, the prompt; no chat template. The tower is the one under
  `visual.` in the 32B checkpoint (27 blocks of 1152, the merger and
  DeepStack's three, 1.1 GiB of BF16), [max-common's](../max-common/README.md#vision-tower-e6rx16)
  with its weights as graph inputs, a block at a time (`vision_stream.py`).
  The picture's rows count over three MRoPE axes, DeepStack's rows are added
  after the first three layers, and all rows stay in the conditioning: a
  1024² picture is 1024 of its 1061 rows. The vision block is tagged 0 for
  the DiT's AdaLN (the visual modality), the text 1.
- **into the DiT's sequence**, short edge within 1024 to 2048, through the
  VAE encoder (FP32): rows text | reference | target (`pipeline.DiT(ref_hw=...)`,
  `h3.packed_layout`). The reference rows sit one step along the first RoPE
  axis in front of the target, at their own AdaLN time level (t = 0.999),
  with 0.1% of noise mixed in, drawn from torch's generator seeded with the
  sampler's seed (`h3.reference_rows`, `vae.torch_randn`: 1e-7 from ComfyUI's
  rows). The output takes the reference's size unless told otherwise.

**The edit's DiT graph is without the text refiner** (`h3.TextRefiner`,
`pipeline.Refiner`): the refiner does not depend on the step, and its two
blocks are 1.5 GiB of BF16 that the longer sequence needs as room. It runs
once per prompt and picture, as a model of its own, and the DiT takes its
rows. Text to image still has it in the graph.

Against ComfyUI v0.45.5 (`ref_pipeline.py --image`, a 1024² picture, the
2-step pDMD merge the playground runs, shift 12, seed 42; then
`generate.py --ref`):

| | |
|---|---|
| patches, MRoPE ids, tags, packed positions | equal |
| vision tower, merged rows / DeepStack | 0.01% / 0.00%, 0.01%, 0.01% against ComfyUI with TF32 off; ComfyUI as it runs is 0.42% from that itself (its patch embedding is a Conv3d, cuDNN, TF32) |
| reference latent | rel-L2 0.012, cosine 0.99993 |
| conditioning | per row: median 1.4%; 15 to 29 of the 1061 rows above 10%, which is what the totals below are made of |
| conditioning, all rows | rel-L2 0.03 to 0.13 from run to run (cosine 0.991 to 0.9999); ComfyUI with TF32 on and off: 0.058 (19 rows above 10%, the worst 3.7x its own norm) |
| step 0 / final latent / image | cosine 0.980 / 0.973 / PSNR 22.0 dB |
| ComfyUI's INT8 attention against its BF16 attention, same conditioning (`--attn-bf16`) | cosine 0.977 / 0.962 / 20.8 dB |
| DiT alone on ComfyUI's conditioning and latent (`--ref-latent`, before the refiner moved out) | cosine 0.950 / 0.926 / 18.2 dB |

So the port is as far from ComfyUI as ComfyUI is from itself with another
attention kernel, which is the W4A4 two-step floor measured for text to
image above; the pictures are the same edit (a wolf with a red scarf where
the fox was, the snow and the twigs untouched).

Two things that are not precision, found on the way:

- **A few of the picture's rows are unstable in the 32B tower.** Layers 40
  to 44 turn a 0.4% difference of the input rows into one of several times
  a row's norm on a handful of them. ComfyUI does it to itself (TF32 on
  against off, above), so the conditioning's total error says little; the
  per-row median does.
- **MAX's float32 matmul is TF32** (10 mantissa bits of each operand,
  7.7e-4 from a float64 product, no opt-out; max's own minimax_music3 code
  documents it). The vision tower was 0.7% from ComfyUI's float32 because of
  it, block for block, not from rounding it amplifies. Its linear layers now
  split the input into a BF16-exact part and the remainder
  ([max-common](../max-common/README.md#vision-tower-e6rx16)).

**The 2-step pDMD merge edits.** One picture, three prompts, three sizes,
by eye: the edit is made and the rest is kept. ComfyUI's stock model on its
own grid (6 steps, `ref_pipeline.py --unet MiniMax-H3-Image-ComfyUI-NVFP4
--shift 0 --steps 6`) makes the cleaner picture of the same edit: the merge
has the over-sharpened look it has in text to image, and it drew the wolf
larger than the fox was. ComfyUI's edit template upscales the picture to
4 MP first ("doesn't work well in low resolution"); nothing that large fits
here (below), so whether that matters for the merge was not compared.

### Memory, and what an edit costs

A picture in the prompt is 1000 rows or more through both towers (the
vision tower's attention alone asks for 1 GB at 1024², 2.4 GB at
1024x1536), and the VAE encoder is a model of its own. None of that fits
beside the DiT, which is 10.3 GiB without the refiner. So `pipeline.render`
runs the stages one after another, and the playground's process
(`h3_worker.py`, `spec["ref"]`) loads its DiT with the first job, after the
conditioning; a later job with a new prompt or picture takes the DiT off
the card, encodes, and loads it again (5 to 6 s with the checkpoint in the
page cache: the weights are views of the nibble-swapped file). A re-roll
keeps it. Conditionings (refined rows and tags) are cached on disk per
prompt and picture, reference latents in the process.

RTX 5070 Ti with a desktop holding 2.15 to 2.6 GB (MAX's pool 12.5 to
13.0 GiB), one picture, the reference at the output's size:

| output | rows (text + reference + target) | pool free beside the DiT | 2 steps | decode | new prompt: encode + DiT load |
|---|---:|---:|---:|---:|---:|
| 1024x1024 | 1061 + 1024 + 1024 | 2.25 GiB | 0.98 s | 0.23 s | 5.6 + 5.2 s |
| 1024x1536 | 1570 + 1536 + 1536 | 2.50 GiB | 1.41 s | 0.32 s | 13.6 + 6.5 s |
| 1536x1536 | 1061 + 2304 + 2304 | 2.50 GiB | 1.83 s | 0.51 s | 5.1 + 5.9 s |
| 1248x1888 (playground, a 2:3 picture at the 1536² preset) | 1570 + 2301 + 2301 | 2.25 GiB | 2.05 s | 0.64 s | 8.7 + 6.1 s |
| 2048x2048 | 1061 + 4096 + 4096 | does not fit: the first forward asks for 3.17 GiB | | | |

With the refiner in the graph the pool had 1.00 GiB free, 1024² just ran
and 1024x1536 did not (its first forward asked for 1.38 GiB). The first
edit of a process also pays the text tower's start (20 s) and, like every
size, the first compile of its graph (1 to 2.5 minutes, then cached). With
the box short of memory the page cache does not hold both the text tower
(12.8 GiB) and the DiT (12.5 GiB), and a process's first edit reads them
from disk: 35 to 117 s of "text" were measured that way, against 5 to 14 s.

Not done: more than one picture (`Picture 2: ` and on; the layout takes a
list, the worker and the graph one), a reference at another size than the
output, the 6-step stock model in the playground, edits at ComfyUI's 4 MP.

## H3 video: the spike (`talos-config-e6rx.23`, 2026-12-09)

The question: does `minimax_h3_fl2va_pruned_w6a8` (text, image and
first/last frame to video with audio) run on MAX on the 16 GB card, without
offloading. **No.** From the checkpoint's header and the image port's
measured memory, no video code was run on MAX:

| | |
|---|---|
| the checkpoint | the image DiT's architecture (50 blocks of 5376, qkv 21504, fc1 28672) plus an audio projection and head: 14.89 GiB, 14.11 of it the blocks as `w6a8_int8` (6-bit weights, group 32, ConvRot 256). `int8_convrot`: 19.53 GiB |
| the card | 16.3 GB; the desktop holds 2.1 to 2.6, MAX's pool is 12.5 to 13.5 GiB |
| bench.py's video, 832x480, 56 frames | 17 latent frames of 390 rows, 186 audio rows, the text: ~6900 rows |
| the image DiT's activation arena | 1.38 GiB at 4616 rows, 3.17 at 9253: ~2.3 GiB at 6900 |
| weights + arena | 17.2 GiB: more than the card has, before the desktop |
| ComfyUI on this card | loads part of the model and streams the rest: peak 14.9 to 15.2 GB, 2.2 to 2.6 s a step, 23 s warm for 6 steps |

Three ways it could run, none taken:

1. **MAX offloads.** The owner's call (2026-12-06/07): wait for it.
2. **The blocks as graph inputs, a block at a time**, as `stream.py` runs
   the 12.8 GiB text tower (~17 GiB/s over PCIe: +0.85 s a step for
   14.1 GiB). That is an offload mechanism of our own, which the owner
   ruled out; it is here because the machinery exists and the cost can be
   read off it.
3. **A 4-bit checkpoint.** The image model in NVFP4 is 11.68 GiB, 10.3
   without the text refiner in the graph (done for edits, above), and
   leaves 2.25 to 2.5 GiB: room for ~6900 rows. Nobody publishes an NVFP4
   video checkpoint, so one was made and tried **in ComfyUI** (below).

`requant_nvfp4.py` dequantizes the 200 W6A8 block weights with ComfyUI's
own layout class and quantizes each once with plain NVFP4 round-to-nearest
(the quantizer that reproduces Krea 2's published NVFP4 file), the 8-step
turbo LoRA added to the weight first (0.02% of a weight's norm; ComfyUI's
LoRA loader on an NVFP4 file would requantize with a noise of its own). No
calibration. The result is 10.95 GiB, 9.4% from the dequantized source per
weight (0.926 to 0.952). bench.py's `h3_t2v` on it and on the W6A8 file
with the LoRA node, same prompts and seeds, 832x480, 56 frames, 6 steps:

| | W6A8 + LoRA node | NVFP4 round-to-nearest, LoRA merged |
|---|---|---|
| file | 14.89 GiB | 10.95 GiB |
| a step, ComfyUI | 2.08 s | 1.44 s |
| warm total | 39.6 s | 20.4 s |
| peak VRAM | 14.8 GB | 15.2 GB |
| the two videos, by their frames | a lighthouse at dusk, a fox asleep in a log | the same subjects, another sample of each: sharp, coherent from first frame to last, the lighthouse's lamp comes on in both |
| frame-to-frame mean abs difference, median | 1.26, 3.05 | 1.57, 4.71 |

So four bits do not break the video model the way they could have: by
single frames the NVFP4 videos are as good as the W6A8 ones. What the
frames do not show was not judged: the videos were not watched as videos
(the higher frame-to-frame difference is more motion or more flicker) and
the audio was not listened to. They are in ComfyUI's output folder,
`bench/h3_t2v_00011_` and `_00012_` (W6A8), `_00013_` and `_00014_`
(NVFP4), and the checkpoint is `minimax_h3_fl2va_turbo8_nvfp4_rtn` with
the LoRA's text-refiner part beside it in `models/loras` (`.rest`).

**Go or no-go**: no-go for the checkpoint as published; a go on memory
for way 3, if the owner finds those two videos good enough when played:
10.2 GiB of NVFP4 blocks resident (the refiner run once, as for edits) and
~2.3 GiB of arena is 12.5 GiB, inside a 13.0 GiB pool and at the edge of a
12.5 one. That is arithmetic from the image port; no video graph was
compiled.

What a port needs beyond the image port, none of it started: the audio
stream (its rows, modality tag 2, its own sigma shift and output head),
latent frames (T > 1 in the layout, 1 + 4 + 4... pixel frames a latent
frame) and keyframe segments, the `res_multistep` sampler, the video VAE
(2.6 GiB `int8_convrot` or 4.85 GiB FP16; causal 3D convolutions, which
`vae.py` runs as 2D for one frame only), the audio VAE (0.56 GiB) and
muxing; W6A8 kernels only for way 2. The conditioning is there: `text.py`
with `encode_edit`'s vision block is what image to video needs, with the
label `<Picture 1>: `.

