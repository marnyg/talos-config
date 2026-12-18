# Everything the 18 wave-1 artifacts cover, as a Socratic quiz deck graded 0–5
> Method: 57 questions in six levels, each answer hidden and backed by one artifact line and by the code line that makes it true. Scope: the 18 `docs/explorations/x-*.md` of wave 1. Read against talos-config c48e31d and sap 9f064ec.

## Method

The deck is a ladder. Level 0 asks for vocabulary, level 1 for a flow
recalled in order, level 2 for a reason, level 3 for a prediction, level 4
for a flaw in a text or in code, level 5 for a design call with its price.
Answer aloud before you open a `<details>` block. Count a level as held when
you get four of its questions right without opening them.

Every answer cites the artifact line it came from and at least one code (or
model) line. I re-read every code line cited here at sap 9f064ec and
talos-config c48e31d. Five verifier answers (Q2.1, Q3.1, Q3.8, Q3.9 and the
consent half of Q0.1) I also ran, in a scratch module that imports sap's
`protocol/` read-only (see "How this was verified"). Where the code
disagrees with an artifact, the answer says so: Q4.6 is one such case.

What this method can show: whether a reader can *use* the material. A
question at level 3 or above has a wrong answer that looks right, and each
such question names it. Prediction and flaw-finding expose gaps that a
summary hides.

What it cannot show: anything the 18 artifacts did not look at. It does not
add a picture of the system: a reader who fails level 1 needs
`docs/explorations/x-trace.md` or `docs/explorations/x-sequence.md`, not
more questions. It cannot grade a level-5 answer mechanically. Those answers
give one defensible call and its trade-off, not the only one.

Coverage: every wave-1 artifact is the source of at least two questions.

| Artifact | Questions |
|---|---|
| x-adr-history | Q1.6, Q2.5, Q2.7 |
| x-attacker | Q0.5, Q4.1, Q4.5, Q5.4 |
| x-byhand | Q0.3, Q1.1, Q3.8 |
| x-contrast | Q4.12, Q5.7 |
| x-failure | Q3.2, Q3.3, Q4.6, Q5.3 |
| x-feynman | Q0.1, Q2.1, Q2.8, Q4.9 |
| x-glossary-map | Q0.4, Q0.8, Q4.13 |
| x-hickey | Q2.4, Q4.7, Q5.8 |
| x-imports | Q0.9, Q2.6 |
| x-invariants | Q2.6, Q4.10, Q5.6 |
| x-lowy | Q1.5, Q5.2 |
| x-mutate | Q2.9, Q4.4 |
| x-quint | Q3.4, Q3.10, Q5.6 |
| x-runnable | Q1.8, Q3.1, Q3.9 |
| x-secret-life | Q1.2, Q3.7, Q4.8, Q4.11 |
| x-sequence | Q1.4, Q3.5, Q4.2, Q5.5 |
| x-spec-vs-code | Q0.6, Q1.7, Q2.3, Q3.6 |
| x-trace | Q0.7, Q1.3, Q4.3, Q5.1 |

## Level 0 — vocabulary

**Q0.1** What is a *consent*, and how does it differ from a *grant*?

<details><summary>Answer</summary>

A consent is a cert the receiver itself signed and holds; every chain it accepts starts at one. A grant is any later link, signed by someone holding a delegable link. The verifier only roots on `r.Consents` with `c.Iss == r.ID` (`sap:protocol/cert/authorize.go:587`). Spec 02 calls `R.consents` "the roots of every chain it accepts" (`sap:docs/spec/02-verification.md:22`). Artifact: `docs/explorations/x-feynman.md:50`.
</details>

**Q0.2** What is a *speak-as* cert, and which key is its audience in the hub?

<details><summary>Answer</summary>

A speak-as lets a hot key answer for a principal. The wallet signs one at unseal to the per-process `hubkey`, with `verbs` and `groups` caveats and `delegable: false` (`config-server/issuer/issuer.go:250`). At verification, `speaksFor` binds an audience only through a speak-as whose `iss` is the principal and whose `aud` is the signer (`sap:protocol/cert/authorize.go:705`). Artifact: `docs/explorations/x-hickey.md:26`.
</details>

**Q0.3** What is the low-water mark `lw`, and which certs feed it?

<details><summary>Answer</summary>

`lw` is the largest `iat` over certs *rooted* at the receiver. The effective clock is `max(local, lw)` (`sap:docs/spec/02-verification.md:159`). After every check, accepted or not, the receiver folds in rooted certs only (`sap:docs/spec/02-verification.md:165`). A consent is rooted at `sap:protocol/cert/authorize.go:442` and a link at `sap:protocol/cert/authorize.go:462`. The node agent restores a persisted mark at start (`config-server/nodeagent/agent.go:222`). Artifact: `docs/explorations/x-byhand.md:304`.
</details>

**Q0.4** What is a *facet*, and what is the talos facet set in code?

<details><summary>Answer</summary>

A facet is the named entry point a grant permits (one string in `cav.facet`). The talos set is a code table that has `apid`, `rdp`, `syncthing`, `ssh` and others, and no `jellyfin` or `relay` (`config-server/policy/policy.go:97`). sap's glossary tail lists `jellyfin` and `relay`, which is wrong twice (`sap:docs/desired-state/domain-model.md:289`). Artifact: `docs/explorations/x-glossary-map.md:68`.
</details>

**Q0.5** Name the wallet, the master and the hubkey. Which one lives only in process memory and changes every process?

<details><summary>Answer</summary>

The wallet (K1) is the sovereign root. The master (K3) is derived from the wallet's EIP-191 signature over `MasterMessage` and roots secrets, KMS and boot tokens. The hubkey (K4) is random per process and has no authority until the wallet's speak-as names it (`config-server/hubseal.go:18`). The hubkey changes per process. The master is in memory too, but its value is the same every time, since the signature is deterministic. Artifact: `docs/explorations/x-attacker.md:35`.
</details>

**Q0.6** What is *postage*, and what is the "early postage" shortcut?

<details><summary>Answer</summary>

Postage is a proof-of-work stamp an envelope must carry when the receiver's consent demands one. The shortcut runs before the mailbox, in `serve`: if `refusesUnstamped` says every candidate consent requires postage and none is attached, the receiver replies `postage` at once (`sap:protocol/actor/actor.go:516`). The full check is step 8 (`sap:protocol/actor/actor.go:662`). Artifact: `docs/explorations/x-spec-vs-code.md:63`.
</details>

**Q0.7** What is `X-Mesh-Token`, and is it a protocol cert?

<details><summary>Answer</summary>

It is the gateway's per-request identity token: two base64url segments plus an Ed25519 signature. The code calls it "a presentation-layer artifact, not a protocol cert class: no verb, no chain, no caveats" (`config-server/meshtoken/meshtoken.go:11`). The gateway signs it with its member key (`config-server/cmd/gateway/main.go:83`). Artifact: `docs/explorations/x-trace.md:39`.
</details>

**Q0.8** What forms can an actor id take? Is an identity always "a short hash of the public key"?

<details><summary>Answer</summary>

Two forms: `eth:0x<40 hex>` (a wallet address, which is a hash) and `ed:<64 hex>` (the full Ed25519 public key) (`sap:protocol/cert/cert.go:23`). The "short hash" phrase is true only for `eth:`. Artifact: `docs/explorations/x-glossary-map.md:280`.
</details>

**Q0.9** Which sap packages does the hub import, and which one dominates the seam?

<details><summary>Answer</summary>

Five: `protocol/{cert,actor,facethttp,envelope}` and `iroh-transport`. `cert` dominates, with 31 distinct identifiers. `envelope` is a single `SplitProof` call (`config-server/issuer/bundle.go:256`). `iroh-go` is required only as indirect (`config-server/go.mod:36`). Artifact: `docs/explorations/x-imports.md:242`.
</details>

## Level 1 — recall a flow

**Q1.1** In what order does `VerifyChain` decide a chain?

<details><summary>Answer</summary>

1. Signatures.
2. Roots: a receiver-held consent must start the chain (`sap:protocol/cert/authorize.go:587`).
3. Fold: each link's `iss` must be the previous link's `aud`, and the caveats are intersected (`sap:protocol/cert/authorize.go:631`).
4. Effective checks: target, then facet (`sap:protocol/cert/authorize.go:647`).
5. Audience binding: the last `aud` is the signer, or speaks for it (`sap:protocol/cert/authorize.go:668`).

The mark is computed independently of the verdict. Artifact: `docs/explorations/x-byhand.md:197` to 304.
</details>

**Q1.2** Walk the unseal: what does the owner sign, and what proves the wallet is the right one?

<details><summary>Answer</summary>

Two EIP-191 signatures from one allowlisted wallet: one over `MasterMessage` and one over the Issuer's speak-as proposal (`config-server/hubseal.go:20`). `unsealWithSignature` recovers the address, checks the allowlist, derives the master and hands it on. There is no stored check value: `unsealWithMaster` decrypts the repo's `.age` secrets *before* it stores the master. A wrong wallet derives the wrong age identity, and the decrypt fails (`config-server/agedecrypt.go:32`). Artifact: `docs/explorations/x-secret-life.md:107`.
</details>

**Q1.3** A browser on a member opens `https://git.gw.mesh.internal`. Name the hops.

<details><summary>Answer</summary>

1. Device resolver: returns a fake IP (`config-server/fakeip/dns.go:233` forwards everything out of zone).
2. Flow dispatch on the fake IP.
3. Device-local TLS front: keeps the browser's Host (`config-server/meshtls/front.go:73`).
4. iroh dial to the gateway.
5. `cert.Authorize`, once per connection (`config-server/gateway/gateway.go:17`).
6. `gateway.Proxy` signs `X-Mesh-Token`.
7. nginx routes by Host.
8. The bridge's `/authz` decides (`config-server/siweoidc/http.go:173`).
9. The app.

Artifact: `docs/explorations/x-trace.md:87` to 318.
</details>

**Q1.4** For one new encrypted machine on an unsealed hub, list the human acts from blank metal to member.

<details><summary>Answer</summary>

1. Boot with the device-flow kernel arguments.
2. Commit `talos/machines/<MAC>/`, ssh-signed.
3. Log in at `/status` with the wallet, unless a session is still open.
4. Sign one approval per config serve. The approval text is action + user code + nonce (`config-server/oauth.go:28`), and `/config` validates the token (`config-server/main.go:182`).

The node then redeems its boot token (`config-server/nodeenroll.go:130`). Total: one physical boot, one signed commit, one wallet signature. Artifact: `docs/explorations/x-sequence.md:448`.
</details>

**Q1.5** The hub needs a change in `protocol/cert`. What has to happen, in both repos?

<details><summary>Answer</summary>

1. A sap commit and a sap tag.
2. A `go.mod` bump here (`config-server/go.mod:70`) and a `vendorHash` update. Native pieces move with the `sap` flake input (`flake.nix:31`).

ADR-0052 calls this "two commits and a tag" (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:76`). x-lowy adds that the go.mod tags and the flake pin name different sap commits. Artifact: `docs/explorations/x-lowy.md:197`.
</details>

**Q1.6** Name the four transport eras in order, and say what record each left.

<details><summary>Answer</summary>

1. wg0: no ADR.
2. Mesh v2 (nebula): ADR-0002.
3. Mesh v3 (iroh): ADR-0016 to 0026.
4. The protocol in its own repo: ADR-0051 and 0052.

Today's hub still runs era 3's transport and is "relay-only by construction" (`config-server/relayadmit.go:13`). It consumes sap by tag (`config-server/go.mod:70`). Artifact: `docs/explorations/x-adr-history.md:49`.
</details>

**Q1.7** List the receiver's ten steps and say which goroutine runs each.

<details><summary>Answer</summary>

The transport goroutine (`serve`) runs:

1. Decode.
2. Signature (`sap:protocol/actor/actor.go:501`).
3. `to.target`, then the optional early postage.

The mailbox loop runs step 3 again, then:

4. Seq range.
5. Mark.
6. `loc`.
7. Chain (`sap:protocol/envelope/envelope.go:592`).
8. Postage.
9. Facet.
10. Handler (`sap:protocol/actor/actor.go:662`).

Artifact: `docs/explorations/x-spec-vs-code.md:47`.
</details>

**Q1.8** In the smallest program where actor a invokes actor b, where is the consent, and what does the envelope carry?

<details><summary>Answer</summary>

The consent sits only in `b.Consents`, and the envelope carries no certificate at all. The verifier draws the root from the receiver's own set (`sap:protocol/cert/authorize.go:587`), so a two-actor call needs no proof. The caller never calls `Listen`: the reply comes back on the stream it dialled. Artifact: `docs/explorations/x-runnable.md:240`.
</details>

## Level 2 — explain why

**Q2.1** The sketch says "the proof chain is the registry, carried by the caller". Why is that not the whole truth?

<details><summary>Answer</summary>

The first link must be in the receiver's own configuration. If Alice presents a byte-identical copy of Bob's consent while Bob holds none, the chain is rejected with "no receiver-signed consent roots the chain" (I ran this; the root loop is `sap:protocol/cert/authorize.go:587`). So in a two-actor grant the grantor does keep state. Spec 02 states this correctly (`sap:docs/spec/02-verification.md:22`). Artifact: `docs/explorations/x-feynman.md:302`.
</details>

**Q2.2** Why do only *rooted* certs advance `lw`?

<details><summary>Answer</summary>

If any well-signed cert could advance the mark, a stranger could sign a far-future `iat` and push the receiver's clock past every real `exp`. That is denial by strangers, which ADR-0019 excludes (`docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:119`). The model law is `invStrangerNeverAdvances` (`sap:verification/quint/clock.qnt:72`). A speak-as is rooted only when its `iss` is a rooted principal (`sap:protocol/cert/authorize.go:449`). Artifact: `docs/explorations/x-byhand.md:306`.
</details>

**Q2.3** Why must `seq` be seeded from microseconds and not nanoseconds?

<details><summary>Answer</summary>

`seq` must stay at or below 2^53−1 to be exact as an I-JSON number. A nanosecond base overflows it, and `Send` then fails with `ErrSeqRange`. In production a nanosecond base once made renew and bundle in one beat collapse onto one seq (`sap:protocol/actor/actor.go:191`). The talos node agent seeds `UnixMicro` (`sap:docs/technical/adrs/0006-seq-is-an-i-json-integer.md:81`). Artifact: `docs/explorations/x-spec-vs-code.md:237`.
</details>

**Q2.4** Why does the hub have one key per actor, with only the Issuer's key as the speak-as audience?

<details><summary>Answer</summary>

In the protocol an actor *is* a keypair. If Enroll, Issuer and Provisioner shared `hubkey`, "promotion is a transport change" would be false, because promoting one would mean copying a private key. Also, `delegable: false` on the speak-as forbids re-delegating it (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:43`). So the Issuer consents to its siblings instead. In code, `hubkey` goes to `issuer.NewWithKey` (`config-server/hubseal.go:165`), and Enroll has its own key (`config-server/enroll/enroll.go:42`). Artifact: `docs/explorations/x-hickey.md:26`.
</details>

**Q2.5** ADR-0020 put the protocol in this repo. Why was it superseded, given that its "Wrong if" never fired?

<details><summary>Answer</summary>

Its "Wrong if" guarded the dependency direction: the protocol importing config-server (`docs/technical/adrs/0020-monorepo-around-the-actor-protocol.md:142`). That direction stayed clean. The coupling came through shared tooling: relative `replace`s, one flake, one CI, one beads database (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:25`). The goals changed too, with a second deployment. Artifact: `docs/explorations/x-adr-history.md:450`.
</details>

**Q2.6** Why is `go test ./...` under `config-server/` green-but-meaningless as a gate for the hub?

<details><summary>Answer</summary>

The iroh code sits behind `//go:build iroh`. `meshtun` and `mobile` do not exist in the untagged package graph (`config-server/meshtun/pool.go:1`). CI's `go` job runs untagged tests (`.github/workflows/verify.yml:62`), so the tagged suites run only inside `nix build`. Artifacts: `docs/explorations/x-imports.md:22`, `docs/explorations/x-invariants.md:364`.
</details>

**Q2.7** Why are remote mesh paths relay-by-default?

<details><summary>Answer</summary>

One day of measurement showed that both remote networks were symmetric NAT, so hole-punching had no predictable side (`docs/technical/adrs/0006-remote-mesh-paths-are-relay-by-default.md:40`). The kill criterion was amended, not fired: remote must be "no worse than wg0", and LAN must be direct. The decision outlived nebula, and today's hub is relay-only (`config-server/relayadmit.go:13`). Artifact: `docs/explorations/x-adr-history.md:221`.
</details>

**Q2.8** The invariant says a link "may add caveats, never remove them". Why does narrowing a link mean listing *fewer* things?

<details><summary>Answer</summary>

Every caveat key is always present, an empty list means "nothing", and the effective set is the intersection along the chain (`sap:protocol/cert/authorize.go:882`). A link that lists no facet grants no facet: the effective check fails at `sap:protocol/cert/authorize.go:649`. The invariant's wording (`sap:docs/desired-state/invariants.md:41`) reads like a deny-list. The mechanism is an allow-list. Artifact: `docs/explorations/x-feynman.md:343`.
</details>

**Q2.9** `sigOK`'s `Unknown` term is unreachable from the wire. Why does mutant M02, which drops that term, still die?

<details><summary>Answer</summary>

`DecodeCert` rejects unknown caveats, so wire certs never carry the taint (`sap:protocol/cert/authorize.go:206`). The test generators build tainted certs in-process and hand them straight to the verifier. Three suites then see the change (`sap:protocol/cert/authorize.go:212`). The check is pinned even though production cannot reach it. Artifact: `docs/explorations/x-mutate.md:369`.
</details>

## Level 3 — predict what happens if

**Q3.1** A receiver follows the glossary and signs its consent as `invoke {target: self, facet: ["*"]}`. A caller invokes `echo`. Predict the result.

<details><summary>Answer</summary>

Rejected: "effective facet omits the requested facet" (`sap:protocol/cert/authorize.go:649`). I reproduced it. Only `target` has a wildcard (`sap:protocol/cert/cert.go:145`). The glossary shape (`docs/desired-state/domain-model.md:461`) builds a consent that admits nothing. The node agent signs concrete facets (`config-server/nodeagent/agent.go:547`).

**Tempting wrong answer:** "it admits every facet". That is wrong because `*` is a facet literally named `*`. Artifacts: `docs/explorations/x-runnable.md:233`, `docs/explorations/x-feynman.md:322`.
</details>

**Q3.2** `RELAY_GATE = "enforce"`. A laptop is asleep through a deploy, the unseal and the first beats of the others. It wakes ten minutes later. Predict.

<details><summary>Answer</summary>

Once the process is past its 5-minute cold window, is serving, and has witnessed anyone, `Admit` refuses ids it has not witnessed (`config-server/relayadmit.go:81`). Witnessing happens at `Mint` or at a `#bundle`, and both need the relay. So the laptop stays out until the hub restarts or the member re-enrolls. This is the artifact's inference. No test runs a gated relay (`config-server/hubiroh_test.go:216`).

**Tempting wrong answer:** "it gets in, because the gate is open while cold". That is wrong because the cold window is measured from process start, not per member. Artifact: `docs/explorations/x-failure.md:472`.
</details>

**Q3.3** Someone merges in the GitHub UI, so the tip is unsigned. The owner then pushes a signed commit *on top*. Predict what the hub serves before and after.

<details><summary>Answer</summary>

Before the signed commit, the hub serves the last good tree: `Sync` refuses the tip, and "Any error leaves Link untouched" (`config-server/gitsrc/gitsrc.go:340`). After it, the hub serves the new tree, because only the tip is verified (`config-server/gitsrc/gitsrc.go:357`). The fix works. A restart *before* the fix rolls the served tree back to the image's baked copy.

**Tempting wrong answer:** "the hub walks back to the newest signed ancestor". That is wrong because ancestors are never examined. Artifact: `docs/explorations/x-failure.md:375`.
</details>

**Q3.4** In `runway.qnt`, set `RENEW_ON_ROTATION=false` and run the simulator to depth 60. Which invariant breaks?

<details><summary>Answer</summary>

`invServedBeatKeepsRunway` dies. `invRunway` holds at that depth, because `init` gives the speak-as at least `NAG` hours of life (`verification/quint/runway.qnt:213`). `invAll` is violated, as the run line says (`verification/quint/runway.qnt:121`).

**Tempting wrong answer:** "`invRunway` fails from init", which is what the header says (`verification/quint/runway.qnt:71`). It does not, at any checkable depth. Artifact: `docs/explorations/x-quint.md:485`.
</details>

**Q3.5** An approved machine is wiped and reinstalled. Does it rejoin without a human act?

<details><summary>Answer</summary>

No. Every `/config` serve is gated on a device-flow token (`config-server/main.go:182`), so a wipe costs one wallet signature. ADR-0015 lists "rejoins without a human act" as a driver (`docs/technical/adrs/0015-machine-keys-are-minted-on-the-machine.md:60`), and `approval.qnt` asserts `approvalActs == 1` after wipe and rejoin (`verification/quint/approval.qnt:298`). Its `serveConfigTo` has no human step.

**Tempting wrong answer:** "yes, per ADR-0015 and the model". Both describe an unattended *reboot*, not a reinstall. Artifact: `docs/explorations/x-sequence.md:498`.
</details>

**Q3.6** A reference actor with `SeqBase == nil` restarts and resends to a long-running receiver. Predict.

<details><summary>Answer</summary>

Its first seq is 1 again (`sap:protocol/actor/actor.go:753`). The receiver's per-sender high-water mark outlived the restart, so every envelope is a replay until that mark is lost. The comment says seq must be monotonic "across the SENDER's restarts too" (`sap:protocol/actor/actor.go:184`).

**Tempting wrong answer:** "nothing, seq only has to be unique per process". That is wrong because the receiver keeps its mark across the sender's restarts. Artifact: `docs/explorations/x-spec-vs-code.md:237`.
</details>

**Q3.7** The hub is unsealed by wallet A. Wallet B, also allowlisted, posts a valid `MasterMessage` signature. Predict.

<details><summary>Answer</summary>

`unsealWithMaster` returns early, "already unsealed" (`config-server/hubseal.go:486`). B's master is never decrypt-checked, but `m.wallet` is still set to B (`config-server/hubseal.go:411`). The speak-as is then bound to B (`config-server/hubseal.go:437`), which breaks "the second must come from the wallet that signed the first" (`config-server/hubseal.go:24`). Today this cannot happen, because fly lists one admin address.

**Tempting wrong answer:** "B is rejected because its age decrypt fails". The decrypt never runs. Artifact: `docs/explorations/x-secret-life.md:396`.
</details>

**Q3.8** A chain misses the requested facet *and* its last `aud` is not the signer. Which error is reported?

<details><summary>Answer</summary>

`ErrFacetMismatch`. The reference runs the effective checks (`sap:protocol/cert/authorize.go:647`) before the audience binding (`sap:protocol/cert/authorize.go:668`), in spec step order. I reproduced it. Spec 02 numbers these steps 3 and 4 but their rules 4 and 3 (`sap:docs/spec/02-verification.md:111`, `sap:docs/spec/02-verification.md:116`).

**Tempting wrong answer:** "aud-unbound, because rule 3 comes before rule 4". Rule numbers are not evaluation order. Artifact: `docs/explorations/x-byhand.md:439`.
</details>

**Q3.9** `cert.Sign` is called with `Can: ""`. Predict.

<details><summary>Answer</summary>

It signs, with no error. The verb check lives on decode (`sap:protocol/cert/decode.go:64`), not in `Sign` (`sap:protocol/cert/sign.go:60`). I reproduced it. In-process, such a consent is skipped silently by the root loop's `c.Can != verb`.

**Tempting wrong answer:** "Sign rejects a verb outside the closed set". Invariant 4 is enforced on the receiving side only. Artifact: `docs/explorations/x-runnable.md:242`.
</details>

**Q3.10** The model promises a 6-day invoke runway with a sealed hub. With the code's timers, will a member lose access before or after 6 days?

<details><summary>Answer</summary>

After. The model polls every 24 h (`verification/quint/runway.qnt:131`), but the agent beats every 6 h (`config-server/nodeagent/agent.go:80`). The real runway is about 7 d − 6 h. The code renews the Kit at ½ life (`config-server/nodeagent/agent.go:735`), and the model at ⅔ (`verification/quint/runway.qnt:124`). Both differences fall on the safe side.

**Tempting wrong answer:** "exactly 6 d, the model is the code". No talos-config Go line names the model. Artifacts: `docs/explorations/x-quint.md:499`, `docs/explorations/x-failure.md:480`.
</details>

## Level 4 — find the flaw

**Q4.1** ADR-0018 says the unseal is "ONE EIP-712 typed-data signature". Find the flaw.

<details><summary>Answer</summary>

The code takes two EIP-191 signatures (decision `ce8`, `config-server/hubseal.go:20`). The ADR (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:190`) and ADR-0024's shell section (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:145`) were never amended. The domain model was.

**Tempting wrong answer:** "the ADR is a historical record, so it is fine". These are the current Proposed/Accepted texts that the invariants cite. Artifacts: `docs/explorations/x-attacker.md:416`, `docs/explorations/x-hickey.md:402`.
</details>

**Q4.2** Find the hole in "approval is identity-bound" (`docs/vision.md:46`) at `/device/code`.

<details><summary>Answer</summary>

If `/device/code` arrives without `mac`, the grant is unbound. `Validate` checks the MAC only `if bound, ok := g.Identity["mac"]; ok && bound != ""` (`config-server/deviceflow/deviceflow.go:319`), and a test pins this behaviour (`config-server/deviceflow/deviceflow_test.go:94`). Approving such a card hands out one serve of any declared machine's config, cp1's included.

**Tempting wrong answer:** "the approval signature covers the MAC". It covers action, user code and nonce only (`config-server/oauth.go:28`). Artifact: `docs/explorations/x-sequence.md:522`.
</details>

**Q4.3** A comment says ClusterIP-only ingress "is what makes X-Mesh-Node/Name/Groups trustworthy past the gateway". Find the flaw.

<details><summary>Answer</summary>

Any pod can dial the controller's Service, so the bare headers are forgeable from inside the cluster. The invariant says bare `X-Mesh-*` headers are never authority (`docs/desired-state/invariants.md:196`). The code follows the invariant; the comment (`k8s/apps/ingress-nginx/application.yaml:13`) predates it.

**Tempting wrong answer:** "the comment is right, since nothing on the LAN reaches nginx". The attacker in question is in-cluster, not on the LAN. Artifact: `docs/explorations/x-trace.md:384`.
</details>

**Q4.4** All authorize laws are green. Find a verifier check whose deletion no sap test notices.

<details><summary>Answer</summary>

`a.verify(sa)` in `rootSpeakAs` (`sap:protocol/cert/authorize.go:449`). Without it, a speak-as with a garbage signature that claims a consented `iss` is rooted, and its `iat` feeds the mark. No key is needed to build one. The verdict path still refuses the forged speak-as, so only the mark is exposed. `rootedHotKeys` has the same shape (`sap:protocol/cert/authorize.go:377`).

**Tempting wrong answer:** "the fault sweep has `fSpeakAsAForged`, so it is covered". The sweep judges verdicts, not `Verified`. Artifact: `docs/explorations/x-mutate.md:180`.
</details>

**Q4.5** ADR-0019 says the recovery from a lying issuer is "re-unseal with a fresh hot key + restart verifiers". Find the flaw on a member.

<details><summary>Answer</summary>

The agent persists `lw` after each beat (`config-server/nodeagent/agent.go:655`) and restores it at start (`config-server/nodeagent/agent.go:222`). A restart therefore keeps the poisoned mark. ADR-0019's line (`docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:150`) assumes the mark dies with the process.

**Tempting wrong answer:** "the mark is on EPHEMERAL, so it is lost anyway". EPHEMERAL survives reboot and upgrade, and is lost only on a wipe (`config-server/nodeagent/state.go:3`). Artifact: `docs/explorations/x-attacker.md:422`.
</details>

**Q4.6** x-failure says "a relay-child restart that comes alone, without a hub restart, has the same effect on every member that is offline at that moment". Check it against the code.

<details><summary>Answer</summary>

**The artifact is wrong here.** The cold window is keyed on `a.started`, the hub process start (`config-server/relayadmit.go:81`), not the child's start. The witnessed set is the Issuer's in-memory `members` map, which survives a child restart. Entries leave only when their member cert expires (`config-server/issuer/namemap.go:81`). A member witnessed earlier in this process is still admitted after a child restart. The lock-out needs a *hub* restart. The child's backoff, which never resets, is real (`config-server/relay.go:329`).

**Tempting wrong answer:** "the child holds the gate state". The gate is a hub callback. Artifact: `docs/explorations/x-failure.md:182`.
</details>

**Q4.7** `#mint-device`'s header says a replay "re-mints the same kit to the same node". Find what changed.

<details><summary>Answer</summary>

`Mint` now witnesses the member into the name map (`config-server/issuer/issuer.go:467`). The device path mints and only then redeems the nonce (`config-server/deviceenroll.go:244`). A refused replay has therefore already written a fresh-`iat` member into the map that `#bundle` ships and that the relay gate admits. The boot-token path orders this correctly, with `Use` before `Mint` (`config-server/nodeenroll.go:130`).

**Tempting wrong answer:** "the refusal happens before delivery, so nothing leaks". Delivery is not where the witness happens. Artifact: `docs/explorations/x-hickey.md:196`.
</details>

**Q4.8** Find the input that gives a different recovery passphrase from the one the hub served.

<details><summary>Answer</summary>

A UUID with surrounding whitespace. `KMSSealKey` normalises with `ToLower(TrimSpace(...))` (`config-server/masterderive/masterderive.go:116`). `RecoveryPassphrase` only lowercases (`config-server/masterderive/masterderive.go:137`), even though its comment says "as KMSSealKey does".

**Tempting wrong answer:** "both share `NormalizeUUID`". Only the KMS key does. Artifact: `docs/explorations/x-secret-life.md:450`.
</details>

**Q4.9** The sketch says the proof chain's "length is hard-capped" (`sap:docs/sovereign-actor-protocol.md:218`). Find the cap.

<details><summary>Answer</summary>

There is none in the verifier. `VerifyChain` folds any number of links (`sap:protocol/cert/authorize.go:631`). The nearest bound is the transport's 1 MiB message default (`sap:iroh-transport/stream.go:16`), and treating that as the cap is an inference, not a stated rule.

**Tempting wrong answer:** "delegation depth three is the cap". That is a deployment shape, not a check. Artifact: `docs/explorations/x-feynman.md:314`.
</details>

**Q4.10** The invariant's data-plane carve-out names "`/spec/runStrategy` on the win2k25 VirtualMachine". Find the gap.

<details><summary>Answer</summary>

ArgoCD ignores that field on *every* `kubevirt.io_VirtualMachine` (`k8s/apps/argocd/config.yaml:59`), not on win2k25 alone (`docs/desired-state/invariants.md:55`). Today win2k25 is the only VM. A second VM would inherit the carve-out without the argument the invariant asks for.

**Tempting wrong answer:** "the two agree, so there is no gap". They agree only in effect, and only today. Artifact: `docs/explorations/x-invariants.md:356`.
</details>

**Q4.11** The domain model says "node STATE/EPHEMERAL keys derive from the secrets seed per (machine, partition)". Find the flaw.

<details><summary>Answer</summary>

Talos generates the disk key at random on the node (`config-server/kms.go:4`). The seed derives only a per-UUID *wrapping* key (`config-server/masterderive/masterderive.go:110`), and one wrapping key serves both partitions. The doc line is `docs/desired-state/domain-model.md:1009`.

**Tempting wrong answer:** "derived per UUID, so the doc is close enough". It is wrong about what is derived (the wrap, not the disk key) and about per-partition keys. Artifact: `docs/explorations/x-secret-life.md:413`.
</details>

**Q4.12** sap's goals call root capture "the one unrecoverable event". Find the flaw.

<details><summary>Answer</summary>

The invariants changed it on 2026-10-13: root capture is "bounded by the identity's own policy" (`sap:docs/desired-state/invariants.md:139`). The rotation code is `sap:protocol/cert/rotation.go:195`. The goals (`sap:docs/desired-state/goals.md:48`, `sap:docs/desired-state/goals.md:102`) still class sap with `did:key`.

**Tempting wrong answer:** "the goals are newer". The invariant records the amendment explicitly. Artifact: `docs/explorations/x-contrast.md:462`.
</details>

**Q4.13** sap's glossary says its shared terms are "copied verbatim so the two scopes cannot drift". Find the flaw.

<details><summary>Answer</summary>

The copy is verbatim for 3 of 12 matched entries, and nothing enforces it. sap is *ahead* of talos on Authorize (pins) and on Consent grant. Talos still says "Today implicit" (`docs/desired-state/domain-model.md:462`), while its node agent signs its own consent (`config-server/nodeagent/agent.go:543`).

**Tempting wrong answer:** "talos is authoritative, so sap is the stale side". The drift runs both ways. Artifact: `docs/explorations/x-glossary-map.md:262`.
</details>

## Level 5 — design judgement

**Q5.1** The gateway's iroh identity and its `X-Mesh-Token` signing key are one key. Split them?

<details><summary>Answer</summary>

Today both come from one `state.Key()` (`config-server/cmd/gateway/main.go:79`, `config-server/cmd/gateway/main.go:83`), so whoever has the PVC has both.

**One call:** split them only if the token key can live somewhere the transport key cannot, for example a separate secret mounted read-only. The gain is that a transport compromise no longer forges app identity. The price is a second pinned key in the bridge and a second rotation story. On the same volume, splitting buys nothing.

**Tempting wrong answer:** "always split keys by purpose". On one volume the attacker still gets both. Artifact: `docs/explorations/x-trace.md:377`.
</details>

**Q5.2** The hub builds `cert.Receiver` by hand in two places. sap offers `AdmitStream`. Migrate?

<details><summary>Answer</summary>

`AdmitStream` exists "so no caller can drop a field of it again (pins were dropped twice)" (`sap:protocol/actor/stream.go:19`). The hub's literals are at `config-server/hubfacet.go:134` and `config-server/nodeagent/agent.go:817`. A keyed literal with a missing field still compiles.

**One call:** migrate the hub-http receiver first. The gain is that the next Receiver field arrives with the sap bump. The price is the hub's appended stream consent (`config-server/hubfacet.go:121`), which must become a held consent first. That is hickey's F1.

**Tempting wrong answer:** "both include `Pins` today, so nothing to do". The risk lies in the next field, not this one. Artifact: `docs/explorations/x-lowy.md:202`.
</details>

**Q5.3** Should the relay gate's cold window be per member instead of per process?

<details><summary>Answer</summary>

The gate opens only on process-wide conditions (`config-server/relayadmit.go:81`).

**One call:** keep the process window, and add a way back in for an unwitnessed id that presents a valid member cert. That is cheap to verify at the hub. The price is the relay hook's input, which today sees only the NodeId header (`config-server/relay.go:46`), so the cert would have to travel another way.

**Tempting wrong answer:** "turn enforcement off". That reopens the relay to strangers, which ADR-0051 closed (`fly.toml:38`). Artifact: `docs/explorations/x-failure.md:472`.
</details>

**Q5.4** The speak-as group caveat lists all groups. Narrow it?

<details><summary>Answer</summary>

The code copies `i.groups`, the full list (`config-server/issuer/issuer.go:253`; header `config-server/issuer/issuer.go:9`), so the verifier's literal group machinery narrows nothing here.

**One call:** leave it until a second hot key exists. With one hub and one wallet, narrowing would only re-state the recipe and add a failure mode: a new group in git, but a speak-as not yet re-signed. Revisit once a second issuer arrives.

**Tempting wrong answer:** "least privilege, always narrow". That narrows nothing an attacker on hubkey cannot already mint. Artifact: `docs/explorations/x-attacker.md:425`.
</details>

**Q5.5** The approval signature covers action + user code + nonce, while the MAC lives in server memory. Should the signed text name the hardware?

<details><summary>Answer</summary>

The MAC is captured from the machine's unauthenticated form fields (`config-server/oauth.go:76`). Invariant 6 says approval ratifies the name↔hardware binding.

**One call:** yes, put the MAC (and the git name) in the signed text, and refuse `/device/code` without a MAC. The gain is that the signature ratifies what invariant 6 says it does, which also closes Q4.2. The price is a longer message, and a reinstall flow that must know its MAC up front.

**Tempting wrong answer:** "the hub is trusted to bind it". The hub is the party the signature is meant to constrain. Artifact: `docs/explorations/x-sequence.md:516`.
</details>

**Q5.6** No talos-config Quint law is named in a Go test. sap's are. Should talos port them?

<details><summary>Answer</summary>

sap ports its laws one for one (example: `sap:verification/quint/clock.qnt:72` appears in Go tests). Talos checks its models only by running them, including must-stay-violated residuals (`verification/quint/check.sh:113`).

**One call:** port the laws that guard a promise to the owner, such as runway and approval acts. Leave the ones that model removed features, such as `addrOf` (`verification/quint/approval.qnt:48`). The price is a second source of truth to keep in step. Without it, Q3.5 and Q3.10 show what drifts.

**Tempting wrong answer:** "the models run in CI, so they are linked to code". CI runs the models, not the code against them. Artifacts: `docs/explorations/x-quint.md:518`, `docs/explorations/x-invariants.md:368`.
</details>

**Q5.7** "Revocation is expiry." Should sap add a revocation list?

<details><summary>Answer</summary>

A receiver can already drop its own consent, and everything under it dies at once, because rule 1 roots only on held consents (`sap:protocol/cert/authorize.go:587`, `sap:docs/technical/adrs/0012-relay-admission-is-a-relay-chain-the-actor-presents.md:120`). What cannot die early is a link that someone else signed.

**One call:** no list. Restate invariant 6 (`sap:docs/desired-state/invariants.md:47`) to name consent-drop. A list would reintroduce shared mutable state, which the protocol exists to avoid.

**Tempting wrong answer:** "nothing can be revoked before `exp`". Artifact: `docs/explorations/x-contrast.md:485`.
</details>

**Q5.8** "Not serving" is two mechanisms: a sealed Issuer holds no consents, and the nag window is a handler check. Unify?

<details><summary>Answer</summary>

Seal is `Hold(nil, nil)` (`config-server/issuer/issuer.go:340`), so the inbox refuses before any handler. Nag is `case r < NagBefore` inside the handlers (`config-server/issuer/issuer.go:390`).

**One call:** make nag drop consents too, and keep the speak-as for `/status`. The gain is one refusal path. The price is that a nagging hub stops answering beats with a clear status, and the owner sees `unauthorized` instead of `sealed`.

**Tempting wrong answer:** "the ADR says a sealed Issuer replies `sealed`, so it already does". The inbox refuses first. Artifact: `docs/explorations/x-hickey.md:224`.
</details>

## Surprises

- **One artifact claim did not survive the code check.** x-failure's
  relay-child-only lock-out (Q4.6): the gate's clock and witness set
  belong to the hub process, not the child
  (`config-server/relayadmit.go:81`, `config-server/issuer/namemap.go:81`).
  The main finding of x-failure's §2, the late member after a *hub*
  restart, stands.
- **Three artifacts converge on the same stale ADR text**, the "one EIP-712
  signature" (Q4.1). x-attacker, x-hickey and x-secret-life found it
  separately. It is the most-confirmed doc defect in wave 1.
- **The facet wildcard (Q3.1) is two artifacts' finding and both are
  right.** I reproduced it a third time. A level-3 question built on the
  glossary text yields a wrong prediction, which is why it makes a good
  question.
- **Most level-4 material is doc-versus-code, not code bugs.** Of 13
  flaws, 4 are code defects (Q4.2, Q4.4, Q4.7, Q4.8). The rest are texts
  that lag the code.
- **Rule order versus step order (Q3.8)** is the one question where the
  spec is self-consistent but invites the wrong prediction.

## Open questions

- **Q3.2's lock-out has not been reproduced.** It would be settled by an
  iroh-tagged test that runs `hubiroh_test.go`'s relay with an enforcing
  hook and a member that beats only after the window.
- **Q4.7's ghost witness has not been run.** A test that posts a
  replayed nonce to `handleMeshEnroll`, then reads `NameMap()`, would
  settle it.
- **The level-5 answers are one call each.** They are not decisions. If
  the owner rules on any of them, the ruling belongs in an ADR, not here.
- **Q3.4 rests on x-quint's runs.** I did not rerun Quint: the deck cites
  the model lines, and x-quint's sample counts.

## How this was verified

- I read the Surprises section of all 18 artifacts in full, and their
  method, flow and finding sections where a question drew on them (the
  artifact line is in each answer).
- I re-read every cited code line at c48e31d / sap 9f064ec with `sed -n`
  before writing the answer. In particular:
  `config-server/relayadmit.go:61` to 90, `config-server/issuer/namemap.go:61`
  to 108 (the basis of Q4.6), `config-server/relay.go:327` to 349,
  `config-server/deviceenroll.go:232` to 250, and
  `sap:protocol/actor/actor.go:181` to 193 and 501 to 520.
- Ran, in `/tmp/swarm/x-quizdeck.work/probe` (a scratch module with
  `replace github.com/marnyg/sap/protocol => ~/git/sap/protocol`, nothing
  written to sap): `go test -count=1 -v ./...`. Output:
  `facet [*] -> cert: effective facet omits the requested facet`;
  `facet [echo] -> <nil>`;
  `wrong facet + unbound aud -> cert: effective facet omits the requested facet`;
  `consent only in caller chain -> cert: no receiver-signed consent roots the chain`;
  `Sign can="" -> err=<nil>`. These back Q2.1, Q3.1, Q3.8 and Q3.9.
- `git check-ignore -v config-server/go.work` exits 1, which confirms
  x-lowy's go.work finding (not used as a question).
- `rg -l 'invRunway|invAddrStable|approvalActs' config-server --type go`
  is empty (Q5.6).
- Not run: Quint, the iroh-tagged suites, anything live.
