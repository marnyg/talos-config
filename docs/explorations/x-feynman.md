# sap's one primitive (a signed delegation cert, verified as a chain), by Feynman explanation

> Method: Feynman explanation at three zoom levels, every term defined before it is used, one running example throughout. Scope: the cert, its signature, and the chain check (`VerifyChain`); not envelopes, transport or rotation beyond pointers. Read against talos-config a82bdbe and sap 9f064ec.

## Method

I explain one idea three times, each time with more resolution: one
sentence, one paragraph, one page. Each level must stand on its own,
and no word with a special meaning in the protocol appears before
the sentence that defines it. The same small story runs through all
three: Bob lets Alice use one of his services. Then a section lists
each thing the simple story got wrong or left out, with a pointer to
the rule in the spec or the code.

To keep the story honest, I wrote it as a Go test against sap's real
`cert` package (a scratch copy, not committed; see "How this was
verified"). Every outcome in the Level 3 table is what that test
printed, not what I expected.

What this method can show:

- Whether the idea can be said simply at all. It can: the one-sentence
  version is not wrong, only incomplete.
- Which parts of the real rule a newcomer needs first (the root stays
  with the receiver; restrictions only narrow) and which parts are
  refinements (hot keys, groups, postage, pins).
- Places where the project's own short descriptions say something the
  code does not do. Simplifying forces you to check each short phrase,
  and four of them failed the check (see "Surprises").

What it cannot show:

- Whether the full rule is right. A plain explanation is checked
  against the code, not against attackers. Adversarial reading is
  another worker's method.
- Interactions between features. The story has two actors and one
  grant. Hot keys, group audiences, several consents at once and pins
  each change the check, and a two-actor story never exercises them.
- Anything about the envelope, replay counters or transport. The
  story stops at "Bob's check says yes or no".

## Level 1: one sentence

Bob lets Alice use his report service by signing a short note that
says "Alice may use my report service until Friday", keeping a copy;
when Alice later asks, Bob accepts only if the request comes from
Alice's key, the note carries his own unaltered signature, and it
still covers what she asks for at that moment.

## Level 2: one paragraph

Every participant (person, server, program) is an **actor**: it holds
a private key that never leaves it, and its name is derived from the
matching public key, so anyone can check its **signature** without
asking a third party. Bob, an actor offering a service, wants Alice,
another actor, to use it. He writes a small, fixed-format note called
a **delegation certificate** (a **cert**): *issued by* Bob, *to*
Alice, *permitting* one kind of action (the **verb**, here "invoke"),
*restricted* to his "report" entry point (a **caveat**), *valid
until* a time, and *signed* by Bob over all of that. Bob keeps the
cert he issued; a cert the checking actor itself signed and keeps is
that actor's **consent**, and every check starts from one. When Alice
calls, the actor being called (the **receiver**, Bob) asks four
questions: does a consent of mine start this? Does each further cert,
if any, come from whoever the previous one named? Does what is left
still cover me, this entry point, and now? Is the caller the one the
last cert names? Anyone holding a cert may pass a narrower version on
by signing a new cert to someone else; the sequence of certs from the
receiver's consent to the caller is a **chain**, and the authority it
carries is what all its certs allow at once (**attenuation**: each
link can only narrow). No registry, no phone call, no revocation list:
a cert that is not renewed simply expires. The whole protocol uses
this one shape for every kind of authority, which is why the project
calls it "the one primitive".

## Level 3: one page

**Names and signatures.** An actor's name *is* its key material: for
an Ed25519 key, `ed:` followed by the public key in hex; for an
Ethereum-style key, `eth:0x` followed by the 20-byte address
(sap:docs/spec/01-identity-and-certs.md:13). So a name says how to
check a signature made by that name, with no lookup
(sap:protocol/cert/verifybytes.go:14). In the story Bob is
`ed:8a88…6f5c` and Alice is `ed:8139…b394`.

**The cert.** It has exactly seven fields
(sap:protocol/cert/cert.go:184; sap:docs/spec/01-identity-and-certs.md:77):

| Field | Meaning | Bob's grant to Alice |
|---|---|---|
| `iss` | issuer: the key that signed | Bob |
| `aud` | audience: who receives the authority | Alice |
| `can` | the verb, from a closed list | `invoke` |
| `cav` | caveats: every restriction, as named sets | `target: [Bob]`, `facet: ["report"]`, `delegable: true` |
| `iat` | issued-at time | 90 |
| `exp` | expiry time | 200 |
| `sig` | `iss`'s signature over the other six | Bob's signature |

A **facet** is a named entry point of an actor ("report" here); the
**target** caveat lists which actors the authority reaches. `delegable`
says whether another cert may follow this one in a chain. The verb
names the kind of action, never its object: "invoke Bob's report" is
`can: invoke` plus `target`/`facet` caveats
(sap:protocol/cert/cert.go:118). The verb list is closed; any other
verb is rejected at decoding (sap:protocol/cert/decode.go:65).

**Signing.** Bob does not sign "the JSON". He signs one exact byte
string: the cert without `sig`, every caveat key present, keys in a
fixed order (RFC 8785 canonical JSON;
sap:protocol/cert/cert.go:267). For the story the bytes begin
`{"aud":"ed:8139…","can":"invoke","cav":{"delegable":true,"endpoints":[],"facet":["report"],…`.
Change one character and the signature no longer verifies. A valid
signature makes a cert *authentic*, not *authoritative*: whether it
grants anything is the chain check's job
(sap:docs/spec/01-identity-and-certs.md:165; sap:protocol/cert/sign.go:81).

**Where the chain starts.** The receiver keeps its consents in its
own configuration (sap:protocol/cert/authorize.go:32). Only those can
start a chain: the check loops over the receiver's consents and
ignores any root the caller offers
(sap:protocol/cert/authorize.go:588). In the two-actor story Bob's
grant to Alice *is* his consent; Alice may present her copy, and Bob
drops it because its signature equals the one he holds
(sap:protocol/cert/authorize.go:628). This is the protocol's
"receiver-rooted" rule: all authority over Bob starts at Bob
(sap:docs/desired-state/invariants.md:14).

**The check.** `VerifyChain` (sap:protocol/cert/authorize.go:549)
answers the four Level 2 questions, for each consent in turn:

1. *Root.* A consent signed by Bob, with the verb Bob expects for this
   operation (sap:docs/spec/02-verification.md:94).
2. *Linkage.* Each further cert has that verb, a valid signature, and
   was signed by whoever the previous cert's `aud` names; then it is
   folded in (sap:protocol/cert/authorize.go:631).
3. *What is left.* The folded result, the **effective cert**, must
   still list Bob as target, list the requested facet, carry no
   restriction Bob does not understand, and not be expired
   (sap:protocol/cert/authorize.go:647).
4. *Audience.* The effective cert's `aud` must be the key that signed
   the request (sap:protocol/cert/authorize.go:668). A copied cert is
   useless without the key it names.

**Passing it on.** Folding a cert into the chain is `Attenuate`
(sap:protocol/cert/authorize.go:853): sets are intersected, expiry is
the minimum, and if the parent says `delegable: false` nothing may
follow. To see this with only two actors, Alice signs a second cert to
herself, asking for more than she has (`facet: ["report","admin"]`,
`exp: 150`, `delegable: false`). The fold gives
`["report"] ∩ ["report","admin"] = ["report"]`, `min(200, 150) = 150`,
`delegable: false`. Asking for more did not get her more.

**What the real code said** (scratch test, at time 100 unless noted):

| Situation | Outcome |
|---|---|
| Alice presents Bob's grant, asks for "report" | accepted; effective `aud` Alice, facet `[report]`, exp 200 |
| Alice presents nothing, asks for "report" | accepted (the consent alone is a chain) |
| Someone with a copy of the grant, but another key, asks | `ErrAudUnbound` |
| Alice asks for "admin" | `ErrFacetMismatch` |
| Alice asks at time 200 | `ErrChainExpired` |
| Bob's held grant altered after signing to add "admin" | `ErrChainUnrooted` |
| Alice signs her own "grant" naming Bob as target | `ErrChainUnrooted` |
| Bob no longer holds his grant; Alice presents her copy | `ErrChainUnrooted` |
| Grant + Alice's narrowing link, asks "report" | accepted; facet `[report]`, exp 150 |
| Same chain, asks "admin" | `ErrFacetMismatch` |
| Same chain at time 160 (grant live, link expired) | `ErrChainExpired` |
| A third link after the `delegable: false` one | `ErrNotDelegable` |
| Alice's link leaves `facet` empty | `ErrFacetMismatch` (empty means nothing, not everything) |
| Alice's link uses verb `publish` | `ErrChainVerb` |

**One shape, many jobs.** The same seven fields, with other verbs,
express a hot key acting for its owner (`speak-as`), network
membership (`member`), a location record (`reach-me-at`), directory
publishing (`publish`), relay use (`relay`), and a guardian's vote to
move an identity to new keys (`rotate-root`)
(sap:docs/spec/01-identity-and-certs.md:93). Invariant 1 forbids any
second authority mechanism beside this one
(sap:docs/desired-state/invariants.md:9).

```mermaid
flowchart LR
    C["Bob's consent: iss Bob, aud Alice, invoke, report, exp 200"] --> L["optional link: iss Alice, narrower"]
    L --> E["effective cert = intersection"]
    E --> Q{"target has Bob? facet ok? not expired? aud = signer?"}
    Q -->|yes| A["accept"]
    Q -->|no| R["reject"]
```

## What the simple version leaves out

One bullet per simplification made above. Each names where the full
rule is written.

- **"Signs a short note."** The note is signed as canonical JCS
  bytes with a fixed key set; empty arrays are `[]`, absent postage is
  `""`, and a `rotate-root` cert adds three keys
  (sap:docs/spec/01-identity-and-certs.md:146;
  sap:protocol/cert/cert.go:53). Both key schemes sign the same bytes;
  eth uses EIP-191 personal_sign and address recovery
  (sap:protocol/cert/cert.go:23).
- **"Its name is derived from the public key."** For `ed:` the name is
  the whole public key; for `eth:` it is a 20-byte address. Validation
  is syntactic; whether the key is on the curve is discovered at
  verification (sap:protocol/cert/actorid.go:38).
- **"Bob keeps a copy."** The receiver may hold several consents (one
  per sovereign it honours). Each is folded independently, and the
  effective cert returned is the first postage-free bound verdict in
  consent order (sap:protocol/cert/authorize.go:549;
  sap:docs/spec/02-verification.md:128).
- **"Issued by Bob."** Long-lived actors sign day to day with *hot
  keys* that carry a `speak-as` cert from the owner's key, so the
  signer of a cert resolves to a *set* of principals, and every rule
  quantifies over one member of that set
  (sap:protocol/cert/authorize.go:278;
  sap:docs/spec/02-verification.md:45; talos-config's
  docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:1).
- **"The request comes from Alice's key."** Audience binding has four
  forms: the signer itself; a key the audience vouches for by a live
  `speak-as` covering the verb; `*` (anyone) only when the chain
  carries postage; `group:<g>`, which the core cannot bind and leaves
  to the membership profile
  (sap:protocol/cert/authorize.go:659;
  sap:docs/spec/02-verification.md:116).
- **"Covers Bob."** The target test also accepts a principal Bob
  answers for through a `speak-as` *Bob holds*; one the caller presents
  widens nothing (sap:protocol/cert/authorize.go:406;
  sap:docs/technical/adrs/0003-receiver-answers-for-speak-as-principals.md:1).
  A grant may use the target wildcard `["*"]`, meaning "does not
  narrow"; a consent may not (sap:protocol/cert/cert.go:142;
  sap:protocol/cert/authorize.go:908).
- **"Each link can only narrow" / "intersection".** Not every field
  intersects. `iss`, `aud`, `iat` and `delegable` are the child's;
  `postage` is carried forward from whichever side set it, and two
  different values taint the chain; `exp` is the minimum. An omitted
  set is empty, so an omitted facet allows nothing
  (sap:docs/spec/02-verification.md:71;
  sap:protocol/cert/authorize.go:869;
  sap:protocol/cert/cert.go:137;
  sap:docs/technical/adrs/0002-chain-verb-from-root-consent-absent-set-caveats-are-empty.md:1).
- **"Permitting one kind of action."** The verb a chain must carry is
  chosen by the receiver for the operation, never read from the
  caller's certs: `invoke` by default, `publish`/`relay` on facets that
  bind them (sap:docs/spec/02-verification.md:31;
  sap:protocol/actor/actor.go:260).
- **"A restriction Bob does not understand."** On the wire this is
  caught at decoding: unknown keys reject outright
  (sap:protocol/cert/decode.go:55). The in-memory `Unknown` flag is a
  verifier judgement, set mainly by a postage conflict during the fold
  (sap:protocol/cert/cert.go:122).
- **"Not expired."** "Now" is not the wall clock. It is the
  verifier's effective clock, the maximum of local time and a
  low-water mark fed by the `iat` of certs rooted at the receiver;
  `iat` never affects authority itself
  (sap:protocol/cert/authorize.go:54;
  sap:docs/spec/02-verification.md:157;
  docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:1).
- **"A cert that is not renewed simply expires."** That is the only
  revocation, by design; latency of revocation is at least the renewal
  beat (sap:docs/desired-state/invariants.md:47).
- **"No registry, no phone call."** True for *authority*. Caveats over
  time or totals (rate limits, spending caps) need counters at the
  verifier (sap:docs/sovereign-actor-protocol.md:128;
  sap:docs/desired-state/invariants.md:62).
- **"One shape for every kind of authority."** `rotate-root` has the
  shape but is a transition, never a chain link: `VerifyChain` and
  `Attenuate` reject it, and only rotation assembly consumes it
  (sap:protocol/cert/cert.go:99; sap:protocol/cert/rotation.go:195).
  A receiver's *pins* change who a key resolves to after a rotation
  (sap:docs/spec/02-verification.md:195).
- **"Bob checks."** For a stream connection, rather than an envelope,
  the check is `Authorize`: `VerifyChain` per presented grant, plus a
  `member` cert that supplies identity and groups, a blocklist, and the
  same-sovereign rule for group audiences
  (sap:protocol/cert/authorize.go:734;
  sap:docs/spec/02-verification.md:251).
- **"Alice asks."** The request is an envelope signed by Alice; its
  `proof` carries the chain plus any `speak-as` certs, split before the
  check, and seq/replay checks run first
  (sap:protocol/envelope/envelope.go:543;
  sap:protocol/envelope/envelope.go:608).
- **"The code does this."** The Go code is one implementation. The
  written spec is the definition and is stricter in eleven numbered
  places (case-insensitive keys, duplicate keys, high-`s` signatures,
  …) (sap:docs/spec/README.md:51;
  sap:docs/technical/adrs/0014-the-written-spec-is-stricter-than-the-reference.md:1).
  The Quint model is the oracle the Go laws are ported from
  (sap:verification/quint/authorize.qnt:446).

### Where the real thing lives

| Concept | Spec | Code | Model |
|---|---|---|---|
| cert fields, verbs, caveats | sap:docs/spec/01-identity-and-certs.md:72 | sap:protocol/cert/cert.go:154 | — |
| signed bytes | sap:docs/spec/01-identity-and-certs.md:146 | sap:protocol/cert/cert.go:267 | — |
| resolution (hot keys, pins) | sap:docs/spec/02-verification.md:45 | sap:protocol/cert/authorize.go:278 | sap:verification/quint/authorize.qnt:517 |
| attenuation | sap:docs/spec/02-verification.md:71 | sap:protocol/cert/authorize.go:853 | sap:verification/quint/authorize.qnt:446 |
| chain check | sap:docs/spec/02-verification.md:88 | sap:protocol/cert/authorize.go:615 | sap:verification/quint/authorize.qnt:540 |

## Surprises

- **The root is not carried by the caller.** The design sketch says
  "the proof chain is the registry, carried by the caller"
  (sap:docs/sovereign-actor-protocol.md:227), and talos-config's
  glossary says "the grantor keeps no authoritative state"
  (docs/desired-state/domain-model.md:447). Both hold for every link
  *after* the first. The first link must be in the receiver's own
  configuration: in the scratch test, Bob without his consent rejects
  Alice's byte-identical copy with `ErrChainUnrooted`
  (sap:protocol/cert/authorize.go:588). In a two-actor grant the grant
  *is* the consent, so the grantor does keep state. The spec states
  this correctly (sap:docs/spec/02-verification.md:22); the short
  descriptions do not.
- **The sketch promises a chain-length cap that I could not find.**
  The sketch says the proof chain's "length is hard-capped"
  (sap:docs/sovereign-actor-protocol.md:218). `VerifyChain` folds any
  number of links (sap:protocol/cert/authorize.go:631); envelope
  verification adds no cap (sap:protocol/envelope/envelope.go:608); spec
  02's chain section does not mention one. The nearest bound is the
  transport's 1 MiB default message size
  (sap:iroh-transport/stream.go:16). That message-size bound is my inference, not a stated rule.
- **The consent glossary uses a facet wildcard that does not exist.**
  Both glossaries describe the consent as
  `invoke {target: self, facet: *}`
  (docs/desired-state/domain-model.md:461;
  sap:docs/desired-state/domain-model.md:268). Only `target` has a
  wildcard (sap:protocol/cert/cert.go:147;
  sap:docs/spec/01-identity-and-certs.md:120). Read literally, `facet: ["*"]`
  is a facet named `*` that matches no request. The node agent signs
  its consent with the concrete forwarded facets
  (config-server/nodeagent/agent.go:547).
- **"Five ways" next to a six-class diagram.** The sap domain model says
  the cert is used "five ways" (sap:docs/desired-state/domain-model.md:48)
  and its diagram draws six subclasses, the sixth `RotateRoot` never
  declared (sap:docs/desired-state/domain-model.md:65). The verb list
  has seven verbs (sap:protocol/cert/cert.go:92). The count depends on
  whether you count jobs or verbs; the text should say which.
- **"A short hash of the public key" is half true.** The sap domain
  model says an identity is "a short hash of the public key"
  (sap:docs/desired-state/domain-model.md:70). For `eth:` it is (an
  address); for `ed:` the identity is the full 32-byte key
  (sap:docs/spec/01-identity-and-certs.md:15).
- **"Adding caveats" means shrinking sets.** The invariant's phrase
  "a chain link may add caveats, never remove them"
  (sap:docs/desired-state/invariants.md:41) suggests a link lists
  extra restrictions. Because every caveat key is always present and
  empty means "nothing", a link narrows by listing *fewer* things; a
  link that lists nothing grants nothing (scratch test: "link omits
  facet field" → `ErrFacetMismatch`).

## Open questions

- **Is there a chain-length cap?** If one is intended (the sketch says
  so), where is it enforced, and should spec 02 state it? Settled by
  the owner, or by a cap in `VerifyChain` with a spec line and a vector.
- **Is `facet: *` in the consent glossary deliberate shorthand?** If
  shorthand, both glossaries should say "the facets the receiver
  forwards". Settled by the owner editing the two glossary lines.
- **Multiple consents.** I did not test a receiver holding two
  consents that both root the same chain; the "first postage-free bound
  verdict" rule is read from code and spec only
  (sap:protocol/cert/authorize.go:549). `TestVerifyChainPrefersPostageFreeVerdict`
  in sap covers it; I did not read that test.
- **Envelope level.** The story stops at `VerifyChain`. I did not run
  `envelope.Verify` with seq, replay mark and location record for
  Alice's request; a test that signs an envelope from Alice and
  verifies it at Bob would settle that the outcomes above survive the
  envelope layer unchanged.

## How this was verified

Read: sap `protocol/cert/{cert,sign,actorid,decode,authorize}.go`,
`protocol/envelope/envelope.go` (Verify and SplitProof),
`protocol/actor/actor.go` (verbFor, chainRule), `docs/spec/01`,
`docs/spec/02` (inputs to errors), sap `docs/desired-state/`
(invariants 1–8, domain model lines 1–120 and the glossary entries for
Grant and Consent grant), the sketch's cert and messaging sections, and
talos-config's glossary and `config-server/nodeagent/agent.go`
`installAuthority`.

Ran:

- `go test -count=1 -run 'TestVerifyChain|TestChainLaws|TestAttenuate' ./cert/`
  in sap's `protocol/`: `ok … 3.465s`.
- A scratch test of the running example, `TestFeynmanAliceBob`, in a
  copy of sap's `protocol/` at
  `/tmp/swarm/x-feynman.work/protocol/cert/xfeynman_test.go` (kept at
  `/tmp/swarm/x-feynman.work/xfeynman_test.go`). It uses only the exported
  API (`cert.Sign`, `cert.NewEdSigner`, `cert.VerifyChain`,
  `cert.CanonicalBytes`) and asserts each error with `errors.Is`.
  Result: `PASS`, 14 checks; every row of the Level 3 table is its
  output. The canonical bytes quoted under "Signing" are its first log
  line.

Only read, not run: everything about hot keys, groups, postage,
pins, rotation, `Authorize`, and the low-water mark. The "Surprises"
about the sketch's chain cap rest on `rg` over sap's `protocol/`,
`iroh-transport/` and `docs/spec/` for length/cap/max patterns, which
found nothing besides the transport message size.
