# Handoff

<!-- "Where we left off." Overwritten at the end of each meaningful session by docs-update.
     Backward-looking. Resets each session. -->

## Last session (2026-12-05, evening): one MAX playground (`e6rx.14`)

- **The three webapps are one**: `k8s/apps/comfyui/max-common/playground.py`
  (+ `playground.html`, `models.py`, `worker.py`), `./run.sh playground.py`,
  http://127.0.0.1:8190. The server never touches the GPU; each model is a
  GPU process (`max-krea2/krea2_worker.py`, `max-qwen21/qwen21_worker.py`,
  `max-h3/h3_worker.py`) that stays resident, is replaced when a job needs
  another one and released after `PLAYGROUND_IDLE` (300 s) or "release
  now". The queue runs what the resident process can take first. One
  gallery with a model filter, per-model form. One output folder,
  `~/disks/1TB-2024/ai/output/playground` (the three old ones and the
  tomb moved in); the model is in each image's JSON.
  `max-*/webapp.py` and their pages are gone. `max-common/README.md` has
  the design, the knobs and the measured times.
- Per-job times are unchanged (krea2 6.8 s, qwen21 2.4 s, H3 1.3 s
  re-rolls); a model switch is a process start, 15-40 s warm, 60-75 s with
  the checkpoints cold.
- **krea2 LoKr at 1024² was failing** (VAE arena refused beside the LoKr
  DiT and its inputs), in the old webapp too: the inputs now leave the
  card for the decode. LoKr re-roll 11.3 s.
- Earlier the same day (`wt50`, `m8xe`): resident H3 process, NVFP4
  checkpoints stored nibble-swapped, qwen21 Turbo merge, krea2 INT8
  attention. Details in the three model READMEs.

## Loose threads

- **H3's text tower beside the DiT needs MAX's 13.5 GiB pool**: with the
  desktop at ~1.75 GiB of VRAM instead of ~1.55 the pool is 13.25 and a new
  prompt at 1024x1536 failed once (the job errors, the next one starts a
  fresh process). No fix yet.
- qwen21's merged/side-path switch is now a process start (~30 s warm);
  krea2 and qwen21 lose their prompt cache with the process (H3's is on
  disk). A disk cache for both would make switches cheaper.
- The playground runs detached (`setsid nohup`, log `/tmp/max-playground.log`);
  stop it with `kill` (SIGTERM releases the GPU process). Nothing starts it
  at login.
- krea2 encoder reload (6-8 s per new prompt at 1024²): `otte`. qwen21
  untiled VAE at 1024² needs the VAE's last stage restructured.
- A second session was committing on `main` in this checkout at the same
  time (health archive read side); this file does not cover it.
- Carried over: H3 full model not bit-identical to the pre-pass graph
  beyond 14 blocks; krea2 `tc` GEMM at ~55 ms, not 36-38; merged H3
  checkpoints to prune (only `gridsr` is used); `fp8_rt` at 1024²
  unmeasured; w1/w2 not re-measured; owner review of `l5km`, `qobn`,
  `y85j`, `5zih`, `3yur`, `e6rx.10`-`.13`; handover `n6ho`.

## Suggested next steps

1. Owner: use the playground for a while; close `e6rx.14`, `wt50`, `m8xe`,
   `e6rx.11`/`.12`.
2. Streamed text encoder for krea2 (`otte`), parity against the current one.
3. Move `ai/` (or just `cache/max-nvfp4`) to NVMe if space allows: cold
   loads are bound by the SATA SSD's ~200 MB/s (`e6rx.7`).
