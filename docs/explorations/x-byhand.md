# Building and verifying a delegation cert chain — worked by hand from the conformance vectors

> Method: re-derive one accepted and one rejected `chains.json` vector by hand (own Ed25519 and JCS, no protocol library), in spec order, then compare with the reference. Scope: sap spec 01 (identity, cert bytes, signature) and 02 (chain verification, mark) on the `invoke` path. Read against talos-config a82bdbe and sap 9f064ec.

## Method

I took the vector `two-links` (accepted) and its sibling `forged-link`
(rejected) from `sap:protocol/testdata/vectors/chains.json:200` and
`sap:protocol/testdata/vectors/chains.json:561`. For each I walked the
spec text top to bottom and computed every value the spec asks for:

- actor ids from the private seeds (spec 01 § Actor identifiers);
- the canonical bytes of every certificate (spec 01 § Canonical form,
  spec 00 § Canonical form);
- each Ed25519 signature check, equation by equation (RFC 8032 §5.1.7);
- each rule of spec 02 § Chain verification, with the vector's values;
- the effective certificate and the low-water mark.

Tools: a 130-line Python script (Appendix A) with the RFC 8032 §6
reference arithmetic and a hand-rolled JCS — it imports only `hashlib`
and `json` — and a 70-line Go program (Appendix B) that calls the
reference `cert.VerifyChain` on the same two cases to get the raw error
the reference returns. The conformance test was run as well.

Value tags used throughout:

| Tag | Meaning |
|---|---|
| **[V]** | read from the vector file, not recomputed |
| **[C]** | computed by me (Appendix A), independently of the sap code |
| **[G]** | printed by the reference Go code (Appendix B) |
| **[S]** | a rule quoted from the spec |

What this method can show: that the spec's prose, applied literally to
the vector's bytes, yields the vector's verdict; which bytes a signature
actually covers; where in the fold a forgery dies; that the reference
agrees byte for byte on the canonical form. What it cannot show:
anything about inputs the two vectors do not exercise — speak-as
resolution, pins, postage, `eth:` keys, the `*` and `group:`
audiences, consents with several roots. Those steps appear below only
as "not taken, because…". It also cannot show that the rules are the
*right* rules; that is the Quint models' job
(`sap:docs/spec/02-verification.md:6`).

## The actors

The chain file carries its keys in `keys[]`
(`sap:protocol/testdata/vectors/chains.json:9`). Spec 01 says an `ed:`
id is `ed:` + the 32-byte Ed25519 public key in lowercase hex
(`sap:docs/spec/01-identity-and-certs.md:15`), and the vector README
says deriving `id` from `private` checks the identifier rules
(`sap:docs/spec/01-identity-and-certs.md:201`).

Derivation per RFC 8032 §5.1.5: `h = SHA-512(seed)`; clamp `h[0:32]`
into scalar `a`; the public key is the 32-byte encoding of `[a]B`.

| Name | seed **[V]** | `SHA-512(seed)[0:32]` **[C]** | id **[C]** = vector id? |
|---|---|---|---|
| receiver (R) | `01`×32 | `5ce86efb…88bef3ee` | `ed:8a88e3dd…b40f6f5c` — yes |
| bob | `02`×32 | `aa3c626b…69fca1ce` | `ed:8139770e…8fc9b394` — yes |
| carol | `06`×32 | `ae3f248f…92d34038` | `ed:8a875fff…7af49f17` — yes |

Full clamped scalars are in Appendix C. The Go side does the same in `NewEdSigner`
(`sap:protocol/cert/sign.go:29`), and `ActorID.Validate` enforces the
syntax only — 64 lowercase hex, no curve check
(`sap:protocol/cert/actorid.go:54`), as the spec allows
(`sap:docs/spec/01-identity-and-certs.md:20`).

## The inputs of `two-links`

Spec 02 splits inputs into the receiver's own state and per-operation
values (`sap:docs/spec/02-verification.md:17`). The vector carries them
as follows **[V]**:

| Input | Value | Where |
|---|---|---|
| `R.id` | `R` | `sap:protocol/testdata/vectors/chains.json:203` |
| `R.consents` | one cert: R → bob, delegable | `sap:protocol/testdata/vectors/chains.json:206` |
| `R.speakAs`, `R.pins` | `[]`, `[]` | — |
| `verb` | `invoke` | `sap:protocol/testdata/vectors/chains.json:232` |
| `facet` | `#echo` | `sap:protocol/testdata/vectors/chains.json:233` |
| `signer` | `carol` | `sap:protocol/testdata/vectors/chains.json:234` |
| `now` | `1767229200` (2026-01-01T01:00:00Z) | `sap:protocol/testdata/vectors/chains.json:235` |
| `chain` | one link: bob → carol, not delegable | `sap:protocol/testdata/vectors/chains.json:238` |
| `speakAs` | `[]` | — |

The two certificates, as fields **[V]**:

| Field | consent (R → bob) | link (bob → carol) |
|---|---|---|
| `iss` | `R` | `bob` |
| `aud` | `bob` | `carol` |
| `can` | `invoke` | `invoke` |
| `cav.target` | `[R]` | `[R]` |
| `cav.facet` | `["#echo","#ping"]` | `["#echo"]` |
| `cav.delegable` | `true` | `false` |
| other caveats | empty | empty |
| `iat` | `1767225600` (2026-01-01T00:00:00Z) | `1767225660` (+60 s) |
| `exp` | `1767312000` (2026-01-02T00:00:00Z) | `1767312000` |
| `sig` | `71aeff87…f83dbc0b` | `d6b6f8d0…f3e95f04` |

The generator that produced them is readable:
`consentBob` at `sap:protocol/conformance/chains_test.go:202`,
`bobToCarol` (with `Iat: iat + 60`) at
`sap:protocol/conformance/chains_test.go:210`, and the case itself at
`sap:protocol/conformance/chains_test.go:265`. `now` is `iat + 3600`
(`sap:protocol/conformance/chains_test.go:106`); `iat`/`exp` are fixed
at `sap:protocol/conformance/certs_test.go:29`.

## Step 0 — what bytes are signed

Spec 00: signatures cover the JCS serialization of a record-specific
object rebuilt from decoded values, never the received text
(`sap:docs/spec/00-conventions.md:41`,
`sap:docs/spec/00-conventions.md:59`). Spec 01 fixes the object: the
cert without `sig`, every caveat present with its empty value
(`sap:docs/spec/01-identity-and-certs.md:148`), key order

    {"aud","can","cav":{"delegable","endpoints","facet","groups","name",
     "postage","target","verbs"},"exp","iat","iss"}

(`sap:docs/spec/01-identity-and-certs.md:152`). Note that the wire
form in the vector has keys in another order — `iss, aud, can, cav,
iat, exp, sig`, and inside `cav` `target, facet, groups, name,
delegable, …` (`sap:protocol/testdata/vectors/chains.json:206`). JCS
sorts them; the wire order carries no meaning.

Applying that by hand gives, for the consent **[C]** (395 bytes):

```
{"aud":"ed:8139770ea87d175f56a35466c34c7ecccb8d8a91b4ee37a25df60f5b8fc9b394","can":"invoke","cav":{"delegable":true,"endpoints":[],"facet":["#echo","#ping"],"groups":[],"name":"","postage":"","target":["ed:8a88e3dd7409f195fd52db2d3cba5d72ca6709bf1d94121bf3748801b40f6f5c"],"verbs":[]},"exp":1767312000,"iat":1767225600,"iss":"ed:8a88e3dd7409f195fd52db2d3cba5d72ca6709bf1d94121bf3748801b40f6f5c"}
```

SHA-256 **[C]**: `f373d612…85afee8b` (a fingerprint only).

For the link **[C]** (388 bytes):

```
{"aud":"ed:8a875fff1eb38451577acd5afee405456568dd7c89e090863a0557bc7af49f17","can":"invoke","cav":{"delegable":false,"endpoints":[],"facet":["#echo"],"groups":[],"name":"","postage":"","target":["ed:8a88e3dd7409f195fd52db2d3cba5d72ca6709bf1d94121bf3748801b40f6f5c"],"verbs":[]},"exp":1767312000,"iat":1767225660,"iss":"ed:8139770ea87d175f56a35466c34c7ecccb8d8a91b4ee37a25df60f5b8fc9b394"}
```

SHA-256 **[C]**: `65e9c8bb…eb6fade5`.

The reference builds the same object in `canonicalBytes`
(`sap:protocol/cert/cert.go:267`): a Go struct with the caveat fields
in sorted order (`sap:protocol/cert/cert.go:209`), marshalled, then put
through `jcs.Transform` (`sap:protocol/cert/cert.go:299`). The link's
bytes from `cert.CanonicalBytes` **[G]** are byte-equal to mine
(checked by string comparison, see § How this was verified). As a
wider check of my JCS, I rebuilt the canonical text of every
ASCII, non-rotation `ok` vector in `certs.json` from its `wire`: 13 of
13 byte-equal to the vector's `canonical` field **[C]**.

## Step 1 — signatures (spec 01 § ed)

Spec 01: the signature is pure Ed25519 over the canonical bytes; a
verifier applies RFC 8032 §5.1.7 and rejects `S ≥ L`
(`sap:docs/spec/01-identity-and-certs.md:28`,
`sap:docs/spec/01-identity-and-certs.md:30`). A valid signature makes
a cert authentic, not authoritative
(`sap:docs/spec/01-identity-and-certs.md:166`).

RFC 8032 §5.1.7: split `sig` into `R‖S`, decode `A` (the public key
from `iss`) and `R` as points, check `S < L`, compute
`k = SHA-512(R ‖ A ‖ M) mod L`, accept iff `[S]B = R + [k]A`.

Consent (key `A` = receiver's), all **[C]** except `sig` **[V]**:

| Quantity | Value |
|---|---|
| `R` (first 32 bytes of sig) | `71aeff8788a5ca6ff422e82ca2d2846c42947d09c3f3e1980feab84ec3a47e6b` |
| `S` (last 32, little-endian) | `c779120eca0cfa636a75b2b7b210217d2511f855007a1f96246eb4f5f83dbc0b` |
| `S < L` | true |
| `k` | `0xea02b0d4…2f17ba8a` |
| `enc([S]B)` | `dbee283bfcb0b389e188c61bc4807158d5103fbf372e77a303a3619d33d272e8` |
| `enc(R + [k]A)` | `dbee283bfcb0b389e188c61bc4807158d5103fbf372e77a303a3619d33d272e8` |
| verdict | equal — authentic |

Link (key `A` = bob's):

| Quantity | Value |
|---|---|
| `R` | `d6b6f8d0d2bd14d66adbe8a149433a49e0aac4c173ac4505839c7868d10910bb` |
| `S` | `f1be4c42cfac60453b848164bd9da6b01d0be0b9eed5f5811215278cf3e95f04` |
| `S < L` | true |
| `k` | `0xc9ef9ff5…49b285ed` |
| `enc([S]B)` | `ee6959875da6b72f8f205869d71fbd9eb83da4e45fcb2d4a3c1533d060d927d1` |
| `enc(R + [k]A)` | `ee6959875da6b72f8f205869d71fbd9eb83da4e45fcb2d4a3c1533d060d927d1` |
| verdict | equal — authentic |

Reference path: `Verify` rebuilds the canonical bytes
(`sap:protocol/cert/sign.go:81`) and `VerifyBytes` dispatches on the
`ed:` prefix to `ed25519.Verify` with a length check
(`sap:protocol/cert/verifybytes.go:34`). The `S < L` rule is enforced
inside Go's standard library, not in sap (see § Surprises).

## Step 2 — roots (spec 02 rule 1)

**[S]** "Every `c ∈ R.consents` with `c.iss = R.id`, `c.can = verb`, a
valid signature, and `c.cav.target ≠ ["*"]` is a candidate root"
(`sap:docs/spec/02-verification.md:94`).

| Condition | Value | Holds |
|---|---|---|
| `c.iss = R.id` | `R = R` **[V]** | yes |
| `c.can = verb` | `invoke = invoke` **[V]** | yes |
| signature valid | Step 1 **[C]** | yes |
| `c.cav.target ≠ ["*"]` | `[R]` **[V]** | yes |

One candidate root. Reference: the same four conditions as one `if`
at `sap:protocol/cert/authorize.go:588`.

**Skip a presented root.** **[S]** If `chain[0]` has the same signature bytes as the root, drop it
(`sap:docs/spec/02-verification.md:102`). `chain[0].sig` starts
`d6b6…`, the root's `71ae…` **[V]**: not the same; nothing is dropped.
Reference: `sap:protocol/cert/authorize.go:628`.

## Step 3 — fold (spec 02 rule 2)

**[S]** `eff := c`. For each link `l`: `l.can = verb`; `l`'s signature
verifies; some principal in `resolve(l, …)` equals `eff.aud`; then
`eff := attenuate(eff, l)` (`sap:docs/spec/02-verification.md:106`).

One link. Checks in spec order, with the reference line that makes
each:

| # | Check | Values | Holds | Reference |
|---|---|---|---|---|
| 3a | `l.can = verb` | `invoke = invoke` [V] | yes | `sap:protocol/cert/authorize.go:633` |
| 3b | signature | Step 1 [C] | yes | `sap:protocol/cert/authorize.go:635` |
| 3c | linkage | see below | yes | `sap:protocol/cert/authorize.go:637` |
| 3d | attenuate | see below | ok | `sap:protocol/cert/authorize.go:641` |

**3c, linkage.** `resolve(l, speakAs, groups)` starts with `{l.iss}` =
`{bob}` (`sap:docs/spec/02-verification.md:55`). Resolution step 2
adds speak-as issuers; `speakAs` is empty **[V]**, so nothing is added.
Resolution step 3, the pin hop, applies only if `R.pins` is non-empty; it is
empty. So the set is `{bob}`, and `eff.aud` (the consent's aud) is
`bob` **[V]**. Match. In code: the set starts as `{c.Iss}`
(`sap:protocol/cert/authorize.go:279`) and `linksTo` compares each
member with `prevAud` (`sap:protocol/cert/authorize.go:683`).

**3d, attenuate.** Spec 02 § Attenuation
(`sap:docs/spec/02-verification.md:76`), field by field:

| Field | Rule [S] | parent (consent) [V] | child (link) [V] | result [C] |
|---|---|---|---|---|
| guard | fails if `parent.delegable` false | `true` | — | passes |
| guard | fails if `child.can ≠ parent.can` | `invoke` | `invoke` | passes |
| `iss`, `aud`, `can`, `iat` | child's | — | `bob`, `carol`, `invoke`, `1767225660` | `bob`, `carol`, `invoke`, `1767225660` |
| `delegable` | child's | `true` | `false` | `false` |
| `target` | intersection; `["*"]` yields the other side (`sap:docs/spec/02-verification.md:79`) | `[R]` | `[R]` | `[R]` |
| `facet` | set intersection (`sap:docs/spec/02-verification.md:81`) | `[#echo, #ping]` | `[#echo]` | `[#echo]` |
| `groups`, `verbs`, `endpoints` | set intersection | `[]` | `[]` | `[]` |
| `postage` | parent's if set, else child's | `""` | `""` | `""`, no taint |
| `exp` | minimum (`sap:docs/spec/02-verification.md:85`) | `1767312000` | `1767312000` | `1767312000` |

Reference: the delegable guard at `sap:protocol/cert/authorize.go:857`,
target at `sap:protocol/cert/authorize.go:864` (via `intersectTarget`,
`sap:protocol/cert/authorize.go:908`), facet at
`sap:protocol/cert/authorize.go:865`, delegable at
`sap:protocol/cert/authorize.go:869`, exp at
`sap:protocol/cert/authorize.go:876`.

The fold ends with this effective certificate **[C]**:
`{iss: bob, aud: carol, can: invoke, target: [R], facet: [#echo],
delegable: false, postage: "", exp: 1767312000}`.

## Step 4 — effective checks (spec 02 rule 4)

**[S]** `eff.cav.target` contains `R.id` (or a principal R holds a
speak-as from); `facet ∈ eff.cav.facet`; `eff` not tainted;
`eff.exp > now` (`sap:docs/spec/02-verification.md:111`).

| Check | Values | Holds | Reference |
|---|---|---|---|
| target names R | `[R] ∋ R` [C] | yes (the `R.speakAs` branch is not needed) | `sap:protocol/cert/authorize.go:407` via `sap:protocol/cert/authorize.go:647` |
| facet | `#echo ∈ [#echo]` [C] | yes | `sap:protocol/cert/authorize.go:649` |
| not tainted | no postage on either side [V] | yes | `sap:protocol/cert/authorize.go:651` |
| not expired | `1767312000 > 1767229200` [C], 23 h margin | yes | `sap:protocol/cert/authorize.go:655` |

## Step 5 — audience binding (spec 02 rule 3)

**[S]** For an actor-id `eff.aud`: bound iff it equals `signer`, or a
presented speak-as binds it (`sap:docs/spec/02-verification.md:124`).
`eff.aud = carol` **[C]**, `signer = carol` **[V]**. Bound directly;
the speak-as branch is not reached. Reference:
`sap:protocol/cert/authorize.go:668`.

## Step 6 — verdict and effective certificate

**[S]** The chain is accepted iff some root yields a bound verdict
(`sap:docs/spec/02-verification.md:128`). One root, bound: accepted.

| | mine [C] | vector `expect.eff` [V] | reference [G] |
|---|---|---|---|
| ok | true | true (`sap:protocol/testdata/vectors/chains.json:262`) | `err=<nil>` |
| aud | carol | carol | carol |
| target | `[R]` | `[R]` | `[R]` |
| facet | `[#echo]` | `[#echo]` | `[#echo]` |
| delegable | false | false | false |
| exp | 1767312000 | 1767312000 | 1767312000 |

## Step 7 — the low-water mark

**[S]** After a check, accepted or not, R folds into `R.lw` the `iat`
of every certificate rooted at it, and no other
(`sap:docs/spec/02-verification.md:165`). Rooted is signature-only
provenance (`sap:docs/spec/02-verification.md:175`):

1. the consent is R-signed and verifies → rooted
   (`sap:docs/spec/02-verification.md:181`);
2. the link verifies and its `iss` (bob) is the audience of a rooted,
   delegable certificate (the consent) → rooted
   (`sap:docs/spec/02-verification.md:182`).

Mark from 0 **[C]**: `max(0, 1767225600, 1767225660) = 1767225660`.
Vector **[V]**: `1767225660`
(`sap:protocol/testdata/vectors/chains.json:275`). Reference **[G]**:
`verified` lists both certs, iat `1767225600` and `1767225660`.
`VerifyChain` computes `verified` before and independently of the
verdict (`sap:protocol/cert/authorize.go:551`); the consent is rooted
at `sap:protocol/cert/authorize.go:442`, the link at
`sap:protocol/cert/authorize.go:462`, and the delegable consent's
audience becomes a rooting principal at
`sap:protocol/cert/authorize.go:362`.

## The whole accepted fold

```mermaid
flowchart LR
  C["consent<br/>iss R, aud bob<br/>facet #35;echo, #35;ping<br/>delegable true"] -->|"rule 2: bob = eff.aud<br/>attenuate"| L["link<br/>iss bob, aud carol<br/>facet #35;echo<br/>delegable false"]
  L --> E["eff<br/>aud carol, target R<br/>facet #35;echo, exp +1d"]
  E -->|"rule 4: R in target, #35;echo, live"| B["rule 3: aud carol = signer carol"]
  B --> OK["accepted, mark 1767225660"]
```

## The rejected chain: `forged-link`

The vector differs from `two-links` in one place **[V]**: the link's
`cav.facet` is `["#echo","#admin"]`
(`sap:protocol/testdata/vectors/chains.json:608`), while its `sig` is
unchanged — the same `d6b6f8d0…f3e95f04`
(`sap:protocol/testdata/vectors/chains.json:619`). The generator says
so outright: `forged := bobToCarol` then the facet is replaced
(`sap:protocol/conformance/chains_test.go:219`,
`sap:protocol/conformance/chains_test.go:220`). Receiver, consent,
verb, facet, signer, now and `speakAs` are identical to `two-links`.

Walking the same steps:

| Step | Outcome |
|---|---|
| actors, consent bytes, consent signature | identical to `two-links` [C]: consent authentic |
| rule 1, roots | one candidate root, as before |
| skip presented root | `d6b6…` ≠ `71ae…`: nothing dropped |
| rule 2, 3a `l.can = verb` | `invoke = invoke`: holds |
| **rule 2, 3b signature** | **fails** — below |

The rebuilt canonical bytes of the forged link **[C]** (397 bytes, nine
more than the honest link — the `,"#admin"`):

```
{"aud":"ed:8a875fff1eb38451577acd5afee405456568dd7c89e090863a0557bc7af49f17","can":"invoke","cav":{"delegable":false,"endpoints":[],"facet":["#echo","#admin"],"groups":[],"name":"","postage":"","target":["ed:8a88e3dd7409f195fd52db2d3cba5d72ca6709bf1d94121bf3748801b40f6f5c"],"verbs":[]},"exp":1767312000,"iat":1767225660,"iss":"ed:8139770ea87d175f56a35466c34c7ecccb8d8a91b4ee37a25df60f5b8fc9b394"}
```

SHA-256 **[C]**: `09c1f4b3…d2e4a45b` (honest link: `65e9c8bb…`).

The RFC 8032 check, **[C]**:

| Quantity | honest link | forged link |
|---|---|---|
| `R`, `S` | `d6b6…10bb`, `f1be…5f04` | same (copied) |
| `S < L` | true | true |
| `k = SHA-512(R‖A‖M) mod L` | `0xc9ef9ff5…49b285ed` | `0x3d09acdb…e6292dc` |
| `enc([S]B)` | `ee695987…60d927d1` | `ee695987…60d927d1` |
| `enc(R + [k]A)` | `ee695987…60d927d1` | `45c4160a…d34a8f6c` |
| equal | yes | **no** |

`[S]B` depends only on `S`, so it is the same on both sides; `k`
depends on `M`, so the one added string moves `R + [k]A` and the
equation breaks. That is the whole of "a signature covers the
canonical bytes": the verifier never sees what the signer signed, only
what it rebuilds from the fields it received
(`sap:docs/spec/01-identity-and-certs.md:164`).

So the first rule that fails is **spec 02 rule 2, the signature
clause** of the fold (`sap:docs/spec/02-verification.md:106`). The
fold for this root stops; there is no other root, so the chain is
rejected. Linkage, attenuation, rule 4 and rule 3 are never evaluated.

What the reference returns **[G]**:

```
forged-link chain[0] ... Verify: cert: signature does not verify under iss
forged-link: err=cert: signature does not verify under iss
```

That is `ErrSigMismatch` (`sap:protocol/cert/sign.go:75`), raised at
`sap:protocol/cert/authorize.go:635` with rank 0 (the link index). The
conformance harness maps it to the informative name `signature`
(`sap:protocol/conformance/chains_test.go:84`,
`sap:protocol/conformance/chains_test.go:344`), which is what the
vector records (`sap:protocol/testdata/vectors/chains.json:625`) and
what the spec's error table defines
(`sap:docs/spec/02-verification.md:145`).

**The mark still moves.** The consent is R-signed and verifies → rooted.
The forged link does not verify → not rooted, whatever its `iss`.
Mark **[C]**: `max(0, 1767225600) = 1767225600`; vector **[V]**:
`1767225600` (`sap:protocol/testdata/vectors/chains.json:626`);
reference **[G]**: one rooted cert, iat `1767225600`. The rejection
still advances the clock by the consent's iat — the "accepted or not"
clause of spec 02 § Time.

```mermaid
flowchart LR
  C["consent R to bob<br/>authentic"] --> V{"rule 2:<br/>can = invoke?"}
  V -->|yes| S{"rule 2:<br/>Ed25519 over rebuilt bytes"}
  S -->|"k changed, [S]B != R+[k]A"| X["reject: signature<br/>ErrSigMismatch, rank 0"]
  X --> M["mark = consent iat 1767225600"]
```

### Would the forgery have gained anything?

Suppose a verifier skipped the signature clause. Linkage would hold
(bob is still the consent's aud). Attenuation would intersect the
facets: `[#echo,#ping] ∩ [#echo,#admin] = [#echo]` **[C]**. `#admin`
cannot survive because the consent never granted it. Rule 4 and rule 3
pass as in `two-links`, so that verifier would **accept** — the vector
does discriminate a missing signature check (verdict flips from false
to true) even though the forgery could not widen authority. A forgery
that *narrowed* or kept the facet set, or changed `aud`, would test the
same clause; this one also shows attenuation and the signature are
independent guards.

## Surprises

1. **Rule numbers and step numbers run in different orders.** Spec 02
   lists step 3 as "Effective checks (rule 4)" and step 4 as "Audience
   binding (rule 3)" (`sap:docs/spec/02-verification.md:111`,
   `sap:docs/spec/02-verification.md:116`). The reference evaluates
   them in step order — rule 4 then rule 3
   (`sap:protocol/cert/authorize.go:647`,
   `sap:protocol/cert/authorize.go:668`). Accept/reject is unaffected;
   the informative error name is: a chain that both misses the facet
   and has an unbound audience reports `facet`, not `aud-unbound`.
2. **`S < L` lives in the Go standard library, not in sap.** Spec 01
   makes it a MUST (`sap:docs/spec/01-identity-and-certs.md:30`); sap
   delegates to `crypto/ed25519.Verify`
   (`sap:protocol/cert/verifybytes.go:34`), whose internal verify calls
   `SetCanonicalBytes(sig[32:])` (Go 1.27.4,
   `crypto/internal/fips140/ed25519`, line 318). Correct today, but no
   sap vector I saw covers a non-canonical `S`, so a port to another
   library would not be caught by the chain vectors.
3. **The harness compares `eff` arrays as strings, the spec says sets.**
   Spec 02's vector section says to compare `expect.eff` arrays "as
   sets" (`sap:docs/spec/02-verification.md:286`); the Go harness
   compares the marshalled JSON byte for byte
   (`sap:protocol/conformance/chains_test.go:398`). It only matters for
   a port that copies the harness and orders intersections differently
   (`intersectStr` keeps the parent's order,
   `sap:protocol/cert/authorize.go:882`).
4. **`chains.json` carries no canonical bytes.** `certs.json` does
   (`sap:docs/spec/01-identity-and-certs.md:205`); for chain vectors a
   second implementation has to get canonicalization right first or
   every case fails at the signature clause with a misleading name.
   Hand-working required re-deriving them; the signature check is the
   only thing that confirms them.
5. **The rooted-principal rule is `invoke`-only in code.**
   `rootedPrincipals` requires `c.Can == VerbInvoke`
   (`sap:protocol/cert/authorize.go:362`); spec 02 § Time roots under
   any verb. This is the known deviation D11
   (`sap:docs/spec/README.md:61`) and does not touch these two cases,
   but it is visible on the exact path Step 7 walks.

## Open questions

- **Does any vector exercise a non-canonical `S` (≥ L) for `ed:` or a
  high-`s` for `eth:`?** I did not search `certs.json` and
  `envelopes.json` for one. Settle: grep the vector notes for "S ≥ L"
  / "malleable", or add a `chains.json` case whose link has `S + L`.
  (D7 says high-`s` eth signatures are accepted today,
  `sap:docs/spec/README.md:57`.)
- **Is the reported error for a chain failing several roots stable
  across consent orders?** `verifyChain` keeps the first error of the
  highest rank (`sap:protocol/cert/authorize.go:593`); with two roots
  failing at the same rank, consent order picks the name. Informative
  only, but I did not test it; a two-consent rejected vector would
  settle it.
- **Why does the forged vector add a facet the consent already
  excludes?** Possibly deliberate (keep the failure isolated to the
  signature clause), possibly incidental. The generator comment
  (`sap:protocol/conformance/chains_test.go:220`) does not say. Only
  the author can settle it.

## How this was verified

Run (all on 2026-12-18, sap at 9f064ec, Go 1.27.4, Python 3):

- `python3 /tmp/swarm/x-byhand.work/byhand.py` (Appendix A): derives
  the three ids from the seeds (3/3 match the vector), rebuilds four
  canonical texts, runs RFC 8032 verification on each (consent ×2 and
  honest link: true; forged link: false). Output kept in
  `/tmp/swarm/x-byhand.work/byhand.out`.
- `go run .` in `/tmp/swarm/x-byhand.work/refcheck` (Appendix B,
  `replace` to the read-only sap checkout, `GOPROXY=off`): reference
  canonical bytes, `cert.Verify`, `cert.VerifyChain` error and rooted
  certs for both cases.
- A string comparison of the Python and Go canonical bytes of both
  links: equal. A rebuild of the 13 ASCII non-rotation `ok` vectors in
  `certs.json`: 13/13 byte-equal to their `canonical`.
- `go test -count=1 ./conformance -run 'TestChainVectors/(two-links|forged-link)$' -v`
  in sap `protocol/`: both PASS (verdict, error name, spec mark,
  reference mark, eff).
- `go test -count=1 ./conformance ./cert` in sap `protocol/`: ok.

Only read, not executed: the spec text, `resolve`, the pin hop,
speak-as branches and `answersFor`'s held-speak-as branch (not reached
by either vector), the Quint models (not opened). The Go stdlib `S < L`
claim was read from the Go 1.27.4 source in the nix store, not tested.

## Appendix A — the by-hand script

`/tmp/swarm/x-byhand.work/byhand.py`. The Ed25519 part follows the RFC
8032 §6 reference code; the JCS part handles only what these records
contain (ASCII strings, integers, booleans, arrays, objects).

```python
#!/usr/bin/env python3
"""By-hand check of chains.json two-links / forged-link; values COMPUTED unless marked VECTOR."""
import hashlib, json, sys

VEC = "/home/mar/git/sap/protocol/testdata/vectors/chains.json"

# ---- RFC 8032 section 6 (Ed25519), verbatim in structure ----
p = 2**255 - 19
L = 2**252 + 27742317777372353535851937790883648493
d = -121665 * pow(121666, p - 2, p) % p
def modp_inv(x): return pow(x, p - 2, p)
def point_add(P, Q):
    A, B = (P[1]-P[0]) * (Q[1]-Q[0]) % p, (P[1]+P[0]) * (Q[1]+Q[0]) % p
    C, D = 2 * P[3] * Q[3] * d % p, 2 * P[2] * Q[2] % p
    E, F, G, H = B-A, D-C, D+C, B+A
    return (E*F, G*H, F*G, E*H)
def point_mul(s, P):
    Q = (0, 1, 1, 0)
    while s > 0:
        if s & 1: Q = point_add(Q, P)
        P = point_add(P, P); s >>= 1
    return Q
def point_equal(P, Q):
    if (P[0]*Q[2] - Q[0]*P[2]) % p != 0: return False
    if (P[1]*Q[2] - Q[1]*P[2]) % p != 0: return False
    return True
modp_sqrt_m1 = pow(2, (p-1)//4, p)
def recover_x(y, sign):
    if y >= p: return None
    x2 = (y*y-1) * modp_inv(d*y*y+1)
    if x2 == 0: return None if sign else 0
    x = pow(x2, (p+3)//8, p)
    if (x*x - x2) % p != 0: x = x * modp_sqrt_m1 % p
    if (x*x - x2) % p != 0: return None
    if (x & 1) != sign: x = p - x
    return x
g_y = 4 * modp_inv(5) % p
g_x = recover_x(g_y, 0)
G = (g_x, g_y, 1, g_x*g_y % p)
def point_compress(P):
    zinv = modp_inv(P[2]); x = P[0]*zinv % p; y = P[1]*zinv % p
    return int.to_bytes(y | ((x & 1) << 255), 32, "little")
def point_decompress(s):
    y = int.from_bytes(s, "little"); sign = y >> 255; y &= (1 << 255) - 1
    x = recover_x(y, sign)
    return None if x is None else (x, y, 1, x*y % p)
def sha512_modq(s): return int.from_bytes(hashlib.sha512(s).digest(), "little") % L
def secret_expand(seed):
    h = hashlib.sha512(seed).digest()
    a = int.from_bytes(h[:32], "little")
    a &= (1 << 254) - 8; a |= (1 << 254)
    return h, a
def secret_to_public(seed):
    _, a = secret_expand(seed); return point_compress(point_mul(a, G))
def verify(pub, msg, sig, trace):
    A = point_decompress(pub)
    if not A: trace("A does not decompress"); return False
    Rs = sig[:32]; R = point_decompress(Rs)
    if not R: trace("R does not decompress"); return False
    s = int.from_bytes(sig[32:], "little")
    trace(f"S < L ? {s < L}")
    if s >= L: return False
    h = sha512_modq(Rs + pub + msg)
    trace(f"k = SHA-512(R || A || M) mod L = {h:#x}")
    sB, hA = point_mul(s, G), point_mul(h, A)
    lhs, rhs = point_compress(sB), point_compress(point_add(R, hA))
    trace(f"enc([S]B)      = {lhs.hex()}")
    trace(f"enc(R + [k]A)  = {rhs.hex()}")
    return point_equal(sB, point_add(R, hA))

# ---- JCS (RFC 8785) for this record shape: ASCII keys/strings, ints, bools, arrays ----
def jstr(s):
    assert all(0x20 <= ord(ch) < 0x7f for ch in s), "non-ASCII path not needed here"
    return '"' + s.replace('\\', '\\\\').replace('"', '\\"') + '"'
def jcs(v):
    if isinstance(v, bool): return "true" if v else "false"
    if isinstance(v, int): return str(v)
    if isinstance(v, str): return jstr(v)
    if isinstance(v, list): return "[" + ",".join(jcs(x) for x in v) + "]"
    if isinstance(v, dict): return "{" + ",".join(jstr(k) + ":" + jcs(v[k]) for k in sorted(v)) + "}"
    raise TypeError(v)
CAV_KEYS = ["delegable","endpoints","facet","groups","name","postage","target","verbs"]
def canonical(cert):  # spec 01 Canonical form: the cert without sig, every caveat present
    assert sorted(cert["cav"]) == CAV_KEYS
    body = {k: cert[k] for k in ("iss","aud","can","cav","iat","exp")}
    return jcs(body).encode()

def ed_pub(actor):
    assert actor.startswith("ed:") and len(actor) == 3 + 64 and actor[3:] == actor[3:].lower()
    return bytes.fromhex(actor[3:])

def main():
    v = json.load(open(VEC))
    keys = {k["name"]: k for k in v["keys"]}
    name_of = {k["id"]: k["name"] for k in v["keys"]}
    print("== identity: id = 'ed:' + hex(enc([clamp(SHA-512(seed)[0:32])]B)) ==")
    for n in ("receiver", "bob", "carol"):
        seed = bytes.fromhex(keys[n]["private"])
        h, a = secret_expand(seed)
        pub = secret_to_public(seed)
        print(f"{n}: seed(VECTOR)={keys[n]['private'][:16]}...  SHA-512(seed)[0:32]={h[:32].hex()}")
        print(f"   clamped a = {a:#x}")
        print(f"   computed id = ed:{pub.hex()}  matches VECTOR id: {'ed:'+pub.hex()==keys[n]['id']}")
    for case in sys.argv[1:] or ["two-links", "forged-link"]:
        c = next(x for x in v["cases"] if x["name"] == case)
        print(f"\n== case {case} ==")
        print("VECTOR expect:", json.dumps(c["expect"]))
        certs = [("consent", c["receiver"]["consents"][0])] + [(f"chain[{i}]", l) for i, l in enumerate(c["chain"])]
        for label, ct in certs:
            m = canonical(ct)
            print(f"\n-- {label}: iss={name_of.get(ct['iss'])} aud={name_of.get(ct['aud'], ct['aud'])}")
            print(f"canonical ({len(m)} bytes):\n{m.decode()}")
            print(f"SHA-256(canonical) = {hashlib.sha256(m).hexdigest()}")
            sig = bytes.fromhex(ct["sig"])
            print(f"sig(VECTOR) R={sig[:32].hex()}\n             S={sig[32:].hex()}")
            ok = verify(ed_pub(ct["iss"]), m, sig, lambda s: print("   ", s))
            print(f"signature verifies under iss: {ok}")

if __name__ == "__main__":
    main()
```

## Appendix B — the reference check

`/tmp/swarm/x-byhand.work/refcheck/`, a `main` package with
`require github.com/marnyg/sap/protocol v0.0.0` and
`replace … => /home/mar/git/sap/protocol`, sap's `go.sum` copied in.
Core of it:

```go
r := cert.Receiver{ID: cert.ActorID(c.Receiver.ID), Consents: dec(c.Receiver.Consents)}
chain := dec(c.Chain) // cert.DecodeCert on each raw link
for i, l := range chain {
    cb, _ := cert.CanonicalBytes(l)
    fmt.Printf("%s chain[%d] canonical: %s\n  Verify: %v\n", c.Name, i, cb, cert.Verify(l))
}
eff, verified, err := cert.VerifyChain(r, cert.Verb(c.Verb), chain, nil,
    cert.ActorID(c.Signer), c.Facet, c.Now)
fmt.Printf("%s: err=%v\n  eff.Aud=%s target=%v facet=%v delegable=%v exp=%d\n",
    c.Name, err, eff.Aud, eff.Cav.Target, eff.Cav.Facet, eff.Cav.Delegable, eff.Exp)
for _, v := range verified {
    fmt.Printf("  rooted: iss=%s… iat=%d\n", v.Iss[:11], v.Iat)
}
```

Its output (`/tmp/swarm/x-byhand.work/refcheck.out`) is the **[G]** values above.

## Appendix C — full computed values

Clamped Ed25519 scalars **[C]**:

| Actor | `a` |
|---|---|
| receiver | `0x6ef3be88c076c19bb651865203171aaeacf6e96de1460f412c4efa75fb6ee858` |
| bob | `0x4ea1fc69f34e1ddb9387c786890ec40ab5b0d5b1eb7818208c8cc3c96b623ca8` |
| carol | `0x7840d392092d81ce3299232d378e16871855d32be12fa820de04ff808f243fa8` |

Per certificate **[C]**: canonical length, SHA-256 of the canonical
text, and `k = SHA-512(R‖A‖M) mod L`. The forged link's
`enc(R + [k]A)` is `45c4160ab98dcee00da37d16d1dc54b19941f57d645c88ea2a1bcc6cd34a8f6c`.

| Cert | bytes | SHA-256 | `k` |
|---|---|---|---|
| consent | 395 | `f373d61258de756ddef3c88c244749c2e4a9617f9976e358dd8e6d2185afee8b` | `0xea02b0d42d3c15f2f61349bbf6fd2ce554cf83c0eeec063a9c885692f17ba8a` |
| honest link | 388 | `65e9c8bb3dbe3eee086df9a5eb0b454f59ec719b0ed1f54e09a0dc21eb6fade5` | `0xc9ef9ff57e952aae0cc4cd47d8bee84d57d57c7c56bffc99897534849b285ed` |
| forged link | 397 | `09c1f4b35fa58e6ae6f6a1843b6ad0045e0df36495dd868860997c70d2e4a45b` | `0x3d09acdb6ded4f6d66df21056cb5d021914b9ef6b531f6f0a39ebdfde6292dc` |
