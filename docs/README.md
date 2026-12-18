# Documentation

Structured docs for humans and agents. Layout:

- **`context/`** — Why this project exists, users, owners. Stable.
- **`desired-state/`** — Goals, invariants, domain model. The north star agents read every session.
- **`technical/`** — ADRs, guides, and the deployed-state snapshot. Landed
  knowledge ([`gotchas.md`](technical/guides/gotchas.md) — traps that have
  each cost real time; [`reinstall.md`](technical/guides/reinstall.md) —
  how to wipe and recover cp1 without losing the media library;
  [`deployed-state.md`](technical/deployed-state.md) — where the running
  system stands, facts dated because they decay).
- **`day-to-day/`** — Active cross-session context. Handoffs, focus, notes, exploration log.
- **`spikes/`** — Spike memos: one file per `bd` spike (`<slug>.md`, ≤ 250
  lines, recommendation + proposed ADR body), with draft manifests in a
  sibling `<slug>/` dir. Drafts park here because only directories
  listed in `k8s/clusters/homelab/cluster.yaml` deploy (ADR-0040, one
  Application per `k8s/apps/<name>`) — nothing under `docs/` does.
  Promote with `git mv` + a line there. Rulings live on the bead's notes.
- **`explorations/`** — Dated readings of this repo and of sap, one
  method each (2026-12-18, epic `talos-config-8fc9`); index in
  [`explorations/README.md`](explorations/README.md). Not maintained and
  not authoritative: `desired-state/` and the ADRs are.

See `AGENTS.md` for how agents use this tree.

Pre-scaffold documents (authoritative, being gradually absorbed):

- [`vision.md`](vision.md) — north star + trust model narrative
- [`mesh-v2-nebula.md`](mesh-v2-nebula.md) — **history**: Mesh v2 (nebula) design record, source for ADR-0002; superseded by ADR-0016, nebula deleted 2026-09-21
- [`mesh-v3-iroh.md`](mesh-v3-iroh.md) — Mesh v3 (iroh) design record + migration plan (`talos-config-359`); Phase 4 landed 2026-09-21, outcome to be folded into the exploration log (`359.11.4`)

## Sub-scopes

In monorepos, services/apps/packages may have their own `docs/` mirroring this layout. Link relevant sub-scopes here:

- **protocol** — no longer a sub-scope: since 2026-11-28 (ADR-0052)
  the sovereign-actor protocol is its own repo,
  [github.com/marnyg/sap](https://github.com/marnyg/sap), with its own
  `docs/` (desired-state, ADRs from 0001, the design sketch). This repo
  consumes it by tag; this root scope is authoritative for the talos
  deployment only. Read sap's `docs/desired-state/` before changing how
  the hub uses the protocol.

- [**workouts**](../workouts/docs/) — the self-hosted workout tracker
  (epic `talos-config-yz75`): a data-plane app on Longhorn behind the
  group gate, not part of the control plane. Only
  [`desired-state/domain-model.md`](../workouts/docs/desired-state/domain-model.md)
  so far (exercises, workouts/sets, templates, metrics; records are
  derived). Read it before touching `workouts/`.

- [**tasks**](../tasks/docs/) — the single-user task system: an
  ECS-shaped, event-sourced store with several views (triage deck,
  DAG, kanban, groom, narrative) over the same entities. Design only
  so far — [`desired-state/domain-model.md`](../tasks/docs/desired-state/domain-model.md).
  Deployed from `k8s/apps/tasks/` at tasks.gw.mesh.internal; the
  architectural decision is its ADR-0001 (`tasks/docs/technical/adrs/`).

- [**health**](../health/docs/) — the owner's health-data archive
  (spike `talos-config-ujfj`): the FIT files a Garmin watch records,
  kept byte-for-byte and append-only on a backed-up volume. They arrive
  from Gadgetbridge on the phone through a Syncthing folder; a courier
  CronJob copies them into a write-only receiver. A read side beside
  it decodes them into series for the Grafana dashboard "Health /
  Garmin" (`psv6`).
  [`desired-state/domain-model.md`](../health/docs/desired-state/domain-model.md)
  and one decision, its ADR-0001 (`health/docs/technical/adrs/`: what
  the read side serves and who can read it). Deployed from
  `k8s/apps/health/`; no Ingress.

- [**finance**](../finance/docs/) — the owner's bank record (spike
  `talos-config-z7jp`): what SpareBank 1's personal API reports about
  the owner's accounts, each element kept as the bank sent it in an
  append-only log on a backed-up volume. A capturer reads the bank
  every 6 hours (GET only) with a refresh token the owner mints by
  BankID once a year; a read side beside it serves the ledger to
  Grafana (datasource `Finance`) and as NDJSON.
  [`desired-state/domain-model.md`](../finance/docs/desired-state/domain-model.md)
  and one decision, its ADR-0001 (`finance/docs/technical/adrs/`: where
  the bank credential lives and who can read the ledger). Deployed from
  `k8s/apps/finance/`; no Ingress. Operating it: `finance/README.md`.

- [**homeostat**](../homeostat/docs/) — the owner's regulator for household,
  cluster and code (epic `talos-config-geon`): loops that hold a
  variable inside a band, a ledger the owner decides in, models that
  only propose. Design so far —
  [`desired-state/domain-model.md`](../homeostat/docs/desired-state/domain-model.md),
  [`desired-state/invariants.md`](../homeostat/docs/desired-state/invariants.md)
  and its ADR-0001 (Proposed). The Go vocabulary is `homeostat/model`.
  Not deployed.

<!-- e.g. - [config-server](../config-server/docs/) -->
