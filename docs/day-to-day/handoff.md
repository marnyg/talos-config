# Handoff

<!-- "Where we left off." Overwritten at the end of each meaningful session by docs-update.
     Backward-looking. Resets each session. -->

## Last session (2026-12-01): MiniMax H3 on MAX, text and VAE in MAX (`e6rx.11`, `e6rx.12`)

- **`e6rx.11` done:** the DiT's text length is symbolic, so one compile
  serves every prompt length. 1/21/64/300 text rows, bit-identical to
  per-length compiles (`max-h3/test_text_len.py`). `qk_norm_rope` and
  `int8_attention` were missing from `h3.py` since `96468f8` (`--attn int8`
  would NameError); restored in `f1b8c26`.
- **`e6rx.12` end to end, no ComfyUI in the loop:** `max-h3/generate.py
  --prompt ... --seed ...` (or `--inputs` for ComfyUI's conditioning and
  noise). Text tower 50 layers, DiT, VAE decoder, all on MAX. Fox and neon
  images look right (`/tmp/h3/e2e-*.png`, not in git). Text 47 s for two
  prompts, sampling 1.3–1.6 s, decode 0.9 s.
- Broken windows: `comfy_decode.py` removed (`ref_vae.py` and `vae.py`
  replace it); the H3 README no longer says there is no text encoder or
  VAE; the krea2 README's `tc` row re-measured at ~55 ms (was 36–38 ms).

## Loose threads

- **Not a resident server.** `pipeline.render` loads text, then the DiT,
  then the VAE, one at a time: loaded together the DiT's first forward runs
  out of pool memory, and the VAE decode fails beside a resident DiT
  (0.75 GiB free at 2048²). The `e6rx.12` title asks for a resident DiT +
  VAE; that is not met yet. Text is reloaded per run (~47 s for two prompts;
  the 12.8 GiB checkpoint is re-read when the page cache has evicted it).
- The krea2 `tc` GEMM measures ~55 ms now, not the 36–38 ms in its README.
  Cause unknown.
- MAX takes the whole card. Other GPU users (the qwen21 webapp held it
  earlier) block the H3 run; `/tmp/h3/gpurun.sh` waits for an idle GPU.
- Merged checkpoints on the desktop: `minimax_h3_image_pdmd2_nvfp4_{gridsr,
  comfy,bf16rtn}` (12.5 GB each) and the 40 GB BF16 DiT; only `gridsr` is
  worth keeping. Owner decision still open.
- **H3 full model is not bit-identical to the pre-pass graph beyond 14
  blocks** since the AdaLN kernels. Cause not found.
- `fp8_rt` at 1024² is unmeasured; w1/w2 were not re-measured; `/data/max-venv`
  on the pods is still a manual install.
- Owner review still pending: `l5km`, `qobn`, `y85j`, `5zih`, `3yur`
  (root cause and fix in tree), `e6rx.10`.

## Suggested next steps

1. Owner: close `e6rx.11` and `e6rx.12` (or keep `.12` open for the resident
   server), and triage handover `talos-config-n6ho`.
2. Resident server (the krea2 webapp shape): keep the DiT resident and
   stream the text tower per new prompt, caching contexts. Measure encode
   with a warm page cache first.
3. 2-step quality: try 3 steps or the LoRA card's detail pass.
