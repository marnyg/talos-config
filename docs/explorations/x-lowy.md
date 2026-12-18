# The talos-config / sap repository boundary, through the volatility lens
> Method: Löwy volatility-based decomposition review, fed by the co-change record of both repos since the split. Scope: the boundary drawn by ADR-0051 and ADR-0052 (what moved, what stayed, how talos-config consumes sap). Read against talos-config a82bdbe and sap 9f064ec.

## Method

The question Löwy asks of a boundary is whether it encapsulates an axis of
change, or only groups related code. I applied it to one boundary: the repo
split of 2026-11-28. I applied the skill's seven steps in order (name the
volatility, classify it, functional vs volatility boundary, blast radius,
interface stability, reuse, almost-expendable). The verdict uses the skill's
own output format.

The evidence is of two kinds.

1. **What the decision records say should change together.** ADR-0052,
   ADR-0051 and ADR-0020 here; sap ADR-0005 and ADR-0013.
2. **What did change together.** Every commit in both repos since the split:
   `git log --since=2026-11-28` here (192 commits) and in sap (43 commits).
   I also read the tags in sap, and the diffs of the commits that cross the
   boundary.

What this method can show:

- which axes of change exist, and which side of the boundary absorbs each;
- which axes leak, meaning a change on one side forces an edit on the other;
- where an axis sits on the wrong side, judged by who calls the code.

What it cannot show:

- **Statistical weight.** The window is 19 days of sap history (the last sap
  commit is 2026-12-05) and 18 days here. There are two sap release events.
  A co-change count of 2 says little about a rate. ADR-0052's own failure
  test is about a rate (see the verdict).
- **Change that did not happen.** Löwy's rule is that "speculative
  volatility is not volatility". Several axes below are named from the ADRs
  and had no commit in the window. I mark those as declared, not observed.
- **Runtime behaviour.** I built nothing and deployed nothing. Whether a sap
  change breaks the hub at runtime is out of reach here. The iroh-tagged
  suite (`scripts/test-iroh.sh`) is the gate for that, and I did not run it.

## The boundary as built

The split moved four Go modules, the protocol network's fly app, the image
builds, the protocol's Quint models and the protocol docs into sap. It kept
`config-server`, the talos Quint models and the k8s manifests that pin sap's
images here (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:52`).
talos-config consumes sap through four channels:

| channel | where it is pinned | what it carries | moved by |
|---|---|---|---|
| Go module tags | `config-server/go.mod:10`, `config-server/go.mod:70`, `config-server/go.mod:36` (indirect) | `protocol`, `iroh-transport`, `iroh-go` source | `go get`, then `vendorHash` at `config-server/nix/default.nix:75` |
| flake input `sap` | `flake.nix:31` (nixpkgs follows ours, `flake.nix:32`) | `iroh-ffi-static`(`-musl`) and `iroh-relay`(`-static`) for the hub (`config-server/nix/default.nix:109`, `config-server/nix/default.nix:113`); `agent-child-image` as the base of `agent-run` (`flake.nix:495`, `k8s/apps/sandbox/image.nix:94`) | `nix flake update sap` |
| image digests | `k8s/apps/sap-parent/deployment.yaml:87`, `k8s/apps/sap-parent/deployment.yaml:105`, `k8s/apps/sap-provisioner/deployment.yaml:121`, `k8s/apps/sap-provisioner/deployment.yaml:133`, `k8s/apps/sandbox/agent.yaml:81` | `agent-parent`, `agent-child`, `sap-actors`, `agent-run` | hand paste of what sap's build scripts print (`AGENTS.md:19`) |
| local override | a `go.work` in `config-server/` (`AGENTS.md:18`) | an unreleased sap checkout | the developer, never committed |

The dependency direction is one-way on both sides. sap may not import a
consumer (`sap:AGENTS.md:11`). Since sap ADR-0013, sap's own core may not
import its agent module either (`sap:AGENTS.md:13`).

```mermaid
flowchart LR
  subgraph sap["sap (9f064ec)"]
    P["protocol<br/>cert · actor · envelope · clock · facethttp"]
    T["iroh-transport · iroh-go"]
    A["actors<br/>provisioner · lighthouse · generic child"]
    G["agent module<br/>parent · agent child · images"]
  end
  subgraph tc["talos-config (a82bdbe)"]
    H["config-server (hub)"]
    K["k8s/apps/sap-* · sandbox"]
  end
  H -- "go.mod tag v0.1.1" --> P
  H -- "go.mod tag v0.1.1" --> T
  H -- "flake input: native iroh" --> T
  K -- "image digest" --> A
  K -- "image digest" --> G
  K -- "flake input: agent-child-image" --> G
```

There are two release cadences inside sap. The four core modules are tagged
together at one commit (`sap:AGENTS.md:48`). `agent` tags on its own cadence
(`sap:AGENTS.md:54`). talos-config has one flake input for both.

## Axes of change

These are the axes the two repos actually carry. "Observed" means at least
one commit in the window moved along the axis. "Declared" means an ADR names
it but nothing moved.

| # | axis | absorbed by | evidence | status |
|---|---|---|---|---|
| A1 | Verifier rules: chain, envelope and clock laws, pinned to Quint | sap | Since the split, the non-test diff under `protocol/cert`, `protocol/envelope` and `protocol/actor/renew.go` is comment-only (a599427, "pin-law citations"). No talos-config commit followed. | declared, stable |
| A2 | The written wire spec and its conformance vectors | sap | 024838d, da96457, 2856ff9 add `protocol/conformance` and `protocol/testdata/vectors` (6.3k lines). Zero talos-config commits followed; the hub does not import the vectors. | observed, fully absorbed |
| A3 | Runtime lifecycle additions (sap ADR-0005's family) | sap code; the demand comes from consumers | The rule: an addition is admissible when "a real consumer asks for it" (`sap:docs/technical/adrs/0005-consumer-driven-runtime-additions.md:62`). The hub uses the pre-split family: `Hold` (`config-server/issuer/issuer.go:325`), `Multi` (`config-server/hubseal.go:161`), `SeqBase` (`config-server/nodeagent/agent.go:228`), `RestoreLowWater` (`config-server/nodeagent/agent.go:222`). The one addition in the window, `AdmitStream` (`sap:protocol/actor/stream.go:109`), was asked for by the agent, not the hub. | observed (agent-driven) |
| A4 | Transport and native build: iroh FFI, relay binary | sap | `iroh-go`: zero commits since the split. `iroh-transport`: `go.mod`, `nix/default.nix` and one test line changed, nothing else. The hub gets the native pieces through the flake input, unchanged in function. | declared, stable |
| A5 | The agent product: parent UI, agent child, images | sap's `agent` module for code; talos-config for the pins | 3084e60 (sap) moved the batch/tmux modes out of `agent-child`. 00f56e3 here absorbed it: `k8s/apps/sandbox/image.nix` (+110), both sap-* deployments, `flake.lock`, `docs/desired-state/domain-model.md` (186 lines). d5556e5 repinned `agent.yaml`. | observed, the only axis that crossed |
| A6 | How sap's actors run in this cluster: namespaces, secrets, outfits, kata | talos-config (`k8s/apps/sap-*`) | 00f56e3 resealed `forgejo-agent` and `openrouter` and changed the provisioner's `-outfit`. sap had no matching commit. | observed, absorbed here |
| A7 | The protocol network's deployment (fly app `marnyg-sap-net`) | sap (`actors/net`) | Moved by ADR-0052 (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:52`). No commit in the window. | declared |
| A8 | The membership profile: member-cert connection admission, accept table, blocklist | **sap code, talos demand** | The spec: "Not part of the core protocol. It is one consumer's connection-level check (the talos hub's), kept in the reference as `cert.Authorize`" (`sap:docs/spec/02-verification.md:253`). `cert.Authorize` (`sap:protocol/cert/authorize.go:734`) has no non-test caller in sap. Its production callers are `config-server/hubfacet.go:133` and `config-server/nodeagent/agent.go:816`. | declared, misplaced (see F1) |
| A9 | HTTP over a stream facet (`facethttp`) | sap code; its consumers are the hub and the agent | The package doc names its consumers as "the hub's hub-http and the gateway's ingress-http" (`sap:protocol/facethttp/facethttp.go:17`). The one behaviour change in the window, 41e26c2 ("Dialed passes deadlines"), was triggered by a talos-config CI hang (6b77583). It is unreleased. | observed, crossed without a release (see F2) |
| A10 | The hub's own talos logic: enroll, policy, issuer, talos/ | talos-config | Four commits touched `config-server/` in the window. Two were sap bumps (55818ee, 00f56e3); two were test fixtures reacting to A9 (6b77583, 5a89546). | quiet in the window |
| A11 | Build plumbing: nixpkgs pin, `vendorHash`, hooks, CI | both | Each bump moves a `vendorHash` on both sides: 00f56e3 here; 65deed4, a599427, a548ed7 in sap. The pre-push hook now checks only this repo's own `go.mod`/`go.sum` (`.githooks/pre-push`, header comment). | observed, mirrored on both sides |
| A12 | Domain vocabulary of the agent (Parent, Session, Task…) | moved to sap `agent/docs` with the code | 00f56e3 replaced those glossary entries here with pointers. The decision is at `sap:docs/technical/adrs/0013-the-agent-product-is-an-outside-application-module.md:166`. | observed, absorbed in one move |

**Classification** (Löwy step 2). A3 and A9 are *activity* volatility: how
one step (admit a stream, carry HTTP) is done. A5 and A6 are *sequence*
volatility on the deployment side: which image runs where and in what
order the parent, provisioner and child meet. A8 is mixed. It is one activity
(admission), but it is owned by one consumer's sequence (the talos member
path). A1 and A2 are neither in this window. They are the stable core that
the boundary exists to protect.

## Co-change evidence

### sap releases and the bumps that followed

| sap release | commit | talos-config adoption | lag | what drove it |
|---|---|---|---|---|
| `{protocol,iroh-go,iroh-transport,actors}/v0.1.0` | 6e2d2af (2026-11-28) | 55818ee: `go.mod` at v0.1.0. The flake was pinned to 446fa18, an untagged commit after the tag ("iroh-ffi-static-musl for a consumer's fully static build"). | 0 days | the split itself |
| `agent/v0.1.0` | 65deed4 (2026-11-29) | not adopted; superseded the same day | — | — |
| `{four}/v0.1.1` + `agent/v0.1.1` | 65deed4, 3084e60 (2026-11-29) | 00f56e3: `go.mod` to v0.1.1 (`config-server/go.mod:10`), `vendorHash`, `flake.lock` to 3084e60, both sap-* deployments to `3084e60` images, the `agent-run` image. d5556e5: `agent.yaml`. | 0 days | ADR-0013 step 5 (`talos-config-oke7`): the agent product split |
| none since | `protocol/v0.1.1..9f064ec` holds 6 commits touching modules: 024838d, da96457, 2856ff9 (vectors), a599427 (comments), 41e26c2 and 9f064ec (`facethttp`) | none | open | — |

Counted:

- **sap release events: 2** (the first carries 4 module tags, the second 6).
- **Bumps here: 2.** Both followed on the same day, in 3 commits: 55818ee,
  00f56e3, d5556e5.
- **Bumps driven by a hub protocol need: 0.** The v0.1.1 bump moved the
  hub's `go.mod` because the agent product needed new images. The hub's Go
  code calls nothing that changed between v0.1.0 and v0.1.1:
  `AdmitStream` is uncalled here, and the hub's admission goes through
  `cert.Authorize`.
- **Changes the hub needed from sap: 1.** That is the `facethttp` deadline
  fix (41e26c2). It was written 11 minutes after the hub's own workaround
  (6b77583 at 20:34, 5a89546 at 20:39, 41e26c2 at 20:45 on 2026-12-05) and
  was never released. The hub carries the workaround
  (`config-server/bootstrap_client_test.go:54`) and runs v0.1.1's `Dialed`
  at `config-server/bootstrap.go:377`, `config-server/clusterwatch.go:579`
  and `config-server/meshtun/tun.go:141`. By 41e26c2's message, production
  iroh streams have no deadline setters, so the unreleased fix changes
  nothing there. Only the `net.Pipe` test fixtures would see it.
- **Pre-split, sap-side for the hub: 1.** 446fa18 added a flake output for
  "a consumer's fully static build", and the hub's static image needs it
  (`config-server/nix/default.nix:113`).

### What the history since the split says

In the window, talos-config's volatility was almost entirely outside the
boundary. Of 192 commits, 62 touch `homeostat/` and 86 touch `k8s/`. Only 2
touch `k8s/apps/sap-*` and 4 touch `config-server/`. sap's volatility was
almost entirely inside: 43 commits. Most went to the ADR-0013 agent split
and the written spec; none went to the verifier.

The boundary was crossed only along A5 and A6, the agent product and its
deployment, and once along A9. None of these is the axis ADR-0052 was
written about ("the hub must not be able to change the protocol in passing",
`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:33`). That
axis, the hub asking for a protocol change, produced one unreleased fix
and zero releases.

## Verdict (the skill's output format)

### 1. Boundaries examined

- B1: the repo boundary itself, sap ↔ talos-config (ADR-0052).
- B2: the release boundary inside sap, the four lockstep core modules ↔
  `agent` (sap ADR-0013), as seen from talos-config.
- B3: the single flake input `sap` as the carrier of two axes.
- B4: the stream-admission seam, `cert.Authorize` (membership profile) ↔
  `(*Actor).AdmitStream` (chain-on-connect), as the hub uses it.
- B5: the image-pin seam, `k8s/apps/sap-*` + `k8s/apps/sandbox`.

### 2. Volatility map

| boundary | encapsulates | class | holds? |
|---|---|---|---|
| B1 | A1, A2, A4, A7 behind tagged modules; A6, A10 on the talos side | activity (core); sequence (deployment) | Yes for A1, A2, A4: zero cross-repo edits in the window. Not for A8 and A9 (below). |
| B2 | A5 (product) away from the core tags | activity | Partly. The core tags moved for the product (v0.1.1 has the same commit as `agent/v0.1.0`), and the hub's `go.mod` followed. ADR-0013's goal was "a product change does not tag the protocol" (`sap:docs/technical/adrs/0013-the-agent-product-is-an-outside-application-module.md:70`). That release was the split itself, so this does not yet show whether later product releases leave the core tags alone. |
| B3 | A4 (native iroh) and A5 (agent-child image) | two axes, one pin | No: one pin for two cadences. The pin went to `agent/v0.1.1`'s commit (3084e60), not `protocol/v0.1.1`'s (65deed4). It was harmless only because nothing under `iroh-go`, `iroh-transport` or `protocol` changed between them (checked). |
| B4 | A8 (membership profile) vs the core admission rule | activity | No. The profile is talos demand living in sap. Its Receiver is assembled by hand in two hub places. |
| B5 | A5 (which agent build runs) | sequence | Partly. One agent-child build fans out to 3 manifests plus `flake.lock`. The coupling is held together by a comment (`k8s/apps/sap-provisioner/deployment.yaml:39`) and by pasting. |

### 3. Findings

**F1 — The membership profile is a talos axis inside the protocol repo (B4).**
sap's spec calls it "one consumer's connection-level check (the talos
hub's)" (`sap:docs/spec/02-verification.md:253`). `cert.Authorize` and
`cert.Input` (`sap:protocol/cert/authorize.go:56`) have no production caller
in sap. Their callers are `config-server/hubfacet.go:133` and
`config-server/nodeagent/agent.go:816`. By Löwy's reuse signal, a
lower-layer component locked to one consumer tracks that consumer's
functionality, not a shared axis.

*Blast radius:* a change to how members are admitted (new cert field,
group rule, accept-table shape) is a sap commit, a sap tag, a `go.mod`
bump and a `vendorHash` here. That is ADR-0052's "two commits and a tag"
(`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:76`) for
a change only talos wants. The spec says whether it stays is open
(`sap-6h5`).

**F2 — Receiver assembly is duplicated in the consumer, the leak sap
ADR-0013 closed for itself (B4).** `AdmitStream` exists "so no caller can
drop a field of it again (pins were dropped twice before this lived in the
protocol)" (`sap:protocol/actor/stream.go:19`). It assembles the Receiver
once (`sap:protocol/actor/stream.go:115`). The hub assembles the same
`cert.Receiver` literal itself, twice: `config-server/hubfacet.go:134` and
`config-server/nodeagent/agent.go:817`. Both include `Pins` today. The
Receiver type (`sap:protocol/cert/authorize.go:29`) is where sap's
volatility lands; `Pins` was the last field added (ADR-0010/0011).

*Blast radius:* the next Receiver field is a sap release plus two hub edits.
A keyed struct literal with a field missing compiles, so the compiler does
not force those edits. This is the failure mode sap's comment names.

**F3 — One flake input carries two release cadences (B3).** `flake.nix:31`
supplies both the hub's native iroh pieces (A4, core cadence) and
`agent-child-image` (A5, agent cadence; `flake.nix:495`). After 00f56e3 the
hub's `libiroh_ffi` and `iroh-relay` come from whatever sap commit the agent
image needed. The `go.mod` tags and the flake pin name different sap commits
(65deed4 vs 3084e60). This is a symmetry break. The Go side follows the core
tags, but the native side follows the product.

**F4 — A protocol change the hub needed crossed without a release (A9).**
41e26c2 is a sap fix motivated by a talos-config test hang. It sits
untagged, and the hub worked around it locally. This is ADR-0052's
"two commits and a tag" friction showing up as "one commit, no tag, and a
workaround". Today it is harmless (production streams have no deadline
setters). As a pattern it means fixes can pile up in sap without a release.

**F5 — Talos vocabulary still sits in protocol code.**
`facethttp.Addr.Network()` returns `"talos-mesh"`
(`sap:protocol/facethttp/facethttp.go:306`). sap's invariants say "no
talos, fly, …" (`sap:docs/desired-state/invariants.md:4`), and ADR-0020's
own failure test was "a talos/fly/nebula type appears in a protocol
package" (`docs/technical/adrs/0020-monorepo-around-the-actor-protocol.md:142`).
It is a string, not a type. Separately, 27 non-test lines in 13 files under
sap's `protocol/`, `iroh-*` and `actors/` cite `talos-config-*` issue ids
(e.g. `sap:protocol/facethttp/facethttp.go:102`,
`sap:protocol/actor/renew.go:130`). Those ids resolve only in this repo's
beads database, which ADR-0052 separated (decision 6). The volatility here
is documentation, not code, but it points readers across the boundary.

**F6 — The agent product's pins fan out across talos-config (B5).** One
agent-child rebuild touches `k8s/apps/sap-parent/deployment.yaml:105`,
`k8s/apps/sap-provisioner/deployment.yaml:133`, `flake.lock` (through
`k8s/apps/sandbox/image.nix:94`) and then `k8s/apps/sandbox/agent.yaml:81`.
00f56e3 and d5556e5 did exactly that. The provisioner's outfit is keyed on
the same digest the parent names, so a mismatch is a runtime failure, not a
build failure (`k8s/apps/sap-provisioner/deployment.yaml:39`). This is
sequence volatility spread over four files, held together by a comment.

### 4. Simplifications

These are candidate restructurings. None is applied here.

- F1: move the membership profile out of sap's core, to a talos-side
  package or a separately tagged sap module. Then member-admission changes
  stop needing a protocol tag. The open thread is `sap-6h5`.
- F2: one hub-side helper that builds `cert.Receiver` from an `*actor.Actor`
  (consents, speak-as, pins, now), used by both call sites. Or a sap-exported
  `(*Actor).Receiver()` in the ADR-0005 pattern
  (`sap:docs/technical/adrs/0005-consumer-driven-runtime-additions.md:62`),
  so the Receiver is assembled in one place on either side.
- F3: either pin the flake input to the core tag's commit and take
  `agent-child-image` by registry digest only, or record in `flake.nix`
  that the input follows the agent cadence.
- F4: a sap patch release (v0.1.2) carrying 41e26c2, or a written rule for
  when untagged fixes must be released.
- F6: one generated file (or one Nickel value) holding the agent-child digest,
  read by all three manifests and the sandbox image.

### 5. Self-verification result

- *Dismissed findings:* F4 and F5 are low-impact today. I kept them, with
  the reason stated, rather than dropping them.
- *"Could be seen as encapsulating volatility":* every axis in the map is
  tied to a named commit or a named line. A1, A4 and A7 are marked as
  declared because nothing moved.
- *"Only used in one place, but that's fine":* this phrase would have
  dismissed F1. The single-consumer signal is the finding.
- *"The interface would only need minor changes":* the v0.1.1 bump needed
  no hub code change, and I say so. That does not prove the interface is
  stable under A8. F2's blast radius is traced, not assumed.
- *Untraced scenarios:* the F2 scenario ("new Receiver field") is inferred
  from the type and its history (Pins). It is not observed in the window.
- *Speculative volatility:* I did not introduce any axis that was not in an
  ADR or a commit.
- *Rate claims:* ADR-0052's falsifier ("the hub starts needing sap releases
  faster than the protocol stabilises",
  `docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:94`) is
  not tripped. The hub has needed 0 releases. But two events cannot support
  a rate claim either way.

### 6. Actions

- **Membership profile is talos demand in sap** — Defer: sap's `sap-6h5`
  already holds the question. Record a cross-reference here when it is
  decided.
- **Hub assembles cert.Receiver twice by hand** — Defer: a talos-config
  chore for the orchestrator to file (one helper, two call sites).
- **One flake pin, two sap cadences** — Defer: a talos-config chore or a
  decision note in `flake.nix`.
- **facethttp fix unreleased since 2026-12-05** — Defer: a sap release
  decision (sap repo, not this one).
- **"talos-mesh" and talos ids in sap protocol code** — Defer: a sap chore.
- **Agent-child digest repeated in four places** — Defer: a talos-config
  chore.

## Surprises

- **The only boundary crossing that produced a release was the agent
  product, not the protocol.** ADR-0052 was argued from the protocol's side
  ("the hub must not be able to change the protocol in passing"). The one
  bump it has seen (00f56e3) carried no protocol change the hub uses.
- **sap documents its own misplaced axis.** The spec annex labels
  `cert.Authorize` as the talos hub's check
  (`sap:docs/spec/02-verification.md:253`). ADR-0052 says only that the
  four modules moved
  (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:52`).
  The talos-side docs I read say nothing about this.
- **The hub still uses the admission path that sap's own code moved away
  from.** The sap stream receivers I found (`agent/parent`,
  `agent/cmd/agent-spawn`) call `AdmitStream`. The hub's two call
  `cert.Authorize` with a hand-built Receiver. The spec allows both.
  Only the hub carries the hand assembly that ADR-0013 removed elsewhere.
- **`go.work` is not gitignored.** `AGENTS.md:18` and
  `docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:61`
  both say "a gitignored `go.work`". `git check-ignore -v config-server/go.work`
  matches nothing: exit 1, with no rule here or in the global excludes.
- **`protocol` is listed in `go.mod`'s third, otherwise indirect block.** It
  appears there without an `// indirect` marker (`config-server/go.mod:70`),
  even though the hub imports `protocol/cert` directly. This is cosmetic. It
  makes the direct sap dependency easy to miss when reading the first block.
- **Two sap pins, two commits.** `go.mod` resolves `protocol/v0.1.1` (65deed4).
  `flake.lock` pins 3084e60. Neither file mentions the other.

## Open questions

- **Will `sap-6h5` move the membership profile out of sap's core?** I did
  not run `bd` in sap, which is read-only for this task. `bd show sap-6h5`
  in sap would settle its status.
- **Does B2 hold in practice?** It would hold if a later agent-only sap
  change shipped as an `agent/` tag with no core tag. The window holds no
  such release. The first `agent/v0.1.2` without a core tag would settle it.
- **Rate.** ADR-0052's falsifier needs months of releases, not 19 days.
  Re-run this count (the git commands below) after the next few sap releases.
- **Is the hub's `cert.Authorize` path exercised against sap's conformance
  vectors?** The vectors added in the window cover chains, envelopes and
  rotations (da96457). I did not check whether the membership profile has
  vectors.
- **Is the F2 risk real?** A field added to `cert.Receiver` would show
  whether `go vet` or a linter in either repo flags a keyed literal that
  omits it. I believe none does, but I did not check the linter configs.

## How this was verified

Read only. Nothing was built, run or deployed.

- History here: `git log --since=2026-11-28 --oneline` (192 commits); the
  same, restricted to `config-server/go.mod flake.lock k8s/apps/sap-*
  k8s/apps/sandbox config-server/nix/default.nix`; per-path counts over
  `config-server talos k8s 'k8s/apps/sap-*' homeostat …`.
  `git show --stat` and the diffs of 55818ee, 00f56e3, d5556e5, 9cf4ac6,
  6b77583, 5a89546.
- History in sap (read-only): `git -C ~/git/sap log --since=2026-11-28`
  (43 commits), with top-level paths per commit;
  `git tag --sort=creatordate` and `git rev-list -n1 <tag>` for every tag;
  `git log protocol/v0.1.1..9f064ec -- protocol iroh-transport iroh-go actors`;
  `git diff --stat 65deed4 3084e60 -- iroh-go iroh-transport protocol actors`
  (empty); `git diff 6e2d2af 9f064ec -- protocol/actor/renew.go
  protocol/envelope/envelope.go protocol/cert/authorize.go` filtered to
  non-comment lines (empty); `git show 41e26c2` for the timestamp and
  message.
- Callers: `rg '"github.com/marnyg/sap/'` under `config-server/` (cert 56,
  actor 16, iroh-transport 10, facethttp 6, envelope 2 importing files);
  `rg 'facethttp\.'`, `rg 'AdmitStream|Hold\(|Multi|SeqBase|Observe\('`;
  in sap `grep -rn 'cert.Authorize('` excluding tests (no hits) and
  `grep -rn 'talos-config-[a-z0-9]'` over its modules (27 lines, 13 files).
- `git check-ignore -v config-server/go.work` (exit 1).
- Read, not executed: ADR-0020, ADR-0051, ADR-0052 here; sap ADR-0005,
  ADR-0013, `docs/spec/02-verification.md` annex A, `sap:AGENTS.md`.
- Not run: `scripts/test-iroh.sh`, `go test`, any nix build. No claim
  here depends on test results.
