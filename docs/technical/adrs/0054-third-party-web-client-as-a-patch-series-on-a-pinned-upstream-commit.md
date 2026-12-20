# ADR-0054: A third-party web client we change is carried as a patch series on a pinned upstream commit, built by nix

- Status: Proposed (drafted 2026-12-20 by the orchestrator of the
  Excalidraw swarm; the owner chose the approach in conversation, the
  text is not yet reviewed)
- Date: 2026-12-20
- Related: epic `talos-config-oupr` (Excalidraw at
  `draw.gw.mesh.internal`); `excalidraw/patches/README.md` (how a patch
  is made, checked and moved); `excalidraw/client/nix/default.nix` (the
  pin); invariant 2 (the store is data plane); goal "every exposed
  service authenticates against the wallet" (the group gate).

## Context and Problem Statement

The owner wanted Excalidraw self-hosted with collaboration, share links
and a presentation mode, and no traffic to excalidraw.com. The published
image is a static client wired at build time to excalidraw.com's
analytics, font CDN, share-link store, collaboration relay, Firebase and
AI backend; "self-hosting doesn't support sharing or collaboration".
The server pieces are open source but written against Google services
(Firestore, Cloud Storage); presentations are an Excalidraw+ feature
with no public source. So the client has to change, and the change has
to survive upstream moving on.

## Decision Drivers

- Nothing leaves the origin: the client's Content-Security-Policy allows
  `'self'` only, so every backend must live on the same host.
- The change must be small enough to carry across upstream bumps by
  hand, and fail loudly, by name, when it no longer applies.
- The build must be reproducible and produce a non-root image like the
  repo's other in-house images (static binary on a scratch root).
- Prefer upstream's newest code: the latest tag (`v0.18.1`) was the
  March-2025 line, 527 commits behind master and the official image.

## Considered Options

### Option A: the stock image, local-only behind a CSP

Shipped first (`oupr.1`) as a stopgap. Works offline-first; no share
links, no collaboration, no presentations; dead buttons in the UI and a
few hundred refused requests per page load.

- Pros: no code of ours. Cons: none of the wanted features.

### Option B: the community bundle (alswl/excalidraw-collaboration)

A fork of the client with an HTTP storage backend and runtime env
injection (a Python launcher rewriting the web root at start), a
NestJS/keyv store (in-memory by default, untouched since 2023), a Go
relay with no licence and five stars.

- Pros: closest to done. Cons: a third party's fork lags upstream and
  pulls images we cannot vouch for; the launcher writes into the web
  root, which a read-only non-root pod cannot allow; the store and relay
  are the weak parts.

### Option C: our own GitHub fork of excalidraw/excalidraw

- Pros: ordinary git workflow (rebase a branch). Cons: a second repo to
  keep, the change spread over commits instead of named units, and the
  build still has to live here.

### Option D: a patch series on a pinned commit, built by nix here

`excalidraw/patches/NNNN-*.patch` applied in lexical order to upstream
at one commit (`pin` in `excalidraw/client/nix/default.nix`), with the
build-time env in `excalidraw/client/client.env`. Each patch owns a
disjoint set of upstream files: 0000 no phone-home (`index.html`), 0001
HTTP storage instead of Firebase (a port of the fork's, MIT; four
one-line import swaps plus new files), 0002 presentation mode (ours;
sidebar + new files). Our own Go store and the official relay
(`excalidraw-room`, MIT) run beside it.

- Pros: the whole delta is readable in three files; a stale patch fails
  its derivation by name; the pin is one line; no second repo.
- Cons: a pin move is manual work (rehash source, pnpm and the deps
  FOD, re-check each patch); pnpm 11 is not in nixpkgs, so the build
  carries its own pnpm and a hand-rolled store fetch; we own the
  presentation feature's code.

## Decision Outcome

Chosen: **Option D**, because it keeps the change small, named and
in-repo, builds reproducibly into the image shape the repo already
uses, and does not depend on a third party keeping a fork current. The
fork (Option B) is the source of patch 0001, not a dependency.

### Consequences

- Moving the pin is a deliberate step (`excalidraw/patches/README.md`,
  the header of `excalidraw/client/nix/default.nix`), read against the
  diff of `index.html`, `.env.production` and `scripts/woff2/` for new
  hosted endpoints.
- "Talks only to its own origin" is enforced by the CSP the client's
  server sends; the bundle still contains font fallbacks to a CDN and
  esm.sh (refused, logged). Widening 0000 to remove them is open.
- The relay is upstream's 2023 image, unmodified; if the client drops
  its first message format, or large scenes hit socket.io's 1 MB
  default, the relay becomes ours too.
- The pattern is reusable for the next third-party web client we need
  to change; it is not a reason to patch clients we only need to run.

### Confirmation

Right if a pin move takes an afternoon and the patches keep applying
with small fixes. Wrong if every bump means rewriting 0001 or 0002 —
then upstreaming the storage seam, or a fork, becomes the cheaper
option.
