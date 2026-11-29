# Handoff

<!-- "Where we left off." Overwritten at the end of each meaningful session by docs-update.
     Backward-looking. Resets each session. -->

## Last session (2026-11-29): MAX/Mojo optimization pass (`5zih`)

- **Krea 2 NVFP4, 28 blocks at 1024²: 3.21 s -> 0.82 s per step**; ComfyUI's
  DiT forward for the same checkpoint is 0.92 s. The W4A16 projections now
  dequantize on every forward (table-driven Mojo kernel, 0.62 ms per 100M
  weights) and use cuBLAS with the transpose in the GEMM; RoPE is one kernel.
  `fp8_rt` does the same for FP8: 0.44 s vs 1.96 s at 512².
- **H3 W4A8, 50 blocks at 320 tokens: 321 ms -> 104 ms** (Comfy 102.5 ms).
  New projection kernel (`cp.async` double-buffered tiles, swizzle +
  `ldmatrix`, decode table, register budget), fused ConvRot + quantization,
  AdaLN as two table-indexing kernels. The projection and ConvRot kernels
  are bit-exact against the old ones.
- **H3 at 1280 and 4352 tokens runs for the first time**: 295 ms and 1209 ms
  (Comfy 249 ms, 868 ms), cosine 0.9961 and 0.9955 against Comfy's W4A8.
  The 18.76 GB request `3yur` was opened for was per-token AdaLN tensors for
  all 50 blocks computed up front.
- Numbers, method and what was ruled out: both READMEs,
  `max-h3/benchmarks/optimization-pass.json`, exploration log.

## Same day, another session: the agent split deployed (`oke7`)

- `00f56e3` + `d5556e5`: config-server requires sap v0.1.1
  (vendorHash; `test-iroh.sh` green), flake input `sap` at `3084e60`
  (`agent/v0.1.1`). `sap-parent` runs `ghcr.io/marnyg/agent-parent`
  (the parent left sap-actors), its `-image` and the provisioner's
  `-outfit` name `ghcr.io/marnyg/agent-child`, the provisioner runs
  `sap-actors:3084e60`.
- `k8s/apps/sandbox/image.nix` is back as **agent-run**: sap's
  agent-child (`fromImage`) + the batch/tmux modes sap dropped;
  `agent.yaml` pins it. Domain model: Parent…Attempt point at sap's
  `agent/docs`.
- Live: session `0843f6e8` settled → PR #13 on `agents/scratch`
  (sap ADR-0013 step 5's confirmation); `agent-run.sh` batch Job
  `agent-oke7-batch` completed under kata.

## Same day, another session: the protocol is its own repo

- **github.com/marnyg/sap** (ADR-0052, superseding ADR-0020): protocol/,
  iroh-go/, iroh-transport/, actors/ (incl. the network's fly app), the
  images and the protocol's Quint models moved with history, tagged
  `*/v0.1.0`. This repo consumes it: `config-server/go.mod` requires the
  tags, the flake input `sap` supplies libiroh_ffi + iroh-relay (same
  store paths as before). The running hub is unchanged.
- The 18 open protocol beads moved to sap's database (`sap-*`, each
  names its original). sap is on Forgejo (`mar/sap`, origin) with a push
  mirror to GitHub, made with `k8s/apps/forgejo/migrate-from-github.sh`.
- Earlier the same day: the protocol network went live
  (`marnyg-sap-net`), the sap plane moved onto it, and the hub relay's
  member gate enforces (`e7f0`). Details: `technical/deployed-state.md`.

## Loose threads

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

1. Review/close `5zih`, `3yur`, `l5km`, `qobn`, `y85j`. ComfyUI is still the
   tool for actual generation: these are DiT-only ports.
2. If MAX stays interesting: H3 at 2048² is 1.39x behind Comfy and what is
   left is activation traffic in the projection kernel (exploration log);
   Krea's remainder is cuBLAS, attention and MAX's native W4A4 matmuls.
3. Re-run the H3 matrix on w2 before quoting the new kernel for Ampere.
