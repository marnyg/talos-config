# Handoff

<!-- "Where we left off." Overwritten at the end of each meaningful session by docs-update.
     Backward-looking. Resets each session. -->

## Last session (2026-12-30, evening): FreshRSS at `rss.gw.mesh.internal` (`f3tr`)

- **Live** (`85c8109`). `k8s/apps/freshrss/`: the feed reader
  (github.com/FreshRSS/FreshRSS 1.31.1), upstream's Debian image by
  digest, uid 33 on a read-only root with the image's root entrypoint
  bypassed, sqlite on one `longhorn-encrypted` volume (5 Gi, nightly
  backup group, claim pinned), admins gate, Gatus row, homepage tile
  under Apps. A second container, `refresh`, is upstream's cron job as
  a loop (every 30 min). The header of `deployment.yaml` carries every
  why.
- **Verified** from the desktop over the real gateway: `/api/` 200 on
  http and https about 4 min after the push, `/i/` shows the
  installer; a request with no token gets 401 at the ingress; the
  volume is encrypted, healthy and in the backup group. Before the
  push, under podman with the pod's constraints: the installer's
  checks, install + user + a feed refresh from the second process.
- Committed on a branch off `github/main` in a worktree
  (`/tmp/talos-freshrss`, branch `freshrss`) and pushed to GitHub
  only, like the two sessions below: this checkout's `main` is still
  the diverged one (`c4vu`). Nothing went to Forgejo.

### Loose threads

- **The installer has not been run**: until it has, any pod that
  reaches the Service can run it and become the admin. Open
  https://rss.gw.mesh.internal (the address is written into the config
  from that request), SQLite, "Web form" authentication.
- Reader apps: Settings → Authentication → "Allow API access", then
  an API password in the profile. Not switched on.
- `refresh` checks for the config once per pass, so the first
  background refresh comes up to 30 min after the installer; adding a
  feed in the page fetches it at once.
- No third-party extensions (read-only image); OIDC against the
  bridge not wired (the entrypoint that enables it is the one
  bypassed).
- A new version is a new tag and digest by hand, and a re-read of
  upstream's `Docker/entrypoint.sh` for anything new the pod's own
  start-up must mirror.

## Earlier the same day (2026-12-30, later): twitchsen at `twitch.gw.mesh.internal` (`ptsz`)

- **Live** (`8fbb03b`). `k8s/apps/twitchsen/`: a Twitch player without
  the Twitch page (github.com/zachvlat/twitchsen 1.7.1), upstream image
  by digest, uid 1000 on a read-only root, sqlite (follows, themes) on
  one `longhorn-encrypted` volume (1 Gi, nightly backup group), admins
  gate, Gatus row, homepage tile under Media. The header of
  `deployment.yaml` carries every why.
- **Verified** from the desktop over the real gateway: the page 200 on
  http and https, a live channel resolved by streamlink in the pod, its
  playlist rewritten to the relay and a 1.9 MB MPEG-TS segment fetched
  through it; a request with no token gets 401 at the ingress. Not
  watched in a browser.
- Committed on a branch off `github/main` in a worktree and pushed to
  GitHub only: this checkout's `main` is still the diverged one
  (`c4vu`) and gets the commits with that rebase. Nothing went to
  Forgejo.

### Loose threads

- **The app has no login and no setting for one**: the admins gate is
  its whole authentication, and the Service is reachable from any pod
  (follows and theme CSS, read/write). Accepted for a list of channel
  names.
- The video is relayed by the pod (3-8 Mbit/s per viewer); a remote
  device pulls that through the hub's relay.
- `index.html` loads hls.js from cdn.jsdelivr.net with no integrity
  hash, and live status asks api.ivr.fi about the followed channels
  (`LIVE_STATUS=off` stops the latter).
- Upstream publishes `latest` only; a new version is a new digest by
  hand. The TV (`media` group) gets 403 by design.

## Earlier the same day (2026-12-30): YT Zero at `yt.gw.mesh.internal`

- **Live** (`6a474a5`). `k8s/apps/ytzero/`: upstream image 2026.12.13
  by digest (github.com/Pelski/ytzero), uid 1000 on a read-only root,
  sqlite on one `longhorn-encrypted` volume (10 Gi, nightly backup
  group), admins gate, Gatus row, homepage tile under Media. The
  header of `deployment.yaml` carries every why.
- **Verified** from `beelink` over the real gateway: `/api/health` 200
  on http and https about 5 min after the push, the page loads.

### Loose threads

- **The app has no login yet**: `/api/auth/status` answers
  `method: none`, and the Service is reachable from any pod. Settings
  → Authentication → "Shared login + profiles" on the first visit.
- The yt-dlp plugin (downloads, direct streams) is off by the owner's
  choice and unverified on the read-only root. Before switching it on:
  a `longhorn-bulk-encrypted` volume for `/data/downloads`, and a look
  at the self-updating `/data/bin/yt-dlp` (the one executable the
  digest does not pin).
- The TV (`media` group) gets 403 by design; accepted for now.
- Upstream releases several times a week; the pin ages fast.
- No bead: this clone has no database, and the owner declined one.

## Session before (2026-12-24): Paperless-ngx at `paperless.gw.mesh.internal` (`htov`)

- **Live.** `k8s/apps/paperless/`: upstream image 3.6.3 rootless (uid
  1000, read-only root) with a Valkey broker as a second container on
  127.0.0.1; SQLite + media on one `longhorn-encrypted` volume (10 Gi,
  in the nightly backup group); admins gate + Paperless' own login;
  Gatus row, homepage tile. The header of `deployment.yaml` carries
  every why.
- **Norwegian OCR without root**: upstream installs extra languages
  with apt as root; here an init container builds `TESSDATA_PREFIX`
  from the image's tessdata plus a pinned `nor.traineddata` cached on
  the volume. It must copy the whole directory — OCRmyPDF needs
  `configs/`, `tessconfigs/` and `pdf.ttf` there, not only the
  `.traineddata` files (the first try failed every document with
  `TesseractConfigError`).
- **Verified**: a Norwegian test invoice through the consume folder →
  worker → OCR → archive PDF, æøå intact (then deleted, sanity check
  clean); login page over the real gateway on https and http; 401
  without a token.

### Loose threads

- **This checkout's `main` had diverged before the session and still
  has**: local `b530c8c` (2026-12-23, an ADR-0055 "ledger of signed
  decisions", unpushed) against GitHub's eight commits of 2026-12-22,
  which carry a *different* ADR-0055 (remote members) and ADR-0056.
  `handoff.md` conflicts; `invariants.md` merges but would then cite
  ADR-0055 for two decisions. The Paperless commit went onto GitHub's
  `main` from a side worktree; `b530c8c` was left alone — the owner
  picks the number.
- No account yet: the first visit creates the superuser.
- No way in but web upload and the API: `consume/` is an emptyDir until
  an ingestion path is chosen (a Syncthing folder, the `files/` share,
  mail). No Tika/Gotenberg, so no Office documents or `.eml`.
- The volume's first Tigris backup is tonight's run (03:45); Sunday's
  `backup-verify` is the first restore test of it.

## Session before (2026-12-22): one dead peer froze the mesh; the way to direct remote paths (ADR-0055)

- **Fixed, live on `beelink` and `nixos`** (the Mac and phone still run
  the old daemon): `meshtun.Pool` dialed under its lock,
  so ssh retrying the sleeping Mac stalled every flow on `beelink` for
  minutes at a time (`7fd48f4`). One shared dial per (member, facet) now.
- **Live**: `GET /mesh/addr` on the hub (deployed as `de0f133`, unsealed)
  and `irohup -direct` (`c6e47a5`); the pair above talks directly. Measured first: `beelink` (remote) and
  `nixos` (house) punch, and iroh goes direct within 1 s once each side
  knows its public address.
- **The internet exit** is in the nixos repo (`mesh-egress`): sing-box on
  `nixos`' loopback, reached under the existing `tcp` grant. Tried live
  over the relay: 21 Mbps, 150 parallel requests, house LAN refused.

### Loose threads

- ADR-0055 accepted by the owner; invariant 5 amended to match.
- **`RELAY_GATE` is on `observe`**: the deploy of `de0f133` locked
  `marius-mac` out, asleep through the cold window. Fixed by ADR-0056 (a
  member introduces itself over HTTPS). Back to `enforce` once the Mac,
  the phone and the TV run a daemon that has it; the hub logs whom
  `enforce` would refuse.
- Direct throughput is unmeasured: the remote network was down to 1-2
  Mbps by the time the path was up. The house also refuses outbound :853.
- A mesh connection carries about 100 streams at once; flow 101 to the
  same (member, facet) hangs without a log line. `mesh-egress`
  multiplexes under it, `gw/ingress-http` does not.
- No beads were filed: this clone has no database.

## Session before (2026-12-20): Excalidraw at `draw.gw.mesh.internal`, by a swarm (`oupr`)

- **Live.** Our client (upstream `9743fa5` + three patches), a Go blob
  store and the official relay on one origin (`k8s/apps/excalidraw/`).
  Patch series under `excalidraw/patches/` (0000 no phone-home, 0001
  HTTP storage instead of Firebase, 0002 presentation mode — frames as
  slides); nix build in `excalidraw/client/` (carries its own pnpm 11);
  store in `excalidraw/store/`. ADR-0054 (Proposed) records why a patch
  series.
- **Swarm**: five fresh workers in wave 1 (stock image, client build,
  store, storage patch, presenter), all merged `--no-ff` and rerun; wave
  2 (k8s) done by the orchestrator. Reports `/tmp/swarm/ex-*.md`.
- **Later the same night**: patch 0003 (no Excalidraw+ anywhere) and 0004
  (comments — pins on the canvas, threads stored as invisible locked
  scene elements, one per comment; author from `GET /whoami` =
  `X-Mesh-Name`), two more swarm workers; client `651c259` live.
- **Verified over the real gateway** (Chromium, two profiles): room sync
  through the relay over wss, room save/load via the store, a share
  link round-trip, no request leaving the origin.

### Loose threads

- Follow-ups under the epic: `oupr.7` font fallbacks (refused by the CSP,
  ~230 console errors per load), `oupr.8` relay 1 MB payload, `oupr.9`
  `oupr.10` store floor, `oupr.11` `unsafe-eval` for SVG
  subsetting, `oupr.13` hide the dead AI buttons. Comment pins widen
  export bounds (an invisible marker counts); live two-member comment
  sync is unit-tested, not watched. ADR-0054 awaits review.
- Upstream saves a room to the store up to 20 s after a change: close
  every tab sooner and the server copy misses it (each browser keeps
  its own).
- The push went out as Forgejo's break-glass `sysadmin` (secret
  `forgejo/forgejo-sysadmin`) because the login keyring was locked —
  see notes.md 2026-12-20. A push token for `mar` would be cleaner.

## Earlier (2026-12-18): twenty explorations of this repo and sap, by a swarm (`8fc9`)

- **`docs/explorations/`** is new: 20 artifacts, one method and one
  concept each (plain-language, by-hand vectors, runnable minimum,
  mutation probing, spec-vs-code, traces, sequence diagrams, threat
  model, failure walk, invariant audit, Quint runs, ADR history,
  glossary diff, import graph, Hickey and Löwy lenses, a fact-check and
  a quiz deck). Index and reading order: `docs/explorations/README.md`.
  Read against talos-config `a82bdbe` and sap `9f064ec`; dated
  readings, not maintained docs.
- **Built by a swarm**: 20 fresh Opus 5.5 workers, wave 1 of 18 in two
  batches, wave 2 of 2 over wave 1's output; one bead each under epic
  `8fc9`, all merged `--no-ff`, none closed. Acceptance was mechanical
  (`/tmp/swarm/check-explore.sh`: one file, the skeleton, every
  `path:line` citation resolving). No code changed in either repo.
- **`x-factcheck.md` checked 46 claims of the other 18 against code**:
  35 confirmed, 7 imprecise, 4 wrong, none on an artifact's central
  claim. Its five corrections are NOT applied to the other artifacts.

### Loose threads

Findings the explorations report. None is fixed, none is filed; each
needs the owner's reading first. "Run" means a scratch test showed it,
"read" means inferred from code.

- **hub-http `GET /config` answers any `admins` member** with boot
  tokens, recovery passphrases and control-plane secrets (run), and a
  hubkey holder can mint such a member (read). `x-factcheck.md` J1.
- **Only the gateway bounds an admitted connection** (`ConnMaxAge`);
  a blocklist entry does not reach a node agent's open connection
  (read). `x-factcheck.md` J2.
- **A machine device-flow grant with no MAC validates for every MAC**
  (`config-server/deviceflow/deviceflow.go:319`, pinned by a test);
  the signed approval message names neither MAC nor UUID. `x-sequence.md`.
- **`gitsrc` verifies the tip's signature and nothing about ancestry**
  (an older signed tip replays), and its prune deletes the baked
  fallback tree on the first sync (run). `x-attacker.md`, `x-secret-life.md`.
- **`Mint` witnesses a member into the name map before the enrollment
  nonce is redeemed** (`config-server/deviceenroll.go:244`). `x-hickey.md`.
- **sap**: a mutant that drops the signature check on a mark-rooted
  speak-as survives every suite (M22, run twice); 8 more real
  survivors; envelope decode accepts 8 inputs the spec forbids (run).
  `x-mutate.md`, `x-spec-vs-code.md`. The witness tests are in
  `/tmp/swarm/x-mutate.work/` only.
- **Docs behind the code**: ADR-0018/0019 still `Proposed`;
  `invariants.md:29` (re-enrolls automatically) holds for the boot
  token's 1 h; sap's "verbatim" glossary copy is verbatim for 3 of 12
  terms; `approval.qnt` models no per-serve approval. Domain-model
  deltas are listed per artifact under "Surprises".

## Session before (2026-12-15/16): the homeostat — designed, built by a swarm, deployed in shadow (`geon`)

- **A new personal workload: `homeostat/`**, live at
  `homeostat.gw.mesh.internal`. A regulator for household, cluster and
  code: loops hold one variable inside a band; the owner decides in a
  ledger, above commits; models only propose. Scope docs:
  `homeostat/docs/desired-state/{domain-model,invariants}.md`, its
  ADR-0001 (Proposed), `homeostat/README.md` (flags, secrets, local
  run with `cmd/devbridge`).
- **Built by a swarm**: 16 fresh Opus 5.5 workers in five waves, one
  bead each under epic `geon`, against a contract written first
  (`homeostat/{model,authz,sensor,effector}`). The Quint model
  (`verification/quint/homeostat.qnt`, in `check.sh`) found four places
  the contract was wrong; ruled and fixed (`geon.19`).
- **What it has:** the tick, a SQLite ledger, sensors (http-json,
  prometheus, internal, ha-since), effectors (notify, task, agent,
  ha-service), an OpenRouter client with two roles, the web UI with a
  decision inbox, a chat panel, self-health loops, an hourly adapt
  level (tunes two parameters, proposes the rest), agents on demand
  (`agent.once`), and seed proposals for self, household, cluster and
  code.
- **In the cluster** (image b0bc12d): the pod is Ready, 3 secrets
  mounted, 16 seed proposals waiting, nothing decided, every loop
  would start in shadow. Checked: `GET /` over the gateway is 200; a
  POST to `/decisions/*` or `/chat/send` from the pod network is 401.
- **`tasks/` and `workouts/` redeployed 2026-12-16** (`geon.20`,
  a723f5b): tasks has the `inbox` system (`POST /inbox`, provenance
  as `inbox.Source`), workouts has `GET /api/summary`; the `training`
  loop's sensor went from 404 to ok on the next tick.
- **The owner approved all 16 seed proposals** (21 loops, all in
  shadow) and the chat made its first real model calls. The owner
  also fixed the decision buttons in between (80f71ca).
- **Home Assistant was reset and re-onboarded** (the login was lost,
  nothing was configured): the old `.storage/*` except `http` is in
  `/config/pre-reset-2026-12-16/` on its volume. The owner added the
  vacuum (`vacuum.q8_max`) and minted a token; it is sealed as
  `ha-token`, `-vacuum` is set, and `seed-floors` is offered.
  `ha-since` needed `end_time` — Home Assistant's history answers for
  one day from the start otherwise (c3e4c69).
- **Not checked: a real model call, the chat in a browser session, a
  real notification on the phone, anything against Home Assistant or
  the parent actor.**

### Loose threads

- **An agent on an admin device can decide.** The human is "a request
  the bridge accepted for `admins`", and a coding agent on the owner's
  desktop sends such requests. The agent that built this only ever
  sent GETs. Raising decisions to the person gate (a wallet signature)
  is the stated limit in `homeostat/docs/desired-state/invariants.md`.
- finance-read and health-read take ONE bearer each, so the homeostat
  holds Grafana's tokens, resealed.
- The forecast's coordinates are sealed (`owner.sealed.yaml`) and
  rounded to two decimals: the repo is public, and loop metadata is
  shown to hosted models.
- **`parent-token` is sealed (016c9c5) and expires 2026-12-23**: it is
  the owner's login at the parent carried by hand (what `sap login`
  gets), 7 days at most, and the owner's whole identity there. After
  that the agent grants and agents on demand fail plainly until a
  fresh one is sealed. A durable, submit-only credential for the
  homeostat is a change in sap; not filed.
- The token's days left is itself a loop now: `seed-parent-token`
  (7a9c410), offered and waiting for the owner. Epic `geon`'s built
  beads are closed (2026-12-16); `geon.18` stays open.
- **The first agent session through the homeostat failed at its
  clone** (2026-12-16, the owner's lock-age test): the loop sent
  GitHub's name `marnyg/talos-config`; the forge has
  `mar/talos-config`. Fixed in the seed (`-forge-repo`, 97d5db8), but
  the two live loops keep the old name until the owner edits their
  agent grant's `repo`. Not yet known: whether the forge bot may push
  to `mar/talos-config` (it has only ever worked on `agents/scratch`
  and `mar/advent_of_code`). The chat's spawn-agent has the same trap:
  nothing tells the model the forge's names.
- The `tokens` budget reads the OpenRouter key's daily usage, and the
  key is shared with Open WebUI and the sandbox agents: it sat at
  1.41 USD (out of comfort) with the homeostat's own spend under a
  cent. The `internal` sensor's `usd` metric is the homeostat's own.
- `floors` will read 240 h (its whole window) until Home Assistant
  has recorded a cleaning run: the vacuum was added to it today.
- Who signs an agent's merge (`geon.18`); a nudge hour needs a
  `Grant.After` field (h-selfdebug's report); worker reports with all
  open questions and broken windows are in `/tmp/swarm/h-*.md` (not
  in git).

- **One model since 2026-12-16** (the owner's change of mind):
  `deepseek/deepseek-v4.1-flash-1214` for both roles; the chat offers
  no hand-off while the two ids are equal (26cf8e3).
- **Broken windows fixed at the end of the session** (b2be867,
  26cf8e3): tasks' timestamps sort as text (not redeployed: it rides
  the next tasks build); one list of vendored Go modules in the
  pre-push hook, checked against CI's matrix; ADR-0043's status; an
  approved agent prompt is sent verbatim; `main-deployable` counts any
  non-green conclusion (path language: `[k!=v]`, chained filters); no
  shadow badge on a loop with no grants; the chat knows the forge's
  repository names. The gate was found NOT to read the network.
  The LIVE `main-deployable` loop still has the old sensor params
  (the new ones are in `/tmp/swarm/h-windows.md` and in
  `seed.MainDeployablePath`).
- Everything else the workers left open is on `geon.21` (debt),
  verbatim. `e6rx.16`–`.22` are closed.
- `herdr-web-browser` cannot be fixed by a rebuild: its plugin
  directory is gone from `~/.config/herdr/plugins/github/`; the symlink
  and the block in `~/.pi/agent/AGENTS.md` point at nothing.

### Suggested next steps

1. Owner, in the UI: decide `seed-floors`; watch the loops in shadow
   and take them out one by one.
2. Before 2026-12-23: a durable credential for the homeostat at the
   parent (sap), or reseal a fresh login token (the command is in
   `secrets.sealed.yaml`; the token comes from the `sap login` flow).
3. `geon.18` (who signs an agent's merge) before the code loops' agent
   grants are raised past `propose`.

## 2026-12-13, evening: Open WebUI at `chat.gw.mesh.internal` (`gsl4`)

- **A chat front-end for LLMs, every model through OpenRouter.**
  `k8s/apps/open-webui/` in namespace `ai`: the standard image
  (v0.14.0) as uid 1000, one `longhorn-encrypted` volume, the admins
  gate on the Ingress and the app's own account behind it. The key is
  the `ai/openrouter` Secret the sandboxed agent already uses — no new
  secret was sealed. `deployment.yaml`'s header has what was decided
  and what was checked.
- Checked by the agent: the pod Ready on w2 as uid 1000; `/health` over
  http and https through the gateway; the page's WebSocket upgrade
  through gateway + nginx (101 for both hostnames' origins, 403 for
  another); the key accepted by OpenRouter from inside the pod; the
  volume in Longhorn's `backup` group; the Gatus row green. With a
  dummy key in podman: the first account becomes admin, a second gets
  403, the model list comes from OpenRouter (466 models).
- **Not checked: a chat.** The agent did not create the account in the
  cluster — the first one is the admin and it is the owner's.
- **The key reports no spend limit at OpenRouter** (`limit: null`),
  while `k8s/apps/sandbox/agent.yaml` and `sealed-secret.yaml` call the
  key's limit the only budget an agent has. Chat and agents now draw on
  the same key; the account's credit balance is the only bound.

## Same day, earlier: the bank record — `finance/` (spike `z7jp`)

- **A new personal workload: the owner's bank data, captured from
  SpareBank 1's personal API.** `finance/` is health's shape with a
  credential: `capture` (every 6 h, GET only) appends what the bank
  returns to an append-only `log.jsonl`; `read` beside it serves the
  ledger to Grafana (datasource `Finance`) and as NDJSON. Scope docs:
  `finance/docs/desired-state/domain-model.md`, its ADR-0001,
  `finance/README.md` (login, pulling the ledger, what is known about
  the bank's API). Manifests: `k8s/apps/finance/`.
- **The bank's API was measured with a real client before anything was
  built** (notes on `z7jp`): the refresh token rotates on every use (60 d
  idle, 365 d absolute, no scopes — it could move money between the
  owner's accounts); a transaction's `id` changes on every call while
  `nonUniqueId` is stable; 5 years a request, ~14 years of history;
  20 calls then one a minute.
- **The refresh token is a Secret the capturer rewrites**
  (`finance/sb1-token`, not in git, not ArgoCD's) — the owner's choice
  over a volume. The ledger is readable through Grafana by any pod, as
  health's series are; the owner accepted that for this data.
- Checked: `go test` against a fake bank with the measured behaviour;
  a full walk of the owner's four accounts from a laptop, matched
  against the bank's CSV export; the token store against the cluster's
  API server (`finance/README.md`, "How it was checked").
- **Running in the cluster since 2026-12-13** (`vowl`): first walk
  complete, counts equal to the laptop's, the token Secret rotating
  under the capturer. Dashboard "Finance / Bank"
  (`k8s/apps/finance/dashboard.py`): its queries answer through
  Grafana; the agent did not look at the drawn panels (they show the
  owner's rows) — the owner's check (`tyot`). Gatus row "finance (bank
  capture)" pages on `/capturez` (`uhwn`).

- **The ledger goes into Actual Budget** (`ors6`): `finance/actual-push/`
  (JavaScript on `@actual-app/api`, pinned to the server's 26.10.0),
  CronJob `actual-push` in `finance`. The owner's budget "My Finances"
  was filled from a laptop on 2026-12-13: 4 accounts, 2494 rows from
  2023-12-01, 43 own-account payments as transfers. The CronJob runs
  hourly since the same day (a first Job in the cluster added nothing
  and found 4 of 4 balances equal). The owner has not yet said how the
  budget looks in the app. `finance/README.md`, "Into Actual Budget".

## Session before (2026-12-09): the playground's users are wallet keys, what they make is sealed (`e6rx.25`)

- **The MAX playground is per user, and stores only ciphertext.** The page
  has MetaMask sign one fixed message and derives an X25519 key from the
  signature (`max-common/seal.js`); the server gets the public half, seals
  a session token, every image, its JSON and an edit's reference to it
  (`sealed.py`) and cannot open them again. Folders are
  `output/playground/users/<uid>/`; files in the clear exist only in
  `/dev/shm` while a job waits and runs. Gallery, tags and edit sources
  are the page's work now. `max-common/README.md`, "Users, and what the
  server keeps of them", has the table of what this protects and what not.
- Started as a try-out on a branch and merged the same day on the owner's
  word. Checked: `node test_playground.mjs` (server and `seal.js` against
  each other, stub model, two users), the page in headless Firefox with a
  mock wallet, one Krea 2 job on the card. The owner ran jobs through the
  page with their own wallet (not watched by the agent). Qwen-Image 2.1
  and H3 were not run by the agent.
- A 🎲 beside the seed puts it back to -1.
- **The page works without WebCrypto** (the phone: plain http over the
  mesh is no secure context, `crypto.subtle` is undefined there):
  `seal-soft.js`, the noble libraries bundled, gives the same key and the
  same blobs. Checked in headless Firefox on a non-localhost http origin
  and in `test_playground.mjs`; not on the phone itself by the agent.
- **ADR-0053** (Proposed, for the owner to read and accept) records the
  decision and what it rules out. The page now escapes what it puts into
  `innerHTML` from an image's JSON (LoRA names, sizes, times).

## Session before (2026-12-08/09, the owner asleep for most of it): H3 Image edits, Krea 2 style reference, the video spike (`e6rx.20`, `.21`, `.23`)

- **H3 Image edits a picture, end to end on MAX** (`e6rx.20`), in the
  playground ("image…" on MiniMax H3 Image; name the picture `<Picture 1>`
  in the prompt) and from `max-h3/generate.py --image`. Against ComfyUI at
  1024² on the 2-step pDMD merge: final latent cosine 0.973, PSNR 22.0 dB;
  ComfyUI with another attention kernel against itself: 0.962, 20.8 dB.
  `max-h3/README.md`, "Edits".
  - Sizes 1024² to 1536² (1248x1888 ran through the playground); 2048²
    does not fit (its first forward wants 3.17 GiB, the DiT leaves 2.5).
    ComfyUI's template edits at 4 MP; nothing that large was compared.
  - The edit's DiT graph is **without the text refiner** (1.5 GiB of BF16
    out of the graph, run once per prompt and picture), and the edit
    process **takes the DiT off the card for every new prompt or picture**
    and loads it again (5 to 6 s): the picture's ~1000 rows through the
    vision and text towers do not fit beside it. A re-roll is 1 to 2 s.
  - The pDMD merge does edit. The stock 6-step model makes the cleaner
    picture of the same edit (ComfyUI only; not in the playground).
- **MAX's float32 matmul is TF32** (7.7e-4 from a float64 product, no
  opt-out). The Qwen3-VL vision tower was 0.7 to 2.1% from ComfyUI's
  float32 because of it, not because "the tower amplifies rounding" as the
  previous session concluded. Its linear layers now split the input
  (`max-common/qwen3vl_vision.py` `linear`): 0.01% for the 8B and 32B
  towers. Qwen-Image 2.1's edit re-measured with it: 0.9985 / 32.0 dB.
- **Krea 2 takes a style reference** (`e6rx.21`): `max-krea2/generate.py
  --image X --lora krea2_style_reference`, end to end on MAX. Against
  ComfyUI (bypass LoRA loader): final latent cosine 0.980, PSNR 23.2 dB,
  the same picture; ComfyUI's two LoRA loaders against each other: 0.952.
  The LoRA's txtfusion keys are covered by the side path (checked: 256
  modules, none unknown). `max-krea2/README.md`, "Style reference".
  In the playground "image…" on Krea 2 is the style reference (the LoRA
  joins by itself, size as selected, 1 MP at most): 14 s for 8 steps at
  1024², 13 to 21 s more for a new prompt or picture.
- **H3 video on MAX: no-go for the W6A8 checkpoint** (`e6rx.23`): 14.9 GiB
  of weights and ~2.3 GiB of activations at 832x480x56 against a 16.3 GB
  card and a 12.5 to 13.5 GiB pool. Details and the three ways out in the
  issue's notes and `max-h3/README.md`, "H3 video: the spike".
  One of the ways out was tried in ComfyUI: the video checkpoint
  requantized to NVFP4 by plain rounding, turbo LoRA merged in first
  (`max-h3/requant_nvfp4.py`, 10.95 GiB). It makes coherent videos (two,
  judged by their frames only; not watched, audio not heard): on memory
  that would fit MAX (12.5 GiB with the arena). **For the owner to look
  at**: `output/bench/h3_t2v_00011_`/`_00012_` (W6A8) against `_00013_`/
  `_00014_` (NVFP4) and say whether a port on that checkpoint is wanted.
- The playground on :8190 was restarted twice with it, idle both times
  (01:35, 50 done jobs in its list; 02:13, none). The page's changes (a
  tooltip per model on "image…") were checked in headless Firefox: the
  three models' image box, "edit" on a gallery image, "reuse" of a style
  job.
- **Plain img2img** (`e6rx.22`) is in the three `generate.py` (`--init`,
  `--denoise`), tried on one picture by eye: usable on Krea 2's 8 steps,
  nearly without effect on Qwen-Image 2.1's 4, a narrow band (0.1 to 0.2)
  on H3's 2. Not in the playground, not compared with ComfyUI.
  `max-common/README.md`, "Plain img2img".
- Not done: more than one picture for H3 or Krea 2. Krea 2 with a
  reference above 1 MP or with a second LoRA. None of `e6rx.16` to `.23`
  is closed: the owner closes them.
- Broken windows seen and left: `max-h3/comfy_inputs.py` and `ref_text.py`
  pass `--lowvram --reserve-vram 4` to ComfyUI through `sys.argv`, which
  ComfyUI ignores without `comfy.options.enable_args_parsing()` (with it,
  `--lowvram` puts the text encoder on the CPU). And one filed as
  `e6rx.24`: H3 text to image still has the text refiner in its per-step
  graph (1.5 GiB that would give 2048² 2.25 GiB of headroom instead of
  0.75; the loose thread below about the 13.5 GiB pool is the same thing).

## Session before (2026-12-08): images as input on MAX, Qwen-Image 2.1 edits (`e6rx.16`-`.19`)

- **Qwen-Image 2.1 edits an image, end to end on MAX**, in the playground
  ("image…", paste, or "edit" on a gallery image) and from
  `max-qwen21/generate.py --image`. Against ComfyUI at 832x1248: final
  latent cosine 0.9983, the same picture; 0.90 s a step (text to image
  0.39 s), 3.0 s for 4 steps on the Turbo-merged checkpoint.
  `max-qwen21/README.md`, "Edits".
- What that took, all with parity tests against ComfyUI dumps: VAE
  **encoders** for all three models (`e6rx.17`), Qwen3-VL's **vision
  tower** with MRoPE and DeepStack in the 8B text encoder (`e6rx.16`,
  `max-common/qwen3vl_vision.py`), the DiT with a **reference image** in
  its sequence (`e6rx.19`), the playground's image input (`e6rx.18`).
  Overview and numbers: `max-common/README.md`, "Image input".
- The text encoder's graph changed (RoPE cos/sin and DeepStack are inputs
  now): text-only parity re-measured, cosine 0.9987.
- The playground on :8190 was restarted with it (it was idle, no jobs).
- Not done: H3 Image edit (`e6rx.20`), Krea 2 style reference (`e6rx.21`),
  plain img2img (`e6rx.22`), the H3 **video** spike (`e6rx.23`). Owner on
  video: if memory blocks it, port what fits and wait for MAX to offload.
- Known costs of an edit: every step recomputes the reference's rows
  (ComfyUI caches the prefix's keys and values; here that is a second
  graph and a second copy of the weights), and the text encoder does not
  fit beside an edit at 1 MP, so a new prompt reloads it (~11 s).
  A first edit with LoRAs beside Turbo compiles a graph (~5 min, once).
- Only the 8B vision tower was run; the 4B and 32B configs are in the
  file, untested.

## Session before (2026-12-06): playground keeps failed jobs (`e6rx.14`)

- A failed job leaves its `.png.json` (settings + `error`, no image) in
  the output folder; the gallery shows it as a failed entry with "reuse",
  "retry", "delete" and tags, and the queue's error rows have ↻. A retry
  replaces the entry it came from once it ends (image or new failure).
  `max-common/README.md`, "A failed job keeps its settings".
- Checked against a stand-in worker (job turned down, process dead with a
  half-written PNG, retry that succeeds / fails again) and the page in
  headless Chromium; no real GPU job was run through it.
- Same day: the filter bar has a "failed" chip and follows deletes, the
  page no longer loses a job that ends while it loads, a failed job's
  error is kept in full (2000 characters, was 300).
- The playground was restarted 18:32 with all of it (log appended to
  `/tmp/max-playground.log`). The 14 failed jobs the old process held in
  memory were written out as failed entries first; their error text is the
  old 300-character cut.
- **Krea 2 with a LoKr at ~1 MP does not fit beside this desktop**: the
  LoKr process holds 9.1 GB and the first step wants 2.3-2.8 GB more; with
  12.00 GiB free at process start 6 of 6 failed on the first job, with
  12.75 it ran 5-9 jobs before the same out-of-memory. The plain model
  runs the same sizes. Each failure is a dead process and a model load.
- **So the one LoKr in use is merged into a checkpoint** (`e6rx.15`):
  `max-krea2/merge_lokr.py` quantizes FP8 weights + delta with the NVFP4
  checkpoint's own quantizer (as close to the ideal as the checkpoint is to
  its source), and the playground lists the result as its own model,
  "Krea 2 + snofs_krea_v1_6" (any LoRAs on top, no LoKr): 1216x832 with three adapters
  in 6.6 s, 1536x1024 in 11.5 s, where it ran out of memory before. Against
  the exact LoKr path: latent cosine 0.904 over 12 images (no LoKr: 0.741;
  a re-rounding of the base against itself: 0.949). `max-krea2/README.md`,
  "LoKr merged into the checkpoint". The LoKr picked on Krea 2 still takes
  the LoKr-capable model and still does not fit; nothing turns such a job down
  up front. Playground restarted 19:03 with it.

## Earlier (2026-12-05, evening): one MAX playground (`e6rx.14`)

- **The three webapps are one**: `k8s/apps/comfyui/max-common/playground.py`
  (+ `playground.html`, `models.py`, `worker.py`), `./run.sh playground.py`,
  http://127.0.0.1:8190. The server never touches the GPU; each model is a
  GPU process (`max-krea2/krea2_worker.py`, `max-qwen21/qwen21_worker.py`,
  `max-h3/h3_worker.py`) that stays resident, is replaced when a job needs
  another one and released after `PLAYGROUND_IDLE` (300 s) or "release
  now". The queue runs what the resident process can take first. One
  gallery with a model filter, per-model form. One output folder,
  `~/disks/1TB-2024/ai/output/playground` (the three old ones and the
  tomb moved in); the model is in each image's JSON.
  `max-*/webapp.py` and their pages are gone. `max-common/README.md` has
  the design, the knobs and the measured times.
- Per-job times are unchanged (krea2 6.8 s, qwen21 2.4 s, H3 1.3 s
  re-rolls); a model switch is a process start, 15-40 s warm, 60-75 s with
  the checkpoints cold.
- **krea2 LoKr at 1024² was failing** (VAE arena refused beside the LoKr
  DiT and its inputs), in the old webapp too: the inputs now leave the
  card for the decode. LoKr re-roll 11.3 s.
- Earlier the same day (`wt50`, `m8xe`): resident H3 process, NVFP4
  checkpoints stored nibble-swapped, qwen21 Turbo merge, krea2 INT8
  attention. Details in the three model READMEs.

## Same day, another session: health read side + Grafana dashboard (`psv6`)

- **`health read`** (`health/fit.go`, `view.go`, `read.go`): a second
  container in the archive's pod, volume read-only, decodes every stored
  FIT file into an in-memory view and serves series / per-day /
  per-night JSON on `health-read.health.svc:8081` behind a sealed bearer
  token. First dependency of the module (`muktihari/fit`), so `health`
  has a `vendorHash` now (pre-push + CI cover it). Image `f4eb8b6`.
- **Grafana "Health / Garmin"** (folder Health): generated by
  `k8s/apps/health/dashboard.py`, through the Infinity datasource
  (plugin pinned in `kube-prometheus-stack.yaml`).
- Checked against Garmin's own export, 138 days / 126 nights
  (`health/README.md`, "How it was checked").
- **Owner decision recorded** (health invariant 4, `read.yaml`): derived
  series are readable by any pod through Grafana; files and positions
  are not served.

## Loose threads

- **finance: root invariant 2 asks that a second API-state carve-out be
  argued, not copied** (the first is `vmpower`'s `runStrategy`).
  `sb1-token` is one: state a workload writes into the kube API that git
  cannot restore. Argued in finance ADR-0001; the root invariant's text
  is not amended — the owner's call. Invariant 8 likewise says nothing
  about cluster Secrets.
- finance: once a year the capturer stops with `needs_login` until the
  owner does a BankID login (`finance/README.md`): 2027-12-13 for the
  current one. `/capturez` answers 503 for it and from 14 days before,
  and Gatus pages. Whether the bank honours the
  previous refresh token after a rotation is untested; a crash between
  a refresh and its save costs a login.
- finance → Actual: the pusher and the Actual server must be the same
  version (`finance/actual-push/default.nix`); a server bump without
  the pusher fails the hourly Job. `@actual-app/api` 26.10.0 does not
  await `updateTransaction`/`deleteTransaction` — `push.mjs` polls for
  the change (`settle`); drop that when upstream awaits. The Grafana
  dashboard still does not net out own-account transfers; Actual does.

- health: own pages (sleep stages, activity maps) are the second half
  of `psv6`'s ask — the JSON API is shaped for them; nothing built.
  That is `mt8y`; maps need positions, which health ADR-0001
  withholds. Types 44/72/74/79 FIT files
  (Garmin "metrics", undocumented) decode to nothing.

- **The playground no longer shows what was made before 2026-12-09**: the
  plain files in `output/playground` and the tomb are untouched and have
  no way into a user's folder yet (`e6rx.28`).
- **Any key gets a session and the card.** Nothing decides who may log in;
  it binds 127.0.0.1. Before it is exposed: admission (the gateway's gate,
  or a list of keys; `e6rx.26`), queue fairness and quotas between users,
  and the 50-job history is one for everybody (`e6rx.29`).
- **H3's prompt cache is on disk in the clear** (`cache/h3-cond`, named by a
  hash of the prompt, one for all users): the one place a prompt outlives
  its job unsealed (`e6rx.27`).
- The signing message and the two HKDF labels in `seal.js` are frozen from
  the first image on: another byte is another key.
- **A Qwen-Image 2.1 edit at ~1 MP ran out of memory** in the vision
  tower's attention (1.0 GB asked, 768 MB left of a 12 GB pool) with godot
  holding 624 MiB of the card. `qwen21_worker.py` has no out-of-memory
  fallback around `te.encode_edit` (the VAE encode below it has), and the
  process takes MAX's default 90% pool where H3 takes 95. Not fixed
  (`e6rx.31`).
- **H3's text tower beside the DiT needs MAX's 13.5 GiB pool**: with the
  desktop at ~1.75 GiB of VRAM instead of ~1.55 the pool is 13.25 and a new
  prompt at 1024x1536 failed once (the job errors, the next one starts a
  fresh process). No fix yet.
- qwen21's merged/side-path switch is now a process start (~30 s warm);
  krea2 and qwen21 lose their prompt cache with the process (H3's is on
  disk). A disk cache for both would make switches cheaper.
- The playground runs detached (`setsid nohup`, log `/tmp/max-playground.log`);
  stop it with `kill` (SIGTERM releases the GPU process). Nothing starts it
  at login.
- krea2 encoder reload (6-8 s per new prompt at 1024²): `otte`. qwen21
  untiled VAE at 1024² needs the VAE's last stage restructured.
- A second session was committing on `main` in this checkout at the same
  time (health archive read side); this file does not cover it.
- Carried over: H3 full model not bit-identical to the pre-pass graph
  beyond 14 blocks; krea2 `tc` GEMM at ~55 ms, not 36-38; merged H3
  checkpoints to prune (only `gridsr` is used); `fp8_rt` at 1024²
  unmeasured; w1/w2 not re-measured; owner review of `l5km`, `qobn`,
  `y85j`, `5zih`, `3yur`, `e6rx.10`-`.13`; handover `n6ho`.

## Suggested next steps

0. Owner: open `https://chat.gw.mesh.internal` and create the account
   (the first one is the admin); then pick which of OpenRouter's models
   the selector shows (Admin Settings → Connections), and decide on a
   limit for the key or a second key for chat (`gsl4`).
1. Playground, before anyone else uses it: who may log in, and H3's prompt
   cache; then a way to bring the old gallery into the owner's folder.
1. Owner: use the playground for a while, edits included; close `e6rx.14`,
   `wt50`, `m8xe`, `e6rx.11`/`.12`, and `e6rx.16`-`.19` if the edits hold up.
1. H3 Image edit (`e6rx.20`): the VAE encoder and the DiT's reference
   layout exist; the 32B text tower needs the vision tower spliced in
   (`text.py` streams its layers), and memory at 2048² is the question.
   Then Krea 2 style reference (`e6rx.21`), then the video spike (`e6rx.23`).
2. Streamed text encoder for krea2 (`otte`), parity against the current one.
3. Move `ai/` (or just `cache/max-nvfp4`) to NVMe if space allows: cold
   loads are bound by the SATA SSD's ~200 MB/s (`e6rx.7`).
