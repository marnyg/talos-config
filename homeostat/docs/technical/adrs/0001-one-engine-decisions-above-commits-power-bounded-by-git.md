# ADR-0001: One engine for every domain; desired state is a ledger the owner decides in, above commits; git bounds what the engine can reach

- Status: Proposed
- Date: 2026-12-15
- Beads: epic `talos-config-geon`; open thread `talos-config-geon.18`
- Related: root invariant 2 (data-plane exception, actor-owned state),
  root invariant 3 (roots of trust are owner-held keys), ADR-0030 (the
  hub serves only an owner-signed tip), ADR-0032 (gateway-signed
  identity token, `/authz`), ADR-0037/0043 (the parent actor: sessions
  and tasks), ADR-0042 (ntfy), ADR-0044 (app state encrypted and backed
  up), `tasks/docs` ADR-0001 (event log as truth).

## Context and Problem Statement

The owner works through agents enough that a to-do list, a commit and
a pull request have all become too low a level to steer from. What is
wanted is a system that holds a **desired state** for the household,
the cluster and the code, notices drift, acts within granted limits,
and brings the owner only decisions: which things matter, how far they
may drift, what the system may do about it on its own.

Three questions had to be settled before anything is built: whether
the household, the cluster and the codebase are one system or several;
where the desired state lives and how the owner's authority over it is
expressed; and how a system that proposes changes to itself is kept
from widening its own reach.

## Decision Drivers

- The owner arbitrates by **higher-level decisions**, not by editing
  files or reviewing diffs.
- The owner's attention is the scarce resource and is shared by every
  domain: it needs one arbiter.
- Integrity is the product: it must be visible who changed what, what
  the system may touch, and what it has been doing.
- Root invariants 2 and 3 stand. Nothing here may become control-plane
  state, and no key the owner does not hold may become a root of trust.
- Hosted models (OpenRouter) are outside the cluster: bank, health and
  camera data must not flow to them as records.
- Most sensors and effectors exist already: `finance/`, `health/`,
  `workouts/`, Home Assistant, Prometheus and Alertmanager, ntfy, the
  tasks app, the parent actor.

## Considered Options

### One system or several

- **One engine, loops tagged by domain** (`household`, `cluster`,
  `code`, `self`) — chosen. The domains differ in sensors and
  effectors, which are adapters; variables, bands, estimates, urgency,
  arbitration, tiers and the ledger are the same. Attention and token
  spend are shared budgets and want one arbiter.
- One system per domain — ruled out: three arbiters for one person's
  attention, three places to look, three audit trails.
- A system inside the tasks app — ruled out: its events come from user
  actions and its reducers never emit; a ticking regulator with
  credentials and an hourly stream of observations is a different
  shape with a different integrity story.

### Where the desired state lives

- **A ledger in the engine's own store; purpose-level events appended
  only for a verified human** — chosen. Loops, bands, grants and
  decisions are events; the owner makes them by answering a proposal
  or by telling the chat what is wanted and approving the drafted
  loop. Data plane under root invariant 2's exception: payload on an
  encrypted, backed-up volume (ADR-0044), nothing the control plane
  depends on.
- Declared in git, changed by signed commit — ruled out as the working
  surface: it is exactly the level the owner wants to leave. It
  survives as the *outer* bound (below).
- Both, synchronised — ruled out: two truths.

### How the system's reach is bounded

- **Kinds are code, credentials are mounted Secrets, both from git;
  the ledger only binds and grants within them** — chosen. A loop can
  name a sensor kind, an effector kind and a secret *by name*; it
  cannot introduce one. Widening what the engine can physically reach
  is therefore always an owner-signed commit, while day-to-day
  arbitration stays in the ledger.
- Reach as ledger state — ruled out: a proposal could then widen the
  system's own power, and the only check would be the owner reading
  the card carefully every time.

### The chat surface

- **A chat panel in the engine's own UI** — chosen (owner, 2026-12-15):
  the place where the system's integrity is shown deserves its own
  design, and a proposal must be confirmed by a control the *app*
  renders, not by a model's say-so.
- Open WebUI with the engine as a tool server — ruled out for now: the
  confirmation step would live in a UI that does not know what a
  purpose-level write is.

### Emitted work

- **Nudges are derived each tick and never stored as tasks** — chosen.
  A variable is in its band or it is not; nothing is ever overdue.
  One-off, goal-directed work that a decision creates goes to the
  tasks app (human work) or the parent actor (agent work).
- A queue of emitted tasks — ruled out: it is the list this system
  exists to replace, and a fourth task store beside beads, the tasks
  app and the parent.

## Decision Outcome

`homeostat/`: one Go binary, an event ledger and an observation series
in SQLite on `longhorn-encrypted`, a deterministic tick, adapters for
sensors and effectors, a model client, and its own web UI with a
decision inbox and a chat panel, at `homeostat.gw.mesh.internal`.

1. **Three levels of event, cut by who may write them.** *Purpose*
   (loops, bands, grants, shadow, decisions) — a verified human only.
   *Adapt* (proposals, and tuning of a closed list of model
   parameters) — the system. *Regulate* (acts, outcomes, escalations)
   — the system. The cut is a type: a purpose append needs an
   `authz.Human`, which only the request verifier can construct.
2. **A human is a request the bridge accepted.** The app forwards the
   request's gateway-signed `X-Mesh-Token` to the bridge's `/authz`
   itself; the Ingress gate alone is not enough, because pods reach
   the Service directly and the CNI enforces no NetworkPolicy.
3. **Git bounds, the ledger chooses** (above).
4. **Models propose.** Simple work (status questions, wording) and
   complex work (drafting a loop from a conversation, diagnosing a
   loop) are two roles through OpenRouter, one model id per role, the
   same one for both since 2026-12-16 (owner):
   `deepseek/deepseek-v4.1-flash-1214`; both ids are flags. A model's only write is `propose`. Models are given derived
   values, never records.
5. **Budgets are loops**: attention, token spend, later money.
6. **Shadow first**: a new loop records what it would have done until
   a decision turns it on.
7. **On-demand agents are an effector**: a session or task at the
   parent actor, under the same tiers as any other act.

### Consequences

- Good: the owner's surface is decisions; the audit trail is the
  store; reach cannot grow without a signed commit; the core runs with
  the model unreachable; no new sensor has to be built for v0.
- Bad: the desired state for the cluster and the code is not in git —
  a from-scratch cluster comes up with no loops until the volume is
  restored. Accepted: it is payload, and the ledger exports as JSONL.
- Bad: a credential mounted is a credential a bug can use. Each
  effector kind is a blast radius; v0 mounts none that actuates.
- Neutral: two-sided bands are two loops; variables are numbers.

### Open: who signs an agent's merge

The code domain ends, for now, at "a PR is ready and a decision card
asks to merge it". ADR-0030 makes the hub serve only a tip signed by a
key in `talos/allowed-signers`, and a merge by a bot is not that. The
owner wants to decide above the PR; the trust model wants the owner's
key on the tip. Candidates: an owner-side helper that turns approved
decisions into signed merges in one act; or a scoped signer the hub
accepts for paths outside `talos/`. Either is a root ADR. Until then
nothing merges without the owner's signature.

### Confirmation

- `go test ./...` in `homeostat/`: a purpose event cannot be appended
  without an `authz.Human`; a tick with a failing model still acts.
- `rg 'authz\.ForTest' --glob '!*_test.go' homeostat` is empty.
- The UI's Integrity page lists every mounted credential and granted
  effector; it matches `k8s/apps/homeostat/`.
- A sandboxed agent pod `curl`ing a decision endpoint on the Service
  gets 401.
