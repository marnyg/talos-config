# ADR-0055: The hub introduces remote members; the internet exit is a device behind an any-port facet

- Status: Proposed 2026-12-22, **live the same day**: hub `de0f133`,
  `-direct` on `nixos` and `beelink`, which reach each other directly
  (`95.111.187.243:47031` ↔ `80.212.67.203:36635`, seen on the wire).
  Off by default everywhere else. Invariant 5's wording awaits the owner.
- Date: 2026-12-22
- Related: ADR-0006 (remote is relay-by-default; its measurements stand),
  ADR-0022 (QUIC address discovery off; **its Option B is still not
  needed**), ADR-0016 (kill criterion: no fleet-coordinated addressing),
  ADR-0050 (any-port facet; exit nodes as packets stay out)

## Context and Problem Statement

The owner wants a roaming device to send all its internet traffic home,
so that the router it sits behind sees one encrypted flow, and asked
that the traffic not cross the fly relay: the hub should introduce the
two members and get out of the way.

ADR-0006 gave up on remote-direct because both networks it sampled
(cellular, an office) are symmetric NATs. That is true of those networks,
not of every network. ADR-0022 then left address discovery off, so even
two members behind punchable NATs never try: neither knows its own
public address.

## Measurements (2026-12-22)

`beelink` on a remote home-style network, `nixos` on the house LAN.

| check | result |
|---|---|
| NAT, both ends, one socket to 4 STUN destinations | same external port every time, equal to the local port (cone, port-preserving) |
| raw UDP punch, both sides sending | 44 replies each way, 23 ms |
| iroh, relay only, as deployed | `*relay` for the whole run |
| iroh, each side given `<public ip>:<bound port>` | `*ip:80.212.67.203` within 1 s of connecting |
| concurrent streams on one connection | about 100: 86 of 130 held-open flows answered |

The iroh runs used a throwaway relay carried over ssh, so their
relay-path timings say nothing about the fly relay.

## Considered Options

- **A — QUIC address discovery on the relay** (ADR-0022 Option B). The
  general answer; costs a certificate lifecycle and a public UDP port,
  which invariant 5 excludes.
- **B — the hub echoes the caller's address over the existing 443.** The
  member adds its own bound port. Right only for port-preserving cone
  NATs; elsewhere the candidate never answers and the relay carries the
  path. No new surface.
- **C — a port forward at home.** Works from symmetric NATs too; rejected
  by invariant 5, as in ADR-0006.

For the exit: a cluster pod behind the gateway, or a device. The pod
sits behind the node's NAT as well as the house's, so its port is not
the one B would offer, and the gateway re-authorizes by closing every
connection hourly, cutting each open download and call.

## Decision Outcome

**B, opt-in** (`irohup -direct`, `nodeagent.Options.Direct`): ask at
start, every two minutes, and when told the network moved. IPv4 only; a
global IPv6 address needs no discovery.

**The exit is a device** that already forwards `tcp=127.0.0.1:*`
(ADR-0050): a proxy on its loopback, reached by `admins` under the grant
they hold. No facet, recipe row or gateway change. The tunnel itself
(capture, UDP, multiplexing under the stream limit) is an off-the-shelf
proxy declared in the nixos repo, not code here. The mesh still carries
streams between named members and no packets, so ADR-0016's criterion is
not touched.

### Consequences

- Good: remote members on ordinary home networks talk directly; the hub
  relays only the introduction and whatever cannot be punched.
- Good: symmetric NATs behave exactly as before.
- Bad: the public address and port are in the member's reach-me-at, so
  every member can read where a `-direct` device is. Global IPv6
  addresses already were.
- Bad: any `admins` device can use the exit, and what it does carries the
  house's address.
- Neutral: Android and the gateway do not set `Direct`.

### Open: invariant 5

"Every remote member path is relay-by-default through this one surface
(ADR-0006); LAN paths hole-punch direct and are not public." The public
surface is unchanged (TCP, one hostname), but the second half no longer
describes a `-direct` pair. Proposed wording, **for the owner to
accept**: "Remote member paths fall back to this one surface; a member
that opts in may hole-punch a remote path (ADR-0055). No member listens
on a forwarded port." `invariants.md` is unedited until then.

### Confirmation

`TestDirectRefresh`, `TestDirectRunOnMove`, `TestObservedAddr`;
`TestDeadMemberDoesNotBlockOthers`, `TestFlowsShareOneDial`,
`TestCloseAbandonsDials`. After the deploy: `direct paths: offering …` in
both daemons' logs. Wrong if remote pairs known to be behind cone NATs
stay on the relay with both sides offering.
