# finance

The owner's bank record: what SpareBank 1's personal API reports about
the owner's accounts, kept append-only, and the ledger read from it.
What the words mean and what must hold: `docs/desired-state/domain-model.md`.
Why the credential lives where it does: `docs/technical/adrs/0001-…`.
Deployed from `k8s/apps/finance/`.

```
finance capture   the bank → log.jsonl          (holds the credential, GET only)
finance read      log.jsonl → the ledger, JSON  (no credential, read-only volume)
finance login     BankID → a refresh token      (the owner, once a year)
```

## Login (once a year, and whenever /v1/status says `needs_login`)

The bank's login expires 365 days after it was made, and the refresh
token dies if it goes 60 days unused. Either way the capturer stops and
says so; nothing is lost: the first run after a login reads back over
the whole outage (up to the 5 years one request can span).

On a machine with a browser, with the client's id and secret in two
files on tmpfs (they are in the bank's developer portal):

```sh
d=$XDG_RUNTIME_DIR/sb1; mkdir -p -m 700 $d      # tmpfs: gone at logout
go run ./finance login -client-id-file $d/client_id \
  -client-secret-file $d/client_secret -token-file $d/refresh_token
kubectl -n finance delete secret sb1-token --ignore-not-found
kubectl -n finance create secret generic sb1-token \
  --from-file=refresh_token=$d/refresh_token        # not `apply`: it would keep a copy in an annotation
rm $d/refresh_token                               # the cluster's copy is the only one now
kubectl -n finance rollout restart deploy/finance # run now, not in up to 15 min
```

The token works once. After the capturer has used it, any other copy is
dead — and using a copy elsewhere kills the capturer's.

## Looking at it

Grafana: dashboard "Finance / Bank" (`k8s/apps/finance/dashboard.py`),
datasource `Finance` (Infinity), paths below. From a laptop:

```sh
kubectl -n finance port-forward svc/finance-read 8081 &
tok=$(kubectl -n finance get secret finance-read-token -o jsonpath='{.data.token}' | base64 -d)
curl -sH "Authorization: Bearer $tok" localhost:8081/v1/status
curl -sH "Authorization: Bearer $tok" 'localhost:8081/v1/transactions?format=ndjson' > ledger.ndjson
duckdb -c "select strftime(date::date, '%Y') y, category, round(sum(amount)) kr
           from 'ledger.ndjson' where amount < 0 group by all order by y, kr"
```

| path | what |
|---|---|
| `/v1/transactions?from=&to=&account=&status=&format=ndjson` | the ledger, newest first; days are `YYYY-MM-DD`, `account` is the account's name |
| `/v1/months?from=&to=&account=` | per calendar month and bank category: `out`, `in`, `net`, `count`; `&wide=out\|in\|net` gives one object per month with a field per category |
| `/v1/categories?from=&to=&account=` | the same per category over the whole range |
| `/v1/accounts` | accounts as last listed, with balance |
| `/v1/balances?account=` | every balance reading since the first run (`&wide=1`: a field per account) |
| `/v1/status` | the capturer's last run, `needs_login`, `login_until`; ledger counts |
| `/capturez` | no token: 200 `ok`, or 503 and why the capturer needs the owner (login refused or about to expire, no complete run in 13 h). Says nothing of the ledger |

`from` and `to` are days or epoch milliseconds (Grafana's `${__from}`).

`ledger.ndjson` is your bank statement in the clear. Keep it off disks
that are synced or backed up in the clear.

## Into Actual Budget

`actual-push/` (CronJob `actual-push`, hourly) adds the ledger's booked
rows to one budget file on the Actual server, through Actual's own
library. What it does to the budget:

- **Accounts**: one per bank account, created on first sight — current
  account and credit card on budget, the rest off. Each starts with a
  "Starting Balance" row the day before `SINCE` (2023-12-01), worked
  out so the account's balance equals the bank's. That row is also how
  the pusher finds the account again: rename accounts freely, do not
  delete that row.
- **Rows**: each booked row once, by the bank's reference. Payee is
  the counterparty or the bank's cleaned text; the raw text is the
  imported payee. Pending rows are not pushed.
- **Categories**: a group "Bank" with the bank's own categories, set
  on a row when it is first added. The bank's "Inntekter" goes to
  Income, its "Ukategorisert" stays uncategorised. Your rules in Actual
  run on import and win over the bank's category.
- **Transfers**: money leaving one of your accounts and arriving in
  another within three days (a card payment, a move to savings) is one
  transfer, not an expense and an income. To or from an off-budget
  account it gets the category Savings.
- **Yours stays yours**: a row you recategorise, edit or delete in
  Actual is never touched or added again. The only row the pusher
  edits is the first half of a transfer whose second half arrived a
  run later.

Every run ends by comparing each account's balance in Actual with the
bank's and logging how many agree (`balanced` / `unbalanced`, counts
only): `kubectl -n finance logs job/<latest actual-push job>`. Not
agreeing is not always a fault — a row you deleted, a row booked at
the bank after the capturer's last run.

The library is a copy of the app and must be the server's version:
`actual-push/default.nix` says how to move both. In 26.10.0 its
`updateTransaction` and `deleteTransaction` return before the change is
made; `push.mjs` waits for the change to show (`settle`).

## What is known about the bank's API

Measured 2026-12-13 with a real personal client (notes on spike
`talos-config-z7jp`); `sb1.go` relies on all of it.

- Access token 10 minutes. Refresh token: replaced on every refresh, 60
  days idle, 365 days absolute. No scopes.
- A request spans at most 5 years; history goes back about 14.
- `id`, `detailsUrl` and `classificationInput.id` are new on every
  call. `nonUniqueId` is distinct per booked row and stable; every
  pending row carries the same one.
- The credit card's rows come through `/transactions` with the card
  account's key (`/accounts?includeCreditCardAccounts=true`), although
  the credit API itself answers 403.
- `/transactions*`: a burst of 20 calls, then about one a minute. The
  first run therefore takes a quarter of an hour; a normal one makes
  two calls per account.
- A 200 can be partial: check `errors`.

## How it was checked

2026-12-13, from a laptop with the owner's real client, the log on tmpfs:

- **The first run** walked four accounts (current, BSU, savings, credit
  card) in 26 requests and about 16 minutes: 10 311 transaction
  observations back to 2013-01-01, 26.5 MB of log.
- **A second run** right after added 9 fetch lines and no observation:
  the volatile fields are the only thing that differs between calls,
  on every account type and on the classified rows.
- **Against the bank's own CSV export** of the current account for the
  last five years (`/transactions/export`, a different endpoint and
  format): 3809 records there, 3809 booked rows in the ledger for the
  same days, every (day, amount) pair matched one to one, sums equal.
- The ledger had no reference twice, 13 pending rows (two of them
  identical: two rows), and a bank category on every row.

- **The token store against the cluster's API server**, from a laptop
  with a token for the workload's own ServiceAccount: load, patch,
  load; reading another Secret in the namespace is refused.

- **The first run in the cluster** (same day): the same 20 659 log
  lines, 10 311 observations and 10 313 rows as the laptop's; the
  Secret's value changed under the capturer's own patch; `/capturez`
  200 and the Gatus row green; the ledger refused without the token.
  Through Grafana's own query path every panel's query returns the
  fields it selects, the wide ones included. Whether the panels look
  right is the owner's eye, not the agent's: it did not look at rows.

- **Into Actual** (same day): `node --test` runs the pusher against a
  real copy of Actual on a scratch budget (first run, re-run, the
  owner's edits and deletions, a transfer whose halves arrive a run
  apart). Then the real ledger into the owner's new, empty budget from
  a laptop: 4 accounts, 2494 rows, 43 transfers; a second run from a
  fresh download of the budget, and a third with the nix-built binary,
  added nothing. A Job made from the CronJob in the cluster then did
  the same: nothing to add, 4 of 4 balances equal to the bank's. The
  agent did not look at the budget in the app.

Not checked: a pending row turning booked, the second and later runs in
the cluster, a rotation of the year-long login, and anything the bank
does differently for another customer.

## Tests

`go test ./...` (also `nix build .#finance-bin`): a fake bank with the
measured behaviour — rotating refresh tokens, ids that change per call,
the date filter, partial answers, 429s — and a fake kube API for the
token Secret.
