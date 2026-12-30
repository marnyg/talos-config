# Current Focus

<!-- Forward-looking. Replace when focus shifts. Keep to ~20 lines.
     The link between current work and a higher-order goal. -->

**Now:** Build the agent backend designed in ADR-0037. Done: Forgejo
(`ivof.1`), `agent-run.sh -r/-b` (`ivof.2`), driver RuntimeClass +
outfit (`e6pu.1`), and 2026-10-12 the child as an agent (`e6pu.2`:
`protocol/facethttp`, `actors/pirpc`, `#task`/`#steer`/`#abort` with
the `agent-events` uploader, `spawn -prompt` as the stand-in parent), and 2026-10-17 the child
shipped in the `sandbox-agent` image and passed the live acceptance
under kata (provisioner `-runtime-class`/`-outfit`, `e6pu`); 2026-10-18
the git half followed (`e6pu.3`: `#task {repo, ref}` → branch + PR,
pointer on `child_settled`; `e6pu` closed); 2026-10-18 the **parent
actor** itself (`ivof.4`–`ivof.8`: `actors/parent` store + actor side +
web, `cmd/parent`, `k8s/apps/sap-parent`; the child's upload became
resumable on the way) — **live and confirmed** the same day, restart
mid-run included.
**2026-10-22: the task layer** (spike `y8m0`, **ADR-0043 Accepted
2026-10-19**): tasks above sessions, a project's flow of persona-driven
states (`agent|human|children`), one `transition` op, goals as the
frame — built, tested, **deployed 2026-10-22** (`a082862`; PVC snapshot
taken first); retries back off, a provider refusal parks at once
(`1a38490`); **2026-10-19 the first real task ran to a PR** (`kmlg`).
Same day `cmd/sap` (`hp79`) — the terminal client — and reading that
run with it found the worker reading the forge token out of
`/proc/1/environ` (child non-dumpable + flow v2, `87966ea`; token
rotated 2026-10-20, `97rz`). **2026-10-20 the first v2 run**: the worker
behaved, the harness dropped committed work (fixed, `d0f3214`) and the
reviewer never saw the result branch — **decision `m3x4`: one branch
per task**, bounded review bounces (`b8bc661`); the same task then ran
to `ready` with PR 10. Next: merge it (`ready → done`), a real task.
**`bsj` landed 2026-10-20** (ADR-0044): the parent's store is on
`longhorn-encrypted` and in the nightly Tigris backup; a verified
restore is what closes it.
Epic `ivof`. **Side effect:** the relay gate
(`5gz`) is observe-only until sovereign actors have an admission
story (spike `qx5c`). **Detour landed 2026-10-13:** root
rotation (protocol ADR-0010, spike `aja2`; ADR-0011, `d0o0` wires
pins into every receiver) — model + code built, trivial pins
everywhere; **2026-10-19** the durable copy landed (`talos/pins/`,
read on every served tip; a rotation by commit re-seals the hub's
identity) — `d0o0` closes on its deploy.

**Detour 2026-10-16, done:** the workouts tracker (`yz75`) is live and
seeded, and HTTPS over the mesh (ADR-0033, `eu0m`) landed so it
installs as a PWA; 2026-10-21 supersets + warm-up ramp on the live
screen and plates in the display unit (`ne6e`, `63fi`, swarm). What
remains is redeploying and using it (first real session on the phone). **Detour 2026-10-19, done:** Vaultwarden (`l5v8`) at
`vault.gw.mesh.internal` — the first https-only consumer of ADR-0033
beyond the PWA; first account + extension pairing remain. **Detour
2026-10-17, done:** Home Assistant (`k8s/apps/homeassistant`) at
`home.gw.mesh.internal`, which surfaced and fixed the gateway's
WebSocket bug (`o8wd`, `protocol/facethttp` read deadlines); the
discovery question (`b311`) remains. **Detour 2026-10-20, done:**
Audiobookshelf + Chaptarr (`htsj`) on a shared `books` library;
first-run UI setup on both remains. **Detour 2026-10-21, done:** Actual
Budget (`7yzv`) at `budget.gw.mesh.internal`, Vaultwarden posture;
server password + first budget remain. **Detour 2026-10-17, done:**
CI on the cluster (`0m50`, ADR-0039 Accepted): a Forgejo runner feeds
Attic with this flake and the NixOS systems; pointing the machines'
nix.conf at it remains. **Detour 2026-10-18, done:** the observability
stack recorded (ADR-0041) and pages wired to a self-hosted ntfy over
the mesh (ADR-0042, `88uq`); the phone subscription and the first
real page remain. **Detour 2026-10-19, done:** the Windows PC is
node `w2` (`dsuj`: RTX 3070 host, two whole-NVMe Longhorn disks) and
the same evening **the GPU is passed through to win2k25** (KubeVirt
1.9.1) with the NVIDIA driver and RDP audio provisioned by a CD-borne
script; the VM↔AI-pod hand-off and the CP question stay on the spike. **Detour 2026-10-24, done:** the tasks app (`3vp0`) at
`tasks.gw.mesh.internal` — ECS-shaped, event-sourced, five views;
its own sub-scope `tasks/docs/` with ADR-0001 Proposed; 2026-11-05
tags + scope (`p0i9`: tags are core data, scope is a cookie, every
view narrows). Using it is what remains. Back to the line above.

**Detour 2026-11-07/08, done:** Syncthing over the mesh (`7lxt`,
ADR-0046 — the cluster as the always-on peer of a ~30 GB sync set on
the new `longhorn-bulk-encrypted` class; desktop + Mac paired, phone
pending its APK) and, forced by it, the facet vocabulary out of the
binaries (ADR-0047/0048: a new facet is a recipe row + a `-forward`
arg; `m6xc` closed).

**Detour 2026-11-17/18, done:** image/video generation on own GPUs
(epic `e6rx`, ADR-0049) — ComfyUI with Krea 2 and MiniMax H3 on the
desktop, w1 and w2 (win2k25 Halted, both cluster cards on the host
driver), benchmarked; guide `technical/guides/comfyui.md`. Using it is
what remains. No goal in `goals.md` names this: it is a
personal-projects workload riding the cluster, not a step toward the
protocol.
2026-11-30/12-01 on the same detour: H3 Image on MAX/Mojo at ComfyUI
speed (`e6rx.10`: NVFP4, 2-step pDMD, INT8 attention; `max-h3/README.md`).
2026-12-08: the MAX ports take an image: Qwen-Image 2.1 edits in the
playground (`e6rx.16`-`.19`); H3 Image edit, Krea 2 style reference and
the H3 video spike are open (`e6rx.20`, `.21`, `.23`).

**Detour 2026-12-20, done:** Excalidraw (`oupr`) at
`draw.gw.mesh.internal` — our build of upstream as a patch series
(ADR-0054) with a store and the official relay; collaboration, share
links, presentations, nothing leaves the origin. A personal workload
riding the cluster, not a goal.

**Detour 2026-12-13:** the bank record (spike `z7jp`) — SpareBank 1's
personal API into an append-only log (`finance/`) with a read side for
Grafana and DuckDB. Dashboard and a push into Actual remain. A personal
workload riding the cluster, not a goal.

**Detour 2026-12-13, done:** Open WebUI (`gsl4`) at
`chat.gw.mesh.internal` — LLM chat with OpenRouter's models on the
agents' key, Vaultwarden posture. The first account remains. A
personal workload riding the cluster, not a goal.

**Detour 2026-12-05, done:** the health archive (spike `ujfj`) — the
Garmin watch's FIT files via Gadgetbridge + Syncthing into an
append-only archive (`health/`), and its read side with a Grafana
dashboard (`psv6`). Own pages for sleep and maps remain. Like the
image detour, a personal workload riding the cluster, not a goal.

**Detour 2026-12-15/16, done:** the homeostat (epic `geon`,
`homeostat/`, its ADR-0001 Proposed) at `homeostat.gw.mesh.internal` —
one regulator for household, cluster and code: loops held in bands, a
ledger the owner decides in, models that only propose, the parent
actor as its agent effector. Deployed with every loop in shadow and 16
proposals waiting; deciding them, and the two tokens (parent, Home
Assistant), are what remain. A personal workload riding the cluster,
not a goal — though it is the first thing here that asks the parent
for sessions on its own.

**Detour 2026-12-24, done:** Paperless-ngx (`htov`) at
`paperless.gw.mesh.internal` — the document archive, OCR in Norwegian
+ English, Vaultwarden posture (admins gate + its own login), SQLite
and the files on one encrypted, backed-up volume. First account and a
way in for scans (consume folder, phone app) remain.

**Detour 2026-12-30, done:** YT Zero at `yt.gw.mesh.internal` —
YouTube subscriptions as an inbox, upstream image, admins gate.
Switching on its own login and subscribing to channels remain. A
personal workload riding the cluster, not a goal.

**Detour 2026-12-30, done:** twitchsen (`ptsz`) at
`twitch.gw.mesh.internal` — Twitch streams and chat without the Twitch
page, upstream image, the admins gate as its only login, the video
relayed by the pod. Following channels remains. Likewise not a goal.

**Detour 2026-12-30, done:** FreshRSS (`f3tr`) at
`rss.gw.mesh.internal` — the feed reader, upstream image non-root,
Vaultwarden posture, sqlite on an encrypted, backed-up volume. Running
its installer (the first account) and subscribing remain. Likewise not
a goal.

**Opened 2026-11-28:** the protocol network as its own public surface
(spike `k7sd`, ADR-0051 Proposed) — `iroh-relay` + `cmd/lighthouse`
in their own fly app, off the hub and off the cluster, so an agent can
use the protocol with no talos anywhere. Invariant 5 amended; only the
cross-relay dial is measured. Next: admission (`qx5c`), then build.

**Toward goal:** "Sovereign-actor protocol at the center" (`goals.md`)
— the parent is the first long-lived actor that spawns children for
real work, and the first with a durable datastore of its own; it is
the N=2 consumer the protocol needs. Budget stays the open gap until
M5 (`0bc.5`).

**Out of scope:** migrating beads into the task layer (`hp79` first);
per-project credentials; `tools[]` on `#task`; kagent/ax (decision `6d0u`); volumes on the lease
(`264f`, until a spawned consumer); Forgejo deploy keys per child (the
per-repo endgame); SSH to Forgejo; `sap new` and token revocation for
the CLI; NetworkPolicy for the sandbox; a second
control plane (`bhui`, `dsuj`); KMS onto 443 (`os8s`).
