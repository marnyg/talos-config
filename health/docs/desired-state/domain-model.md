# Health — domain model

<!-- Sub-scope of the root docs (docs/desired-state/). Scope: the
     owner's health-data archive (spike talos-config-ujfj), a data-plane
     service under invariant 2's exception: its state is payload on a
     Longhorn volume, not control-plane state. -->

A single-owner archive of **what the watch recorded**: the FIT files a
Garmin vívoactive 5 writes, kept byte-for-byte. Nothing here interprets
them yet — the archive exists so that every later reading (charts,
imports into `workouts/`, a different parser) starts from the originals.

```
watch ──BLE──> Gadgetbridge ──export zip──> Syncthing folder ──> cluster peer
                 (phone)                      `gadgetbridge`     (syncthing-data)
                                                                      │ read-only
                                                               Courier (CronJob)
                                                                      │ PUT, by sha256
                                                                      ▼
                                                    Archive ─< Stored file ─ Index entry
                                                    (volume `health`, backed up)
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
   file. Any pod can reach the Service, so reading is a separate,
   deliberate surface (task `psv6`), not a default.
5. No Garmin credential exists anywhere in the cluster. Files arrive
   through the owner's own devices; the cluster never fetches from
   Garmin.
