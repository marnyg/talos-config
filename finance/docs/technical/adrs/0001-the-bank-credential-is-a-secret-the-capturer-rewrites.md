# ADR-0001: The bank's refresh token is a Kubernetes Secret the capturer rewrites; the ledger is served to Grafana

- Status: Accepted 2026-12-13 (owner, in the session that built it; the
  text itself is not yet reviewed)
- Date: 2026-12-13
- Beads: spike `talos-config-z7jp`
- Related: root invariant 2 (data-plane exception), root invariant 8
  (secret plaintext only in memory), root ADR-0041 (any pod can reach
  Grafana), health ADR-0001 (the read-side pattern this copies and where
  it differs), this scope's invariants 3, 4, 5, 8

## Context and Problem Statement

The owner wants the bank's data captured on the cluster. SpareBank 1's
personal API gives it, behind OAuth: a BankID login yields a refresh
token that the bank **replaces on every use**, that expires after 60
days unused and 365 days after the login regardless, and that has no
scopes — it reads, and it could move money between the owner's own
accounts (measured 2026-12-13, notes on the spike).

So the cluster has to hold a credential that changes every few hours,
cannot be re-derived from git, and is worth more than what this
workload does with it. Two things had to be decided: where it lives,
and who may read what it fetches.

## Decision Drivers

- The token rotates: whatever stores it is written by the workload.
- Git is the source of truth here, and a SealedSecret is how a secret
  gets into the cluster — neither can hold a value that changes hourly.
- Root invariant 8: no new place where secret plaintext rests.
- The one act that needs the owner (BankID) should stay at once a year.
- The owner wants charts in the shared Grafana and analysis from a
  laptop, and does not want this locked down further than that.

## Considered Options

1. **A file on the workload's own volume** (as the gateway keeps its
   key). Works with no API access. But it puts the credential on the
   same volume as the data, in the nightly backup, and adds a kind of
   secret-at-rest the cluster does not otherwise have.
2. **A Secret the capturer reads and patches through the API.** The
   place every decrypted secret here already rests, with the same
   protection; outside the backup of the data; needs a ServiceAccount
   allowed `get` and `patch` on one named Secret.
3. **A SealedSecret, re-sealed by a person.** Not an option: the value
   is spent the first time it is used.

For reading: serve the ledger to Grafana behind a token (health's
pattern), or keep it off the network and pull the log by hand.

## Decision Outcome

**Option 2.** The refresh token is the key `refresh_token` of the Secret
`finance/sb1-token`. The owner creates it after a login; the capturer
is its only other writer. It is not in git and ArgoCD does not manage
it. The static half — the client's id and secret — is a SealedSecret
like any other.

**The ledger is served to Grafana**, behind a bearer token, as health's
series are — and, unlike health, the rows themselves and not only
derived values. The owner chose this knowing what health's ADR-0001
spells out: through Grafana it is readable by any pod.

### Consequences

- Good: no new class of secret at rest; the token is not in the data
  backup; the read side holds no credential and no API token.
- Good: the capturer's authority in the cluster is one Role naming one
  Secret.
- Bad: this is the first state here that a workload writes into the
  API and git cannot restore. A rebuilt cluster, or a lost Secret,
  costs one BankID login. Nothing else is lost: the log is on the
  backed-up volume.
- Bad: the cluster now holds a credential that can move money between
  the owner's accounts. What limits it is code (GET only, scope
  invariant 3) and the bank (own accounts only), not the grant. The
  kill switch is deleting the personal client in the bank's portal.
- Bad: replacing and saving the token is not atomic (domain model,
  "Known limits").
- Accepted: the ledger is readable by anything in the cluster until the
  CNI enforces NetworkPolicy (thread on epic `xhk3`).
