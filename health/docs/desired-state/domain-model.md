# Health — domain model

<!-- Sub-scope of the root docs (docs/desired-state/). Scope: the
     owner's health-data archive (spike talos-config-ujfj), a data-plane
     service under invariant 2's exception: its state is payload on a
     Longhorn volume, not control-plane state. -->

A single-owner archive of **what the watch recorded**: the FIT files a
Garmin vívoactive 5 writes, kept byte-for-byte. The archive itself
interprets nothing; every reading (the charts today, own pages or an
import into `workouts/` later, a different parser) starts from the
originals. The **read side** is the first such reading.

```
watch ──BLE──> Gadgetbridge ──export zip──> Syncthing folder ──> cluster peer
                 (phone)                      `gadgetbridge`     (syncthing-data)
                                                                      │ read-only
                                                               Courier (CronJob)
                                                                      │ PUT, by sha256
                                                                      ▼
                                                    Archive ─< Stored file ─ Index entry
                                                    (volume `health`, backed up)
                                                                      │ read-only mount
                                                                      ▼
                                              Read side ── View ─< Series, Day, Night, Activity
                                              (same pod, in memory)        │ JSON, bearer token
                                                                           ▼
                                                                  Grafana (`Health / Garmin`)
```

## Glossary

- **FIT file** — Garmin's binary record format; one file per activity,
  and several per day of all-day monitoring (heart rate, steps, stress,
  respiration at about one sample a minute), sleep and HRV. The unit
  this scope stores. Recognised by its header only (`.FIT` at byte 8).
- **Export zip** — Gadgetbridge's "auto ZIP export": one zip, rewritten
  at an interval, holding every FIT file the phone has plus
  Gadgetbridge's own database and settings. A **snapshot**, never the
  record: a wiped or reinstalled phone exports an empty one, and
  Syncthing carries that to every peer.
- **Source** — the name of a channel files arrive through
  (`gadgetbridge` today; the Garmin account export will be another).
  Recorded per file, never used to decide anything.
- **Archive** — the store on the `health` volume: content-addressed
  (`fit/<aa>/<sha256>.fit`) and append-only. It accepts a file, tells
  whether it has one, and counts what it holds. It does not return,
  replace or delete files.
- **Stored file** — a FIT file in the archive, identified by the sha256
  of its bytes. The same bytes arriving twice, by any source or under
  any name, are one stored file.
- **Index entry** — one line of `index.jsonl` per stored file: sha256,
  size, source, the sender's path for it, and when it was received. The
  path is the sender's name (the entry name inside the zip) and is
  metadata only.
- **Export copy** — a source's export kept whole, beside the archive
  at `exports/<name>.zip` on the same volume. Garmin's account export
  also carries Garmin's own computed data (sleep scores, daily
  summaries, health status, hydration) as JSON, which the archive does
  not take; the copy keeps it. Placed by hand, read-only (0440), never
  touched by the binary. First one: `garmin-export-2026-12-05.zip`.
- **Courier** — `health ingest`: reads a directory of export zips and
  loose FIT files and offers each FIT file to the archive. It holds no
  state; what is new is whatever the archive does not have.

- **Read side** — `health read`: a second container in the archive's
  pod with the volume mounted read-only. It follows the index, decodes
  each stored file once (a stored file never changes) and serves what
  they say as JSON on its own port. It writes nothing, anywhere.
- **View** — everything the read side knows, merged from all stored
  files and held in memory. **Derived**: built from the archive at
  start, rebuilt when a file arrives, gone with the process. Files may
  overlap or arrive in any order; a view depends only on the set.
- **Series** — one quantity over time, a sample per timestamp: heart
  rate, stress, Body Battery, respiration, SpO2, HRV (5-minute values
  while asleep), the two resting heart rates. Two files covering the
  same minute contribute one sample.
- **Day counter** — how the watch reports steps, distance and active
  calories: a running total since local midnight, per activity type.
  The read side turns it into **increments**. The watch closes a day
  with a reading stamped exactly at the midnight that ends it, so a
  **day** is `(midnight, next midnight]` in the read side's zone.
- **Day** — one local calendar day's summary of the series (sums of
  increments; min/max/mean of the rest; the day's resting heart rate).
  "Local" is the read side's `-tz`, not the viewer's.
- **Night** — one sleep file: a window (the watch's sleep start/stop
  event), stretches of a **level** (awake, light, deep, REM), and
  Garmin's scores when the watch had computed them. A level's
  timestamp is when its stretch **ends**. The watch rewrites a night as
  it refines it; of overlapping nights the scored one is kept.
- **Activity** — one session the owner started on the watch: sport,
  time, distance, heart rate, energy. Its track (positions) is in the
  stored file and is not part of the view.

## Invariants (this scope)

1. A stored file is never modified, replaced or removed by this
   software. Its name is the hash of its bytes; bytes under a name that
   do not hash to it are damage and are reported, not repaired.
2. A file counts as held only once its index entry is durable; the
   bytes are written first. A crash between the two is completed by
   the next offer of the same file.
3. The export zip and the Syncthing folder are transport. Nothing may
   treat them as the record, and the archive never reads them itself —
   only the courier does.
4. The archive's network surface has no route that returns a stored
   file, and neither has the read side's: stored files leave the
   volume only by the owner's hand. Reading is a separate, deliberate
   surface — its own container, port and Service — and it serves
   derived values only: no file, no position.
   _(Amended 2026-12-05, task `psv6`, ADR-0001 of this scope; was
   "reading is … task psv6, not a default".)_ **Who can read, stated so it is not mistaken for
   more:** the read side wants a bearer token only Grafana holds, but
   Grafana takes any pod's word for who it is (ADR-0041: no
   NetworkPolicy on this CNI), so the derived series are readable by
   anything running in the cluster. The owner accepted that for derived
   series on 2026-12-05; it is why files and positions are not served,
   and it closes with the CNI, not here.
5. No Garmin credential exists anywhere in the cluster. Files arrive
   through the owner's own devices; the cluster never fetches from
   Garmin.
6. The view is derived and disposable. Nothing may be stored only in
   it; losing the read side loses nothing. The read side mounts the
   volume read-only and never writes to it.
7. What the read side reports is what the watch recorded, not an
   estimate of it: a value the files do not carry is absent, not
   filled in. Checked 2026-12-05 against Garmin's own account export
   over 138 days and 126 nights — daily steps, distance, resting and
   min/max heart rate, and every night's seconds per level and score
   agree (README, "How it was checked").
