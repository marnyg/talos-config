# health

The owner's health-data archive: the FIT files a Garmin watch records,
kept byte-for-byte and append-only. What it is and what must stay true:
[`docs/desired-state/domain-model.md`](docs/desired-state/domain-model.md).
Deployed from `k8s/apps/health/`.

```
health serve  -data DIR [-listen :8080]          the archive (namespace health)
health ingest -src DIR -to URL [-source NAME]    the courier (CronJob in syncthing)
```

## Looking at it

The image is scratch and the archive returns no files, so:

```
kubectl -n health logs deploy/health              # one line per stored file
kubectl -n syncthing logs job/<health-ingest-…>   # what a run saw and sent
kubectl -n health port-forward svc/health 18080:8080 &
curl -s http://127.0.0.1:18080/v1/stats
```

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
