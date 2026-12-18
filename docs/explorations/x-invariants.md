# The invariants of both repos, audited for what enforces them
> Method: invariant → enforcement audit (for each numbered invariant and trade-off, find the code that refuses, the test that checks, the model that proves, or nothing). Scope: talos-config `docs/desired-state/invariants.md` and sap `docs/desired-state/invariants.md`. Read against talos-config a82bdbe and sap 9f064ec.

## Method

For each invariant I asked four questions and recorded the strongest
answer:

1. **Refused by code** — a code path that rejects the violating input
   or state at run time (a decoder, a guard, a hook that exits 1).
2. **Tested** — a Go test that would go red if the property broke.
   "Tested" means the untagged `go test ./...`; the `iroh`-tagged suites
   (e.g. `config-server/nodeagent_iroh_test.go:1`) run only in a nix build
   and are not counted.
3. **Modelled** — a Quint invariant that `check.sh` runs in CI
   (`verification/quint/check.sh:111`, `sap:verification/quint/check.sh:50`).
   A model proves the design, not the code; it counts as enforcement of
   the code only where a Go test ports the same law.
4. **Convention** — a comment, a config value, a doc sentence, or the
   absence of an import. Nothing goes red when it is violated.

Strength in the tables is the strongest of the four that applies.
"Structural" in a row means the property holds because a type has no
slot for the violation (e.g. a wire struct with no private-key field):
stronger than convention, weaker than a refusal, since adding the slot
is a one-line edit no check notices.

What this method can show: where an invariant is held by a single
point of enforcement, and where it is held by nothing. Where a doc
sentence and a code path disagree.

What it cannot show: that the enforcing code is correct (that is a
mutation or proof question; see the sibling `x-mutate` and `x-quint`
artifacts); that the live deployment matches git (fly secrets, cluster
state — out of scope); and absence claims ("nothing reads git") are
only as good as the search that produced them. Each absence claim below
names its search.

Enforcement that exists but guards no numbered invariant (seen while
auditing, kept out of the tables): the vendorHash and cross-OS checks
in `.githooks/pre-push:29` and `.githooks/pre-push:109`; the mesh
policy Nickel contracts (`verification/nickel/check.sh:1`, CI job at
`.github/workflows/verify.yml:84`); sap's dependency rule refusing an
`agent` import from a protocol module (`sap:.githooks/pre-push:23`).
The last one is the nearest thing to a hook for ADR-0052's "sap never
imports a consumer", which is an ADR, not an invariant.

## Enforcement inventory

The mechanisms that can refuse anything, and when they run:

| Mechanism | Runs | Bypass |
|---|---|---|
| `.githooks/pre-push:154` signed-tip check | every push from a clone with `core.hooksPath` set | `SKIP_SIGNED=1`, or a clone without the config |
| `config-server/gitsrc/gitsrc.go:156` SSHSIG verify | hub, on every poll of `GIT_REF` | none at run time; fails closed to the last good tree |
| CI `go` job, `.github/workflows/verify.yml:62` | push / PR | red tab nobody reads (`.githooks/pre-push:8`) |
| CI `quint` job, `.github/workflows/verify.yml:72` | push / PR | same |
| CI `quint-verify`, `.github/workflows/verify.yml:83` | nightly (`.github/workflows/verify.yml:37`) | same |
| sap CI quint, `sap:.github/workflows/verify.yml:48` | push | same |
| sap `DecodeCert`, `sap:protocol/cert/decode.go:53` | every cert off the wire | none |

The talos pre-commit hook does nothing but delegate to beads
(`.githooks/pre-commit:5`); no invariant is checked before a commit.

## talos-config

| # | Invariant (short) | Enforced by | Tested by | Modelled by | Strength |
|---|---|---|---|---|---|
| 1a | wallet auth is offline EIP-191, EOA only | `config-server/ethsig/ethsig.go:34` (ecrecover only; no ERC-1271 path exists) | `config-server/ethsig/ethsig_test.go:35`, `config-server/siweoidc/siweoidc_test.go:418` | — | refused by code |
| 1b | no chain RPC in any auth path | absence: no `ethclient`/`rpc.Dial` in `config-server/` (search below) | — | — | convention |
| 1c | issuer keys wallet-rooted (derived or holding a wallet-signed speak-as) | `config-server/issuer/issuer.go:126` (speak-as nil while sealed), `config-server/issuer/issuer.go:385` `Serving()` | `config-server/hubseal_test.go:374`, `config-server/hubseal_test.go:107` | `verification/quint/hub.qnt:92` | refused by code |
| 1d | member keypair born on the member, never in transit | `config-server/nodeagent/state.go:82` (seed from `rand`), wire type `config-server/issuer/mintdevice.go:43` carries `Node` only | — | — | structural |
| 1e | machine set enumerable from git; boot token single-use | `config-server/nodeenroll.go:110` (MAC must be declared), `config-server/boottoken/boottoken.go:135` | `config-server/nodeenroll_test.go:69`, `config-server/boottoken/boottoken_test.go:55` | `verification/quint/approval.qnt:260` | refused by code (per process, see 6) |
| 1f | addresses and DNS labels derive from name / MAC | `config-server/machines/machines.go:72` `DNSName` | — | `verification/quint/enroll.qnt:107`, `verification/quint/approval.qnt:251` | modelled |
| 1g | the grant is the record; nothing depends on grantor-side state | — | — | — | convention, and see Contradictions C1 |
| 2a | servers derive; control-plane state recomputable from git + secrets | hub keys are per process: `config-server/hubseal.go:146`, `config-server/issuer/issuer.go:135`, `config-server/enroll/enroll.go:42` | `config-server/hubseal_test.go:397` | `verification/quint/hub.qnt:93`, `verification/quint/enroll.qnt:113` | modelled |
| 2b | runStrategy is the one data-plane carve-out | `k8s/apps/argocd/config.yaml:59`, `k8s/clusters/homelab/cluster.yaml:207` | — | — | convention (Surprises S4) |
| 2c | git is compiler input, never verifier input | absence: `go list -deps` of `nodeagent`, `gateway` reaches no `gitsrc`/go-git | — | — | convention |
| 2d | the hub compiles from an owner-signed tip only | `config-server/gitsrc/gitsrc.go:156`; signers from the baked tree only, `config-server/gitsync.go:65` | `config-server/gitsrc/gitsrc_test.go:210`, `config-server/gitsrc/gitsrc_test.go:298`, `config-server/gitsync_test.go:18` | — | refused by code |
| 2e | ephemeral-key actors hold no durable state; only the provisioner holds a seed | the per-process keys of 2a; the master is held by the hub process, `config-server/nodeenroll.go:98` | — | `verification/quint/hub.qnt:92` | convention for the actor split (Contradictions C3) |
| 2f | safe-to-lose caches degrade, never strengthen | `sap:protocol/clock/mark.go:89` `Restore`; `config-server/nodeagent/state.go:198` persists the mark | `sap:protocol/clock/mark_test.go:148` | `sap:verification/quint/clock.qnt:228` | tested |
| 2g | no node's disk is exempt from a wipe | — | — | — | convention |
| 3a | roots of trust are owner-held keys | admin allowlist `fly.toml:13`; signers `config-server/gitsrc/gitsrc.go:114`; push hook `.githooks/pre-push:159` | `config-server/hubseal_test.go:374` | — | refused by code |
| 3b | stated exception: first config fetch trusts web PKI | MAC-keyed serve `config-server/machines/machines.go:80` | — | — | convention (a stated hole) |
| 4 | the mesh is post-bootstrap | cluster endpoint is a LAN declaration `talos/clusters/homelab/cluster.yaml:10`; KMS on the WAN `fly.toml:18`; recovery offline `config-server/cmd/recover/main.go:61` | — | — | convention |
| 5 | single public entrypoint (443 + KMS 8443, no UDP) | `fly.toml:54`, `fly.toml:68` | — | — | convention |
| 6 | machine config hardware-selected, human-ratified, single-use | `config-server/machines/machines.go:80` (MAC selects), signed tip of 2d (ratification), `config-server/boottoken/boottoken.go:135` | `config-server/nodeenroll_test.go:69` | `verification/quint/approval.qnt:235`, `verification/quint/approval.qnt:242` | modelled; single-use is per process (C2) |
| 7 | a secret derives only from a handle that outlives it | `config-server/machines/machines.go:52` `RecoveryHandle`, `config-server/kms.go:178` | `config-server/kms_test.go:183` | — | refused by code + tested |
| 8 | secrets plaintext only in memory | decrypt at unseal into the served tree `config-server/agedecrypt.go:64`, which is tmpfs because `fly/entrypoint.sh:17` puts it under `/dev/shm`; `.gitignore` suffix rule | — | — | convention |

### Structural trade-offs (talos)

| Trade-off | Where it is checked | Strength |
|---|---|---|
| revocation latency ≥ runway | `verification/quint/runway.qnt:342` `invRunway`, run at `verification/quint/check.sh:111` and verified at `verification/quint/check.sh:119` | modelled |
| stateless verification enforces "may", never "how much" | the negative check `verification/quint/approval.qnt:283`, expected-violated at `verification/quint/check.sh:113` | modelled (as a residual that must stay violated) |
| time is a trust input | the mark: `sap:protocol/clock/mark.go:48`; consumers pass `Actor.Now()` and feed `Verified` back, `config-server/hubfacet.go:137`, `config-server/hubfacet.go:142`, `config-server/nodeagent/agent.go:820` | tested (sap) + convention at each call site |
| capability discipline ends one signed hop past the gateway | gateway strips client `X-Mesh-*` then mints, `config-server/gateway/gateway.go:94`; bridge verifies against pinned keys only, `config-server/siweoidc/siweoidc.go:142` | tested: `config-server/gateway/gateway_test.go:32`, `config-server/meshtoken/meshtoken_test.go:58` |

### Notes per talos invariant

**1a–1c.** EIP-191 recovery is the only wallet verifier: the package
doc says every wallet-gated flow reduces to it
(`config-server/ethsig/ethsig.go:1`), and nothing else imports a
contract-wallet path. EOA-only is therefore structural in ethsig and
refused in practice because a contract-wallet signature does not
recover to the allowlisted address. The issuer cannot mint while
sealed: `speakAs` is nil until the wallet signs
(`config-server/issuer/issuer.go:126`), and node enrollment checks
`Serving()` before burning the token (`config-server/nodeenroll.go:126`).

**1b.** "No chain RPC" has no refusal. The search
`rg -n "ethclient|eth_call|eth_getCode|infura|alchemy|rpc\.Dial" config-server`
returned nothing, and `config-server/go.mod` names no go-ethereum. A
future dependency would be accepted silently.

**1d.** The node mints its own seed on first run
(`config-server/nodeagent/state.go:76`). Device enrollment's request
type has a `Node` id and a wallet signature, no key material
(`config-server/issuer/mintdevice.go:44`). The hub's own
`GenerateKey` calls are all for hub actors (2a) or the per-device
presentation CA (`config-server/meshtls/authority.go:152`), not member
keys. No test asserts "no private key in transit"; it holds because no
wire type carries one.

**2c.** Both verifiers import `policy` (`go list -deps ./nodeagent`
and `./gateway` print `config-server/policy`), and that package also
holds the hub's git loaders (`config-server/policy/policy.go:305`,
`config-server/policy/pins.go:74`). Today the node uses only the
compiled vocabulary and the rotation fold
(`config-server/nodeagent/hubclient.go:160`), which it feeds from a
`#bundle`, not git. The line between "verifier" and "compiler" is a
package-internal convention one call wide.

**2d.** This is the best-enforced invariant in the repo: three layers.
The push hook refuses an unsigned tip (`.githooks/pre-push:154`); the
hub refuses to serve one (`config-server/gitsrc/gitsrc.go:156`); and
the trust anchor is read once from the baked tree, never from the
fetched one (`config-server/gitsync.go:52`). The hook is bypassable;
the hub check is not.

**7.** The only talos invariant with a test written against its own
wording: the composed config must not carry the MAC-derived passphrase
(`config-server/kms_test.go:183`), and a machine with no UUID is
refused rather than served a MAC-keyed one (`config-server/kms_test.go:186`).
The legacy derivation survives, frozen and grandfathered
(`config-server/masterderive/masterderive.go:146`).

**8.** Nothing refuses a plaintext secret. `.gitignore` ignores
`talos/clusters/**/*secrets.yaml` and `talos/talosconfig` by suffix, but
`git add -f` passes and no hook or CI job scans for plaintext.
`agedecrypt.go` writes plaintext with `os.WriteFile` beside its
ciphertext (`config-server/agedecrypt.go:64`); that path is tmpfs only
because the entrypoint stages the tree under `/dev/shm`
(`fly/entrypoint.sh:18`). The function itself does not know or check
that its root is tmpfs. In local dev the same code writes into a
checkout, where only `.gitignore` stands between plaintext and a commit.
No Kubernetes `kind: Secret` manifest exists under `k8s/` (search:
`rg -l "^kind: Secret" k8s talos`).

## sap

| # | Invariant (short) | Enforced by | Tested by | Modelled by | Strength |
|---|---|---|---|---|---|
| 1 | one primitive: the delegation cert | `sap:protocol/cert/cert.go:184` the one `Cert` shape | `sap:protocol/conformance/certs_test.go:273` | — | convention ("no second mechanism"; Surprises S2) |
| 2 | offline, receiver-rooted verification | `sap:protocol/cert/authorize.go:602` `ErrChainUnrooted`; consents must be `iss == receiver`, `sap:protocol/cert/authorize.go:362` | `sap:protocol/cert/authorize_laws_test.go:725`, `sap:protocol/cert/authorize_chain_laws_test.go:456` | `sap:verification/quint/authorize.qnt:1420`, `sap:verification/quint/authorize.qnt:1612` | refused + tested + modelled |
| 2r | rotation rooted at the pinned epoch-0 policy | `sap:protocol/cert/rotation.go:331` `Pin.Hold`, `sap:protocol/cert/rotation.go:399` `Admits` | `sap:protocol/cert/rotation_test.go:246` | `sap:verification/quint/rotation.qnt:285` | refused + tested + modelled |
| 3 | no authority above an identity | follows from 2 | as 2 | `sap:verification/quint/authorize.qnt:1420` | modelled via 2 |
| 4 | closed, versioned verb set; object in caveats | `sap:protocol/cert/cert.go:109`, `sap:protocol/cert/decode.go:64`; rotation caveats on no other verb `sap:protocol/cert/decode.go:115` | `sap:protocol/cert/cert_test.go:168`, `sap:protocol/cert/rotation_test.go:516` | — | refused + tested |
| 5 | attenuation only; unknown caveat rejects; `delegable:false` stops | intersection `sap:protocol/cert/authorize.go:864`; taint `sap:protocol/cert/authorize.go:874`; guard `sap:protocol/cert/authorize.go:857`; strict decode `sap:protocol/cert/decode.go:55` | `sap:protocol/cert/cert_test.go:151`, `sap:protocol/cert/authorize_chain_laws_test.go:575`, `sap:protocol/cert/authorize_chain_laws_test.go:657`, `sap:protocol/cert/authorize_chain_laws_test.go:703` | `sap:verification/quint/authorize.qnt:1672`, `sap:verification/quint/authorize.qnt:1713`, `sap:verification/quint/authorize.qnt:1729`, `sap:verification/quint/authorize.qnt:1776` | refused + tested + modelled |
| 6 | revocation is expiry; no revocation lists; rotation `exp` bounds assembly | `sap:protocol/cert/authorize.go:211` (`effExp > now`); `sap:protocol/cert/rotation.go:195` checks `now`, `sap:protocol/cert/rotation.go:207` does not | `sap:protocol/cert/rotation_test.go:394` | `sap:verification/quint/rotation.qnt:314` | refused + tested; "no lists" contradicted (C4) |
| 7 | private keys born where they live, never travel | `sap:protocol/spawn/spawn.go:172` `Intro` has no key slot; provisioner sees an opaque blob `sap:protocol/provisioner/provisioner.go:93` | — | — | structural |
| 8 | stateless verification enforces "may", never "how much" | volatile seq high-water mark `sap:protocol/actor/actor.go:12` | — | `sap:verification/quint/rotation.qnt:344` (the restart residual) | modelled (residual) |
| 9 | time: lw over rooted `iat`, `now = max(local, lw)` | `sap:protocol/clock/mark.go:48`, `sap:protocol/clock/mark.go:70`; rooting `sap:protocol/cert/authorize.go:193` | `sap:protocol/clock/rooted_laws_test.go:327`, `sap:protocol/clock/rooted_laws_test.go:398`, `sap:protocol/clock/mark_test.go:148` | `sap:verification/quint/clock.qnt:228`, `sap:verification/quint/clock.qnt:244` | refused + tested + modelled |
| 10 | zero economic enforcement in the core | absence: `sap:protocol/go.mod:5` names no chain client; postage is PoW `sap:protocol/postage/postage.go:87` | — | — | convention |
| 11 | raw addresses only in short-lived bootstrap artifacts | the Intro carries a signed, expiring reach-me-at `sap:protocol/spawn/spawn.go:166` | — | — | convention |
| 12 | delivery deliberately weak; mailboxes volatile | drop on full mailbox `sap:protocol/actor/actor.go:28` | `sap:protocol/actor/actor_test.go:969` | — | tested (one aspect) |
| 13 | compute rented; leases passive; provisioner never learns birth | image by digest `sap:protocol/provisioner/provisioner.go:165`; `Sweep` lapses unrenewed leases `sap:protocol/provisioner/provisioner.go:289`; opaque intro `sap:protocol/spawn/spawn.go:17` | `sap:protocol/provisioner/provisioner_test.go:460` | — | refused + tested |
| 14 | the protocol is its written definition | conformance vectors `sap:protocol/conformance/chains_test.go:360`, `sap:protocol/conformance/rotations_test.go:167` | same | — | tested, with listed leniencies D1–D11 (S3) |

### Structural trade-offs (sap)

| Trade-off | Where it is checked | Strength |
|---|---|---|
| revocation latency ≥ renewal beat | consequence of 6 | modelled at talos level only (`verification/quint/runway.qnt:342`) |
| root capture bounded by the identity's own policy | `sap:verification/quint/rotation.qnt:276` `invThiefNeverAdvances`, `sap:verification/quint/rotation.qnt:299`; residual `sap:verification/quint/rotation.qnt:339` expected-violated at `sap:verification/quint/check.sh:54` | modelled + tested (`sap:protocol/cert/rotation_test.go:283`) |
| birth trust equals compute trust | — | convention (a stated hole) |
| postage is detection-and-response | — | convention (a stated hole) |

### Notes per sap invariant

**4 and 5 at the wire.** `DecodeCert` is the single choke point: strict
JSON (`sap:protocol/cert/decode.go:55`), closed verbs
(`sap:protocol/cert/decode.go:64`), wildcard-target shape
(`sap:protocol/cert/decode.go:80`), rotation caveats only on
`rotate-root` (`sap:protocol/cert/decode.go:115`). The in-process taint
check in `sigOK` is kept for model fidelity and cannot be reached from
the wire (`sap:protocol/cert/authorize.go:205`). A cert built in
process and handed to `Authorize` without decoding skips the strict
decode; the `Unknown` taint is then the only guard.

**5, intersection.** `intersectStr` returns the empty set when either
side is empty (`sap:protocol/cert/authorize.go:882`): empty means
"nothing", not "anything", so a link that omits a caveat cannot widen.
The one widening-looking rule, the `*` target, is handled by
`intersectTarget` (`sap:protocol/cert/authorize.go:908`) and modelled
by `invWildcardTargetNeverWidens` (`sap:verification/quint/authorize.qnt:1765`).
Postage is monotone, not intersected: a child may add it where the
parent had none (`sap:protocol/cert/authorize.go:870`). That is adding
a caveat, which invariant 5 allows.

**9 at the consumer.** `Authorize` takes `Now` as a plain integer
(`sap:protocol/cert/authorize.go:55`); whether that integer came from a
mark is the caller's discipline. Both talos callers pass `Actor.Now()`
and feed `res.Verified` back to the mark
(`config-server/hubfacet.go:137`, `config-server/nodeagent/agent.go:825`),
as do sap's own actor and relay gate (`sap:protocol/actor/actor.go:652`,
`sap:actors/relaygate/gate.go:182`). A new caller passing
`time.Now().Unix()` would compile and lose rollback protection
silently.

**12, 13.** The provisioner's lease table is "a cache, not a record"
(`sap:protocol/provisioner/provisioner.go:26`), rebuilt by `Adopt` from
the driver at start. Lease passivity is enforced twice: by the platform
deadline where one exists and by `Sweep` while the process lives
(`sap:protocol/provisioner/provisioner.go:21`).

## Convention only, ordered by cost of a silent violation

Cost = how bad, and how long unnoticed, a violation would be.

1. **talos 8, plaintext secrets only in memory.** Guard: `.gitignore`
   and the `/dev/shm` staging in `fly/entrypoint.sh:17`. A forced add
   or a new secret file outside the ignored suffix lands in git, and
   git history is permanent. No scanner exists. Highest cost.
2. **sap 7, private keys never travel.** Guard: no wire type has a
   key slot (`sap:protocol/spawn/spawn.go:172`,
   `config-server/issuer/mintdevice.go:43`). A field added to the Intro
   or a kit would move key material across the wire with nothing red.
   The root of the whole self-rooted model.
3. **talos 2c, verifiers never read git.** Guard: import hygiene inside
   one package (`config-server/policy/policy.go:305` sits beside the
   vocabulary the node uses). A verifier calling `policy.Load` would
   turn offline authority into a git-dependent check, invisible to
   every test.
4. **sap 1, one primitive.** No check stops a second authority
   mechanism. Two already sit in the repo outside the protocol module
   (S2). Each one is an authority path the Quint models do not see.
5. **talos 5, single public entrypoint.** `fly.toml` is the whole
   guard; a `[[services]]` block with `protocol = "udp"` deploys. Cost:
   a new public surface; noticed only by reading `fly.toml`.
6. **talos 4, mesh post-bootstrap.** The LAN endpoint is a git value
   with a comment (`talos/clusters/homelab/cluster.yaml:4`). Reverting
   it to a mesh address reintroduces the closed 2026-09-20 dependency;
   noticed when the relay is down during a rejoin.
7. **talos 1b / sap 10, no chain in auth or messaging.** Absence of a
   dependency. Cost is high but the change would be large and visible
   in `go.mod` review.
8. **talos 1g, grantor-side state is non-authoritative.** Already
   leaned on for availability (C1).
9. **talos 2e, actor split of the seed.** Not built yet (C3).
10. **sap 11, raw addresses only in bootstrap artifacts.** Endpoints
    are opaque transport-tagged strings in caveats
    (`sap:protocol/cert/cert.go:161`); nothing rejects a literal
    `ip:port` in durable state.
11. **talos 2g, no disk exempt from a wipe** and **2b, one carve-out.**
    Operational; a violation shows up at the next reinstall.

## Contradictions and tensions

Stated with both sides. None is fixed here.

**C1. Relay admission depends on grantor-side state (talos 1g).** The
invariant: grantor-side state about issued authority is "a log or
projection at most — and nothing may depend on it"
(`docs/desired-state/invariants.md:40`). The code: the relay gate
decides from "the witnessed, non-blocklisted members"
(`config-server/relayadmit.go:28`), i.e. the Issuer's beat-witnessed
name map (`config-server/issuer/issuer.go:128`), and the deployment
enforces it (`fly.toml:38`). The code's own defence is that admission
is "a transport courtesy … never an authorization" and that losing the
cache degrades to open (`config-server/relayadmit.go:32`). That holds
for authority. For availability it does not: a warm hub that has not
yet re-witnessed a member refuses that member the only path to
`#bundle` (the hub is relay-only, `config-server/relayadmit.go:13`).
Either the invariant's "nothing" means "no authority decision", or the
gate depends on what the invariant forbids.

**C2. "Single-use" approval is single-use per process (talos 6).** The
invariant calls approval "per-machine, single-use"
(`docs/desired-state/invariants.md:147`). The guard is "the volatile
single-use guard: tokens this process redeemed"
(`config-server/boottoken/boottoken.go:124`); a redeploy inside the
token TTL forgets it. This is accepted (ADR-0015) and kept honest by a
negative model check (`verification/quint/approval.qnt:283`,
`verification/quint/check.sh:113`), but the invariant text does not
carry the qualifier.

**C3. "Only the provisioner holds a secrets seed" (talos 2e).** The
invariant names the provisioner as the one seed holder
(`docs/desired-state/invariants.md:76`). The code has no provisioner
actor: the master sits on the hub manager and the node-enroll HTTP
handler reads it directly (`config-server/nodeenroll.go:98`), by
decision talos-config-488 "until Provisioner-as-actor lands"
(`config-server/nodeenroll.go:15`). The seed is still memory-only, so
the outcome sentence ("kill any hub process and lose nothing") holds;
the actor boundary does not exist yet.

**C4. "No revocation lists" vs the blocklist (sap 6).** sap's invariant
says "No revocation lists" (`sap:docs/desired-state/invariants.md:47`).
`protocol/cert` carries one: `Input.Blocklist`
(`sap:protocol/cert/authorize.go:59`), checked at
`sap:protocol/cert/authorize.go:763`, and modelled
(`sap:verification/quint/authorize.qnt:1511`). sap's domain model
reconciles it by scope: the blocklist belongs to the "Membership
profile … not the core" (`sap:docs/desired-state/domain-model.md:449`).
talos names it "the one negative receiver-side table we tolerate"
(`docs/desired-state/invariants.md:172`). The invariant text has no
such carve-out, and the code lives in the protocol module.

**C5. talos 5's "not yet true" note is stale.** The invariant says the
protocol network's surface "is not built — sovereign actors still home
on the hub's relay and the lighthouse runs in the cluster"
(`docs/desired-state/invariants.md:135`). The deployment says the
opposite since the same date: the provisioner's relay and lighthouse
are the protocol network's own fly app
(`k8s/apps/sap-provisioner/deployment.yaml:16`,
`k8s/apps/sap-provisioner/deployment.yaml:129`), and that app declares
itself "not dependent on" the hub (`sap:actors/net/fly.toml:5`). The
second rule may now be a description, not a target. I did not check
that nothing else in the cluster still homes on the hub relay.

## Surprises

- **S1. The best-guarded invariant is not a security property of
  authority but of input.** talos 2d (signed tip) has a hook, a
  run-time refusal and tests. talos 8 (plaintext) has none of those.
- **S2. Two authority mechanisms beside the cert exist in sap.** The
  agent's web login is an HMAC-signed principal cookie, also accepted
  as a bearer (`sap:agent/parent/oidc.go:404`,
  `sap:agent/parent/oidc.go:428`). The relay gate's claim is an
  unsigned bearer naming an id (`sap:actors/relaygate/server.go:45`),
  documented as "not a credential". Invariant 1 is written for the
  protocol; whether `agent/` and `actors/` are inside "the protocol"
  for invariant 1 is not stated. talos states its own such artifact,
  `meshtoken`, as "not a protocol cert class"
  (`config-server/meshtoken/meshtoken.go:11`).
- **S3. sap 14 sanctions known code-vs-text gaps.** The spec lists
  eleven places where `protocol/` is more lenient than the text
  (`sap:docs/spec/README.md:51` to 61). D8 and D10 (unknown keys
  ignored in status and facet payloads) sit beside invariant 5's
  fail-closed rule; they concern payloads, not caveats, so they do not
  contradict 5, but a reader of 5 alone would expect strictness
  everywhere. D11 means the mark folds fewer rooted certs than
  invariant 9 describes; that is the safe direction (a weaker mark).
- **S4. The data-plane carve-out is "one field, one kind", but the
  kind is every VirtualMachine.** The invariant says
  `/spec/runStrategy` "on the win2k25 VirtualMachine"
  (`docs/desired-state/invariants.md:55`); ArgoCD ignores the field on
  every `kubevirt.io_VirtualMachine` (`k8s/apps/argocd/config.yaml:59`).
  Today win2k25 is the only one (`k8s/apps/vms/win2k25-vm.yaml:10`), so
  the two agree in effect; a second VM inherits the carve-out without
  the argument the invariant asks for.
- **S5. CI cannot see the iroh-tagged suites.** The `go` job runs
  untagged tests (`.github/workflows/verify.yml:62`); the tagged suite
  runs only inside `nix build`, per AGENTS.md. Every "tested" cell
  above that touches the hub's iroh path rests on that build.
- **S6. Models are run, and the runs are honest about residuals.**
  Three residuals are checked as must-stay-violated
  (`verification/quint/check.sh:113`, `sap:verification/quint/check.sh:54`,
  `sap:verification/quint/check.sh:55`), so closing a documented hole
  is itself noticed.

## Open questions

- **Q1.** Does invariant 1's "nothing may depend on it" mean
  authority only? If yes, C1 is a wording fix; if no, the relay gate
  needs a design that admits from presented certs. Settled by the
  owner ruling on the wording.
- **Q2.** Is `agent/` (and `actors/relaygate`) inside sap invariant 1's
  scope? Settled by one sentence in sap's invariants or ADR-0013.
- **Q3.** Is the blocklist in `protocol/cert` a protocol feature that
  invariant 6 should carve out, or a consumer concern that should leave
  the module? Settled by an ADR in sap.
- **Q4.** Does anything in the cluster still home on the hub relay
  (C5)? Settled by reading every `-relay=` flag under `k8s/apps/`; I
  read only the two `sap-*` apps.
- **Q5.** Is there a plaintext-secret scan anywhere outside these two
  repos (a forge-side hook, a CI job on another runner)? I found none
  in-repo.
- **Q6.** `boottoken.Seen` is single-use per process; does fly ever run
  two hub machines at once? `fly.toml:59` sets `min_machines_running =
  1`, not a maximum. Two concurrent machines would make "per process"
  "per machine" too. Settled by `fly scale show` (not run: no network).

## How this was verified

Run (all green on this tree):

- `cd config-server && go test ./...` → 20 `ok` packages, exit 0.
- `cd ~/git/sap/protocol && go test ./...` → all packages `ok`, exit 0.
- `verification/quint/check.sh run` (on a copy, via
  `nix shell --offline --inputs-from . nixpkgs#quint`): every
  `invAll` "[ok] No violation found";
  `approval.residualTokenReplayAcrossRedeploy violated as documented`;
  exit 0.
- sap `verification/quint/check.sh run` (on a copy, same quint): all
  `quint test` witnesses passed; authorize `invAll`,
  `invTrivialPinsPreserveVerdicts`, clock and rotation `invAll`
  "[ok] No violation found"; both rotation residuals "violated as
  documented"; exit 0.
- `go list -deps ./nodeagent ./gateway ./meshtoken | grep -E "go-git|gitsrc|policy|machines"`
  → only `config-server/policy` for nodeagent and gateway.

Searches behind absence claims:

- `rg -n "ethclient|eth_call|eth_getCode|infura|alchemy|rpc\.Dial" config-server` → none.
- `rg -n -i "bearer|hmac\.New|Authorization\"" ~/git/sap --type go` → the S2 hits.
- `rg -n "ObserveAll|clock\.Mark|Now:" config-server` → the two callers in the 9 note.
- `rg -l "^kind: Secret" k8s talos` → none.
- `rg -n "ignoreDifferences|runStrategy" k8s` → the S4 hits.

Only read, not executed: the pre-push hooks, the workflows, `fly.toml`,
the k8s manifests, the Apalache `verify` tier (nightly; not run here).
The strength column reflects what the code and tests say, not a
mutation run: a test listed as guarding an invariant was read, not
mutated.
