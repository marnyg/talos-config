# wg0 → nebula → iroh → the protocol in its own repo, read as decision archaeology

> Method: read the ADRs, their status lines and the design records as a dated history, then check each status against the code. Scope: the mesh and protocol line (root ADR-0001…0053, sap ADR-0001…0014, `docs/mesh-v2-nebula.md`, `docs/mesh-v3-iroh.md`). Read against talos-config a82bdbe and sap 9f064ec.

## Method

What I did:

1. Pulled every ADR's header block (title, Status, Date, Amends /
   Revises / Supersedes / Revised-by lines) in both repos and built
   the supersession graph from those lines alone.
2. Read in full the ADRs on the mesh-and-protocol line: 0002, 0005,
   0006, 0016, 0020, 0052, and the status and decision parts of 0003,
   0007, 0009, 0014, 0017–0024, 0051.
3. Read the two design records (`docs/mesh-v2-nebula.md`,
   `docs/mesh-v3-iroh.md`), the exploration log's "Mesh v3 — outcome"
   entry and `docs/desired-state/goals.md`.
4. For every ADR whose status is `Proposed`, or whose status names
   remaining work, I grepped the code for the thing it describes. A
   status is "stale" here when the ADR and the code or a sibling doc
   disagree, and I can cite both lines.
5. Checked two cited commits with `git log` (`600d2d4`, `55818ee`).

What this method can show: what was believed at each date, which
evidence the authors themselves recorded as moving them, what each
ADR says it gave up, and where the record's bookkeeping has drifted
from the code.

What it cannot show:

- **Anything before 2026-07-29.** ADR-0001 is dated the same day as
  ADR-0002 (`docs/technical/adrs/0001-record-architecture-decisions.md:4`);
  earlier decisions live in Taskwarrior
  (`docs/technical/adrs/0001-record-architecture-decisions.md:31`).
  wg0 itself was never decided in an ADR. It appears only as the thing
  being replaced, and in ADR-0003, which records a wg0-era decision
  after the fact.
- **Whether the recorded reasons were the real reasons.** An ADR is
  the author's account. Where an ADR was written after the build
  (e.g. `docs/technical/adrs/0041-observability-is-a-data-plane-tenant-logged-in-by-the-gateway-header.md:7`)
  the account comes after the outcome was known.
- **Costs nobody wrote down.** The "cost paid" in each turning point
  is the cost the record admits. I did not measure time spent.
- **Live behaviour.** No cluster access. "Built" below means the code
  exists in the tree, not that it runs.

## The four eras

| Era | Dates | Transport | Membership | Record |
|---|---|---|---|---|
| wg0 | before 2026-07-29 → phase 2 of mesh v2 | kernel WireGuard, hub-and-spoke through fly | wg keys injected at serve time | no ADR; `docs/mesh-v2-nebula.md:11` (Problem), ADR-0003 |
| Mesh v2 (nebula) | 2026-07-29 → 2026-09-21 | nebula overlay, hub as sole lighthouse + relay | cert from wallet-derived CA, overlay IP baked in | ADR-0002, 0005, 0006, 0007, 0009, 0013, 0014 |
| Mesh v3 (iroh) | 2026-09-03 (direction) / 09-16 (gate) → today | iroh QUIC, dialed by NodeId; hub-embedded relay | member cert + caller-carried grants | ADR-0016, 0017–0019, 0021–0026 |
| Protocol in its own repo | 2026-11-28 → today | same; protocol network on its own fly app | same, consumed from `github.com/marnyg/sap` by tag | ADR-0051, 0052; sap ADR-0012, 0013 |

The overlapping dates are the point: each era began while the one
before still ran. Mesh v3 was written 2026-08-17 and deferred
(`docs/mesh-v3-iroh.md:12`), committed 2026-09-03, gated 2026-09-16
(`docs/mesh-v3-iroh.md:191`), and nebula was deleted 2026-09-21. The
protocol sat at the repo's center from decision `5w1` (2026-09-03) to
2026-11-28.

```mermaid
gantt
    title Mesh and protocol eras (from ADR dates)
    dateFormat YYYY-MM-DD
    axisFormat %m-%d
    section Transport
    wg0 (pre-record)                 :done, wg, 2026-07-01, 2026-07-30
    Mesh v2 nebula                   :done, v2, 2026-07-29, 2026-09-21
    Mesh v3 written, deferred        :crit, v3d, 2026-08-17, 2026-09-03
    Mesh v3 Phase 0 gate             :v3g, 2026-09-06, 2026-09-16
    Mesh v3 Phases 1-4               :v3m, 2026-09-17, 2026-09-21
    Identity plane only              :active, v3, 2026-09-21, 2026-12-18
    section Protocol home
    Monorepo (decision 5w1, ADR-0020) :p1, 2026-09-03, 2026-11-28
    sap repo (ADR-0052)              :active, p2, 2026-11-28, 2026-12-18
```

(The wg0 bar's start is a placeholder: the record does not date it.)

## Timeline of the ADRs on this line

| Date | ADR | What it decided | Status today |
|---|---|---|---|
| 07-29 | 0001 | MADR records, immutable once Accepted | Accepted |
| 07-29 | 0002 | nebula replaces wg0, with four kill criteria | Superseded by 0016 |
| 07-29 | 0003 | tunnel source IP (wg0 `10.99.0.1`) authenticates `GET /config` | Superseded by 0007 |
| 07-29 | 0005 | vendor nebula's `service` package (UDP on the netstack) | Superseded by 0016 |
| 07-30 | 0006 | remote paths are relay-by-default; kill criterion 2 amended, not fired | Accepted, revised by 0016 |
| 07-30 | 0007 | cert group + derived source address authenticates admin routes | Accepted, mechanism retired by 0016/0017/0026 |
| 07-31 | 0009 | service exposure over nebula-native ingress | Accepted, nebula half gone |
| 08-15 | 0013 | custom Android app as TV mesh client | Proposed |
| 08-16 | 0014 | mesh policy as git data + ephemeral overlay | Accepted, overlay half removed |
| 08-16 | 0015 | machine keys minted on the machine | Accepted 09-19 |
| 08-17 | — | Mesh v3 written, **deferred by decision** | — |
| 09-03 | 0016 | iroh identity-native mesh replaces nebula | Accepted |
| 09-03 | 0017 | authority as caller-carried delegation certs | Accepted 09-21 |
| 09-06 | 0018 | unseal is a `speak-as` to an ephemeral hub key | **Proposed** |
| 09-06 | 0019 | `iat` low-water mark bounds clock rollback | **Proposed** |
| 09-06 | 0020 | monorepo around the protocol | Superseded by 0052 |
| 09-06 | 0021 | own the iroh Go binding (uniffi-bindgen-go) | Accepted |
| 09-13 | 0022 | self-hosted relay behind hub TLS, no QAD | Accepted 09-17 |
| 09-16 | 0023 | own the Talos install image | Accepted |
| 09-16 | 0024 | hub is several actors cut by key | Accepted 09-19 |
| 09-19 | 0025 | desktop presentation: privilege-dropped daemon on a utun | Accepted |
| 09-20 | 0026 | in-cluster gateway injects verified identity | Accepted |
| 11-28 | 0051 | protocol network is its own public surface | Accepted, deployed |
| 11-28 | 0052 | protocol lives in its own repo | Accepted, done |

## Supersession graph

Built from the header lines only ("Supersedes", "Superseded by",
"Revises", "Revised by", "Amends", "Amended by", "Refines"). Solid
arrows: supersedes. Dashed: revises / amends / refines. `sap:` nodes
are the protocol repo's own numbering.

```mermaid
flowchart RL
    A0016["0016 iroh mesh"] -->|supersedes| A0002["0002 nebula replaces wg0"]
    A0016 -->|supersedes| A0005["0005 vendor nebula service"]
    A0007["0007 cert group + src addr"] -->|supersedes| A0003["0003 tunnel src IP"]
    A0011["0011 Longhorn"] -->|supersedes| A0008["0008 preserved media volume"]
    A0052["0052 protocol own repo"] -->|supersedes| A0020["0020 monorepo"]

    A0005 -.->|amends| A0002
    A0006["0006 relay-by-default"] -.->|amends criterion 2| A0002
    A0016 -.->|revises| A0006
    A0016 -.->|revises| A0007
    A0016 -.->|revises| A0009["0009 nebula-native ingress"]
    A0016 -.->|revises| A0013["0013 Android TV app"]
    A0016 -.->|revises| A0014["0014 policy as data"]
    A0017["0017 caller-carried certs"] -.->|revises| A0014
    A0017 -.->|revises| A0007
    A0026["0026 gateway identity header"] -.->|revises| A0007
    A0026 -.->|revises| A0009
    A0018["0018 speak-as unseal (Proposed)"] -.->|revises| A0017
    A0019["0019 iat low-water (Proposed)"] -.->|revises| A0017
    A0018 -.->|revises| A0015["0015 keys minted on machine"]
    A0024["0024 hub actors cut by key"] -.->|refines| A0018
    A0024 -.->|refines| A0015
    A0032["0032 gateway-signed token"] -.->|revises| A0010["0010 SIWE bridge"]
    A0032 -.->|revises| A0026
    A0047["0047 port off advertisement"] -.->|amends for presentations| A0017
    A0050["0050 any-port facet (Proposed)"] -.->|extends| A0047
    A0028["0028 break-glass"] -.->|amends| A0004["0004 disk encryption"]
    A0029["0029 mirrors in storage node"] -.->|amends| A0011
    A0031["0031 one replica"] -.->|amends| A0029
    A0049["0049 GPU host driver"] -.->|amends| A0023["0023 own install image"]

    S0001["sap:0001 one chain verifier"] -.->|revises| A0017
    S0011["sap:0011 pins"] -.->|amends step 2a| A0018
```

Sources for the edges: `docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:14`
(supersedes 0002, 0005) and `:15` (revises 0006/0007/0009/0013/0014);
`docs/technical/adrs/0007-mesh-cert-group-plus-source-ip-as-authentication.md:3`;
`docs/technical/adrs/0011-longhorn-replaces-hostpath-and-the-preserved-media-volume.md:5`;
`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:8`;
`docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:12` (amended by 0005, 0006);
`docs/technical/adrs/0017-authority-as-caller-carried-delegation-certs.md:17`
(revises 0014, 0007) and `:23` (amended by 0018, 0019);
`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:6`;
`docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:6`;
`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:21`;
`docs/technical/adrs/0026-in-cluster-gateway-verified-device-identity-header.md:10`;
`docs/technical/adrs/0032-app-seam-is-a-gateway-signed-identity-token.md:5`;
`sap:docs/technical/adrs/0001-one-chain-verifier-self-authenticating-envelopes.md:7`;
`sap:docs/technical/adrs/0011-receiver-resolves-root-keys-through-held-pins.md:7`.

Two shapes stand out. ADR-0016 is the hub of the graph: one ADR
retires two and revises five. And ADR-0017 is the most-revised
Accepted record: revised by two Proposed ADRs (0018, 0019), amended
for presentations by 0047, and revised from the other repo by sap
ADR-0001.

Only four arrows are supersessions. Everything else, including whole
mechanisms deleted from the code, is recorded as a revision of an
ADR that stays `Accepted` (see Pattern 3).

## Five turning points

### 1. wg0 → nebula (2026-07-29, ADR-0002)

**Belief before.** A hub-and-spoke WireGuard channel through fly was
enough. Membership was wg keys injected at serve time, and the hub's
tunnel address was itself an authenticator: ADR-0003 authenticated
`GET /config` by the tunnel source IP `10.99.0.1`
(`docs/technical/adrs/0003-tunnel-source-ip-as-authentication.md:14`).

**Evidence.** Every admin byte hairpinned through fly, "including
Jellyfin streamed from a laptop ten meters from the node"
(`docs/mesh-v2-nebula.md:15`). There was no story for phones or TV.
Kernel WireGuard NAT traversal on Talos would need a privileged node
agent; reading NetBird's source found "thousands of lines of
connection-state glue, a forked pion/ice, and a stateful management
plane" (`docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:26`).
NetBird and Headscale were then rejected because their membership is
a runtime database, not re-derivable from git
(`docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:50`).

**Decision.** "nebula replaces wg0 wholesale"
(`docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:66`), with the
hub embedding `nebula/service` as "sole lighthouse + relay — SPOF
accepted" (`docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:70`),
and four kill criteria that would revert to wg0 plus a ~20-line LAN
shortcut (`docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:81`).

**Cost paid.** Userspace networking on nodes instead of kernel WG; a
public UDP port 4242 beside HTTPS (`docs/mesh-v2-nebula.md:102`); a
gVisor netstack in the hub, which within the same day needed a
vendored copy of nebula's `service` package because the stack handle
was unexported (`docs/technical/adrs/0005-vendor-nebula-service-package.md:25`).
ADR-0005 chose the vendored copy over waiting on upstream because
"Phase 1 is on a schedule with kill criteria armed"
(`docs/technical/adrs/0005-vendor-nebula-service-package.md:42`). Overlay CIDR, cert-baked IPs and a DNS server on the
netstack followed. These are exactly the items ADR-0016 later
classified as "IP bookkeeping, not networking"
(`docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:34`).

### 2. "Direct remote paths" → relay-by-default (2026-07-30, ADR-0006)

**Belief before.** Driver 1 of mesh v2 was "Direct paths for all
admin/media traffic … remote streaming viable at real bitrates instead
of fly-relayed" (`docs/mesh-v2-nebula.md:25`). Kill criterion 2 said
that if real NAT pairs mostly relay, "we've rebuilt today's topology
with more moving parts".

**Evidence.** One day of measurement. Both remote networks were
symmetric NATs, the office one with random port allocation; home was
cone (`docs/technical/adrs/0006-remote-mesh-paths-are-relay-by-default.md:40`).
Punching needs one predictable side and neither remote network had
one. LAN was direct at 1.785 ms against a ~20 ms hub
(`docs/technical/adrs/0006-remote-mesh-paths-are-relay-by-default.md:101`).

**Decision.** Amend the criterion instead of firing it: remote must be
"no worse than wg0", LAN must be direct
(`docs/technical/adrs/0006-remote-mesh-paths-are-relay-by-default.md:96`).
The design record states the reasoning: "The original criterion's
implicit causal claim (that relay indicts our side) was disproven, so
firing it on the symptom would revert a strictly-better system"
(`docs/mesh-v2-nebula.md:230`).

**Cost paid.** Driver 1 shrank to LAN-only, and "Fly relay bandwidth
becomes load-bearing, not a fallback … now permanent rather than
transitional" (`docs/technical/adrs/0006-remote-mesh-paths-are-relay-by-default.md:108`).
The ADR also ties relay-by-default to invariant 5: a single public
surface and direct remote paths are "the same question with opposite
answers". This is the one decision on the line that survived every
later transport change. ADR-0016 carried it over "verbatim"
(`docs/technical/adrs/0006-remote-mesh-paths-are-relay-by-default.md:8`),
and goals still state it (`docs/desired-state/goals.md:18`).

### 3. Mesh v3 deferred, then picked up (2026-08-17 → 2026-09-03, ADR-0016)

**Belief before.** On 2026-08-17 the iroh design was "coherent, no dead
ends, no operational driver" and was "explicitly ruled out to migrate
for elegance alone"
(`docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:40`;
`docs/mesh-v3-iroh.md:12`, "deferred by decision — do not build"). The
ruled-out table keeps the line: "elegance is not a driver"
(`docs/mesh-v3-iroh.md:783`).

**Evidence.** Not a mesh failure. Nebula was "complete and healthy"
(`docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:28`).
The trigger was the sovereign-actor sketch moving to build: its
components (identity-addressed transport, member certs, a gateway that
knows which key asks, device apps) were v3's four bespoke components
(`docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:54`).
During the gate a second premise moved: iroh had shipped 1.0, so
kill criterion 4 ("pre-1.0 churn") "no longer holds"
(`docs/mesh-v3-iroh.md:225` and the verdict at `docs/mesh-v3-iroh.md:282`).

**Decision.** Option B, gated on a Phase 0 spike, with Option A
(stay on nebula) as the fallback
(`docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:109`).
The authority model changed in the same move: receiver-held firewall
tables (ADR-0014 "as built") gave way to caller-carried delegation
certs (`docs/technical/adrs/0017-authority-as-caller-carried-delegation-certs.md:67`,
chosen at `:110`).

**Cost paid**, as the ADR states it: "four bespoke components owned
forever", and "sealed hub now takes *all* remote connectivity down"
(`docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:91`).
The gate's churn verdict added a fifth owned thing, the Go binding,
because the only Go binding was community-maintained
(`docs/technical/adrs/0021-own-the-iroh-go-binding-via-in-house-uniffi-bindgen.md:103`).
The migration also reversed a mesh-v2 step: the cluster endpoint left
the mesh, at the price of an SA-issuer rotation that bounced 14
control-loop pods (`docs/day-to-day/exploration-log.md:22`). The return:
P4.2 `600d2d4` removed 8,653 lines and added 1,262 (`git show --stat`;
the design record says "−7,400", the net figure,
`docs/mesh-v3-iroh.md:739`).

### 4. The protocol at the center of this repo (2026-09-03/06, decision `5w1`, ADR-0020)

**Belief before.** The protocol was a sketch beside the deployment.

**Evidence.** Decision `5w1` ruled it is "not a side project"
(`docs/technical/adrs/0020-monorepo-around-the-actor-protocol.md:18`).
The question left was physical layout.

**Decision.** A separate Go module plus a docs sub-scope inside this
repo (`docs/technical/adrs/0020-monorepo-around-the-actor-protocol.md:92`).
A separate repo was considered and rejected: "Premature for a v0 with
exactly one consumer", because cross-cutting changes would become "a
two-repo, two-PR dance with version skew"
(`docs/technical/adrs/0020-monorepo-around-the-actor-protocol.md:66`).

**Cost paid.** Stated as small: two modules, a `replace` directive,
a second `go vet` target. The cost that ADR-0052 later named was the
shared tooling: "relative `replace`s, one flake, one CI, one beads
database" (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:25`).
ADR-0020's own "Wrong if" (the protocol importing config-server,
`docs/technical/adrs/0020-monorepo-around-the-actor-protocol.md:142`)
never fired. ADR-0052 says the dependency direction "was already
clean" (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:23`). The ADR was superseded for a reason its confirmation section
did not anticipate.

### 5. A second deployment, then a second repo (2026-11-28, ADR-0051, ADR-0052)

**Belief before.** The protocol network could ride the hub: every
actor homed on the hub's relay, and the lighthouse ran in the cluster
(`docs/technical/adrs/0051-the-protocol-network-is-its-own-public-surface.md:30`).

**Evidence.** Two operational facts and one direction. A hub deploy
bounced every actor's relay connection. The hub's member gate could
not enforce, because actors hold protocol keys, not member certs
(`relayAdmitter.gate=false`). And the owner wanted agents using the
protocol with no talos at all
(`docs/technical/adrs/0051-the-protocol-network-is-its-own-public-surface.md:22`).
With the network on its own fly app, the boundary was proven by
deployment, which removed ADR-0020's "one consumer, unproven boundary"
premise (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:15`).

**Decision.** ADR-0051 amended invariant 5 and deployed `marnyg-sap-net`
the same day. ADR-0052 took option B: separate repo, consumed by Go
module tag and flake input
(`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:48`).
In code, config-server now requires `github.com/marnyg/sap/protocol`
by version (`config-server/go.mod:70`, `config-server/go.mod:10`).
The hub's relay gate went to enforce the same evening (`fly.toml:38`).

**Cost paid**, as stated: "a protocol change the hub needs is two
commits and a tag"
(`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:76`);
two flakes, two CIs, two beads databases; history moved with
`git filter-repo`, and "rewritten commits lose their signatures"
(`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:62`).
This is the option ADR-0020 rejected, with the cost ADR-0020 predicted.
ADR-0052 accepts the cost and states its own kill condition: wrong
"if the hub starts needing sap releases faster than the protocol
stabilises" (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:94`).

## Recurring patterns in how decisions get made

**P1. Gate, kill criteria, dual plane, event soak, delete.** ADR-0002
set the shape (`docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:81`),
ADR-0016 copied it by name, "Mesh-v2 discipline"
(`docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:56`; the gate itself at `docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:117`),
and the exploration log records it as the lesson: "the mesh-v2 recipe
held a second time" (`docs/day-to-day/exploration-log.md:17`). The
soak exit is event coverage, not a calendar (`docs/mesh-v3-iroh.md:721`).

**P2. A criterion is amended when its causal assumption fails, not
when its outcome is inconvenient.** ADR-0006 is the template: the
symptom (relay) was real, the inferred cause (our side) was not. The
TV half of mesh-v2 criterion 4 was "decided out, not fired"
(`docs/mesh-v2-nebula.md:240`). I saw no case where a criterion
fired. Whether that reflects good criteria or a habit of amending them
is something the record cannot settle (Open questions).

**P3. Revision instead of supersession; the status line is a running
log.** ADR-0001 says ADRs are "immutable once `Accepted`" and that
superseding means a new ADR plus a status change
(`docs/technical/adrs/0001-record-architecture-decisions.md:24`,
`:29`). In practice Accepted ADRs carry "Revised by" headers that
describe the deletion of their mechanism, and stay Accepted: 0007's
mechanism "is retired"
(`docs/technical/adrs/0007-mesh-cert-group-plus-source-ip-as-authentication.md:5`),
0009's "nebula-native half is gone"
(`docs/technical/adrs/0009-service-exposure-moves-to-nebula-native-ingress.md:5`),
0014's overlay half is "removed from code"
(`docs/technical/adrs/0014-mesh-policy-as-data-with-ephemeral-overlay.md:15`).
The rule the practice follows is: when the *property* survives and
only the mechanism died, revise; when the property itself changes,
supersede. That rule is not written down anywhere I found.

**P4. Deferral with named pickup triggers, and the trigger comes from
outside the subsystem.** Mesh v3 listed four triggers
(`docs/mesh-v3-iroh.md:762`); the one that fired was the actor
build, not a mesh problem. ADR-0052 follows the same shape: the
separate repo became right when a second deployment existed, not when
the monorepo hurt.

**P5. A rejected option returns when its stated precondition changes.**
Separate repo: rejected as premature (ADR-0020), chosen (ADR-0052).
Cluster endpoint on the mesh: taken in mesh v2, reversed in v3
(`docs/day-to-day/exploration-log.md:22`). Each ADR on this line
names its option's precondition well enough that the reversal reads
as a consequence, not a change of mind.

**P6. Built first, recorded or accepted the same day.** Many statuses
read "Accepted … built the same day" or "recorded after the build".
`Proposed` therefore does not mean "not built": it often means "the
owner has not reviewed the text"
(`docs/technical/adrs/0050-a-facet-may-take-any-port-named-per-stream.md:10`,
`docs/technical/adrs/0053-playground-users-are-wallet-derived-keys-and-what-they-make-is-sealed.md:4`).
That makes `Proposed` ambiguous, and it causes most of the stale
statuses below.

## Statuses and text that look stale against the code

Each row: what the ADR says (first citation) against what the code or
a sibling record says (second citation).

| # | ADR / doc | It says | The code / record says |
|---|---|---|---|
| 1 | root ADR-0018 | `Proposed`, "promote with ADR-0017 when Mesh v3 Phase 1.1 lands" (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:3`) | ADR-0017 was accepted 2026-09-21; the hub's Issuer is built on 0018 (`config-server/issuer/issuer.go:1`, `config-server/hubfacet.go:13`); invariant 2 already cites it as in force (`docs/desired-state/invariants.md:18`); Accepted ADR-0024 refines it |
| 2 | root ADR-0019 | `Proposed`, same promotion clause (`docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:3`) | the low-water mark is built (`sap:protocol/clock/mark.go:1`, `sap:protocol/actor/actor.go:353`, `sap:protocol/cert/cert.go:180`); sap's ADR index calls 0018/0019 its "founding" decisions (`sap:docs/technical/adrs/README.md:99`) |
| 3 | root ADR-0027 | `Proposed` (`docs/technical/adrs/0027-hub-watches-gitops-liveness-over-kube-api.md:3`) | the watcher is built and its comment cites the ADR as the reason (`config-server/clusterwatch.go:5`), wired in `config-server/main.go:115`; Accepted ADR-0040 and 0041 list it as related |
| 4 | root ADR-0036 | `Proposed — in effect` (`docs/technical/adrs/0036-the-first-agent-is-a-plain-job-with-pi-entered-through-the-kubeconfig.md:3`) | the agent manifest exists (`k8s/apps/sandbox/agent.yaml:1`, a `CronJob` at `k8s/apps/sandbox/agent.yaml:41`); Accepted ADR-0037 builds on it |
| 5 | root ADR-0008 | status line `Accepted` (`docs/technical/adrs/0008-media-library-on-a-preserved-user-volume.md:3`) | its own banner says superseded by 0011 (`docs/technical/adrs/0008-media-library-on-a-preserved-user-volume.md:6`); ADR-0001's rule wants the status line changed (`docs/technical/adrs/0001-record-architecture-decisions.md:29`) |
| 6 | root ADR-0022 | "Remaining: the access hook (`5gz`, now only the membership gate)" (`docs/technical/adrs/0022-self-hosted-iroh-relay-behind-hub-tls-without-qad.md:8`) | the gate is built and enforcing: `config-server/relayadmit.go:61`, `fly.toml:38` (`RELAY_GATE = "enforce"`); ADR-0051 records it (`docs/technical/adrs/0051-the-protocol-network-is-its-own-public-surface.md:10`) |
| 7 | sap ADR-0005 | `Proposed` (`sap:docs/technical/adrs/0005-consumer-driven-runtime-additions.md:3`), mirrored in the index (`sap:docs/technical/adrs/README.md:30`) | all four additions it governs exist: `sap:protocol/actor/actor.go:280` (`Hold`), `sap:protocol/actor/multi.go:43` (`Multi`), `sap:protocol/actor/actor.go:181` (`SeqBase`), `sap:protocol/actor/actor.go:360` (`Observe`) |
| 8 | sap ADR index, entry 0012 | "not built" (`sap:docs/technical/adrs/README.md:83`) | the ADR's own status lists the gate as built (`sap:docs/technical/adrs/0012-relay-admission-is-a-relay-chain-the-actor-presents.md:3`), and the package exists (`sap:actors/relaygate/gate.go:1`). Not deployed, per the same status |
| 9 | goals.md, app seam | "The app-layer seam is moving … the gateway will mint a signed per-request identity token" (`docs/desired-state/goals.md:74`) | ADR-0032 is Accepted and built (`docs/technical/adrs/0032-app-seam-is-a-gateway-signed-identity-token.md:3`); the signer exists (`config-server/meshtoken/meshtoken.go:74`) and the gateway carries the token (`config-server/gateway/gateway.go:25`) |
| 10 | goals.md, protocol | "this repo becomes a monorepo around a reusable protocol" (`docs/desired-state/goals.md:41`) | the same bullet later says the protocol is consumed from sap (`docs/desired-state/goals.md:50`); the opening clause is ADR-0020's, superseded by ADR-0052 |
| 11 | root ADR-0021 | names the CI job `.github/workflows/iroh-go.yml` as a condition of acceptance (`docs/technical/adrs/0021-own-the-iroh-go-binding-via-in-house-uniffi-bindgen.md:5`) | no such workflow in this repo; the binding moved to sap and arrives by tag (`config-server/go.mod:36`) |
| 12 | root ADR-0016 | points to `protocol/docs/sovereign-actor-protocol.md` (`docs/technical/adrs/0016-identity-native-mesh-replaces-nebula.md:23`) | that path left the repo with ADR-0052; the sketch is at `sap:docs/sovereign-actor-protocol.md:1` |

Rows 1–4 and 7 are the same failure. A `Proposed` ADR was built
against, and nobody promoted it, because acceptance was tied to an
event ("when Phase 1.1 lands") that passed without anyone checking the
clause. Rows 11–12 are path rot from ADR-0052's move, in ADRs that
are still Accepted. Neither ADR-0052 nor its commit `55818ee` lists a
sweep of path references.

## Surprises

- **The two founding authority ADRs are still `Proposed`.** sap's
  ADR index treats root 0018/0019 as founding
  (`sap:docs/technical/adrs/README.md:99`), the invariants cite them,
  and the hub is built on them. The two files last changed on
  2026-09-05 and 2026-09-06 (`git log -1` on each).
- **An Accepted ADR refines a Proposed one.** ADR-0024 (Accepted
  2026-09-19) "Refines: ADR-0018"
  (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:21`).
  Under ADR-0001's rules that ordering should not happen.
- **ADR-0020 died of a cause it did not name.** Its "Wrong if" guarded
  the dependency direction. The direction stayed clean, and it was
  superseded anyway for tooling coupling and a goal change.
- **The wg0 decision has no record.** The first transport in this
  history is known only through what replaced it.
- **The deletion figure.** The design record's "−7,400 lines" for
  `600d2d4` is net. The commit deleted 8,653 lines.
- **Relay-by-default is the most durable decision on the line.** It
  was written as a concession on day two of nebula and outlived nebula.

## Open questions

- **Are 0018/0019 Proposed on purpose?** It could be a deliberate
  "open until the Confirmation items are observed", as ADR-0017 did
  with its open checks
  (`docs/technical/adrs/0017-authority-as-caller-carried-delegation-certs.md:11`),
  or a missed promotion. The owner's ruling would settle it; the record
  does not.
- **ADR-0024's "Outstanding: Provisioner as an actor"**
  (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:17`).
  sap now has a provisioner actor (sap ADR-0009), and ADR-0051 says the
  provisioner homes on `marnyg-sap-net`. I could not tell whether the
  *hub's* Provisioner facet that 0024 means is still outstanding.
  Settling it means reading `nodeenroll.go` against 0024's actor table.
- **Do kill criteria ever fire?** On this line, two criteria were
  amended (ADR-0006) or decided out (TV), and none fired. A sample of
  two migrations cannot tell sound criteria from soft ones.
- **ADR-0013's TV confirmation** is still unmet
  (`docs/technical/adrs/0013-custom-android-app-as-tv-mesh-client.md:3`),
  and the exploration log lists it as not proven on the new plane
  (`docs/day-to-day/exploration-log.md:34`). Its `Proposed` status is
  consistent with that, so I did not list it as stale. Whether the app
  in `android/` already does what the confirmation asks needs a field
  test, not a read.
- **The unwritten revise-vs-supersede rule (P3).** Is it intended
  policy? If so it belongs in ADR-0001.

## How this was verified

Commands run (from the worktree root unless noted):

- `rg -n -i '^(\*\*)?status' docs/technical/adrs ~/git/sap/docs/technical/adrs`
  only matched one line. The status format is `- Status: …` in a
  bullet, so I switched to dumping the header block of every ADR
  (`awk` up to the first `## `) into
  `/tmp/swarm/x-adr-history.work/heads.txt` and read all 848 lines.
- The same header grep over `~/git/sap/docs/technical/adrs/0*.md`, plus
  a full read of sap's ADR `README.md`.
- `git show --stat 600d2d4` → `78 files changed, 1262 insertions(+),
  8653 deletions(-)`, dated 2026-09-21. `git log -1 55818ee` →
  2026-11-28 "consume sap: the protocol lives in github.com/marnyg/sap".
- `git log -1 --format=%ad -- <adr>` for 0008, 0018, 0019, 0022, 0027
  and 0036, to date the last edit of each stale status.
- Code checks: `ls config-server` (`clusterwatch.go`, `relayadmit.go`
  present; no `protocol/`, `actors/`, `iroh-go/` at the root);
  `ls .github/workflows` (no `iroh-go.yml`); `rg 'RELAY_GATE'` →
  `fly.toml:38` enforce; `rg -i 'speak-?as' config-server`;
  `rg 'func .*(RestoreLowWater|Observe|SeqBase|Hold|Multi)' ~/git/sap/protocol/actor`;
  `ls ~/git/sap/actors/relaygate`.
- `/tmp/swarm/check-explore.sh x-adr-history` for citation resolution.

Only read, not executed: no tests were run. The claims are about
what the records say and what code exists, not about behaviour. Every
"built" in the stale table means "present in the tree at the cited
line". Measurements quoted from ADRs (1.785 ms, 97 Mbps, 14 pods) are
the ADRs' own figures, not re-measured.
