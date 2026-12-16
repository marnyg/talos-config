# homeostat

The homeostat keeps a few variables of a life inside bands the owner chose: days since a haircut, sleep, disk headroom, model spend.
Each variable is a **loop** with a sensor, a band, and **grants** that say what the system may do when the loop leaves its band.
A deterministic tick reads the sensors, judges each band and acts within the grants. The tick uses no model (invariant 12).
The **ledger** (SQLite) records every decision and every act. Only a verified person writes purpose, through the identity bridge (invariant 2).
A model chat can explain what is going on and draft proposals. It never decides (invariant 7).

The design is in [`docs/desired-state/`](docs/desired-state/): the invariants, the domain model and the first loops. Read it before you change behaviour.

## Layout

| Path | What |
|---|---|
| `cmd/homeostat` | the binary: flags, the ticker, the listener, a clean stop |
| `cmd/homeostat/app` | the wiring: ledger, engine, sensors and effectors, web, chat, model client, bridge verifier |
| `cmd/devbridge` | a loopback stand-in for the gateway and the bridge, for local use only |
| `model`, `ledger`, `engine` | the vocabulary, the store, and the tick |
| `sensor/*`, `effector/*` | the kinds git allows (invariant 4). Each describes itself in `Doc`. |
| `web`, `chat` | the owner's pages and every write; the chat panel |
| `seed` | the first loops, offered as proposals on first boot |
| `e2e` | the whole story over HTTP on the real wiring, with fakes |

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `-data` | `./data` | directory holding `homeostat.db` (the ledger and the observations) |
| `-listen` | `:8080` | listen address |
| `-tz` | system | time zone where "today" begins (the Deployment uses `Europe/Oslo`) |
| `-tick` | `1m` | tick period |
| `-secrets` | `/var/run/homeostat/secrets` | directory of mounted secrets, one file per name: the system's whole reach |
| `-public` | `http://homeostat.gw.mesh.internal` | this app's URL as the owner's devices reach it (notification buttons, task links) |
| `-ntfy` | `http://ntfy.ntfy.svc` | ntfy, in-cluster |
| `-parent` | `http://sap-parent.sap.svc` | the parent actor's API (the `agent` effector) |
| `-parent-public` | `http://agents.gw.mesh.internal` | the parent as the owner reaches it |
| `-tasks` | `http://tasks.tasks.svc:8080` | the tasks app, in-cluster (the `task` effector) |
| `-tasks-public` | `http://tasks.gw.mesh.internal` | the tasks app as the owner reaches it |
| `-ha` | `http://homeassistant.homeassistant.svc:8123` | Home Assistant, in-cluster (the `ha-service` effector and the `ha-since` sensor; its token goes nowhere else) |
| `-bridge` | `http://siwe-oidc.sso.svc.cluster.local/authz` | identity bridge that verifies every write's gateway token |
| `-group` | `admins` | the group the bridge must place a writer in |
| `-openrouter` | `https://openrouter.ai/api/v1` | the model API (OpenAI-compatible) |
| `-model-simple` | `deepseek/deepseek-v4.1-flash-1214` | model id for the simple role |
| `-model-complex` | `deepseek/deepseek-v4.1-flash-1214` | model id for the complex role; when it equals `-model-simple` the chat offers no hand-off |
| `-chat` | `true` | serve `/chat/…` and show the chat panel on every page |
| `-adapt` | `true` | run the adapt level hourly: tune drift rates and grant effects within caps, propose the rest (invariant 3) |
| `-lat`, `-lon` | `0`, `0` | seed: where the snow forecast is for (0,0 means it is not offered) |
| `-account` | empty | seed: the bank account the cash buffer is, as finance-read names it (empty means it is not offered) |
| `-vacuum` | empty | seed: the robot vacuum's Home Assistant entity id, `vacuum.<name>` (empty means the `floors` loop is not offered) |
| `-repo` | `marnyg/talos-config` | seed: the code domain's GitHub repository, `owner/name`, read without a token (empty means `main-deployable` and `lock-age` are not offered) |
| `-forge-repo` | `mar/talos-config` | seed: the same repository as the parent's forge (Forgejo) names it, `owner/name`: what an agent session clones and opens its PR on (empty means the code loops are not offered); also the one repository the chat may draft a `spawn-agent` card for (empty means unchecked) |

No flag makes a person without the bridge. `authz.Bridge` is the only non-test way to make a Human (invariant 2).

## Secrets

The Secret `homeostat-secrets` is mounted at `-secrets`. Each key is a file, and each is optional. A missing key leaves its loops unsensed or its grants failing; the pod stays up. The Integrity page lists which keys are mounted and which loops name them.

| Name | For |
|---|---|
| `openrouter` | the OpenRouter API key: the chat's model calls and the `tokens` and `credit` loops |
| `finance-read` | bearer for `finance-read.finance.svc` (same value as `finance-read-token` in ns `finance`): `bank-login`, `cash-buffer` |
| `health-read` | bearer for `health-read.health.svc` (same as `health-read-token`): `steps`, `sleep` |
| `parent-token` | bearer for `sap-parent.sap.svc`: the `agent` effector — agents on demand (`spawn-agent` cards) and the propose-tier grants of `main-deployable` and `lock-age`; without it those acts fail with a plain reason |
| `ha-token` | a Home Assistant long-lived access token (profile → Security): the `ha-since` sensor and the `ha-service` effector, which may call only `vacuum.start`/`return_to_base`/`pause`/`stop`, `light.turn_on`/`turn_off` and `switch.turn_on`/`turn_off` (the list is code): `floors` |

Adding a key widens what the homeostat can touch. That is a git change and is reviewed like one.

The `tokens` budget reads the OpenRouter key's daily usage (`/key`, `data.usage_daily`), and that key is shared with its other users, so the budget counts their spend as well as the homeostat's: a busy day elsewhere can breach it and stop the chat. The homeostat's own spend is what it meters into the ledger on every model call; the internal sensor's `usd` metric sums that, and a loop that should judge only the homeostat binds to it instead.

## First deploy

The manifests are in `k8s/apps/homeostat/` and are not yet in `k8s/clusters/homelab/cluster.yaml`.

1. Build and push the image with `HUB_BUILDER=mar@nixos homeostat/build.sh`. Pin the printed `image@digest` in `k8s/apps/homeostat/deployment.yaml`.
2. Seal `homeostat-secrets` (ns `homeostat`) with the keys above (`kubeseal --format yaml`) and commit it next to the Deployment.
3. Add the owner's `-lat`/`-lon`/`-account`/`-vacuum` to the Deployment's args if you want those loops offered.
4. Add `homeostat` to `cluster.yaml`, commit (signed), and push.
5. Open `http://homeostat.gw.mesh.internal`. **Decisions** shows the seed's questions. Approve **the budgets first**: every other loop's nudge costs attention.
6. Approve the loops you want. Each one starts in **shadow**: its page shows what it would have sent.
7. When a loop's shadow trace looks right, turn shadow off on its page. The page refuses while the sensor is failing or has never read a value (invariant 5). From then on its nudges reach the phone through ntfy, with Done and Later buttons.

## Run it locally

```sh
cd homeostat
go run ./cmd/devbridge &                       # loopback :8099 → :8080, every request as "dev-laptop"
go run ./cmd/homeostat -data /tmp/homeostat -secrets /tmp/homeostat-secrets \
  -listen 127.0.0.1:8080 -bridge http://127.0.0.1:8099/authz -tick 10s
```

Open **http://127.0.0.1:8099**, the devbridge, not :8080. The devbridge adds a dummy `X-Mesh-Token` to every request, as the gateway would, and answers `/authz` yes. Requests sent straight to :8080 carry no token, so they can read but cannot write.

Put an `openrouter` file in `/tmp/homeostat-secrets` if you want the chat and the tokens budget to work. Loops that read in-cluster services fail their sensors locally, and they show that on their pages.

`nix build .#homeostat-bin` builds both binaries and runs the tests.

## Checks

```sh
cd homeostat && test -z "$(gofmt -l .)" && go vet ./... && go test -count=1 ./...
nix build .#homeostat-bin
```
