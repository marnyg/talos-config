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
//   invNoFlap / invReenterInOnlyBelowH / invBandAgreesWithX
//             hysteresis (domain model step 4, NextState)
//   invActsBounded / invNoActWhileEscalated   invariant 10
//   invShadowCallsNothing                     invariants 9 + effector
//   invBudgetNeverPushedPastViable            invariant 8
//   invBudgetTriage                           engine step 6
//   invPurposeOnlyByHuman                     invariant 2
//
// `nextState` transcribes model.NextState case for case; the band laws
// restate it declaratively so a change to either is caught.
//
// FINDING 1 (shadow does not show escalation). reduce.go counts
// Runtime.Acts only for `acted` with Shadow false. A shadow loop
// therefore never reaches escalate_after: it would-have-acted forever
// where the live loop stops after 3 and asks. Invariant 9 says a loop
// leaves shadow "having been shown what it would have done" — that
// includes escalating. The model counts shadow acts toward escalation
// (`shadowEscalatesTest`); the Go reduction disagrees. Proposed fix:
// count shadow acts in Runtime.Acts (they already reset at band.in).
//
// FINDING 2 (a failing effector never escalates). reduce.go also skips
// `acted` with Err set. An effector that fails every time is retried
// on every cooldown with no limit — chronic error that never escalates
// (invariant 10). Not modelled (the model's acts always count); for a
// human to rule: count failed acts too, or escalate on N failures.
//
// FINDING 3 (no hysteresis at the breach edge). NextState goes Breach
// -> Out for any 0 < x < 1 and back at x >= 1, so a variable hovering
// at its viability edge appends band.breach on every upward crossing
// (`breachEdgeFlapTest`). "Entering breach is a ledger event" — the
// ledger and any breach notification can flap. invNoFlap only demands
// what NextState allows, so it does not catch this; a breach
// hysteresis (Breach until x <= 1 - h) would.
//
// FINDING 4 (a stale act-once approval). An act-once proposal is
// raised "once per excursion" (Runtime.Proposed, reset at band.in),
// but nothing expires it at band.in: State.Apply accepts `decided` +
// `act.once` for it later, and act.once adds to Runtime.Pending even
// while the loop is in its band — so a yes given for last week's
// excursion fires on the first tick of the next one. The model expires
// the open act-once proposal at band.in (an adapt-level
// proposal.expired by the system); the engine must do the same, or
// Apply must refuse act.once for a loop that is `in`.
//
// Calls made here (a human may revisit): raising an act-once proposal
// is NOT an act (it is `proposed`, adapt level, and calls no
// effector); carrying out the approved act.once IS one. A shadow act
// is gated by the budget like a live one but consumes nothing — it
// sent nothing. "Pass its viability edge" is read as "reach x >= 1":
// a budget may be left at most one tenth below the edge.
//
// Mutation check (2026-12-15, quint 0.30.0, `quint run --invariant=<law>
// --max-samples=2000 --max-steps=30`): each change below, applied
// alone, produced a [violation] of the law named; reverted, invAll
// passes.
//   invNoFlap                   observeTo: band' = nextState(band, v, 0)
//   invReenterInOnlyBelowH      nextState: `x <= -hyst` -> `x <= 0`
//   invBandAgreesWithX          nextState: `x >= BREACH` -> `x > BREACH`
//   invActsBounded              canAct: drop `acts < escAfter`
//   invNoActWhileEscalated      TWO lines: canAct drops `not(escalated)`
//                               AND escalate sets acts' = 0
//   invShadowCallsNothing       act (shadow): calls' = calls + 1
//   invBudgetNeverPushedPastViable  canAct: `budget + cost < BVIABLE` -> `<=`
//   invBudgetTriage             canAct: drop the triage line
//   invPurposeOnlyByHuman       act (propose tier): pending' = true and
//                               writer.set(Purpose, System) — auto-approve
// invNoActWhileEscalated has no one-line mutant: either change alone
// survives, because `acts < escAfter` already stops a loop whose count
// reached escalate_after, and the count resets only at band.in, which
// also clears `escalated`. So the stop rests on the COUNT; `escalated`
// is a second lock. The Go engine must not reset Runtime.Acts anywhere
// but band.in (reduce.go keeps it across breach -> out — correct).
//
// Check:
//   quint test   homeostat.qnt
//   quint run    --invariant=invAll --max-steps=30 homeostat.qnt
//   quint verify --invariant=invAll --max-steps=15 homeostat.qnt   # ~60 s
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
  var acts: int                       // acts in this excursion (shadow included)
  var escalated: bool
  var shadow: bool
  var calls: int                      // effector calls since shadow last turned on
  var proposals: Set[Kind]            // open proposals
  var pending: bool                   // an approved act.once not yet carried out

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
    proposals' = Set(),
    pending' = false,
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
  // expires its act-once proposal (FINDING 4).
  action observeTo(v: int): bool = {
    val nb = nextState(band, v, hyst)
    val back = band != In and nb == In
    all {
      x' = v,
      band' = nb,
      prevBand' = band,
      acts' = if (back or (band == In and nb != In)) 0 else acts,
      escalated' = if (back) false else escalated,
      pending' = if (back) false else pending,
      proposals' = if (back) proposals.exclude(Set(ActOnceP)) else proposals,
      writer' = if (nb != band) writer.set(Regulate, System)
                    .set(Adapt, if (back and proposals.contains(ActOnceP)) System else writer.get(Adapt))
                else writer,
      lastAct' = NOACT,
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
    not(not(shadow) and tier == Propose and not(pending) and proposals.contains(ActOnceP)),
  }
  action act = {
   val la = { did: true, x: x, band: band, budgetBefore: budget, escalatedBefore: escalated }
   all {
    canAct,
    if (shadow) all {
      // would-have-acted: `acted` with shadow true, nothing else.
      acts' = acts + 1, calls' = calls, budget' = budget,
      proposals' = proposals, pending' = pending,
      writer' = writer.set(Regulate, System), lastAct' = la,
    } else if (tier == Propose and not(pending)) all {
      // propose: ask once per excursion (canAct); not an act.
      acts' = acts, calls' = calls, budget' = budget,
      proposals' = proposals.union(Set(ActOnceP)), pending' = pending,
      writer' = writer.set(Adapt, System), lastAct' = NOACT,
    } else all {
      // remind / act-inform / act-silent, or the approved act.once.
      acts' = acts + 1, calls' = calls + 1, budget' = budget + cost,
      proposals' = proposals, pending' = false,
      writer' = writer.set(Regulate, System), lastAct' = la,
    },
    x' = x, band' = band, prevBand' = band, escalated' = escalated, shadow' = shadow,
    hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
   }
  }

  // Invariant 10: after escalate_after acts without a return to band,
  // stop and raise a diagnose proposal.
  action escalate = all {
    band != In,
    not(escalated),
    acts >= escAfter,
    escalated' = true,
    proposals' = proposals.union(Set(DiagnoseP)),
    writer' = writer.set(Regulate, System).set(Adapt, System),
    lastAct' = NOACT, prevBand' = band,
    x' = x, band' = band, acts' = acts, shadow' = shadow, calls' = calls, pending' = pending,
    budget' = budget, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }

  // A model drafts a proposal through its one writing tool (invariant 7).
  action modelProposesShadowOff = all {
    shadow,
    not(proposals.contains(ShadowOffP)),
    proposals' = proposals.union(Set(ShadowOffP)),
    writer' = writer.set(Adapt, Model),
    lastAct' = NOACT, prevBand' = band,
    x' = x, band' = band, acts' = acts, escalated' = escalated, shadow' = shadow, calls' = calls,
    pending' = pending, budget' = budget, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }

  // The owner decides (Store.Decide with an authz.Human): `decided`,
  // and on approve the proposal's effect, all purpose-level.
  action decide(k: Kind, yes: bool): bool = all {
    proposals.contains(k),
    proposals' = proposals.exclude(Set(k)),
    pending' = if (yes and k == ActOnceP) true else pending,
    shadow' = if (yes and k == ShadowOffP) false else shadow,
    writer' = writer.set(Purpose, Human),
    lastAct' = NOACT, prevBand' = band,
    x' = x, band' = band, acts' = acts, escalated' = escalated, calls' = calls,
    budget' = budget, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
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
    lastAct' = NOACT, prevBand' = band,
    x' = x, band' = band, acts' = acts, escalated' = escalated, proposals' = proposals,
    pending' = pending, budget' = budget, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }

  // Other consumers and the budget's own drift (a new day, chat spend).
  action budgetTo(b: int): bool = all {
    budget' = b,
    writer' = writer, lastAct' = NOACT, prevBand' = band,
    x' = x, band' = band, acts' = acts, escalated' = escalated, shadow' = shadow, calls' = calls,
    proposals' = proposals, pending' = pending, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }
  action budgetMoves = {
    nondet b = BS.oneOf()
    budgetTo(b)
  }

  // A step that changes nothing: witnesses assert an action's guard
  // is false and take this instead.
  action idle = all {
    budget' = budget, writer' = writer, lastAct' = lastAct, prevBand' = prevBand,
    x' = x, band' = band, acts' = acts, escalated' = escalated, shadow' = shadow, calls' = calls,
    proposals' = proposals, pending' = pending, hyst' = hyst, escAfter' = escAfter, tier' = tier, cost' = cost,
  }

  action step = any { observe, act, escalate, modelProposesShadowOff, decideAny, shadowOn, budgetMoves }

  // ---- laws ----------------------------------------------------------

  // No flapping: the band changes only as NextState allows ...
  val invNoFlap = band == nextState(prevBand, x, hyst)
  // ... and `in` is re-entered only at x <= -h.
  val invReenterInOnlyBelowH = (prevBand != In and band == In) implies x <= -hyst
  // Breach exactly at x >= 1; out of comfort is never `in`.
  val invBandAgreesWithX = and {
    (band == Breach) iff (x >= BREACH),
    (x > 0) implies (band != In),
  }

  // Chronic error escalates, never intensifies (invariant 10).
  val invActsBounded = acts <= escAfter
  val invNoActWhileEscalated = lastAct.did implies not(lastAct.escalatedBefore)

  // A shadow loop calls no effector (invariant 9; effector.go).
  val invShadowCallsNothing = shadow implies calls == 0

  // Budgets are loops: no act leaves one at or past its edge (invariant 8),
  // and while one is out, only the urgent act (engine step 6).
  val invBudgetNeverPushedPastViable = lastAct.did implies budget < BVIABLE
  val invBudgetTriage =
    (lastAct.did and lastAct.budgetBefore > 0) implies (lastAct.x >= TRIAGE or lastAct.band == Breach)

  // Only a human writes purpose (invariant 2).
  val invPurposeOnlyByHuman = writer.get(Purpose) == Human

  val invAll = and {
    invNoFlap,
    invReenterInOnlyBelowH,
    invBandAgreesWithX,
    invActsBounded,
    invNoActWhileEscalated,
    invShadowCallsNothing,
    invBudgetNeverPushedPastViable,
    invBudgetTriage,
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
      .then(all { assert(band == Out), act })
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
      .then(act).then(act).then(act)
      .then(all { assert(acts == 3), assert(not(canAct)), idle })
      .then(all { assert(acts == 3), escalate })
      .then(all { assert(escalated and proposals.contains(DiagnoseP)), assert(not(canAct)), idle })
      .then(all { assert(calls == 3), observeTo(-4) })
      .then(all { assert(band == In and not(escalated) and acts == 0), budgetTo(0) })

  // Propose tier: the system asks once; the human approves; the next
  // tick carries the act.once out, and only then is the effector called.
  run approveThenActTest =
    initWith(0, 3, Propose, 2, -5, 0)
      .then(modelProposesShadowOff)
      .then(decide(ShadowOffP, true))
      .then(observeTo(7))
      .then(act)
      .then(all {
        assert(proposals.contains(ActOnceP) and calls == 0 and acts == 0
               and writer.get(Adapt) == System),
        assert(not(canAct)), idle                     // asks once, not every tick
      })
      .then(all { assert(calls == 0), decide(ActOnceP, true) })
      .then(all { assert(pending and writer.get(Purpose) == Human), act })
      .then(all { assert(calls == 1 and acts == 1 and not(pending) and budget == 2), budgetTo(0) })

  // FINDING 1: in shadow the loop would-have-acted and escalates,
  // calling nothing.
  run shadowEscalatesTest =
    initWith(3, 3, ActInform, 1, 5, 0)
      .then(act).then(act).then(act)
      .then(escalate)
      .then(all { assert(shadow and escalated and calls == 0 and budget == 0), budgetTo(0) })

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
      .then(act)
      .then(all { assert(budget == 9 and calls == 1), budgetTo(0) })

  // FINDING 3: Breach -> Out -> Breach around the viability edge, with
  // no hysteresis there.
  run breachEdgeFlapTest =
    initWith(3, 3, Remind, 1, 10, 0)
      .then(all { assert(band == Breach), observeTo(9) })
      .then(all { assert(band == Out), observeTo(10) })
      .then(all { assert(band == Breach), observeTo(9) })
      .then(all { assert(band == Out), budgetTo(0) })

  // FINDING 4: an act-once proposal open at band.in expires.
  run actOnceExpiresTest =
    initWith(0, 3, Propose, 1, -5, 0)
      .then(modelProposesShadowOff)
      .then(decide(ShadowOffP, true))
      .then(observeTo(4))
      .then(act)
      .then(all { assert(proposals.contains(ActOnceP)), observeTo(0) })
      .then(all { assert(band == In and not(proposals.contains(ActOnceP))), assert(not(proposals.contains(ActOnceP))), idle })
      .then(budgetTo(0))
}
