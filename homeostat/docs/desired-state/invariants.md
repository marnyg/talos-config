# Homeostat — invariants

<!-- Sub-scope of the root docs (docs/desired-state/). Hard constraints
     for everything under homeostat/ and k8s/apps/homeostat/. A change
     that breaks one is wrong, or the invariant is: escalate, never
     both silently. The root invariants apply as well; this app is a
     data-plane tenant under root invariant 2's exception. -->

1. **The ledger is the truth.** Desired state (loops, bands, grants,
   stated values) and every act of the system are events; everything
   shown is derived from them. Observations are a prunable series
   beside the ledger: facts about the world, not about intent.
2. **Only a human writes purpose.** Purpose-level events are appended
   only with an `authz.Human`, which exists only for a request whose
   gateway-signed token the bridge accepted for the `admins` group.
   Reachability is not authority: a pod that can reach the Service
   cannot decide.
3. **A loop never edits what it is judged by.** The system may tune a
   closed list of model parameters on its own (a drift rate, a
   predicted effect, the hour a nudge works). Sensors, bands, weights,
   tiers and budgets change by decision only.
4. **Git bounds power; the ledger chooses within it.** Sensor and
   effector kinds are code; every credential is a Secret a manifest in
   git mounts. No decision, proposal or model output can reach a thing
   no credential is mounted for.
5. **No sensor, no loop; no effector, no loop.** A loop without a
   working sensor cannot leave shadow. A band nothing can move is
   shown as an alarm, and its only act is to tell the human.
6. **Models see values, not records.** A hosted model is given loop
   metadata, estimates, observation values and ledger events. Sensors
   extract numbers inside the cluster; the payload they were read from
   is neither stored nor sent.
7. **A model proposes; it never decides.** Model output reaches the
   world as text shown to the human, as a proposal, or as the wording
   of a notification the arbiter already chose to send. Nothing else.
8. **Budgets are loops.** Attention, token spend and money are
   variables with sensors and bands. An act that would push a budget
   past its viability edge is not taken; the token budget in breach
   stops every model call.
9. **New loops start in shadow.** A loop acts only after a human
   decision turned shadow off, having been shown what it would have
   done.
10. **Chronic error escalates; it never intensifies.** A loop that
    acted `escalate_after` times without returning to its band stops
    acting and raises a proposal.
11. **Nudges are derived, not stored.** There is no queue of emitted
    work here. One-off work a decision creates goes to the tasks app
    or the parent actor.
12. **The core is deterministic.** Tick, estimate, urgency and
    arbitration use no model and run with every model unreachable.

## Stated limits (not defects)

- **The admins group is the human.** Any admin device decides; a
  decision is not a wallet signature. Raising a class of decision
  (tier promotions, new credentials) to the person gate is open.
- **Self-reports are trusted.** "Done" is whatever the human taps.
- **Variables are numbers and bands are one-sided.** A two-sided band
  is two loops.
