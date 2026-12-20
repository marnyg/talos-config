# 0001-http-storage — an HTTP store in place of Firebase

Applies to `excalidraw/excalidraw` master @ `9743fa54f920249a594305c9306e8204b6dbeaf7`. `data/firebase.ts`
and its tests are untouched; without the env below the app is upstream's.

## What it adds (under `excalidraw-app/`)
- `data/storage.ts` (new) — the seam. Exports the six functions the app used to import from
  `data/firebase.ts`, under the same names, each typed `typeof firebase.<name>`; each calls the HTTP or the
  Firebase one by a build-time constant.
- `data/httpStorage.ts` (new) — the HTTP implementation: rooms, files, raw bytes.
- `tests/httpStorage.test.ts` (new) — 13 tests; `fetch` is an in-memory store that enforces the id rule.
- `App.tsx`, `collab/Collab.tsx`, `data/index.ts`, `components/ExportToExcalidrawPlus.tsx` — one line each:
  the import path `…/firebase` → `…/storage`.

## Env (build time; declared in `vite-env.d.ts`)
- `VITE_APP_STORAGE_BACKEND` — `http` selects the HTTP store; anything else, or unset, is Firebase.
- `VITE_APP_HTTP_STORAGE_BACKEND_URL` — base of the store, no trailing slash (`/api/v2`). Relative is fine:
  it is only ever passed to `fetch`.
- With `http` the bundler drops the Firebase side: the build has no `firebaseSDK-*.js` chunk at all (the
  pristine build has one), so `initializeApp` cannot run.

## Wire format
Everything is encrypted in the browser; no key is in any URL, header or body.
- `PUT`/`GET <base>/rooms/<roomId>` — the room payload below. `GET` is sent with `cache: "no-store"`.
- `PUT`/`GET <base>/files/<key>` — a file exactly as upstream gives it to Firebase Storage: the output of
  `compressData` (via `encodeFilesForUpload`), which carries its own IV and metadata. For the Excalidraw+
  export scene: `IV ‖ ciphertext`, as upstream builds it.

Room payload (the fork's layout, so its stores and data stay compatible):

    bytes 0..3    scene version (sum of element versions), uint32 big-endian; written, never read back
    bytes 4..15   AES-GCM IV (12 bytes)
    bytes 16..    AES-GCM ciphertext + 16-byte tag of JSON.stringify(elements), UTF-8, key = room key

Responses: `404` on a room `GET` is "no scene" (`null`); any other non-2xx throws, so a failing store is
never taken for an empty room. A `413` on a room `PUT` throws with "is longer than … bytes" in the message,
which `Collab` shows as its "too big" text. A file `PUT`/`GET` that fails or is non-2xx puts the file id in
`erroredFiles` and does not throw. `PUT` response bodies are ignored.

## File keys
`<key>` = upstream's Firebase Storage path, minus the leading `files`, `/` → `-`, URL-encoded as one segment:

| upstream prefix + id | key |
|---|---|
| `/files/rooms/<roomId>` + `<fileId>` | `rooms-<roomId>-<fileId>` |
| `/files/shareLinks/<sceneId>` + `<fileId>` | `shareLinks-<sceneId>-<fileId>` |
| `/migrations/files/scenes/<id>` + `<fileId>` (Excalidraw+ export) | `migrations-files-scenes-<id>-<fileId>` |
| `/migrations/scenes/<id>` (Excalidraw+ export scene) | `migrations-scenes-<id>` |

At most 77 characters (file ids are 40, room ids 20, scene ids 16). The fork keys by `<fileId>` alone; but a
file id is the SHA-1 of the content, and the bytes are encrypted with the key of the room or link they are
in, so the same image in a second room replaced the first room's copy with one it cannot decrypt. The test
"should keep the same file of two rooms, and of a link, apart" holds this. An id outside `[A-Za-z0-9_-]` (a
hand-made room link, an imported file) is sent encoded, gets the store's `400`, and shows as a failed save.

## Ported, rewritten, left out
- **Ported** from the fork: the switch by `VITE_APP_STORAGE_BACKEND`, the endpoints, the room payload
  layout, the per-socket saved-version cache.
- **Rewritten**: `StorageBackend.ts`, `config.ts` and the edits at every call site became `storage.ts` and
  four import lines (fewer hunks to rebase). Room save follows upstream's `saveToFirebase` (read, reconcile,
  write, return what was stored), not the fork's "skip when the stored version is not lower", which reports
  the room as unsaved while that holds; a room that can't be read (wrong key, store error) is not
  overwritten. Status codes are checked: the fork counted a `413`/`500` on a file as saved and loaded any
  failed room as empty. File keys, above. The Excalidraw+ upload is stored (the fork: "not supported").
- **Left out**: runtime env (`window._env_`, `env.ts`), fonts, `index.html`, CI, version bumps.
- **Known limits**: no transactions, so of two saves racing on one room the later `PUT` wins. Each had
  merged what it read, the members still hold what was lost, and the next save of any of them (a change,
  leaving the room) writes it. Firebase's custom metadata on the Excalidraw+ scene upload is dropped.

## Where it hooks upstream (for a rebase)
The only importers of `data/storage` (`rg 'data/storage"|\./storage"' excalidraw-app`), besides the test:
`App.tsx` (`loadFilesFromFirebase`), `collab/Collab.tsx` (`isSavedToFirebase`, `loadFilesFromFirebase`,
`loadFromFirebase`, `saveFilesToFirebase`, `saveToFirebase`), `data/index.ts` (`saveFilesToFirebase`),
`components/ExportToExcalidrawPlus.tsx` (`saveFilesToFirebase`, `uploadBytesToFirebase`). A new importer of
`data/firebase` in app code bypasses the store: point it at `data/storage` and add the function there.

## Attribution
Ported from `excalidraw-app/data/httpStorage.ts` of <https://github.com/alswl/excalidraw> at tag
`v0.18.1-fork-b2`, MIT (the fork's diff leaves upstream's `LICENSE`, "Copyright (c) 2020 Excalidraw", as it
is); that file credits <https://gitlab.com/kiliandeca/excalidraw-fork>, MIT, Kilian Decaderincourt.
