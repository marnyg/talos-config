# Finance — domain model

<!-- Sub-scope of the root docs (docs/desired-state/). Scope: the
     owner's bank record (spike talos-config-z7jp), a data-plane service
     under invariant 2's exception: its state is payload on a Longhorn
     volume, not control-plane state. -->

A single-owner record of **what the bank said**: the accounts and
transactions SpareBank 1 reports through its personal API, each kept as
the bank sent it, the first time it was seen. The log interprets
nothing; every reading (the ledger today, a budget in Actual or an
analysis in DuckDB later) starts from it. The **read side** is the
first such reading.

```
owner ──BankID, once a year──> refresh token ──> Secret `sb1-token`
                                                      │ get / patch (replaced on every use)
SpareBank 1 personal API <──GET only── Capturer (every 6 h)
  accounts, transactions,                  │ append what is new
  classified transactions                  ▼
                                 Log ─< Observation, Fetch, Mark
                                 (volume `finance`, backed up)
                                           │ read-only mount
                                           ▼
                          Read side ── Ledger ─< Row, Account, Balance, Month
                          (same pod, in memory)        │ JSON / NDJSON, bearer token
                                                       ▼
                                          Grafana (datasource `Finance`), DuckDB
```

## Glossary

- **Personal client** — the OAuth client the owner registered at
  developer.sparebank1.no. Bound to one bank, one person and one
  redirect URI. Its id and secret are static (`sb1-client`, sealed).
- **Login** — the owner authenticating with BankID in a browser and
  handing the resulting code to `finance login`. The only act that
  needs a person; it yields the first refresh token.
- **Refresh token** — the long-lived key. The bank **replaces it on
  every use**, lets it die after 60 days unused, and ends it 365 days
  after the login whatever happens. It carries no scope: it can read,
  and it could move money between the owner's own accounts.
- **Access token** — what a refresh buys: ten minutes of API access.
  Never stored.
- **Capturer** — `finance capture`: the only holder of the credential.
  It refreshes, saves the new refresh token, then reads. It sends
  nothing but GET to the banking API.
- **Run** — one pass of the capturer over every account.
- **Walk** — an account's first run: 5-year requests going back until
  one returns nothing (the bank's history ends about 14 years back).
  Afterwards a run re-reads the last 90 days (**overlap**).
- **Log** — `log.jsonl` on the `finance` volume: append-only, one JSON
  line per record. The record of this scope.
- **Observation** — one element of a bank response (an account, a
  transaction, a classified transaction), kept verbatim with the time
  it was first seen. Identified by the hash of its **canonical form**.
- **Canonical form** — the element with its **volatile fields**
  removed and keys sorted. The bank gives every transaction a new `id`,
  `detailsUrl` and `classificationInput.id` on every call (and every
  account a new `owner.ssnKey`); without leaving those out, every row
  would be new every run.
- **Fetch** — the line for one request: which account and days, the
  bank's own errors list, and the short hashes of every element it
  returned, in the bank's order. It is how a reader knows what a
  response contained, including what was not new.
- **Partial answer** — a 200 whose errors list is not empty. Kept, and
  never taken as the whole truth about its days.
- **Mark** — the line that says an account's walk reached its floor.
- **Reference** — the bank's `nonUniqueId`. Despite the name it is
  distinct per booked transaction and stable across calls (measured
  2026-12-13: 3809 of 3809 distinct, unchanged over a token refresh).
  Every pending row carries the same one, so a pending row has none.
- **Read side** — `finance read`: follows the log, holds the ledger in
  memory, serves it. No credential, volume read-only.
- **Ledger** — the read side's merge of the log. **Derived.** Its
  rule: a later complete fetch supersedes earlier ones for the days it
  covers. So a pending row lives until the next fetch, and a row the
  bank withdraws or re-keys does not linger.
- **Margin** — the 14 days at the old end of a fetch that are not
  superseded: the bank filters on the day a transaction was made and
  reports the day it was booked, so a row can sit just inside a
  request's dates without being returned by it.
- **Row** — one transaction in the ledger: day (Europe/Oslo), amount
  (negative is money out), text, counterparty, status (`booked` or
  `pending`), and the bank's category when it gave one.
- **Category** — the bank's classification of a row, taken from the
  classified endpoint: the bank's opinion, which it may change. Not a
  budget category.
- **Balance** — a reading of an account's balance at capture time. The
  bank reports the current one only, so the series starts with the
  first run.

## Invariants (this scope)

1. A line of the log is never modified or removed by this software. An
   observation's `raw` is the bank's own text for that element.
2. A fetch line is written in the same durable batch as, and after, the
   observations it names.
3. The capturer sends only GET requests to the banking API. There is no
   code path to the transfer API; adding one is a change to this
   invariant, not a feature.
4. The refresh token exists in exactly one place at rest: the Secret
   `sb1-token`. It is never in git, an image, a log line or the volume.
   A new one is saved before the access token that came with it is
   used. Tokens and the client secret are never printed.
5. Exactly one capturer runs. Two would spend each other's refresh
   token (Deployment `Recreate`, one replica).
6. The ledger is derived and disposable: nothing is stored only in it,
   and the read side never writes. Anything it shows can be rebuilt
   from the log.
7. The read side shows what the bank reported, not an estimate: no row
   is invented, a partial answer removes nothing, and a category is the
   bank's or absent.
8. **Who can read, stated so it is not mistaken for more:** the read
   side wants a bearer token only Grafana holds, but Grafana takes any
   pod's word for who it is (root ADR-0041: no NetworkPolicy on this
   CNI), so the ledger is readable by anything running in the cluster.
   The owner accepted that for this data on 2026-12-13. The read side
   serves no account number and not the log itself; an account goes by
   the name the bank gives it, which for the credit card is its masked
   number (last four digits).

## Known limits

- The refresh token's replacement is not atomic with its saving. If the
  bank's answer to a refresh is lost on the way, or the process dies
  with an unsaved token, the stored one is spent and a new login is
  needed. Whether the bank still honours the previous token is not
  tested.
- A walk stops at the first empty 5-year request after the newest one;
  an account with a longer gap than that in its past is cut there.
- Whether a reference survives a fresh login, or a row's move from
  pending to booked, is not measured. The ledger does not depend on
  either (it follows fetches, not references), the fallback for
  categories does.
