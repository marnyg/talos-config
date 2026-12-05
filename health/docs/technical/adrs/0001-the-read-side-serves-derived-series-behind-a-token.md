# ADR-0001: The read side serves derived series, behind a token, to Grafana first

- Status: Proposed (built and live 2026-12-05; the owner chose "Grafana
  first, own pages in the end" and accepted the exposure below in
  session — flip to Accepted on review)
- Date: 2026-12-05
- Beads: task `talos-config-psv6`; follow-up `talos-config-mt8y` (own
  pages); spike `talos-config-ujfj`
- Related: root ADR-0041 (Grafana is logged in by the gateway header;
  any pod can reach `grafana:80`), root invariant 2 (data-plane
  exception), this scope's invariants 1, 3, 4, 6, 7

## Context and Problem Statement

The archive was built write-only on purpose: its Service is reachable by
every pod, so it accepts and counts FIT files and returns none
(invariant 4, which left reading to `psv6` as "a separate, deliberate
surface"). The owner then asked for a Grafana dashboard over the data,
and for own pages later. Nothing parsed FIT, Grafana had no datasource
to point at, and the place the owner wanted to look — the shared
Grafana — is itself open to any pod. Three things had to be decided:
where the files are decoded and the result kept, what leaves the
volume, and who can read it.

## Decision Drivers

- Invariant 1 and 3: stored files are never touched, and the archive is
  the only record; whatever reads them must not become a second one.
- Invariant 4: no route returns a stored file; reading is deliberate.
- The volume is RWO and the archive must stay free to move nodes.
- Most of the archive is backfill: samples carry the watch's
  timestamps, months old on arrival.
- Two consumers in the end: Grafana now, own pages later.
- No NetworkPolicy on this CNI (root ADR-0041): a Service is reachable
  by any pod, and Grafana trusts any pod's `X-Mesh-Name`.
- Health data is the most personal payload on the cluster.

## Considered Options

### Option A: a read-only sidecar holding a derived in-memory view, JSON behind a bearer token, Grafana through the Infinity plugin (chosen)

`health read` runs as a second container in the archive's pod with the
volume mounted read-only. It follows `index.jsonl`, decodes each stored
file once (`github.com/muktihari/fit`), and assembles a view in memory:
series, days, nights, activities. It serves them as JSON on its own
port and Service; every data route wants a bearer token, sealed once
for `health` and once for Grafana. It serves no stored file and no
position.

- Pros: nothing derived is written anywhere, so the archive stays the
  only record and losing the read side loses nothing. The read side
  cannot write the archive by construction. One API serves Grafana and
  later pages. All 1338 files decode and assemble in well under a
  second, ~80 MiB resident.
- Cons: the module gains its first dependency and a `vendorHash`.
  Grafana needs a plugin it downloads at start. A sidecar shares the
  pod's readiness with the archive. Memory grows with the archive.

### Option B: push the samples into a metrics store (Prometheus, or VictoriaMetrics in `health`)

- Pros: Grafana's built-in datasource and PromQL; no plugin.
- Cons: Prometheus keeps 15 days and a scrape cannot carry historic
  timestamps. VictoriaMetrics takes backfill, but nights, HRV status and
  activities are rows, not metrics, and the store would serve Grafana
  only. It is also a second copy of the data with its own lifecycle.

### Option C: a derived SQLite database beside the archive

- Pros: ad-hoc queries; survives a restart without re-decoding.
- Cons: a second dependency, and derived state written onto the
  archive's volume, for a rebuild that takes under a second today.
  Deferred, not rejected — see Confirmation.

### Option D: read Gadgetbridge's already-parsed database out of the export zip

- Cons: the zip is transport (invariant 3), it holds nothing from before
  the switch to Gadgetbridge, and the views would be tied to another
  project's internal tables.

### Option E: the read side as its own Deployment, or as routes in `serve`

- Cons: a second pod on an RWO volume pins it to a node and blocks the
  archive from moving. Routes in `serve` put a third-party decoder in
  the process that must never lose a write, with the volume writable.

### Option F: keep health data out of the shared Grafana until the CNI enforces NetworkPolicy

- Pros: no pod could read the series.
- Cons: no dashboard now. Own pages behind the admins Ingress have the
  same bypass (any pod can dial the Service behind an `auth-url` gate),
  so this defers everything, not just Grafana.

## Decision Outcome

Chosen: **Option A**, because it is the only one that keeps the archive
the single record, serves both consumers from one surface, and adds no
state.

**Who can read, decided by the owner 2026-12-05:** the token makes
reaching the port not enough, but Grafana is the open door — through it
the derived series are readable by anything running in the cluster, as
every pod's logs already are through Loki. That is accepted **for
derived series**. It is the reason stored files and positions are not
served, and it closes with the CNI, not in this scope.

### Consequences

- Invariant 4 is amended to say this; invariants 6 (the view is
  disposable, the read side never writes) and 7 (what is reported is
  what the watch recorded) are new.
- `health/` has a `go.sum`; `.githooks/pre-push` and CI's `vendor-hash`
  job cover `health-bin`.
- Grafana carries `yesoreyeram-infinity-datasource`, pinned, and
  `HEALTH_READ_TOKEN`; rotating the token is two reseals and two
  restarts (`read-token.sealed.yaml`).
- A read side that will not start makes the pod NotReady and so takes
  the write Service's endpoint with it; the courier retries and catches
  up on the next hourly run.
- Activity maps need positions, which this decision withholds: own
  pages (`mt8y`) must reopen that part, not slip past it.
- Days and nights are counted in the read side's `-tz`, not the
  viewer's.

### Confirmation

- Correct when: the dashboard draws from the read side alone; a request
  without the token gets 401; deleting the pod loses no data and the
  view is back within seconds; the figures agree with Garmin's own
  (checked over 138 days and 126 nights, README "How it was checked").
- Revisit if: the CNI gains NetworkPolicy (restrict `health-read` to
  Grafana, then reconsider positions); decoding at start stops being
  cheap or the view outgrows its memory limit (Option C); a page needs
  queries the fixed routes cannot answer; a second person's data ever
  lands here.
