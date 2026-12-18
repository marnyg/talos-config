# Eight failures of the talos deployment, walked one at a time
> Method: failure walk — for each failure ask "what happens when …", then trace what keeps working, what stops and after which timer, what a human must do, and what test or model covers it. Scope: hub restart (sealed), relay down, lighthouse down, a key lost, clock rolled back, stale pin, unsigned git tip, gateway down. Read against talos-config a82bdbe and sap 9f064ec.

## Method

For each failure I fixed the starting state ("everything healthy, then X") and
followed the code paths that touch X. I asked four questions each time:

1. What keeps working, and why (which code or which property makes it so)?
2. What stops, and after how long? I looked for the constant or lifetime that
   sets the clock.
3. What must a human do: nothing, one wallet signature, a deploy, a re-enroll,
   or a reinstall?
4. What evidence exists: a Go test, a Quint model, a live incident in the docs,
   or nothing?

What this method can show: the order in which things break, the timers that set
that order, and where the expensive human acts are. It also shows which
failures have never been exercised. Because each failure is walked from start
to end, combined failures show up as well (restart plus unsigned tip, clock
rollback plus agent restart).

What it cannot show: whether the live system matches the code. I made no call to
fly, the cluster or the network. I did not run the iroh-tagged suites. It
also covers only failures that someone thought to name. An unnamed failure
(Longhorn quorum, ArgoCD wedged, DNS) appears only where it crosses one of
the eight. It explains the protocol's mechanisms only as far as a failure
needs them; the neighbouring explorations cover those.

"Stale pin" has more than one reading in this repo (image digest pins, go.mod
tags, `cert.Pin`). I read it as `cert.Pin`, the verifier's commitment to an
identity's root, because the brief points at `sap:protocol/cert/rotation.go:26`.

Timers used throughout (all from code):

| Constant | Value | Where |
|---|---|---|
| `GrantTTL` (compiled invoke grants, hub reach-me-at) | 7 d | `config-server/policy/policy.go:49` |
| `MemberTTL` | 90 d | `config-server/issuer/issuer.go:56` |
| `BeatGrantTTL` (authorises `#renew`) | = `MemberTTL` | `config-server/issuer/issuer.go:70` |
| `SpeakAsTTL` (one unseal) | 120 d | `config-server/issuer/issuer.go:54` |
| `NagBefore` (the hub self-seals below this) | 30 d | `config-server/issuer/issuer.go:75` |
| `DefaultBeat` (member beat) | 6 h | `config-server/nodeagent/agent.go:80` |
| `DefaultMinRebeat` (flat poll of a sealed hub) | 1 min | `config-server/nodeagent/agent.go:83` |
| member/beat-grant renewal | at ½ life | `config-server/nodeagent/agent.go:735` |
| `ConsentTTL` (a member's own root consent) | 24 h, re-signed every beat attempt | `config-server/nodeagent/agent.go:82` |
| `relayColdWindow` | 5 min from hub process start | `config-server/relayadmit.go:18` |
| relay child restart backoff | 1 s doubling, capped at 32 s | `config-server/relay.go:329` |
| `--git-poll` | 3 min | `config-server/main.go:333` |
| gateway `DefaultConnMaxAge` | 1 h | `config-server/gateway/gateway.go:63` |
| gitops watch poll | 5 min | `config-server/clusterwatch.go:68` |

## 1. Hub restart (sealed)

A deploy, a `fly machine restart` or a crash. The hub holds no key at rest:
"A server restart re-seals" (`config-server/hubseal.go:8`). The hubkey is fresh
random bytes for each process (`config-server/hubseal.go:146`), and the master is nil
until a wallet signs (`config-server/hubseal.go:120`).

**Keeps working**

- Every member↔member path. Verifiers decide from the certs presented to them,
  offline (invariant 2, "git is compiler input, never verifier input"). A member
  keeps its Kit and its last bundle on disk (`config-server/nodeagent/state.go:38`).
- Reboots of cluster nodes. LUKS slot 1 is a static passphrase derived from the master, so
  "A sealed hub does not block reboots"
  (`docs/technical/adrs/0004-disk-encryption-protects-disposal-not-runtime.md:89`).
- The cluster itself. Its endpoint is cp1's LAN address, so cluster membership
  needs no overlay (`docs/desired-state/invariants.md:111`).
- The relay. The child starts with the process and does not depend on the seal
  (`config-server/relay.go:324`). While the hub is sealed the gate is open:
  `Admit` returns "open (cold: hub sealed or nagging)"
  (`config-server/relayadmit.go:85`).
- The protocol network (sap-provisioner, sap-parent and the children). They
  home on `marnyg-sap-net`, which "runs with the hub sealed, redeploying, or
  absent" (`docs/technical/adrs/0051-the-protocol-network-is-its-own-public-surface.md:93`).

**Stops at once**

- Serving `/config` and so all provisioning and reinstall. The handler answers 503
  "sealed: an admin must unseal the hub" (`config-server/main.go:70`).
- KMS. Both Seal and Unseal return `Unavailable` (`config-server/kms.go:70`), and a
  server restart closes the KMS grace window for UUIDs not yet in git
  (`config-server/kms.go:19`). Boots still go through on slot 1 (above).
- `#renew` and `#bundle`. `Serving()` returns `ErrSealed`
  (`config-server/issuer/issuer.go:385`), and the renew wrapper checks it first
  (`config-server/issuer/issuer.go:158`). Enrollment stops too: `Mint` checks
  `Serving()` (`config-server/issuer/issuer.go:420`).
- `/.well-known/talos-hub/speak-as` answers 503 (`config-server/hubseal.go:615`).
- The name map. It is empty until each member beats again; the gotchas give "up to 6 h"
  for that (`docs/technical/guides/gotchas.md:402`). Members keep their own
  last map, so this affects new lookups only.
- The gitops/storage rows on `/status`. The watch "only runs while the hub is
  unsealed" (`docs/technical/adrs/0027-hub-watches-gitops-liveness-over-kube-api.md:66`).
- A volatile git-ref override (an experiment branch) falls back to `main`
  (`config-server/gitsync.go:12`).

**Stops later (starvation clock)**

The clock that matters is hours since the last beat this member got served. It
is not "how long the hub was sealed" (`verification/quint/runway.qnt:40`).

| Class | Lost after | Source |
|---|---|---|
| compiled invoke grants (member→member access) | 7 d − one beat interval: ≈ 6 d 18 h in code (6 h beat); 6 d in the model, which assumes a 24 h poll | `config-server/policy/policy.go:49`, `verification/quint/runway.qnt:143` |
| member cert + beat grant | ≥ 30 d is the promise; the code renews at ½ life, so ≈ 45 d | `verification/quint/runway.qnt:144`, `config-server/nodeagent/agent.go:735` |
| the process itself, if nobody restarts it | self-seals 90 d after the unseal (`SpeakAsTTL − NagBefore`) | `config-server/issuer/issuer.go:390` |

Past the member runway, an expired member cert cannot be renewed. Renewal
refuses `Exp <= now` (`sap:protocol/actor/renew.go:159`), so each device needs
one wallet act (`verification/quint/runway.qnt:47`). An agent whose kit has any
expired link (beat grant, member or speak-as) enrolls again instead of
beating (`config-server/nodeagent/agent.go:236`).

**Human act**

- Two signatures at `/status`: the master message and the speak-as proposal for this
  process (`config-server/hubseal.go:21`, `docs/technical/guides/gotchas.md:387`).
- After a missed nag (the speak-as is past 90 d), the order matters. Unseal first, let one
  beat run, then deploy. Doing it the other way round re-enrolls every member
  (`verification/quint/runway.qnt:93`).
- Members find the new hub by themselves. A sealed answer is polled flat at
  `MinRebeat` (`config-server/nodeagent/agent.go:330`), so the first beat lands
  within about a minute of the unseal.

**Evidence:** model and test. `verification/quint/hub.qnt:47` checks that
`deploy`, allowed in every state, leaves no ephemeral state behind.
`verification/quint/runway.qnt:422` (`worstCaseTest`) checks the 6 d bound, and
`nagReunsealRecoversTest` / `nagRedeployReenrollsTest` check the order of acts.
Go tests: `config-server/hubseal_test.go:397` (config refused while sealed),
`config-server/kms_test.go:125` (KMS refuses), and
`config-server/issuer/issuer_test.go:534` (the nag seals, re-unseal is fresh).
`config-server/nodeagent_iroh_test.go:599` covers the redeploy end to end,
including a member that slept through it. That last test is behind
`//go:build iroh` (`config-server/nodeagent_iroh_test.go:1`), so plain `go test`
never runs it.

## 2. Relay down

The hub's relay is an `iroh-relay` child behind the hub's 443. The hub is
"relay-only by construction" (`config-server/relayadmit.go:13`).

**Keeps working**

- Every HTTPS surface: config, KMS, unseal, enrollment, `/.well-known`.
  "A relay that keeps dying is logged, not fatal: the hub's other surfaces
  (config, KMS, unseal) do not depend on it" (`config-server/relay.go:324`).
- LAN member↔member paths, which hole-punch direct (invariant 5,
  `docs/desired-state/invariants.md:117`). I infer, without checking, that a
  remote path that has already gone direct survives a short relay outage; iroh
  behaviour is not in this repo.

**Stops**

- At once: every member↔hub beat, because the hub has no direct path. While the child
  is down the proxy answers 503 so clients retry
  (`config-server/relay.go:199`). The child restarts after 1 s, doubling up to
  32 s (`config-server/relay.go:346`). The backoff is never reset after a
  healthy run, so a relay that dies twice a week restarts 32 s late from
  the sixth death on.
- Remote member↔member paths that still need the relay.
- If the outage lasts longer than a beat: the same starvation clock as §1. The
  hub is unsealed but unreachable, which looks the same to a member.

**Restart interacts with the gate.** `RELAY_GATE = "enforce"`
(`fly.toml:38`). The child calls the access hook on every client connect
(`config-server/relay.go:34`), and the hook sees only the NodeId header
(`config-server/relay.go:46`). Once the hub process is older than 5 min, is
serving, and has witnessed at least one member, `Admit` refuses any id
it has not witnessed (`config-server/relayadmit.go:95`). A member is witnessed
only at `Mint` (`config-server/issuer/issuer.go:468`) or on a `#bundle` it
sends (`config-server/issuer/bundle.go:261`), and the witness map dies with the
process (`config-server/issuer/namemap.go:61`).

My inference from this code, not reproduced: take a member that was offline
through a deploy, the unseal and the first beats of the others (a laptop with
its lid shut, a phone off). When it reconnects, the relay refuses it. It cannot
send the `#bundle` that would witness it, so it stays refused until the hub
process restarts or the member re-enrolls. The rule's own comment names this
trap for a freshly deployed hub ("would otherwise lock every remote member out
forever", `config-server/relayadmit.go:16`). The cold conditions (5 min since
start; nobody witnessed) cover the whole fleet, not one late member. A relay-child
restart that comes alone, without a hub restart, has the same effect on every
member that is offline at that moment.

**Human act:** none for a child crash (supervised). For the lock-out above,
my reading is that the owner must restart the hub (then unseal) or re-enroll
the member.

**Evidence:** `config-server/relay_test.go:146` (backend down ⇒ 503) and
`config-server/relayadmit_test.go:21` (the admit rule, table-driven). The
end-to-end relay in the iroh suite runs with a zero hook, so with no gate
(`config-server/hubiroh_test.go:216`). Neither a test nor a model has a late
member meet a warm, enforcing gate.

## 3. Lighthouse down

The talos member plane has no lighthouse. Its "Lighthouse = view over the
Issuer's location cache" (`docs/desired-state/domain-model.md:249`). Members
find each other through the `#bundle` name map. The lighthouse in the
brief is the protocol network's: one fly process that is the
rendezvous actor, the relay and the admission gate together
(`sap:actors/net/fly.toml:7`).

**Keeps working:** all of the talos deployment. That is invariant 5's first rule,
"Nothing on the talos provisioning, recovery or member path may depend on the
protocol network's surface" (`docs/desired-state/invariants.md:130`). The hub
relay's comment says the sap plane moved off it 2026-11-28
(`config-server/relayadmit.go:44`).

**Stops**

- At once: new rendezvous on the sap plane, and its relay, since they are one
  process. sap-parent finds the provisioner only at the lighthouse
  (`k8s/apps/sap-parent/deployment.yaml:24` describes the "#lookup failed"
  first-run state).
- On restart: the directory is volatile (`sap:protocol/lighthouse/lighthouse.go:26`)
  and the gate table empties (`sap:actors/net/fly.toml:7`). Records come back as
  publishers beat. The provisioner publishes every minute
  (`sap:actors/cmd/provisioner/main.go:80`, `sap:actors/cmd/provisioner/main.go:187`)
  with a 10 min record (`sap:actors/cmd/provisioner/main.go:81`), so a
  restart costs at most about a minute of lookups.
- An actor already connected to a peer it found earlier keeps that connection
  only if the connection did not need the relay that died with it (inferred).

**Human act:** none for a restart. Also none on the talos side: invariant 5's
second rule (the protocol surface depends on no hub, cluster or unseal,
`docs/desired-state/invariants.md:132`) means no wallet act is needed.

**Evidence:** `sap:protocol/lighthouse` unit tests cover the directory rules
(they pass, see below). No test or model has the lighthouse restart or go away
while consumers run. The ADR-0051 "Good" line is a design claim.

## 4. A key lost

Four keys matter, and losing each costs something different.

**4a. A member's private key** (`config-server/nodeagent/state.go:32`, kept in
EPHEMERAL, `config-server/nodeagent/state.go:3`). It is the one thing
invariant 1 says is not re-derivable: "**not member private keys**"
(`docs/desired-state/invariants.md:35`).

- Keeps working: everyone else. Addresses and names come from the approved
  name or the MAC, so a new key does not move the member (invariant 1).
- Stops: at once, for that member.
- Human act: a machine re-enrolls by boot token from its served config if the
  hub is unsealed. A device needs a wallet approval. The gateway is a special
  case: its key is on the `gateway-state` PVC (`k8s/apps/gateway/deployment.yaml:14`),
  and its id is pinned in three Deployments that verify its mesh token
  (`k8s/apps/siwe-oidc/deployment.yaml:80`, `k8s/apps/guacamole/deployment.yaml:206`,
  `k8s/apps/jellyfin/deployment.yaml:151`). A lost gateway key is therefore a
  re-enroll in the pod log (`docs/technical/guides/gotchas.md:449`) *plus* a
  commit that changes those three pins.
- Evidence: re-enroll on an expired kit is tested in the iroh suite; the
  gateway re-key path is untested.

**4b. The owner wallet.** The master is HKDF-derived from the wallet's
signature (`config-server/hubseal.go:6`). Everything derives from that master: KMS keys, the
break-glass passphrases, boot tokens and the age identity
(`config-server/hubseal.go:10`). The wallet's pin has one guardian, itself,
with k = 1 (`talos/pins/eth-0xf56863bf40a75dc3c632c17fc65aa2eb06a89406.json:6`,
`talos/pins/eth-0xf56863bf40a75dc3c632c17fc65aa2eb06a89406.json:8`). A rotation
needs k guardian signatures (`sap:protocol/cert/rotation.go:21`), so this
identity cannot rotate without the key it lost.

- Keeps working: everything, until the next hub restart. Then §1 runs with no
  end: grants go at ~6–7 d, membership at 30–45 d. A process that is never
  restarted self-seals at 90 d.
- Stops for good: unseal, so also provisioning, KMS and secrets. Nodes keep booting
  from slot 1 while META is intact, but no one can derive the break-glass
  passphrase again (`docs/technical/adrs/0004-disk-encryption-protects-disposal-not-runtime.md:65`).
- Human act: a new wallet, new pins, a re-encryption of every `.age`, and a
  re-enroll of every member. I found no runbook for this.
- Evidence: untested, unmodelled. `sap:verification/quint/rotation.qnt` models
  guardian rotation, but the deployed pin chose a single guardian.

**4c. The owner ssh key** (`talos/allowed-signers:14`). No new tip verifies,
and the hub keeps serving the last good tree (§7). Rotating the key "is a hub
deploy" (`docs/technical/adrs/0030-hub-serves-talos-from-the-signed-git-tip.md:126`),
because the signers are read once, from the baked tree
(`config-server/gitsync.go:55`). Nothing stops until a config change is
needed. Untested as a failure.

**4d. The hubkey** is lost on every restart by design: that is §1.

## 5. Clock rolled back (and forward)

Every guarantee is `exp > now`, and `now` comes from an unauthenticated
local clock (`docs/desired-state/invariants.md:180`).

**Rollback at a verifier**

- Keeps working: everything honest. The verifier judges with
  `max(local, lw)` (`sap:protocol/clock/mark.go:70`). The advance is uncapped
  (`sap:protocol/clock/mark.go:12`), so a rolled-back clock is lifted back to the
  newest rooted `iat` it has seen. The node agent persists the mark
  (`config-server/nodeagent/state.go:45`, saved at `config-server/nodeagent/agent.go:655`)
  and restores it at start (`config-server/nodeagent/agent.go:222`), so a reboot
  does not reset the defence either.
- What rollback can still resurrect: certs that expired after the verifier's
  last honest contact, which is its own starvation window
  (`sap:verification/quint/clock.qnt:19`).
- Stops, combined with an agent restart: the agent seeds its outbound seq from
  the raw wall clock, `time.Now().UnixMicro()`
  (`config-server/nodeagent/agent.go:228`), not from the mark-lifted clock. The
  hub keeps a high-water mark per sender
  (`sap:protocol/envelope/envelope.go:599`). An agent that restarts with its
  clock behind its last seq is refused as a replay until its clock passes that
  seq or the hub restarts. sap states this as intended: "a rolled-back clock
  only denies" (`sap:protocol/actor/actor.go:187`).
- Human act: fix NTP/RTC (ADR-0019 puts the upper bound on ops).
- Evidence: model `sap:verification/quint/clock.qnt:62` (laws) and test
  `sap:protocol/clock/mark_test.go:148` (`TestRollbackCaught`). Nothing tests the
  replay denial after restart in talos.

**Roll-forward**

- "everything is expired ⇒ the mesh is down"
  (`docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:24`)
  at that verifier, at once. An agent that starts with its clock ahead ignores its
  kit and enrolls again, but keeps the file. A later restart with a correct clock
  loads it (`config-server/nodeagent/agent.go:248`).
- The persisted mark makes it stickier: a mark pushed forward stays forward,
  because `Restore` is monotone (`sap:protocol/clock/mark.go:89`). Rooted certs
  come only from issuers the receiver trusts, so only a lying trusted issuer
  can push it, and the model states that residual.
- Human act: fix the clock; for a pushed mark, delete the `mark` file
  (it is safe to lose by ADR-0019,
  `docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:133`).
- Evidence: `invNoAcceptBeyondLocal` in clock.qnt is documentation only. Nothing
  tests the roll-forward re-enroll path.

The hub's own clock (fly) is not walked here: issuance uses the hub's `now`,
and I found no test or note about a rolled-back hub.

## 6. Stale pin

A verifier's `cert.Pin` lags behind a rotation it has not been shown, or
it still holds a root that the owner has since rotated away.

**At the hub.** Pins are rebuilt from `talos/pins/` on every served tip
(`config-server/hubseal.go:190`). They are also loaded from the baked tree at
construction, before the first git sync (`config-server/hubseal.go:188`), so for
the seconds between process start and the first verified tip the hub's pins
are the image's. When a commit lands a rotation and the held speak-as's issuer
is no longer admitted, the hub re-seals its identity
(`config-server/hubseal.go:247`).

- Keeps working: the master (KMS, config). Only the identity plane seals.
- Stops: at once, beats and enrollment, as in §1 (identity half only).
- Human act: sign a fresh speak-as proposal with the new root.
- Self-healing: a stale baked pin is replaced on the first tip; an unseal in
  that window by a rotated-away root is undone by the re-seal check on the next
  tip.

**At a member.** The hub ships its held rotations in every bundle
(`config-server/issuer/bundle.go:263`). The member folds them into its pin
(`config-server/nodeagent/agent.go:563`) and keeps the bundle on disk. A
member that has not beaten since the rotation still admits the old root. Its
pin is stale for as long as it is starved, which is §1's clock again. Two
verifying rotations from one (epoch, prev) kill the identity at that pin
until it is re-pinned out of band (`sap:protocol/cert/rotation.go:26`). That
case is not "stale" but dead, and the human act is a re-pin.

The equivocation record is "NOT safe-to-lose", which is why the durable copy
lives in git (`config-server/policy/pins.go:5`).

**Evidence:** model and tests. `sap:verification/quint/rotation.qnt:66`
(`invDeadOnlyByRootedEquivocation` and siblings);
`config-server/hubseal_test.go:243` (`TestPinsFromGit`),
`config-server/hubseal_test.go:163` (pin admits at unseal),
`config-server/nodeagent/hubclient_test.go:91` (fold from bundle). The
window when the hub serves baked pins after a restart is not tested.

## 7. Unsigned git tip

Someone pushes a tip that no key in `allowed-signers` signed: a GitHub-UI
merge, or a push with `SKIP_SIGNED=1` past the pre-push hook.

**Keeps working:** the hub keeps serving the last good tree. `Verify` returns
`ErrUnsigned` (`config-server/gitsrc/gitsrc.go:123`), and "Any error leaves Link
untouched" (`config-server/gitsrc/gitsrc.go:340`). Members, KMS and the unseal are
untouched. `/status` warns with the fetch error (`config-server/gitsync.go:187`).

**Stops:** new config. Every newer *signed* commit is stuck behind the unsigned
tip too, because only the tip is verified (`config-server/gitsrc/gitsrc.go:357`);
ancestors are not walked. That covers policy changes, new machines, blocklist
entries and pin rotations.

**Combined with §1.** After a restart the first tree served is the image's
"until the first verified tip, and the fallback forever after"
(`docs/technical/adrs/0030-hub-serves-talos-from-the-signed-git-tip.md:130`,
`config-server/gitsync.go:6`). With an unsigned tip on `main`, a restart rolls the
served tree back from the last good tip to the image's build time. That includes
`mesh-blocklist-v3.txt`, which `#bundle` hands out from the checkout
(`config-server/hubseal.go:166`): a member blocklisted after the image was built
would come off the blocklist. I inferred this from the code; it is not observed.

**Human act:** push a signed commit on top (amend with `-S`). For the
combined case, do that *before* any deploy or restart.

**Evidence:** `config-server/gitsrc/gitsrc_test.go:257` (`TestSync`: an unsigned
first tip serves nothing; a new unsigned tip is refused and the link stays put)
and `config-server/gitsync_test.go:18`. The restart-into-baked-tree case is not
tested or modelled.

## 8. Gateway down

The gateway is one replica with `Recreate` (`k8s/apps/gateway/deployment.yaml:52`).
It is a member with its key on an RWO volume.

**Keeps working:** the cluster, ArgoCD, the hub and every node agent. Node
facets do not go through the gateway: `apid` and `kube-api` are `kind: node`
(`talos/mesh-policy-v3.yaml:37`), and the hub's gitops watch dials cp1's
`kube-api` (`config-server/clusterwatch.go:33`).

**Stops at once:** every app UI over the identity plane. `ingress-http`,
`rdp` and `syncthing` are gateway facets (`talos/mesh-policy-v3.yaml:38`), and
ingress-nginx is ClusterIP only (`docs/technical/guides/gotchas.md:357`), so
the gateway is the only door to the apps. That makes the person gate's token
path go too, because only the gateway signs `X-Mesh-Token`. Open connections end
with the process; at most they would have lived `ConnMaxAge` (1 h,
`config-server/gateway/gateway.go:63`). The gotchas say kubectl via
`cp1.mesh.internal` rides the gateway (`docs/technical/guides/gotchas.md:222`);
see Surprises.

**Recovers by itself:** when its node dies, the pod is evicted after 30 s
(`k8s/apps/gateway/deployment.yaml:74`) and respawns on another node "in about
a minute" with the same key (`k8s/apps/gateway/deployment.yaml:22`).

**Gateway starved by a sealed hub:** it is a member like any other (§1). The
first incident that set `BeatGrantTTL` was the gateway after an 8-day node
outage (`config-server/issuer/issuer.go:60`).

**Human act:** none for a node loss. For a lost PVC, see §4a: re-enroll plus
three pin edits.

**Evidence:** `config-server/gateway/gateway_test.go:107` covers the
*upstream* (nginx) being down, not the gateway. The failover is a live HA sweep
(`9l67`) recorded in the manifest's comment. No test or model.

## Summary: ordered by time to outage

"Outage" means the first user-visible loss. The later columns say how far it
spreads.

| # | Failure | First loss | After | Widens to | Human act | Evidence |
|---|---|---|---|---|---|---|
| 8 | Gateway down | every app UI | 0 s (≈ 1 min respawn on node loss) | — | none; PVC lost ⇒ re-enroll + 3 pins | untested (upstream-down only) |
| 2 | Relay down | remote beats + remote member paths | 0 s; child back in 1–32 s | after restart: late members refused by the warm gate (inferred) | none; lock-out ⇒ hub restart or re-enroll | unit (rule, proxy); gate+late member untested |
| 3 | Lighthouse down | sap-plane rendezvous + its relay | 0 s; records back in ≈ 1 min after restart | nothing in talos (invariant 5) | none | unit (directory); outage untested |
| 4a | Member key lost | that member | 0 s | — | re-enroll (machine: boot token; device/gateway: wallet) | partly (re-enroll in iroh suite) |
| 1 | Hub restart (sealed) | provisioning, KMS, enrollment | 0 s | grants ≈ 6–7 d; membership ≥ 30 d (≈ 45 d) | 2 signatures | hub.qnt, runway.qnt, Go + iroh tests |
| 6 | Stale pin (rotation lands) | hub identity re-seals | 0 s at the hub; member: next beat | as §1 identity half | sign new speak-as | rotation.qnt, Go tests |
| 5 | Clock rollback | nothing (honest) | — | agent restart ⇒ beats refused as replay until clock catches up | fix NTP/RTC | clock.qnt, sap tests; replay case untested |
| 5 | Clock roll-forward | that verifier | 0 s | — | fix clock; maybe delete `mark` | documentation law only |
| 7 | Unsigned tip | new config | at the push | restart ⇒ serves image tree (blocklist/pins rewind, inferred) | push a signed tip | gitsrc tests; restart case untested |
| 4c | ssh key lost | new config | at the next needed change | — | deploy with new `allowed-signers` | untested |
| 4b | Wallet lost | nothing until the next restart | next restart (≤ 90 d nag) | all of §1, with no end | rebuild every root | untested, unmodelled |

## Failures with neither a test nor a model

- Relay restart or late return of a member against an enforcing, warm gate (§2).
- Lighthouse (protocol network) outage or restart while consumers run (§3).
- Wallet lost (§4b); ssh signing key lost (§4c); gateway key lost with its three pins (§4a).
- Clock rollback plus agent restart (replay denial), and clock roll-forward plus the re-enroll path (§5).
- Hub restart with an unsigned tip on `main` (rewind to the image tree, §7).
- Gateway down / failover (§8).

## Surprises

- **The warm gate can lock out a member that was away (§2).** The cold window
  is measured from process start, not per member. With `enforce` set, the code
  as I read it has no path back in for a member the new process has not
  witnessed. The e2e suite never runs a gated relay
  (`config-server/hubiroh_test.go:216`).
- **Only the tip is verified, and an unsigned tip blocks every later signed
  commit (§7).** Together with a restart, the hub serves a tree older than
  the last one it had served.
- **Two timers disagree with the model, both on the safe side.** The model's
  invoke runway assumes a 24 h poll (`verification/quint/runway.qnt:131`); the code
  beats every 6 h. The model renews the member cert at ⅔ life
  (`verification/quint/runway.qnt:124`); the code renews at ½. The promises
  (6 d, 30 d) hold, with margin.
- **`docs/technical/guides/gotchas.md:384` is stale.** It says `talos/` is baked
  at image build and any change needs a deploy plus an unseal. `fly.toml:26` and
  ADR-0030 say a signed push is served within the git poll, with no deploy.
- **`config-server/relayadmit.go:36` still says "Gate off by default".** That is
  true of the flag's default, but production enforces (`fly.toml:38`) and
  ADR-0051's status says so. A reader of the code alone would think
  the gate is not live.
- **ADR-0019 says the mark may be persisted on the node's STATE partition**
  (`docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:133`).
  The agent keeps it under `/var/lib/p0agent`, which is EPHEMERAL
  (`config-server/nodeagent/state.go:3`). That does not matter for correctness
  (the mark is safe to lose), but the doc and the code disagree.
- **The relay child's backoff never resets** (`config-server/relay.go:329`), so
  after enough deaths in one process every restart waits 32 s.

## Open questions

- Does a member refused by the warm gate really never get back in? To settle
  it, run the iroh e2e test with `relayHookFor(..., enforce=true)` and a sleeper
  that wakes after another member has beaten, more than 5 min after start.
- Does kubectl through `cp1.mesh.internal` ride the gateway, as
  `docs/technical/guides/gotchas.md:222` says, or cp1's own `kube-api` node facet,
  as the policy (`talos/mesh-policy-v3.yaml:37`) and the irohup note
  (`docs/technical/guides/gotchas.md:442`) suggest? Settle it by reading irohup's
  resolver for `cp1.mesh.internal`, or by one live test with the gateway
  scaled to 0.
- What happens when the hub's own clock is wrong? Issued `iat`/`exp` follow it;
  a member's mark would not regress, but certs could be born already old. A test
  with a skewed `Issuer` clock would settle it.
- Is there a recovery runbook for a lost wallet? The pin's single guardian
  (`talos/pins/eth-0xf56863bf40a75dc3c632c17fc65aa2eb06a89406.json:6`) says the
  owner chose irrecoverability, but I found no document that says so.
- Do remote paths that are already direct survive a relay outage? That is iroh
  behaviour, outside both repos; one live test would settle it.

## How this was verified

Read: every file cited above, at talos-config a82bdbe and sap 9f064ec. No
kubectl, talosctl, fly or network call.

Run:

- `go test -count=1 ./...` under `config-server/`: 20 packages `ok`, exit 0
  (untagged suite only; the iroh-tagged tests cited above were read, not run).
- In sap `protocol/`: `go test -count=1 ./clock/ ./lighthouse/` → both `ok`;
  `go test -run 'Rotation|Pin' ./cert/` → `ok`.
- `quint` was not on PATH, contrary to the context pack. I ran it via
  `nix shell --offline --inputs-from . nixpkgs#quint` (0.30.0):
  - `quint test runway.qnt` → `worstCaseTest`, `nagReunsealRecoversTest`,
    `nagRedeployReenrollsTest`, `rotationConvergesTest` passing;
  - `quint run --invariant=invAll --max-steps=20 --max-samples=300 hub.qnt` →
    no violation;
  - sap `quint test clock.qnt` → `rollbackCaughtTest`, `strangerDenialTest`
    passing.

Only read, not run: the claims marked "inferred" (the warm-gate lock-out, the
blocklist rewind on restart with an unsigned tip, iroh direct-path survival).
I did not run any of the Apalache `verify` runs.
