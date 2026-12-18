# What each verification step in sap's `protocol/cert` defends — by mutation probing

> Method: delete or negate one check at a time in the cert verifier, rerun the suites, record who notices. Scope: `sap:protocol/cert/{authorize,sign,rotation}.go` against the `cert`, `conformance` and `clock` test packages (survivors also against all of `protocol/...`). Read against talos-config 527eeff and sap 9f064ec.

## Method

Each mutant is one exact-string replacement in a private copy of sap's
`protocol/` module (rsync of the `/tmp/swarm/sap-x-mutate` worktree,
which itself was never edited). The runner applied the mutant, ran
`go test -count=1 ./cert/ ./conformance/ ./clock/` (about 20 s), parsed
`--- FAIL:` lines, and threw the copy away. 78 mutants, four in
parallel. Every surviving mutant was then rerun against `./...` (all
of `protocol/`, including `actor`, `envelope`, `lighthouse`), and a
scratch witness test was written for it: a test that passes on sap
9f064ec and fails on that mutant only. A survivor with a witness is a
real behaviour change the suites miss; a survivor with no possible
witness is an equivalent mutant, argued from the code.

Mutation operators used: drop a conjunct of a guard; replace a `sigOK`
(signature + expiry + taint) by a bare `verify` (signature only); drop
a `case` that returns an error; replace an intersection with the
child's value; make a fixed-point flag (`pinned`, `Dead`) inert.

What it can show:

- which checks the suites pin, and how many tests pin each one
  (a check killed by one test is one refactor away from unpinned);
- which checks carry no test at all;
- where a check is redundant with another (equivalent mutants);
- whether the diagnostics (which error) are pinned, not just the verdict.

What it cannot show:

- whether a check is *right* — a mutant that every test kills only
  proves the tests agree with the code;
- missing checks (there is nothing to delete);
- interactions: one mutant at a time, so two checks that cover for
  each other (e.g. `chainUnder`'s verb test and `Attenuate`'s) look
  partly redundant, never both-missing;
- the iroh-tagged paths and consumers in talos-config, which were not run.

The operators chosen are mine; 78 mutants is a sample of the guards in
the three files, not every boolean. Mutant line numbers below are the
line of the original text, at sap 9f064ec.

## The checks, by layer

The verifier has four layers; the table groups mutants by them.

| Layer | Functions | Mutants |
|---|---|---|
| signature primitive | `Verify` (`sap:protocol/cert/sign.go:81`), `sigOK` (`sap:protocol/cert/authorize.go:211`) | M01, M02, M66 |
| resolution (ADR-0018, pins ADR-0011) | `resolve` (`sap:protocol/cert/authorize.go:278`), `Pin.Admits` (`sap:protocol/cert/rotation.go:399`) | M03–M10 |
| connection check | `Authorize` (`sap:protocol/cert/authorize.go:734`), `consentsFor`, `memberSovereigns`, `answersFor`, `grantAdmits`, `groupSatisfied` | M11–M17, M45–M54 |
| chain verifier (ADR-0001) | `VerifyChain` (`sap:protocol/cert/authorize.go:549`), `verifyChain`, `chainUnder`, `speaksFor`, `Attenuate` (`sap:protocol/cert/authorize.go:853`) | M24–M44, M55–M65 |
| mark provenance (ADR-0019) | `rootCerts` (`sap:protocol/cert/authorize.go:437`), `rootedPrincipals`, `rootedHotKeys` | M18–M23 |
| rotation (ADR-0010) | `verifyRotation` (`sap:protocol/cert/rotation.go:207`), `Pin.Hold`, `Pin.View` | M67–M78 |

## Results at a glance

- 78 mutants; 66 killed by the existing suites, 12 survive.
- Of the 12 survivors, 9 are real behaviour changes (each has a
  witness test that kills it), 3 are equivalent.
- Every mutant in `chainUnder`, `speaksFor`'s verb/signature terms,
  rule 3, and `verifyRotation` is killed.
- The survivors cluster in three places: the member-issuer consent
  filter (`consentsFor`), the mark-provenance path (`rootCerts`), and
  `Attenuate` used as a public function (outside `chainUnder`).

## Mutation table

"Failing" is the number of failing tests and subtests, the packages
they sit in, and up to three top-level test names. "Defends" is what
the original check buys, in one sentence.

| # | Original line | Change | Failing | Defends |
|---|---|---|---|---|
| M01 | `sap:protocol/cert/authorize.go:212` | drop `effExp > now` | 33 in cert/conformance: `TestChainFaultPairSweep`, `TestGenChainReachesAccept`, `TestVerifyChainAnswersFor` +4 | a speak-as, consent or member that has expired stops vouching |
| M02 | `sap:protocol/cert/authorize.go:212` | drop `!c.Cav.Unknown` | 3 in cert: `TestAuthorizeLaws`, `TestGenNearReachesAccept`, `TestFaultPairSweep` | a cert carrying a caveat this verifier does not know vouches for nothing |
| M03 | `sap:protocol/cert/authorize.go:282` | drop `sa.Can != VerbSpeakAs` | 2 in cert: `TestGenNearReachesAccept`, `TestFaultPairSweep` | only a speak-as cert can map a hot key to a wallet |
| M04 | `sap:protocol/cert/authorize.go:282` | drop `sa.Aud != c.Iss` | 31 in cert: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +9 | a speak-as vouches only for the key it names |
| M05 | `sap:protocol/cert/authorize.go:285` | speak-as `sigOK` → `false ||` | 20 in cert/conformance: `TestChainFaultPairSweep`, `TestGenChainReachesAccept`, `TestGenNearReachesAccept` +3 | a forged or expired speak-as maps no hot key to a wallet |
| M06 | `sap:protocol/cert/authorize.go:286` | drop `cav.verbs ∋ c.Can` | 24 in cert/conformance/clock: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +7 | a hot key speaks for its wallet only in the verbs the wallet listed (ADR-0018 law 3) |
| M07 | `sap:protocol/cert/authorize.go:287` | drop `groups ⊆ cav.groups` | 4 in cert: `TestGenNearReachesAccept`, `TestFaultPairSweep`, `TestSpeakAsLaws` | a hot key may name only the groups its speak-as lists (decision w5s) |
| M08 | `sap:protocol/cert/authorize.go:291` | `EffExp: min(c.Exp, sa.Exp)` → `c.Exp` | 1 in cert: `TestPinResolveHop` | the vouching path is no longer than its shortest leg |
| M09 | `sap:protocol/cert/authorize.go:302` | `pinned = true` → `false` | 8 in cert/conformance: `TestPinLaws`, `TestPinTrivialSweep`, `TestPinRotatedAccepts` +2 | a pinned address is reachable only through its pin, so a rotated-away root dies (mutant p1) |
| M10 | `sap:protocol/cert/rotation.go:401` | `Admits`: drop `!v.Dead` | 7 in cert/conformance: `TestPinLaws`, `TestPinTrivialSweep`, `TestPinRotatedAccepts` +3 | an equivocated identity admits no key at all (mutant p3) |
| M11 | `sap:protocol/cert/authorize.go:346` | `consentsFor`: drop `c.Iss == r` | 2 in cert: `TestGenNearReachesAccept`, `TestFaultPairSweep` | only a consent the receiver signed makes a wallet a member issuer |
| M12 | `sap:protocol/cert/authorize.go:347` | `consentsFor`: drop `c.Cav.Delegable` | **none** (witness kills it) | a non-delegable consent does not let its audience issue member certs |
| M13 | `sap:protocol/cert/authorize.go:347` | `consentsFor`: `sigOK` → `verify` (no expiry) | 1 in cert: `TestFaultPairSweep` | an expired consent no longer names member issuers |
| M14 | `sap:protocol/cert/authorize.go:346` | `consentsFor`: drop `c.Can == VerbInvoke` | **none** (witness kills it) | a publish/relay consent does not make its audience a member issuer |
| M15 | `sap:protocol/cert/authorize.go:393` | `memberSovereigns`: drop `w.EffExp > in.Now` | **none** (equivalent) | (none observable: implied by the member and speak-as expiry checks) |
| M16 | `sap:protocol/cert/authorize.go:411` | `answersFor`: drop `s.Aud == r.ID` | 28 in cert: `TestChainFaultPairSweep`, `TestVerifyChainAnswersFor`, `TestFaultPairSweep` | the receiver answers for P only via a speak-as P→receiver, not P→anyone |
| M17 | `sap:protocol/cert/authorize.go:411` | `answersFor`: `sigOK` → `verify` | 28 in cert: `TestChainFaultPairSweep`, `TestVerifyChainAnswersFor`, `TestFaultPairSweep` | an expired held speak-as stops widening the receiver's target set |
| M18 | `sap:protocol/cert/authorize.go:362` | `rootedPrincipals`: drop `Delegable` | 2 in conformance: `TestChainVectors` | a non-delegable consent's audience cannot root further certs for the mark |
| M19 | `sap:protocol/cert/authorize.go:442` | rooting (a): drop `c.Iss == r` | **none** (witness kills it) | only receiver-signed certs in `Receiver.Consents` feed the mark |
| M20 | `sap:protocol/cert/authorize.go:462` | rooting (c): drop the rooted-principal test | 11 in cert/conformance/clock: `TestVerifiedExcludesStranger`, `TestVerifiedExcludesStrangerSpeakAs`, `TestChainVectors` +3 | a stranger's validly self-signed cert never feeds the mark (ADR-0019) |
| M21 | `sap:protocol/cert/authorize.go:462` | rooting (c): drop `VerbRotateRoot` | 1 in cert: `TestRotationRejectedInChains` | a rotate-root cert never feeds the mark |
| M22 | `sap:protocol/cert/authorize.go:449` | rooting (b): drop `a.verify(sa)` | **none** (witness kills it) | a forged speak-as claiming a rooted principal never feeds the mark |
| M23 | `sap:protocol/cert/authorize.go:466` | rooting: drop `c.Cav.Delegable` on chain extension | 3 in cert/conformance: `TestVerifyChainHappyPath`, `TestChainVectors` | a non-delegable link's audience is not a rooted principal |
| M24 | `sap:protocol/cert/authorize.go:588` | chain root: drop `c.Iss != r.ID` | 2 in cert: `TestGenChainReachesAccept`, `TestFaultPairSweep` | only receiver-signed consents root a chain (rule 1) |
| M25 | `sap:protocol/cert/authorize.go:588` | chain root: drop `c.Can != verb` | 20 in cert/conformance: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +2 | the chain's verb is the one the receiver expects, read off the root (ADR-0002) |
| M26 | `sap:protocol/cert/authorize.go:588` | chain root: drop `!a.verify(c)` | 4 in cert: `TestChainLaws`, `TestGenChainReachesAccept`, `TestFaultPairSweep` | a consent with a bad signature roots nothing |
| M27 | `sap:protocol/cert/authorize.go:588` | chain root: drop `IsTargetAny` | 29 in cert/conformance: `TestChainFaultPairSweep`, `TestGenChainReachesAccept`, `TestVerifyChainWildcardTarget` +1 | a wildcard-target consent roots nothing (ADR-0004) |
| M28 | `sap:protocol/cert/authorize.go:581` | drop the `VerbRotateRoot` guard in `verifyChain` | 2 in cert/conformance: `TestRotationRejectedInChains`, `TestChainVectors` | rotate-root is never a chain verb |
| M29 | `sap:protocol/cert/authorize.go:633` | drop `l.Can != verb` in the fold | 2 in cert/conformance: `TestVerifyChainPublish`, `TestChainVectors` | the chain-specific `ErrChainVerb` diagnostic (Attenuate still rejects) |
| M30 | `sap:protocol/cert/authorize.go:635` | drop link `!a.verify(l)` | 32 in cert/conformance: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +3 | every presented link must carry a valid signature |
| M31 | `sap:protocol/cert/authorize.go:637` | drop `linksTo` (rule 2) | 44 in cert/conformance: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +11 | each link's signer resolves to the previous link's audience |
| M32 | `sap:protocol/cert/authorize.go:628` | disable the consent-prefix skip | 3 in cert/conformance: `TestVerifyChainOwnConsentPresented`, `TestChainVectors`, `TestEnvelopeVectors` | a caller may present the receiver's own consent as the first link |
| M33 | `sap:protocol/cert/authorize.go:647` | drop `answersFor` on eff (rule 4) | 35 in cert/conformance: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +5 | the effective target names the receiver or a principal it answers for |
| M34 | `sap:protocol/cert/authorize.go:649` | drop the facet check | 32 in cert/conformance: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +3 | the effective facet covers the requested facet |
| M35 | `sap:protocol/cert/authorize.go:651` | drop the `PostageConflict` case | 2 in cert/conformance: `TestVerifyChainStarPostage`, `TestChainVectors` | the sharper `ErrPostageConflict` diagnostic (taint still rejects) |
| M36 | `sap:protocol/cert/authorize.go:653` | drop the `Unknown` case | 32 in cert: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +3 | a tainted effective cert rejects |
| M37 | `sap:protocol/cert/authorize.go:655` | drop `eff.Exp <= now` | 33 in cert/conformance: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +4 | the chain's minimum expiry is in the future |
| M38 | `sap:protocol/cert/authorize.go:666` | `bound = Postage != ""` → `true` | 32 in cert/conformance: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +3 | an `aud: "*"` chain binds only with postage (frontdoor) |
| M39 | `sap:protocol/cert/authorize.go:668` | drop the `speaksFor` branch of rule 3 | 6 in cert/conformance: `TestGenChainReachesAccept`, `TestVerifyChainHappyPath`, `TestVerifyChainConsentOnly` +3 | a hot key presents a chain addressed to its wallet |
| M40 | `sap:protocol/cert/authorize.go:662` | group aud falls through to key binding | 8 in cert/conformance: `TestGenChainReachesAccept`, `TestVerifyChainGroupSentinel`, `TestGenNearReachesAccept` +5 | `group:` audiences return the ErrGroupAud sentinel for the talos layer |
| M41 | `sap:protocol/cert/authorize.go:708` | `speaksFor`: drop `cav.verbs ∋ verb` | 23 in cert: `TestChainFaultPairSweep`, `TestGenChainReachesAccept`, `TestVerifyChainHappyPath` +1 | aud-side speak-as covers the chain's verb |
| M42 | `sap:protocol/cert/authorize.go:708` | `speaksFor`: drop `sigOK` | 29 in cert: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` | aud-side speak-as must be signed and live |
| M43 | `sap:protocol/cert/authorize.go:707` | `speaksFor`: drop `sp.Can == VerbSpeakAs` | **none** (witness kills it) | only a speak-as cert binds an audience to a signer |
| M44 | `sap:protocol/cert/authorize.go:562` | drop the postage-free preference | 2 in cert/conformance: `TestVerifyChainPrefersPostageFreeVerdict`, `TestChainVectors` | the verdict does not depend on the order consents are held in |
| M45 | `sap:protocol/cert/authorize.go:742` | unknown ALPN → facet `""`, no reject | **none** (witness kills it) | an ALPN class missing from the accept table rejects |
| M46 | `sap:protocol/cert/authorize.go:750` | drop `m.Can != VerbMember` | 3 in cert: `TestAuthorizeLaws`, `TestGenNearReachesAccept`, `TestFaultPairSweep` | the identity cert is a member cert |
| M47 | `sap:protocol/cert/authorize.go:750` | drop `m.Aud != in.Peer` | 2 in cert: `TestAuthorizeLaws`, `TestFaultPairSweep` | the member cert names the QUIC peer key |
| M48 | `sap:protocol/cert/authorize.go:750` | member `sigOK` → `verify` | 2 in cert: `TestAuthorizeLaws`, `TestFaultPairSweep` | the member cert is live and untainted |
| M49 | `sap:protocol/cert/authorize.go:758` | drop step (2b) | 11 in cert/clock: `TestAuthorizeLaws`, `TestGenNearReachesAccept`, `TestFaultPairSweep` +5 | the member's name and groups are not stranger-chosen (3cx) |
| M50 | `sap:protocol/cert/authorize.go:763` | drop the blocklist | 2 in cert: `TestAuthorizeLaws`, `TestFaultPairSweep` | a blocked peer key is refused |
| M51 | `sap:protocol/cert/authorize.go:805` | group verdicts always satisfied | 6 in cert: `TestAuthorizeLaws`, `TestGenNearReachesAccept`, `TestFaultPairSweep` +2 | a `group:g` grant needs a member in g |
| M52 | `sap:protocol/cert/authorize.go:818` | `groupSatisfied`: drop `member.groups ∋ grp` | 2 in cert: `TestGenNearReachesAccept`, `TestFaultPairSweep` | the member must actually be in the addressed group |
| M53 | `sap:protocol/cert/authorize.go:822` | `groupSatisfied`: drop `mw.ID == w` | 5 in cert: `TestGenNearReachesAccept`, `TestFaultPairSweep`, `TestSpeakAsLaws` +1 | the same sovereign roots the grant and vouches for the member (mutant m14) |
| M54 | `sap:protocol/cert/authorize.go:822` | `groupSatisfied`: drop `mw.EffExp > in.Now` | **none** (equivalent) | (none observable: implied by step 2 and resolve) |
| M55 | `sap:protocol/cert/authorize.go:857` | `Attenuate`: drop the delegable guard | 31 in cert/conformance: `TestChainFaultPairSweep`, `TestGenChainReachesAccept`, `TestVerifyChainHappyPath` +3 | `delegable:false` admits no following link |
| M56 | `sap:protocol/cert/authorize.go:860` | `Attenuate`: drop `child.Can != parent.Can` | **none** (witness kills it) | Attenuate as a public function refuses a verb change |
| M57 | `sap:protocol/cert/authorize.go:864` | `Target` = child's | 33 in cert/conformance: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +3 | the target narrows down the chain |
| M58 | `sap:protocol/cert/authorize.go:865` | `Facet` = child's | 29 in cert: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` | the facet narrows down the chain |
| M59 | `sap:protocol/cert/authorize.go:876` | `Exp` = child's | 31 in cert: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +1 | the effective expiry is the chain minimum |
| M60 | `sap:protocol/cert/authorize.go:871` | postage not carried from parent | 30 in cert: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` +1 | postage is monotone: once set, it stays |
| M61 | `sap:protocol/cert/authorize.go:874` | `Unknown` = child's only | 29 in cert: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` | taint is OR over the chain |
| M62 | `sap:protocol/cert/authorize.go:866` | `Groups` = child's | **none** (witness kills it) | groups narrow down a fold; `#renew` relies on it |
| M63 | `sap:protocol/cert/authorize.go:867` | `Verbs` = child's | **none** (witness kills it) | verbs narrow down a fold; `#renew` relies on it |
| M64 | `sap:protocol/cert/authorize.go:868` | `Endpoints` = child's | 29 in cert: `TestChainLaws`, `TestChainFaultPairSweep`, `TestGenChainReachesAccept` | endpoints narrow down the chain |
| M65 | `sap:protocol/cert/authorize.go:854` | `Attenuate`: drop the rotate-root guard | 1 in cert: `TestRotationRejectedInChains` | a rotate-root never folds as a link |
| M66 | `sap:protocol/cert/sign.go:86` | `Verify` always returns nil | 8 in cert/conformance: `TestGenChainReachesAccept`, `TestVerifyChainAnswersFor`, `TestEdRoundTrip` +4 | a signature must verify under `iss` |
| M67 | `sap:protocol/cert/rotation.go:252` | `len(signed)` → `len(certs)` | 2 in cert: `TestRotationAssembleRejects` | k counts distinct guardians, not certs |
| M68 | `sap:protocol/cert/rotation.go:244` | drop `guardians[c.Iss]` | 4 in cert/conformance: `TestRotationAssembleRejects`, `TestRotationVectors` | only a guardian of prev may sign a rotation |
| M69 | `sap:protocol/cert/rotation.go:241` | drop the shared-body check | 4 in cert/conformance: `TestRotationAssembleRejects`, `TestRotationVectors` | all k guardians sign the same transition |
| M70 | `sap:protocol/cert/rotation.go:247` | drop guardian `Verify` | 1 in cert: `TestRotationAssembleRejects` | each guardian signature is real |
| M71 | `sap:protocol/cert/rotation.go:224` | drop `cav.prev == H(prev)` | 2 in cert: `TestRotationAssembleRejects` | the rotation names the policy it leaves |
| M72 | `sap:protocol/cert/rotation.go:218` | drop `aud == address` | 1 in cert: `TestRotationAssembleRejects` | the rotation is for this identity |
| M73 | `sap:protocol/cert/rotation.go:339` | `Hold`: drop the Next check | 1 in cert: `TestPinHoldRejectsUnverified` | the caller's `Rotation.Next` matches what the guardians signed |
| M74 | `sap:protocol/cert/rotation.go:200` | `AssembleRotation`: drop exp | 4 in cert/conformance: `TestRotationAssembleRejects`, `TestRotationExpiredStillProves`, `TestRotationVectors` | k signatures were gathered inside exp (assembly bound) |
| M75 | `sap:protocol/cert/rotation.go:380` | `View`: no equivocation case | 8 in cert/conformance: `TestPinLaws`, `TestPinTrivialSweep`, `TestRotationVectors` | two rooted next-policies at one epoch kill the identity |
| M76 | `sap:protocol/cert/rotation.go:374` | `View`: drop `prev == cur` | 3 in cert/conformance: `TestEquivocationUnrootedDoesNotKill`, `TestPinViewLaws`, `TestRotationVectors` | an unrooted rotation neither advances nor kills |
| M77 | `sap:protocol/cert/rotation.go:332` | `Hold`: drop the address check | 1 in cert: `TestPinHoldRejectsUnverified` | a rotation for another identity is refused |
| M78 | `sap:protocol/cert/rotation.go:380` | `len(nexts) > 1` → `len(cands) > 1` | **none** (equivalent) | (none observable: `Hold` dedups by (epoch, prev, next)) |

## Survivors

Twelve mutants fail no test in `cert`, `conformance` or `clock`, and
none fails any test in `./...` of `protocol/` either. Each was then
re-checked with a scratch witness (kept in
`/tmp/swarm/x-mutate.work/`, never committed to sap). Each witness
passes on sap 9f064ec and fails on its own mutant.

| # | Verdict | Witness, or why none can exist |
|---|---|---|
| M22 | **real** — headline | forged speak-as reaches `Result.Verified` |
| M12 | real | non-delegable consent admits a self-issued member |
| M14 | real | publish-only consent names a member issuer |
| M62 | real | `#renew` would widen `groups` |
| M63 | real | `#renew` would widen `verbs` |
| M43 | real | an `invoke` cert carrying `cav.verbs` binds an audience |
| M19 | real (receiver-held input only) | a ROGUE-signed cert in `Receiver.Consents` feeds the mark |
| M45 | real (only for an empty-string facet) | unknown ALPN admitted when certs carry facet `""` |
| M56 | real (public `Attenuate` only) | `Attenuate(invoke, publish)` no longer errors |
| M15 | equivalent | implied by step 2 and `resolve`'s `sigOK` |
| M54 | equivalent | same argument as M15 |
| M78 | equivalent | `Hold` dedups by `(epoch, prev, next)` |

### M22 — a forged speak-as would feed the mark, and nothing notices

`rootCerts` roots a presented speak-as when its signature verifies and
its `iss` is a rooted principal (`sap:protocol/cert/authorize.go:449`).
Delete `a.verify(sa)` and a speak-as with a garbage signature that
*claims* `iss = OWNER1` (a consented wallet) is rooted, so its `iat`
reaches `Result.Verified` and from there the caller's `clock.Mark`.
No key is needed to build one. That is the denial-by-strangers attack
ADR-0019 excludes (`docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:119`)
and spec 02 forbids ("a presented speak-as whose signature verifies",
`sap:docs/spec/02-verification.md:186`).

Why no test notices:

- `TestVerifiedExcludesStrangerSpeakAs`
  (`sap:protocol/cert/authorize_mark_test.go:104`) uses a speak-as
  validly signed by an *unconsented* key; it exercises
  `principals[sa.Iss]`, not the signature.
- The clock laws model issuer classes as a `Kind` tag
  (`sap:verification/quint/clock.qnt:113`), and the Go port realises
  `Stranger` as "signature valid, NO consent chain"
  (`sap:protocol/clock/rooted_laws_test.go:25`). A forged signature
  under a consented name is not one of the classes.
- The authorize laws (`TestFaultPairSweep`) have `fSpeakAsAForged`, but
  they judge the verdict, and `resolve` still refuses the forged
  speak-as for authorization (`sap:protocol/cert/authorize.go:285`,
  where M05 dies). Only the mark path is unguarded by tests.

The same hole exists one function over: `rootedHotKeys`
(`sap:protocol/cert/authorize.go:377`) also checks `a.verify(sa)`. I did
not mutate it; I infer from the shape of the tests that it is equally
unpinned (see Open questions).

### M12, M14 — the law for step (2b) is weaker than the code and the spec

`consentsFor` (`sap:protocol/cert/authorize.go:346`) requires a consent
to be receiver-signed, `invoke`, delegable and live before its
audience counts as a member issuer. Spec 02's membership profile says
the same: "a live, delegable `invoke` consent from the receiver"
(`sap:docs/spec/02-verification.md:264`). The Quint model's
`consentsFor` agrees (`sap:verification/quint/authorize.qnt:364`).

But the law the suites check, `invMemberIssuerConsented`, quantifies
over `liveConsentTo(w)` — receiver-signed, aud `w`, signature and
expiry — with no `can` and no `delegable`
(`sap:verification/quint/authorize.qnt:1383`, Go port
`sap:protocol/cert/authorize_laws_test.go:864`). The only delegability
law is `invConsentMustDelegate`, "*all* consents non-delegable ⇒
reject" (`sap:protocol/cert/authorize_laws_test.go:735`). So:

- M12: with a non-delegable consent R→OWNER1, OWNER1 can present the
  consent itself as its grant (the consent-prefix skip at
  `sap:protocol/cert/authorize.go:628` makes the chain empty, so
  `Attenuate`'s delegable guard never runs) and a self-issued member.
  The original rejects at step (2b); the mutant accepts.
- M14: with a delegable `publish` consent R→OWNER1 and an `invoke`
  consent R→OWNER2, a member signed by OWNER1 plus a grant from OWNER2
  is rejected by the original, accepted by the mutant. The member's
  name and groups are then chosen by a wallet R consented only to
  publish.

The fault catalogue contains both ingredients for M12
(`fConsentNotDelegable` at `sap:protocol/cert/authorize_laws_test.go:137`
and `fGrantIssuerOwner2`); the sweep generates the scenario, but no law
says it must reject. This is a law gap, not a generator gap.

### M62, M63 — `Attenuate` narrows groups and verbs, and only `#renew` cares

`chainUnder` never reads `eff.Cav.Groups` or `eff.Cav.Verbs`, so for
chain verification these intersections
(`sap:protocol/cert/authorize.go:866`, `:867` in the table) are dead
weight. Their consumer is `#renew`'s `narrower`
(`sap:protocol/actor/renew.go:292`), which defines "same or narrower"
as `Attenuate(old, want) == want` (`sap:protocol/actor/renew.go:302`),
as spec 04 requires (`sap:docs/spec/04-mandated-facets.md:65`). Under
M62 a renew request asking for `groups: [admins, media]` on a cert
holding `[admins]` is judged narrower. The witness
`TestWitnessNarrowerRefusesWider` (actor package) kills both; the
`actor` suite as shipped does not.

### M43 — any cert with `cav.verbs` could bind an audience

`speaksFor` checks `sp.Can == VerbSpeakAs`
(`sap:protocol/cert/authorize.go:707`). `DecodeCert` accepts `cav.verbs`
on any verb (`sap:protocol/cert/decode.go:127`), so an `invoke` cert
OWNER1→CALLER_HOT with `verbs: [invoke]` would, under the mutant, let
CALLER_HOT present chains addressed to OWNER1. The exported
`SpeaksFor` witness kills it. The chain fault sweeps vary speak-as
verbs and signatures, never the speak-as's own `can` on the aud side:
`fSpeakAsAWrongVerb` turns the issuer-side speak-as into an `invoke`
cert (`sap:protocol/cert/authorize_laws_test.go:379`) and kills M03,
but has no aud-side twin.

### M19, M45, M56 — real but narrow

- M19: rooting rule (a) roots `Receiver.Consents` only if R signed them
  (`sap:protocol/cert/authorize.go:442`; spec rule 1). The input is the
  receiver's own configuration, so a foreign cert there is a
  misconfiguration, not an attack.
- M45: without the ALPN guard (`sap:protocol/cert/authorize.go:742`),
  `facet` becomes `""`. `DecodeCert` does not reject an empty-string
  facet (`sap:protocol/cert/decode.go:123`), so certs carrying `""` would
  admit an unknown ALPN. `invUnknownAlpnRejects` exists
  (`sap:protocol/cert/authorize_laws_test.go:722`) but its scenarios'
  certs never carry `""`, so the facet check rejects first.
- M56: inside `chainUnder` the verb test at
  `sap:protocol/cert/authorize.go:633` runs first, so `Attenuate`'s
  own `ErrVerbMismatch` (`sap:protocol/cert/authorize.go:860`) is
  reached only by direct callers. `#renew` checks `want.Can !=
  old.Can` itself before calling `narrower`
  (`sap:protocol/actor/renew.go:172`), so I found no caller for which
  M56 changes a verdict; it guards the public contract only.

### The equivalent three

- M15 and M54: a sovereign's `EffExp` is `m.Exp` (direct) or
  `min(m.Exp, sa.Exp)` (`sap:protocol/cert/authorize.go:291`), and the
  pin hop copies the admitting key's value. `m.Exp > now` is already
  required by step 2 (`sap:protocol/cert/authorize.go:750`) and
  `sa.Exp > now` by `resolve`'s `sigOK`. Both callers run after step 2,
  so the `> in.Now` terms can never be the deciding one. They are
  kept for 1:1 fidelity with the model.
- M78: `Pin.Hold` inserts one rotation per `rotKey{epoch, prev, next}`
  (`sap:protocol/cert/rotation.go:343`), and `held` is unexported, so
  for a fixed `(epoch, prev)` every candidate has a distinct `next`:
  `len(cands) == len(nexts)`.

## Thinly pinned checks

Killed, but by one test (or one vector file). One edit to that test
and the check is as unpinned as the survivors.

| # | Check | Sole killer |
|---|---|---|
| M08 | speak-as path expiry is the min of both legs | `TestPinResolveHop` |
| M13 | member-issuer consent must be live | `TestFaultPairSweep` |
| M18 | non-delegable consent's audience roots nothing for the mark | `TestChainVectors` (conformance only) |
| M21 | rotate-root never feeds the mark | `TestRotationRejectedInChains` |
| M65 | `Attenuate` refuses rotate-root | `TestRotationRejectedInChains` |
| M70, M72 | guardian signature; rotation `aud` | `TestRotationAssembleRejects` |
| M73, M77 | `Hold`'s Next and address checks | `TestPinHoldRejectsUnverified` |

M08 is worth a note: its sole killer asserts the *value* of a resolved
sovereign's `EffExp` (`sap:protocol/cert/authorize_pin_test.go:564`).
For verdicts M08 is equivalent, by the same argument as M15/M54 below:
every caller compares `EffExp` with `now` after both the cert and the
speak-as were already required to be live, and `min(a, b) > now` iff
both are. The `min` matters only to a consumer that reads `EffExp`
itself; inside `cert` none does.

## What the kill pattern says

- `TestFaultPairSweep` (`sap:protocol/cert/authorize_laws_test.go:647`)
  and `TestChainFaultPairSweep`
  (`sap:protocol/cert/authorize_chain_laws_test.go:943`) carry most of
  the weight: one or both appear in 39 of the 66 kills. The exhaustive
  pair sweep is the backbone its comment says it is.
- The conformance vectors (`sap:protocol/conformance/chains_test.go:360`
  and siblings) take part in 31 kills and are the only killer of M18, so the
  JSON vectors under `testdata/vectors` pin behaviour that the Go laws
  do not.
- The `clock` package dies only on M06, M20 and M49: its end-to-end
  laws notice gross breakage of rooting or authorization but not the
  finer mark-provenance terms (M19, M22, M23 survive or die elsewhere).
- Diagnostics are pinned: M29 (`ErrChainVerb` vs `ErrVerbMismatch`) and
  M35 (`ErrPostageConflict` vs `ErrUnknownCaveat`) change only the error,
  not the verdict, and both die.
- Laws pin *verdicts*; `Result.Verified` is pinned only by the
  hand-written mark tests. Three of the nine real survivors (M19, M22
  and, by inference, the `rootedHotKeys` twin) live on that path.

## Surprises

- The headline survivor is on the provenance path, not the
  authorization path. Authorization is pinned by exhaustive sweeps;
  provenance by a handful of scenario tests that each test one shape of
  stranger.
- The model and the code agree on `consentsFor`
  (`sap:verification/quint/authorize.qnt:364`), but the model's own law
  for it is weaker than its definition. A Quint mutant of `consentsFor`
  dropping `delegable` would, I infer, survive `invAll` the same way.
- `Attenuate`'s groups/verbs intersections exist for a consumer in
  another package (`actor`), whose tests do not exercise them.
- Stale names: `clock.qnt` and `rooted_laws_test.go` both say rooting is
  computed by `authorize.go buildRooted`
  (`sap:verification/quint/clock.qnt:112`,
  `sap:protocol/clock/rooted_laws_test.go:18`); no such function
  exists at 9f064ec — it is `rootCerts`.
- `sigOK`'s comment says its `Unknown` term is unreachable from the
  wire (`sap:protocol/cert/authorize.go:206`); M02 still dies, because
  the generators build tainted certs in-process. The check is pinned
  even though production cannot reach it.

## Open questions

- Is `rootedHotKeys`' `a.verify(sa)` (`sap:protocol/cert/authorize.go:377`)
  pinned? Not mutated here. Settle: one more mutant, same runner.
- Should `invMemberIssuerConsented` use the model's `consentsFor` (can,
  delegable) instead of `liveConsentTo`? The spec says yes
  (`sap:docs/spec/02-verification.md:264`). Settle: tighten the law in
  `authorize.qnt` and the Go port, confirm M12/M14 die, confirm the
  model still passes.
- Is an empty-string facet meant to be legal on the wire? If not,
  `DecodeCert` should reject it and M45 becomes equivalent. Settle: a
  ruling in spec 01.
- Spec 02 rooting rule 3 roots a speak-as whose `iss` is the audience of
  *any* rooted certificate (`sap:docs/spec/02-verification.md:186`);
  `rootSpeakAs` checks only rooted principals. This method cannot say
  whether that difference is observable; a differential test against
  the spec rule could.
- Do the iroh-tagged suites or talos-config's consumers
  (`config-server/`) kill any survivor? Not run.

## How this was verified

- Baseline, unmutated: `cd /tmp/swarm/sap-x-mutate/protocol && go test
  -count=1 ./cert/ ./conformance/ ./clock/` → all `ok` (cert 18.5 s);
  `go test -count=1 ./...` → all 10 packages `ok`, 19.4 s wall.
- Runner: `/tmp/swarm/x-mutate.work/mutants.py` (78 exact-string
  mutants, each asserted to match exactly once; rsync copy per slot;
  results in `results.jsonl`, logs in `logs/`). Five mutants first
  failed to compile (an unused variable after the deletion: M20, M51,
  M68, M69, M76); they were rewritten as `false &&` guards and rerun,
  and all five were killed.
- Survivors rerun with `PKGS=./... TAG=-all python3 mutants.py M12 M14
  M15 M19 M22 M43 M45 M54 M56 M62 M63 M78` → all 12 still pass every
  package.
- Witnesses: `xmutate_witness_test.go` (cert) and
  `xmutate_actor_witness_test.go` (actor), via `witness.py`: all pass on
  the original; each fails exactly on its mutant (M12, M14, M19, M22,
  M43, M45, M56, M62, M63); none fails on M15, M54, M78.
- Read only, not executed: the Quint models (`authorize.qnt`,
  `clock.qnt`), spec 02 and 04, ADR-0019.
- `git -C /tmp/swarm/sap-x-mutate status --porcelain` is empty: the sap
  worktree was never edited.
