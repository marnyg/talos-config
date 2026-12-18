# The sovereign-actor protocol, by contrast with SPIFFE/SPIRE, UCAN, macaroons, Tailscale and OAuth/OIDC

> Method: analogy and contrast with five systems the reader may already know. Scope: sap's identity, authority, delegation, attenuation, revocation, discovery, transport and time, at the protocol layer (spec 01–05, desired-state), with the talos deployment only where it already bridges to one of the five. Read against talos-config a82bdbe and sap 9f064ec.

## Method

I took the eight concepts the brief names and, for each of five systems,
asked two questions: what does a reader who knows that system already
believe that is *true* of sap, and what will that belief get wrong? Every
sap-side claim is cited to sap's spec, desired-state or code. Every
claim about the other five is from my own knowledge, with no network
access to check it; the whole of the "Others" column is therefore
**(from memory)**, and individual claims I am less sure of carry the tag
again.

What the method can show:

- Where sap's vocabulary is a renaming of a familiar idea (a consent is
  a macaroon's root key held as a signed cert; `#renew` is a refresh
  that cannot widen), so a reader can carry intuition across cheaply.
- Where a familiar intuition is a trap. The two biggest: "the issuer is
  the authority" (true in SPIFFE, OAuth, Tailscale; false in sap, where
  the receiver is), and "a token is something you present" (true of
  bearer tokens; sap certs bind to a signer and are useless to a thief
  without the key).
- What sap deliberately lacks, because each of the five has a feature
  that sap's invariants rule out, and the invariant usually names it.

What it cannot show:

- Whether sap's rules are *correct*. An analogy that holds says nothing
  about soundness; that is what the Quint models and the conformance
  vectors are for (`sap:docs/spec/02-verification.md:238`).
- Behaviour the docs do not describe. I read the verifier, renew handler,
  mark and seq code to confirm the spec; I did not trace the transport
  or the spawner.
- The other systems as they are *today*. UCAN in particular changed
  shape between 0.x and 1.0; where my memory of a version matters I say
  so.

## The one-paragraph orientation

sap has one primitive, a signed delegation certificate
`{iss, aud, can, cav, iat, exp, sig}` (`sap:protocol/cert/cert.go:184`),
used for key rotation, membership, messaging authority, location and
offers (`sap:docs/desired-state/invariants.md:9`). A receiver accepts an
invocation iff the caller presents a chain whose **first link the
receiver itself signed** (a *consent*), folded by field-wise intersection,
ending at the signer (`sap:docs/spec/02-verification.md:94`). Nothing is
looked up: verification is offline and receiver-rooted
(`sap:docs/desired-state/invariants.md:14`). Revocation is expiry plus a
per-edge renewal beat (`sap:docs/desired-state/invariants.md:47`). The
sketch names its ancestors itself: UCAN/SPKI for the cert, Nebula for the
lighthouse, E/CapTP for capabilities
(`sap:docs/sovereign-actor-protocol.md:568`). Three of the five here
(SPIFFE, macaroons, OAuth) are not in that table; Tailscale appears only
in talos-config's ADRs.

## Mapping table

"—" means the system has no counterpart. Cells in the five right-hand
columns are (from memory).

| Concept | sap | SPIFFE/SPIRE | UCAN | Macaroons | Tailscale | OAuth 2 / OIDC |
|---|---|---|---|---|---|---|
| **Identity** | a key: `ed:<pubkey>` or `eth:0x<addr>` (`sap:docs/spec/01-identity-and-certs.md:15`); for long-lived roots, an address plus an epoch-0 policy `{root, guardians, k}` | a name: `spiffe://trust-domain/path`, assigned by the trust domain, carried in an SVID | a key: a DID, usually `did:key` | none; the macaroon is anonymous, identity is whatever a caveat says | node key + machine key; the *user* is an external IdP account | `sub` at an issuer; the issuer is the namespace |
| **Authority** | a chain rooted at a consent the receiver signed (`sap:docs/spec/02-verification.md:94`) | none in SPIFFE itself; authz is a separate policy layer (Envoy RBAC, OPA) | a proof chain rooted at the resource owner's self-issued UCAN | the macaroon, HMAC-keyed by a root secret only the target service holds | central ACL policy, compiled by the coordination server into per-node packet filters | access token issued by the authorization server, scopes consented by the user |
| **Delegation** | any holder of a `delegable` link signs a new link to a named `aud` (`sap:docs/spec/02-verification.md:106`) | — | any holder issues a new UCAN to a new `aud`, citing its proofs | any holder appends a caveat and re-HMACs; no key needed | — (sharing a node is an admin act on the control plane) | token exchange (RFC 8693) is online, at the AS; no offline chain |
| **Attenuation** | field-wise intersection over a fixed caveat set; `exp` is the min; unknown caveat taints and rejects (`sap:protocol/cert/authorize.go:853`) | — | child capabilities must be covered by the proofs' capabilities | conjunction of caveat predicates; the verifier must satisfy every one | — | downscoping a refresh (asking for fewer scopes) |
| **Revocation** | expiry; a receiver can also drop its own consent (`sap:docs/technical/adrs/0012-relay-admission-is-a-relay-chain-the-actor-presents.md:120`) | short SVID TTL; no CRLs in practice | revocation records the verifier must store and check (0.x/1.0, from memory) | rotate the root key, or a caveat checked against state | key expiry, node removal at the coordination server, pushed to peers | RFC 7009 revocation, introspection (RFC 7662), short-lived JWTs |
| **Discovery** | signed `reach-me-at` piggybacked on every message; lighthouses as fallback; no DNS (`sap:docs/desired-state/domain-model.md:145`) | trust-bundle endpoints for federation; service discovery is out of scope | out of scope | out of scope | the coordination server's netmap; MagicDNS | `/.well-known/openid-configuration` and JWKS, fetched online |
| **Transport** | anything that moves signed bytes; v0 binds iroh (QUIC, Ed25519 peer ids, relays) (`sap:docs/spec/05-transport.md:42`) | mTLS with X.509-SVIDs; JWT-SVIDs in headers | carried in an HTTP header or any envelope | carried as a bearer string | WireGuard over UDP, DERP relays when direct fails | bearer header over TLS; DPoP or mTLS optional |
| **Time** | `exp > now`, `now = max(local, lw)` where `lw` is the max `iat` over certs rooted at the receiver (`sap:docs/spec/02-verification.md:159`) | `notBefore`/`notAfter`; clocks trusted | `nbf`/`exp`; clocks trusted | a time-before caveat; clocks trusted | key expiry dates; clocks trusted | `iat`/`exp`/`nbf` with leeway; clocks trusted |

## SPIFFE/SPIRE

**Helps because.** SPIFFE is the system most engineers have met that
issues *workload identity* with short lifetimes and leans on rotation,
not revocation. That posture is sap's: credentials are re-signed on a
per-relationship beat and a stolen one lives until expiry
(`sap:docs/desired-state/invariants.md:136`). A SPIRE join-token node
attestation (from memory) is close to how the talos deployment
re-enrolls a machine: "an approved machine re-enrolls automatically at
boot via a single-use token in its served config"
(`docs/desired-state/invariants.md:29`). And sap's one sanctioned bearer
token, the spawn intro nonce, is exchanged immediately for real certs
(`sap:docs/desired-state/domain-model.md:625`), as a SPIRE agent trades
an attestation for an SVID.

**Breaks at:**

1. **Who names whom.** A SPIFFE ID is a path the trust domain assigns.
   The trust domain is above the workload. sap forbids exactly this:
   "There is no registrar, no root CA, no global PKI"
   (`sap:docs/desired-state/invariants.md:26`). An actor's id is its key
   (`sap:docs/spec/01-identity-and-certs.md:10`); a network founder who
   mints publish-caps looks like a CA but is "subordinate to the
   identities that join" (`sap:docs/desired-state/domain-model.md:153`).
   The sketch frames the whole protocol as dismantling the five jobs a
   mesh CA does (`sap:docs/sovereign-actor-protocol.md:45`).
2. **Identity vs authority.** SPIFFE stops at "this is workload X"; an
   authorization layer decides what X may do. sap has no such split at
   the protocol layer: the same cert shape carries both, and the verifier
   accepts with identity taken from the chain's end. The talos
   *membership profile* re-introduces a name and groups on a `member`
   cert, and the spec marks it informative, not core
   (`sap:docs/spec/02-verification.md:251`). A SPIFFE reader should map
   SVID to that profile's `member` cert, not to sap's core.
3. **Where the private key is born.** In SPIRE the agent generates the
   workload's key and hands it over the Workload API (from memory). sap
   requires the key to be generated on the actor's own compute and never
   to travel (`sap:docs/desired-state/invariants.md:55`).
4. **Attestation.** SPIRE's selling point is node and workload attestation.
   sap has none in v0 and says so: "Birth trust equals compute trust …
   nothing in v0 proves the provider *ran* it"
   (`sap:docs/desired-state/invariants.md:158`); TEE attestation is listed
   as not built (`sap:docs/desired-state/goals.md:86`).
5. **Federation.** SPIFFE federates by exchanging trust bundles between
   domains (from memory). sap's nearest analogue is a receiver holding
   consents for more than one sovereign: rule 1 folds the chain under
   each candidate root independently (`sap:docs/spec/02-verification.md:97`).
   No bundle is exchanged; the receiver just signs another consent.

## UCAN

**Helps because.** UCAN is sap's acknowledged parent
(`sap:docs/sovereign-actor-protocol.md:569`), and a UCAN reader carries
most of the model across for free: key-identified issuer and audience,
a chain of delegations each signed by the previous audience, attenuation
down the chain, `aud` bound to whoever invokes, verification without a
server. sap's chain rule 2, "some principal in `resolve(l, …)` equals
`eff.aud`" (`sap:docs/spec/02-verification.md:106`), is UCAN's "the
proof's `aud` must be this UCAN's `iss`". The talos ADR that fixed
verification-time validity for hot keys cites UCAN, biscuit and
macaroons as the systems it borrows from
(`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:111`).

**Breaks at:**

1. **Who roots the chain.** In UCAN the root is the *resource owner*,
   and which DID owns a resource is a fact outside the token (from
   memory). In sap the root is always a cert the receiver signed and
   holds itself, and the receiver adds it; the caller never has to
   present it (`sap:docs/spec/02-verification.md:94`, code:
   `sap:protocol/cert/authorize.go:588`). A chain with no such root is
   "unverifiable, not denied" (`sap:docs/spec/02-verification.md:98`).
   This is the single biggest conceptual difference, and it is what makes
   the receiver, not the issuer, the authority.
2. **The verb never carries its object.** UCAN capabilities are
   `{with: <resource URI>, can: <ability>}`, and attenuation needs
   resource- and ability-specific ordering (from memory). sap fixes the
   verb set and moves the object into caveats so that attenuation is
   plain set intersection (`sap:docs/desired-state/invariants.md:32`;
   `sap:protocol/cert/authorize.go:864`). There is no ability hierarchy
   to define: `invoke` is `invoke`.
3. **Verb chosen by the receiver.** The verb a chain must carry is bound
   by the receiver to the operation, "never read from the caller's
   certificates" (`sap:docs/spec/02-verification.md:31`). In UCAN 1.0
   the invocation names its command (from memory).
4. **Revocation records.** UCAN has signed revocation records that a
   verifier must store and consult (from memory). sap refuses that
   mechanism outright: "No revocation lists"
   (`sap:docs/desired-state/invariants.md:47`).
5. **Hot keys.** UCAN has no `speak-as`. sap's `speak-as` cert lets a
   hot key sign *as* a principal, and resolution maps a signer to a
   **set** of principals, never compared set-to-set
   (`sap:docs/spec/02-verification.md:49`). A UCAN reader will try to
   model a hot key as one more delegation link; that is wrong — a
   `speak-as` is not a link and grants no reach
   (`sap:docs/desired-state/domain-model.md:346`).
6. **Time.** UCAN trusts the verifier's clock with `nbf`/`exp`. sap has
   no `nbf`; `iat` exists only to feed a low-water mark that bounds
   clock rollback (see Time below).
7. **Root rotation.** A `did:key` cannot rotate. sap added a
   guardian-signed epoch chain verified from each verifier's own pin
   (`sap:docs/spec/02-verification.md:197`). UCAN would push this to the
   DID method.

## Macaroons

**Helps because.** Macaroons are the closest analogy for *receiver
rooting*, closer than UCAN. A macaroon is minted from a root key that
only the target service holds; only that service can verify it; anyone
can attenuate it by appending a caveat (Birgisson et al. 2014, from
memory). Replace "root key" with "consent the receiver signed and
holds" and the shape is sap's: `Receiver.Consents` are "the roots
VerifyChain prepends to every caller chain"
(`sap:protocol/cert/authorize.go:32`). Revocation also lines up. A
macaroon service revokes everything minted under a root key by deleting
the key. A sap receiver revokes a member "and everything under it" by
dropping one consent it holds
(`sap:docs/technical/adrs/0012-relay-admission-is-a-relay-chain-the-actor-presents.md:120`).
Both systems fail closed on a caveat the verifier does not understand
(`sap:docs/desired-state/invariants.md:41`).

**Breaks at:**

1. **Bearer vs bound.** A macaroon is a bearer token: whoever holds the
   string has the authority. A sap chain's last `aud` must bind to the
   envelope's signer or to a key the signer holds a `speak-as` for
   (`sap:docs/spec/02-verification.md:124`, code
   `sap:protocol/cert/authorize.go:668`). A stolen chain without the key
   is inert. The exceptions are explicit: `aud: "*"` binds only when the
   effective chain carries postage (`sap:docs/spec/02-verification.md:121`),
   and the intro nonce is "the only bearer token in the system"
   (`sap:docs/desired-state/domain-model.md:625`) — though see Surprises.
2. **Symmetric vs public-key.** Attenuating a macaroon needs no key at
   all, so anyone can do it, and only the minting service can check the
   result. Attenuating a sap chain needs the delegator's own key (each
   link is signed), and anyone holding the receiver's consent could check
   it. The verifier stays the receiver anyway because the root is in its
   own state.
3. **Caveat language.** Macaroon first-party caveats are free predicates
   the service interprets (from memory). sap has a fixed caveat key set,
   all present in the canonical form even when empty
   (`sap:docs/spec/01-identity-and-certs.md:105`), and an absent set means
   **empty, not unconstrained** (`sap:docs/spec/01-identity-and-certs.md:119`).
   A macaroon reader expects "no caveat = no restriction"; in sap
   `target: []` reaches no one.
4. **Third-party caveats.** Macaroons' distinctive feature, a caveat
   discharged by a proof from a third service, has no sap counterpart.
   The nearest is postage, which is checked locally against a token in
   the envelope (`sap:docs/spec/03-envelope.md:152`), not discharged by
   anyone.
5. **Stateful caveats.** Macaroon deployments often check caveats
   against a database (a counter, a revocation set). sap states the
   limit in an invariant: stateless verification enforces "may", never
   "how much", and every counter is volatile
   (`sap:docs/desired-state/invariants.md:62`).

## Tailscale

**Helps because.** The talos deployment was shaped against Tailscale and
names it: the network/app split is "Tailscale/NetBird shape"
(`docs/desired-state/domain-model.md:55`). Several sap ideas map
directly. Peers are addressed by public key, and the iroh binding makes
an `ed:` actor id *be* the transport's endpoint id
(`sap:docs/spec/05-transport.md:47`), as a Tailscale node key is the
WireGuard peer key. Relays forward encrypted traffic for peers behind
NAT, relay-first with direct paths as an optimisation
(`sap:docs/desired-state/domain-model.md:560`), as DERP does. A
lighthouse is a rendezvous point, which is part of what a coordination
server does.

**Breaks at:**

1. **The coordination server is the authority; the lighthouse is not.**
   Tailscale's control plane decides who is in the tailnet, distributes
   peer keys and compiles the ACL into each node's filter. A sap
   lighthouse is "an ordinary actor exposing `#publish` … and `#lookup`"
   (`sap:docs/desired-state/domain-model.md:537`); it holds only what
   was published, and a client re-validates every record because the
   lighthouse "can withhold, not forge"
   (`sap:protocol/lighthouse/lighthouse.go:32`). Authorization never
   passes through it.
2. **State.** talos-config rejected Headscale/Tailscale because
   "preauth keys/peers are runtime DB records"
   (`docs/mesh-v2-nebula.md:255`; also
   `docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:53`). sap's
   answer is "the proof chain is the registry, carried by the caller"
   (`sap:docs/desired-state/goals.md:35`), and a projection of who has
   access is "strictly a reflection, never a data source"
   (`sap:docs/desired-state/domain-model.md:459`).
3. **Policy location.** A Tailscale ACL is one central document. A sap
   receiver's policy is the set of consents it holds; there is no place
   that holds everyone's policy, and "exact enumeration of current access
   is *not* a query this system answers"
   (`sap:docs/desired-state/domain-model.md:459`).
4. **Relay admission.** DERP serves any node with a valid key in the
   tailnet (from memory). sap's relay admits a key only on a `relay`
   chain rooted at the relay's own key, presented out of band, and its
   table is "a cache of what grantees showed, never a registry"
   (`sap:docs/spec/05-transport.md:141`).
5. **Discovery.** Tailscale peers learn endpoints from the coordination
   server. sap peers learn them from signed `reach-me-at` records
   piggybacked on traffic; iroh runs with no DNS or pkarr discovery
   (`sap:iroh-transport/endpoint.go:137`), so "a moved peer is dialable
   only through a record it or a lighthouse handed you"
   (`sap:docs/desired-state/domain-model.md:492`).
6. **Granularity.** Tailscale authorizes packets between IPs and ports.
   sap authorizes an invocation of a named facet, per message for actor
   facets and once per connection for stream facets
   (`sap:docs/spec/05-transport.md:71`). Ports exist only inside a facet
   definition, never in a grant.

Tailnet Lock (from memory: nodes accept only node keys signed by a
quorum of trusted keys, so the coordination server cannot inject a
node) is the Tailscale feature nearest to sap's receiver rooting.
It is an add-on that constrains the authority; in sap the receiver is
the authority from the start.

## OAuth 2 / OIDC

**Helps because.** Almost every engineer knows OAuth, and three pieces
transfer. Scopes are coarse named permissions, like facets. A refresh
token renews a short-lived credential without the user, like `#renew`.
Downscoping a refresh is allowed and widening is not, which is exactly
the `#renew` rule: "same `aud`, same or narrower `cav`, fresh
`iat`/`exp` — never wider" (`sap:docs/desired-state/domain-model.md:517`;
code `sap:protocol/actor/renew.go:172`). The deployment also *runs* an
OIDC provider. `siweoidc` is "a stateless SIWE→OIDC bridge" whose only
login is an EIP-191 wallet signature
(`config-server/siweoidc/siweoidc.go:1`), and an `eth:` actor id is that
same wallet address (`sap:docs/spec/01-identity-and-certs.md:16`). OIDC
is how a sap identity reaches software that only speaks OIDC.

**Breaks at:**

1. **A third party issues; the resource server trusts it.** OAuth's
   authorization server is above the resource server. Every access
   decision traces to its key. sap's receiver issues the root itself
   (`sap:docs/desired-state/invariants.md:14`). The deployment's bridge
   shows the gap: its token-signing key is "generated per boot", and a
   restart "rotates the JWKS"
   (`config-server/siweoidc/siweoidc.go:12`). That is acceptable for
   OIDC relying parties that re-login. It would break a sap verifier,
   which holds no issuer key at all.
2. **Bearer tokens.** An OAuth access token is a bearer by default
   (sender constraint through DPoP or mTLS is optional). sap's envelope
   is signed by `from`, and the chain must bind to that signer
   (`sap:docs/spec/03-envelope.md:72`). The deployment's own JWT, the
   gateway-signed `meshtoken`, is called "a presentation-layer artifact,
   not a protocol cert class: no verb, no chain, no caveats"
   (`config-server/meshtoken/meshtoken.go:11`). It keeps the bearer
   risk small with a 60-second TTL and an `aud` per Host
   (`config-server/meshtoken/meshtoken.go:37`), not by binding to a key.
3. **No delegation chain.** OAuth has no offline re-delegation; token
   exchange goes back to the AS. In sap re-delegation is a signed link,
   "free and offline" (`sap:docs/desired-state/domain-model.md:111`).
4. **Revocation and introspection are online.** OAuth offers a
   revocation endpoint and introspection. sap's spec forbids any step
   that "consults a registry, a ledger or the network"
   (`sap:docs/spec/02-verification.md:11`).
5. **Refresh is not quite renewal.** An OAuth refresh token is a second,
   longer-lived credential. sap renews the credential itself, re-verifying
   the grantor's own signature, and an expired cert does not renew:
   "Strict: … No grace window" (`sap:docs/desired-state/domain-model.md:262`;
   code `sap:protocol/actor/renew.go:159`). There is no long-lived
   refresh secret to steal.
6. **Discovery.** OIDC discovery and JWKS are fetched online from the
   issuer. sap has no issuer to fetch from: the root of trust is the
   receiver's own state, and peers' public keys are their ids.
7. **Statefulness.** The bridge keeps codes, nonces and access tokens in
   memory (`config-server/siweoidc/siweoidc.go:137`). The OAuth protocol
   needs that table. sap's verifier needs only volatile counters (the
   `seq` mark, the time mark), and losing them reopens a window but
   grants nothing (`sap:docs/spec/03-envelope.md:85`).

## Concept by concept: where the analogies agree and split

**Identity.** UCAN and Tailscale agree with sap that the key is the
identity. SPIFFE and OIDC name a subject inside an issuer's namespace,
which sap rules out. None of the five has sap's answer to "self-certifying
keys famously can't rotate" (`sap:docs/sovereign-actor-protocol.md:55`):
the policy `{root, guardians, k}`, k guardian-signed `rotate-root` certs,
and a per-verifier pin, where equivocation kills the identity at that
verifier (`sap:docs/spec/02-verification.md:222`). ADR-0010 rejected the
familiar alternatives: a chain snapshot as the anchor
(`sap:docs/technical/adrs/0010-root-rotation-via-guardian-signed-epoch-chain.md:44`)
and first-seen-wins on forks
(`sap:docs/technical/adrs/0010-root-rotation-via-guardian-signed-epoch-chain.md:49`).

**Authority.** The five split on *who roots it*: the issuer (SPIFFE CA,
OAuth AS, Tailscale control plane), the resource owner (UCAN) or the
service (macaroons). sap sides with macaroons, with signatures in place
of HMAC.

**Delegation.** Only UCAN and macaroons have offline delegation. sap's
has one extra rule neither has: `delegable: false` ends the chain, and
`Attenuate` refuses any following link
(`sap:protocol/cert/authorize.go:857`).

**Attenuation.** sap is the strictest: intersection over a closed caveat
set, `exp` the minimum (`sap:protocol/cert/authorize.go:876`), `["*"]` as
the identity element of the target intersection
(`sap:protocol/cert/authorize.go:908`), and postage as a caveat that
cannot be removed (`sap:docs/spec/02-verification.md:83`).

**Revocation.** SPIFFE comes closest (short TTL, rotate, no lists). sap
adds the per-edge beat, no global tick
(`sap:docs/desired-state/invariants.md:47`), and a strict no-grace renewal.

**Discovery.** None of the five carries location *inside* the
authorization traffic. sap does: an envelope's `loc` is checked like any
cert (`sap:protocol/actor/location.go:30`), and a bad `loc` rejects the
whole envelope (`sap:docs/spec/03-envelope.md:77`).

**Transport.** Tailscale is the only one of the five that is a transport.
sap is defined above it, "anything that moves signed bytes qualifies"
(`sap:docs/spec/05-transport.md:5`), and the transport's peer key is a
hint for envelopes (`sap:docs/spec/05-transport.md:27`), a choice ADR-0001
made against "sig-less envelopes riding iroh's peer authentication"
(`sap:docs/technical/adrs/0001-one-chain-verifier-self-authenticating-envelopes.md:73`).
Because signer and peer may differ, the `seq` high-water mark is
load-bearing against replay (`sap:protocol/envelope/seq.go:30`).

**Time.** All five trust the verifier's clock, perhaps with a leeway. sap
treats the clock as an unauthenticated input. Each verifier keeps
`lw = max(lw, iat)` over certs rooted at itself and judges with
`max(local, lw)` (`sap:protocol/clock/mark.go:47`,
`sap:protocol/clock/mark.go:70`). A stranger's self-signed cert never
moves the mark (`sap:docs/spec/02-verification.md:191`). I know of no
counterpart in the five.

## What sap does that none of the five do

1. **One primitive for five jobs.** Rotation, membership, messaging
   authority, location and offers are one cert shape
   (`sap:docs/desired-state/domain-model.md:21`). Each of the five has at
   least two formats (SVID + bundle; token + revocation record; token +
   discharge; node key + ACL + netmap; ID token + access token + refresh
   token + JWKS).
2. **Receiver-signed roots with public-key links.** Macaroons have
   receiver rooting but not public-key delegation. UCAN has public-key
   delegation but roots at the resource owner. sap has both.
3. **Clock-rollback bound from evidence.** The `iat` low-water mark
   (`sap:docs/desired-state/invariants.md:70`).
4. **Root rotation by the identity's own guardians, verified from a
   pin**, with equivocation as a self-certifying, portable proof of
   capture (`sap:docs/spec/02-verification.md:197`).
5. **Priced strangers.** An open audience is legal only with a postage
   requirement, and the stamp is checked after the chain folds
   (minting: `sap:protocol/actor/frontdoor.go:42`; requirement
   semantics: `sap:docs/spec/03-envelope.md:152`).
6. **Location as a signed, expiring capability-layer record**, carried on
   the traffic, with no DNS (`sap:docs/spec/05-transport.md:65`).
7. **The renewal refuses to widen and refuses the expired**, in one
   handler with no table (`sap:protocol/actor/renew.go:150`).

## What they have that sap lacks or defers

1. **Workload/compute attestation** (SPIRE). sap defers it to TEE
   attestation (`sap:docs/desired-state/goals.md:86`). Until then,
   "low-trust providers get low-trust workloads"
   (`sap:docs/sovereign-actor-protocol.md:525`).
2. **Third-party caveats** (macaroons). No sap mechanism lets a receiver
   require a proof from a party it does not root.
3. **Immediate revocation of a presented credential** (OAuth revocation,
   UCAN revocation records, Tailscale node removal). sap accepts that
   "revocation latency ≥ renewal beat"
   (`sap:docs/desired-state/invariants.md:136`). It can only drop its own
   consent (all-or-nothing for that root).
4. **A central view of access** (Tailscale admin console, OAuth consent
   records). sap declares it unanswerable
   (`sap:docs/desired-state/domain-model.md:459`).
5. **Mature NAT traversal and polished clients** (Tailscale). sap rides
   iroh; talos-config's ADR-0002 recorded Tailscale's traversal as better
   (`docs/technical/adrs/0002-nebula-mesh-replaces-wg0.md:53`).
6. **Ecosystem reach** (OIDC). Off-the-shelf software speaks OIDC, so
   the deployment keeps a bridge (`config-server/siweoidc/siweoidc.go:5`).
   sap has one reference implementation and a draft spec
   (`sap:docs/desired-state/invariants.md:117`).
7. **Store-and-forward delivery.** sap leaves it unserved on purpose
   (`sap:docs/sovereign-actor-protocol.md:556`); delivery is at-most-once
   (`sap:docs/spec/03-envelope.md:8`).
8. **Rate and spend limits enforced by the verifier** (macaroon
   deployments with state). sap's verifier enforces "may", never "how
   much" (`sap:docs/desired-state/invariants.md:62`).

## Surprises

- **Two documents still say root capture has no remedy.** The goals say
  "root capture is the one unrecoverable event"
  (`sap:docs/desired-state/goals.md:48`) and list "No in-protocol remedy
  for root-key capture" as a non-goal
  (`sap:docs/desired-state/goals.md:102`). The invariants record the
  change: capture is now "bounded by the identity's own policy … was 'has
  no in-protocol remedy'" (`sap:docs/desired-state/invariants.md:139`).
  The sketch amends the paragraph that follows
  (`sap:docs/sovereign-actor-protocol.md:164`) but keeps, six lines above
  it, "the registry itself (the root key) is unrecoverable"
  (`sap:docs/sovereign-actor-protocol.md:160`). The contrast with
  `did:key` (no rotation) is where this matters: a reader of the goals
  file would class sap with `did:key`, and that is now wrong.
- **"The only bearer token" has a sibling.** The glossary calls the intro
  nonce "the only bearer token in the system"
  (`sap:docs/desired-state/domain-model.md:625`). The relay birth link
  defined two screens earlier is "a bearer for that window"
  (`sap:docs/desired-state/domain-model.md:575`), and ADR-0012 lists it
  as a known cost (`sap:docs/technical/adrs/0012-relay-admission-is-a-relay-chain-the-actor-presents.md:126`).
  The frontdoor and birth consents (`aud: "*"` + postage) are bearer-shaped
  too, bounded by proof of work. The bearer/bound line, which is the
  sharpest contrast with macaroons and OAuth, is less clean than the
  glossary sentence says.
- **"Revocation is expiry" undersells what a receiver can do.** The
  invariant reads as if nothing can be revoked before `exp`
  (`sap:docs/desired-state/invariants.md:47`). But ADR-0012 counts
  "revoking a member and everything under it is `R` dropping one consent
  it holds itself — immediate, no list" as a consequence
  (`sap:docs/technical/adrs/0012-relay-admission-is-a-relay-chain-the-actor-presents.md:120`),
  and rule 1 only roots on consents the receiver holds
  (`sap:protocol/cert/authorize.go:588`). That is the macaroon root-key
  revocation, and it is stated in an ADR, not in the invariant or the
  glossary. What cannot be revoked early is a *link someone else
  signed*, at a receiver that keeps the root.
- **The deployment's OIDC bridge is a second authority format beside the
  cert.** sap's invariant 1 forbids a second authority mechanism *in the
  protocol*; `meshtoken` is careful to call itself a presentation-layer
  artifact (`config-server/meshtoken/meshtoken.go:11`). The boundary
  holds by the deployment's own wording, not by anything sap can check.
- I expected the sketch's prior-art table to mention macaroons, since
  receiver rooting is their idea. It names UCAN/SPKI, E/CapTP and Nebula
  (`sap:docs/sovereign-actor-protocol.md:568`). Macaroons appear only in
  a talos ADR (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:111`).

## Open questions

- **Frontdoor "tail" vs dropping the consent.** The frontdoor's tail is
  described as the minted ttl, since going dark is "not re-minting it"
  (`sap:docs/desired-state/domain-model.md:577`). A stranger presents an
  empty chain that the receiver's own held consent roots, so I infer
  that an owner who *removes* the consent from its held set goes dark at
  once, and the tail applies only to an owner that leaves it installed.
  Settle by: a test that drops the frontdoor from `Consents` and sends a
  stamped envelope to `#frontdoor`; expect `unauthorized`.
- **UCAN 1.0 details.** My claims about UCAN's command field, policy
  language and revocation records are from memory, and UCAN changed shape
  between 0.10 and 1.0. Settle by reading the current UCAN spec. The
  sap-side contrast (verb fixed by the receiver, no revocation records)
  does not depend on the answer.
- **SPIRE key custody.** Whether the SPIRE agent or the workload generates
  the SVID private key in current SPIRE is from memory. It decides whether
  "key born where it lives" (`sap:docs/desired-state/invariants.md:55`)
  is a real contrast or only a nuance.
- **Is sap's relay a DERP?** iroh's relay descends from DERP (from
  memory). If the wire is the same, sap's relay-admission gate is a
  policy wrapped around a DERP-class relay, and the Tailscale analogy for
  transport is closer than stated here. Settle by reading iroh-relay's
  protocol docs.
- **Should the sketch's prior-art table carry macaroons, SPIFFE and
  OAuth?** That is the owner's call. I am raising it, not proposing an
  edit.

## How this was verified

- **Read:** sap `docs/desired-state/{goals,invariants,domain-model}.md`,
  `docs/spec/01-identity-and-certs.md`, `02-verification.md`,
  `03-envelope.md`, `05-transport.md`, the sketch's problem, identity,
  open-problems and prior-art sections, ADR-0001/0010/0012 option and
  consequence sections. Code read to confirm the spec claims I cite:
  `protocol/cert/{cert,authorize}.go` (`VerifyChain`, `chainUnder`,
  `Attenuate`, `Receiver`), `protocol/clock/mark.go`,
  `protocol/envelope/seq.go`, `protocol/actor/{renew,location,frontdoor}.go`,
  `protocol/lighthouse/lighthouse.go` header, `sap:iroh-transport/endpoint.go:137`.
  talos-config: `config-server/siweoidc/{siweoidc,jwt}.go` headers,
  `config-server/meshtoken/meshtoken.go` header, ADR-0002, ADR-0018,
  `docs/mesh-v2-nebula.md`, root invariants and domain model at the
  cited lines.
- **Run:** `cd ~/git/sap/protocol && go test -count=1 ./cert/ ./clock/
  ./envelope/ ./actor/ ./lighthouse/` → all five `ok` (cert 26.0 s), exit
  0. This shows that the code I cite passes its own suites. It does not
  test any contrast in this file.
- **Grepped** sap and talos-config docs for `ucan|spiffe|macaroon|tailscale|oauth|oidc`
  to find where each system is already discussed, so I did not repeat
  what was written or claim a contrast the repo already rejected.
- **Not checked:** every claim about SPIFFE/SPIRE, UCAN, macaroons,
  Tailscale and OAuth/OIDC is from memory, with no network access.
  Citations were checked mechanically by `/tmp/swarm/check-explore.sh
  x-contrast`.
