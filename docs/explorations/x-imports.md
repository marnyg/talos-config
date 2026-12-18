# The package layers of both repos and the hub ↔ protocol seam, read off the import graph

> Method: derive the architecture from `go list` (packages, imports, build tags) and a selector count, then check the docs against it. Scope: `config-server/` here and sap's five Go modules (`protocol`, `iroh-go`, `iroh-transport`, `actors`, `agent`). Read against talos-config a82bdbe and sap 9f064ec.

## Method

I listed every package with `go list -json` in each module, once untagged and once with `-tags iroh`, and unioned the two. Production imports (`Imports`) make the graph. Test imports (`TestImports`, `XTestImports`) are kept apart and noted where they add edges. From that graph I computed:

- **layer** = the longest import path from a package down to a leaf (layer 0 imports nothing internal);
- **fan-out** = how many internal packages (this repo's plus sap's) a package imports directly;
- **fan-in** = how many internal packages import it directly;
- a **transitive reduction** (an edge is dropped when another import already reaches the target), used only to make the diagrams legible.

For the seam I parsed every hub `.go` file with `go/parser` and counted the selectors on each imported sap package (`cert.ActorID`, `irohtransport.Bind`, …). The parser resolves no types. A selector counts only when its left side is an unresolved identifier that matches an import name, so a local variable named `cert` is not counted. The commands and trimmed output are in the appendix.

What this method shows: which package can reach which, the build-tag-dependent part of the graph, the exact surface the hub uses from sap, and whether a written dependency rule holds. It does **not** show runtime coupling: wire formats shared without an import (JSON on a facet), which process calls which, or whether a dependency is *meant*. A short import can still be a deep coupling. `issuer.Kit` is one type, and it is also a wire contract between the hub and every member. Where I say why an edge exists, that comes from reading the cited line, not from the graph. Only GOOS=linux was listed (plus one GOOS=android spot-check). The darwin-only files in `cmd/irohup` add no package edges, but I did not list them.

## The data in numbers

| | talos-config `config-server` | sap (5 modules) |
|---|---|---|
| packages (untagged ∪ `iroh`) | 30 (28 untagged; `meshtun` and `mobile` exist only under `iroh`) | 36, of which 3 are `doc.go`-only (`protocol`, `actors`, `agent`) |
| internal production edges | 83 | 103 |
| after transitive reduction | 40 | 51 |
| depth (layers) | 0–5 | 0–6 |
| cgo packages | none of its own | `iroh-go/iroh` (`iroh_ffi.go`, `link.go`) |
| non-std third-party imports | 18 roots (talos machinery, grpc, gvisor, wireguard/tun, go-git, age, …) | `protocol`: secp256k1, jcs, x/crypto only; `actors`, `iroh-transport`: none; `agent`: modernc sqlite |

The `iroh` tag belongs to the consumers. `iroh-transport` itself carries no build constraint. What it needs is cgo, through `iroh-go/iroh`. With `CGO_ENABLED=0 -tags iroh` the hub fails to list with "build constraints exclude all Go files in …/iroh-go@v0.1.1/iroh". In the hub, the tag picks between real and stub files: `config-server/hubiroh.go:1` against `config-server/hubiroh_stub.go:1`, `config-server/cmd/gateway/main.go:1` against its `main_stub.go`, and the same pair for `cmd/nodeagent` and `cmd/irohup`. It also hides two packages completely (`config-server/meshtun/pool.go:1`, `config-server/mobile/mobile.go:1`). Untagged, `go list -deps ./...` reaches 6 sap packages and no `iroh-*`. Tagged, it adds `iroh-transport` and `iroh-go/iroh`. This is the graph-level form of the AGENTS.md warning that the untagged suite "does not gate the hub" (`AGENTS.md:49`): the untagged graph lacks the transport, the member runtime's dial and accept paths (`config-server/nodeagent/agent.go:1`, `config-server/nodeagent/caller.go:1`), and two whole packages.

## Layers of the hub (`config-server`)

Drawn from the transitively reduced graph, grouped by computed layer. Arrows point from importer to imported. Each double-bordered node is a sap package. Its own internal edges live in the second diagram, so here it sits at layer 0.

```mermaid
flowchart TD
  subgraph L5["layer 5"]
    hub_cmd_gateway["cmd/gateway"]
    hub_cmd_irohup["cmd/irohup"]
    hub_mobile["mobile"]
  end
  subgraph L4["layer 4"]
    hub__["config-server (main)"]
    hub_cmd_nodeagent["cmd/nodeagent"]
    hub_gateway["gateway"]
    hub_meshtun["meshtun"]
  end
  subgraph L3["layer 3"]
    hub_cmd_guacjson["cmd/guacjson"]
    hub_cmd_jellyfinqc["cmd/jellyfinqc"]
    hub_cmd_siweoidc["cmd/siweoidc"]
    hub_enroll["enroll"]
    hub_nodeagent["nodeagent"]
  end
  subgraph L2["layer 2"]
    hub_guacjson["guacjson"]
    hub_issuer["issuer"]
    hub_jellyfinqc["jellyfinqc"]
    hub_siweoidc["siweoidc"]
  end
  subgraph L1["layer 1"]
    hub_boottoken["boottoken"]
    hub_cmd_recover["cmd/recover"]
    hub_meshtoken["meshtoken"]
    hub_policy["policy"]
  end
  subgraph L0["layer 0"]
    hub_cmd_kmsprobe["cmd/kmsprobe"]
    hub_deviceflow["deviceflow"]
    hub_enrollmsg["enrollmsg"]
    hub_ethsig["ethsig"]
    hub_fakeip["fakeip"]
    hub_gitsrc["gitsrc"]
    hub_machines["machines"]
    hub_masterderive["masterderive"]
    hub_meshtls["meshtls"]
    hub_walletsign["walletsign"]
    sap_iroh_transport[["sap: iroh-transport"]]
    sap_protocol_actor[["sap: protocol/actor"]]
    sap_protocol_cert[["sap: protocol/cert"]]
    sap_protocol_envelope[["sap: protocol/envelope"]]
    sap_protocol_facethttp[["sap: protocol/facethttp"]]
  end
  hub__ --> hub_boottoken
  hub__ --> hub_deviceflow
  hub__ --> hub_enroll
  hub__ --> hub_fakeip
  hub__ --> hub_gitsrc
  hub__ --> hub_machines
  hub__ --> hub_nodeagent
  hub__ --> sap_protocol_facethttp
  hub_boottoken --> hub_masterderive
  hub_cmd_gateway --> hub_gateway
  hub_cmd_guacjson --> hub_guacjson
  hub_cmd_irohup --> hub_meshtun
  hub_cmd_irohup --> hub_walletsign
  hub_cmd_jellyfinqc --> hub_jellyfinqc
  hub_cmd_nodeagent --> hub_nodeagent
  hub_cmd_recover --> hub_masterderive
  hub_cmd_siweoidc --> hub_policy
  hub_cmd_siweoidc --> hub_siweoidc
  hub_enroll --> hub_issuer
  hub_gateway --> hub_meshtoken
  hub_gateway --> hub_nodeagent
  hub_gateway --> sap_protocol_facethttp
  hub_guacjson --> hub_meshtoken
  hub_issuer --> hub_enrollmsg
  hub_issuer --> hub_ethsig
  hub_issuer --> hub_policy
  hub_issuer --> sap_protocol_actor
  hub_issuer --> sap_protocol_envelope
  hub_jellyfinqc --> hub_meshtoken
  hub_meshtoken --> sap_protocol_cert
  hub_meshtun --> hub_fakeip
  hub_meshtun --> hub_meshtls
  hub_meshtun --> hub_nodeagent
  hub_meshtun --> sap_protocol_facethttp
  hub_mobile --> hub_meshtun
  hub_nodeagent --> hub_issuer
  hub_nodeagent --> sap_iroh_transport
  hub_policy --> sap_protocol_cert
  hub_siweoidc --> hub_ethsig
  hub_siweoidc --> hub_meshtoken
```

How to read the layers:

- **Layer 0** holds leaf utilities with no internal imports: `ethsig`, `enrollmsg`, `masterderive`, `fakeip`, `meshtls`, `gitsrc`, `machines`, `deviceflow`, `walletsign`. Above them, everything else rests on one sap package, `protocol/cert`.
- **Layer 1** is `policy` (imports only `cert`: `config-server/policy/policy.go:34`, `config-server/policy/pins.go:41`) and `meshtoken` (only `cert`: `config-server/meshtoken/meshtoken.go:28`). Both are vocabularies that several roles share. The domain model calls `policy` "the shared vocabulary hub and receivers agree on" (`docs/desired-state/domain-model.md:942`). The graph agrees: hub main, `issuer`, `nodeagent`, `cmd/irohup`, `cmd/nodeagent` and `cmd/siweoidc` import it.
- **Layer 2** is `issuer`, the hub's minting actor, plus the three `meshtoken` verifiers (`siweoidc`, `jellyfinqc`, `guacjson`).
- **Layer 3** is `nodeagent`, the member runtime, and `enroll`. **`nodeagent` sits above `issuer`.** The next section takes this up.
- **Layers 4–5** are the composers: hub main, `gateway`, `meshtun`, and the binaries. `mobile` and `cmd/irohup` sit on `meshtun`, which sits on `nodeagent`. That matches "one `nodeagent` runtime over different links" (`docs/desired-state/domain-model.md:144`) and "`config-server/fakeip` … under `config-server/meshtun`" (`docs/desired-state/domain-model.md:1000`). The p0agent extension binary (`cmd/nodeagent`) imports `nodeagent` directly, without `meshtun`.

## Layers of sap

The same reduction, grouped by module, with each package's computed layer in parentheses. The three `doc.go`-only root packages are left out.

```mermaid
flowchart TD
  subgraph m_agent["module agent"]
    sap_agent_child["agent/child (L3)"]
    sap_agent_cmd_agent_spawn["agent/cmd/agent-spawn (L6)"]
    sap_agent_cmd_child["agent/cmd/child (L6)"]
    sap_agent_cmd_parent["agent/cmd/parent (L6)"]
    sap_agent_cmd_sap["agent/cmd/sap (L0)"]
    sap_agent_parent["agent/parent (L5)"]
    sap_agent_pirpc["agent/pirpc (L0)"]
  end
  subgraph m_actors["module actors"]
    sap_actors_boot["actors/boot (L5)"]
    sap_actors_child["actors/child (L4)"]
    sap_actors_cmd_child["actors/cmd/child (L6)"]
    sap_actors_cmd_lighthouse["actors/cmd/lighthouse (L6)"]
    sap_actors_cmd_provisioner["actors/cmd/provisioner (L6)"]
    sap_actors_cmd_spawn["actors/cmd/spawn (L6)"]
    sap_actors_driver["actors/driver (L0)"]
    sap_actors_driver_docker["actors/driver/docker (L5)"]
    sap_actors_driver_k8s["actors/driver/k8s (L5)"]
    sap_actors_keyfile["actors/keyfile (L0)"]
    sap_actors_relaygate["actors/relaygate (L4)"]
  end
  subgraph m_iroh_transport["module iroh-transport"]
    sap_iroh_transport["iroh-transport (L3)"]
  end
  subgraph m_iroh_go["module iroh-go"]
    sap_iroh_go_cmd_p0relay["iroh-go/cmd/p0relay (L1)"]
    sap_iroh_go_cmd_smoke["iroh-go/cmd/smoke (L1)"]
    sap_iroh_go_iroh["iroh-go/iroh (L0)"]
  end
  subgraph m_protocol["module protocol"]
    sap_protocol_actor["protocol/actor (L2)"]
    sap_protocol_cert["protocol/cert (L0)"]
    sap_protocol_clock["protocol/clock (L1)"]
    sap_protocol_conformance["protocol/conformance (L0)"]
    sap_protocol_envelope["protocol/envelope (L1)"]
    sap_protocol_facethttp["protocol/facethttp (L1)"]
    sap_protocol_internal_actortest["protocol/internal/actortest (L3)"]
    sap_protocol_lighthouse["protocol/lighthouse (L3)"]
    sap_protocol_postage["protocol/postage (L0)"]
    sap_protocol_provisioner["protocol/provisioner (L4)"]
    sap_protocol_spawn["protocol/spawn (L3)"]
  end
  sap_actors_boot --> sap_actors_keyfile
  sap_actors_boot --> sap_actors_relaygate
  sap_actors_boot --> sap_iroh_transport
  sap_actors_child --> sap_protocol_spawn
  sap_actors_cmd_child --> sap_actors_boot
  sap_actors_cmd_child --> sap_actors_child
  sap_actors_cmd_child --> sap_actors_driver
  sap_actors_cmd_lighthouse --> sap_actors_boot
  sap_actors_cmd_lighthouse --> sap_protocol_lighthouse
  sap_actors_cmd_provisioner --> sap_actors_boot
  sap_actors_cmd_provisioner --> sap_actors_driver_docker
  sap_actors_cmd_provisioner --> sap_actors_driver_k8s
  sap_actors_cmd_provisioner --> sap_protocol_lighthouse
  sap_actors_cmd_spawn --> sap_actors_boot
  sap_actors_cmd_spawn --> sap_actors_child
  sap_actors_cmd_spawn --> sap_protocol_lighthouse
  sap_actors_driver_docker --> sap_actors_driver
  sap_actors_driver_docker --> sap_protocol_provisioner
  sap_actors_driver_k8s --> sap_actors_driver
  sap_actors_driver_k8s --> sap_protocol_provisioner
  sap_actors_relaygate --> sap_protocol_spawn
  sap_agent_child --> sap_agent_pirpc
  sap_agent_child --> sap_protocol_actor
  sap_agent_child --> sap_protocol_facethttp
  sap_agent_cmd_agent_spawn --> sap_actors_boot
  sap_agent_cmd_agent_spawn --> sap_actors_child
  sap_agent_cmd_agent_spawn --> sap_agent_child
  sap_agent_cmd_agent_spawn --> sap_protocol_lighthouse
  sap_agent_cmd_child --> sap_actors_boot
  sap_agent_cmd_child --> sap_actors_child
  sap_agent_cmd_child --> sap_actors_driver
  sap_agent_cmd_child --> sap_agent_child
  sap_agent_cmd_parent --> sap_actors_boot
  sap_agent_cmd_parent --> sap_agent_parent
  sap_agent_cmd_parent --> sap_protocol_lighthouse
  sap_agent_parent --> sap_actors_child
  sap_agent_parent --> sap_agent_child
  sap_iroh_go_cmd_p0relay --> sap_iroh_go_iroh
  sap_iroh_go_cmd_smoke --> sap_iroh_go_iroh
  sap_iroh_transport --> sap_iroh_go_iroh
  sap_iroh_transport --> sap_protocol_actor
  sap_protocol_actor --> sap_protocol_clock
  sap_protocol_actor --> sap_protocol_envelope
  sap_protocol_actor --> sap_protocol_postage
  sap_protocol_clock --> sap_protocol_cert
  sap_protocol_envelope --> sap_protocol_cert
  sap_protocol_facethttp --> sap_protocol_cert
  sap_protocol_internal_actortest --> sap_protocol_actor
  sap_protocol_lighthouse --> sap_protocol_actor
  sap_protocol_provisioner --> sap_protocol_spawn
  sap_protocol_spawn --> sap_protocol_actor
```

Every edge between modules points one way: `agent` → `actors` → `iroh-transport` → (`iroh-go`, `protocol`). Inside `protocol` the order is `cert` (0) ← `clock`, `envelope`, `facethttp` (1) ← `actor` (2) ← `lighthouse`, `spawn` (3) ← `provisioner` (4). `postage` is a second leaf: `actor` imports it (`sap:protocol/actor/actor.go:88`), and it imports nothing internal. `iroh-transport` sits at layer 3 because it needs `actor`'s `Endpoint`/`Stream` contract and `cert.ActorID` (`sap:iroh-transport/endpoint.go:12` to 14). This matches "`protocol/` never imports a concrete transport" (`sap:docs/desired-state/domain-model.md:858`).

Two small cross-package edges in `actors` are explained by the selectors. `relaygate` imports `protocol/spawn` only for the constant `FacetRelay` (`sap:actors/relaygate/gate.go:43`). The generic child binary imports `actors/driver` only for `ParamsEnv`, the env var a driver uses to hand over the intro (`sap:actors/cmd/child/main.go:48`).

## The seam: what the hub takes from sap

`config-server/go.mod` requires `iroh-transport` (`config-server/go.mod:10`) and `protocol` (`config-server/go.mod:70`) directly, and `iroh-go` only as `// indirect` (`config-server/go.mod:36`). 38 non-test files and 25 test files import sap. Of sap's packages the hub uses **five**: `protocol/{cert,actor,facethttp,envelope}` and `iroh-transport`. It never imports `iroh-go`, `actors`, `agent`, or `protocol/{clock,postage,lighthouse,spawn,provisioner}` directly; it reaches `clock` and `postage` only transitively, through `actor` (tagged or not).

| sap package | hub packages importing it (prod) | distinct identifiers used | what for, with the line that shows it |
|---|---|---|---|
| `protocol/cert` | 14: main, `policy`, `meshtoken`, `issuer`, `enroll`, `nodeagent`, `gateway`, `siweoidc`, `mobile`, 5 `cmd/*` | 31 (`ActorID` alone: 137 references) | The identity type everywhere. Minting: `issuer` signs and verifies certs (`config-server/issuer/issuer.go:261` canonical bytes; `config-server/issuer/bundle.go:316` `SpeaksFor`). Receiver decision: `cert.Authorize` in hub main (`config-server/hubfacet.go:133`) and in the member runtime (`config-server/nodeagent/agent.go:816`). Pins and rotation: `config-server/policy/pins.go:219` (`AssembleRotation`), `config-server/hubseal.go:228` (`NewPin`). Bundles on connect: `config-server/hubcaller.go:120`, `config-server/nodeagent/caller.go:165`. `Identity` for the gateway's per-request token: `config-server/meshtoken/meshtoken.go:83`. |
| `protocol/actor` | 4: main, `issuer`, `enroll`, `nodeagent` | 14 | The actor runtime: `actor.New` in `config-server/issuer/issuer.go:149`, `config-server/enroll/enroll.go:53`, `config-server/nodeagent/agent.go:215`. Hub transport composition: `NewMemoryNetwork` plus `NewMulti` (memory ∪ wan) at `config-server/hubseal.go:145` and `config-server/hubseal.go:161`. The renew facet, served by wrapping the stock handler (`config-server/issuer/issuer.go:162`) and called by the member (`config-server/nodeagent/agent.go:745`). |
| `protocol/facethttp` | 3: main, `gateway`, `meshtun` | 4 | Streams as HTTP. Accept side: `facethttp.Server` at `config-server/hubfacet.go:203` and `config-server/gateway/gateway.go:129`; `IdentityFrom` at `config-server/gateway/gateway.go:97`. Dial side: `facethttp.Dialed` at `config-server/bootstrap.go:377`, `config-server/clusterwatch.go:579`, `config-server/meshtun/tun.go:141`. |
| `protocol/envelope` | 1: `issuer` | 1 | `SplitProof`, to find the caller's speak-as in an invocation proof: `config-server/issuer/bundle.go:256`. |
| `iroh-transport` | 7 (tagged only): main, `nodeagent`, `meshtun`, `mobile`, `cmd/{gateway,irohup,nodeagent}` | 6 | `Bind` makes the endpoint (`config-server/hubiroh.go:35`, `config-server/nodeagent/agent.go:204`). `Conn`/`Raw` are the stream types the member pool and splices hold (`config-server/meshtun/pool.go:60`, `config-server/nodeagent/agent.go:885`). `SetLogLevel` is called by the four binaries (`config-server/cmd/gateway/main.go:64`). |

Read as a whole: the hub's coupling to the protocol is mostly `cert`, the data types and the verifier. A smaller part is `actor`, which runs actors inside the hub and the member. `facethttp` and `iroh-transport` are thin adapters. Nothing in the hub reaches below `actor` into `clock` or `postage`. Envelope handling stays inside the runtime, except for the one `SplitProof` call.

## Fan-in and fan-out, top 10

Production imports, untagged ∪ `iroh`, counting internal packages of both repos. Ties at rank 10 are all listed.

**talos-config**

| # | fan-out | n | fan-in | n |
|---|---|---|---|---|
| 1 | config-server (main) | 16 | sap `protocol/cert` | 14 |
| 2 | `cmd/irohup` | 9 | `nodeagent` | 7 |
| 3 | `mobile` | 7 | `meshtoken` | 7 |
| 4 | `cmd/gateway` | 6 | sap `iroh-transport` | 7 |
| 5 | `issuer` | 6 | `policy` | 6 |
| 6 | `meshtun` | 5 | `issuer` | 6 |
| 7 | `nodeagent` | 5 | `fakeip` | 4 |
| 8 | `cmd/siweoidc` | 4 | `ethsig` | 4 |
| 9 | `gateway` | 4 | sap `protocol/actor` | 4 |
| 10 | `enroll`, `siweoidc`, `cmd/{guacjson,jellyfinqc,nodeagent}` | 3 | `masterderive`, `meshtls`, sap `protocol/facethttp` | 3 |

**sap**

| # | fan-out | n | fan-in | n |
|---|---|---|---|---|
| 1 | `agent/cmd/parent` | 10 | `protocol/cert` | 23 |
| 2 | `agent/cmd/agent-spawn` | 9 | `protocol/actor` | 13 |
| 3 | `agent/cmd/child` | 8 | `protocol/spawn` | 10 |
| 4 | `actors/cmd/child` | 7 | `actors/boot` | 7 |
| 5 | `actors/cmd/provisioner` | 7 | `iroh-transport` | 6 |
| 6 | `actors/cmd/lighthouse` | 6 | `actors/child` | 5 |
| 7 | `actors/cmd/spawn` | 6 | `protocol/lighthouse` | 5 |
| 8 | `agent/parent` | 6 | `actors/relaygate` | 4 |
| 9 | `actors/boot` | 5 | `actors/driver` | 4 |
| 10 | `actors/relaygate`, `agent/child`, `protocol/actor` | 4 | `protocol/facethttp`, `agent/child` | 4 |

`protocol/cert` has the highest fan-in in both repos (37 importers across the two). Any change to its exported surface reaches the most code on both sides of the seam. In the hub, the most-imported packages after it are `nodeagent` and `meshtoken`, not `issuer`. Among libraries (not binaries), `issuer` (6) and `nodeagent` (5) have the highest fan-out. In sap, the top fan-out entries are all `cmd/` binaries; the top library is `actors/boot` (5), the binaries' shared start.

## Documented layering, checked mechanically

Each rule below is a query over the `go list` JSON (script in the appendix). Test imports are included.

| rule | written at | result |
|---|---|---|
| R1 `protocol`, `iroh-*`, `actors` never import `agent` | `sap:AGENTS.md:13`, `sap:docs/technical/adrs/0013-the-agent-product-is-an-outside-application-module.md:161` | PASS: 0 edges |
| R2 no non-agent `go.mod` names `marnyg/sap/agent` (what `pre-push` enforces) | same ADR, `.githooks/pre-push` line 23 in sap | PASS: 0 lines |
| R3 `agent` uses no `internal/` package | `sap:docs/technical/adrs/0013-the-agent-product-is-an-outside-application-module.md:174` | PASS. Vacuous across modules, since the Go toolchain refuses it; the only `internal` package is `protocol/internal/actortest`, which only `protocol` tests import |
| R4 nothing in sap imports talos-config | `sap:AGENTS.md:11`, `docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:23` | PASS: the string "talos-config" occurs only in comments, e.g. `sap:protocol/lighthouse/lighthouse_test.go:365` |
| R5 `protocol` imports no transport, runtime or platform SDK | `sap:docs/desired-state/domain-model.md:742`, `sap:docs/desired-state/domain-model.md:858`, `sap:README.md:16` | PASS: only `protocol/*` plus secp256k1, jcs, x/crypto |
| R6 the hub imports only `protocol/*` and `iroh-transport` | `sap:README.md:43` | PASS |
| R7 `iroh-transport` imports only `protocol` and `iroh-go` | `sap:README.md:18` | PASS |
| R8 the protocol does not import config-server | `docs/technical/adrs/0020-monorepo-around-the-actor-protocol.md:38` (superseded, still true) | PASS (same query as R4) |

The pre-push gate behind ADR-0013 greps `go.mod` files. It does not inspect imports. That is enough: a cross-module import cannot compile unless the module is named in `go.mod`, so R1 and R2 cannot disagree. The graph confirms they don't.

## Where the imports strain the documented layering

No written rule is broken. Three edges are at odds with how the docs *describe* the roles. These are findings for a human to weigh, not violations.

1. **The member runtime imports the hub's issuer.** `nodeagent` imports `issuer` from six files (`config-server/nodeagent/agent.go:61`, `config-server/nodeagent/hubclient.go:14`, `config-server/nodeagent/state.go:24`, …). The selectors are wire types only: `Kit`, `Bundle`, `NameEntry`, `DecodeKit`, `DecodeBundle`, `FacetBundle`, `BeatFacets`, `GrantTTL`. They are defined beside the minting actor (`config-server/issuer/issuer.go:402` `Kit`, `config-server/issuer/bundle.go:103` `Bundle`, `config-server/issuer/namemap.go:42` `NameEntry`, `config-server/issuer/issuer.go:110` `Issuer`). The invariants name the issuer as a *hub actor* (`docs/desired-state/invariants.md:75`), and the domain model places the member runtime on members (`docs/desired-state/domain-model.md:786`). So every member binary links the hub's minting code (1165 non-test lines) and, through it, `ethsig` and `enrollmsg`. `go list -deps` confirms this for `./mobile` under GOOS=android. Inference: the package mixes two things that change for different reasons, the hub↔member wire contract and the hub-side minting logic.
2. **Hub main imports the member runtime.** `config-server/main.go:33` imports `nodeagent` for `EnrollPath` (`config-server/main.go:296`), `HubName` (`config-server/deviceenroll.go:82`), and `Config`/`Patch`/`EnrollRequest` (`config-server/nodeenroll.go:66`). Together with item 1, the hub side and the member side each import the other's role package. The graph stays acyclic only because the member→hub edge lands on `issuer` and the hub→member edge starts at `main`. There is no neutral package for the hub↔member wire.
3. **The receiver decision is built twice in the hub.** `config-server/hubfacet.go:133` and `config-server/nodeagent/agent.go:816` construct the same `cert.Authorize(cert.Input{Receiver{…, Pins}, AcceptTable, Blocklist, Now, ALPN, Peer, Bundle})`, and `config-server/hubfacet.go:10` says so. Both pass `Pins`. Inside sap, stream admission goes through `(*Actor).AdmitStream` (`sap:protocol/actor/stream.go:109`, used at `sap:agent/parent/parent.go:452`). That function exists *because* "pins were dropped twice before this lived in the protocol". It takes no blocklist and no ALPN-keyed accept table, so it is not a drop-in replacement for the hub's version. Both hub copies call the one-chain verifier (`sap:protocol/cert/authorize.go:734`) and do not copy its rules. The duplication is the five-field assembly around it.

## Surprises

- `config-server/go.mod` puts the direct requirement on `sap/protocol` in the *indirect* block (`config-server/go.mod:70`), without `// indirect`. sap's `actors/go.mod` does the same for `iroh-transport` (`sap:actors/go.mod:11`). Both are cosmetic; the toolchain accepts them.
- `AGENTS.md:13` says the hub "requires `github.com/marnyg/sap/{protocol, iroh-transport,iroh-go}` by tag". The graph says the hub imports nothing from `iroh-go`, which is required only as `// indirect`. sap's README states it exactly (`sap:README.md:43`).
- `meshtun` and `mobile` do not exist in the untagged graph. `go list ./meshtun` without the tag fails with "build constraints exclude all Go files". So untagged `go vet`/`go test ./...` cannot see them at all, not even to type-check.
- The hub's seam with the protocol is narrow in packages (5 of sap's 23 non-command, non-doc packages) but wide in one of them: 31 distinct `cert` identifiers. `cert.ActorID` makes up most of the references.
- `iroh-transport` is untagged in sap. The `iroh` tag the AGENTS.md files talk about is a consumer convention (the hub's and `actors/cmd`'s), not a property of the transport module.
- In sap, `agent/parent` imports the generic `actors/child` under the alias `sapchild` (`sap:agent/parent/parent.go:18`) beside its own `agent/child`. This is allowed by ADR-0013 (agent → actors), and it is the only place two packages named `child` meet.

## Open questions

- Is the `nodeagent → issuer` edge intended? Something that would settle it: an ADR, or a `domain-model.md` sentence placing `Kit`/`Bundle`/`NameEntry` as a hub↔member wire contract. If no such text exists, the owner decides whether the wire types get their own package (Lowy/Hickey reviews would weigh in).
- Could the hub's two `cert.Authorize` assemblies share one helper, or could the protocol's `AdmitStream` grow the blocklist and ALPN accept table? Answering this needs someone who knows why ADR-0005-style "consumer-driven runtime additions" were not used here. I did not read the history.
- Does the hub's graph differ on darwin? `cmd/irohup` has darwin-only files (`config-server/cmd/irohup/tun.go:1`). Listing with `GOOS=darwin -tags iroh` would settle it, but cgo cross-listing may need a darwin toolchain. I did not try.
- The sap graph is at `9f064ec`, while the hub consumes `protocol/v0.1.1`. Six protocol commits since the tag touch `actor/renew.go`, `cert/authorize.go`, `envelope`, `facethttp` and add `conformance`. The only new package is test-only `conformance`, so the package graph is the same, but I did not diff exported symbols. Building the hub against HEAD through a `go.work` failed offline: the workspace's version selection wanted `genproto`, which is not in the module cache.

## How this was verified

Run:

- `go list -json` (with and without `-tags iroh`) in `config-server/` and in each of sap's five module roots. All exit 0. `CGO_ENABLED=0 go list -tags iroh ./...` in `config-server/` exits 1 on `iroh-go/iroh`.
- `go list -deps ./...` untagged (0 `sap/iroh*`, 6 `sap/protocol*`) and tagged (2 `sap/iroh*`). `GOOS=android go list -tags iroh -deps ./mobile` includes `issuer`, `ethsig`, `enrollmsg`, `policy`.
- `go build ./...` (untagged) and `go vet -tags iroh ./...` in `config-server/` against the pinned v0.1.1. Both exit 0. vet compiles the cgo package but does not link.
- A stdlib-only `go/ast` program counting selectors per (file, sap import), run over the hub and over sap.
- Python over the JSON for layers, fan-in/out, transitive reduction, the R1–R7 rules and the Mermaid source.
- `rg -n '"github.com/marnyg/sap' config-server -g '*.go'` for the 90 import lines.

Only read, not run: the ADRs and domain models cited above, and `sap:protocol/actor/stream.go:109` for what `AdmitStream` covers. No test suite was run; the claims here are structural.

## Appendix: commands and trimmed output

All with `GOFLAGS=-mod=mod GOPROXY=off`, scratch in `/tmp/swarm/x-imports.work/`.

```sh
cd config-server
go list -f '{{.ImportPath}} {{join .Imports " "}}' ./...          # 28 lines
go list -tags iroh -f '{{.ImportPath}} {{join .Imports " "}}' ./... # 30 lines
CGO_ENABLED=0 go list -tags iroh ./...
#  …imports github.com/marnyg/sap/iroh-go/iroh: build constraints exclude
#  all Go files in …/sap/iroh-go@v0.1.1/iroh                       (exit 1)
for t in "" iroh; do go list -tags "$t" \
  -json=ImportPath,Imports,TestImports,XTestImports,GoFiles,CgoFiles ./... ; done
# and the same in ~/git/sap/{protocol,iroh-go,iroh-transport,actors,agent}
```

Untagged → tagged diff of the hub (internal imports only):

```text
.            + sap/iroh-transport
cmd/gateway  (stub) → gateway issuer meshtoken nodeagent sap/iroh-transport sap/protocol/cert
cmd/irohup   nodeagent policy → + fakeip issuer meshtls meshtun walletsign sap/iroh-transport sap/protocol/cert
cmd/nodeagent (stub) → nodeagent policy sap/iroh-transport
nodeagent    issuer policy cert → + sap/iroh-transport sap/protocol/actor
meshtun      (absent) → fakeip meshtls nodeagent sap/iroh-transport sap/protocol/facethttp
mobile       (absent) → fakeip issuer meshtls meshtun nodeagent sap/iroh-transport sap/protocol/cert
```

Selector counts, non-test hub files, aggregated per sap package (trimmed):

```text
protocol/cert (31):  ActorID 137, Cert 81, Bundle 14, Pin 14, DecodeCert 13, Encode 13,
                     Policy 10, Verify 10, NewEdSigner 9, VerbInvoke 9, Caveats 8, Sign 8,
                     VerbMember 6, NewPin 4, VerbSpeakAs 4, Identity 3, Result 3, …
protocol/actor (14): Endpoint 6, Actor 4, ErrUnreachable 4, FacetRenew 4, Invocation 3, New 3,
                     Transport 2, EncodeRenewRequest, DecodeRenewResponse, NewMemoryNetwork,
                     NewMulti, MemoryNetwork, ErrNoTransport, Reply
iroh-transport (6):  Conn 9, Raw 5, SetLogLevel 4, Endpoint 3, Bind 2, Options 2
protocol/facethttp:  Dialed 3, IdentityFrom 3, Listener 2, Server 2
protocol/envelope:   SplitProof 1
```

Rules script output:

```text
PASS R1 protocol/iroh-*/actors never import sap/agent 0 []
PASS R2 no non-agent go.mod names sap/agent 0 []
PASS R3 agent uses no internal/ package 0 []
PASS R4 nothing in sap imports talos-config 0 []
PASS R5 protocol imports no transport/runtime module 0 []
PASS R6 hub imports only sap/protocol/* and sap/iroh-transport 0 []
PASS R7 iroh-transport imports only protocol + iroh-go 0 []
```

Test-only edges (not in the diagrams): hub main → `gateway`, `meshtoken`; `enroll` → `enrollmsg`; `guacjson`, `jellyfinqc` → `protocol/cert`. In sap: `protocol/cert` x-tests → `postage`; `protocol/{spawn,provisioner}` → `protocol/internal/actortest`; `actors/relaygate` → `iroh-transport`, `actors/child`, `actors/keyfile`; `protocol/conformance` (test-only package) → `actor`, `cert`, `envelope`, `postage`.
