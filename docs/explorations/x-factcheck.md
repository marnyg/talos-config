# The 18 wave-1 explorations, cross-examined against the code
> Method: adversarial cross-examination. Read all 18 `docs/explorations/x-*.md` as a hostile reviewer, pull their load-bearing claims, pair the ones that disagree, and settle each against the code (re-running where cheap). Scope: the 18 artifacts as merged on main; the code is the only authority. Read against talos-config c48e31d and sap 9f064ec.

## Method

I read the 18 artifacts in full and listed every claim that another
claim, a conclusion or a "Surprise" rests on. Then I looked for three
things:

1. **Pairs.** Two artifacts that say different things about the same
   fact, or one that states what another's evidence rules out.
2. **Quoted comments.** An artifact that cites a code comment or a doc
   sentence as if it were behaviour. Comments drift; the line below
   them is the authority.
3. **Citations that land on the wrong line.** A citation that resolves
   (the checker only tests that the line exists) but points at code
   that does something else.

Each claim got one verdict:

| Verdict | Meaning |
|---|---|
| confirmed | the cited code does what the artifact says |
| imprecise | true in part; the missing part changes a conclusion or a strength rating |
| wrong | the code says otherwise |

Where reading was not enough I ran something: the existing tests behind
a claim, one scratch test in a copy of `config-server/`, and one
mutant re-run from x-mutate in a copy of sap's `protocol/`. Details are
under "How this was verified".

What this method can show:

- where two artifacts disagree and which one the code backs;
- claims that pass each artifact's own method but fail when combined
  with another artifact's facts (the two largest findings below are of
  this kind: each half was in a different artifact);
- citation rot and comment-as-fact errors that a single-method artifact
  cannot see from inside its method.

What it cannot show:

- **Claims no artifact made.** A hostile reading of 18 texts covers
  their union, not the system. The findings in "Joins" are the only new
  material, and they came from combining existing claims.
- **Every claim.** I checked about 60 and tabled 46. Claims that were
  purely about method output (x-glossary-map's similarity ratios,
  x-imports's fan-in counts, x-adr-history's dates) I spot-checked at
  most.
- **Runtime behaviour beyond the scratch test.** Inferences in the
  artifacts that need iroh, a live hub or Talos (the warm-gate lock-out,
  the DNS-rebinding path, Talos's handling of META) stay inferences
  here; I confirm only the code they rest on.

Version note. 17 artifacts read talos-config at a82bdbe, x-mutate at
527eeff. `git diff --stat a82bdbe c48e31d` outside `docs/explorations/`
is empty, so their line numbers hold on main. For sap, every artifact
read 9f064ec, while the hub runs `protocol/v0.1.1`
(`config-server/go.mod:70`). Between `protocol/v0.1.1` and 9f064ec the
non-comment diff of `protocol/actor/renew.go`,
`protocol/cert/authorize.go` and `protocol/envelope/envelope.go` is
empty. The only behaviour change on the hub's path is `facethttp.Dialed`
passing deadlines (`sap:protocol/facethttp/facethttp.go:282`), which no
artifact's conclusion depends on. So reading 9f064ec for hub behaviour
is sound, with shifted line numbers.

## Verdict table

46 load-bearing claims, at least one per artifact.

| # | Claim | Source | Verdict | Evidence |
|---|---|---|---|---|
| V1 | A caller-offered root is ignored; only the receiver's held consents start a chain | `docs/explorations/x-feynman.md:120` | confirmed | the loop runs over `r.Consents` only, `sap:protocol/cert/authorize.go:588` |
| V2 | "For a stream connection … the check is `Authorize`" | `docs/explorations/x-feynman.md:272` | imprecise | sap's own stream receivers use `AdmitStream`, which is `VerifyChain` only (`sap:protocol/actor/stream.go:116`). `Authorize` has no non-test caller in sap; the spec calls it "one consumer's connection-level check" (`sap:docs/spec/02-verification.md:253`) |
| V3 | No chain-length cap; nearest bound is the 1 MiB message default | `docs/explorations/x-feynman.md:315` | confirmed | the fold loops over every link (`sap:protocol/cert/authorize.go:631`); `DefaultMaxMsg = 1 << 20` (`sap:iroh-transport/stream.go:16`) |
| V4 | The verb list has seven verbs | `docs/explorations/x-feynman.md:336` | confirmed | `sap:protocol/cert/cert.go:92` to 103 |
| V5 | The gateway's transport key is its token-signing key | `docs/explorations/x-trace.md:377` | confirmed | one `state.Key()` feeds `meshtoken.NewSigner` (`config-server/cmd/gateway/main.go:79`, `config-server/cmd/gateway/main.go:83`) |
| V6 | An admitted connection is bounded by `ConnMaxAge`, default 1 h | `docs/explorations/x-trace.md:199` | confirmed, gateway only | the flag exists only in `config-server/cmd/gateway/main.go:57`; every other agent has `0 ⇒ unbounded` (`config-server/nodeagent/agent.go:148`) |
| V7 | The machine Kit carries "name and groups from git" | `docs/explorations/x-sequence.md:328` | imprecise | the name is from git; the group is the constant `machines` (`config-server/nodeenroll.go:135`) |
| V8 | With `--require-auth`, every `/config` serve to a machine needs a wallet approval | `docs/explorations/x-sequence.md:473` | wrong | hub-http serves `GET /config` to any `admins` member with no device-flow token (`config-server/hubfacet.go:237`, `config-server/main.go:214`). Scratch test: 200, body carries a `bt1.` boot token |
| V9 | A device-flow token with no MAC validates for every MAC | `docs/explorations/x-sequence.md:522` | confirmed | the MAC check is skipped when none was bound (`config-server/deviceflow/deviceflow.go:319`); `TestTokenNotBoundWithoutMAC` passes |
| V10 | A reinstall costs a wallet signature that `approval.qnt` does not count | `docs/explorations/x-sequence.md:498` | confirmed for the device-flow path | the model asserts one act after a wipe (`verification/quint/approval.qnt:298`); the token TTL is 1 h and "re-enrolling later … needs a fresh serve" (`config-server/boottoken/boottoken.go:39`). V8 gives a second, signature-free path for an installed machine |
| V11 | Mark rooting of consent audiences is `invoke`-only (D11) | `docs/explorations/x-byhand.md:470` | confirmed | `c.Can == VerbInvoke && c.Cav.Delegable` (`sap:protocol/cert/authorize.go:362`) |
| V12 | Code checks rule 4 (effective) before rule 3 (audience) | `docs/explorations/x-byhand.md:439` | confirmed | target/facet/expiry at `sap:protocol/cert/authorize.go:647`, audience at `sap:protocol/cert/authorize.go:668` |
| V13 | `cert.Sign` accepts a verb outside the closed set | `docs/explorations/x-runnable.md:242` | confirmed | `Sign` sets `Iss` and signs (`sap:protocol/cert/sign.go:60`); the verb check is in decode (`sap:protocol/cert/decode.go:64`) |
| V14 | Unrooted and denied chains share the wire status `unauthorized` | `docs/explorations/x-runnable.md:246` | confirmed | every `ErrChain` maps to one code (`sap:protocol/actor/actor.go:689`) |
| V15 | The unseal speak-as carries all policy groups | `docs/explorations/x-attacker.md:182` | confirmed | `Groups: slices.Clone(i.groups)` (`config-server/issuer/issuer.go:253`), built from `policy.Groups` (`config-server/hubseal.go:165`) |
| V16 | A forged cert keeps its own stated lifetime across renewals | `docs/explorations/x-attacker.md:192` | confirmed | with no `RenewLifetime`/`RenewTTL`, `ttl = old.Exp - old.Iat` (`sap:protocol/actor/renew.go:185`); `rg RenewLifetime\|RenewTTL config-server` finds nothing |
| V17 | A stolen hubkey "cannot touch K3" | `docs/explorations/x-attacker.md:210` | imprecise | true of the master. Not of its per-machine outputs: a forged `admins` member reaches hub-http (`talos/mesh-policy-v3.yaml:94`), and `/config` there serves a fresh boot token (`config-server/main.go:91`) and the recovery passphrase (`config-server/kms.go:183`); see Join J1 |
| V18 | A replayed approval "re-mints the same kit to the same node" | `docs/explorations/x-attacker.md:246` | imprecise | `Mint` writes the name map before the shell's nonce check (`config-server/issuer/issuer.go:468`, `config-server/deviceenroll.go:244`); the quoted header (`config-server/issuer/mintdevice.go:11`) predates the witness |
| V19 | Blocklist latency at receivers is a beat interval | `docs/explorations/x-attacker.md:282` | imprecise | true for new connections. `Authorize` runs once per connection (`config-server/nodeagent/agent.go:816`), and only the gateway bounds connection age (V6) |
| V20 | `ParsePin` does not tie `policy0.root` to the address | `docs/explorations/x-attacker.md:303` | confirmed | `Policy.Validate` checks syntax and `k` only (`sap:protocol/cert/rotation.go:109`); `ParsePin` adds nothing (`config-server/policy/pins.go:136`) |
| V21 | `Syncer.Sync` checks the tip signature only, no ancestry | `docs/explorations/x-attacker.md:401` | confirmed | `config-server/gitsrc/gitsrc.go:357`; nothing between fetch and swap compares history |
| V22 | sap invariant 2 is enforced by "consents must be `iss == receiver`" at line 362 of `authorize.go` | `docs/explorations/x-invariants.md:166` | wrong (citation) | line 362 is `rootedPrincipals`, mark provenance (V11). Chain rule 1 is `sap:protocol/cert/authorize.go:588` |
| V23 | talos 1c is "modelled by" `verification/quint/hub.qnt:92` | `docs/explorations/x-invariants.md:71` | wrong | that line is `invOverlayNeedsUnseal`, about ADR-0014's policy overlay (`verification/quint/hub.qnt:19`), which is gone from code |
| V24 | talos 1f is "modelled by" `invAddrStable` | `docs/explorations/x-invariants.md:74` | imprecise | the model's `addrOf` stands for `nebderive.DeviceIP` (`verification/quint/enroll.qnt:21`); `rg DeviceIP config-server` is empty. The live rule is `DNSName` (`config-server/machines/machines.go:72`), unmodelled |
| V25 | A warm hub's relay gate refuses a member it has not re-witnessed | `docs/explorations/x-invariants.md:273` | confirmed (code) | `Admit` refuses ids outside the witnessed set once warm (`config-server/relayadmit.go:95`); enforcing in production (`fly.toml:38`) |
| V26 | `authorize.qnt`'s `invAll` has 47 laws | `docs/explorations/x-quint.md:398` | confirmed | 47 `inv*` names in the block from `sap:verification/quint/authorize.qnt:1812` |
| V27 | Model renews at ⅔ life, code at ½ | `docs/explorations/x-quint.md:492` | confirmed | `c.Exp-now < (c.Exp-c.Iat)/2` (`config-server/nodeagent/agent.go:735`) |
| V28 | `hub.qnt` models a removed feature | `docs/explorations/x-quint.md:508` | confirmed | `var overlay` (`verification/quint/hub.qnt:19`) |
| V29 | M22 survives every suite: a forged speak-as would feed the mark | `docs/explorations/x-mutate.md:353` | confirmed (re-run) | dropping `a.verify(sa)` at `sap:protocol/cert/authorize.go:449`: `cert`, `conformance`, `clock` all `ok` |
| V30 | Comments name a `buildRooted` that does not exist | `docs/explorations/x-mutate.md:364` | confirmed | `sap:verification/quint/clock.qnt:112`, `sap:protocol/clock/rooted_laws_test.go:18`; no `func buildRooted` in sap |
| V31 | ADR-0018 is still `Proposed` while the hub is built on it | `docs/explorations/x-adr-history.md:419` | confirmed | `docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:3`; the two-signature unseal is in code (`config-server/issuer/issuer.go:22`) |
| V32 | ADR-0021 names a workflow that does not exist | `docs/explorations/x-adr-history.md:429` | confirmed | `ls .github/workflows` has no `iroh-go.yml` |
| V33 | A lighthouse "can withhold, never forge" | `docs/explorations/x-contrast.md:253` | confirmed | `sap:protocol/lighthouse/lighthouse.go:32`; clients re-check each record |
| V34 | The wildcard consent is refused at line 506 of `authorize.go` | `docs/explorations/x-glossary-map.md:316` | imprecise (citation) | line 506 is a doc comment; the refusal is `IsTargetAny` at `sap:protocol/cert/authorize.go:588` |
| V35 | sap's tail lists `jellyfin` and `relay` as talos facets; code has neither | `docs/explorations/x-glossary-map.md:68` | confirmed | `sap:docs/desired-state/domain-model.md:289` against `config-server/policy/policy.go:96` (the table also has `tcp`, which the artifact omits) |
| V36 | Leases lapse only when a handler runs or `Sweep` is called | `docs/explorations/x-spec-vs-code.md:254` | confirmed | "Nothing here starts a goroutine" (`sap:protocol/provisioner/provisioner.go:23`) |
| V37 | The hub builds the receiver twice; `AdmitStream` has no blocklist or ALPN table | `docs/explorations/x-imports.md:313` | confirmed | `config-server/hubfacet.go:133`, `config-server/nodeagent/agent.go:816`; `sap:protocol/actor/stream.go:109` takes `(peer, facet, preamble)` only |
| V38 | A machine with a lost key "re-enrolls by boot token from its served config" | `docs/explorations/x-failure.md:246` | wrong past 1 h | `TTL = time.Hour` (`config-server/boottoken/boottoken.go:41`); after that, a fresh serve |
| V39 | The relay child's backoff never resets | `docs/explorations/x-failure.md:158` | confirmed | doubles to 32 s and stays (`config-server/relay.go:346`); no reset on a healthy run |
| V40 | The agent seeds `seq` from the raw wall clock | `docs/explorations/x-failure.md:304` | confirmed | `time.Now().UnixMicro()` (`config-server/nodeagent/agent.go:228`), not `a.actor.Now()` |
| V41 | A second allowlisted wallet overwrites who unsealed | `docs/explorations/x-secret-life.md:396` | confirmed | early return on a held master (`config-server/hubseal.go:486`), then `m.wallet = addr` (`config-server/hubseal.go:411`) |
| V42 | The baked "fallback" tree is pruned on the first sync | `docs/explorations/x-secret-life.md:433` | confirmed | prefix match `s.Link+"-"` (`config-server/gitsrc/gitsrc.go:409`) |
| V43 | `Mint` witnesses before the device nonce is redeemed | `docs/explorations/x-hickey.md:196` | confirmed (read) | V18's two lines |
| V44 | hub-http ignores the blocklist when the recipe fails to load | `docs/explorations/x-hickey.md:216` | confirmed | `if _, bl, err := …; err == nil` (`config-server/hubfacet.go:126`) |
| V45 | `cert.Authorize` has no production caller in sap | `docs/explorations/x-lowy.md:189` | confirmed | `rg 'Authorize\(' --type go -g '!*_test.go'` in sap: only the definition and doc mentions |
| V46 | `go.work` is not gitignored, though two docs say it is | `docs/explorations/x-lowy.md:327` | confirmed | `git check-ignore -v config-server/go.work` exits 1 |

Tally: 35 confirmed (V6 and V10 only in part), 7 imprecise, 4 wrong.
No artifact is wrong on its central claim. The errors cluster in three
places: x-invariants's "modelled by" and enforcement citations,
x-sequence's account of what gates `/config`, and claims that quote a
code comment (x-attacker V18, x-failure V38, which follows invariant 1's
wording at `docs/desired-state/invariants.md:29`).

## Contradictions

Pairs of artifacts that disagree, with the code's ruling.

### C1. Does the stream check in sap go through `Authorize`?

- x-feynman: "For a stream connection … the check is `Authorize`"
  (`docs/explorations/x-feynman.md:272`).
- x-lowy and x-imports: `cert.Authorize` has no production caller in
  sap; sap's stream receivers call `AdmitStream`
  (`docs/explorations/x-lowy.md:189`, `docs/explorations/x-imports.md:313`).

**x-lowy and x-imports are right.** `AdmitStream` builds a `Receiver`
and calls `VerifyChain` (`sap:protocol/actor/stream.go:116`). The
member cert, blocklist and accept table exist only in the membership
profile, which the hub alone calls. x-feynman's sentence describes the
talos deployment, not the protocol.

### C2. Is a machine's re-enrollment automatic?

- x-failure: after a lost member key, "a machine re-enrolls by boot
  token from its served config if the hub is unsealed"
  (`docs/explorations/x-failure.md:246`).
- x-sequence: what is unattended is a reboot inside the Kit's life and
  re-enrollment "from a still-valid stored token"; a wipe is not
  (`docs/explorations/x-sequence.md:498`).

**x-sequence is right.** The token redeems for one hour after serve
(`config-server/boottoken/boottoken.go:41`), and its comment says a
later re-enrollment "needs a fresh serve" (`config-server/boottoken/boottoken.go:39`).
x-failure took the invariant's wording at face value. The invariant
says an approved machine "re-enrolls automatically at boot via a
single-use token in its served config" (`docs/desired-state/invariants.md:29`),
which is true only inside that hour.

### C3. What gates `/config`?

- x-sequence: "every `/config` serve to a machine needs one" wallet
  approval (`docs/explorations/x-sequence.md:473`).
- x-hickey: the `hub-http` stream facet "serves only `/config`"
  (`docs/explorations/x-hickey.md:37`).

**x-hickey's fact defeats x-sequence's claim.** There are two `/config`
routes. The public one checks a device-flow token
(`config-server/main.go:182`). The hub-http one checks only that the
caller's member cert lists `admins` (`config-server/hubfacet.go:221`)
and composes the same config, boot token and recovery passphrase
included (`config-server/main.go:214`). This is the path `nix run .#apply`
uses (`flake.nix:253`). For a blank machine in maintenance mode the
device flow is still the only way in, so x-sequence's reinstall
diagram stands; its "where the human is" item 4 does not.

### C4. What models talos invariants 1c and 1f?

- x-invariants rates 1c as backed by `verification/quint/hub.qnt:92`
  and 1f as "modelled" by `verification/quint/enroll.qnt:107`
  (`docs/explorations/x-invariants.md:71`, `docs/explorations/x-invariants.md:74`).
- x-quint: `hub.qnt` models a removed overlay, and two models guard an
  address function that no longer exists
  (`docs/explorations/x-quint.md:508`, `docs/explorations/x-quint.md:502`).

**x-quint is right.** `verification/quint/hub.qnt:92` is `invOverlayNeedsUnseal`, a law
about ADR-0014's overlay. `invAddrStable` is about `addrOf`, whose
comment names `nebderive.DeviceIP` (`verification/quint/enroll.qnt:21`).
Neither law says anything about the code that holds 1c or 1f today.
1c's strength stays "refused by code" on its own evidence. 1f drops to
"convention" (`DNSName` is a pure function with no test or law).

### C5. Where is chain rooting enforced?

- x-invariants: sap invariant 2, "consents must be `iss == receiver`,
  `authorize.go` line 362" (`docs/explorations/x-invariants.md:166`).
- x-byhand and x-mutate: line 362 is `rootedPrincipals`, the mark's
  provenance rule, and it is `invoke`-only (D11)
  (`docs/explorations/x-byhand.md:470`; mutant M18, `docs/explorations/x-mutate.md:95`).

**x-byhand and x-mutate are right.** Rule 1 is the `continue` at
`sap:protocol/cert/authorize.go:588`. x-invariants's other citation for
the same row (`sap:protocol/cert/authorize.go:602`, `ErrChainUnrooted`)
is correct; only the second one is misplaced. The same misplacement in
x-glossary-map (V34) points at a doc comment instead of line 588.

### C6. How fast does a blocklist entry take effect?

- x-attacker: at receivers, "a beat interval", bounded by the 7 d grant
  for receivers that cannot beat (`docs/explorations/x-attacker.md:282`).
- x-trace: the gateway decides once per connection, so a blocklist entry
  "takes effect at the next connect, at most `ConnMaxAge` later", 1 h
  (`docs/explorations/x-trace.md:206`).

**Both are partial; x-trace is right for the gateway, and neither
covers nodes.** A receiver learns the list on its beat
(`config-server/nodeagent/agent.go:787`) and applies it inside
`Authorize`, which runs once per connection
(`config-server/nodeagent/agent.go:816`). A connection ends at
`ConnMaxAge` only if the option is set
(`config-server/nodeagent/agent.go:859`), and only `cmd/gateway` sets
it (`config-server/cmd/gateway/main.go:95`). The p0agent on a node,
irohup on a device and the hub-http receiver set nothing. So the latency
is a beat interval plus, at the gateway, up to 1 h; at a node, an
already-admitted connection (apid, kube-api) is never re-decided while
it stays open. Whether iroh's idle timeout closes it in practice is an
open question.

### C7. What does a replayed device approval do?

- x-attacker: the Issuer keeps no replay state, and a replay
  "re-mints the same kit to the same node" (`docs/explorations/x-attacker.md:246`),
  quoting `config-server/issuer/mintdevice.go:11`.
- x-hickey F10: `Mint` writes the name map before the shell checks the
  nonce, so a refused replay still lands a fresh-`iat` entry in the
  directory and the relay gate (`docs/explorations/x-hickey.md:196`).

**x-hickey is right.** `Mint` calls `witness` for every node but the
hub's own (`config-server/issuer/issuer.go:468`); `handleMeshEnroll`
redeems the nonce after `verifyAndMint` returns
(`config-server/deviceenroll.go:244`). The kit is new (fresh `iat`,
`exp`), not "the same". The node is the one the wallet named, so the
harm is a refreshed directory entry, not a new identity.

### C8. Is the baked tree the hub's fallback?

- x-failure quotes the record: the image's tree serves "until the first
  verified tip, and the fallback forever after"
  (`docs/explorations/x-failure.md:391`; comment at `config-server/gitsync.go:6`).
- x-secret-life: the baked tree is deleted on the first successful sync
  (`docs/explorations/x-secret-life.md:433`), shown by a probe.

**x-secret-life is right about the code; x-failure's conclusion
survives.** `prune` removes every `talos-*` directory except the current
and previous tip (`config-server/gitsrc/gitsrc.go:409`), and the baked
tree matches. Within a process the fallback is the last good tip. x-failure's
point (a restart with an unsigned tip on `main` serves the image's tree)
still holds, because each start re-stages the baked tree.

### C9. Does the "verbatim" glossary drift miss a shared error?

- x-glossary-map classes Consent grant as "S⊃T in currency", sap ahead
  (`docs/explorations/x-glossary-map.md:67`).
- x-feynman and x-runnable: both glossaries define the consent as
  `facet: *`, and no facet wildcard exists; `Facet: ["*"]` admits
  nothing (`docs/explorations/x-feynman.md:322`, `docs/explorations/x-runnable.md:233`).

**Both are right, and together they show a limit of the diff.** The
wrong text is identical on both sides, so a drift diff scores it as
agreement. `slices.Contains(eff.Cav.Facet, facet)` has no wildcard
(`sap:protocol/cert/authorize.go:649`). The node agent signs concrete
facets (`config-server/nodeagent/agent.go:547`).

### C10. Which sap does the hub run?

- x-imports: the hub consumes `protocol/v0.1.1`; six module commits
  have landed since (`docs/explorations/x-imports.md:329`).
- Every other sap-reading artifact cites 9f064ec as if it were the
  hub's behaviour (for example x-attacker's renewal laundering,
  `docs/explorations/x-attacker.md:192`).

**No conflict in substance.** x-lowy's check holds for the hub's tag:
the non-comment diff `protocol/v0.1.1..9f064ec` of `renew.go`,
`authorize.go` and `envelope.go` is empty. Only `facethttp.Dialed`
changed behaviour (`sap:protocol/facethttp/facethttp.go:282`), and no
artifact relies on it. Line numbers in those files differ by a few
lines at the hub's tag.

## Joins: two halves in two artifacts

Two findings appear in no single artifact. Each needs a fact from one
artifact and a fact from another.

**J1. A hubkey thief reads every machine's secrets through hub-http.**
x-attacker establishes that a stolen hubkey mints any member cert with
any group, `admins` included (`docs/explorations/x-attacker.md:180`).
x-hickey establishes that hub-http serves `/config`
(`docs/explorations/x-hickey.md:37`). The recipe grants hub-http to
`admins` (`talos/mesh-policy-v3.yaml:94`), the route checks only the
group (`config-server/hubfacet.go:224`), and the composed config carries
a fresh boot token (`config-server/nodeenroll.go:55`), the per-UUID
recovery passphrase (`config-server/kms.go:183`) and, for the control
plane, the OS CA key (`config-server/bootstrap.go:418`). The scratch test
in "How this was verified" shows an `admins` member, minted by the live
Issuer, receiving a config with a boot token over hub-http without a
device-flow token. A thief's signature is the same bytes, so this is
reachable with K4 alone. I infer this; I did not run a stolen-key test.
This puts K3a's per-machine outputs inside K4's blast radius, which
x-attacker ranks separately. A boot token from hub-http plus K4's own
mints is also a second route to x-attacker's residual 1 (admission
without the seed).

**J2. Blocklisting does not reach an open node connection.** x-trace
found the per-connection decision and the 1 h bound
(`docs/explorations/x-trace.md:204`). x-attacker found the beat-interval
propagation (`docs/explorations/x-attacker.md:282`). Neither checked
which binaries set the bound. Only the gateway does (C6). Domain
model and agent comment both say "the gateway bounds stream lifetime",
so the code matches its own text; what does not hold is the reading
that a blocklist "takes effect" at the next beat.

## Claims that held under attack

Most claims survived. The ones I attacked hardest and could not break:

- x-mutate's headline: M22 survives `cert`, `conformance` and `clock`
  when re-run from scratch (V29).
- x-attacker's renewal laundering: `issuedByMe` accepts a cert whose
  issuer a presented speak-as maps to a principal the renewer speaks for
  (`sap:protocol/actor/renew.go:270`), and the lifetime is the held
  cert's own (V16).
- x-attacker's and x-failure's git rollback: nothing compares history
  (V21).
- x-secret-life's second-wallet overwrite (V41), read again line by
  line.
- x-failure's and x-invariants's warm-gate lock-out: the code has no
  path back in for an unwitnessed member once warm (V25). Reproduction
  still needs the iroh suite.
- x-quint's runway timing gaps (V27, the 6 h beat at
  `config-server/nodeagent/agent.go:80`).

## Five corrections most worth making

1. **x-attacker, K4 "Cannot … Touch K3"** (`docs/explorations/x-attacker.md:210`).
   Replace with: a hubkey holder cannot derive the master, but through
   a forged `admins` member at hub-http it obtains every declared
   machine's boot token, recovery passphrase and the control-plane
   secrets (J1). Re-rank the residuals with that in. The same fact
   corrects x-sequence's "every `/config` serve needs" an approval
   (`docs/explorations/x-sequence.md:473`).
2. **x-failure §4a** (`docs/explorations/x-failure.md:246`). Re-enrollment
   from the served config works only within an hour of the serve
   (`config-server/boottoken/boottoken.go:41`). After that the human act
   is a fresh serve: `nix run .#apply` over hub-http, or the device
   flow. The summary table's "re-enroll (machine: boot token)" changes
   with it.
3. **x-invariants, three enforcement cells** (`docs/explorations/x-invariants.md:71`,
   `docs/explorations/x-invariants.md:74`, `docs/explorations/x-invariants.md:166`).
   Drop `verification/quint/hub.qnt:92` and `verification/quint/enroll.qnt:107` as models of 1c and 1f; cite
   `sap:protocol/cert/authorize.go:588` for sap 2 instead of line 362.
   1f's strength becomes "convention".
4. **x-attacker K6 and x-trace hop 5** (`docs/explorations/x-attacker.md:282`,
   `docs/explorations/x-trace.md:199`). State that only the gateway
   bounds an admitted connection (`config-server/cmd/gateway/main.go:57`),
   and that a blocklist entry reaches open node connections only when
   they close (C6).
5. **x-feynman, the stream bullet** (`docs/explorations/x-feynman.md:272`).
   sap's stream check is `AdmitStream` → `VerifyChain`; `Authorize` is
   the talos membership profile kept in the reference
   (`sap:docs/spec/02-verification.md:253`).

## Surprises

- **The two largest findings were split across artifacts.** J1 and J2
  each need one artifact's threat fact and another's wiring fact. No
  single method was positioned to see them. A threat model that does
  not enumerate routes (x-attacker) and a route review that does not
  ask about threats (x-hickey) each missed J1.
- **Comment-as-fact was the commonest error.** V18 quotes
  `config-server/issuer/mintdevice.go:11`; V38 follows
  `docs/desired-state/invariants.md:29`; C8's quote is
  `config-server/gitsync.go:6`. In each case the code beside the comment
  had moved.
- **Citations that resolve can still be wrong.** The checker tests that
  a line exists. V22, V23 and V34 land on real lines that do not make
  the claim true: a different function, a removed feature's law, a doc
  comment.
- **Two CI-checked models guard removed code.** x-quint found it;
  x-invariants then counted those laws as enforcement. A model that
  `check.sh` runs green says nothing about code it no longer describes.
- **The artifacts agree far more than they disagree.** Of about 60
  claims checked, none of the 18 artifacts is wrong on its central
  claim. The disagreements are at the edges of each method.

## Open questions

- **Does iroh close an idle admitted connection?** If it does, J2's
  "never re-decided" is bounded by idle time in practice. Settled by
  reading the idle-timeout setting in `sap:iroh-transport/endpoint.go:137`'s
  options, or an iroh-tagged test that blocklists a peer holding an
  open apid connection.
- **Is hub-http `/config` for any `admins` member intended to carry
  recovery passphrases and boot tokens?** It is the documented path for
  `nix run .#apply` (`flake.nix:239`). The owner decides whether
  `admins` (every enrolled admin device, mintable by the hubkey) is the
  right bar for it.
- **A stolen-key run of J1.** I inferred that a thief's key behaves like
  the live Issuer's. A test that signs the member cert and grants with a
  key other than the Issuer's, under a speak-as from the same wallet,
  would settle it.
- **Not re-checked:** x-quint's `RENEW_ON_ROTATION` depth argument, x-byhand's
  RFC 8032 arithmetic, x-glossary-map's similarity ratios, x-imports's
  counts, x-lowy's commit counts and x-contrast's claims about the five
  other systems. Each is method output that a reader can re-run from the
  artifact.

## How this was verified

Read: all 18 artifacts in full, then every code line in the verdict
table and the contradictions, in this worktree at c48e31d and in
`~/git/sap` at 9f064ec.

Run, from `config-server/` unless noted:

- `go test -count=1 -run 'TestHubHTTPFacet|TestRelayAdmit' -v .` →
  `TestHubHTTPFacet`, `TestRelayAdmitColdWindow` (8 subtests),
  `TestRelayAdmitObserve`, `TestRelayAdmitterEnforceFlag` PASS.
- `go test -count=1 -run TestTokenNotBoundWithoutMAC ./deviceflow/` → ok.
- `go test -count=1 ./boottoken/ ./policy/` → ok.
- Scratch test for C3 and J1, in a copy of `config-server/` under
  `/tmp/swarm/x-factcheck.work/cs/xfactcheck_test.go`: the
  `TestHubHTTPFacet` admin path with `publicURL` set, asserting a
  `bt1.` token in the body. Output: `status=200 bootToken=true len=532`,
  PASS. The copied `talos/` (ciphertext only) was deleted afterwards;
  nothing was decrypted.
- M22 re-run, in a copy of sap's `protocol/`: one exact-string edit
  removing `a.verify(sa) &&` from `rootSpeakAs`, then
  `go test -count=1 ./cert/ ./conformance/ ./clock/` → all three `ok`
  (`/tmp/swarm/x-factcheck.work/m22.log`). The copy was deleted.
- `git --no-pager diff --no-ext-diff protocol/v0.1.1 9f064ec -- protocol/actor/renew.go protocol/cert/authorize.go protocol/envelope/envelope.go`,
  filtered to non-comment lines → empty.
- `git diff --stat a82bdbe c48e31d -- . ':!docs/explorations'` → empty.
- Searches: `rg 'Authorize\(' --type go -g '!*_test.go'` in sap;
  `rg 'RenewLifetime|RenewTTL'` over both trees; `rg ConnMaxAge config-server`;
  `rg DeviceIP config-server`; `rg buildRooted` in sap;
  `git check-ignore -v config-server/go.work` (exit 1).

Only read, not run: the warm-gate lock-out, the iroh-tagged paths, the
Quint models (none re-run), the stolen-key form of J1. No cluster,
network, secrets or `bd close`.
