# Envelope and mandated facets (sap spec 03 and 04), read as a conformance check against `protocol/`

> Method: conformance reading. Each normative sentence of the spec is matched to the code that implements it and the test that pins it. Scope: `sap:docs/spec/03-envelope.md` and `sap:docs/spec/04-mandated-facets.md`, plus the parts of 00 they invoke, against `sap:protocol/{envelope,actor,postage,lighthouse,provisioner,spawn,conformance}`. Read against talos-config a82bdbe and sap 9f064ec.

## Method

I went through 03 and 04 sentence by sentence. Each sentence that obliges,
forbids or permits something got a row. A row names the code line that
makes the sentence true, the test or vector that would fail if that line
changed, and a verdict:

| Verdict | Meaning |
|---|---|
| implemented+tested | code enforces it and a test or vector fails if it stops |
| implemented | code enforces it; no test pins it |
| spec-only | no code carries it (an emitter-side rule no reference emitter breaks, or a sentence with nothing to enforce) |
| reference differs | the reference accepts or emits something the sentence excludes |

The capitalised keywords are rare. 03 and 04 together hold 13 RFC 2119
keywords (`MUST`/`SHOULD`/`MAY`, `grep -o` count). Most of the rules are
plain prose: "checks … in this order", "accepts … iff". Following 00's
"Fail closed" (`sap:docs/spec/00-conventions.md:20`), I counted those as
normative too. Table A covers the keyword sentences. Tables B–E cover the
prose rules. Where a row looked like "reference differs", I wrote a probe
against the exported API (`/tmp/swarm/x-spec-vs-code.work/probe/probe_test.go`)
and recorded what the reference did.

What the method can show:

- where a rule lives, and whether anything fails when it is broken;
- leniencies a decoder has that the text forbids, as concrete inputs;
- which of these ADR-0014 already lists (D1–D11, `sap:docs/spec/README.md:49`).

What it cannot show:

- whether the rules are the right ones. Every row takes the text as given.
- concurrency and liveness behaviour. A table row cannot show that the
  mailbox loop is the only writer (`sap:protocol/actor/actor.go:31`).
  For that I relied on the code comments and did not verify it.
- the iroh binding (spec 05) and the chain rule itself (spec 02). Both
  show up here only as callees.
- whether a second implementation built from the text would agree with
  the reference on inputs I did not think to build.

## Reading the two documents as a pipeline

03 defines a receiver as an ordered list of checks. The reference splits
that list between two goroutines. The split is the main thing to keep in
mind when reading the rows below:

```mermaid
flowchart LR
  subgraph serve["transport goroutine (actor.serve)"]
    s1["1 decode"] --> s2["2 sig"] --> s3["3 to.target"] --> sp["early postage (MAY)"]
  end
  subgraph loop["mailbox loop (actor.process → envelope.VerifyAuthenticated)"]
    l3["3 again"] --> l4["4 seq range"] --> l5["5 mark"] --> l6["6 loc"] --> l7["7 chain"] --> l8["8 postage"] --> l9["9 facet"] --> l10["10 handler"]
  end
  sp -->|"enqueue or drop (MAY)"| l3
```

- Steps 1–3 run in `serve` (`sap:protocol/actor/actor.go:501` to 515).
- The optional early `postage` reply runs there too (`sap:protocol/actor/actor.go:516`).
- Steps 3–7 run again, or for the first time, in
  `sap:protocol/envelope/envelope.go:592`.
- Steps 8–10 run in `sap:protocol/actor/actor.go:662` to 674.

The conformance harness `runStep` (`sap:protocol/conformance/envelopes_test.go:348`)
rebuilds this chain from exported calls, minus the mailbox, the handler
and the early-postage shortcut. Scenario vectors therefore never reach
`unknown-facet`, `error` or the shortcut.

## A. Every RFC 2119 keyword in 03 and 04

| # | Spec sentence | Kw | Code | Test | Verdict |
|---|---|---|---|---|---|
| A1 | receiver may drop without replying (`sap:docs/spec/03-envelope.md:9`) | MAY | mailbox full ⇒ `dropped++`, no reply (`sap:protocol/actor/actor.go:524`) | `sap:protocol/actor/actor_test.go:995` | implemented+tested |
| A2 | wire form is canonical form with `sig` (`sap:docs/spec/03-envelope.md:44`) | SHOULD | `Encode` = JCS of the wire shape incl. sig (`sap:protocol/envelope/envelope.go:309`) | wire == canonical-with-sig (`sap:protocol/conformance/envelopes_test.go:413`) | implemented+tested |
| A3 | `seq` in 1 … 2^53−1 (`sap:docs/spec/03-envelope.md:52`) | MUST | `Sign` refuses (`sap:protocol/envelope/envelope.go:449`) | `sap:protocol/envelope/envelope_test.go:587` | implemented+tested |
| A4 | `seq` strictly increases per `(from, to.target)`; never reused, even after reject/drop (`sap:docs/spec/03-envelope.md:53`) | MUST | per-receiver counter, incremented before send (`sap:protocol/actor/actor.go:756`); one in-flight per edge (`sap:protocol/actor/actor.go:748`) | restart without `SeqBase` reuses and is refused `replay` (`sap:protocol/actor/actor_test.go:666`) | **reference differs** when `SeqBase` is nil; see U6 |
| A5 | a sender that lost its counters re-seeds from a clock, never ns (`sap:docs/spec/03-envelope.md:55`) | SHOULD | `SeqBase`, opt-in, documented µs (`sap:protocol/actor/actor.go:193`); seed `max(SeqBase()-1,0)` (`sap:protocol/actor/actor.go:754`) | seeded restart lands above the mark (`sap:protocol/actor/actor_test.go:669`) | implemented+tested (opt-in) |
| A6 | valid `loc` may update R's location cache (`sap:docs/spec/03-envelope.md:87`) | MAY | only on a full step-7 accept (`sap:protocol/actor/actor.go:653`) | newer record cached (`sap:protocol/actor/actor_test.go:841`) | implemented+tested |
| A7 | may reply `postage` right after step 3, without advancing the mark (`sap:docs/spec/03-envelope.md:95`) | MAY | `refusesUnstamped` (`sap:protocol/actor/actor.go:597`), called before enqueue (`sap:protocol/actor/actor.go:516`) | mark stays 0 (`sap:protocol/lighthouse/lighthouse_test.go:383`); mixed facet falls through (`sap:protocol/lighthouse/lighthouse_test.go:397`) | implemented+tested |
| A8 | reply wire form is canonical with `sig` (`sap:docs/spec/03-envelope.md:112`) | SHOULD | `EncodeReply` (`sap:protocol/envelope/envelope.go:337`) | reply canonical vectors (`sap:protocol/conformance/envelopes_test.go:433`) | implemented+tested |
| A9 | requester must not parse refusal reasons (`sap:docs/spec/04-mandated-facets.md:18`) | MUST NOT | `RemoteError` carries `Msg` opaquely (`sap:protocol/actor/actor.go:830`); `#renew` reasons become `errors.New` text, never matched (`sap:protocol/actor/renew.go:94`) | none (absence of a branch) | implemented. `rg` finds no non-test branch on a reason in sap or `config-server/` |
| A10 | `want` must decode as a certificate (`sap:docs/spec/04-mandated-facets.md:42`) | MUST | strict `cert.DecodeCert(it.Want)` (`sap:protocol/actor/renew.go:168`) | — (`RefuseMalformed` is in no test) | implemented |
| A11 | a frontdoor consent must name a requirement (`sap:docs/spec/04-mandated-facets.md:86`) | MUST | mint refuses `""` (`sap:protocol/actor/frontdoor.go:43`); verifier binds `aud "*"` only with postage (`sap:protocol/cert/authorize.go:666`) | `sap:protocol/lighthouse/lighthouse_test.go:266` | implemented+tested |
| A12 | a lighthouse may bound its directory, refusing only *new* publishers and never evicting live ones (`sap:docs/spec/04-mandated-facets.md:113`) | MAY | `sap:protocol/lighthouse/lighthouse.go:229`; only expired entries are evicted (`sap:protocol/lighthouse/lighthouse.go:243`) | `sap:protocol/lighthouse/lighthouse_test.go:328` | implemented+tested |
| A13 | with a relay birth link, the kit must hold a matching relay chain (`sap:docs/spec/04-mandated-facets.md:203`) | MUST | in `Born`, not `CheckKit` (`sap:protocol/spawn/spawn.go:1124`) | `sap:protocol/spawn/spawn_test.go:1106` | implemented+tested |

Tally: 10 implemented+tested, 2 implemented, 1 reference differs (A4).

## B. 03 prose rules: envelope shape, canonical form, sending

| # | Spec sentence | Code | Test | Verdict |
|---|---|---|---|---|
| B1 | every key but `postage` always present; `loc` null when absent; `payload` "" when empty (`sap:docs/spec/03-envelope.md:25`) | emit: `nonNilBytes`, `encodeLoc` → `null` (`sap:protocol/envelope/envelope.go:215`). Decode: plain struct fields, absence = zero value (`sap:protocol/envelope/envelope.go:189`) | emit: `empty-payload` vector; decode: none | **reference differs** on decode (U1) |
| B2 | `postage` present only when non-empty (`sap:docs/spec/03-envelope.md:22`) | `omitempty` (`sap:protocol/envelope/envelope.go:193`) | `sap:protocol/envelope/envelope_test.go:640` | emit: implemented+tested. Decode accepts `"postage":""` (U2) |
| B3 | signed bytes are JCS of the envelope without `sig`, key set as listed (`sap:docs/spec/03-envelope.md:32`) | `CanonicalBytes` (`sap:protocol/envelope/envelope.go:284`); JCS via `gowebpki/jcs` (`sap:protocol/envelope/envelope.go:276`) | byte-exact `canonical` vectors (`sap:protocol/conformance/envelopes_test.go:410`) | implemented+tested |
| B4 | certs in `proof`/`loc` as full wire objects, `sig` lowercase hex without `0x` (`sap:docs/spec/03-envelope.md:37`) | `cert.Encode` → `hex.EncodeToString` (`sap:protocol/cert/decode.go:175`) | `hot-key-proof`, `with-loc` vectors | implemented+tested |
| B5 | `postage` inside the signature (`sap:docs/spec/03-envelope.md:41`) | part of `wireEnvelope` | swap and strip both break sig (`sap:protocol/envelope/envelope_test.go:671`) | implemented+tested |
| B6 | hash = SHA-256 of canonical-with-sig, rebuilt from decoded values (`sap:docs/spec/03-envelope.md:46`) | `Hash` = SHA-256(`Encode(e)`) (`sap:protocol/envelope/envelope.go:318`) | `sap:protocol/envelope/envelope_test.go:521`; `sap:protocol/conformance/envelopes_test.go:416` | implemented+tested. Probe P13b: a non-canonical received text hashes differently from the rebuilt one, as the rule intends |
| B7 | `proof`: held links root-side first plus speak-as, one array (`sap:docs/spec/03-envelope.md:58`) | `proofFor` (`sap:protocol/actor/actor.go:709`) | `hot-key-proof` scenario | implemented+tested |
| B8 | receiver partitions proof by verb, order kept (`sap:docs/spec/03-envelope.md:61`) | `SplitProof` (`sap:protocol/envelope/envelope.go:543`) | `sap:protocol/envelope/envelope_test.go:285` | implemented+tested |

## C. 03 prose rules: the receiver's ten steps, reply, status, postage

| # | Step / sentence | Code | Test | Verdict |
|---|---|---|---|---|
| C1 | 1 text decodes, else close (`sap:docs/spec/03-envelope.md:72`) | `serve` returns on `Decode` error (`sap:protocol/actor/actor.go:503`); `strictDecode` rejects unknown keys and trailing data (`sap:protocol/envelope/envelope.go:364`) | `sap:protocol/actor/actor_test.go:1077`; vector "not JSON" (`sap:protocol/conformance/envelopes_test.go:327`) | implemented+tested, with the decoder leniencies in §Divergences |
| C2 | 2 sig verifies, else close (`sap:docs/spec/03-envelope.md:73`) | `sap:protocol/actor/actor.go:505` | `sap:protocol/actor/actor_test.go:1059`; tamper vector (`sap:protocol/conformance/envelopes_test.go:326`) | implemented+tested |
| C3 | 3 `to.target = R`, reply `wrong-target` (`sap:docs/spec/03-envelope.md:74`) | `sap:protocol/actor/actor.go:512` and `sap:protocol/envelope/envelope.go:593` | `sap:protocol/actor/actor_test.go:1051`; no mark move (`sap:protocol/envelope/envelope_test.go:252`) | implemented+tested |
| C4 | 4 `seq` range, reply `rejected` (`sap:docs/spec/03-envelope.md:75`) | `sap:protocol/envelope/envelope.go:596`; `ErrSeqRange` falls to the default `rejected` (`sap:protocol/actor/actor.go:683`) | vector "seq 0 is out of range" → `rejected` (`sap:protocol/conformance/envelopes_test.go:323`, `sap:protocol/testdata/vectors/envelopes.json:323`); no mark move (`sap:protocol/envelope/envelope_test.go:604`) | implemented+tested. Above 2^53−1 see U5 |
| C5 | 5 `seq` > mark; mark advances here whatever follows (`sap:docs/spec/03-envelope.md:76`) | atomic check-and-advance (`sap:protocol/envelope/seq.go:30`), called at `sap:protocol/envelope/envelope.go:599` | seq spent by chain reject (`sap:protocol/envelope/envelope_test.go:266`); by bad loc (`sap:protocol/conformance/envelopes_test.go:321`) | implemented+tested |
| C6 | 6 `loc`: can, iss = from, exp > now, sig; `aud` not judged (`sap:docs/spec/03-envelope.md:77`) | `checkLoc` (`sap:protocol/envelope/envelope.go:520`) | `sap:protocol/envelope/envelope_test.go:477` | implemented+tested |
| C7 | 7 chain with signer = from, facet = to.facet, verb bound by R (`sap:docs/spec/03-envelope.md:78`) | `sap:protocol/envelope/envelope.go:609`; verb from `Verbs` (`sap:protocol/actor/actor.go:578`) | chain args (`sap:protocol/envelope/envelope_test.go:282`) | implemented+tested |
| C8 | 8 postage if eff carries it (`sap:docs/spec/03-envelope.md:79`) | `checkPostage` (`sap:protocol/actor/actor.go:621`) | frontdoor scenario (`sap:protocol/conformance/envelopes_test.go:339`, 340) | implemented+tested |
| C9 | 9 handler exists, else `unknown-facet` (`sap:docs/spec/03-envelope.md:80`) | `sap:protocol/actor/actor.go:665` | `sap:protocol/actor/actor_test.go:250` (after 7: a facet outside eff is `unauthorized` first, line 246) | implemented+tested |
| C10 | 10 handler error → `error`; else `ok` (`sap:docs/spec/03-envelope.md:81`) | `sap:protocol/actor/actor.go:671` | lighthouse/provisioner refusal tests, e.g. `sap:protocol/provisioner/provisioner_test.go:240` | implemented+tested |
| C11 | after 7, accepted or not, fold rooted certs into the clock mark (`sap:docs/spec/03-envelope.md:83`) | `ObserveAll(res.Verified)` on both paths (`sap:protocol/actor/actor.go:652`); `Verified` survives `ErrChain` (`sap:protocol/envelope/envelope.go:613`) | `sap:protocol/envelope/envelope_test.go:303` | implemented+tested. What is folded is D11 (`sap:docs/spec/README.md:61`) |
| C12 | reply canonical `{"from","loc","payload","re"}` (`sap:docs/spec/03-envelope.md:111`) | `wireReply` (`sap:protocol/envelope/envelope.go:200`) | reply vectors | implemented+tested |
| C13 | requester accepts iff sig, `re` = hash, `from` = to.target, `loc` passes 6 (`sap:docs/spec/03-envelope.md:116`) | `VerifyReply` (`sap:protocol/envelope/envelope.go:622`) | `sap:protocol/envelope/envelope_test.go:348`, 353; loc at `sap:protocol/envelope/envelope_test.go:495` | implemented+tested. Hex leniency on `re`: U3 |
| C14 | status `code` non-empty (`sap:docs/spec/03-envelope.md:127`) | `sap:protocol/actor/actor.go:414` | status vectors (`sap:protocol/conformance/envelopes_test.go:446`) | implemented+tested. Unknown keys: D8 |
| C15 | `bad-sig` reserved, never sent (`sap:docs/spec/03-envelope.md:143`) | constant kept, no emitter (`sap:protocol/actor/actor.go:381`) | `sap:protocol/actor/actor_test.go:1369` | implemented+tested |
| C16 | any code but `ok`, unknown included, is failure (`sap:docs/spec/03-envelope.md:144`) | `sap:protocol/actor/actor.go:829` | `wantRemote` across actor tests | implemented+tested |
| C17 | unknown requirement scheme rejects (`sap:docs/spec/03-envelope.md:155`) | `ParsePoW` (`sap:protocol/postage/postage.go:101`) | vector `unknown-scheme` (`sap:protocol/conformance/envelopes_test.go:277`) | implemented+tested |
| C18 | no spent-token set; re-send is a step-5 replay (`sap:docs/spec/03-envelope.md:156`) | no state in `PoW` (`sap:protocol/postage/postage.go:88`) | "the same envelope again" → `replay` | implemented+tested |
| C19 | preimage = SHA-256 of canonical without `sig` and `postage` (`sap:docs/spec/03-envelope.md:159`) | `PostagePreimage` (`sap:protocol/envelope/envelope.go:297`) | `sap:protocol/envelope/envelope_test.go:656`; `postage_preimage` vectors | implemented+tested |
| C20 | `<bits>` decimal 1 … 64, no sign, no leading zeros (`sap:docs/spec/03-envelope.md:165`) | `strconv.Atoi` + range (`sap:protocol/postage/postage.go:103`) | `bits-zero`, `bits-over-max` (`sap:protocol/conformance/envelopes_test.go:278`) | range tested. Sign and leading zeros: D9 |
| C21 | token lowercase hex, non-empty; emitters use 8 bytes (`sap:docs/spec/03-envelope.md:166`) | `hex.DecodeString`, `len==0` refuses (`sap:protocol/postage/postage.go:160`); `Solve` emits 8 (`sap:protocol/postage/postage.go:133`) | `token-not-hex` (`sap:protocol/conformance/envelopes_test.go:280`) | **reference differs**: uppercase token checks (U4) |
| C22 | checks iff ≥ bits leading zero bits, MSB first (`sap:docs/spec/03-envelope.md:168`) | `leadingZeroBits` (`sap:protocol/postage/postage.go:111`) | `stamp-ok`, `pow-16`, `insufficient` vectors | implemented+tested |
| C23 | recommended `pow:22` (`sap:docs/spec/03-envelope.md:171`) | `DefaultPoWBits = 22` (`sap:protocol/postage/postage.go:60`) | `TestDefaultRequireIsInVocabulary` | implemented+tested |

## D. 04 prose rules: common rules, `#renew`, `#frontdoor`

| # | Spec sentence | Code | Test | Verdict |
|---|---|---|---|---|
| D-1 | every payload and `ok` body is a JSON object (`sap:docs/spec/04-mandated-facets.md:13`) | handlers `json.Unmarshal`; bodies via `json.Marshal` | — | **reference differs** in two spots: `#publish` takes a zero-byte payload as `{}` (`sap:protocol/lighthouse/lighthouse.go:214`) and answers with a zero-byte body (`sap:protocol/lighthouse/lighthouse.go:238`). Unknown keys: D10 |
| D-2 | a refusal is status `error`, reason in `msg` (`sap:docs/spec/04-mandated-facets.md:16`) | `sap:protocol/actor/actor.go:672` | `sap:protocol/spawn/spawn_test.go:389` | implemented+tested |
| D-3 | location rule; greater `iat` wins (`sap:docs/spec/04-mandated-facets.md:23`) | `CheckLocation` (`sap:protocol/actor/location.go:30`); cache keeps the newer (`sap:protocol/actor/location.go:48`) | `sap:protocol/actor/actor_test.go:841` | implemented+tested ("older does not replace" is untested) |
| D-4 | every actor exposes `#renew`; asking needs a chain (`sap:docs/spec/04-mandated-facets.md:32`) | registered in `New` (`sap:protocol/actor/actor.go:244`); ordinary facet (`sap:protocol/actor/renew.go:15`) | holder of B-signed certs without a chain refused (`sap:protocol/actor/actor_test.go:356`) | implemented+tested |
| D-5 | one result per item, in order (`sap:docs/spec/04-mandated-facets.md:46`) | `sap:protocol/actor/renew.go:143` | `sap:protocol/actor/actor_test.go:315` | implemented+tested |
| D-6 | rules 1–5 in order: malformed, not issued, expired, aud, wider (`sap:docs/spec/04-mandated-facets.md:53`) | `renewOne` (`sap:protocol/actor/renew.go:152`, 156, 159, 162, 172) | `sap:protocol/actor/actor_test.go:347` to 353; hot-key aud cases `sap:protocol/actor/actor_test.go:455` | implemented+tested, rule 1 excepted (no `RefuseMalformed` test) |
| D-7 | rule 2's hot-key and sibling-key paths (`sap:docs/spec/04-mandated-facets.md:54`) | `issuedByMe` (`sap:protocol/actor/renew.go:248`) | `TestRenewViaHolderHotKey`, `TestRenewAcrossHotKeyRotation` (`sap:protocol/actor/actor_test.go:489`) | implemented+tested |
| D-8 | fresh cert: `iss = G`, `iat = now`, `exp = now + ttl`, default ttl = held lifetime (`sap:docs/spec/04-mandated-facets.md:69`) | `sap:protocol/actor/renew.go:177` to 193 | `sap:protocol/actor/actor_test.go:328` | implemented+tested |
| D-9 | own consent renewed ⇒ hold fresh beside it (`sap:docs/spec/04-mandated-facets.md:72`) | `reinstallConsent` (`sap:protocol/actor/renew.go:219`) | `TestRenewOwnConsentReinstalls` (`sap:protocol/actor/actor_test.go:1275`) | implemented+tested |
| D-10 | every reply carries the grantor's location (`sap:docs/spec/04-mandated-facets.md:73`) | `signReply` attaches `CurrentLocation()` (`sap:protocol/actor/actor.go:546`), nil if none or expired (`sap:protocol/actor/location.go:147`) | carried (`sap:protocol/actor/actor_test.go:308`); withheld when expired (`sap:protocol/actor/actor_test.go:1227`) | implemented when the grantor holds a live record. The text says "every" |
| D-11 | an empty chain under the frontdoor binds anyone; stamp due at step 8 (`sap:docs/spec/04-mandated-facets.md:85`) | `sap:protocol/cert/authorize.go:665` | `stamped` scenario → `accept` | implemented+tested |
| D-12 | mint the frontdoor with the location record's lifetime (`sap:docs/spec/04-mandated-facets.md:88`) | guidance only (`sap:protocol/actor/frontdoor.go:38`) | — | spec-only (advice; nothing to enforce) |

## E. 04 prose rules: lighthouse and spawning

| # | Spec sentence | Code | Test | Verdict |
|---|---|---|---|---|
| E1 | `#publish` binds verb `publish` (`sap:docs/spec/04-mandated-facets.md:102`) | `sap:protocol/lighthouse/lighthouse.go:126` | `TestPublishNeedsPublishCap` (`sap:protocol/lighthouse/lighthouse_test.go:226`) | implemented+tested |
| E2 | without `loc` the envelope's own is used (`sap:docs/spec/04-mandated-facets.md:106`) | fallback (`sap:protocol/lighthouse/lighthouse.go:175`) | `Publish` relies on it in every lighthouse test | implemented+tested |
| E3 | record keyed by `from`; location rule; frontdoor shape exact (`sap:docs/spec/04-mandated-facets.md:108`) | `decodeRecord` + `CheckFrontdoor` (`sap:protocol/lighthouse/lighthouse.go:136`) | `sap:protocol/lighthouse/lighthouse_test.go:253` | implemented+tested |
| E4 | an older record never replaces a newer one (`sap:docs/spec/04-mandated-facets.md:112`) | `sap:protocol/lighthouse/lighthouse.go:226` | — | implemented |
| E5 | `#lookup` ids non-empty (`sap:docs/spec/04-mandated-facets.md:119`) | `sap:protocol/lighthouse/lighthouse.go:260` | `sap:protocol/lighthouse/lighthouse_test.go:421` | implemented+tested |
| E6 | body has live records only (`sap:docs/spec/04-mandated-facets.md:122`) | `Records` evicts on read (`sap:protocol/lighthouse/lighthouse.go:291`) | `TestRecordsExpire` (`sap:protocol/lighthouse/lighthouse_test.go:286`) | implemented+tested |
| E7 | a client trusts a record by its own signature (`sap:docs/spec/04-mandated-facets.md:126`) | `Lookup` re-runs the rule per id (`sap:protocol/lighthouse/lighthouse.go:348`) | via `TestPublishLookupFrontdoor` | implemented+tested |
| E8 | `image` by digest (`sap:docs/spec/04-mandated-facets.md:146`) | regexp (`sap:protocol/provisioner/provisioner.go:162`) | `sap:protocol/provisioner/provisioner_test.go:240` | implemented+tested |
| E9 | `params` opaque, injected unread (`sap:docs/spec/04-mandated-facets.md:148`) | `json.RawMessage` (`sap:protocol/spawn/spawn.go:333`) passed to `Start` (`sap:protocol/provisioner/provisioner.go:339`) | — | implemented |
| E10 | `until > now`; `#extend` may shorten (`sap:docs/spec/04-mandated-facets.md:150`) | `sap:protocol/provisioner/provisioner.go:325`, 379 | `sap:protocol/provisioner/provisioner_test.go:242` | implemented+tested |
| E11 | owner-only `#extend`/`#kill`; unknown and not-running refused (`sap:docs/spec/04-mandated-facets.md:151`) | `owned` (`sap:protocol/provisioner/provisioner.go:356`) | `sap:protocol/provisioner/provisioner_test.go:249` | implemented+tested |
| E12 | leases are passive: V kills at deadline (`sap:docs/spec/04-mandated-facets.md:154`) | `sweepLocked`, run inside handlers and by an external `Sweep` call only (`sap:protocol/provisioner/provisioner.go:295`) | `TestSweep` (`sap:protocol/provisioner/provisioner_test.go:460`) | implemented, lazily (see Surprises) |
| E13 | intro acceptance (`sap:docs/spec/04-mandated-facets.md:165`) | `CheckIntro` (`sap:protocol/spawn/spawn.go:240`), birth consent (`sap:protocol/spawn/spawn.go:305`), relay link (`sap:protocol/spawn/spawn.go:264`) | `TestCheckIntroAndKit`, `TestCheckIntroRelayLink` (`sap:protocol/spawn/spawn_test.go:1115`) | implemented+tested |
| E14 | `#spawn` `until` = birth consent `exp` (`sap:docs/spec/04-mandated-facets.md:175`) | `sap:protocol/spawn/spawn.go:812` | `TestBirthWindow` (`sap:protocol/spawn/spawn_test.go:440`) | implemented+tested |
| E15 | nonce binds the first key; same key gets the same kit (`sap:docs/spec/04-mandated-facets.md:188`) | `birth` (`sap:protocol/spawn/spawn.go:933`) | `sap:protocol/spawn/spawn_test.go:372`, 389, 394 | implemented+tested |
| E16 | kit acceptance incl. the mandated `#renew` chain (`sap:docs/spec/04-mandated-facets.md:199`) | `CheckKit` (`sap:protocol/spawn/spawn.go:433`) | `sap:protocol/spawn/spawn_test.go:627`, 648 | implemented+tested |
| E17 | the lease rides the beat (`sap:docs/spec/04-mandated-facets.md:208`) | `renew` decorator → `extendFor` (`sap:protocol/spawn/spawn.go:1015`) | `TestLeaseFollowsRenewal` (`sap:protocol/spawn/spawn_test.go:664`) | implemented+tested |

## Divergences

Probe P-numbers refer to the cases in
`/tmp/swarm/x-spec-vs-code.work/probe/probe_test.go`. In every case below,
the probe builds a correctly signed envelope with `envelope.Sign`, re-renders
its wire with one edit, and feeds the result to `envelope.Decode` and
`envelope.VerifySig`. Those are the two checks `serve` runs before it
replies (`sap:protocol/actor/actor.go:501`). "authenticated" means the
receiver would go on to step 3 and later send a signed reply. The
conforming verdict for every row is step 1: close, no reply.

### Expected under ADR-0014 (listed D-rows)

| Input (edit to a valid wire) | Reference | Spec rule | Row |
|---|---|---|---|
| `"FROM"` instead of `"from"` (P8) | authenticated | keys match byte for byte (`sap:docs/spec/00-conventions.md:31`) | D1 (`sap:docs/spec/README.md:51`) |
| `"seq":99,"seq":1` (P12) | authenticated, seq 1 | duplicate keys reject | D2 (`sap:docs/spec/README.md:52`) |
| `"payload":null`, `"proof":null` (P6, P7) | authenticated | null rejects | D4 (`sap:docs/spec/README.md:54`) |
| envelope `sig` in uppercase hex (P5b) | authenticated | hex lowercase (`sap:docs/spec/00-conventions.md:78`) | D5 (`sap:docs/spec/README.md:55`) |
| status `{"code":"ok","extra":1}`, `{"CODE":"ok"}`, `{"code":"ok","body":null}` (P17) | decoded as `ok` | strict status | D8 (`sap:docs/spec/README.md:58`), plus D1 and D4 |
| `pow:+8`, `pow:08` (P16b) | both parse as 8 | no sign or leading zeros | D9 (`sap:docs/spec/README.md:59`) |
| unknown keys in any 04 payload | ignored (`sap:protocol/actor/renew.go:137`, `sap:protocol/spawn/spawn.go:922`) | strict facet payloads | D10 (`sap:docs/spec/README.md:60`) |

Checks that hold: `"seq":1.0` and `"seq":1e0` close (P9, P10), and
trailing data closes (P11; `sap:protocol/envelope/envelope.go:370`).

### Unexplained (not in D1–D11)

These are all decoder leniencies the text excludes. None is listed in
`sap:docs/spec/README.md:49`.

| # | Input | Reference | Spec rule broken | Nearest D-row |
|---|---|---|---|---|
| U1 | envelope with the `proof`, `loc` or `payload` key deleted (P1–P3) | authenticated. The canonical form re-renders `[]`/`null`/`""`, so the original signature still verifies | every key but `postage` always present (`sap:docs/spec/03-envelope.md:25`) | D3, but D3 is worded for certificates only |
| U2 | `"postage":""` added (P4) | authenticated; `omitempty` drops it from the canonical form | present only when non-empty (`sap:docs/spec/03-envelope.md:22`) | none |
| U3 | envelope `sig`, reply `sig` or reply `re` prefixed `0x` (P5, P15a); reply `re` in uppercase (P15b) | authenticated / `VerifyReply` accepts. `decodeHex` strips `0x` (`sap:protocol/envelope/envelope.go:357`) | `0x` only where a field says so, and 01 says so only for the certificate `sig` (`sap:docs/spec/00-conventions.md:79`) | D5 names `sig` only |
| U4 | postage token in uppercase hex (P16) | `Check` passes (`sap:protocol/postage/postage.go:160`) | token is lowercase hex (`sap:docs/spec/03-envelope.md:166`) | D5 names `sig` only |
| U5 | `seq` = 2^53 = `9007199254740992`, correctly signed (P14) | authenticated, then step 4 replies `rejected` | 00 says a decoder MUST reject an integer outside ±(2^53−1) (`sap:docs/spec/00-conventions.md:47`), so step 1 should close with no reply | D6, but D6 is worded for `iat`/`exp` only |
| U6 | a reference sender restarts with `SeqBase` nil | sends seq 1 again; the receiver answers `replay` (`sap:protocol/actor/actor_test.go:666`) | a sender never reuses a `seq` (`sap:docs/spec/03-envelope.md:53`) | none. The default violates the MUST; the SHOULD at line 55 is opt-in |
| U7 | payload base64 with an embedded `\n` (P13a) or non-zero pad bits, `QUJ=` for `AB` (P13b) | authenticated. Go's `encoding/json` decodes `[]byte` with `base64.StdEncoding`, which skips CR/LF and does not check pad bits | base64 is RFC 4648 §4 (`sap:docs/spec/00-conventions.md:81`) | none |
| U8 | `#publish` with a zero-byte payload (`sap:protocol/lighthouse/lighthouse.go:214`) | treated as `{}` | every payload is a JSON object (`sap:docs/spec/04-mandated-facets.md:13`) | D10 covers unknown keys, not a non-JSON payload |

What these cost. U1, U2, U3 and U7 are **wire malleability**: a relay or
middlebox can change an authenticated envelope's bytes without breaking
its signature. The envelope hash and the postage preimage are rebuilt
from decoded values (B6, C19), so the reply binding survives. A
spec-strict peer would close the stream where the reference replies.
That is the parser differential ADR-0014's drivers name
(`sap:docs/technical/adrs/0014-the-written-spec-is-stricter-than-the-reference.md:30`).
U5 costs one signed reply to an out-of-range sender. The reply is
`rejected`, and the mark does not move (`sap:protocol/envelope/envelope_test.go:604`).
U6 is the one sender-side gap. Only ADR-0006's µs seeding avoids it,
and that seeding is opt-in.

## Surprises

- **Most of 03 and 04 carries no RFC 2119 keyword.** 13 keywords in
  roughly 400 lines. Most of the receiver and facet rules are written as
  "iff" or "in order". A checker that greps for MUST would miss them.
- **The two "empty" bodies are encoded differently.** `#kill` returns
  `{}` (`sap:protocol/provisioner/provisioner.go:426`). `#publish`
  returns nil, so its status carries no `body` key at all
  (`sap:protocol/lighthouse/lighthouse.go:238`). The spec calls both
  "empty" and also says every `ok` body is a JSON object.
- **Spec 03 says "never nanoseconds" twice and means it.** ADR-0006
  exists because of a ns-seeded live lockout. Even so, the reference's
  default sender (`SeqBase` nil) restarts at 1. Every restart is then a
  replay until the receiver's mark is lost (U6). The talos node agent
  seeds µs (`sap:docs/technical/adrs/0006-seq-is-an-i-json-integer.md:81`).
- **Step 4's upper bound can only be reached by a lenient decoder.**
  Under 00 a strict decoder already closed the stream at step 1. The only
  step-4 vector is `seq 0` (`sap:protocol/testdata/vectors/envelopes.json:323`),
  and no vector carries `seq` > 2^53−1.
- **The early-postage MAY over-promises.** It is described as "the
  answer step 8 would reach". `refusesUnstamped` also counts expired
  consents and ones that do not target R (`sap:protocol/actor/actor.go:593`),
  so it can say `postage` where the full path would say `unauthorized`.
  The spec's own condition ("every consent of R for the verb and facet")
  permits this. The parenthetical gloss does not quite match it.
- **"Leases are passive: V kills a lease whose deadline passes."** In
  the reference, V kills it only the next time a handler runs or someone
  calls `Sweep`. "Nothing here starts a goroutine"
  (`sap:protocol/provisioner/provisioner.go:23`). On docker without an
  external beat, a deadline is not enforced in real time.
- **`#renew`'s "every reply carries loc"** holds only while the grantor
  has a live record of its own. An expired one is withheld deliberately
  (`sap:protocol/actor/location.go:135`).

## Open questions

- Is the decode-side absence of `proof`/`loc`/`payload` (U1) meant to
  fall under D3? Settle it by widening D3's row to "every record" or
  adding a D12. A `reject` vector would then pin it.
- Should `0x` on the envelope and reply hex fields (U3) be allowed, as
  it is on the certificate `sig`, or rejected? Settle it with one
  sentence in 03 § Envelope/Reply, then a vector.
- Is "empty" in 04 `{}` or "no `body` key"? Settle it in 04 § Common
  rules. The `#publish` or `#kill` code would then follow it.
- Should the U6 MUST be rewritten so it states what a stateless sender can
  actually guarantee ("never reuses a `seq` the receiver may still
  remember")? Or should `SeqBase` default to a µs clock? Changing the
  default is a protocol-module release (ADR-0014 consequences).
- I did not check whether a strict second decoder would refuse any of
  the current vectors. ADR-0014 notes that `certs.json` was cross-checked (`sap:docs/technical/adrs/0014-the-written-spec-is-stricter-than-the-reference.md:95`)
  in Python. For `envelopes.json` I found no such statement.

## How this was verified

- Read in full: `sap:docs/spec/00-conventions.md`, 03, 04, the spec
  README's deviation table, ADR-0006 and ADR-0014,
  `sap:protocol/envelope/envelope.go`, `seq.go`,
  `sap:protocol/actor/actor.go`, `renew.go`, `frontdoor.go`, `location.go`,
  `sap:protocol/postage/postage.go`, `sap:protocol/lighthouse/lighthouse.go`,
  and `sap:protocol/conformance/envelopes_test.go`. Read in part:
  `provisioner.go`, `spawn.go`, `cert/authorize.go`, and the test files
  cited in the tables.
- Ran `go test -count=1 ./envelope/ ./actor/ ./conformance/ ./postage/ ./lighthouse/ ./provisioner/ ./spawn/`
  in `~/git/sap/protocol`: all seven `ok`.
- Ran the probes: a throwaway module in `/tmp/swarm/x-spec-vs-code.work/probe`
  with `replace github.com/marnyg/sap/protocol => ~/git/sap/protocol`,
  `GOFLAGS=-mod=mod GOPROXY=off go test -v`. Salient output:
  P1–P4, P5, P5b, P6–P8, P12, P13a/b, P14 → `authenticated`; P9, P10,
  P11 → closed; P14 `VerifyAuthenticated: seq outside [1, 2^53-1]`;
  P15a/b `VerifyReply err=<nil>`; P16 uppercase token `check=<nil>`;
  P17 three lenient statuses decode as `ok`.
- `rg` for non-test branches on refusal reasons (A9): none in sap or
  `config-server/`.
- Only read, not run: concurrency claims (serial loop, per-edge lock)
  and anything that needs the iroh build tag.
