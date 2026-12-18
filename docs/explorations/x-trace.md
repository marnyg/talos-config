# A browser on a member device opens `https://git.gw.mesh.internal` — an end-to-end trace
> Method: follow one request hop by hop, with file:line at every hop. Scope: device DNS → fake IP → device-local TLS → iroh stream → gateway → `X-Mesh-Token` → ingress-nginx `auth_request` → bridge `/authz` → app. Read against talos-config a82bdbe and sap 9f064ec.

## Method

One concrete request is followed from the browser to the app and back:
an admin laptop running `irohup -tun` opens `https://git.gw.mesh.internal/`
(Forgejo, which carries no auth annotation and so sits behind the
controller-wide group gate for `admins`, `k8s/apps/forgejo/ingress.yaml:33`,
`k8s/apps/ingress-nginx/application.yaml:50`). At each hop the trace
records five things: the **process**, the **key it holds**, the **check
it performs**, what it **hands on** (header or stream), and what the
**next hop is entitled to believe** as a result.

What this method can show: the order of checks, where a fact is
verified versus merely carried, which key backs each fact, and where
authority silently becomes ambient. It is good at finding a hop whose
check is weaker than the comment around it claims.

What it cannot show: behaviour that lives in software this repo only
configures. ingress-nginx's `auth_request` wiring (which headers reach
the subrequest, how `X-Original-URL` is built) is read from comments and
the bridge's expectations, not from the controller's template. The live
pinned keys (`-gateway=ed:…`) are read from manifests, not checked
against the running pods. Alternative paths (the plain-HTTP `:80` path,
the Android `VpnService`, `-bridge` mode, apps that opt out of the gate)
are noted only where they change the answer. A single trace also cannot
show concurrency or failure behaviour.

Legend used in every hop: **P** process · **K** key held · **C** check ·
**→** handed on · **B** what the next hop may believe.

## Cast and keys

| Party | Process | Key it holds | Where the key comes from |
|---|---|---|---|
| Device | `irohup -tun` (desktop) | member key = iroh NodeId seed, file `key` under the state dir | `config-server/nodeagent/state.go:66` (minted on first run, written 0600 at `config-server/nodeagent/state.go:59`) |
| Device | same process | device TLS root (`ca.key`) | `config-server/meshtls/authority.go:55`; minted on the device (ADR-0033) |
| Gateway | `gateway` pod, ns `gateway` | its member key, on the `gateway-state` PVC; the **same key** signs `X-Mesh-Token` | `config-server/cmd/gateway/main.go:79` loads it, `config-server/cmd/gateway/main.go:83` wraps it as the token signer |
| ingress-nginx | controller pods (2 replicas) | none relevant to the trace | ClusterIP only, `k8s/apps/ingress-nginx/application.yaml:39` |
| Bridge | `siwe-oidc` pod, ns `sso` | per-boot RSA OIDC key (not used on this path); the gateway's **public** id pinned by flag | `config-server/cmd/siweoidc/main.go:91`, value `k8s/apps/siwe-oidc/deployment.yaml:80` |
| App | Forgejo pod | its own session/user keys | out of scope |

## The trace

```mermaid
sequenceDiagram
    participant B as Browser
    participant D as irohup (device)
    participant G as gateway pod
    participant N as ingress-nginx
    participant S as siwe-oidc /authz
    participant A as Forgejo
    B->>D: DNS A git.gw.mesh.internal (198.18.0.2)
    D-->>B: 198.18.1.x (fake IP)
    B->>D: TCP :443, TLS ClientHello SNI git.gw…
    D->>G: QUIC ALPN talos-mesh/ingress-http/v1 + bundle preamble
    G-->>D: "ok" (cert.Authorize passed)
    B->>D: GET / (inside device-local TLS)
    D->>G: one bi-stream: GET / Host git.gw… X-Forwarded-Proto https
    G->>N: GET / Host git.gw…, X-Mesh-Node/Name/Groups, X-Mesh-Token
    N->>S: auth_request /authz?group=admins (+ X-Mesh-Token, X-Original-URL)
    S-->>N: 200 | 401 | 403
    N->>A: GET / (+ X-Mesh-* and X-Mesh-Token)
    A-->>B: response, back along the same path
```

### Hop 0 — preconditions (before the request exists)

- The device is enrolled: it holds a Kit (member cert naming it,
  `Cav.Name`, `Cav.Groups`) and a bundle from its last beat. The bundle
  carries the **name map**, the device's only directory
  (`config-server/nodeagent/caller.go:11`). The beat fetches it from the
  hub over the actor protocol (`config-server/nodeagent/agent.go:637`);
  each entry's member cert and reach-me-at are signature-checked at
  decode (`config-server/issuer/namemap.go:160`,
  `config-server/issuer/namemap.go:172`).
- The gateway advertises `ingress-http` (and `ingress-http@80`) in its
  reach-me-at; the policy row `{facet: ingress-http, kind: gateway, port: 80}`
  is `talos/mesh-policy-v3.yaml:38`, and the gateway's inbound grants
  are `{facet: ingress-http, group: admins}` and `… group: media`
  (`talos/mesh-policy-v3.yaml:76`).
- The bridge was started with the gateway's actor id pinned
  (`k8s/apps/siwe-oidc/deployment.yaml:80`) and built a verifier from it
  (`config-server/siweoidc/siweoidc.go:187`).

### Hop 1 — browser → device resolver (DNS)

- **P** `irohup`'s gvisor stack; UDP/53 to `198.18.0.2`
  (`config-server/fakeip/netstack.go:46`) goes to `Resolver.HandleUDP`
  (`config-server/fakeip/dns.go:204`).
- **K** none used.
- **C** The name is in zone (`config-server/fakeip/dns.go:169`), and the
  directory knows it (`config-server/fakeip/dns.go:183`). The directory
  is the zone rule over the name map (`config-server/meshtun/tun.go:103`):
  two labels `git.gw` means service `git` on member `gw`, and `gw` must
  be of kind gateway (`config-server/nodeagent/zone.go:186`). A miss
  kicks a beat (`config-server/meshtun/tun.go:106`).
- **→** An A record with a stable fake IP from `198.18.0.0/15`, minted
  first-seen (`config-server/fakeip/dns.go:191`). The reverse map is the
  only thing that later ties the IP to a name (`config-server/fakeip/dns.go:160`).
- **B** The browser believes `git.gw.mesh.internal` is at `198.18.1.x`.
  Nothing cryptographic has happened. The service label `git` is not
  checked against anything: any `<svc>.gw` resolves as long as `gw` is
  a gateway. Which services exist is nginx's business (hop 7).

### Hop 2 — browser → `<fake IP>:443` (flow dispatch)

- **P** `Tun.flow` (`config-server/meshtun/tun.go:173`).
- **K** none.
- **C** The destination IP must be one the resolver minted
  (`config-server/meshtun/tun.go:178`). Port 443 on a name with an HTTP
  facet takes the TLS fiction (`config-server/meshtun/tun.go:184`);
  anything else is routed by port (`config-server/meshtun/tun.go:188`).
- **→** For :443, the accepted TCP flow and its bare name go to the
  front (`config-server/meshtun/tun.go:231`).
- **B** Nothing new. The flow's *name* is fixed by the IP the browser
  dialled; the *Host header* inside it is not yet read.

### Hop 3 — device-local TLS termination (meshtls front)

- **P** `meshtls.Front` inside `irohup`.
- **K** the device root (`ca.key`); leaves minted per name, constrained
  to `mesh.internal` (`config-server/meshtls/authority.go:51`).
- **C** The target is resolved before any handshake: `Target(bare, 80)`
  must yield (member, facet) (`config-server/meshtls/front.go:128`, via
  `config-server/meshtun/tun.go:130`), here `(gw, ingress-http)`. TLS is
  served with a leaf for the flow's FQDN
  (`config-server/meshtls/front.go:133`). The browser checks that leaf
  against the device root it trusts (installed by `trust anchor` on Linux,
  `config-server/cmd/irohup/trust_linux.go:23`).
- **→** Each HTTP request becomes a reverse-proxied request on a pooled
  plain-HTTP connection to the target (`config-server/meshtls/front.go:162`).
  The Host header is passed through as the browser sent it
  (`config-server/meshtls/front.go:73`); `X-Forwarded-Proto: https` comes
  from `SetXForwarded` (`config-server/meshtls/front.go:74`) and
  `X-Forwarded-Port: 443` is added (`config-server/meshtls/front.go:79`).
- **B** The browser believes it is talking to `git.gw.mesh.internal`
  over TLS, as far as the device's own root says so. That claim stops at
  the daemon. The front does not compare the request's Host header with
  the flow's name: the Host goes on as sent, and the stream goes to the
  member the flow's name chose.
- Plain `http://` path (for contrast): `Route` → `OpenRoute`
  (`config-server/meshtun/tun.go:195`) and a byte splice
  (`config-server/meshtun/tun.go:208`). The device does not parse HTTP at
  all, so whatever headers the local client wrote travel unchanged to
  hop 6.

### Hop 4 — device dials the gateway over iroh (connection, once)

- **P** `Pool.Open` → `dialMember` → `Agent.Dial`
  (`config-server/meshtun/pool.go:60`, `config-server/meshtun/pool.go:157`).
  One connection per (member, facet) is cached and reused
  (`config-server/meshtun/pool.go:124`).
- **K** the device's member key (the iroh endpoint key; QUIC's TLS
  authenticates the device as that key).
- **C** (dialler side) The device picks the gateway's key from the name
  map: `id := e.Member.Aud` (`config-server/nodeagent/caller.go:176`),
  newest member cert first (`config-server/nodeagent/caller.go:85`). The
  transport checks that the peer it reached is that key
  (`sap:iroh-transport/streamfacet.go:262`). ALPN is
  `talos-mesh/ingress-http/v1` (`config-server/nodeagent/caller.go:173`,
  `config-server/policy/policy.go:244`).
- **→** On the first bi-stream, the preamble: the device's bundle =
  member cert + invoke grants + speak-as certs
  (`config-server/nodeagent/caller.go:45`, sent at
  `sap:iroh-transport/streamfacet.go:275`). The dialler waits for `ok`
  (`sap:iroh-transport/streamfacet.go:289`).
- **B** The device believes it is connected to whatever key the hub's
  name map says is `gw`. The gateway, after the QUIC handshake, knows
  only the device's public key (`c.Peer()`), not yet its name or groups.

### Hop 5 — gateway admits the connection (`cert.Authorize`, once per connection)

- **P** `Agent.handleConn` in the gateway pod
  (`config-server/nodeagent/agent.go:829`).
- **K** the gateway's member key (QUIC identity); its consents and
  speak-as as the receiver's root (`config-server/nodeagent/agent.go:815`).
- **C** The preamble is decoded (`config-server/nodeagent/agent.go:835`)
  and authorized (`config-server/nodeagent/agent.go:840`) by
  `cert.Authorize`:
  1. ALPN maps to a facet in the accept table, else reject
     (`sap:protocol/cert/authorize.go:742`).
  2. The member cert is `can: member`, signed, unexpired, and its `aud`
     **is the QUIC peer key** (`sap:protocol/cert/authorize.go:750`).
     This binds the presented name and groups to the key that made the
     connection.
  3. The member cert's issuer resolves to a sovereign the gateway holds a
     live consent for (`sap:protocol/cert/authorize.go:758`).
  4. The peer is not on the blocklist (`sap:protocol/cert/authorize.go:763`).
  5. Some grant admits the facet. For a `group: admins` grant, the same
     sovereign must vouch for the member and the member's groups must
     contain the group (`sap:protocol/cert/authorize.go:805`,
     `sap:protocol/cert/authorize.go:818`).
  Identity is taken from the member cert only
  (`sap:protocol/cert/authorize.go:773`). A refusal answers
  `refused: not authorized` (`config-server/nodeagent/agent.go:843`).
- **→** `Admit` sends `ok` (`sap:iroh-transport/streamfacet.go:139`).
  The connection's context is bounded by `ConnMaxAge`, default 1 h
  (`config-server/nodeagent/agent.go:859`,
  `config-server/gateway/gateway.go:63`). Every later bi-stream goes to
  the `ingress-http` handler with the **connection's** identity
  (`config-server/nodeagent/agent.go:871`).
- **B** The gateway believes, for up to an hour: "streams on this
  connection come from key K, named N, in groups G, as a sovereign I
  consent to says." The decision is not repeated per stream or per
  request. A blocklist entry or cert expiry that lands mid-connection
  takes effect at the next connect, at most `ConnMaxAge` later.

### Hop 6 — gateway turns a stream into a signed request (`gateway.Proxy`)

- **P** `HTTPFacet` pushes each admitted stream into a facethttp listener
  with the identity attached (`config-server/gateway/gateway.go:139`,
  `sap:protocol/facethttp/facethttp.go:51`). The `http.Server` puts the
  identity in each request's context (`sap:protocol/facethttp/facethttp.go:319`).
  Wiring: `config-server/cmd/gateway/main.go:85` and
  `config-server/cmd/gateway/main.go:94`.
- **K** the gateway's member key, now used as a **token-signing key**
  (`config-server/meshtoken/meshtoken.go:74`).
- **C** A request with no identity in its context is refused
  (`config-server/gateway/gateway.go:116`). Nothing else about the HTTP
  request is checked: Host, path and method are the device's.
- **→** to `http://ingress-nginx-controller.ingress-nginx.svc.cluster.local:80`
  (`k8s/apps/gateway/deployment.yaml:90`):
  - Host unchanged (`config-server/gateway/gateway.go:79`);
    `X-Forwarded-Host/Proto` from `SetXForwarded`
    (`config-server/gateway/gateway.go:80`); `X-Forwarded-Proto: https`
    kept only if the device sent exactly that
    (`config-server/gateway/gateway.go:87`); `X-Forwarded-For` removed
    (`config-server/gateway/gateway.go:93`).
  - Inbound `X-Mesh-Node/Name/Groups/Token` stripped
    (`config-server/gateway/gateway.go:94`), then set from the context
    identity (`config-server/gateway/gateway.go:98`).
  - `X-Mesh-Token` minted per request (`config-server/gateway/gateway.go:101`):
    claims `iss` = gateway id, `sub` = device key, `name`, `groups`,
    `aud` = normalised Host, `iat`, `exp = iat + 60 s`
    (`config-server/meshtoken/meshtoken.go:83`,
    `config-server/meshtoken/meshtoken.go:37`), EdDSA over
    header.body (`config-server/meshtoken/meshtoken.go:101`).
- **B** ingress-nginx may believe nothing on its own: the bare `X-Mesh-*`
  headers are ambient, any pod can send them
  (`config-server/gateway/gateway.go:23`). The token is the one artefact
  that carries the hop-5 decision further, and only a holder of the
  gateway's public id can check it.

### Hop 7 — ingress-nginx routes by Host and asks the bridge

- **P** ingress-nginx controller.
- **K** none.
- **C** Routes by Host to the Ingress for `git.gw.mesh.internal`
  (`k8s/apps/forgejo/ingress.yaml:33`). That Ingress has no
  `enable-global-auth: "false"`, so the controller-wide `global-auth-url`
  applies: an `auth_request` subrequest to
  `http://siwe-oidc.sso.svc.cluster.local/authz?group=admins`
  (`k8s/apps/ingress-nginx/application.yaml:50`). `use-forwarded-headers`
  makes the controller trust the gateway's `X-Forwarded-*`
  (`k8s/apps/ingress-nginx/application.yaml:41`).
- **→** the subrequest carries the original request's headers, so the
  token, with Host rewritten to the bridge Service and the original URL in
  `X-Original-URL`. **Inferred**: this is stated by the bridge's comment
  (`config-server/siweoidc/http.go:138`) and relied on by its code, not
  shown by anything in this repo; it is ingress-nginx template behaviour.
- **B** nginx believes the bridge's status code. 2xx lets the request
  through; 401/403 go back to the caller. No `auth-signin` is configured
  for this class (ADR-0032 ruling 1).

### Hop 8 — the bridge decides (`/authz`)

- **P** `siwe-oidc`, `handleAuthz` (`config-server/siweoidc/http.go:147`),
  mounted at `GET /authz` (`config-server/siweoidc/http.go:31`).
- **K** the pinned gateway id(s), public only
  (`config-server/meshtoken/meshtoken.go:133`).
- **C** In order:
  1. A `group` parameter is required, else 400
     (`config-server/siweoidc/http.go:149`).
  2. The audience is the host of `X-Original-URL` if present, else the
     request Host (`config-server/siweoidc/http.go:154`).
  3. `deviceIdentity` (`config-server/siweoidc/siweoidc.go:266`): no
     pinned gateway or no token → refuse
     (`config-server/siweoidc/siweoidc.go:267`); otherwise `Verify`
     (`config-server/siweoidc/siweoidc.go:273`):
     exact header segment (`config-server/meshtoken/meshtoken.go:157`);
     `iss` in the pinned set *before* any crypto
     (`config-server/meshtoken/meshtoken.go:172`); Ed25519 signature
     (`config-server/meshtoken/meshtoken.go:176`); `iat`/`exp` within
     10 s of leeway (`config-server/meshtoken/meshtoken.go:180`); `aud`
     non-empty and equal to the normalised host
     (`config-server/meshtoken/meshtoken.go:183`); `sub` a valid actor id
     (`config-server/meshtoken/meshtoken.go:186`). Any failure → 401
     (`config-server/siweoidc/http.go:165`).
  4. Group membership from the token's `groups` claim
     (`config-server/siweoidc/http.go:168`); missing → 403.
- **→** 200 with `X-Auth-Request-User/Preferred-Username/Groups`
  (`config-server/siweoidc/http.go:175`). No Ingress in `k8s/` asks for
  those headers (see Surprises).
- **B** nginx may believe "a device the gateway admitted, in group
  `admins`, asked for this host within the last ~70 s". It may **not**
  believe the request came through the gateway *now*: a token copied from
  an earlier request for the same host passes until it expires.

### Hop 9 — nginx → app

- **P** ingress-nginx proxies to the `forgejo` Service on :3000
  (`k8s/apps/forgejo/ingress.yaml:33`).
- **→** The app receives the bare `X-Mesh-*` headers and `X-Mesh-Token`
  as forwarded by the gateway. Forgejo uses neither for identity: reads
  are open to anything that passes the gate, and writes need Forgejo's
  own login (the wallet via the bridge's OIDC, or a token)
  (`k8s/apps/forgejo/ingress.yaml:9`).
- **B** Past this point the invariant names the authority ambient:
  "Past the bridge everything is ambient authority"
  (`docs/desired-state/invariants.md:194`). An app that wants the
  device's identity must verify the token itself, as `jellyfinqc` and
  `guacjson` do (`config-server/cmd/jellyfinqc/main.go:58`,
  `config-server/cmd/guacjson/main.go:65`), or trust a header nothing
  authenticates.

### Hop 10 — the response

The response retraces the same pipes: nginx → gateway reverse proxy →
facethttp conn → QUIC bi-stream → meshtls front (or splice) → browser.
No hop checks or changes it, except error mapping: the gateway answers
502 on upstream failure (`config-server/gateway/gateway.go:110`), as does
the front (`config-server/meshtls/front.go:84`).

## Who believes what, in one table

| # | Hop | Verified here | Carried on, unverified by the next hop | Backing key |
|---|---|---|---|---|
| 1 | DNS | name in map, `gw` is kind gateway | fake IP | none (hub-supplied map) |
| 3 | TLS front | nothing about the request | Host header as sent | device root (local only) |
| 4 | dial | peer key = name map's key for `gw` | bundle | device member key (QUIC) |
| 5 | Authorize | member cert ↔ peer key, consent, blocklist, grant+group | connection identity, ≤ 1 h | gateway consent + Owner sovereign |
| 6 | Proxy | "came over a facet" | bare `X-Mesh-*` (ambient), `X-Mesh-Token` (signed) | gateway member key |
| 7 | nginx | Host → Ingress | everything | none |
| 8 | /authz | token iss/sig/time/aud, group | 200 status, `X-Auth-Request-*` | pinned gateway id |
| 9 | app | its own (Forgejo: own login for writes) | — | app's own |

## What a compromised X could forge

| Compromised | Can forge / do | Cannot forge | Bounded by |
|---|---|---|---|
| **Device** (member key, Kit, bundle, TLS root) | Act as itself, with its own name and groups, at every gated app, from any local process. Choose any Host, so reach any `<svc>.gw` its groups pass. Claim `X-Forwarded-Proto: https`. With the TLS root, impersonate any `*.mesh.internal` site to its own browsers (and, on Android Chrome, any site, per `config-server/meshtls/authority.go:22`). | Another device's identity or groups (member cert `aud` must equal its QUIC key, `sap:protocol/cert/authorize.go:750`); a token (gateway key); a group not in its cert. | Cert expiry or blocklist, effective at the next connect: ≤ `ConnMaxAge` (1 h) for a live connection. |
| **Gateway** (member key = token key) | Mint a valid `X-Mesh-Token` for **any** `sub`, `name`, `groups`, `aud`: every group gate opens; at `/authorize`, a code for any device identity at any `-token-client` (ArgoCD, `k8s/apps/siwe-oidc/deployment.yaml:87`); the same at `jellyfinqc`/`guacjson`, which pin the same key. Read every request and response in clear. | Member certs or grants (Owner/hub-signed), so it cannot impersonate a device to other members' facets; a wallet login at the bridge. | Re-keying the gateway and replacing every pin: bridge, jellyfinqc, guacjson (`k8s/apps/siwe-oidc/deployment.yaml:80`, `k8s/apps/jellyfin/deployment.yaml:151`, `k8s/apps/guacamole/deployment.yaml:206`). There is no expiry on the pin itself. |
| **Ingress** (nginx pods) | Skip `auth_request` and open every gated app to anyone, since it is the enforcement point. Forge bare `X-Mesh-*`. Replay any token it forwards, for that token's host, for ~70 s; that includes `auth.gw` tokens, which pass through it to the bridge, so it can obtain a device-login code at a token client. | A fresh token for a host it has not seen a token for; a token with other groups. | The 60 s TTL + 10 s leeway (`config-server/meshtoken/meshtoken.go:37`, `config-server/meshtoken/meshtoken.go:41`). |
| **Bridge** (siwe-oidc pod) | Answer 200 to any `/authz`, so it opens every gated app. Mint OIDC ID tokens with any `sub`/`groups` for every relying party (ArgoCD, Forgejo, Jellyfin, agents). | `X-Mesh-Token` (holds only the public id), so `jellyfinqc` and `guacjson` still hold; anything on the iroh plane. | Pod restart rotates its RSA key (`config-server/siweoidc/siweoidc.go:12`), but a compromised image survives restarts. |

Any pod on the pod network, for comparison: it can forge bare `X-Mesh-*`
and dial nginx directly, but gets 401 at `/authz` (tested,
`config-server/siweoidc/siweoidc_test.go:633`, case "no token"). It can
also bypass nginx and dial an app's Service directly. ADR-0032 records
that flannel enforces no NetworkPolicy
(`docs/technical/adrs/0032-app-seam-is-a-gateway-signed-identity-token.md:39`).

## Tested versus read

| Hop | Claim | Evidence |
|---|---|---|
| 1 | Unknown in-zone names are gated; stable fake IPs | **Test** `config-server/fakeip/dns_test.go:113`, `config-server/fakeip/dns_test.go:76` |
| 1 | `<svc>.<node>` does not resolve; `<svc>.gw` → (gw, ingress-http) | **Test (iroh tag)** `config-server/nodeagent_iroh_test.go:430` |
| 3 | Front terminates TLS and forwards with Host and `X-Forwarded-Proto` | **Test** `config-server/meshtls/meshtls_test.go:151` |
| 2–4 | `Tun.flow` → front/pool → `Agent.Dial` as one chain | **Read only.** `meshtun` has tests for `Pipe` counters only (`config-server/meshtun/pool_test.go:15`). |
| 4–5 | Device dials gw on ingress-http; a node with no grant is refused; aged connection closes | **Test (iroh tag)** `config-server/nodeagent_iroh_test.go:456`, `config-server/nodeagent_iroh_test.go:487`, `config-server/nodeagent_iroh_test.go:496` |
| 5 | Authorize rules (aud = peer, consent, group rule) | **Test (sap)**: `go test ./cert/` under sap's `protocol/` (`authorize_laws_test.go` and siblings), run green here. The iroh preamble/admit exchange is covered by sap's tagged `iroh-transport` suite, which was not run (sap's nix build). |
| 6 | Forged identity headers and token dropped; token minted for Host; not valid for another host | **Test** `config-server/gateway/gateway_test.go:32`; over real iroh, headers only: `config-server/nodeagent_iroh_test.go:465` (that test does not check the token) |
| 6 | Off-facet mount refuses; `X-Forwarded-Proto` handling | **Test** `config-server/gateway/gateway_test.go:97`, `config-server/gateway/gateway_test.go:132` |
| 7 | nginx sends token + `X-Original-URL` to `/authz` | **Read only** (comment `config-server/siweoidc/http.go:138`); live confirmation is recorded in ADR-0032's Confirmation section, not in a test |
| 8 | 200/401/403/400 matrix, rogue issuer, cross-host replay, expiry, port in host | **Test** `config-server/siweoidc/siweoidc_test.go:633`; token unit refusals `config-server/meshtoken/meshtoken_test.go:58` |
| 8′ | Device login at `/authorize` | **Test** `config-server/siweoidc/siweoidc_test.go:691` |
| 9 | Forgejo's posture | **Read only** (manifest comments) |

No test covers the whole path. The closest is the iroh-tagged end-to-end
test, which stops at an `httptest` upstream standing in for nginx.

## Surprises

- **The token key is the transport key.** The gateway's iroh identity
  and its `X-Mesh-Token` signing key are one Ed25519 key
  (`config-server/cmd/gateway/main.go:79` and
  `config-server/cmd/gateway/main.go:83`). Compromising the PVC yields
  both. ADR-0032 says "under its own member key"; this is by design, but
  the table above shows the consequence: the gateway is the strongest
  single point on the path, stronger than the bridge.
- **Comments still call the bare headers trustworthy.**
  `k8s/apps/ingress-nginx/application.yaml:13` says ClusterIP-only "is
  what makes X-Mesh-Node/Name/Groups trustworthy past the gateway", and
  `k8s/apps/gateway/deployment.yaml:88` says the gateway's headers "are
  the only ones nginx ever sees". Any pod can dial the controller's
  Service. ADR-0032 and the invariant
  (`docs/desired-state/invariants.md:196`) say the bare headers are never
  authority. The code agrees with the invariant; the comments predate it.
- **The `/authz` identity headers go nowhere.** `/authz` sets
  `X-Auth-Request-*` (`config-server/siweoidc/http.go:175`) "for an
  Ingress that asks via auth-response-headers", and the test asserts them
  (`config-server/siweoidc/siweoidc_test.go:668`). `rg auth-response-headers k8s/`
  finds nothing. Apps get only the gateway's bare headers and the token.
- **Nothing on the device ties Host to the flow.** The front forwards
  the browser's Host unchanged (`config-server/meshtls/front.go:73`), and
  the `:80` path is a byte splice. The resolver also forwards
  out-of-zone answers verbatim (`config-server/fakeip/dns.go:233`), so an
  outside DNS name could answer with a `198.18/15` address that the tun
  routes to a member. What stops a rebinding page is downstream: the
  gateway signs `aud` = that foreign Host, and nginx has no Ingress for
  it. That is inferred from reading; no test covers it.
- **The gate admits the device, not the page.** The group gate has no
  cookie and no origin: any page the device's browser loads can send
  requests to `*.gw.mesh.internal` that pass `/authz` with the device's
  groups. `docs/technical/deployed-state.md:220` records this for one
  app ("the gate is ambient, so this is the CSRF guard"). Nothing
  generalises it to the other apps that rely on the gate alone (e.g. the
  `*arr` apps set `AuthenticationMethod External`,
  `k8s/apps/sonarr/deployment.yaml:80`).
- **"Owner-signed" in the name map means "signed by its stated issuer".**
  `config-server/nodeagent/namemerge.go:11` calls every entry "an
  Owner-signed member cert verified at decode". The decode checks the
  signature under the cert's own `iss` (`config-server/issuer/namemap.go:160`,
  `sap:protocol/cert/sign.go:81`). Whether that `iss` resolves to the
  Owner is not checked at that point. The device therefore dials the key
  the hub's map names for `gw`.

## Open questions

1. **Does ingress-nginx pass `X-Mesh-Token` into the `auth_request`
   subrequest, and build `X-Original-URL` from the request Host rather
   than `X-Forwarded-Host`?** The bridge depends on both. To settle:
   read the controller's `nginx.tmpl` for the deployed chart version
   (`4.*`, `k8s/apps/ingress-nginx/application.yaml:34`), or run a
   kind-cluster test. Because the gateway's `SetXForwarded` sets
   `X-Forwarded-Host` equal to Host, the two readings agree on this path
   either way. They could differ only for a pod that dials nginx
   directly.
2. **Is a ~70 s replay window acceptable for `auth.gw` tokens?** Any
   party that sees a request to `auth.gw` (nginx, or a debugging proxy)
   can redeem a device login at a token client within the window. To
   settle: an explicit decision, or a `jti`/one-shot check on
   `/authorize` only.
3. **CSRF across gated apps.** Which gated apps take state-changing
   requests without their own CSRF guard? To settle: per-app audit, or a
   gate-level `Sec-Fetch-Site` check in `/authz`. A gate-level check
   would need nginx to forward that header, which question 1 does not
   cover.
4. **Should the device check a name-map entry's issuer against its
   Owner/hub speak-as before dialling?** It would not help against a
   compromised hub, which holds the speak-as anyway. It would make the
   comment true and close any path where a map is merged from elsewhere
   (`config-server/nodeagent/agent.go:645`). To settle: read
   `mergeNameMaps` with that question in mind.
5. **Mid-connection revocation.** A blocklisted device keeps its admitted
   connection, and so keeps getting fresh tokens, for up to 1 h. ADR-0032
   says revocation is "60 s plus the connection bound (1 h)". Is 1 h
   still the intended ceiling? To settle: an owner decision.

## How this was verified

- Read every cited line in this worktree (`main` a82bdbe) and in
  `~/git/sap` at 9f064ec. The citations were checked mechanically by
  `/tmp/swarm/check-explore.sh x-trace`.
- Ran the C-free suites on the packages on the path:
  `go test -count=1 ./gateway/ ./meshtoken/ ./siweoidc/ ./meshtls/ ./fakeip/ ./nodeagent/`
  under `config-server/`. All `ok`.
- Ran sap's C-free suites for the two protocol packages on the path:
  `go test -count=1 ./cert/ ./facethttp/` under `~/git/sap/protocol`
  → both `ok` (sap worktree left clean).
- Ran the iroh-tagged end-to-end test, which covers hops 1, 4, 5 and 6
  over a real local relay:
  `scripts/test-iroh.sh config-server -run 'TestNodeAgentEndToEnd$' -race=false`
  → `ok github.com/marnyg/talos-config/config-server 18.192s`.
- `rg -n "auth-response-headers|X-Auth-Request" k8s/ config-server`:
  only the bridge sets them; no Ingress consumes them.
- `rg -n "meshtoken.NewVerifier" config-server`: three verifiers
  (bridge, jellyfinqc, guacjson).
- Read only, not executed: everything in hop 7 (nginx), the live pins,
  the `Tun.flow` → front → pool chain as a whole, Forgejo's behaviour,
  the DNS-rebinding and CSRF reasoning in Surprises.
- No cluster, network, kubectl or secrets were touched.
