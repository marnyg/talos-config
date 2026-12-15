// homeostat.qnt — one homeostat loop and the budget its acts cost
// (talos-config-geon.6; homeostat/docs/desired-state/, ADR-0001 there).
//
// Design level: ONE loop, ONE budget loop, ONE grant. The excursion x
// is an integer in TENTHS (x <= 0 in comfort, x >= 10 at a breach) and
// jumps anywhere between observations — any sequence of readings. The
// budget is the budget loop's own excursion, also in tenths. Cooldown,
// context rules, estimation, several loops competing for a budget and
// the model client are out of scope: an act is simply ENABLED whenever
// the engine semantics would admit it.
//
// What the Go code must keep (homeostat/model: NextState, Urgency,
// State.Apply; the engine's "what a tick does"):
//   invNoFlap / invReenterInOnlyBelowH / invNoBreachFlap /
//   invBandAgreesWithX
//             hysteresis at both edges (domain model step 4, NextState)
//   invActsBounded / invCallsBounded / invNoActWhileEscalated
//                                             invariant 10
//   invShadowCallsNothing / invShadowAsksNothing
//                                             invariants 9 + effector
//   invBudgetNeverPushedPastViable            invariant 8
//   invBudgetTriage                           engine step 6
//   invActOnceIsCurrent / invPendingOnlyOut   a yes is for one excursion
//   invPurposeOnlyByHuman                     invariant 2
//
// `nextState` transcribes model.NextState case for case; the band laws
// restate it declaratively so a change to either is caught.
//
// RESOLVED (rulings of 2026-12-15, talos-config-geon.19). The first
// version of this model found four places where the Go contract was
// wrong. What was found, and what was ruled:
//
// FINDING 1 (shadow did not show escalation). reduce.go counted
// Runtime.Acts only for non-shadow acts, so a shadow loop would-have-
// acted forever where the live loop stops and asks (invariant 9: shown
// what it would have done). RULED (R1): every `acted` counts, shadow
// included; a shadow loop escalates but raises NO diagnose proposal
// (invShadowAsksNothing); loop.shadow turning off resets acts,
// escalated and proposed — going live is a fresh start
// (shadowThenLiveTest).
//
// FINDING 2 (a failing effector never escalated). reduce.go also
// skipped `acted` with Err, so an effector failing every time was
// retried on every cooldown with no limit (invariant 10). RULED (R1):
// failed acts count. Modelled: an act's effector call nondeterministically
// fails; a failed act counts, calls the effector, consumes no budget
// (invCallsBounded, failingEscalatesTest). Only the tell after an
// act-inform act (Acted.Inform) does not count; the model folds that
// tell into its act.
//
// FINDING 3 (no hysteresis at the breach edge). NextState went Breach
// -> Out for any 0 < x < 1, so a variable hovering at its viability
// edge flapped band.breach. RULED (R2): from Breach the state stays
// Breach until x <= 1 - h (invNoBreachFlap, breachEdgeHoldsTest).
//
// FINDING 4 (a stale act-once approval). Nothing expired an act-once
// proposal at band.in, and Apply accepted act.once for a loop in its
// band, so a yes given for one excursion fired in the next. RULED (R3):
// Apply refuses act.once for a loop that is `in`, and the engine
// appends proposal.expired for the loop's undecided act-once proposals
// at band.in (invActOnceIsCurrent, invPendingOnlyOut,
// actOnceExpiresTest). R4 (an act's identity is its acted seq; the
// effector's outcome follows) is below this model's abstraction: an act
// is one atomic step here.
//
// Calls made here (a human may revisit): raising an act-once proposal
// is NOT an act (it is `proposed`, adapt level, and calls no
// effector); carrying out the approved act.once IS one. A shadow act
// is gated by the budget like a live one but consumes nothing — it
// sent nothing; neither does a failed act. "Pass its viability edge"
// is read as "reach x >= 1": a budget may be left at most one tenth
// below the edge.
//
// Mutation check (2026-12-15, quint 0.30.0, `quint run --invariant=<law>
// --max-samples=2000 --max-steps=30`): each change below, applied
// alone, produced a [violation] of the law named; reverted, invAll
// passes.
//   invNoFlap                   observeTo: band' = nextState(band, v, 0)
//   invReenterInOnlyBelowH      nextState: `x <= -hyst` -> `x <= 0`
//   invNoBreachFlap             nextState: drop the `prev == Breach` line
//   invBandAgreesWithX          nextState: `x >= BREACH` -> `x > BREACH`
//   invActsBounded              canAct: drop `acts < escAfter`
//   invCallsBounded             actWith (live): a failed act does not
//                               count (`acts' = if (ok) acts + 1 else acts`)
//   invNoActWhileEscalated      TWO lines: canAct drops `not(escalated)`
//                               AND escalate sets acts' = 0
//   invShadowCallsNothing       actWith (shadow): calls' = calls + 1
//   invShadowAsksNothing        escalate: `diag = Set(DiagnoseP)` always
//   invBudgetNeverPushedPastViable  canAct: `budget + cost < BVIABLE` -> `<=`
//   invBudgetTriage             canAct: drop the triage line
//   invActOnceIsCurrent         observeTo: keep ActOnceP open at band.in
//   invPendingOnlyOut           observeTo: keep pending at band.in
//   invPurposeOnlyByHuman       actWith (propose tier): pending' = true and
//                               writer.set(Purpose, System) — auto-approve
// invNoActWhileEscalated has no one-line mutant: either change alone
// survives, because `acts < escAfter` already stops a loop whose count
// reached escalate_after, and the count resets only at band.in (or
// going live), which also clears `escalated`. So the stop rests on the
// COUNT; `escalated` is a second lock. The Go engine must not reset
// Runtime.Acts anywhere else (reduce.go keeps it across breach -> out).
//
// Check:
//   quint test   homeostat.qnt
//   quint run    --invariant=invAll --max-steps=30 homeostat.qnt
//   quint verify --invariant=invAll --max-steps=15 homeostat.qnt   # ~135 s
module homeostat {
  pure val BREACH = 10                 // x >= 1, in tenths
  pure val BVIABLE = 10                // the budget's viability edge, in tenths
  pure val TRIAGE = 5                  // while a budget is out: only x >= 0.5
  pure val XS = (-15).to(15)           // excursions a reading may yield
  pure val BS = (-10).to(12)           // budget levels other consumers may leave

  type BandState = In | Out | Breach
  type Tier = Remind | Propose | ActInform | ActSilent
  type Level = Purpose | Adapt | Regulate
  type Actor = Human | System | Model | Nobody
  type Kind = ActOnceP | DiagnoseP | ShadowOffP    // proposal kinds

  // A transcription of model.NextState (same case order).
  pure def nextState(prev: BandState, x: int, hyst: int): BandState =
    if (x >= BREACH) Breach
    else if (prev == Breach and x > BREACH - hyst) Breach
    else if (x > 0) Out
    else if (x <= -hyst) In
    else if (prev == In) In
    else Out

  // model.Urgency with weight 1, in hundredths. Used by the arbiter's
  // ordering only, which a single loop does not exercise; kept so the
  // witnesses can show a loop still `out` at urgency 0 (the
  // hysteresis zone), where canAct still admits it.
  pure def urgency(x: int): int = if (x <= 0) 0 else x * x

  type LastAct = { did: bool, x: int, band: BandState, budgetBefore: int, escalatedBefore: bool }
  pure val NOACT = { did: false, x: 0, band: In, budgetBefore: 0, escalatedBefore: false }

  // configuration, fixed at init (loop.set by the human)
  var hyst: int                       // band.hysteresis in tenths, [0, 10)
  var escAfter: int                   // escalate_after
  var tier: Tier
  var cost: int                       // the grant's cost to the budget, tenths

  // the loop
  var x: int
  var band: BandState
  var prevBand: BandState             // band before the last step (history)
  var acts: int                       // Runtime.Acts: shadow and failed included
  var escalated: bool
  var shadow: bool
  var calls: int                      // effector calls since shadow last turned on
  var excCalls: int                   // effector calls in this (live) excursion
  var proposals: Set[Kind]            // open proposals
  var proposed: bool                  // Runtime.Proposed: asked this excursion
  var pending: bool                   // an approved act.once not yet carried out
  var askedHere: bool                 // (ghost) the open act-once was raised this excursion
  var asked: Set[Kind]                // (ghost) proposals the engine raised this step

  // the budget loop
  var budget: int

  // the ledger, abstracted to who wrote each level last
  var writer: Level -> Actor
  var lastAct: LastAct                // the act the last step took, if any

  action initWith(h: int, e: int, t: Tier, c: int, x0: int, b0: int): bool = all {
    hyst' = h, escAfter' = e, tier' = t, cost' = c,
    x' = x0,
    band' = nextState(In, x0, h),
    prevBand' = In,
    acts' = 0,
    escalated' = false,
    shadow' = true,                   // invariant 9: a new loop starts in shadow
    calls' = 0,
    excCalls' = 0,
    proposals' = Set(),
    proposed' = false,
    pending' = false,
    askedHere' = false,
    asked' = Set(),
    budget' = b0,
    writer' = Map(Purpose -> Human, Adapt -> Nobody, Regulate -> Nobody),
    lastAct' = NOACT,
  }
  action init = {
    nondet h = 0.to(9).oneOf()
    nondet e = 1.to(3).oneOf()
    nondet t = Set(Remind, Propose, ActInform, ActSilent).oneOf()
    nondet c = 1.to(4).oneOf()
    nondet x0 = XS.oneOf()
    nondet b0 = BS.oneOf()
    initWith(h, e, t, c, x0, b0)
  }

  // Sense + band state: a reading moves x anywhere; hysteresis decides
  // the band. Leaving `in` starts an excursion; returning to `in` ends
  // it and forgets everything about it (State.Apply on band.in) — and
  // expires its act-once proposal (R3: the engine's proposal.expired).
  action observeTo(v: int): bool = {
    val nb = nextState(band, v, hyst)
    val back = band != In and nb == In
    val fresh = back or (band == In and nb != In)
    all {
      x' = v,
      band' = nb,
      prevBand' = band,
      acts' = if (fresh) 0 else acts,
      excCalls' = if (fresh) 0 else excCalls,
      escalated' = if (back) false else escalated,
      proposed' = if (back) false else proposed,
      pending' = if (back) false else pending,
      proposals' = if (back) proposals.exclude(Set(ActOnceP)) else proposals,
      askedHere' = if (back) false else askedHere,
      writer' = if (nb != band) writer.set(Regulate, System)
                    .set(Adapt, if (back and proposals.contains(ActOnceP)) System else writer.get(Adapt))
                else writer,
      lastAct' = NOACT, asked' = Set(),
      hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
      shadow' = shadow, calls' = calls, budget' = budget,
    }
  }
  action observe = {
    nondet v = XS.oneOf()
    observeTo(v)
  }

  // Arbitrate + act, for the one loop. Admitted (canAct) only while
  // out, not escalated, short of escalate_after, the budget not pushed
  // to its edge, and — while the budget is out of comfort — only for
  // x >= 0.5 or a breach.
  val canAct = and {
    band != In,
    not(escalated),
    acts < escAfter,
    budget + cost < BVIABLE,
    budget <= 0 or x >= TRIAGE or band == Breach,
    // a propose-tier loop asks once per excursion
    not(not(shadow) and tier == Propose and not(pending) and proposed),
  }
  // ok: whether the effector call succeeds (a live act only).
  action actWith(ok: bool): bool = {
   val la = { did: true, x: x, band: band, budgetBefore: budget, escalatedBefore: escalated }
   all {
    canAct,
    if (shadow) all {
      // would-have-acted: `acted` with shadow true, nothing else; it
      // counts (R1), so the shadow trace is bounded like a live one.
      acts' = acts + 1, calls' = calls, excCalls' = excCalls, budget' = budget,
      proposals' = proposals, proposed' = proposed, pending' = pending, askedHere' = askedHere,
      writer' = writer.set(Regulate, System), lastAct' = la, asked' = Set(),
    } else if (tier == Propose and not(pending)) all {
      // propose: ask once per excursion (canAct); not an act.
      acts' = acts, calls' = calls, excCalls' = excCalls, budget' = budget,
      proposals' = proposals.union(Set(ActOnceP)), proposed' = true, pending' = pending, askedHere' = true,
      writer' = writer.set(Adapt, System), lastAct' = NOACT, asked' = Set(ActOnceP),
    } else all {
      // remind / act-inform / act-silent, or the approved act.once:
      // one effector call; a failed one counts (R1) and costs nothing.
      acts' = acts + 1, calls' = calls + 1, excCalls' = excCalls + 1,
      budget' = if (ok) budget + cost else budget,
      proposals' = proposals, proposed' = proposed, pending' = false, askedHere' = askedHere,
      writer' = writer.set(Regulate, System), lastAct' = la, asked' = Set(),
    },
    x' = x, band' = band, prevBand' = band, escalated' = escalated, shadow' = shadow,
    hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
   }
  }
  action act = {
    nondet ok = Set(true, false).oneOf()
    actWith(ok)
  }

  // Invariant 10: after escalate_after acts without a return to band,
  // stop and raise a diagnose proposal — unless in shadow (R1), where
  // the question would be about acts nobody took.
  action escalate = {
   val diag = if (shadow) Set() else Set(DiagnoseP)
   all {
    band != In,
    not(escalated),
    acts >= escAfter,
    escalated' = true,
    proposals' = proposals.union(diag),
    asked' = diag,
    writer' = writer.set(Regulate, System).set(Adapt, if (diag == Set()) writer.get(Adapt) else System),
    lastAct' = NOACT, prevBand' = band,
    x' = x, band' = band, acts' = acts, shadow' = shadow, calls' = calls, excCalls' = excCalls,
    proposed' = proposed, pending' = pending, askedHere' = askedHere,
    budget' = budget, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
   }
  }

  // A model drafts a proposal through its one writing tool (invariant 7).
  action modelProposesShadowOff = all {
    shadow,
    not(proposals.contains(ShadowOffP)),
    proposals' = proposals.union(Set(ShadowOffP)),
    writer' = writer.set(Adapt, Model),
    lastAct' = NOACT, prevBand' = band, asked' = Set(),
    x' = x, band' = band, acts' = acts, escalated' = escalated, shadow' = shadow, calls' = calls,
    excCalls' = excCalls, proposed' = proposed, pending' = pending, askedHere' = askedHere,
    budget' = budget, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }

  // The owner decides (Store.Decide with an authz.Human): `decided`,
  // and on approve the proposal's effect, all purpose-level. Apply
  // refuses an act.once for a loop in its band (R3). Approving
  // shadow-off is going live: a fresh start (R1).
  action decide(k: Kind, yes: bool): bool = {
   val live = yes and k == ShadowOffP and shadow
   all {
    proposals.contains(k),
    not(yes and k == ActOnceP and band == In),
    proposals' = proposals.exclude(Set(k)),
    pending' = if (yes and k == ActOnceP) true else pending,
    shadow' = if (live) false else shadow,
    acts' = if (live) 0 else acts,
    excCalls' = if (live) 0 else excCalls,
    escalated' = if (live) false else escalated,
    proposed' = if (live) false else proposed,
    askedHere' = askedHere,
    writer' = writer.set(Purpose, Human),
    lastAct' = NOACT, prevBand' = band, asked' = Set(),
    x' = x, band' = band, calls' = calls,
    budget' = budget, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
   }
  }
  action decideAny = {
    nondet k = Set(ActOnceP, DiagnoseP, ShadowOffP).oneOf()
    nondet yes = Set(true, false).oneOf()
    decide(k, yes)
  }

  // The owner puts the loop back in shadow (loop.shadow on, a decree).
  action shadowOn = all {
    not(shadow),
    shadow' = true,
    calls' = 0,
    writer' = writer.set(Purpose, Human),
    lastAct' = NOACT, prevBand' = band, asked' = Set(),
    x' = x, band' = band, acts' = acts, escalated' = escalated, proposals' = proposals,
    excCalls' = excCalls, proposed' = proposed, pending' = pending, askedHere' = askedHere,
    budget' = budget, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }

  // Other consumers and the budget's own drift (a new day, chat spend).
  action budgetTo(b: int): bool = all {
    budget' = b,
    writer' = writer, lastAct' = NOACT, prevBand' = band, asked' = Set(),
    x' = x, band' = band, acts' = acts, escalated' = escalated, shadow' = shadow, calls' = calls,
    excCalls' = excCalls, proposals' = proposals, proposed' = proposed, pending' = pending,
    askedHere' = askedHere, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }
  action budgetMoves = {
    nondet b = BS.oneOf()
    budgetTo(b)
  }

  // A step that changes nothing: witnesses assert an action's guard
  // is false and take this instead.
  action idle = all {
    budget' = budget, writer' = writer, lastAct' = lastAct, prevBand' = prevBand, asked' = asked,
    x' = x, band' = band, acts' = acts, escalated' = escalated, shadow' = shadow, calls' = calls,
    excCalls' = excCalls, proposals' = proposals, proposed' = proposed, pending' = pending,
    askedHere' = askedHere, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }

  action step = any { observe, act, escalate, modelProposesShadowOff, decideAny, shadowOn, budgetMoves }

  // ---- laws ----------------------------------------------------------

  // No flapping: the band changes only as NextState allows ...
  val invNoFlap = band == nextState(prevBand, x, hyst)
  // ... `in` is re-entered only at x <= -h ...
  val invReenterInOnlyBelowH = (prevBand != In and band == In) implies x <= -hyst
  // ... and breach is left only at x <= 1 - h (R2).
  val invNoBreachFlap = (prevBand == Breach and band != Breach) implies x <= BREACH - hyst
  // Breach at x >= 1, and below that only above 1 - h; out of comfort
  // is never `in`.
  val invBandAgreesWithX = and {
    (x >= BREACH) implies (band == Breach),
    (band == Breach) implies (x >= BREACH or x > BREACH - hyst),
    (x > 0) implies (band != In),
  }

  // Chronic error escalates, never intensifies (invariant 10): acts —
  // and so effector calls, failed ones included — are bounded per
  // excursion.
  val invActsBounded = acts <= escAfter
  val invCallsBounded = excCalls <= escAfter
  val invNoActWhileEscalated = lastAct.did implies not(lastAct.escalatedBefore)

  // A shadow loop calls no effector and asks nothing (invariant 9; R1).
  val invShadowCallsNothing = shadow implies calls == 0
  val invShadowAsksNothing = shadow implies asked == Set()

  // Budgets are loops: no act leaves one at or past its edge (invariant 8),
  // and while one is out, only the urgent act (engine step 6).
  val invBudgetNeverPushedPastViable = lastAct.did implies budget < BVIABLE
  val invBudgetTriage =
    (lastAct.did and lastAct.budgetBefore > 0) implies (lastAct.x >= TRIAGE or lastAct.band == Breach)

  // A yes is for one excursion (R3): an open act-once question was
  // asked in this excursion, and an approved one is never pending in band.
  val invActOnceIsCurrent = proposals.contains(ActOnceP) implies askedHere
  val invPendingOnlyOut = pending implies band != In

  // Only a human writes purpose (invariant 2).
  val invPurposeOnlyByHuman = writer.get(Purpose) == Human

  val invAll = and {
    invNoFlap,
    invReenterInOnlyBelowH,
    invNoBreachFlap,
    invBandAgreesWithX,
    invActsBounded,
    invCallsBounded,
    invNoActWhileEscalated,
    invShadowCallsNothing,
    invShadowAsksNothing,
    invBudgetNeverPushedPastViable,
    invBudgetTriage,
    invActOnceIsCurrent,
    invPendingOnlyOut,
    invPurposeOnlyByHuman,
  }

  // ---- witnesses -----------------------------------------------------

  // Out at 0.4, one act, still out at -0.1 (inside h = 0.3), and in
  // again only at -0.3: the excursion is forgotten.
  run recoverTest =
    initWith(3, 3, ActInform, 1, -5, 0)
      .then(all { assert(not(proposals.contains(ShadowOffP))), idle })   // nothing to decide yet
      .then(modelProposesShadowOff)
      .then(decide(ShadowOffP, true))
      .then(all { assert(not(shadow) and writer.get(Purpose) == Human), observeTo(4) })
      .then(all { assert(band == Out), actWith(true) })
      .then(all { assert(acts == 1 and calls == 1 and budget == 1), observeTo(-1) })
      .then(all { assert(band == Out and urgency(x) == 0), observeTo(-3) })
      .then(all {
        assert(band == In and acts == 0 and not(escalated)),
        budgetTo(0),
      })

  // Three acts with no return to band, then escalate and ask; a return
  // to band clears it.
  run escalateTest =
    initWith(3, 3, ActSilent, 1, -5, -9)
      .then(modelProposesShadowOff)
      .then(decide(ShadowOffP, true))
      .then(observeTo(6))
      .then(actWith(true)).then(actWith(true)).then(actWith(true))
      .then(all { assert(acts == 3), assert(not(canAct)), idle })
      .then(all { assert(acts == 3), escalate })
      .then(all { assert(escalated and proposals.contains(DiagnoseP)), assert(not(canAct)), idle })
      .then(all { assert(calls == 3), observeTo(-4) })
      .then(all { assert(band == In and not(escalated) and acts == 0), budgetTo(0) })

  // FINDING 2 / R1: an effector that always fails escalates after
  // escalate_after calls, and spends no budget.
  run failingEscalatesTest =
    initWith(3, 2, ActSilent, 1, -5, 0)
      .then(modelProposesShadowOff)
      .then(decide(ShadowOffP, true))
      .then(observeTo(6))
      .then(actWith(false)).then(actWith(false))
      .then(all { assert(acts == 2 and excCalls == 2 and budget == 0), assert(not(canAct)), escalate })
      .then(all { assert(escalated and proposals.contains(DiagnoseP)), budgetTo(0) })

  // Propose tier: the system asks once; the human approves; the next
  // tick carries the act.once out, and only then is the effector called.
  run approveThenActTest =
    initWith(0, 3, Propose, 2, -5, 0)
      .then(modelProposesShadowOff)
      .then(decide(ShadowOffP, true))
      .then(observeTo(7))
      .then(actWith(true))
      .then(all {
        assert(proposals.contains(ActOnceP) and calls == 0 and acts == 0
               and writer.get(Adapt) == System),
        assert(not(canAct)), idle                     // asks once, not every tick
      })
      .then(all { assert(calls == 0), decide(ActOnceP, true) })
      .then(all { assert(pending and writer.get(Purpose) == Human), actWith(true) })
      .then(all { assert(calls == 1 and acts == 1 and not(pending) and budget == 2), budgetTo(0) })

  // FINDING 1 / R1: in shadow the loop would-have-acted and escalates,
  // calling nothing and asking nothing; going live starts afresh.
  run shadowThenLiveTest =
    initWith(3, 3, ActInform, 1, 5, 0)
      .then(actWith(true)).then(actWith(true)).then(actWith(true))
      .then(all { assert(not(canAct)), escalate })
      .then(all {
        assert(shadow and escalated and calls == 0 and budget == 0 and proposals == Set()),
        modelProposesShadowOff,
      })
      .then(decide(ShadowOffP, true))
      .then(all { assert(not(shadow) and acts == 0 and not(escalated) and canAct), actWith(true) })
      .then(all { assert(calls == 1 and acts == 1), budgetTo(0) })

  // The budget gate: at 0.8 a cost of 0.2 would reach the edge; at 0.7
  // it is admitted, but only for x >= 0.5 since the budget is out.
  run budgetGateTest =
    initWith(3, 3, Remind, 2, 3, 8)
      .then(modelProposesShadowOff)
      .then(decide(ShadowOffP, true))
      .then(all { assert(band == Out), assert(not(canAct)), idle })
      .then(budgetTo(7))
      .then(all { assert(not(canAct)), idle })                 // budget out, x = 0.3 < 0.5
      .then(observeTo(5))
      .then(actWith(true))
      .then(all { assert(budget == 9 and calls == 1), budgetTo(0) })

  // FINDING 3 / R2: around the viability edge breach holds until
  // x <= 1 - h (h = 0.3), then breaches again only at x >= 1.
  run breachEdgeHoldsTest =
    initWith(3, 3, Remind, 1, 10, 0)
      .then(all { assert(band == Breach), observeTo(9) })
      .then(all { assert(band == Breach), observeTo(8) })
      .then(all { assert(band == Breach), observeTo(7) })
      .then(all { assert(band == Out), observeTo(9) })
      .then(all { assert(band == Out), observeTo(10) })
      .then(all { assert(band == Breach), budgetTo(0) })

  // FINDING 4 / R3: an act-once proposal open at band.in expires, and a
  // yes for a loop in its band is refused.
  run actOnceExpiresTest =
    initWith(0, 3, Propose, 1, -5, 0)
      .then(modelProposesShadowOff)
      .then(decide(ShadowOffP, true))
      .then(observeTo(4))
      .then(actWith(true))
      .then(all { assert(proposals.contains(ActOnceP) and askedHere), observeTo(0) })
      .then(all { assert(band == In and not(proposals.contains(ActOnceP)) and not(pending)), idle })
      .then(budgetTo(0))
}
