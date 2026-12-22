# ADR-0056: A member introduces itself to a fresh hub over HTTPS

- Status: Accepted 2026-12-22 (owner: "move on to the proper fix")
- Date: 2026-12-22
- Related: ADR-0019 (safe-to-lose caches), ADR-0022 (the relay is behind
  the hub), ADR-0024 (cold cache after a deploy; the well-known records),
  `talos-config-5gz` (the relay's member gate), protocol ADR-0012 (the
  protocol network's relay takes a chain out of band; same idea)

## Context and Problem Statement

The relay admits members the hub has witnessed. A member is witnessed
when it beats. The hub is reached only through the relay. The circle is
opened for five minutes after each start (`relayColdWindow`), which
helps whoever is awake.

On 2026-12-22 the hub was deployed at 17:22; `marius-mac` woke and tried
at 17:28. The relay refused it, so it could not beat, so it stayed
refused: no gateway, no forge, no hub, for as long as that process
lived. The gate went to `observe` as a stopgap, by a deploy and an
unseal. Phones and TVs sleep more than laptops do.

## Considered Options

- **A — longer window.** Any length loses to a longer sleep; an endless
  one is no gate.
- **B — remember members across restarts.** State the hub must not have
  (invariant 2), for a cache designed to be lost.
- **C — carry the proof in the relay's bearer token.** iroh reads the
  token once per endpoint, so it cannot name the current hub, and the
  hook sees only a key.
- **D — show the member cert over HTTPS before the first beat.** The
  member already fetches the hub's record there; the hub already has the
  check. Chosen.

## Decision Outcome

`POST /mesh/present` (`issuer.Presentation`): the member cert, the
speak-as that vouches for its issuer, and a signature by the member's key
over a fixed tag, the hub's key and its own. The hub applies `#bundle`'s
rules (serving, blocklist, live cert from a hot key of the held wallet)
and witnesses the member, exactly as its beat would.

The agent does this once per hubkey, right before the first beat there,
then waits for its relay connection as long as it would for a dial.

- The signature is there because member certs are not secret: every
  member has every other's in the name map. Without it anyone could put a
  retired device back in the map. It names the hub, whose key lives as
  long as the map does, so replays are void without a clock.
- What a yes buys is the relay and an offline entry in the name map. No
  grant rides on it; those still come from the beat.

### Consequences

- Good: `RELAY_GATE=enforce` no longer depends on who is awake.
- Good: nothing new to hold; the map is still lost with the process.
- Neutral: one more public route, bounded to 16 KiB, answering only
  204, 403 or 503.
- Bad: only a daemon that has this gets in this way. **The gate stays on
  `observe` until every device that sleeps runs it**: the Mac, the phone,
  the TV. The hub logs each non-member it lets through meanwhile
  (`enforce would refuse it`). The window stays for older daemons.

### Confirmation

`TestSleeperReturnsThroughEnforcingRelay`: a real relay, enforcing and
past its window, a Kit from the hub before. Back on the first beat, in
0.2 s, or 8 s after 20 s of refusals (the relay client's backoff). With
the introduction removed it fails with the log line the Mac had.
`TestPresent` has the refusals.
