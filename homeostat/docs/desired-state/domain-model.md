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
  is ≤ 0 in comfort and ≥ 1 at a **breach**. **Hysteresis** `h`, at
  both edges: once out, the loop is out until `x ≤ −h`; once in breach,
  in breach until `x ≤ 1 − h`.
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
  later `money`. A grant's cost names budget loops. A budget's
  estimate is its last reading plus the cost of the acts taken since
  (not shadow, not failed), so it moves between readings. The loop id
  `attention` is fixed: its cost is the arbiter's divisor.
- **Arbiter** — the deterministic choice of acts for a tick.
- **Shadow** — a loop whose acts are recorded as would-have-acted.
- **Act** — one `acted` event, appended before the effector is called:
  its seq is the act's identity (a notification's Done button names
  it). What the effector did follows as an **outcome** (`delivered` or
  `failed`, with what it made); what the human says follows as another
  (`done`, `snoozed`, `ignored`), witnessed for a verified person.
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
- **Agent on demand** — one-off work that is not a variable to hold
  ("bump the Go toolchain"), done by one coding-agent session at the
  parent actor. The owner asks in the chat; a model drafts a
  `spawn-agent` proposal whose one effect is `agent.once` {prompt,
  repo `owner/name`, ref, branch, title} — a purpose event bound to no
  loop. The prompt is the whole brief and holds values only
  (invariant 6). The tick carries out each approved one before any loop
  acts, through the `agent` kind, exactly once: `agent.started` before
  the call, then `agent.opened` (with the session's link) or
  `agent.failed` (a plain reason, never retried; a start with no answer
  after a restart fails as interrupted). It costs no attention; it
  waits while `tokens` is unobserved or in breach, and past 3 starts a
  day. Without the `parent-token` secret the chat offers no such card
  and an act fails plainly.

## Engine semantics (what a tick does)

1. **Sense.** For each loop whose sensor period has elapsed, read and
   store an observation. A failed read stores nothing and counts
   toward the loop's sensor health.
2. **Estimate** every loop from its last observation and drift model.
3. **Context.** Evaluate context rules against other loops'
   estimates: a loop with `activate` rules is dormant unless one
   holds; `pause` makes it dormant while it holds; `scale` multiplies
   both thresholds.
4. **Band state** with hysteresis at both edges: `in`, `out`,
   `breach`. Every change is a ledger event. Returning to `in` ends the
   excursion: its count of acts, its escalation and its pending
   approvals are forgotten, and its undecided `act-once` proposals
   expire — a yes is for one excursion (an `act.once` for a loop in its
   band is refused: "bathroom is back in its band; nothing to do").
5. **Candidates.** For each active, non-paused loop that is out: each
   grant not in cooldown. If confidence < 0.5 and the sensor is
   `self-report`, the only candidate is a `notify` asking for a
   reading. An approved `act.once` still pending goes first, whatever
   the tier; it is held by escalation and by cooldown like any act.
6. **Arbitrate.** Order candidates by `urgency × effect ÷ attention
   cost` (cost floor 0.1), highest first. Admit a candidate only if no
   budget it costs would pass its viability edge (an unobserved budget
   admits nothing that costs it); while a budget is outside comfort,
   admit only loops with `x ≥ 0.5` or in breach — a human-approved
   `act.once` skips this second rule, never the first. One act per loop
   per tick.
7. **Act** by tier: `remind` sends the notification only (a remind
   grant on an actuating kind is delivered by `notify`); `propose`
   raises a proposal of kind `act-once` (once per excursion); `act-inform`
   acts, then — if the act was delivered — tells, as an act of its own
   (`acted` with `inform`, on `notify`), so the attention it spends is in
   the ledger; `act-silent` acts. A live act is `acted`, then one
   effector call, then its `outcome`. In shadow, every one of these
   appends `acted` with `shadow: true` and does nothing else.
8. **Escalate.** Every `acted` counts toward `escalate_after` (default
   3) — shadow and failed acts too, the tell of an act-inform not.
   After that many in one excursion with no return to band, stop
   acting on that loop and append `escalated`; a live loop also raises
   a `diagnose` proposal (no effect: approving it says the owner saw
   it). So an effector that always fails escalates, and a shadow loop
   shows the bounded trace the live one would leave. Turning shadow
   off is a fresh start: the count, the escalation and the "asked once"
   mark reset.

A tick never calls a model. Wording, when wanted, is asked for after
arbitration and falls back to a template. Every id a tick raises is
derived from its inputs, so two runs over the same ledger and readings
write the same events.

## Models

Two roles through OpenRouter: **simple** for answering status
questions, wording and summaries; **complex** for drafting a loop from
a conversation and for diagnosing. Each role is one model id; both are
`deepseek/deepseek-v4.1-flash-1214` since 2026-12-16 (owner). With one
id for both, the chat has no hand-off: a turn is answered by the one
model. Two different ids bring the hand-off back. Both read
through tools over estimates, observation values and the ledger; the
only writing tool is `propose`. Every call is metered into the
`tokens` loop, and none is made while `tokens` exists and is
unobserved or in breach (invariant 8).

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

What `seed` raises on first boot (`seed.Proposals`). Approving a card
creates its loops in shadow; every first grant is one remind-tier
`notify` costing 1 attention, so the budgets are approved first. The
code loops add a second grant, an `agent` at tier propose: one card per
excursion before any session opens.

| Loop | Domain | Sensor | Band (comfort / viable) | First grant |
|---|---|---|---|---|
| `attention` | self | internal: notifications today | 4 / 8 nudges | — (budget) |
| `tokens` | self | OpenRouter `/key` `data.usage_daily` | 1 / 3 USD | — (budget) |
| `credit` | self | OpenRouter `/credits`: total credits − total usage | 10 / 2 USD | notify, daily |
| `parent-token` | self | parent `/api/me` `exp` as days left; counts down by itself once reads fail | 2 / 0.5 days | notify, daily |
| `haircut`, `laundry` | household | self-report, linear drift | 35 / 56, 5 / 9 days | notify, daily |
| `steps` | household | `health-read` `/v1/daily`: mean of the last 7 days with steps (`tail=7`, `avg`) | 7000 / 3000 steps/day | notify, daily |
| `sleep` | household | `health-read` `/v1/sleep`: last night's `asleep_s`, in hours | 7 / 5.5 hours | notify, daily |
| `training` | household | `workouts` `/api/summary` `days_since_last` | 3 / 7 days | notify, daily |
| `cash-buffer` | household | `finance-read` `/v1/balances?account=…`, latest row (only with `-account`) | 20000 / 5000 kr | notify, daily |
| `snow-forecast` + `car-parked-for-snow` | household | met.no: coldest of the next 24 h (a signal, no band); the car is a yes/no self-report, active while the forecast is below 1 °C (one card, only with `-lat`/`-lon`) | car: 1 / 0 (parked / not) | car: notify, 12 h |
| `bank-login` | cluster | `finance-read` `/v1/status` `login_days_left` | 14 / 3 days | notify, daily |
| `disk-headroom`, `backup-age` | cluster | Prometheus | 20 / 10 % free, 30 / 48 hours | notify, daily |
| `alerts-firing` | cluster | Alertmanager: active, unsilenced, not severity `none` | 0 / 3 alerts | notify, 6 h |
| `main-deployable` | code | GitHub `/repos/{repo}/commits/main/check-runs`: 1 unless a run's `conclusion` is `failure` (only with `-repo`) | 1 / 0 (green / red) | notify, 12 h; `agent` at propose: find why main is red, open a fixing PR |
| `lock-age` | code | GitHub `/repos/{repo}/commits?path=flake.lock&per_page=1` `0.commit.committer.date`, in days (only with `-repo`) | 30 / 90 days | notify, daily; `agent` at propose: update the lock, run the gates, open a PR |

Not seeded yet: `floors` (needs a Home Assistant binding and the
`ha-service` effector).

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
  act. An act has one effector outcome (`delivered`/`failed`) and
  any number of human ones.
- Only a verified person is recorded as a human: purpose through a
  decree, an outcome through a witness. The system and models append
  under their own names.

## Adapt

The adapt level (`homeostat/adapt`, hourly with `-adapt`) looks at how
loops and nudges behaved and either **tunes** or **proposes**
(invariant 3). It calls no model and judges the ledger as it stood at
the start of the local day, so a second run that day adds nothing.

- **Tuned** (a `tuned` event; `State.Apply` refuses any other field):
  `drift.rate` of a linear loop with a polled sensor — never a
  self-report, whose "days since" rate is 1 — toward the median daily
  change of its readings over 14 days; `grant.effect` toward the share
  of the grant's delivered live acts (28 days, at least 4) followed by
  a return to band within its cooldown, smoothed by two acts' weight of
  the current effect.
- **Caps** on every tune: evidence must disagree by more than a
  deadband; a step is at most ±20 %; the value stays within half and
  twice what the last `loop.set` said; at most one `tuned` per loop per
  week; each carries its `why`.
- **Proposed** (never applied): retire a loop whose sensor has failed
  for a week (not a budget, not one a context rule reads); move a
  self-report loop's comfort to the median value at which the owner
  reported its last 3–4 resets, when each was past comfort and the
  median is short of viable (a `loop.set` with only that number
  changed). At most **2** adapt proposals wait at once (open or put
  off); a question already asked is not asked again, nor the same kind
  for the same loop within 30 days.
- **Reported only:** the hour the owner answers a loop's nudges. No
  loop field holds an hour yet; the smallest carrier would be a grant's
  earliest local time on the closed list.

**Meta-loops.** `seed-self-health` offers four loops in `self`, each
read by the `internal` sensor and counting loops in trouble (comfort
0): `sensors-failing`, `flapping` (left their band more than 3 times
in 7 days), `chronic` (out for 7 days despite live acts) and `starved`
(out for 2 days without an act while others acted). The same sensor
also reads `escalated` and `nudge_response` (the share of delivered
nudges marked done within a day).
