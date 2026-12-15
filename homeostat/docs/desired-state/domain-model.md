# Homeostat — domain model

<!-- Sub-scope of the root docs (docs/desired-state/). Scope: the
     owner's regulator for household, cluster and code — a data-plane
     app on Longhorn behind the group gate (root invariant 2's
     exception). Source lives here; manifests in k8s/apps/homeostat/.
     Decision: docs/technical/adrs/0001. Hard constraints:
     invariants.md. The Go vocabulary is homeostat/model. -->

A set of **loops**. Each holds one variable of the world inside a
**band** by reading a **sensor**, estimating where the variable is
now, and — when it has drifted — choosing among the **effectors** the
owner granted. The owner steers by **decisions**; the system brings
**proposals**. Nothing is ever "done" and nothing is ever overdue: a
variable is in its band, or some distance outside it.

```
   world ──sensor──► Observation ──estimator──► Estimate ──band──► excursion x
                      (series)        ▲ drift model                    │ urgency = weight·x²
                                      │                                ▼
   owner ◄── proposals ── adapt ◄── ledger ◄── acts ── arbiter (budgets, tiers, cooldown, shadow)
     │ decisions (purpose events, authz.Human)                         │
     └────────────────────────► ledger                                 ▼
                                                    effector: notify · task · agent · ha-service
```

## Glossary

- **Loop** — one regulated variable and everything about it: why it
  matters, a sensor binding, a drift model, a band, context rules and
  grants. Identified by a slug. Tagged with one **domain**:
  `household`, `cluster`, `code` or `self` (the system's own budgets
  and health). A loop with no band is a **signal**: observed, never
  acted on, usable in other loops' context rules.
- **Observation** — a timestamped number a sensor read, or a human
  reported. Booleans are 0/1. `reset` marks the event a drift model
  counts from ("cleaned", "ran").
- **Sensor kind / binding** — the kind is code (`http-json`,
  `prometheus`, `self-report`, `internal`); the binding is data on the
  loop (URL, secret *name*, extraction path, query, period).
- **Drift model** — how the variable moves between observations:
  `hold` (stays where it was seen) or `linear` (grows at `rate` per
  day since the last observation — "days since cleaned").
- **Estimate** — value now, with a **confidence** that halves every
  `stale_after` since the last observation. Low confidence makes
  *observe* the next act, not *correct*.
- **Band** — `comfort` and `viable` thresholds and a direction
  (`above`: high is bad; `below`: low is bad). The **excursion**
  `x = (value − comfort) / (viable − comfort)` (mirrored for `below`)
  is ≤ 0 in comfort and ≥ 1 at a **breach**. **Hysteresis**: once out,
  the loop is out until `x ≤ −hysteresis`.
- **Urgency** — `weight · x²` for `x > 0`, else 0.
- **Context rule** — a condition on another loop's estimate that
  `activate`s, `pause`s or `scale`s this loop ("active only while snow
  is forecast", "half the band when guests are coming").
- **Effector kind** — code: `notify` (ntfy), `task` (tasks app),
  `agent` (a session at the parent actor), `ha-service` (a Home
  Assistant service call).
- **Grant** — an effector bound to a loop with a **tier**, a predicted
  effect, a cost in budgets and a cooldown.
- **Tier** — how far the system may go with a grant without asking:
  `remind` (say the variable is out; the act is the human's),
  `propose` (prepare the act, ask each time), `act-inform` (act, then
  tell), `act-silent` (act, log only).
- **Budget** — a loop in `self` whose variable is something acts
  consume: `attention` (nudges today), `tokens` (model spend),
  later `money`. A grant's cost names budget loops.
- **Arbiter** — the deterministic choice of acts for a tick.
- **Shadow** — a loop whose acts are recorded as would-have-acted.
- **Ledger** — the append-only event log. Three **levels**: `purpose`
  (human only), `adapt`, `regulate`.
- **Proposal** — a question to the owner with its evidence and its
  exact **effect**: the purpose events approval will append.
- **Decision** — the owner's answer: approve, reject or defer.
- **Value** — a sentence the owner stated about what matters; the
  frame models read before drafting anything.
- **Human** — `authz.Human`: proof that a request carried a token the
  bridge accepted. The only thing that can append a purpose event.
- **Footprint** — the credentials mounted and the grants given: what
  the system can touch. Shown on the Integrity page.

## Engine semantics (what a tick does)

1. **Sense.** For each loop whose sensor period has elapsed, read and
   store an observation. A failed read stores nothing and counts
   toward the loop's sensor health.
2. **Estimate** every loop from its last observation and drift model.
3. **Context.** Evaluate context rules against other loops'
   estimates: a loop with `activate` rules is dormant unless one
   holds; `pause` makes it dormant while it holds; `scale` multiplies
   both thresholds.
4. **Band state** with hysteresis: `in`, `out`, `breach`. Entering
   breach and returning to `in` are ledger events.
5. **Candidates.** For each active, non-paused loop that is out: each
   grant not in cooldown. If confidence < 0.5 and the sensor is
   `self-report`, the only candidate is a `notify` asking for a
   reading.
6. **Arbitrate.** Order candidates by `urgency × effect ÷ attention
   cost` (cost floor 0.1), highest first. Admit a candidate only if no
   budget it costs would pass its viability edge; while a budget is
   outside comfort, admit only loops with `x ≥ 0.5` or in breach. One
   act per loop per tick.
7. **Act** by tier: `remind` sends the notification only; `propose`
   raises a proposal of kind `act-once` (once per excursion);
   `act-inform` acts and notifies; `act-silent` acts. In shadow, every
   one of these appends `acted` with `shadow: true` and does nothing
   else.
8. **Escalate.** After `escalate_after` (default 3) acts in one
   excursion with no return to band, stop acting on that loop and
   raise a `diagnose` proposal.

A tick never calls a model. Wording, when wanted, is asked for after
arbitration and falls back to a template.

## Models

Two roles through OpenRouter: **simple**
(`deepseek/deepseek-v4.1-flash-1214`) for answering status questions,
wording and summaries; **complex** (`anthropic/claude-fable-5.2`) for
drafting a loop from a conversation and for diagnosing. Both read
through tools over estimates, observation values and the ledger; the
only writing tool is `propose`. Every call is metered into the
`tokens` loop.

## Surfaces

- **Vitals** — loops by domain as band bars; what the system is doing
  and what it is holding back; the budgets.
- **Decisions** — open proposals as cards (the question, the evidence,
  the exact effect); the history of decisions.
- **Loop** — sensor health, estimate against observations, band,
  grants and their record, acts and outcomes.
- **Integrity** — the ledger (who, what, when; human, system or
  model), the footprint, the desired state as it stood on any day.
- **Chat** — a panel on every page; proposals appear in it as the same
  cards, confirmed by the app's own control.

## First loops (shipped as proposals, none active until decided)

| Loop | Domain | Sensor | First grant |
|---|---|---|---|
| `tokens` | self | OpenRouter key usage + own metering | — (budget) |
| `attention` | self | internal: notifications today | — (budget) |
| `cash-buffer` | household | `finance-read` balances | notify |
| `sleep` | household | `health-read` series | notify |
| `training` | household | `workouts` (needs a read endpoint) | notify |
| `haircut`, `laundry` | household | self-report, linear drift | notify |
| `snow-forecast` | household | met.no forecast (signal) | — |
| `car-parked-for-snow` | household | self-report, active while `snow-forecast` | notify |
| `floors` | household | Home Assistant vacuum state | notify, later `ha-service` |
| `bank-login` | cluster | `finance-read` status | notify |
| `disk-headroom`, `backup-age` | cluster | Prometheus | notify |
| `alerts-unresolved` | cluster | Alertmanager | agent (diagnose) |
| `main-deployable` | code | Forgejo CI status | agent |

Not loops: fixing the car and installing a fridge camera are one-off
work. The system's part is to notice a loop that lacks a sensor
(invariant 5) and propose the purchase; the decision creates a task.

## Relationships

- A loop has one sensor binding, at most one band, any number of
  context rules and grants.
- A context rule points at exactly one other loop; cycles are refused.
- A grant names one effector kind and costs zero or more budget loops.
- A proposal's effect is a list of purpose events; a decision appends
  them unchanged, with the human as actor.
- An act belongs to one loop and one grant; an outcome belongs to one
  act.
