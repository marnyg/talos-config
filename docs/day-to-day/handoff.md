# Handoff

<!-- "Where we left off." Overwritten at the end of each meaningful session by docs-update.
     Backward-looking. Resets each session. -->

## Last session (2026-12-05): MAX playgrounds, serving pass (`wt50`, `m8xe`)

- **H3 playground is resident** (`max-h3/h3_worker.py` replaces
  `h3_job.py`): one GPU process per image size holds the DiT, the streamed
  VAE and the streamed text tower. Re-roll 23.8 s -> 1.26 s at 1024x1536,
  ~25 s -> 2.5 s at 2048²; a new prompt +1.2 s with the tower in the page
  cache. Same pixels for a seed. Released after `H3_WEB_IDLE` (300 s).
  What made it fit: MAX's pool at 95% of the free GPU memory (default 90%)
  and a `synchronize` wherever queued executions piled up memory
  (`vae.py` per chunk, `text.py` a layer as four executions).
- **NVFP4 DiT checkpoints are stored nibble-swapped** (`m8xe`,
  `max-common/nvfp4.py`, `~/disks/1TB-2024/ai/cache/max-nvfp4`, 28 GB for
  the four files): MAX kept a host copy of every swapped code tensor; the
  H3 process went from ~10 GiB anonymous to 1.5.
- **qwen21:** the Turbo LoRA merged into the checkpoint (`max-h3/
  merge_lora.py`, grid-sr) serves the default selection without the LoRA
  side path: 0.40 -> 0.32 s a step, a job 3.2 -> 2.4 s; any other selection
  switches to the side-path model. Encoder loaded at startup.
- **krea2:** the playground's attention is max-h3's INT8 kernel
  (`KREA2_WEB_ATTN`), 7% off a step, as close to ComfyUI as the BF16 path.
- All three write PNGs at zlib level 3. Numbers, quality comparisons and
  what was tried and dropped are in the three READMEs.

## Loose threads

- **krea2 encoder reload (6-8 s per new prompt at 1024²)** is graph tracing
  + load; a bigger pool does not help there (its process cannot back 97%).
  The H3-style streamed encoder would: `otte`. Same for qwen21 above 1024².
- qwen21 untiled VAE at 1024² (0.44 s against 0.98 s) asks for a 3.8 GB
  arena and evicts the encoder: needs the VAE's last stage restructured.
- The quality calls for the qwen21 merge and krea2 INT8 attention are
  12 image pairs each, looked at, plus one ComfyUI reference each. Contact
  sheets were in `/tmp/h3opt/{q21,krea}/` (not in git).
- krea2's LoKr model stays on BF16 attention (25 min, 42 GB compile).
- `stream.prefetch` (cold checkpoint read-ahead): 63-75 s against 102 s in
  three starts, 138 s in one while the box was swapping.
- Timings taken on 2026-12-05 afternoon carry ~5-20% of desktop load (GPU
  at 10-18%, 17-22 GB in swap).
- A second session was committing on `main` in this checkout at the same
  time (health archive, `5kpj`); this file does not cover it.
- Carried over: H3 full model not bit-identical to the pre-pass graph
  beyond 14 blocks; krea2 `tc` GEMM at ~55 ms, not 36-38; merged H3
  checkpoints to prune (only `gridsr` is used); `fp8_rt` at 1024²
  unmeasured; w1/w2 not re-measured; owner review of `l5km`, `qobn`,
  `y85j`, `5zih`, `3yur`, `e6rx.10`-`.13`; handover `n6ho`.

## Suggested next steps

1. Owner: look at a few images from the three playgrounds; close `wt50`,
   `m8xe`, `e6rx.11`/`.12` (the resident server `.12` asked for exists).
2. Streamed text encoder for krea2 (`otte`), parity against the current one.
3. Move `ai/` (or just `cache/max-nvfp4`) to NVMe if space allows: cold
   loads are bound by the SATA SSD's ~200 MB/s (`e6rx.7`).
