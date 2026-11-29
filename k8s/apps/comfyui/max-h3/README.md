# MiniMax H3 Image DiT on MAX/Mojo — spike

Spike `talos-config-vnb4`; follow-ups `l5km`, `qobn` and the optimization pass
`5zih`. This is a **DiT-only
port** of ComfyUI's `comfy/ldm/minimax/model.py`, not a text-to-image pipeline.
It uses fixed Qwen-like context and latent inputs; Qwen3-VL, VAE, video, LoRAs
and ControlNet remain out of scope.

Implemented in `h3.py`:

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

## Remaining limitations

- The projection kernels require N divisible by 64 and K divisible by 256
  (K at most 14336 for the fused ConvRot + quantization). M is free.
- Against Comfy's DiT forward MAX is within 2% at 320 tokens, 1.19x slower
  at 1280 and 1.39x slower at 4352. All shapes show the accumulated numerical
  drift above (cosine 0.992–0.999 per forward).
- The full model fits a 16 GB card with about 1 GiB to spare and nothing
  offloaded; the 8 GB cards still cannot hold it.
- No Qwen3-VL text encoder, VAE, iterative image sampler, video, ref2va, LoRA,
  ControlNet or weight offload. ComfyUI remains the complete-pipeline tool.
