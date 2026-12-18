# Hub actors "cut by key, not by module" (ADR-0024), through Hickey's simplicity lens

> Method: structural simplicity review (Rich Hickey, "Simple Made Easy", via `/skill:hickey`): what is braided together, what is split apart. Scope: the hub's Issuer / Enroll / (unbuilt) Provisioner / shell as built in `config-server/`, against ADR-0024 and the domain model §"Hub actors". Read against talos-config a82bdbe and sap 9f064ec.

## Method

I read the design docs first, then the code that carries out the cut. I listed the concerns. Then I ran the skill's layers in order: fragmentation (one domain thing split apart),
concept multiplication (two things for one concern), the pattern catalogue, entanglement
(locks, ordering, shared mutable state). Every finding gets a severity and a concrete
simpler alternative. I only read; I ran no code (the skill is analytical by design).

What the lens can show: places where one decision lives at several sites; places where a value
is stored twice and kept in step by convention; places where one function does two jobs, so a
caller has to special-case it; places where the doc's picture and the code's picture
disagree about what is *one thing*.

What it cannot show: whether the boundaries sit on the right axes of change (that is
`/skill:lowy`, a sibling worker); whether the security argument holds (an attacker method
would); runtime behaviour. Where a finding depends on behaviour, I mark it as read but not
run. The skill also forbids a "what's simple" section. The brief asks for a "leave alone"
list, so the brief wins: it comes last, and every item on it names the simpler alternative
I considered and why that alternative loses.

## The design as built (prelude)

- **The cut.** An actor *is* a keypair. Exactly one hub key, `hubkey`, is the `aud` of the
  wallet's `speak-as`, and only it signs certs (`docs/desired-state/domain-model.md:202`,
  ADR option B at `docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:80`).
- **Issuer** = `hubkey` plus a protocol `actor.Actor` (`config-server/issuer/issuer.go:110`).
  `newHubManager` generates the key (`config-server/hubseal.go:146`). The same key goes to the
  iroh binder and to `issuer.NewWithKey` (`config-server/hubseal.go:165`), over one
  `actor.Multi` of the in-memory and iroh wires (`config-server/hubseal.go:161`).
- **Facets.** `#renew` is wrapped with seal and blocklist checks
  (`config-server/issuer/issuer.go:161`). `#bundle` (`config-server/issuer/bundle.go:237`) and
  `#mint-device` (`config-server/issuer/mintdevice.go:150`) are registered at
  `config-server/issuer/issuer.go:181`. The stream facet `hub-http` is decided in package
  `main` (`config-server/hubfacet.go:119`) and serves only `/config`
  (`config-server/hubfacet.go:237`).
- **Unseal.** `hold` signs hubkey's consent to the wallet for the beat facets, with
  `target: wallet` (`config-server/issuer/issuer.go:308`). It adds sibling consents
  (`config-server/issuer/mintdevice.go:122`) and installs both through `Actor.Hold`
  (`config-server/issuer/issuer.go:325`).
- **Enroll** is its own key on the in-memory network (`config-server/enroll/enroll.go:41`) and
  only `Send`s `#mint-device` (`config-server/enroll/enroll.go:75`). Its HTTP handlers and
  device-flow store live in package `main` (`config-server/deviceenroll.go:119`).
- **Provisioner** is not built (thread `kckm`,
  `docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:18`). The master
  (seed) lives on `hubManager` (`config-server/hubseal.go:120`). Boot-token enrollment is an
  HTTP handler that calls `Issuer.Mint` directly (`config-server/nodeenroll.go:135`).
- **The hub as caller** mints a member cert for its own key (`config-server/hubcaller.go:91`)
  and compiles its own grants (`config-server/hubcaller.go:96`).
- **Grants.** `policy.Compile` is pure. It emits `target: ["*"]` grants
  (`config-server/policy/policy.go:468`), and the Issuer signs them at `#bundle`
  (`config-server/issuer/bundle.go:264`).

```mermaid
flowchart LR
  W[Wallet] -- speak-as --> I
  subgraph proc[hub process]
    I["Issuer (hubkey)<br/>issuer/"]
    E["Enroll (own key)<br/>enroll/"]
    M["hubManager (shell + seed)<br/>hubseal.go"]
    HF["hub-http receiver<br/>hubfacet.go"]
    HC["hub as caller<br/>hubcaller.go"]
    DE["device handlers<br/>deviceenroll.go"]
    NE["boot-token handler<br/>nodeenroll.go"]
  end
  DE --> E -- "#mint-device (envelope)" --> I
  NE -- "Issuer.Mint (Go call)" --> I
  HC -- "Issuer.Mint + Actor.Signer" --> I
  HF -- "Actor.Authority/Signer/Pins" --> I
  M --> I
```

## 1. Concerns identified

| # | Concern | Where it is decided |
|---|---|---|
| C1 | Holding authority (speak-as, consents, pins) | `config-server/issuer/issuer.go:299`, `config-server/hubseal.go:208` |
| C2 | Signing certs with hubkey | 7 sign sites, see F7 |
| C3 | Compiling the recipe for a caller | `config-server/policy/policy.go:451` |
| C4 | Admitting a member (wallet approval or boot token) | `config-server/issuer/mintdevice.go:150`, `config-server/nodeenroll.go:104` |
| C5 | Replay protection for admissions | `config-server/deviceenroll.go:244`, `config-server/nodeenroll.go:130` |
| C6 | Directory (name map witness cache) | `config-server/issuer/namemap.go:61` |
| C7 | Exclusion (blocklist) | 4 read sites, see F4 |
| C8 | Liveness of the identity (sealed / nag) | `config-server/issuer/issuer.go:385` |
| C9 | Wires (memory, iroh actor ALPN, stream ALPNs) | `config-server/hubseal.go:139`, `config-server/hubiroh.go:33` |
| C10 | Secrets seed (master): KMS, boot tokens, age decrypt | `config-server/hubseal.go:483` |
| C11 | The hub's own caller identity | `config-server/hubcaller.go:72` |

All eleven can be named cleanly, which says the domain vocabulary is good. The findings
below are about where these concerns are *placed*, not whether they exist.

## 2. Fragmentation findings

Invariants that couple parts, written out (Layer 2 step 1):

- I-a: "The Issuer's held speak-as equals the actor's held speak-as." Kept by `hold` and `Seal`
  writing both (`config-server/issuer/issuer.go:324`, `config-server/issuer/issuer.go:339`).
- I-b: "The hub's pins equal the actor's pins." Kept by `reloadPins` writing `m.pins` and then
  calling `holdPins` (`config-server/hubseal.go:241`, `config-server/hubseal.go:284`).
- I-c: "hubkey's consents to the wallet cover beat facets ∪ stream facets, and all expire with
  the speak-as." Split between `hold` and `streamConsent` (`config-server/hubfacet.go:89`).
- I-d: "Every grant the hub signs for a caller is `Compile(recipe, caller)` signed by hubkey."
  Written twice (`config-server/issuer/bundle.go:264`, `config-server/hubcaller.go:96`).
- I-e: "A name-map entry is dialable iff `NameEntry.Live`" (`config-server/issuer/namemap.go:53`).
  Re-derived at `config-server/hubcaller.go:127`.
- I-f: "A device approval is valid iff the wallet the Issuer speaks for signed it." Checked
  against a different wallet set first, at `config-server/deviceenroll.go:144`.

**F1. The hub-key consent to the wallet is fragmented (I-c).** The domain model names one
consent shape, "the hub's consent shape stays `target: {hubkey, wallet}`"
(`docs/desired-state/domain-model.md:603`). The code has two certs with two lifecycles. The
beat consent, `target: [wallet]`, is signed in `hold` and installed via `Actor.Hold`
(`config-server/issuer/issuer.go:304`). The stream consent, `target: [hubkey]`, is signed
lazily in package `main` and cached by `forExp` (`config-server/hubfacet.go:99`). It is
appended per connection (`config-server/hubfacet.go:121`). The cache key and the append are
the reconciliation machinery the skill warns about: the whole set of consents exists only at
read time, inside `authorizeStream`.

**F2. Speak-as and pins are each stored twice (I-a, I-b).** `Issuer.speakAs`
(`config-server/issuer/issuer.go:126`) duplicates the actor's `SpeakAs`, which `Hold` sets
(`sap:protocol/actor/actor.go:280`). `hubManager.pins` (`config-server/hubseal.go:77`)
duplicates the actor's pins (`sap:protocol/actor/actor.go:293`). Readers pick whichever copy is
at hand. `authorizeStream` reads the actor's (`config-server/hubfacet.go:120`). `Serving`,
`Mint` and `isBeatGrant` read the Issuer's (`config-server/issuer/issuer.go:191`). `admitsRoot`
reads the hub's (`config-server/hubseal.go:256`).

**F3. The grant-minting derivation is written twice (I-d).** `bundleHandler` loops over
`policy.Compile` and signs with `i.signer` (`config-server/issuer/bundle.go:264`). `present`
repeats the loop and signs with `m.issuer.Actor.Signer` (`config-server/hubcaller.go:97`). Same
key, two handles to it, two copies of the loop.

**F4. The liveness rule is re-derived (I-e).** `NameEntry.Live` exists because the rule "had
been written twice" (talos-config-6tgj, `config-server/issuer/namemap.go:47`). `dialMember`
writes a third version that leaves out the member-expiry half
(`config-server/hubcaller.go:127`). It is correct today only because `nameMap` has already
evicted expired members (`config-server/issuer/namemap.go:81`).

**F5. Device approval is verified twice, against two wallet sets (I-f).** The shell recovers
the signer and checks it against the whole admin allowlist (`config-server/deviceenroll.go:140`
to 146). The Issuer recovers it again and checks it against the one wallet it speaks for
(`config-server/issuer/mintdevice.go:166`). With two admin wallets, an approval by the wallet
that did not unseal passes the shell and is refused one hop later (read, not run).

**F6. The Enroll actor is split across three homes.** The domain model's Enroll is a key plus
WAN handlers plus a device-flow store (`docs/desired-state/domain-model.md:235`). In code, the
key and `Send` are in `config-server/enroll/enroll.go:68`. The handlers, the signature check and
the nonce store are in package `main` (`config-server/deviceenroll.go:212`). The package says
so itself (`config-server/enroll/enroll.go:10`). So "Enroll" in the code is an 80-line courier.
The concern the ADR gives Enroll (device flow, approval, replay) lives in the shell.

## 3. Concept multiplication

**F7. One actor, signing from four files.** "Only that actor signs certs"
(`docs/desired-state/domain-model.md:211`) holds at the level of the key. The code that signs
with hubkey is spread out:

| Site | What it signs |
|---|---|
| `config-server/issuer/issuer.go:304` | consent to wallet (beat) |
| `config-server/issuer/issuer.go:440` | member cert |
| `config-server/issuer/issuer.go:450` | beat grant |
| `config-server/issuer/mintdevice.go:128` | sibling consents |
| `config-server/issuer/bundle.go:265` | compiled grants |
| `config-server/hubfacet.go:99` | consent to wallet (stream) |
| `config-server/hubcaller.go:97` | compiled grants (self) |

Package `main` reaches into `issuer.Actor` for `Signer`, `Authority`, `Pins` and `Observe`
(`config-server/hubfacet.go:134`, `config-server/hubfacet.go:142`). The Issuer *actor* is the
`issuer` package plus `hubfacet.go`, `hubcaller.go` and part of `hubseal.go`. The cut by key
is clean. The code is cut by build tag and by "who needed it first".

**F8. Three entry paths into `Mint`.** `#mint-device` arrives as an envelope from a consented
sibling (`config-server/issuer/mintdevice.go:169`). Boot-token enrollment calls `Mint` directly
(`config-server/nodeenroll.go:135`). The hub's self-cert also calls it directly
(`config-server/hubcaller.go:91`). The actor boundary, with its consent, envelope and Kit
encode/decode, is enforced for one caller out of three. The ADR's `#mint-machine` facet
(`docs/desired-state/domain-model.md:234`) has no code. Its stand-in is the direct call
(decision `488`, `config-server/nodeenroll.go:13`).

**F9. Two mechanisms for "a grant that outlives hubkey".** The beat grant and the beat consent
name the wallet (rule F, protocol ADR-0003; `config-server/issuer/issuer.go:454`). Compiled
grants, including those for `hub-http`, carry `target: ["*"]` (protocol ADR-0004) and fold onto
a consent that names hubkey (`config-server/hubfacet.go:103`). ADR-0024 (2026-09-16) predates
ADR-0004 (proposed 2026-09-18, `sap:docs/technical/adrs/0004-target-wildcard.md:1`). ADR-0004
keeps rule 4 untouched and rejects generalising ADR-0003
(`sap:docs/technical/adrs/0004-target-wildcard.md:69`). It does not ask whether the beat grant
could itself be a `"*"` grant. I infer that it could: a `"*"` beat grant would be honoured at
any receiver holding a live consent to the wallet for `#renew`/`#bundle`, which today is exactly
the live hub. The hub would then carry one consent shape. This is not verified; see Open
questions.

## 4. Structural pattern matches

**F10. `Mint` braids signing with witnessing (callback over mutable state).** `Mint` signs, then
writes the member into the name map (`config-server/issuer/issuer.go:467`). The write is skipped
for the hub's own key, a special case that exists only because `present` reuses `Mint`. The
ordering matters at the device path. `verifyAndMint` mints, and only *then* does
`handleMeshEnroll` redeem the nonce (`config-server/deviceenroll.go:244`). The witness has
already happened by then. A request refused for a replayed or never-issued nonce has still
written a fresh-`iat` member cert into the directory that `#bundle` ships, that `SortNewest`
orders dials by (`config-server/issuer/namemap.go:184`), and that the relay gate admits
(`config-server/relayadmit.go:67`). The header of `#mint-device` says a replay "re-mints the
same kit to the same node — the node already holds it"
(`config-server/issuer/mintdevice.go:13`). That was true before 5gz added the witness at
`Mint`. The boot-token path orders this correctly: it `Use`s the token before `Mint` and
`Release`s it on failure (`config-server/nodeenroll.go:130`). Read, not run.

**F11. Exclusion is a scattered conditional, with three failure modes (C7).**

| Site | Policy load error ⇒ |
|---|---|
| `config-server/issuer/bundle.go:214` (`#renew`) | refuse (fail closed) |
| `config-server/issuer/bundle.go:244` (`#bundle`) | refuse (fail closed) |
| `config-server/hubfacet.go:126` (`hub-http`) | blocklist ignored (fail open) |
| `config-server/issuer/namemap.go:117` (`NameMap`, relay gate) | unfiltered (documented) |

`PolicySource` also braids the recipe with the blocklist (`config-server/issuer/bundle.go:58`).
`blocked` loads and parses the whole recipe to read the list
(`config-server/issuer/bundle.go:218`). So a recipe that fails to parse stops every `#renew`,
which is a facet that never reads the recipe.

**F12. "Not serving" is two mechanisms plus pre-checks (C8).** A sealed Issuer holds no
consents (`config-server/issuer/issuer.go:340`), so the inbox refuses before any handler runs.
I infer the refusal is `unauthorized` (`sap:protocol/actor/actor.go:385`). The nag window is a
handler check (`config-server/issuer/issuer.go:390`). `Serving()` is also called in each
handler, in `Mint`, and in four HTTP handlers (`config-server/deviceenroll.go:147`,
`config-server/nodeenroll.go:126`). Some of those pre-checks have a stated reason: don't burn a
token, don't waste a wallet act. The in-handler sealed branch is reachable only by calling a
handler directly, which is what the test does (`config-server/issuer/issuer_test.go:151`).

**F13. `hubManager` is an object braiding seven concerns.** Seal state of the master (C10), the
Issuer (C1), pins (C1), Enroll, the wan endpoint and its location publisher (C9), the
stream-consent cache (F1), the caller-bundle cache (C11), and the boot-token seen-set (C5):
`config-server/hubseal.go:54` to 121. The ADR assigns the seed and the seen-set to the
Provisioner (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:138`).
Here they sit beside everything else, behind one `mu` that guards both `master` and `pins`
(`config-server/hubseal.go:119`).

**F14. Temporal coupling in authority installation.** `Admit` reads `speakAs` under the lock,
releases it, then calls `hold(*sa)` (`config-server/issuer/mintdevice.go:110` to 113). A `Seal`
landing in between, from `reloadPins` (`config-server/hubseal.go:248`), would be undone. `hold`
likewise signs outside the lock and installs inside it. A `Seal` that lands while an `Unseal` is
mid-`hold` is overwritten. Today `Admit` runs only at construction
(`config-server/hubseal.go:174`), so the first race is latent. The second needs a pin reload
during an unseal. The sap actor added `EditConsents` for this exact interleaving
(`sap:protocol/actor/actor.go:308`). The hub does not use it.

**F15. The beat grant is recognised by shape.** `isBeatGrant` re-derives "is this the Kit's
beat grant" by comparing it with what `Mint` signs: order-sensitive `slices.Equal` on facets,
and target equal to the *current* speak-as issuer (`config-server/issuer/issuer.go:190`). The
property "this is a beat grant" is known at signing time and then thrown away, to be
reconstructed at renew time.

## 5. Severity

| Finding | Blast radius | Change friction | Reasoning load |
|---|---|---|---|
| F1 consent split | hub-http + beat authz | High: change one consent, forget the other | "and then authorizeStream appends…" |
| F2 double state | every reader of speak-as/pins | Medium | must know which copy a reader uses |
| F3 compile+sign ×2 | grants the hub presents vs ships | Low | low |
| F4 liveness ×3 | hub dials | Low | relies on eviction elsewhere |
| F5 approval ×2 | device enrollment | Low | two wallet sets |
| F6 Enroll split | device enrollment | Medium (promotion story) | "Enroll" names two things |
| F7 sign sites | any hubkey cert | Medium | four files to audit "only the Issuer signs" |
| F8 Mint paths | all admissions | Medium (Provisioner build) | "but only if called via the actor" |
| F9 two target rules | beat + compiled grants | High: protocol-level | two rules for one property |
| F10 mint/witness | directory + relay gate | Low code, real ordering bug | "but only if the nonce…" |
| F11 blocklist ×4 | exclusion | Medium | three failure modes |
| F12 not-serving | every facet | Low | two mechanisms |
| F13 hubManager | whole shell | High | seven concerns, one lock |
| F14 install races | seal state | Low today | lock-then-unlock-then-act |
| F15 shape match | renew lifetime | Low | coupled to Mint's literal |

## 6. Simplifications

Each is a sketch, not a change. No code was edited.

- **F1.** Sign one consent in `hold`. Simplest is two certs installed together, beat facets with
  `target: [wallet]` and stream facets with `target: [hubkey]`. Then `authorizeStream` reads
  `Actor.Authority()` only, and `streamConsent` and its cache disappear.
  ```go
  consents := []cert.Cert{beatConsent, streamConsent} // both signed in hold, Exp = sa.Exp
  i.Actor.Hold(append(consents, siblings...), []cert.Cert{sa})
  ```
- **F2.** Drop `Issuer.speakAs`. `SpeakAs()` returns `Actor.Authority()`'s speak-as. Drop
  `hubManager.pins` and read `Actor.Pins()`, keeping only `pinOrder` if order still matters.
- **F3 + F7.** One method on the Issuer, `SignedGrants(caller policy.Caller) ([]cert.Cert,
  error)`, used by `bundleHandler` and `present`. Move `streamConsent` into the Issuer (F1).
  Then every hubkey signature is inside `config-server/issuer/`, and `issuer.Actor.Signer` can
  stop being reached from `main`.
- **F4.** `dialMember` filters with `e.Live(now)`.
- **F5.** The shell stops recovering the signer. It forwards the request and maps
  `ErrNotApproved` to 403. The Issuer's check is the one that holds authority (see Leave alone).
- **F6.** Move the device-flow store and nonce handling into `enroll/`, or say in the domain
  model that "Enroll" is the courier key only and the flow lives in the shell. Either way, one
  meaning.
- **F8.** Give boot-token enrollment the same shape as devices: an in-process courier key the
  Issuer `Admit`s for `mint-machine`, with the token check inside the request. This is ADR-0009
  "driver half" territory (`kckm`). For the self-cert, see F10.
- **F9.** Kit beat grant as `target: ["*"]`, facets `[#renew, #bundle]`. The hub's beat consent
  targets hubkey, like the stream one. Rule F then serves only kits minted before the change,
  until they renew. Open question below.
- **F10.** Split `Mint` into `signMember(node, name, groups)` and `Kit` assembly. Witnessing
  becomes the caller's act at the point of delivery. The device handler witnesses after
  `redeemNonce`, the boot-token handler after `Use`. `present` calls `signMember` and needs no
  special case.
  ```go
  kit, err := iss.Mint(node, name, groups) // pure: no directory write
  if !redeemNonce(nonce) { return refuse }
  iss.Witness(kit.Member)
  ```
- **F11.** Split `PolicySource` into `Recipe()` and `Blocklist()`. One method
  `Issuer.Excluded(id) error` that fails closed, used by all four sites.
  `NameMap()` documents its exception by calling something with a different name.
- **F12.** Choose one gate. Either seal and nag both drop consents (nag = `Hold(nil, nil)` with
  the speak-as kept for `/status`), so the inbox refuses uniformly, or both stay handler
  checks. The HTTP pre-checks stay; they are UX.
- **F13.** Split `hubManager` into `seed` (master, seen-set, KMS: the Provisioner's state,
  ready to move), `identity` (Issuer, pins, the unseal pair), and `wire` (wan, location).
  `server` composes them.
- **F14.** `Admit` only before `Listen`, enforced by an error. `hold` and `Seal` take one
  generation counter, and `hold` installs only if no `Seal` has bumped it. Or use
  `Actor.EditConsents`.
- **F15.** Recognise by `cav.facet ⊇ BeatFacets && target == [wallet]` as a set, or tag the beat
  grant as a distinct thing at `Mint` (a `BeatGrant` type held by the actor's renew hook).

## 7. Self-verification result

- Dismissed findings: none. F12's pre-checks are *partially* justified (UX). The finding stands
  for the in-handler sealed branch.
- "Low severity" used as dismissal: F4, F14 and F15 are low and still listed with actions.
- Unverified behaviour claims: F5 (two-wallet outcome), F10 (the replay effect) and F12 (the
  `unauthorized` code) are from reading, not running. They are marked in the text.
- Premature-closure phrases: I first wrote F1 as "beat and stream consents are separate
  concerns". Re-opened: the domain model calls them one shape (`docs/desired-state/domain-model.md:603`), so it is
  fragmentation. F14 "only called at construction" is "in practice doesn't", so it stays a
  finding.
- Process deviation: the skill wants each deferral to carry a tracked issue. Under the swarm
  contract a worker owns one bead and does not file others. The actions below are
  "candidate issue", for the orchestrator to file or drop.

## 8. Actions

- **Hub consent split across two files** — Defer: candidate issue. Sign both wallet consents in `hold`.
- **Speak-as and pins held twice** — Defer: candidate issue. Read the actor's copy only.
- **Compile-and-sign loop duplicated** — Defer: candidate issue. `Issuer.SignedGrants`.
- **Liveness rule written a third time** — Defer: candidate issue. Use `NameEntry.Live`.
- **Device approval verified against two wallet sets** — Defer: candidate issue. Drop the shell's recovery.
- **Enroll means courier and flow** — Defer: candidate issue (docs or move).
- **hubkey signs from four files** — Defer: candidate issue. Keep all signing inside `issuer/`.
- **Three paths into Mint** — Defer: thread `kckm` already tracks the Provisioner half.
- **Two target rules for one property** — Defer: candidate spike (protocol-level, sap ADR).
- **Mint witnesses before nonce redeemed** — Defer: candidate bug. Witness at delivery.
- **Blocklist read four ways** — Defer: candidate bug for the fail-open site, chore for the rest.
- **Sealed vs nag gated differently** — Defer: candidate chore.
- **hubManager braids seven concerns** — Defer: candidate chore, best paired with `kckm`.
- **Admit/hold race with Seal** — Defer: candidate chore.
- **Beat grant recognised by shape** — Defer: candidate chore.

## Leave alone

These look complex. In each case I designed the simpler alternative, and it loses.

1. **One key per actor; only hubkey is `speak-as.aud`**
   (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:79`).
   *Simpler:* one key for all hub actors. *Loses:* `delegable: false` on the speak-as
   (`config-server/issuer/issuer.go:254`) forbids re-delegating it, and "promotion is a
   transport change" would mean copying a private key. The cut by key *is* the domain.
2. **The Issuer re-verifies the wallet's signature inside `#mint-device`**
   (`config-server/issuer/mintdevice.go:162`). *Simpler:* trust Enroll's consent. *Loses:* the
   ADR's confirmation clause, that a stolen Enroll key mints nothing without a wallet
   signature. This check is the authority. F5's duplicate is the shell's, not this one.
3. **`verifyMember` at `#bundle`** (`config-server/issuer/bundle.go:296`). It looks like a
   receiver's check re-implemented on the signing side. *Simpler:* read the member cert from the
   proof chain. *Loses:* a chain is `invoke`-only (VerifyChain rule 1,
   `sap:protocol/cert/authorize.go:549`). It already delegates the hard part to the one rule,
   `cert.SpeaksFor` (`config-server/issuer/bundle.go:316`).
4. **The name map ships member certs as-is** (`config-server/issuer/namemap.go:42`).
   *Simpler:* a `{name: NodeId}` table. *Loses:* that table would need its own signed format or
   trust in the hub. The cert already is the proof of the binding, verified by the same code
   as everything else.
5. **One inbox, two wires through `actor.Multi`** (`config-server/hubseal.go:161`).
   *Simpler:* two actors. *Loses:* two inboxes for one key would split `seq` and location
   state. This is composition, not braiding.
6. **`policy.Compile` is pure and returns unsigned certs** (`config-server/policy/policy.go:451`).
   Signing is the caller's job. That is the right split. F3 is about the *callers*, not this.
7. **Two unseal signatures (master vs speak-as)** (`config-server/hubseal.go:20`). *Simpler:*
   one signature deriving both. *Loses:* the master must be deterministic per wallet (HKDF over
   an RFC 6979 signature), while the speak-as must name this process's hubkey. One message
   cannot be both stable and per-process.
8. **The relay is a transport component, not an actor.** It has no key and signs nothing. Its
   access hook reads the name map as a courtesy (`config-server/relayadmit.go:61`). Making it
   an actor would add a key with nothing to sign.
9. **HTTP pre-checks of `Serving()` before a wallet act or a token burn**
   (`config-server/nodeenroll.go:126`). They are UX, not authority. Removing them wastes an
   owner signature or a single-use token on a refusal.

## Surprises

- **The ADR's shell section says "one EIP-712 signature"**
  (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:145`). The code
  takes two EIP-191 signatures (decision `ce8`, `config-server/hubseal.go:20`).
- **The domain model's `#mint-device` payload lists `fingerprint`** and calls it the "v2
  enrollment message" (`docs/desired-state/domain-model.md:234`). `MintDeviceRequest` has no
  fingerprint (`config-server/issuer/mintdevice.go:43`), and it signs `enrollmsg.V3`
  (`config-server/enrollmsg/enrollmsg.go:21`).
- **The ADR says a sealed Issuer "replies a signed `sealed` status"**
  (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:159`). In code
  a sealed Issuer holds no consents, so the inbox refuses before the handler's `ErrSealed`
  (inferred, F12).
- **The glossary's single consent `target: {hubkey, wallet}`** is two certs in code (F1).
- **The glossary's Enroll does "machine approval"** (`docs/desired-state/domain-model.md:735`).
  Machine approval is the shell's boot-token handler (`config-server/nodeenroll.go:104`).
- **`NewWithKey` says "tests; never a durable key in production"**
  (`config-server/issuer/issuer.go:142`). It is the production constructor
  (`config-server/hubseal.go:165`). `New` is used only by a test
  (`config-server/nodeagent/deviceenroll_test.go:87`). The comment's intent (not durable) holds;
  its letter does not.
- **The witness at `Mint` (5gz) quietly changed the replay argument** written in `0t9`'s header
  (F10). The two comments are now in different files and disagree.

## Open questions

- **Could the beat grant be `target: "*"` (F9)?** What would settle it: a model run in
  `sap:verification/quint/` with a `"*"` beat grant and a rotated hubkey, plus a check that no
  receiver other than a hub consents to a wallet for `#renew`. If yes, ADR-0003's extension
  serves only legacy kits.
- **Is F10 reachable?** It needs a valid wallet signature over a nonce the server will not
  redeem: a replay of an old approval, or a race. Settle it with a unit test: call
  `handleMeshEnroll` twice with the same signed form and assert `NameMap()` after the refused
  second call. I did not run it.
- **When does `Policy()` fail in production (F11)?** The served tip is signature-verified, so a
  bad recipe needs a signed bad commit. The fail-open at `hub-http` matters only then. Is the
  Nickel gate in CI enough to rule that out?
- **Should Provisioner-as-actor (`kckm`) absorb F13?** Lowy's lens (sibling worker) is better
  placed to say whether the seed is a separate axis of change.

## How this was verified

- Read: ADR-0024 in full; `docs/desired-state/domain-model.md` lines 195–300, 596–608 and
  728–746; `docs/desired-state/invariants.md` lines 60–82; sap ADR-0004 lines 1–110.
- Read: `config-server/issuer/{issuer,bundle,mintdevice,namemap}.go` in full;
  `config-server/{hubfacet,hubcaller,hubiroh,hubseal,nodeenroll}.go`; `config-server/enroll/enroll.go`;
  the relevant parts of `deviceenroll.go`, `relayadmit.go`, `main.go`, `policy/policy.go`; and
  `sap:protocol/actor/actor.go` 270–340 (`Hold`, `HoldPins`, `EditConsents`, `Authority`).
- Located with `rg`/`grep -n`: every `cert.Sign` site (F7), every `Serving()` and `Policy()`
  call (F11, F12), every `Mint` caller (F8), and every `NewWithKey`/`New` caller (Surprises).
- Not run: no tests, no builds. The skill is read-only by design. F5, F10 and F12 are
  inferences from reading and are labelled as such.
- Acceptance: `/tmp/swarm/check-explore.sh x-hickey` from the worktree root after committing.
