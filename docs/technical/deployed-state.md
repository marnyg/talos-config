# Deployed state

Where the running system stood when last verified. Facts here decay —
each block carries the date it was last confirmed. If you verify or
change something, update the date.

**Rewritten 2026-09-21 (Mesh v3 Phase 4, `359.11.4`)** against the
live system over the identity plane. Nothing nebula-era runs or exists
in the tree; the previous revision of this file (nebula lighthouse,
`10.42/16`, `MESH_CA_PIN`, phase-1 punch/iperf measurements) is in git
history and, where the numbers still matter, in ADR-0006 and
`docs/mesh-v2-nebula.md`.

## Summary — _verified 2026-09-22_

- **One plane.** Members (cp1, w1, nas1, the in-cluster gateway, the
  owner's Mac, phone) are dialed by Ed25519 NodeId over iroh/QUIC; the
  hub on fly is the relay and the issuer; per-request identity reaches
  apps as a header from the gateway. IP survives only as each device's
  own fake-IP zone (`198.18/15`, `*.mesh.internal`).
- **Four nodes since 2026-10-19**: w2 (the former Windows gaming PC,
  GPU + two Longhorn NVMes) joined; moved to another room the same
  evening and **rejoined unattended** on `10.0.0.77` after the cold
  restart.
  Three since 2026-09-22: nas1 (storage) joined; hub runs
  `c33c305` _(2026-09-30: BeatGrantTTL = MemberTTL, `5hek`; `/status`
  gitops row, `9l67`)_.
- **Cluster endpoint is a LAN address** (`https://10.0.0.68:6443`); the
  cluster needs no mesh to be a cluster (invariant 4 unqualified).
- **All four nodes are up** (w1 has been back since before
  2026-10-08 and carries no `out-of-service` taint; verified
  2026-11-18).

## Cluster — _verified 2026-10-08_

- Four nodes _(w2 added 2026-10-19)_, Talos v1.12.6 (kernel 6.18.18),
  k8s v1.32.3, containerd 2.1.6. **One fleet image** declared in all
  four `talos/hardware/*.yaml` and running on every node (rolled w1 →
  nas1 → cp1, 2026-10-08; w2 installed with it):
  `ghcr.io/marnyg/talos-installer:v1.12.6-p0agent-0.1.6-kata@sha256:6e8e77cb…`
  (imager-built, ADR-0023: stock Talos + `iscsi-tools` v0.2.0 +
  `util-linux-tools` 2.41.2 + `kata-containers` 3.26.0 (ADR-0035) +
  `p0agent` 0.1.6 — ships nodeagent `7fb6473`). **Since 2026-11-17 w1
  and w2 run the `-nvidia` variant** (ADR-0049, epic `e6rx`: the same
  plus `nvidia-open-gpu-kernel-modules-lts` and
  `nvidia-container-toolkit-lts` 580.126.20,
  `…-kata-nvidia@sha256:a871cd26…`). Both cards are on the host driver
  and advertised as `nvidia.com/gpu: 1`
  (`k8s/apps/nvidia-device-plugin`): w1's RTX 3070 Mobile serves
  `ai/comfyui-w1`, w2's RTX 3070 `ai/comfyui-w2`, each from a static
  `local` PV (`local-nvme`: `/var/mnt/longhorn/local/comfyui` on the
  node's NVMe xfs, beside Longhorn's data, since 2026-11-18).
  **win2k25 is Halted** and no longer holds w2's card — the vfio/
  passthrough paragraphs below describe the 2026-10-19 state, reachable
  again only through `scripts/gpu-handoff.sh vm`. cp1 and nas1 are
  unchanged. `talosctl get
  extensions` on each node lists exactly those four; `ext-p0agent`
  Running on all three. `RuntimeClass kata` (cloud-hypervisor) applied;
  the `kata-qemu` handler exists on the nodes but is undeclared.
  - **cp1** — control plane, dir `talos/machines/b0-41-6f-15-3b-8f`,
    node name `talos-wu6-eib` (generated; **hostname not pinned**, `t7b2`
    pins it at the next reinstall), **static `10.0.0.68` on `eno1`**
    (`deviceSelector.hardwareAddr`, `dhcp: false`, gw/resolver
    `10.0.0.1`). NodeId `7dd90eb3…`, key on EPHEMERAL at
    `/var/lib/p0agent/key`. Mini-PC; STATE + EPHEMERAL (LUKS2, capped)
    + former `u-media` partition now Longhorn's (322GB).
  - **w1** — worker, dir `talos/machines/0c-37-96-5d-26-c4` (the r8152
    USB dongle's MAC since 2026-10-01, `c4vd`; was the Dell
    pass-through `98-e7-43-11-97-b8` it first provisioned through —
    the box has no wired PCI NIC), node name `w1` (**pinned**),
    **static `10.0.0.71`** on that dongle (selector by the same MAC). NodeId
    `40c9d1ca…`. Alienware x15 R1, i9-11900H, 1TB NVMe: STATE (LUKS2) +
    EPHEMERAL 200GiB (LUKS2) + `u-longhorn` 700GiB (xfs, unencrypted —
    ADR-0004 posture) at `/var/mnt/longhorn`. Beware `sda`, a USB boot
    stick — install disk is pinned. Worker configs take
    `clusters/homelab/worker-{cluster,secrets}.yaml`.
  - **nas1** — worker, the storage node, dir
    `talos/machines/6c-bf-b5-05-51-a8`, node name `nas1` (**pinned**),
    **static `10.0.0.74`** (selector by the directory MAC). NodeId
    `90cf67ec…`, enrolled at first boot (`beat ok`, facets
    `[apid kube-api]`). TerraMaster F4-425 Plus, 4x800MHz / 7.5GiB RAM,
    1.0TB Kingston SNV3S1000G NVMe: STATE 105MB + EPHEMERAL 86GB (both
    LUKS2) + `u-longhorn` **912GB** (xfs, unencrypted — ADR-0004
    posture, same open thread `8e46f3a5`) at `/var/mnt/longhorn`.
    Install disk is `diskSelector: type: nvme` — `sda` is a 2.1GB USB
    "Flash Disk", the same trap w1 has. **Two of four SATA bays filled**
    _(2026-10-04, `lug3`)_: `u-longhorn-1` (wwid
    `naa.5000039eb8db62c2`) and `u-longhorn-2`
    (`naa.5000039eb8db61d8`), TOSHIBA MN10ADA4 4 TB each, xfs,
    unencrypted, at `/var/mnt/longhorn-{1,2}` — selected by **WWID**
    (these report no serial; the `sdX` letters move between boots —
    `sdd`/`sde` when added, `sda`/`sdb` after the 13:55Z reboot, the
    rest of `sd*` being Longhorn's iSCSI volumes), applied live, no
    reboot. The remaining
    two bays follow the same recipe in `patch.yaml`. Longhorn's label
    is `create-default-disk=config` + a `default-disks-config`
    annotation (NVMe tag `nvme`, bays `bulk`) — what a reinstall
    reproduces; the live Node CR got `bulk-1`/`bulk-2` by hand because
    Longhorn reads the annotation only for a node without disks (cp1's
    and w1's `=true` labels are declared in their patches since
    2026-09-22).
    **Both 2.5GbE ports matter**: `:a8` and `:a9` are consecutive, the
    device flow reports `${mac}` from the first (`:a8`) regardless of
    where the cable is, so the cable must stay in `:a8` — see
    `notes.md` 2026-09-22.
    SMBIOS is the OEM placeholder (serial `Default string`, UUID
    `03000200-0400-…-000700080009`), declared in `meta.yaml` with its
    KMS-allowlist caveat; seal/unseal work and no `UNDECLARED` warning
    was raised.
  - **w2** — worker, the GPU node, dir
    `talos/machines/04-42-1a-ed-9d-38` (the onboard RTL8125's MAC —
    the only wired PCI NIC), node name `w2` (**pinned**), **static
    `10.0.0.77`** (selector by the directory MAC). Enrolled at first
    boot 2026-10-19 (`beat ok`, member `w2`, groups `[machines]`).
    Komplett build on ASUS TUF GAMING B550-PRO, Ryzen 5 5600X, 48GiB,
    **RTX 3070** (`0000:0b:00.0` `10de:2488` + HDA `.1` `228b`, alone in
    IOMMU group 16) **on vfio-pci** (hardware layer `kernel.modules`,
    live) and **passed through to win2k25** since 2026-10-19 (KubeVirt
    `permittedHostDevices` + `HostDevices` gate; the VM is pinned to w2
    by its `hostDevices`; **8 cores / 24Gi** since the same evening, and
    the transfer share mapped as `T:` for Administrator — answer file
    + applied live). **NVIDIA 617.42 bound in the guest** (provision CD,
    `win2k25-provision.yaml`; audio over RDP + RDP-on-GPU policies set
    by the same script; **reinstall proven end to end 2026-10-19**, 24 min
    hands-off from `scripts/win2k25-reinstall.sh`). IOMMU on, Secure Boot **off** (set in the BIOS at
    install; the imager build has no signed-UKI path).
    **Three NVMes**, install pinned by model (`hardware/asus-tuf-b550-pro.yaml`):
    `nvme0n1` KINGSTON SNVS1000G (serial `50026B778475CFE2`) = STATE 105MB +
    EPHEMERAL **998GB** (both LUKS2, no cap — nothing else lives there);
    `u-longhorn` = the whole Corsair MP600 PRO (`nvme2n1`, 1.0TB, serial
    `222879480001310150E8`) and `u-longhorn-1` = the whole Force MP510
    (`nvme1n1`, 960GB, serial `20428299000129193081`), xfs, unencrypted
    (same open thread, `9io`), tag `nvme` both — the first node where
    Longhorn's disks are separate from the install disk. Longhorn Node
    CR registered both from the `default-disks-config` annotation
    (913Gi + 877Gi available, Ready+Schedulable). Both data disks
    needed `talosctl wipe disk nvme1n1 nvme2n1` before provisioning
    (Windows GPT leftovers; guides/gotchas.md). SMBIOS UUID
    `60d8741a-5e28-1c4d-70b5-04421aed9d38` is per-unit, declared in
    `meta.yaml`. Relocated 2026-10-19 (shutdown → move → power on):
    rejoined unattended, STATE unsealed, volumes mounted, beat ok.
- **Cluster endpoint `https://10.0.0.68:6443`** _(P2.5, `359.9.5`,
  2026-09-20)_: kube-apiserver SANs `cp1, cp1.mesh.internal,
  talos-wu6-eib, 10.0.0.68, 10.96.0.1` — no overlay address. etcd
  advertises `10.0.0.68:2380/2379` (declared, so `6gq`'s lease-drift
  failure cannot recur). The router's DHCP pool is deliberately not
  edited (decision `ebis`); a pool collision is accepted risk.
  Changing the endpoint rotated the SA issuer — 14 control-loop pods
  had to be recreated by hand (`etzl` for the runbook). Predecessors:
  DHCP lease → wg0 → nebula `10.42.218.125` → LAN static.
- **Admin access** is over the identity plane from the Mac's
  `irohup -tun` daemon (`talos-mesh`, `/var/lib/talos-mesh/marius-mac.iroh`,
  utun `198.18.0.1`, ADR-0025): `talos/talosconfig` + `kubeconfig`
  (local, gitignored) use `-e cp1.mesh.internal`; **`-n` must be the
  LAN IP** (`-n 10.0.0.68`) — apid resolves `-n` names with the node's
  own resolver, which has no mesh zone (gotchas.md; goes away with
  `t7b2`). `nix run .#apply` reaches both nodes and the hub this way.
  Recovery path: LAN address SANs + owner keys, no hub needed.
- **Service exposure** (ADR-0026): the `gateway` Deployment (ns
  `gateway`, a `nodeagent` member of kind gateway, key + Kit on the
  64Mi RWO PVC `gateway-state`) terminates `ingress-http` and
  reverse-proxies to a ClusterIP-only ingress-nginx (no hostNetwork,
  PSS baseline), injecting `X-Mesh-Node/Name/Groups`; `jellyfin` is a
  raw TCP splice to :8096. **ingress-nginx runs 2 replicas** on
  distinct nodes (required anti-affinity, PDB minAvailable 1,
  `maxUnavailable: 1`) _(2026-09-30, `9l67` slice 2)_. Ingress hosts, all `<svc>.gw.mesh.internal`:
  argocd, auth, oauth2, jellyfin, nzbget, prowlarr, radarr,
  sonarr, transmission. No `*.cp1` names remain. No web NodePorts remain
  (Jellyfin's 30096 and win2k25's RDP 30389 cut 2026-10-04 — a v3 node
  forwards only its own facets, so they were dead doors); only
  transmission's peer ports are NodePorts.
- **Every web UI authenticates against the wallet** _(since
  2026-07-31)_: SIWE→OIDC bridge `auth.gw.mesh.internal` (ns `sso`) is
  the only IdP — ArgoCD native OIDC (local `admin` = break-glass), the
  five media UIs behind oauth2-proxy `auth_request`, Jellyfin via
  jellyfin-plugin-sso (local login kept for the TV). A bridge restart
  rotates the JWKS — re-sign, nothing lost. Known gap: the bridge
  hardcodes `groups: ["admins"]` (`5kh`). **oauth2-proxy runs 2
  replicas** on distinct nodes (anti-affinity, PDB, `maxUnavailable:
  1`; cookie-backed sessions make it replica-safe); **siwe-oidc is 1
  replica by design** (per-pod signing key and auth codes, `4ze8`)
  with 30 s unreachable/not-ready tolerations so it fails over in
  about a minute _(2026-09-30, `9l67` slice 2)_.
- **Browser RDP to the Windows guest** _(2026-10-22, `ey3a`)_: ns
  `guacamole` (PSS `restricted`, both upstream images rootless — guacd
  uid 1000, webapp 1001), Deployment `guacd` (FreeRDP; dials
  `win2k25-rdp.vms.svc.cluster.local:3389`, so the guest and the raw
  `rdp` facet are untouched) + Deployment `guacamole` (Tomcat, app at
  `/guacamole/`) **with the `guacjson` front sidecar** _(2026-10-22,
  `5is2`, ADR-0045; `config-server/guacjson`,
  `ghcr.io/marnyg/guacjson`)_: the Service lands on the sidecar, which
  signs the device into the webapp by adding a `guacamole-auth-json`
  blob to the client's own credential-less `POST api/tokens` after
  verifying `X-Mesh-Token` (pinned gateway id, group `admins`). The
  device name is the Guacamole user; no login form, no user list.
  Secrets: sealed `guacamole-auth` {`json-secret-key` both
  containers, `guest-password` sidecar}; RDP parameters are `-param`
  args in the manifest. Ingress `guac.gw.mesh.internal` behind the
  default admins gate (`k8s/apps/guacamole/bootstrap.md`). **http only**: ADR-0033's `:443`
  front has no Upgrade path, so the tunnel cannot be `wss`; the
  gateway's `ConnMaxAge` cuts a session at 1 h. Verified live
  (2026-10-22): a real browser session through gateway → nginx → Tomcat
  → guacd, NLA to Server 2025, audio. Guacamole's IP ban is off
  (`BAN_ENABLED=false`): every device arrives as the gateway's address,
  so it could only lock all of them out together.
- **The VM's power switch** _(2026-10-22, `f0jl`)_: ns `vmpower`
  (PSS `restricted`), Deployment `vmpower` (`ghcr.io/marnyg/vmpower`,
  stdlib Go, 32Mi) at `win.gw.mesh.internal` behind the default admins
  gate. It patches `spec.runStrategy` (`Always` ⇄ `Halted`) through a
  Role in `vms` that allows **get+patch on `resourceNames: [win2k25]`
  and nothing else** (no list, no delete, nothing cluster-wide —
  verified). This works only because `argocd-cm` carries
  `ignoreDifferences.kubevirt.io_VirtualMachine: /spec/runStrategy`
  **and** the ApplicationSet children sync with
  `RespectIgnoreDifferences=true` (decision `4440`; the pointer alone
  only hides the diff, a sync still applies git's value), i.e. **live
  state for that one field, git for everything else**; deleting both
  restores the 2026-08-11 stance on the next sync. POSTs are refused
  unless they come from the page itself (`Sec-Fetch-Site` + `X-Vmpower`
  — the gate is ambient, so this is the CSRF guard); the action log
  names the device (`X-Mesh-Name`). The VM carries
  `terminationGracePeriodSeconds: 300` so a Stop is an ACPI shutdown
  with room for 24 GiB of dirty pages, not a 30 s kill. Verified: `/state` reports the live VM
  (`Running`/`Always`), the SA's merge-patch is accepted, the gate
  answers 401 without a mesh token. **Not verified: a real stop→start
  cycle** (only a same-value patch — the guest was in use). No idle
  auto-stop: the signal for "nobody is using it" lives outside the pod.
- Media stack pods split across both nodes on Longhorn RWX volumes;
  SealedSecrets (`newshosting`, `nzbgeek`) unseal via the
  inlineManifest-provisioned key pair. **Reinstall**:
  [`guides/reinstall.md`](guides/reinstall.md) — label-scoped reset
  only; a plain `talosctl reset` wipes the Longhorn disk.
- **Sovereign-actor provisioner** _(2026-09-29, `0bc.4.6`)_: ns `sap`
  (PSS `restricted`), Deployment `sap-provisioner` (`-driver k8s`,
  image `ghcr.io/marnyg/sap-actors:53b84b4@sha256:f9de434d…`, public
  on GHCR), SA + namespaced Role on `batch/jobs` only, key on the 16Mi
  RWO PVC `sap-provisioner-state`. Actor id `ed:9c3ae5ec…`; one
  `-customer`, the owner's laptop parent `ed:79547a96…` (key
  `~/.sap-parent/key`). Children run as Jobs in `sap`; none live
  between runs. Egress only (fly relay); no Service. Image since
  2026-09-29 (`0bc.6`): `47bae97@sha256:879d6580…`, and the flag
  `-lighthouse=ed:5cad808a…`.
- **Moved to the protocol network** _(2026-11-28, `ssau`, commit
  `f78ce49`)_: `sap-provisioner` and `sap-parent` run sap-actors
  `4abc46f@sha256:a6521da7…`, home on `https://marnyg-sap-net.fly.dev`
  and find each other at lighthouse `ed:0db45a…1615` (both logged
  `#publish ok` / `#lookup ok` within a second of start). `sap-parent`
  has `-relay-id` = that id, so children (sandbox-agent
  `@sha256:c361cb27…`, also pinned in `sandbox/agent.yaml`) are born
  through the gate — first real one 2026-11-28 (session `4d42d6b6`,
  settled; the gate's beat log counted its presentations). Child image
  now `@sha256:feb83bdc…` (`67b2694`). The entry below is
  history: `sap-lighthouse` is retired — Application gone, PV
  `pvc-616c6108…` `Released` (Retain) with its key, Longhorn volume
  detached, kept.
- **The agent split** _(2026-11-29, `oke7`, sap ADR-0013)_:
  `sap-parent` runs `ghcr.io/marnyg/agent-parent:3084e60@sha256:cbe41372…`
  (same PVC, same id `ed:96086140…`), `sap-provisioner`
  `sap-actors:3084e60@sha256:24004a8b…`; children are
  `ghcr.io/marnyg/agent-child@sha256:bf09f217…` (`-image` = `-outfit`
  key); `agent.yaml` runs `ghcr.io/marnyg/agent-run@sha256:4eaf9646…`
  (agent-child + batch/tmux). All public on GHCR. First child on it:
  session `0843f6e8`, settled, PR #13.
- ~~**Sovereign-actor lighthouse**~~ _(2026-09-29 → 2026-11-28, `0bc.6`)_: Deployment
  `sap-lighthouse` in `sap` (same image, `command: lighthouse`, 16Mi
  RWO PVC `sap-lighthouse-state`, no SA/RBAC/Service, egress only).
  Actor id `ed:5cad808a3ed6be76…` (full id in the provisioner
  manifest); `-member`: the provisioner `ed:9c3ae5ec…` (publishes
  each beat) and the laptop parent `ed:79547a96…` (looks up). The
  parent finds the provisioner with `spawn -lighthouse <L> 
  -provisioner-id <P>` — nothing is read off a pod. Directory is
  volatile: a restart empties it until the provisioner's next beat
  (≤ 1 min).
- **ArgoCD** _(verified 2026-10-18)_: app of apps (ADR-0040). Root
  `apps` syncs `k8s/clusters/homelab/`; its ApplicationSet `homelab`
  emits `platform-<name>` for each of the 37 `k8s/apps/<name>`
  directories; 6 nested Helm Applications (longhorn, ingress-nginx,
  kube-prometheus-stack, loki, alloy, metrics-server). All 44 in
  AppProject `platform`, Synced/Healthy at `8045820`; `default` is
  emptied. `argocd-application-controller` is pinned to the control
  plane (`k8s/apps/argocd/controller-patch.yaml`). The hub's `/status`
  **gitops** row reads the root app only over cp1's `kube-api` every
  5 min and warns on a reconcile > 20 min old or a sync op Running
  > 30 min (`config-server/clusterwatch.go`); since `2c2x` (in git,
  not yet on fly) it also lists the namespace's Applications and
  names the child with the oldest Running op / stalest or never
  reconcile, at the same thresholds. Pre-AoA history: the 09-29 hang (op waiting on the
  ghost gateway pod) ended with the w1 taint; 2026-10-17 a
  never-healthy forgejo-runner held the whole tree (`1ova`, now moot).
- **Nix caches + CI** _(verified 2026-10-17; ADR-0039, `kyiy`,
  `0m50`)_: ns `nix-cache` holds a pull-through `nixos-mirror`
  (hostPort 5000 on nas1, `cache.lan` once the router has the record) and Attic
  at `cache.gw.mesh.internal/main` (public, key
  `main:XkJGH65OA/NHub3CozVJL7mIt7uTfqLAVgNoQbUIcHw=`, chunking off,
  Service ClusterIP pinned `10.103.91.1`). ns `forgejo-runner`: one
  host-mode runner `cluster-nix` on w1 (image `b60f951`, PSS baseline,
  nixbld build users, credentials on memory emptyDirs) runs
  `.forgejo/workflows/nix-cache.yml` from `mar/talos-config` on push,
  nightly 03:00 and dispatch (since 2026-10-20, decision `z15k`: all
  86 owner repos live on Forgejo under `mar/` with push mirrors back
  to GitHub, interval 0 + sync-on-commit; the `mirrors/talos-config`
  pull-mirror is gone). Attic holds every x86_64-linux package of this flake and
  the desktop/laptop/wsl toplevels of `marnyg/nixos` (HIT from the Mac,
  run #9). Cold run on a fresh pod about 1.5 h; warm about 1 min.
- Provenance of the image line: 2026-09-15 cp1 first booted an
  imager build (`p0agent` 0.0.3, scratch relay); 2026-09-16 it became
  the declared image (ADR-0023); 2026-09-19/20 w1 followed and both
  moved to 0.1.5 without nebula (P4.1, `359.11.1`); 2026-10-04 all
  three upgraded to 0.1.6 (`9af0`), the reboot doubling as the slot-1
  re-key (`spvd`).

## Mesh (identity plane) — _verified 2026-09-21_

- **Members and kits.** Each member holds a Kit: its member cert
  (`aud` = its NodeId, `cav.name`, `cav.groups`, 90 d) + the beat
  grant for `#renew`/`#bundle` (90 d since `c33c305`; older kits
  re-issue at 90 d on their first renewal) + `invoke` grants compiled
  from `talos/mesh-policy-v3.yaml` (7 d, renewed on the daily beat) +
  its own self-issued `reach-me-at` (1 h). Gateway re-enrolled
  2026-09-30 (same NodeId `ed:45fc82fc…`; image `3f47eff` since
  2026-10-04, `458ad40`). Groups in
  use: `admins`, `machines`, `media`. Enrolled: cp1, w1 (machines,
  auto at boot via single-use token), gateway (headless device flow),
  `marius-mac` (admins), `phone` (Sony XQ-BQ52, 2026-09-20 as media;
  re-enrolled as admins 2026-10-10, same NodeId, so every group-gated
  UI opens on it — and it carries apid/kube-api/rdp grants too).
  Name→NodeId is witnessed from the beat, not compiled (ADR-0024).
- **Paths.** Remote members relay through the hub (ADR-0006/0022),
  except `nixos` ↔ `beelink`, which punch direct (`-direct`, ADR-0055,
  2026-12-22);
  same-LAN members hole-punch direct — phone on home Wi-Fi measured
  LAN-direct to the gateway (`*ip:10.0.0.67`), on 5G `*relay`, HTTP
  200 in 0.10 s (2026-09-20). Throughput/4K playback over the relay is
  **not yet measured** on the new plane (P0.2 spike figures only;
  ADR-0013's TV gate `4te`).
- **Presentation.** `config-server/fakeip` + `meshtun` on every device
  — utun on macOS (`irohup -tun`), `VpnService` fd on Android — answer
  `*.mesh.internal` from the witnessed name map with per-device fake
  IPs in `198.18/15`, split-route only that range, forward all other
  DNS to the underlay. Zone rule: `<svc>.<member>` resolves only when
  `<member>` is a gateway (kind read from `reach-me-at`'s facets).
  Known wart: presentations advertise their own tun address as a
  direct endpoint (`bh74`).
- **Policy.** One recipe, `talos/mesh-policy-v3.yaml` (ADR-0017;
  Nickel contract `verification/nickel/mesh-policy-v3.ncl`): node
  `apid`/`kube-api` for admins + the hub's own `apid` and `kube-api`
  rows; gateway
  `ingress-http` for admins and media, `jellyfin` for media; hub
  `hub-http`. No receiver holds a table; the blocklist is the git list.
- **Client binaries** (`5q33`, P3): phone and TV APK and the gateway
  image are all `3f47eff` (2026-10-04); only the Mac daemon predates
  `600d2d4` — harmless while it holds a kit, fails only at a *new*
  enrollment (the gateway's did, 2026-09-30, until rebuilt).

## Hub on fly — _verified 2026-10-19; relay gate 2026-11-28_

- App `marnyg-talos-config`, region `arn`, one `shared-cpu-1x`/256 MB
  machine (`7817426a194968`), **image
  `registry.fly.io/marnyg-talos-config:3267876`** (nix-built
  `fly/image.nix`: static `config-server -tags iroh` + static
  `iroh-relay` + busybox; `talos/` comes from the signed git tip,
  ADR-0030), deployed 2026-10-19 09:11Z via `HUB_BUILDER=mar@nixos
  fly/deploy.sh` from the laptop and unsealed by the owner at 09:11:30Z
  with both signatures (`speak-as` + `MasterMessage`). Ships: receiver-
  held **pins** (protocol ADR-0010/0011 — trivial `{root}, k=1` for the
  one admin address and every member's Kit identity; `#bundle` carries
  an empty `rotations`) **with the durable copy from git**
  (`talos/pins/eth-0xf568….json`, `d0o0`: read on every served tip,
  a rotation by commit re-seals the identity; no `git: pins:` error on
  the first tip = the file loaded). Previous image `341b542`
  (2026-10-16), `protocol/facethttp` + the agent child's
  `#task`/`#steer`/`#abort` (root ADR-0037). Member re-beat observed:
  `marius-mac` renewed onto the new hubkey 11 s after unseal; cp1
  answered auto-bootstrap over the plane at +13 s (2026-10-16). Before
  that `925dc9d` (2026-10-04); first nebula-free image `0e67661`
  (2026-09-20).
- **hubkey `ed:2a812ca5…`** (ephemeral, new on every unseal; was
  `60669a3c…`, before that `a65c301d…`) speaks for `0xf568…9406` (`speak-as` cert,
  groups `admins machines media`, verbs `member invoke`), served at
  `/.well-known/talos-hub/{speak-as,reach-me-at}`. `/sealed` → 200.
  Auto-bootstrap read `etcd-running` off cp1 over the plane 8 s after
  unseal, the hub calling as an ordinary member (`HubMemberName`).
- **Ports** (invariant 5): `http_service` 443→8080 (web + `hub-http`
  facet + the iroh relay child on loopback `:3340`, proxied by fly's
  TLS, ADR-0022 — `IROH_RELAY_URL=https://marnyg-talos-config.fly.dev`);
  `tcp/8443` → 8081 for KMS disk unseal (`KMS_ADVERTISE`). **No UDP.**
  The dedicated IPv4 `213.188.219.215` stays only because fly's shared
  v4 carries 80/443 alone and KMS is on 8443 (`os8s` to fold it).
  `auto_stop_machines = "stop"`, `min_machines_running = 1`.
- `fly secrets list` is **empty**. Everything derives from the two
  unseal signatures: the ephemeral hubkey's authority (`speak-as`),
  KMS seal keys, recovery passphrases, and the age identity that
  decrypts `clusters/**/*.age` into tmpfs (`masterderive`). A wrong
  wallet fails at the age decrypt (no CA pin any more). Public age
  recipient committed at `talos/age-recipient.txt`; the SSH key remains
  a break-glass recipient. An unseal that cannot decrypt fails loudly.
- The relay runs while the hub is sealed (it holds no key). **Its
  member gate enforces since 2026-11-28** (`e7f0`, image
  `56e1c9b-dirty` — the `-dirty` an unrelated uncommitted file;
  `RELAY_GATE=enforce` in `fly.toml`), unsealed by the owner 18:50:35Z.
  Once warm (unsealed, ≥ 1 witnessed member, 5 min after start) only
  the witnessed, non-blocklisted members and the hub itself may connect;
  open while cold. Checked live 18:55:42Z: a throwaway key was refused
  (`relay access: denied ed:0022… (gated (11 members))`), no member was.
  Back to `observe` is a deploy (and an unseal).
  **On `observe` since 2026-12-22** (`c374e00`): it had locked out a Mac
  that slept through a deploy (ADR-0056).

## Protocol network on fly — _verified 2026-11-28_

Root ADR-0051 / protocol ADR-0012: the sovereign-actor network's own
public surface, independent of the hub (invariant 5 as amended).

- App `marnyg-sap-net`, region `arn`, one `shared-cpu-1x`/256 MB
  machine (`48e730eae45218`), image `registry.fly.io/marnyg-sap-net:
  16da0e4-dirty` (nix-built `actors/net/image.nix` — in github.com/marnyg/sap since ADR-0052: static
  `lighthouse -tags iroh` + static `iroh-relay` + cacert; the
  `-dirty` is an unrelated uncommitted file at build time), deployed
  with sap's `actors/net/deploy.sh`. Nothing to sign after a deploy.
- **Lighthouse id `ed:0db45a05d9f67676c27caaf31ce2243b52d9f7ee09b50d6e
  8743e21ba2561615`** — the network bundle, with
  `https://marnyg-sap-net.fly.dev` as its relay. Key on volume
  `sap_net_state` (`vol_491p509p32k5yeor`, 1 GB, encrypted, fly's
  daily snapshots); survived the second deploy unchanged.
- Members (fly.toml `[processes]`): the sap-provisioner, the laptop
  parent, the sap-parent — admitted to the relay delegably and
  consented to `#publish`/`#lookup`. **The sap plane homes here since
  2026-11-28** (`ssau`, cluster section): provisioner and parent;
  children once one is spawned.
- Public surface, checked through fly's proxy: `/generate_204` 204,
  every other relay path 404, `POST /relay/admit` 400 on garbage,
  `/relay` 401 without an admitted claim. `TestLiveNetwork` passed
  against it (member, child on a presented chain, newborn on a stamped
  wildcard link, stranger refused, refusal comes back as a verdict).
  Removing a `-member` and redeploying revoked it (checked with a
  throwaway member key, since deleted).
- IPs: shared v4 `66.241.124.230`, v6 `2a09:8280:1::22b:5d6e:0`. No
  dedicated v4, no UDP. Gatus row `sap-net`, no alert yet.

## Disk encryption posture — _decision, closed 2026-07-24_

Slot 0 is the network KMS, slot 1 a derived static passphrase stored in
plaintext META.

- **Slot 0 is live at boot** _(2026-10-04, `spvd`; was "dormant")_:
  the first volume's slot-0 call loses a 2–5 s race to DHCP (`network
  is unreachable`) and slot 1 opens it; the KMS answers for everything
  after, and Talos re-syncs whichever slot it could not verify. A
  volume whose slots all fail is retried every 30 s. Observed on all
  three nodes; proven by re-keying (below).
- **Accepted consequence**: encryption protects against disk
  disposal/RMA only, not against an attacker with the running machine.
- A sealed hub therefore does **not** block reboots — slot 1 boots the
  node unattended. Only provisioning, config refetch and a slot-1
  re-key need an unseal.
- Going KMS-only would first require break-glass tooling for slot-0
  blobs.
- **Slot 1 derives from the UUID on every installed machine**
  _(2026-10-03 rule, 2026-10-04 fleet)_: `RecoveryPassphrase(master,
  uuid)`; `recover -recovery -uuid <uuid>`. The rule: a secret derives
  only from a handle that outlives it; the MAC is the config *selector*
  and a NIC swap renames it (w1, `c4vd`), which rotated the composed
  passphrase unnoticed. The three pre-rule installs were grandfathered
  under `installMAC:` for one day and re-keyed 2026-10-04: two boots
  per node with the hub unsealed (boot A lands the config in META and
  re-keys EPHEMERAL; boot B re-keys STATE via slot 0). `nix run
  .#apply` dry-runs first and refuses an encryption diff without
  `APPLY_REKEY=1`, and a reboot without `APPLY_REBOOT=1`. nas1's UUID
  is the OEM placeholder: a second such box under the same master
  would share its passphrase — owner-local, accepted as the KMS
  allowlist caveat already is.

> Recorded in **ADR-0004**, including the consequence that matters
> most: wipe META before a *machine* (not just a disk) leaves the
> owner's hands, because the slot-1 passphrase travels with it.

## Storage — _verified 2026-07-31; state 2026-10-04_

Longhorn 1.12.0 via ArgoCD (`k8s/apps/longhorn/application.yaml`).
ADR-0011.

- **Disks are opt-in per node** (`createDefaultDiskLabeledNodes: true`),
  only nodes labeled `node.longhorn.io/create-default-disk=true` get
  one — without it Longhorn would put replicas on EPHEMERAL scratch.
  - `w1` — `default-disk-1030500000000` at `/var/mnt/longhorn`, 751GB,
    tag `nvme` _(2026-10-03)_.
  - `talos-wu6-eib` (cp1) — `default-disk-1030400000000`, 322GB (the
    former `u-media` partition, handed over 2026-07-31), tag `nvme`
    _(2026-10-03)_.
  - `nas1` — `default-disk-1030500000000` at `/var/mnt/longhorn`, 911GB,
    tag `nvme`; **`bulk-1`/`bulk-2`** at `/var/mnt/longhorn-{1,2}`,
    3998GB each, tag `bulk` _(2026-10-04)_.
  - Raw: ~1984GB NVMe tier + 7996GB bulk tier; `storageReserved: 0`.
- StorageClasses: `longhorn` (default; RWO, 2 replicas, `Delete`) for
  app state — **users: `gateway-state` (64Mi)**, `sap-*-state`,
  win2k25's volumes; every media app still keeps config on `emptyDir`.
  **Fenced to `diskSelector: nvme`** since 2026-10-03 (`jx78`, chart
  `persistence.defaultDiskSelector`); all cp1/w1/nas1 `/var/mnt/longhorn`
  disks carry the tag, the existing Volume CRs were patched and three
  replicas that had landed on the bays deleted (Longhorn rebuilt them
  on `nvme`; per-replica `evictionRequested` gets cancelled by the node
  controller unless the disk itself is being evicted). `longhorn-bulk` (RWX,
  `Retain`) for `media/{tv,movies,downloads}` is since 2026-10-04 a
  **mirror inside nas1**: 2 replicas, `diskSelector: bulk`, soft node /
  hard disk anti-affinity — one replica per bay, none on w1 (cnb5's
  placement half; the class was deleted+recreated, the Volume CRs
  patched, the w1 replicas evicted). Its **share-managers (NFS
  servers) are pinned to nas1** (`shareManagerNodeSelector`) — the
  scheduler had put all three on w1, so data crossed w1's USB dongle
  twice. Sizes 900/400/200Gi. **Library imported 2026-10-04** from the
  old docker host (10.0.0.11, `~/disks/1TB-old/server`): 368GB tv
  (37 shows) + 98GB movies by rsync through a one-off NodePort pod
  (`scripts/media-import.yaml`, deleted after), ~105MB/s wired; Sonarr's
  29 monitored series re-added by API (246/246 episode files found).
  The old docker media containers are **stopped**, not removed.
- **With w1 off** _(2026-09-30)_: Longhorn node `w1` not ready; the
  three media volumes `faulted` (single replica, on w1 — back when w1
  is); `gateway-state` attached healthy (gateway on nas1), win2k25's
  two volumes attached degraded on cp1. `nodeDownPodDeletionPolicy:
  delete-both-statefulset-and-deployment-pod` since `c33c305`, so the
  next node loss releases RWO volumes without a hand-applied taint.
- Volume mobility was verified 2026-07-31 (write on cp1, read after
  reschedule to w1). `talosctl wipe disk` needs `--drop-partition` to
  actually free a user volume. The chart's `preUpgradeChecker` job is
  disabled (ArgoCD PreSync ordering); chart version pinned exactly.
- **No backup target configured.** Replication is not backup, and
  invariant 2 makes Longhorn's own bookkeeping a backup problem — so a
  cp1 wipe is not yet the routine act `reinstall.md` describes.
