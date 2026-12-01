# Handoff

<!-- "Where we left off." Overwritten at the end of each meaningful session by docs-update.
     Backward-looking. Resets each session. -->

## Last session (2026-11-30 / 12-01): MiniMax H3 on MAX at ComfyUI speed (`e6rx.10`)

- **2048², 2 steps, real prompts: MAX 1.24 s of sampling vs ComfyUI's
  server 1.32 s**, images matching ComfyUI's for the same seeds. Three
  pieces in `k8s/apps/comfyui/max-h3`: `--quant nvfp4` (the community
  NVFP4 checkpoint on MAX's native W4A4 matmul, with our own Comfy-exact
  activation quantizer `kernels/h3_nvfp4.mojo`), the pDMD 2-step LoRA
  merged offline (`merge_lora.py`, `sample.py`), and `--attn int8`
  (`kernels/h3_attn.mojo`, 3.4 ms vs BF16 flash 5.8; more accurate than
  ComfyUI's INT8 on real q/k/v). Numbers and method: `max-h3/README.md`.
- pDMD's crosshatch at 1:1 and the dark frame are the LoRA's own (the BF16
  DiT + LoRA shows them); of the NVFP4 merges `grid-sr` is closest to that
  reference, ComfyUI's own NVFP4+LoRA path the furthest.
- `models.txt`: tier 2 NVFP4 DiT + pDMD LoRA, tier 3 the BF16 DiT;
  `fetch_models.py` takes a 4th column (local dir); `bench.py` has
  `h3_image_2step` and names images by unet/steps.

## Loose threads

- Every new text length is a new graph shape: 2-4 min compile per prompt
  length. The graph needs a symbolic sequence dim before a pipeline.
- MAX still borrows ComfyUI's text encoder and VAE (`comfy_inputs.py`,
  `comfy_decode.py`); the 32B encoder does not fit beside the DiT.
- Merged checkpoints on the desktop: `minimax_h3_image_pdmd2_nvfp4_{gridsr,
  comfy,bf16rtn}` (12.5 GB each) and the 40 GB BF16 DiT; only `gridsr` is
  worth keeping. MAX's own quantizer lands closer to W4A16 than ours/Comfy's
  on real activations: unexplained.
- **H3 full model is not bit-identical to the pre-pass graph beyond 14
  blocks** since the AdaLN kernels, though each op is (`test_adaln.py`, and
  side by side on real activations). One token differs at 15 blocks; the
  50-block cosines against Comfy moved within their old band (four of six
  PDD steps up, two down). Cause not found.
- Krea's `krea2_matmul_bt` is bit-identical to `x @ w.T` at 4352 tokens but
  not in the two-block 320-token model (cosine 0.999766 -> 0.999809).
- `fp8_rt` at 1024² is unmeasured: it needs 12.27 GiB of weights + 1.97 GB,
  i.e. the desktop under ~0.5 GiB of VRAM.
- w1/w2 were not re-measured; `three-gpu.json` and the guide's three-GPU
  table are the old kernels. `/data/max-venv` on the pods is still a manual
  install.
- `l5km`, `qobn`, `y85j` are still awaiting owner review/closure, now with
  `5zih`; `3yur` has its root cause and a fix in the tree.
- `max-krea2/README.md` still quotes 36–38 ms for the fused FP8 kernel; it
  measures 52 ms today (see "Broken windows" in the session report).

## Suggested next steps

1. Owner: close/keep `e6rx.10` and the older `5zih`, `3yur`, `l5km`,
   `qobn`, `y85j`; decide which merged/BF16 files stay on disk.
2. Symbolic text length in the MAX graph, then a resident MAX server
   (DiT + VAE) — the krea2 webapp's shape.
3. For 2-step quality: try 3 steps or the LoRA card's detail pass.
