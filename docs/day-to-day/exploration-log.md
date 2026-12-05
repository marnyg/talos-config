# Exploration Log

<!-- "What we've tried and ruled out." Prevents re-attempting dead ends across sessions.
     Granularity: strategy-level pivots only. Not "used ripgrep instead of sed".
     Yes: "tried library X, ruled out for reason Y." -->

## Mesh v3 — outcome (2026-08-17 → 2026-09-21)

The plan in `docs/mesh-v3-iroh.md` was written 2026-08-17 and
deferred as migration-for-elegance; picked up 2026-09-03 when the
sovereign-actor build made its four components (transport, member
cert, gateway, device apps) work we were doing anyway (ADR-0016).
Gate 2026-09-16, Phases 1–4 2026-09-17 → 09-21, no kill criterion
fired. Strategy-level lessons, so the next migration does not re-learn
them:

- **Gate on a spike with kill criteria, then dual-plane, then
  per-consumer cutover, then event-based soak, then delete** — the
  mesh-v2 recipe held a second time. Every phase left the system
  working; nothing was rolled back. The soak exit was event coverage
  (one re-seal, one reboot, one remote-media session), not a calendar.
- **Tried: the cluster endpoint on the mesh (mesh-v2's step).**
  Reversed at P2.5 — k8s is IP-native and leaves the mesh onto
  declared static LAN addresses; invariant 4's accepted wart closed
  instead of being ported. Cost: an SA-issuer rotation that bounced 14
  control-loop pods (`etzl`), and a router DHCP pool we deliberately
  do not edit (`ebis`).
- Ruled-out alternatives that an ADR now records are pruned from
  here (2026-10-04): the factory schematic (ADR-0023), the iroh
  sidecar (ADR-0021), TCP bridges (ADR-0025; SOCKS/PAC was considered
  and never built), receiver-side policy tables (ADR-0017), the
  ephemeral policy overlay (ADR-0014's 2026-09-20 revision, `ri3b`),
  and n0's relays / QAD (ADR-0022).
- **Not proven on the new plane:** 4K playback / throughput through
  the relay (only P0.2 spike figures), and the parents' TV in the
  field (`4te`). The nebula-era measurements live in ADR-0006.

## Mesh v3 P0.2 — Android (2026-09-16)

- 2026-09-16 — Tried measuring the ≥ 80 Mbps throughput check with
  owner, phone and Mac away from the home LAN. Ruled out: with QAD off
  (ADR-0022) neither side learns a public `ip:port`, so no WAN punch is
  attempted and every session is the fly relay (~50–75 Mbps to a
  phone). Landed on: relay figure recorded as a relay measurement;
  LAN-direct measured at home the same evening on the phone (97 Mbps
  avg, PASS) — the Shield was not needed for the bar and gets its turn
  in the parents'-TV deployment (`4te`).
- 2026-09-16 — Suspected iroh cannot enumerate interfaces inside an
  Android app (netlink restrictions ≥ API 30) and plumbed
  `LinkProperties → AddExternalAddr`. Ruled out as the cause: iroh
  listed Wi-Fi, cellular and tun addresses itself on Android 13. The
  plumbing stays as belt-and-braces; the empty `peer-direct` on the
  node was "nothing validated", not "nothing advertised".
<!-- 2026-09-16: §P0.1 (relay) and §P0.3 (Talos extension) pruned —
     resolved by ADR-0022 and ADR-0023. 2026-10-04: §P0.2's QAD-on-the-
     scratch-relay (ADR-0022, `0pq`), w1-stand-in (spike-only, stale) and
     cp1-install-image (ADR-0023) entries pruned. Recover from git
     history if needed. -->

## Unattended Windows guest on KubeVirt (2026-08-11→14)

- 2026-08-12 — Tried scripting the "Press any key to boot from CD" EFI
  prompt with a VNC keypress (vncdotool, reinstall script v1). Ruled
  out: timing window, requires VNC reachability from the operator's
  machine, not derivable in-cluster. Landed on: repack the ISO with
  Microsoft's own `efisys_noprompt.bin` as the El Torito EFI entry —
  the prompt never exists, reinstall becomes a pure API act.
- 2026-08-13 — Repack v1 extracted the ISO with xorriso. Ruled out: the
  stock ISO is UDF-bridge and the ISO9660/Joliet view xorriso reads
  cannot represent the >4GB `install.wim` — extraction died partway.
  Landed on: 7z extracts the UDF layer; xorriso stays as the rebuilder.
- 2026-08-12 — containerDisk delivery of the ISO via the ImageVolume
  path ruled out: needs k8s ≥1.35 (kubevirt#17460); feature gate
  disabled, ISO delivered by CDI DataVolume import instead.
- 2026-08-11 — Block-mode system disk ruled out: CDI's importer runs
  non-root and cannot open the raw device on a Block-mode Longhorn
  volume. Filesystem mode; revisit only alongside the virtio switch.

## Mesh v3 P2.2 — hub re-learning members after its own restart (2026-09-20)

- 2026-09-20 — Considered the node watching its **home-relay
  connection** (`iroh-ffi` `WatchHomeRelay`) as the "hub died" signal:
  the relay is the hub process's child, so a redeploy restarts it.
  Ruled out by spike: the 1.1.0 binding's `watch_*` methods are sync
  fns that `spawn` outside the tokio runtime (panic: "no reactor
  running", `watch.rs:85`) *and* map `RelayStatus` to `url()` only,
  dropping `is_connected()`; `Addr().RelayUrl()` never blinks across a
  relay restart either. Fixing needs a nix patch + Go regen. Landed
  on: the pooled QUIC connection the beat leaves — iroh keep-alives
  it (5 s), `Closed()` fires 32 s after the hub is SIGKILLed (child-
  process probe, relay up or down). Decision `z2go`.
- 2026-09-20 — Considered persisting the hub's witnessed-member cache
  on a fly volume, a shorter `DefaultBeat`, and the relay access hook
  (`5gz`) reporting connected NodeIds. Ruled out: fungibility (`gar`)
  / brute force / ids-not-names respectively. `pu9q`'s rejections
  (short `/.well-known` polling, hub push channel) carry over; the one
  poll admitted is against a *sealed* hub, bounded to the sealed
  window.

## Mesh v3 P2.1 — admin CLI paths on the tun (2026-09-19)

- 2026-09-19 — Considered `nodes: [cp1]` / `-n cp1.mesh.internal` /
  `-n 127.0.0.1` for talosconfig. Ruled out from Talos source: apid on
  a control plane dials every `-n` target as `<target>:50000` with SNI
  (never local), so the target must be self-resolvable *and* a SAN —
  only the hostname is. Considered pinning `hostname: cp1` live.
  Ruled out: renames the k8s Node on the only control plane and
  orphans Longhorn's single-replica volumes bound to `talos-wu6-eib`
  (`t7b2` at reinstall). Landed on: the generated hostname, honestly.
- 2026-09-19 — Considered leaving `nodes:` empty so the endpoint is
  the node. Ruled out: talosctl refuses nearly every command without
  nodes.
- 2026-09-19 — Considered `apply` dialing each node by
  `<name>.mesh.internal`. Ruled out: needs every node on the identity
  plane (w1 is not). Landed on: the control plane's mesh name as the
  endpoint, `-n <hostname>` proxied by apid via `resolveMemberNames`
  — the talosconfig shape.
- 2026-09-19 (later, `qb5q`) — **The constraint behind the `apply`
  ruling above has lifted**: w1 now runs the agent, so every node is
  on the identity plane and per-node `<name>.mesh.internal` dialing is
  viable. Not re-opened — the apid-proxy shape still has the smaller
  blast radius (one endpoint, works for any future agentless node, and
  matches talosconfig) — but the "ruled out" reason is no longer the
  reason. Re-read this before assuming the option is closed.
- 2026-09-19 — Considered putting the hub in the name map so
  `hub.mesh.internal` resolves like a member. Ruled out: the map is
  witnessed member certs and the hub holds none; a synthetic entry
  would make the Issuer a member of its own network. Landed on: the
  daemon resolves `nodeagent.HubName` from the hub record it already
  keeps for the beat.

## Mesh v3 P2.4 — the app's build host (2026-09-20)

- 2026-09-20 — Considered keeping the Android APK in CI now that the
  app links iroh. Ruled out for now: the AAR needs
  `libiroh_ffi.a` for `aarch64-linux-android`, and that build is impure
  (unfree NDK) and ~1 h cold — a stock runner would pay it on every
  run. Landed on: build on the NixOS box (`android/shell.nix`),
  `android/publish.sh` to the same rolling release, workflow
  dispatch-only. Revisit if the cross build can be pushed to a binary
  cache CI can read — the rest of the workflow (gradle, release upload)
  still works as written.
- 2026-09-20 — Considered adopting the P0.2 spike's `iroh-go/mobile`
  package as the app's core (it already did netstack + fake IP + iroh).
  Ruled out: it is a one-peer spike with no certs, no name map and its
  own copy of the fake-IP dialect. Landed on: the app binds
  `config-server/mobile` over the same `nodeagent` + `meshtun` the
  desktop daemon runs, so there is one zone rule and one pool; the
  spike package is superseded and can be deleted.
## In-cluster gateway statefulness (2026-10-01)

- 2026-10-01 — Considered an ephemeral-key in-cluster gateway (no
  PVC, fresh key + headless re-enrollment on every reschedule) to end
  the RWO-volume node pin (`9l67` slice 3). Ruled out (decision
  `nfmt`): the two things that made the stateful gateway hurt were
  fixed elsewhere — member runway 3.5 d → 90 d (`5hek`) and Longhorn
  never releasing a dead node's volume (`nodeDownPodDeletionPolicy=
  delete-both`) — leaving ~30–60 s of `*.gw` downtime per node loss,
  which is accepted. Invariant 2's `359.9.3` placement stands. Revisit
  only if gateway failover must be sub-10 s or if the gateway becomes
  multi-replica (then the per-pod key question returns as `4ze8`'s).

## Interrupting a blocked stream read from Go (2026-10-03, `vzbf`)

- 2026-10-03 — Tried `RecvStream.Stop` from `Raw.Close` to unblock a
  concurrent `Read`. Ruled out: iroh-ffi 1.1.0 holds one tokio
  `Mutex` across `read().await` and `stop()`, so `Stop` queues behind
  the read it is meant to end (deadlock). uniffi's
  `rust_future_cancel` is not emitted by uniffi-bindgen-go either.
  Landed on: never abort a direction with a call in flight; reset the
  idle send side so the peer ends the stream; destroy by whichever of
  `Close`/last-call is later (`c4a6414`). Real cancellation is an
  iroh-ffi patch (`vh6e`).

## Sonarr/Radarr through Jackett (2026-10-03)

- Tried Jackett's `/api/v2.0/indexers/all/results/torznab/` as one
  Torznab entry. Ruled out: Sonarr v4 and Radarr reject it by name
  ("please add indexers individually"). Landed on one entry per
  Jackett indexer id, the list shared via `jackett-config`.
- Probed 11 public trackers from the cluster. 1337x and eztv: Cloudflare
  challenge, needs FlareSolverr. yts, bitsearch: redirect to a new
  domain. nyaasi, therarbg: error/403. limetorrents, torrentproject2,
  torrentdownloads: 0 TV results. Landed on thepiratebay (apibay) and
  knaben (meta-search). Re-probe before adding others; they rot.

## Agent workspaces (2026-10-11)

Ruled-out alternatives for the git credential, the result channel,
the session store, the ingest path, sharing, and Forgejo's auth posture
moved into ADR-0037 (Accepted 2026-10-11) when it landed, per this file's
pruning rule (see the 2026-10-04 note above).

## Spike round 2026-10-06 — app seam, HTTPS, agents

Three memos (`docs/spikes/`), rulings on the beads. Strategy-level
dead ends so they are not re-walked (the app-seam entry — bare header
vs signed token — moved into ADR-0032 when it was accepted; the
agent-runtime entries — ax, kagent, gVisor, Firecracker — into
ADR-0035):

- 2026-10-06 — Considered **a wallet-rooted mesh CA** for HTTPS on
  `*.gw.mesh.internal` (the deferred `goals.md` line since 07-31).
  Ruled out both ways: a seed-derived CA key contradicts ADR-0018 ("the
  seed is never a signing key"); a `speak-as` ephemeral-key CA rotates
  the trust-store root every hub redeploy. Also: the member's Ed25519
  key cannot be a browser TLS leaf; nginx/per-app termination loses
  ADR-0026's header injection. Landed on: nothing until an app forces
  it, then **device-local termination + name-constrained per-device CA**
  (the daemon that already fakes DNS/IPs fakes the server too).

## win2k25 idle signal for auto-stop (2026-10-22, `f0jl`)

Pinned: the guest agent's `userlist` subresource
(`subresources.kubevirt.io … /virtualmachineinstances/win2k25/userlist`)
empty for N minutes, **plus** a Windows disconnect limit
(`MaxDisconnectionTime`, `win2k25-provision.yaml`) so a session nobody
is connected to is logged off after M minutes and the list actually
empties. Verified 2026-10-22: `userlist` reports a session three days
old with no RDP connection live — without the Windows limit it never
goes empty. Covers Guacamole, `xfreerdp` over the raw `rdp` facet and
the console alike.

- **Ruled out: counting Guacamole tunnels in a front proxy.** Blind
  to the raw `rdp` facet (`xfreerdp`), so "no tunnel" is not "nobody
  connected". The proxy is still the right shape for the mesh login
  (`5is2`), just not an idle signal.
- **Ruled out: VMI CPU metrics from virt-handler.** No scrape path
  until the observability epic (`xhk3`); and low CPU is not "unused"
  for a desktop anyway.
- **Ruled out: a guest exec probe (`quser`).** KubeVirt exposes no
  guest-exec through the API.
- **Ruled out: hibernate instead of power-off** (Windows power-button
  action = Hibernate, same ACPI signal). A ~10 GiB hiberfil over
  SATA-emulated Longhorn can outlive the grace period and be killed
  mid-write, and resume with a passed-through GPU is the classic
  glitch. Halted is a power-off; the disk persists, the apps do not.

## Guacamole on the mesh login (2026-10-22, `5is2`)

Pinned: a sidecar front proxy (`config-server/guacjson`, the
`jellyfinqc` shape) that intercepts the client's own `POST api/tokens`
and, when the body carries no credentials, verifies `X-Mesh-Token`
and adds a `guacamole-auth-json` `data` blob. The webapp's bundled
JSON extension (`/opt/guacamole/extensions/guacamole-auth-json`,
enabled by `JSON_SECRET_KEY`) does the rest; no login form ever.

- **Ruled out: `guacamole-auth-header` on `X-Mesh-Name`.** The gate
  is at nginx; the Service is reachable from any pod with a forged
  header. `meshtoken` exists for exactly this.
- **Ruled out: OIDC via siwe-oidc.** It is the person gate (wallet
  per login, heavier than today), Guacamole's OpenID extension wants
  the implicit flow, and it still needs a connection backend —
  `user-mapping.xml` only serves users it password-checked itself.
- **Ruled out: a proxy-served landing page writing
  `localStorage.GUAC_AUTH`.** Works, but couples to the client's
  storage format; intercepting the token POST is one hook and no HTML.
- **Ruled out: folding the login into `vmpower`.** Different
  volatility (login vs power); vmpower's no-deps property would go.

## Krea 2 on MAX/Mojo (2026-11-28, `j1kd`)

- Tried a custom Mojo FP8-dequantization elementwise op in place of
  MAX's graph expression. Ruled out as an optimization: identical output
  and time, slower compilation, and the same BF16 weight materialization.
- Tried a scalar shared-memory Mojo GEMM that keeps the full weight FP8.
  It works and halves the measured allocation, but ~953 ms against
  cuBLAS's ~10 ms rules it out as the final kernel. Landed on BF16
  tensor-core MMA over per-tile dequantized weights: ~112 ms, correct in
  the micro-test and two-block DiT, still ~11× behind cuBLAS. Continue
  only with measured pipelining work; do not treat Python→Mojo rewriting
  alone as a speed strategy.
- Optimization pass: `transpose_b` fragment loads and full-thread tile
  copies cut the fused tensor-core projection from 112 ms to 36–38 ms;
  alternative tile sizes and K=64 regressed. Direct FP8 MMA was also
  tried and ruled out (~1.1 s; quantization itself only ~0.2 ms).
  ComfyUI/PyTorch does the projection in 9.2–9.6 ms, and a runtime-weight
  MAX/cuBLAS microbenchmark does it in 11–14 ms with the same 256 MiB
  delta as custom Mojo.
- Full 28-block DiT at 1024² reached after cutting the activation request
  ~40% (BF16 RoPE, BF16 kernel output): 6.41 s per step vs ComfyUI's
  0.95 s/it, so ~6.7× slower end to end. Landing it required the desktop's
  GPU footprint under ~1 GiB, because MAX's pool equals free VRAM at
  startup and the 12.24 GiB of FP8 weights are fully resident. Tried and
  ruled out as the blocker: a MAX-side memory knob (none exists), weight
  paging (VMM reports reclaimable=0). Landed on: MAX has no weight offload,
  which is precisely what ComfyUI uses to fit the same checkpoint.
- NVFP4 continuation: mixed native W4A4 + custom fused W4A16 runs all 28
  blocks at 1024² in 3.21 s with the desktop active and 5.0 GiB left after
  setup. Full-model cosine is 0.993576 against ComfyUI's dynamic-scale
  reference (0.997914 against its unit-scale variant). MAX's native API
  requires a host global scale, so Comfy's computed device scale cannot be
  fed through it; this is a measured numerical limitation, not hidden.
- Tried NVFP4 dequant + cuBLAS for W4A16: 9.6–11.1 ms vs 62 ms fused and
  bit-exact in the projection benchmark, but ruled out for the full model
  because MAX materializes every bound BF16 weight at setup and OOMs.

- 2026-11-29 (`5zih`) — Landed on per-forward dequant + cuBLAS for every
  weight-only projection, reversing the entry above: the OOM came from MAX
  folding weight-only subgraphs into setup, and one never-read runtime input
  on the dequant op stops the folding. 28 blocks at 1024²: 3.21 s -> 0.82 s,
  ComfyUI's DiT forward 0.92 s. Do not resume the fused BF16 kernels for
  speed; they are 5-6x a cuBLAS GEMM and only save the 192 MiB transient.
- 2026-11-29 — Tried the graph's `x @ w.T` on a weight computed in the
  forward. Ruled out: MAX copies the whole weight to transpose it (1.3 ms
  per 100M values). `krea2_matmul_bt` calls MAX's matmul with the transpose
  in the GEMM; bit-identical at 4352 tokens, not at 320.
- 2026-11-29 — Tried sharing one activation quantization between Q/K/V and
  between the MLP's gate/up for the native W4A4 layers. Ruled out: identical
  output, no time change (0.859 vs 0.864 s); MAX already does it or it is
  free.
- 2026-11-29 — Hand-written BF16 arithmetic in a Mojo kernel is not the
  graph's unless the fused multiply-add is spelled out (`a.fma(b, c)`): MAX
  compiles `a*b - c*d` to one rounded product and one FMA, and left to
  contraction the compiler fused the other product in half the outputs.

## MiniMax H3 Image on MAX/Mojo (2026-11-28, `vnb4`)

- Landed on direct signed-INT8 PTX for W4A8. MAX 26.7's `TensorCore` rejects
  INT8 operand loads and has no NVIDIA signed-INT8 `mma` lowering, but explicit
  m16n8k32 fragment loads plus `inlined_assembly` are bit-exact against
  Comfy's INT32 accumulators. This is a viable kernel escape hatch, not a
  reusable MAX primitive.
- Matched Comfy activation quantization only after reproducing both BF16 casts:
  the stored FP32 row scale is rounded to BF16 before division, and the
  quotient is rounded to BF16 before ties-to-even INT8 rounding. Using an FP32
  reciprocal changes about 7% of codes.
- Tried an FP32 rotated-workspace variant to avoid the unfused BF16 rounding
  difference. Ruled out as the default: it was slightly less accurate than
  BF16, while the final BF16 path reaches cosine 0.99999672 on the real
  projection.
- Full custom W4A8 projection is correct but 0.80 ms against Comfy's 0.183 ms.
  Continue with fused decode+MMA (`l5km`); do not scale the current workspace
  design to 50 blocks and call the performance gate passed.
- `l5km` outcome: decoding packed weights directly into B registers (no decoded
  shared/global weight tile) cut the complete projection to 0.27 ms with every
  INT32 accumulator still bit-exact. A scaled BF16 epilogue avoids global INT32
  outputs. This validates the kernel strategy, though Comfy remains faster.
- `qobn` outcome: all 50 blocks and six PDD steps run at 320 tokens in 0.32 s
  versus Comfy's 102.5 ms, with full-model cosine 0.993635 and reference-image
  parity 0.999968. At 4352 tokens (2048² equivalent), the first forward
  requests 18.76 GB and OOMs. Full-resolution work is therefore a new memory
  problem (`3yur`), not a reason to merely free more desktop VRAM.
- `y85j` verified the direct-PTX INT8 path on Ampere as well as Blackwell:
  one projection and two blocks run on both 3070s with bit-exact accumulators.
  The full model still cannot fit their 8 GB cards because MAX has no offload.
  Do not extrapolate GPU timings across devices: the measured three-GPU matrix
  lives in `max-h3/benchmarks/three-gpu.json`.
- 2026-11-29 (`5zih`) — The W4A8 projection kernel is bound by loads, not by
  decode arithmetic or the MMA. Tried, in order: a 256x16 decode table and
  word-wide tile copies with blocking loads (no gain: 1.75 -> 1.79 ms for
  qkv at 320 tokens), `cp.async` double-buffered tiles (-> 0.90 ms), a
  register budget via `nvvm.maxntid` 512 on 256-thread blocks so two blocks
  fit an SM (-> 0.73), XOR-swizzled row-major tiles + `ldmatrix`
  (-> 0.58), scales read before the first output store (-> 0.55). All
  bit-exact. Full 50 blocks: 321 -> 113 ms.
- 2026-11-29 — Ruled out for that kernel, each measured: K-chunk-major shared
  tiles (conflict-free reads, but `cp.async` to scattered destinations costs
  ~0.5 ms); a lane copying whole rows (fewer instructions, 2.4x slower at
  4352 tokens: one cache line per lane); every other tile shape (BM
  64/128/320/384/512, BN 32/128, BK 128) at 320 or at 4352 tokens;
  shifts-and-selects decode instead of table bytes (equal); a second K step
  of weight lookahead (1%, kept); `nvvm.maxnreg` metadata (crashes the Mojo
  compiler) and `maxntid` 768 (spills, 4x slower).
- 2026-11-29 — Tried fusing ConvRot and activation quantization to cut block
  barriers (78 -> 2 per row via warp-private tiles + `syncwarp`). Kept, one
  kernel instead of two, but no faster than the same fusion with barriers:
  the stage is bound by arithmetic per value. A register/shuffle rotation
  without shared memory was costed and not built (more selects than the
  shared-memory butterflies it removes).
- 2026-11-29 — `3yur`'s 18.76 GB request root-caused: per-token AdaLN tensors
  (16 x [tokens, 5376] BF16 per block) depend only on graph inputs, so MAX
  computes all 50 blocks' worth up front. Two Mojo kernels index the block's
  table by token instead; 1280 and 4352 tokens now run (295 ms, 1209 ms;
  Comfy 249 ms, 868 ms) and 320 tokens went 113 -> 104 ms. Cost: the full
  model is no longer bit-identical to the old graph past 14 blocks although
  every op is, in isolation and side by side on real activations. Not pinned
  down; parity against Comfy stays in the same band.
- 2026-11-29 — At 4352 tokens the projection kernel does 1.2e14 MAC/s against
  1.8e14 with loads and decode stubbed out; Comfy's whole forward is 1.39x
  faster there. What is left is activation traffic (each 64-column block
  re-reads its activation tile). Wider blocks need 512 threads and lose more
  to occupancy than they gain; closing the gap needs a different loop
  structure, not more tuning of this one.
- 2026-12-01 — H3 W4A8 on MAX: our INT8 MMA ~170 TOPS vs CUTLASS ~290 was
  the whole 2048² gap. Landed on the community NVFP4 checkpoint instead: MAX's
  native block-scaled matmul runs 480-520 TFLOPS on H3's shapes.
- 2026-12-01 — Tried MAX's `quantize_dynamic_block_scaled` for NVFP4
  activations. Ruled out: needs 256-512 MiB of free pool per launch (OOMs the
  full model at 4352 tokens) and takes the per-tensor scale only as a host
  constant; `F.max` for that scale cost 1-1.6 ms a projection. Own kernels.
- 2026-12-01 — pDMD LoRA into NVFP4: ComfyUI's requantization (new scale +
  stochastic rounding, ~17% weight noise) and RTN of BF16+delta on the
  calibrated scales (the checkpoint's codes are not RTN) both ruled out by
  PSNR against BF16+LoRA; landed on stochastic rounding on the calibrated
  grid. The crosshatch is the LoRA's, not the merge's.
- 2026-12-01 — INT8 attention kernel: occupancy (32/64/128-query blocks),
  ex2.approx, int->float magic, SIMD register arrays, s8 vs u8 P made no
  difference; ldmatrix.x4 + last-tile-only masking did (3.67 -> 3.41 ms);
  Hadamard on Q/K took accuracy 4.1% -> 1.8%.

## Read side for the health archive (2026-12-05, `psv6`)

- 2026-12-05 — Considered Prometheus as the store. Ruled out: 15 d
  retention, and a scrape cannot carry the watch's timestamps (most of
  the archive is backfill).
- 2026-12-05 — Considered VictoriaMetrics in `health` (PromQL, no
  plugin). Ruled out: per-night and per-activity rows fit a metrics
  store badly, and it would serve Grafana only — the owner wants own
  pages too.
- 2026-12-05 — Considered a derived SQLite database beside the archive.
  Paused: decoding all 1334 files and assembling the view takes well
  under a second and ~80 MiB, so the view lives in memory and nothing
  derived is written to the volume. Revisit when a restart is no longer
  cheap or a page needs ad-hoc queries.
- 2026-12-05 — Considered a hand-written FIT decoder to keep the module
  stdlib-only. Ruled out: `muktihari/fit` decodes every stored file with
  CRC checks on; the property was worth less than that.
- 2026-12-05 — Considered the read side as its own Deployment. Ruled
  out: the volume is RWO, a second pod pins it to a node and blocks the
  archive from moving. Sidecar, at the cost of shared pod readiness.
- 2026-12-05 — Landed on: sidecar `health read` → JSON → Grafana
  Infinity datasource, bearer token between them.
