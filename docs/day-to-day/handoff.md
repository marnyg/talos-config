# Handoff

<!-- "Where we left off." Overwritten at the end of each meaningful session by docs-update.
     Backward-looking. Resets each session. -->

## Last session (2026-12-05): MAX playgrounds, serving overhead (`wt50`)

- **H3 playground is resident** (`max-h3/h3_worker.py` replaces
  `h3_job.py`): one GPU process per image size holds the DiT, the streamed
  VAE and the streamed text tower. Re-roll 23.8 s -> 1.26 s at 1024x1536,
  ~25 s -> 2.5 s at 2048²; a new prompt +1.2 s with the tower in the page
  cache. Same pixels for a seed; conditioning bit-identical. Released after
  `H3_WEB_IDLE` (300 s). Numbers and what it took: `max-h3/README.md`,
  "Playground".
- What made it fit: MAX's pool is 90% of the free GPU memory by default;
  the worker sets `MODULAR_DEVICE_CONTEXT_MEMORY_MANAGER_SIZE_PERCENT=95`.
  Memory freed inside or by a queued execution is reusable only after a
  `synchronize`: `vae.py` syncs per chunk, `text.py` runs a layer as four
  executions.
- qwen21 playground loads the encoder and packs the Turbo LoRA at startup
  (the first job waited 12-32 s + 4-14 s); all three playgrounds write PNGs
  at zlib level 3. The running H3 webapp (:8191, log `/tmp/h3/web.log`) was
  restarted on the new code.

## Loose threads

- **Owner decisions pending** (`wt50`): qwen21 Turbo LoRA merged offline
  (0.40 -> ~0.32 s/step, changes weights slightly); krea2 INT8 attention
  (~10% a step, changes output).
- **Host memory, not the GPU, now decides H3's load times.** The resident
  process keeps ~10 GiB of nibble-swapped NVFP4 weights on the host (MAX
  holds them after the upload); with the desktop's ~24 GiB the page cache
  holds the DiT checkpoint or the text tower, not both, so a process start
  after a new prompt reads 12.5 GiB from the SATA SSD (63-138 s instead of
  20). A checkpoint stored nibble-swapped (file-backed, no host copy) would
  fix it: follow-up bead.
- **krea2 encoder reload (6-8 s per new prompt at 1024²) is graph tracing
  + load, and the pool knob does not help there**: at 97% its process
  cannot back the budget (memory outside the pool, presumably cuDNN). The
  H3-style streamed encoder would: follow-up bead. Same for qwen21 above
  1024².
- qwen21 untiled VAE at 1024² (0.45 s against 0.95 s) not attempted: needs
  the VAE's last stages restructured, not more pool.
- Timings taken late on 2026-12-05 are ~15-20% slow (desktop at 14-18% GPU,
  22 GB in swap).
- A second session was committing on `main` in this checkout at the same
  time (health archive, `5kpj`); this file does not cover it.
- Carried over: H3 full model not bit-identical to the pre-pass graph
  beyond 14 blocks; krea2 `tc` GEMM at ~55 ms, not 36-38; merged H3
  checkpoints to prune (only `gridsr` is used); `fp8_rt` at 1024²
  unmeasured; w1/w2 not re-measured; owner review of `l5km`, `qobn`,
  `y85j`, `5zih`, `3yur`, `e6rx.10`-`.13`; handover `n6ho`.

## Suggested next steps

1. Owner: decide the two pending items above; close `e6rx.11`/`.12` (the
   resident server `.12` asked for exists now).
2. Nibble-swapped checkpoint cache for the NVFP4 DiTs (H3 first).
3. Streamed text encoder for krea2 (then qwen21), parity against the
   current one.
