# health

The owner's health-data archive: the FIT files a Garmin watch records,
kept byte-for-byte and append-only. What it is and what must stay true:
[`docs/desired-state/domain-model.md`](docs/desired-state/domain-model.md).
Deployed from `k8s/apps/health/`.

```
health serve  -data DIR [-listen :8080]          the archive (namespace health)
health ingest -src DIR -to URL [-source NAME]    the courier (CronJob in syncthing)
health read   -data DIR -token-file FILE         the read side (same pod as the archive)
              [-listen :8081] [-tz Europe/Oslo]
```

The archive and the courier use the standard library only. The read
side decodes FIT with `github.com/muktihari/fit` (`fit.go`), the one
dependency; after changing it, bump `vendorHash` in `nix/default.nix`.

## Looking at it

The image is scratch and the archive returns no files, so:

```
kubectl -n health logs deploy/health              # one line per stored file
kubectl -n syncthing logs job/<health-ingest-…>   # what a run saw and sent
kubectl -n health port-forward svc/health 18080:8080 &
curl -s http://127.0.0.1:18080/v1/stats
```

The charts are the Grafana dashboard **Health / Garmin** (folder
Health) at `grafana.gw.mesh.internal`; edit
`k8s/apps/health/dashboard.py`, not the UI.

## The read side

`health read` holds everything the stored files say in memory and
answers on `:8081` (`health-read.health.svc`). Every `/v1` route wants
`Authorization: Bearer <token>`; times are unix milliseconds in and
out; `?from=&to=` bound every route and default to everything.

| Route | One row is |
|---|---|
| `/v1/series/{metric}?step=MS` | a step of `heart_rate`, `resting_hr`, `resting_hr_day`, `stress`, `body_battery`, `respiration`, `spo2`, `hrv` (`v` mean, `min`, `max`) or of `steps`, `distance`, `active_kcal` (`v` sum). A row with `v: null` marks a stretch without readings. |
| `/v1/daily` | a local day: `steps`, `distance`, `active_kcal`, `resting_hr`, `hr_min/max/avg`, `stress_avg/max`, `body_battery_min/max`, `respiration_avg`, `spo2_avg/min` |
| `/v1/sleep` | a night: `start`, `end`, `asleep_s`, `deep_s`, `light_s`, `rem_s`, `awake_s`, Garmin's scores |
| `/v1/sleep/stages` | the start of a stretch of one level (`stage` 1 deep … 4 awake; 0 closes a night) |
| `/v1/hrv` | the watch's HRV status for a night: last night, 7-day average, its baseline |
| `/v1/activities` | a recorded activity (no track) |
| `/v1/stats` | — what is loaded: files decoded and failed, points per series, the newest sample |

It serves no stored file and no position. Who can reach it, and why
that is accepted: `k8s/apps/health/read.yaml`.

To run it against a copy of the archive: `go run . read -data DIR -open`
(`-open` drops the token; it is refused in the manifests' form).

### How it was checked

Garmin's account export carries Garmin's own daily and nightly figures
as JSON. On 2026-12-05 the read side's `/v1/daily` and `/v1/sleep` were
compared with them over every day both had (138 days, 126 nights):
steps, distance and active calories matched on all complete days;
resting heart rate and min/max heart rate on all; seconds per sleep
level on all but three nights (off by at most 33 s) and the sleep score
on all; Body Battery's daily low differed on three days. Two things
that comparison settled, both easy to get wrong: a sleep level's
timestamp is the END of its stretch, and the reading stamped exactly at
local midnight belongs to the day that just ended.

## Backfill from Garmin's account export

Garmin's "Export Your Data" zip holds every file the watch ever
uploaded, in `DI_CONNECT/DI-Connect-Uploaded-Files/*.zip` inside the
zip. `ingest` reads it as downloaded — do not extract it. From a
machine with cluster access, with the zip alone in a directory:

```
kubectl -n health port-forward svc/health 18080:8080 &
cd health && go run . ingest -src ~/garmin-export -to http://127.0.0.1:18080 -source garmin-export
```

Re-running is safe: a file the archive has is not sent again. The run
prints how many FIT files it saw, stored and skipped, and exits
non-zero if any part could not be read.

Then keep the zip itself beside the archive — its JSON half (Garmin's
computed sleep scores, daily summaries, health status) is not FIT and
is not in the archive. The volume is RWO, so the helper pod runs on the
archive pod's node (`kubectl -n health get pod -l app=health -o wide`):
a busybox pod as uid 65534 mounting claim `health`, then

```
kubectl -n health exec -i <pod> -- sh -c 'cat > /var/lib/health/exports/.x.part && mv /var/lib/health/exports/.x.part /var/lib/health/exports/garmin-export-<date>.zip && chmod 440 /var/lib/health/exports/garmin-export-<date>.zip' < export.zip
```

and compare `sha256sum` on both ends before deleting the pod.
