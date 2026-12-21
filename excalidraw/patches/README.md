# excalidraw/patches — what we change in upstream Excalidraw

Our Excalidraw client is **upstream at one commit plus this directory**.
There is no fork and no vendored tree: `excalidraw/client/nix/default.nix`
fetches `excalidraw/excalidraw` at the pin, applies every `*.patch` here in
lexical order, and builds the app with the endpoints of
`excalidraw/client/client.env` baked in.

## The pin

Written once, as `pin` in `excalidraw/client/nix/default.nix` (the steps
to move it are in that file's header). Everything else asks nix for it:

    PIN=$(nix eval --raw .#excalidraw-client.pin.rev)

The pin is a commit on upstream `master`, not a release tag: the tags
trail master by hundreds of commits, and master is what upstream's own
image is built from.

## The series

Applied in this order; each patch assumes the ones before it.

| patch | what it does | upstream files it may touch |
| --- | --- | --- |
| `0000-no-phone-home` | `index.html` loads nothing from another origin: no analytics script, no font CDN in front, no Google Fonts preconnect, no redirect to Excalidraw+ | `excalidraw-app/index.html` |
| `0001-http-storage` | scenes, rooms and files go to our own store over HTTP instead of Firebase | `0001-http-storage.md` |
| `0002-presentation` | the presenter | `0002-presentation.md` |
| `0003-no-plus` | no Excalidraw+: no promo, menu link, sign-up, export card or sign-in cookie | `0003-no-plus.md` |
| `0004-comments` | comments: pins on the canvas, threads stored in the drawing, author from `/whoami` | `0004-comments.md` |

A patch keeps to its files so each can be redone independently when
the pin moves. A new patch takes the next number; nothing lists the
patches by name, so landing the file is all it takes for the build to
apply it.

## Making a patch

Work in a checkout of upstream at the pin, with the earlier patches
applied and committed; then write the diff of yours alone:

    git clone https://github.com/excalidraw/excalidraw && cd excalidraw
    git checkout --detach "$PIN"
    for p in <repo>/excalidraw/patches/000[0-<n-1>]-*.patch; do git apply --index "$p"; done
    git commit -qm "earlier patches"; BASE=$(git rev-parse HEAD)
    # … edit, commit …
    git diff --no-ext-diff --binary "$BASE" HEAD > <repo>/excalidraw/patches/000<n>-<name>.patch

`--no-ext-diff` matters on a machine with difftastic or delta as git's
diff: without it the file is a picture of a diff. `--binary` keeps an
image or font in the patch appliable. One file per patch, no mail
headers: what a patch is for goes in the table above, and a patch with
more to say than a row holds has a `000N-<name>.md` beside it (the build
takes `*.patch` only).

Upstream wants pnpm at the version its `package.json` names, which is
newer than nixpkgs'. The build has it:

    nix shell .#excalidraw-client.pnpm nixpkgs#nodejs_24
    pnpm install --frozen-lockfile

## Checking a patch

1. It applies to the pin with the earlier ones before it, with no fuzz:
   `git apply --index --check` — the build applies with `git apply` too,
   so what passes here passes there.
2. In the checkout: `pnpm test:typecheck`, and
   `pnpm test:app --watch=false <the test files the patch adds or changes>`.
3. `nix build .#excalidraw-client` (after `git add` of the patch: a flake
   sees tracked files only). Its install check greps the output for
   Excalidraw's hosted backends and fails the build on a match.
   `nix build .#excalidraw-client.src` is the patched tree, to read.
4. `nix build .#excalidraw-client --rebuild` if the patch touches the
   build itself: the output is reproducible today, bit for bit.

A patch that changes `pnpm-lock.yaml` also needs `deps.outputHash`
renewed in `excalidraw/client/nix/default.nix`.

## When the pin moves

A patch that no longer applies fails the build at the source step, by
name. Redo it on the new pin as above — do not hand-edit hunk offsets.
Then run the checks, and read the diff of `excalidraw-app/index.html`,
`.env.production` and `scripts/woff2/` between the two pins: that is
where a new hosted endpoint would arrive.

## What 0000 does not reach

Its brief keeps it to `index.html`. Three references to other origins
live elsewhere in upstream and are still in the built bundle; none is in
the document, and the Content-Security-Policy that
`excalidraw/client/main.go` sends refuses all three (checked in Chromium
and Firefox: no request leaves the origin), at the price of console
errors:

- **the font CDN, in the stylesheet.** `scripts/woff2/woff2-vite-plugins.js`
  rewrites the UI font's four `@font-face` rules to "the CDN, else
  `./Assistant-*.woff2`" — and upstream's build emits no such files. The
  nix build copies them to where the stylesheet looks
  (`assets/Assistant-*.woff2`), so the fallback is real. Four refused
  loads per page.
- **esm.sh, as the last URL of every canvas font.**
  `packages/excalidraw/fonts/ExcalidrawFontFace.ts` always appends it
  after `window.EXCALIDRAW_ASSET_PATH` (which 0000 sets to this origin,
  where the files are). One refused source per font face, ~230 of them,
  reported when the faces are registered — not when a font is missing.
- **Google Fonts, for a scene that uses a `google:` font.**
  `packages/excalidraw/fonts/google/`. Such text renders in a fallback
  font.

Taking the first two out at the source is a few lines in those two
files; it was left as a decision because it widens 0000 beyond
`index.html`.

Embedding another site in a scene (YouTube, Vimeo, Figma, a tweet, …) is
refused by the same policy: the frame stays empty.

Links a person has to click are left alone: the Excalidraw+ promos and
sign-up (`plus.excalidraw.com`, `app.excalidraw.com`), the library
browser (`VITE_APP_LIBRARY_URL`, `libraries.excalidraw.com`), GitHub,
Discord, X, the docs.

## Licence

Excalidraw is MIT (`LICENSE` in the upstream tree, © 2020 Excalidraw).
The patches here are changes to that code and carry the same licence;
the built app ships upstream's notices unchanged. A patch that ports
code from somewhere else says from where, and under which licence, in
the `.md` beside it — `0001-http-storage` is a port from the
`alswl/excalidraw` fork (MIT).
