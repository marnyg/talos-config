# The Quint models of both repos, explained by running them

> Method: run every model (`quint test`, `quint run` with small bounds), pull one simulated trace per model and narrate it, then map each law to the Go that mirrors it. Scope: talos-config `verification/quint/{hub,enroll,approval,runway,homeostat}.qnt` and sap `verification/quint/{authorize,clock,rotation}.qnt`. Read against talos-config a82bdbe and sap 9f064ec.

## Method

I ran the models; I did not reason about them from the prose alone. For each model:

1. `quint test` on its witness runs, and `quint run --invariant=invAll` at the bounds its
   `check.sh` uses (`verification/quint/check.sh:106`, `sap:verification/quint/check.sh:47`), or smaller.
2. One trace, obtained by asking the simulator to *violate* a story predicate (for example
   `not(v.dead)`): the first trace that reaches the story is printed. `--mbt` adds the action name
   and the nondeterministic picks to every state, and a 40-line script renders the ITF JSON as
   "step, action, picks, variables that changed". The traces below are that output, trimmed.
3. Mutation probes in scratch copies under `/tmp/swarm/x-quint.work/mut/`: flip one knob the
   model header names and see which law dies.
4. A grep of both Go trees for every law name, then reading the tests that name or mirror it.

What this shows: what each model's state is, which moves exist, which laws hold over random
executions at the stated depth, and that the documented residuals really are reachable.
A trace is a concrete witness. It is easier to check than prose.

What it cannot show: that a law holds exhaustively (that is `check.sh verify`, Apalache, which I
did not run per the brief); that the Go code implements the model (only the Go tests can, and
talos-config's models are not named by any Go test, see the mapping table); anything about
the composition of models (hub × approval × runway are separate state machines, none imports
another). Random simulation also misses deep stories: the clock rollback story needed a
restricted step relation (see clock) and runway's 30-day cliff is unreachable at depth 60.

## The eight models at a glance

| Model | Repo | What it is about | `quint test` | `quint run invAll` (my run) |
|---|---|---|---|---|
| hub | talos-config | seal lifecycle; hub memory dies with the process | no tests | ok, 300 × 30 steps |
| enroll | talos-config | device enrollment (ADR-0012) | no tests | ok, 300 × 30 |
| approval | talos-config | machine approval + boot token (ADR-0015) | 1 pass | ok, 300 × 30; residual violated |
| runway | talos-config | cert lifetimes vs. a sealed hub (ADR-0017/0018) | 4 pass | ok, 300 × 60 |
| homeostat | talos-config | one homeostat loop and its budget | 8 pass | ok, 500 × 30 |
| authorize | sap | `verifyChain` / `authorize` (ADR-0001..0004, 0010) | 10 pass (206 s) | ok, 100 × 2 |
| clock | sap | iat low-water mark vs. clock rollback (ADR-0019) | 2 pass | ok, 300 × 30 |
| rotation | sap | root rotation by guardian quorum (ADR-0010) | 4 pass | ok, 200 × 20; both residuals violated |

## hub — the seal lifecycle

**State** (`verification/quint/hub.qnt:17` to 20): `phase` (Sealed | Unsealed), `sessions`
(device-flow sessions and pending enrollments), `overlay` (an ephemeral policy overlay), `nextId`.

**Moves**: `unseal` (`verification/quint/hub.qnt:36`) only from Sealed and starts empty;
`deploy` (`verification/quint/hub.qnt:47`) has no guard, so a crash is possible in every state,
and it clears everything but `nextId`; `startSession`, `installOverlay`, `clearOverlay` need Unsealed.

**Laws**: a sealed hub holds no overlay (`verification/quint/hub.qnt:92`) and no sessions
(`verification/quint/hub.qnt:93`). In plain words: nothing ephemeral outlives a process.

**Trace** (seed 7, story `not(phase == Sealed and nextId >= 2)`):

```
 1 unseal                   phase = Unsealed
 2 installOverlay p=2       overlay = Overlay(2)
 3 installOverlay p=2       (no change: same overlay re-installed)
 4 startSession             sessions = {0}
 5 startSession             sessions = {0, 1}
 6 deploy                   overlay = NoOverlay, phase = Sealed, sessions = {}
```

The owner signs (1), installs an overlay (2–3), two devices open sessions (4–5), and fly
redeploys the hub (6). The new process is sealed and holds none of it. `nextId` stays at 2. It is
the only variable `deploy` keeps, so ids are never reused across processes.

The laws are close to true by construction: `deploy` and `unseal` both reset, and every action
that adds state requires Unsealed. To check that they are not vacuous I changed `deploy` in a
scratch copy to keep `sessions`. `invAll` then failed at once. So the laws do catch a forgetful
crash path, but only in the model. In Go the equivalent is that the state lives in process
memory: `hubManager.sealed()` is `current() == nil` (`config-server/hubseal.go:388`), and the
session store is a plain map (`config-server/session.go:45`).

## enroll — device enrollment

**State** (`verification/quint/enroll.qnt:26` to 30): `pending` (hub memory: challenges not yet
ratified), `certs` (held by devices), `issuedEver` (history), `now`, `nextNonce`.
`addrOf` is a fixed name→address map (`verification/quint/enroll.qnt:21`).

**Moves**: `challenge` records `{nonce, name}` (`verification/quint/enroll.qnt:41`); `mint`
consumes one pending entry and issues a cert with a fresh nondeterministic key
(`verification/quint/enroll.qnt:56`); `tick`; `redeploy` clears `pending` and nothing else
(`verification/quint/enroll.qnt:83`).

**Laws**: a nonce mints at most one cert (`verification/quint/enroll.qnt:101`); one name, one
address (`verification/quint/enroll.qnt:107`); `certs == issuedEver`, so a redeploy never drops a
device's cert (`verification/quint/enroll.qnt:113`).

**Trace** (seed 7, story "one name holds two certs with different keys"):

```
 1 challenge name=laptop    pending = {{laptop, nonce 0}}
 2 mint key=1               certs = {laptop/key1/addr12}
 3 challenge name=tv        pending = {{tv, nonce 1}}
 4 mint key=3               certs += tv/key3/addr11
 5 challenge name=laptop    pending = {{laptop, nonce 2}}
 6 mint key=3               certs += laptop/key3/addr12
```

The laptop enrolls, then the TV, then the laptop again with a new device-born key. The second
laptop cert carries the same address 12, which is `invAddrStable`. The trace also shows that
**both laptop certs stay in `certs`**. Nothing in the model supersedes the first one, and no law
reads `now` or `expiry`. This matches "revocation is expiry" (`docs/desired-state/domain-model.md:129`):
a re-enrolled device has two valid bindings until the old one runs out. The model does not
say this. It is just never forbidden.

Key 3 also appears on two different names (tv and laptop). The model draws keys from a pool of
four and never constrains them, so key reuse across names is allowed. That is harmless here.

## approval — machine approval and the boot token

**State** (`verification/quint/approval.qnt:57` to 69): `machines` (Blank | Approved | Member per
MAC), `approvals` (git), `approvalActs` and `decommissions` (history), `tokens` (in served
configs), `leaked` (attacker copies), `certs`, `issuedEver`, `seen` (the hub's volatile replay
guard), `epoch` (hub process generation), `redemptions`, `now`, `nextNonce`.

**Moves**: `approveMac` (`verification/quint/approval.qnt:90`), `decommissionMac`
(`verification/quint/approval.qnt:108`), `serveConfigTo` mints an HMAC token with a fresh nonce
and records nothing (`verification/quint/approval.qnt:125`), `forge`
(`verification/quint/approval.qnt:140`), `leak` (`verification/quint/approval.qnt:154`), `redeem`
checks not forged, inside TTL, still approved in git, not in `seen`
(`verification/quint/approval.qnt:172`), `wipeMac` (`verification/quint/approval.qnt:197`),
`redeploy` clears `seen` and bumps `epoch` (`verification/quint/approval.qnt:213`), `tick`.

**Laws** (`verification/quint/approval.qnt:235` to 264): one wallet act per machine lifetime;
a Member is approved; every redemption happened while approved; the cert's MAC is the token's;
no forged token redeems; no stale token redeems; one address per MAC; one redemption per
(token, hub process); a Member holds a cert and a wiped machine holds none.

The residual `residualTokenReplayAcrossRedeploy` (`verification/quint/approval.qnt:283`) says
"one redemption per token, ever". It is **expected to fail**, and `check.sh` checks that it does
(`verification/quint/check.sh:113`).

**Trace** (seed 7, the residual, 8 steps):

```
 1 approve mac=aa:aa        approvals = {aa:aa}, machines aa:aa -> Approved, approvalActs = 1
 2 serveConfig mac=aa:aa    tokens = {T}            T = {aa:aa, issuedAt 0, nonce 0, forged false}
 3 leak tk=T                leaked = {T}
 4 redeem key=1, tk=T       certs = {aa:aa/key1/addr20}, aa:aa -> Member, seen = {T}, epoch-0 redemption
 5 redeploy                 epoch = 1, seen = {}
 6 approve mac=bb:bb        (unrelated)
 7 redeem key=3, tk=T       certs += aa:aa/key3/addr20, seen = {T}, epoch-1 redemption
```

The owner approves a MAC (1). The machine boots and gets a config with token T (2). Someone
copies the config (3). The machine redeems T and becomes a Member with key 1 (4). The hub
redeploys inside T's TTL and forgets `seen` (5). The copy of T redeems again (7), now with key 3:
**the attacker holds a second member cert for aa:aa, at the same address**. The machine stays
Member, and every law in `invAll` still holds. The residual is the only thing that objects.
This is exactly the case ADR-0015 accepts. The model header records the ruling
(`verification/quint/approval.qnt:20`).

In Go the window is real and bounded. The token TTL is one hour (`config-server/boottoken/boottoken.go:41`)
and `Seen` is a per-process map (`config-server/boottoken/boottoken.go:135`). The test states the
residual in a comment: "a fresh Seen (redeploy) never knew it — the accepted residual"
(`config-server/boottoken/boottoken_test.go:66`). The Go redeem path has one guard the model
lacks: it refuses while the Issuer is sealed or nagging, *before* it burns the token
(`config-server/nodeenroll.go:126`). The model has no seal state, so a redeem in approval.qnt is
never a 503.

## runway — how long access survives a sealed hub

Time is in hours. `init` places the system anywhere in its renewal cycle
(`verification/quint/runway.qnt:208`), so boundary states are a few steps from the start.

**State** (`verification/quint/runway.qnt:155` to 172): clock `t`; hub process `proc` and its
`speakAsIssued` (the wallet's last unseal of this process); `lastServed`/`maxStarved`
(starvation); the member cert (`memberIssued`, `memberProc` = which process key signed it,
`memberSAExp` = the speak-as expiry its bundle carries); the invoke grant (`invokeIssued`,
`invokeSAExp`, `lastPoll`); reach-me-at; policy epochs in git, hub and caller; `reenrolled`
(human re-enrollments forced by expiry).

**Moves**: `tick` (`verification/quint/runway.qnt:244`) runs the member's beat iff the hub serves,
polls daily, and renews the member when it is old *or* signed by an earlier process (the
rotation trigger); `deploy` starts a new, sealed process (`verification/quint/runway.qnt:282`);
`unseal` (`verification/quint/runway.qnt:296`); `reenroll` is possible only for a member that
cannot renew (`verification/quint/runway.qnt:310`); `commitPolicy`.

**Laws** (`verification/quint/runway.qnt:342` to 399):

- `invRunway`: up to 6 days of starvation lose no access.
- `invLifetimesCoverWindow`: a static arithmetic check that every lifetime minus its refresh
  cadence covers the window, and that the nag stops serving at least 30 days before the speak-as dies.
- `invServedBeatKeepsRunway`: every served beat leaves the member at least 30 days.
- `invServedBeatRecovers`.
- `invReenrollOnlyAfterLongStarvation`: a human re-enrollment needs 30 days of starvation.
- `invEpochChain`: git ≥ hub ≥ caller.
- `invPolicyPropagates`: a policy change reaches callers within one poll of the hub serving.
- `invDeployBakesGit`.
- `invBundleSpeakAsConsistent`.

**Trace** (seed 7, story "the member cert is now signed by a process other than 0"):

```
 0 init s=true since=-56 memberAge=391 pollAge=10 saLeft=828
       proc = 1 (sealed), lastServed = -56, memberIssued = -447, memberProc = 0,
       memberSAExp = 772, speakAsIssued = -2936
 1 deploy                   proc = 2, speakAsIssued = -2880
 2 deploy                   proc = 3
 3 unseal                   speakAsIssued = 0, unsealedSince = 0
 4 tick                     t = 1, lastServed = 1, maxStarved = 57,
                            memberIssued = 1, memberProc = 3, memberSAExp = 2880,
                            invokeIssued = 1, invokeSAExp = 2880, lastPoll = 1
```

At t = 0 the hub has been sealed for 56 hours. The last beat was served by process 0, and
that beat left the member a cert 391 hours old. The hub redeploys twice (1–2). Each deploy is
a new key with no speak-as, so the hub is still sealed. The owner unseals process 3 (3). On the
next hour (4) the member's beat runs. Its cert is 448 hours old, below the 1080-hour renewal age,
but it was signed by process 0 ≠ 3. So the beat renews it under the new key and the
bundle now carries process 3's speak-as expiry, 2880 hours (120 days) out. That is finding 5's
"renew on rotation" (`verification/quint/runway.qnt:62`). `maxStarved` records the 57-hour outage.

The Go trigger is the same: `renewDue` renews when `c.Iss != hubID` or the cert is past half its
life (`config-server/nodeagent/agent.go:733`).

**Mutation probes** (each a one-line `sed` on a scratch copy, 1000 samples × 60 steps):

| Knob | Laws that died | Header claim |
|---|---|---|
| `RENEW_ON_ROTATION = false` | `invServedBeatKeepsRunway`; `rotationConvergesTest` fails at `verification/quint/runway.qnt:483` | "false ⇒ invRunway fails from init" (`verification/quint/runway.qnt:72`) — **not observed**, see Surprises |
| `BEAT_GRANT_LIFE = 7 * 24` | `invLifetimesCoverWindow`, `invServedBeatKeepsRunway`, `invReenrollOnlyAfterLongStarvation` | matches finding 8 (`verification/quint/runway.qnt:110`) |
| `NAG_SEALS = false` | all four I probed, incl. `invRunway` | matches finding 6 |

## homeostat — one loop and its budget

**State** (`verification/quint/homeostat.qnt:138` to 163): configuration fixed at init
(hysteresis `hyst`, `escAfter`, `tier`, `cost`); the loop (`x` in tenths, `band`, `prevBand`,
`acts`, `escalated`, `shadow`, `calls`, `excCalls`, `proposals`, `proposed`, `pending`, and the
ghosts `askedHere`/`asked`); the `budget`; `writer` (who wrote each ledger level last); `lastAct`.

**Moves**: `observeTo` moves x anywhere and applies `nextState`; returning to `in` forgets the
excursion and expires the act-once proposal (`verification/quint/homeostat.qnt:198`); `actWith`
gated by `canAct` (`verification/quint/homeostat.qnt:230`): a shadow act counts but calls nothing,
a propose-tier loop asks once, and a live act calls the effector and spends budget if it succeeded
(`verification/quint/homeostat.qnt:240`); `escalate` (`verification/quint/homeostat.qnt:275`);
`modelProposesShadowOff`; `decide` by the human (`verification/quint/homeostat.qnt:308`);
`shadowOn` (`verification/quint/homeostat.qnt:334`); `budgetTo`.

**Laws** (`verification/quint/homeostat.qnt:372` to 408), in plain words:

- The band follows `nextState`; `in` is re-entered only at x ≤ −h; breach is left only at x ≤ 1 − h.
- Acts and effector calls per excursion are capped at `escalate_after`, failed ones included.
- No act happens while escalated.
- A shadow loop calls nothing and asks nothing.
- No act pushes the budget to its edge, and while the budget is out only urgent acts run.
- An open act-once question belongs to this excursion; nothing approved stays pending in band.
- Only a human writes purpose.

**Trace** (seed 7, story `not(escalated and not(shadow))`):

```
 0 init h=1 e=1 t=ActInform c=4 x0=-11 b0=10   band In, shadow true, budget 10
 1 observe v=-10            x = -10 (still In)
 2 observe v=14             band = Breach, writer Regulate -> System
 3 modelProposesShadowOff   proposals = {ShadowOffP}, writer Adapt -> Model
 4 decideAny ShadowOffP yes proposals = {}, shadow = false
 5 budgetMoves b=-1         budget = -1
 6 observe v=3              band = Out  (3 <= 10 - 1: leaves Breach)
 7 act ok=true              acts = 1, calls = 1, excCalls = 1, budget = 3
 8 budgetMoves b=-4
 9 budgetMoves b=3
10 escalate                 escalated = true, proposals = {DiagnoseP}, asked = {DiagnoseP}
```

A new loop starts in shadow with `escalate_after = 1`. The reading jumps to a breach (2). A
model drafts "turn shadow off" (3), and the owner approves (4): the loop is live. The budget
drifts in comfort (5). The reading falls to 0.3 (6). With h = 0.1 that is below 1 − h, so breach
is left for `out`. Note that Breach → Out does not reset `acts`. One act-inform act succeeds and
costs 0.4 of budget (7). With one act and still no return to band, the loop escalates and raises
a diagnose question (10), because it is live. In shadow the same step would have asked nothing.

## clock — time as a trust input

**State** (`sap:verification/quint/clock.qnt:115` to 122): real time `t`, the verifier's `local`
clock (adversary-set), the low-water mark `lw`, `hs` (max honest iat seen), `liar` (a lying
rooted issuer fed the mark), `certs` issued, `seen`, `outcomes`.

**Moves**: `tick`; `rollback`/`rollforward` set `local` anywhere
(`sap:verification/quint/clock.qnt:151`); `issueHonest` (iat = t), `issueLying` (future iat),
`issueStranger` (no consent chain; iat 0, t or far future,
`sap:verification/quint/clock.qnt:180`); `presentCert` advances the mark for rooted certs only,
then judges `exp > max(local, lw)` (`sap:verification/quint/clock.qnt:128`,
`sap:verification/quint/clock.qnt:189`); `restart` forgets the mark.

**Laws** (`sap:verification/quint/clock.qnt:222` to 248):

- `lw` covers every honest iat seen.
- An accepted, truly expired cert died after every honest iat seen, so resurrection stays inside
  the starvation window.
- With a correct clock and no liar, the mark never rejects a live honest cert.
- Roll-forward can only deny.
- A stranger never moves the mark.
- A stranger is never accepted.

Random simulation over the full step relation did not reach the rollback story in 100 000
samples at depth 10. The story needs a specific nine-move order. I restricted the step relation
in a scratch module (`any { tick, issueHonest, rollback, present }`) and found it in under a second.

**Trace 1** (rollback caught; story "a truly expired cert that `local` calls live is rejected"):

```
 1 issueHonest              A = {iat 0, exp 3}
 3-5 tick ×3                t = 3, local = 3
 6 issueHonest              B = {iat 3, exp 6}
 7 present B                lw = 3, hs = 3, accepted
 8 rollback v=1             local = 1
 9 present A                rejected: exp 3 > max(local 1, lw 3) is false
```

Certificate A expires at 3. The verifier sees a fresh certificate B issued at 3, so its mark is 3.
NTP is spoofed back to 1, and A is presented. The local clock says A is live (3 > 1). The mark
says it is dead. Rejected.

**Trace 2** (resurrection inside the starvation window):

```
 1 issueHonest              A = {iat 0, exp 3}
 3 present A (t=1)          lw = 0, accepted
 4-6 tick; rollback v=0; tick   t = 3, local = 1
 7 present A (t=3)          accepted, although A is truly expired
```

Here the verifier never saw anything fresher than A (`hs = 0`), so nothing tells it that time
moved. `invResurrectionBounded` allows this (exp 3 > hs 0). That is the documented bound:
rollback can resurrect only what died after the newest honest evidence.

**Trace 3** (the liar residual, from the unrestricted model): a rooted issuer with a wrong clock
signs `{iat 6, exp 9}` at t = 0. Its presentation pushes `lw` to 6. A later honest live cert
`{iat 1, exp 4}` is rejected at t = 1. This is the accepted denial in
`sap:verification/quint/clock.qnt:43`, and the reason `invHonestCorrectClockAccepted` excludes
histories with a liar.

## rotation — root rotation by guardian quorum

**State** (`sap:verification/quint/rotation.qnt:163` to 174): `pin` (epoch-0 policy), `thief`
(keys it holds), the honest tip and epoch, all signed `rots`, `seen` (verifying rotations shown to
the verifier, volatile), the cached view `v = view(pin, seen)`, ghost `everDead`, outcomes.

**The verifier's rule** is three pure defs: `verifies` is k distinct guardians of `prev`, with
`exp` deliberately unread (`sap:verification/quint/rotation.qnt:127`); `view` folds the chain from
the pin one epoch at a time, where more than one distinct `next` is death
(`sap:verification/quint/rotation.qnt:138`); `admits` accepts a delegation only from the current
policy's root (`sap:verification/quint/rotation.qnt:158`).

**Moves**: `signHonest` from the tip with every honest guardian
(`sap:verification/quint/rotation.qnt:202`); `signThief` from any prev, its own inventions
included (`sap:verification/quint/rotation.qnt:220`); `showRotation`
(`sap:verification/quint/rotation.qnt:233`); `presentDelegation`; `restart` keeps only the pin.

**Laws** (`sap:verification/quint/rotation.qnt:276` to 320):

- A thief below k never moves the view off honest policies.
- The epoch is monotone.
- The view is a chain rooted at the pin.
- Equivocation on the chain kills.
- Death needs a rooted pair (the finding).
- Dead accepts nothing.
- The old root dies on advance.
- An expired rotation still proves.
- Shown the honest chain, the view reaches the honest tip.

**Trace 1** (seed 7, story `not(v.dead)`; the thief holds the stolen root 1 and guardians 2, 3, which is k = 2 of P0):

```
 0 init n=2                 thief = {1, 2, 3}, pin = P0, v = {epoch 0, policy P0}
 1 signHonest nx=PB         honest rotation H = {epoch 1, P0 -> PB, signers {4, 5}}
 2 restart ; 3 tick
 4 present H                v = {epoch 1, policy PB}
 5 signThief e=1 P0 -> PA, signers {2, 3}
 6 present thief's         v = {dead, epoch 0, policy P0}, everDead = true
```

The honest guardians rotate P0 → PB and the verifier advances (4). The thief also holds a quorum
of P0 and signs a competing P0 → PA at the same epoch (5). Once shown both (6), the verifier
declares the identity dead. This is pin 2 working as designed: capture becomes a kill switch,
not a takeover.

**Trace 2** (the pin-1 residual `residualTruncatedHistory`, `sap:verification/quint/rotation.qnt:339`):
a thief holding only root 1. The honest set rotates P0 → PB → PA, both with root 6. The
verifier is never shown those rotations and accepts a delegation signed by root 1
(`accepted: true, curRoot 1, honestRoot 6`). A verifier that is not shown the rotation
still trusts the stolen root. `check.sh` asserts this stays violated
(`sap:verification/quint/check.sh:54`). The Go `Pin` says the same
(`sap:protocol/cert/rotation.go:293`).

## authorize — the per-connect check and the N-link chain verifier

This model is not a process. Each `step` regenerates a whole scenario: R's consents, `held`
speak-as, `pins`, the caller's bundle and chain, one attenuated twin
(`sap:verification/quint/authorize.qnt:637` to 657). The laws judge two pure functions,
`verifyChain` (`sap:verification/quint/authorize.qnt:540`) and `authorize`
(`sap:verification/quint/authorize.qnt:568`), with signers attributed through `resolve`
(`sap:verification/quint/authorize.qnt:386`). There are 47 laws in `invAll`
(`sap:verification/quint/authorize.qnt:1812`), grouped in the header as receiver-rooted, monotone
under attenuation, fail-closed, identity from member only, issuer-scoped groups, blocklist,
speak-as bounds, and the chain rules 1–4 (`sap:verification/quint/authorize.qnt:92`).

**Trace** (seed 7, story `chainAccepted`, two states):

```
 0 init      chain = [LINK1 iss HUB_A aud OWNER2, LINK2 iss HUB_B aud CALLER delegable false]
             chainSpeakAs = {OWNER1->HUB_A, OWNER2->HUB_B, CALLER->CALLER_HOT}  (verbs {Invoke})
             consents = {R -> OWNER1, Invoke, target {R}}, signer = CALLER_HOT   ⇒ accepted
 1 genNear   faults cf1=FHubANoSpeakAs, cf2=FDropLink1, f1=FConsentTargetOtherR; cverb = Publish
             chain = [HUB_B -> CALLER, can Publish]; chainSpeakAs = {OWNER2->HUB_B, CALLER->CALLER_HOT} (Publish)
             consents = {R->OWNER1 Invoke target {OTHER_R}, R->OWNER1 Publish target {OTHER_R},
                         R->OWNER2 Invoke target {R}}                                   ⇒ rejected
```

State 0 is the hand-built happy path (`sap:verification/quint/authorize.qnt:692`). R prepends
its own consent to OWNER1. Link 1 is signed by HUB_A, which OWNER1 vouches for. Link 2 is
signed by HUB_B, which OWNER2 vouches for, and link 1 named OWNER2. The presenter CALLER_HOT
speaks as CALLER, the last `aud`. Accepted.

In state 1 the boundary generator (`sap:verification/quint/authorize.qnt:1242`) injected faults.
The receiver now expects `publish`. The only link is signed by HUB_B, which resolves to OWNER2
through a `publish` speak-as. R's consent to OWNER2 carries `invoke`, and its `publish` consent
names OWNER1 and targets OTHER_R. My reading is that no consent roots the chain (rule 1: the
root's `can` must equal the expected verb), so the verdict set is empty. I infer that from the
rules; the trace shows only the rejection.

Over 500 one-step traces, quint reported `chainAccepted` witnessed in 47 (9.4 %). Without
`genNear` the accept rate would be near zero. The Go port says pure-random bundles accept
with probability ~2^-15 (`sap:protocol/cert/authorize_laws_test.go:17`).

## Model law → Go that mirrors it

"Named" means the Go test cites the law by name. "Behaviour" means I matched the law to a test
by reading it; no Go line names the law.

### sap (named, 1:1 ports)

| Model | Laws | Go |
|---|---|---|
| authorize | all 47 in `invAll`, plus `invTrivialPinsPreserveVerdicts` | `sap:protocol/cert/authorize_laws_test.go:13` claims "every inv* in its invAll"; connection-level laws are checked at `sap:protocol/cert/authorize_laws_test.go:721` onward, chain laws from `sap:protocol/cert/authorize_chain_laws_test.go:456`, speak-as laws in `sap:protocol/cert/authorize_speakas_test.go:146`, pin laws in `sap:protocol/cert/authorize_pin_test.go:395`. My grep found every law name at least once in Go. |
| authorize | vacuity guard | `TestGenNearReachesAccept` (`sap:protocol/cert/authorize_laws_test.go:593`) |
| clock | four laws on the bare mark | `TestClockLaws` / `checkClockLaws` (`sap:protocol/clock/mark_test.go:54`, `sap:protocol/clock/mark_test.go:117`) |
| clock | all six end to end through `cert.Authorize` | `sap:protocol/clock/rooted_laws_test.go:327` (stranger never advances) to `sap:protocol/clock/rooted_laws_test.go:428`; stranger witness `sap:protocol/clock/rooted_laws_test.go:445` |
| clock | `rollbackCaughtTest` | `TestRollbackCaught` (`sap:protocol/clock/mark_test.go:148`) |
| rotation | `invRootedAdvance`, `invEquivocationKills` ⇔ `invDeadOnlyByRootedEquivocation` | `TestPinViewLaws` (`sap:protocol/cert/rotation_test.go:418`) |
| rotation | `invEquivocationKills` after advance; `invDeadAcceptsNothing` | `sap:protocol/cert/rotation_test.go:283`, `sap:protocol/cert/rotation_test.go:306` |
| rotation | the finding (unrooted pair kills nothing) | `sap:protocol/cert/rotation_test.go:347` |
| rotation | `invOldRootDiesOnAdvance` | `TestPinHappyAdvance` (`sap:protocol/cert/rotation_test.go:190`) |
| rotation | `invExpiredRotationStillProves` | `sap:protocol/cert/rotation_test.go:394` |
| rotation | `invThiefNeverAdvances` | **no named counterpart**; nearest is `TestRotationAssembleRejects` (below-k signatures, `sap:protocol/cert/rotation_test.go:142`) |
| rotation | `invHonestChainReaches`, `invMonotone` | **no test names them** (`invMonotone` is cited on `View`, `sap:protocol/cert/rotation.go:365`); order-independence in `TestPinOutOfOrderConverges` (`sap:protocol/cert/rotation_test.go:261`) is related |
| rotation | both residuals | documented on `Pin`, not tested (`sap:protocol/cert/rotation.go:294`) |

### talos-config (behaviour only: no Go line names any of these laws)

| Model law | Mirroring Go |
|---|---|
| hub `invOverlayNeedsUnseal` | **none**: the overlay is gone (see Surprises) |
| hub `invSessionsNeedUnseal` | by construction (in-memory map, `config-server/session.go:45`); `TestConfigRefusedWhileSealed` (`config-server/hubseal_test.go:397`) covers "sealed serves nothing" |
| enroll `invNonceSingleUse` | `config-server/deviceenroll_test.go:175` (approval nonce redeemed twice → 403); login nonce `config-server/session_test.go:21` |
| enroll `invAddrStable` | **none**: no address derivation exists any more (see Surprises) |
| enroll `invCertsSurviveRedeploy` | **none**: a property of devices, not of hub code |
| approval `invRedeemedWhileApproved`, `invMemberWasApproved` | git re-check at redeem `config-server/nodeenroll.go:110`; test `config-server/nodeenroll_test.go:149` |
| approval `invNoForgedRedeem` | `config-server/nodeenroll_test.go:144`, `config-server/boottoken/boottoken_test.go:42` |
| approval `invTokenTTL` | `config-server/boottoken/boottoken_test.go:27` |
| approval `invSingleUsePerEpoch` | `config-server/nodeenroll_test.go:140`, `config-server/boottoken/boottoken_test.go:55` |
| approval `residualTokenReplayAcrossRedeploy` | stated as accepted at `config-server/boottoken/boottoken_test.go:66` |
| approval fresh nonce per serve (header minor finding) | `config-server/boottoken/boottoken_test.go:37`, `config-server/nodeenroll_test.go:158` |
| approval `invOneApprovalPerMachine`, `invTokenMacBound`, `invAddrStable`, `invMemberHoldsCert` | **none found** |
| runway `invLifetimesCoverWindow` constants | `config-server/issuer/issuer.go:54` (120 d), `config-server/issuer/issuer.go:56` (90 d), `config-server/issuer/issuer.go:70` (beat grant = member), `config-server/issuer/issuer.go:75` (nag 30 d); `config-server/policy/policy.go:49` (7 d grant) |
| runway nag seals (`NAG_SEALS`) | `Serving` returns `ErrNag` (`config-server/issuer/issuer.go:385`); `TestNagWindowSealsAndReUnsealIsFresh` (`config-server/issuer/issuer_test.go:534`) |
| runway renew on rotation, finding 8 | `renewDue` (`config-server/nodeagent/agent.go:733`); `TestRenewAcrossIssuerRotation` (`config-server/issuer/issuer_test.go:602`) |
| runway sealed hub holds no authority | `TestSealedHoldsNoAuthority` (`config-server/issuer/issuer_test.go:133`) |
| runway `invRunway`, `invServedBeatKeepsRunway`, `invReenrollOnlyAfterLongStarvation`, epoch laws | **none**: dynamic laws with no Go simulation |
| homeostat band laws | `NextState` (`homeostat/model/model.go:228`) is the transcribed function; `homeostat/model/model_test.go:38`, `homeostat/model/model_test.go:58`, `homeostat/engine/rulings_test.go:55` |
| homeostat `invCallsBounded` (failed acts count) | `homeostat/engine/rulings_test.go:23` |
| homeostat `invActsBounded`, `invNoActWhileEscalated` | `TestEscalationStopsActs` (`homeostat/engine/engine_test.go:374`) |
| homeostat `invShadowCallsNothing`, `invShadowAsksNothing` | `homeostat/engine/engine_test.go:209` |
| homeostat `invBudgetNeverPushedPastViable`, `invBudgetTriage` | `TestBudgetRefusalAndTheSoftRule` (`homeostat/engine/engine_test.go:342`) |
| homeostat `invActOnceIsCurrent`, `invPendingOnlyOut` | `homeostat/engine/rulings_test.go:73`; one-ask `homeostat/engine/engine_test.go:278` |
| homeostat `invPurposeOnlyByHuman` | ledger refuses purpose appends / zero-human decrees (`homeostat/ledger/ledger_test.go:187`, `homeostat/ledger/ledger_test.go:232`) |

## Surprises

1. **`RENEW_ON_ROTATION=false` does not break `invRunway` at checkable depth.** The header says
   "false ⇒ invRunway fails from init" (`verification/quint/runway.qnt:72`). In 9 000 samples × 60
   steps over three seeds, `invRunway` held. `invServedBeatKeepsRunway` died instead. The arithmetic
   agrees: `init` gives the member's speak-as expiry at least `NAG` hours after the last served beat
   (`verification/quint/runway.qnt:213`), so `memberValid` cannot fail before ~552 ticks.
   That is far past simulation depth 60 and verify depth 10. The claim at
   `verification/quint/runway.qnt:121` ("⇒ invAll violated") holds.
2. **Renewal age: ⅔ or ½.** The model renews the member at ⅔ life
   (`verification/quint/runway.qnt:124`), as does the glossary (`docs/desired-state/domain-model.md:562`).
   The agent renews both Kit certs at ½ (`config-server/nodeagent/agent.go:733`), and so does
   another glossary line (`docs/desired-state/domain-model.md:810`). The model's effective renewal
   age is `min(⅔·90 d, ½·90 d)` = 45 d through the beat grant (`verification/quint/runway.qnt:152`),
   which matches the code only by way of finding 8. `MEMBER_RUNWAY` is still computed from 60 d
   (`verification/quint/runway.qnt:144`). That is conservative, not wrong.
3. **The poll cadence is 24 h in the model and 6 h in the code** (`verification/quint/runway.qnt:131`
   vs `config-server/nodeagent/agent.go:80`). The 6-day promise is the 24 h worst case. I infer
   the real invoke runway is 7 d − 6 h.
4. **Two models guard an address function that no longer exists.** `addrOf` and `invAddrStable`
   in enroll and approval (`verification/quint/enroll.qnt:21`, `verification/quint/approval.qnt:48`)
   encode `DeviceIP`/`MachineIP`. The domain model says those "went with nebula"
   (`docs/desired-state/domain-model.md:106`). Invariant 1 still says addresses derive from the name
   or MAC (`docs/desired-state/invariants.md:30`). The nearest live analogue is the name the hub
   puts in the member cert, `machines.DNSName(mac, m)` (`config-server/nodeenroll.go:135`).
5. **hub.qnt models a removed feature.** `overlay` (`verification/quint/hub.qnt:19`) is ADR-0014's
   policy overlay, which "went earlier (`ri3b`)" (`docs/desired-state/domain-model.md:315`). Another
   paragraph still lists it as hub state (`docs/desired-state/domain-model.md:360`).
6. **homeostat does not model R13.** The Go engine expires undecided act-once questions and drops
   pending approvals on any shadow change (`homeostat/engine/rulings_test.go:224`,
   `homeostat/engine/engine.go:426`). The model's `shadowOn` keeps both
   (`verification/quint/homeostat.qnt:334`). The simulator found, in 12 steps: live → breach →
   act-once asked → `shadowOn` → owner approves → `pending = true` while in shadow. No law objects.
   The model is looser than the code, so the code does not violate it. But the model no longer
   specifies that ruling.
7. **No talos-config law is named in Go.** Every authorize and clock law appears by name in a
   Go test, and so do six of rotation's nine (`invMonotone` only in a code comment,
   `sap:protocol/cert/rotation.go:365`). For the five talos-config models the count is
   zero, so their link to code is by reading only.
8. **A dead rotation view reports the pre-equivocation state.** The `invMonotone` comment says
   "a dead view reports the epoch of the equivocation" (`sap:verification/quint/rotation.qnt:279`).
   In trace 1 the equivocation is at epoch 1 and the dead view says epoch 0, policy P0, trail empty.
   The fold stops before the bad epoch (`sap:verification/quint/rotation.qnt:146`). Whether "epoch of
   the equivocation" means its `prev` epoch is a wording question.
9. **Environment.** The brief said `quint` 0.30.0 was on PATH. It was not. I used
   `/nix/store/…-quint-0.30.0/bin/quint` directly. `quint test authorize.qnt` takes 206 s, far
   above the 60 s budget per call, so I ran it in the background.

## Open questions

- Does `invRunway` fail under `RENEW_ON_ROTATION=false` at any depth that `check.sh verify` reaches?
  By my arithmetic it does not. A run of `rotationConvergesTest` extended to the cliff, or Apalache
  at depth ≥ 560, would settle it. If not, the header at `verification/quint/runway.qnt:72` should
  name `invServedBeatKeepsRunway`.
- Is the R13 gap in homeostat.qnt deliberate abstraction or drift? Its last edit brought it to
  "R1–R4" only. The owner's ruling on whether the model must cover R13 would settle it.
- Should `invAddrStable` be re-read as "one name per MAC/name" and the `addrOf` map renamed, or
  dropped? This depends on how invariant 1's wording is resolved.
- What exactly does quint's `--witnesses` count when `init` already satisfies the predicate?
  `chainAccepted` holds at `init`, yet only 9.4 % of traces were reported as witnessing it. I
  did not dig into quint's semantics.
- Approval and hub are separate models. Their composition (redeem while sealed → 503 without
  burning the token, `config-server/nodeenroll.go:126`) is unmodelled. A combined model would
  show whether a seal during a TTL window changes the residual.

## How this was verified

Run (quint 0.30.0, scratch under `/tmp/swarm/x-quint.work/`, copies of the models; no `verify`):

```
quint test {approval,runway,homeostat}.qnt                 1 + 4 + 8 passing
quint test {clock,rotation,authorize}.qnt                  2 + 4 + 10 passing (authorize 206 s)
quint run --invariant=invAll --seed=1 hub|enroll|approval  [ok] 300 × 30
quint run --invariant=invAll --seed=1 homeostat            [ok] 500 × 30
quint run --invariant=invAll --seed=1 runway               [ok] 300 × 60
quint run --invariant=invAll clock / rotation / authorize  [ok] 300×30 / 200×20 / 100×2
quint run --invariant=residualTokenReplayAcrossRedeploy    [violation] (expected)
quint run --invariant=residualDeadStaysDead / residualTruncatedHistory  [violation] (expected)
quint run --mbt --out-itf=… --invariant='<story>'          the traces above
quint run --main=clockStory --step=storyStep …             clock traces 1–2 (restricted step)
mutants: hub deploy keeps sessions; runway RENEW_ON_ROTATION / BEAT_GRANT_LIFE / NAG_SEALS
```

Go, to confirm the mirrors are green today:

```
sap/protocol:   go test -count=1 ./cert/ ./clock/                            ok (29 s, 3 s)
config-server:  go test -count=1 ./boottoken/ ./issuer/ ./enroll/            ok
config-server:  go test -run 'TestNodeBootEnroll|TestMeshEnrollRejects|TestNonceSingleUse|TestConfigRefusedWhileSealed' .  ok
homeostat:      go test -count=1 ./model/ ./engine/ ./ledger/                ok
```

Only read, not run: the ADRs and glossary lines cited above; the authorize laws beyond those
named in the trace; `check.sh verify` depths and timings in both `check.sh` headers.
