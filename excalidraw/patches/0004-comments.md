# 0004-comments — pins on the canvas, threads stored in the drawing

Applies after 0000–0002. Replaces the Excalidraw+ advert in the sidebar's "comments" tab with working
comments: our own code against the open-source editor (Excalidraw+'s is not public; nothing seen or
copied). Touches `excalidraw-app/components/AppSidebar.tsx` (the tab's body, the overlay mount; the
advert's now-unused component and imports go) and adds `excalidraw-app/comments/**` and
`excalidraw-app/tests/comments.test.ts(x)`. No `App.tsx`, `packages/`, `presentation/`, dependency or
locale key (English strings: `comments/strings.ts`). The promo images stay, unreferenced.

## What the user gets
1. **Add comment** (the tab's button), then a click on the canvas drops a pin; a box opens beside it;
   Ctrl/Cmd+Enter or "Comment" writes it (nothing is written before; Esc gives up).
2. **Pins** are DOM over the canvas (never in an export): one per open thread, the author's initial,
   a count when it has replies. Click: the thread opens beside its pin — every comment with author and
   time, a reply box, Resolve/Reopen (anyone), Delete on one's own comments. A click on the canvas closes.
3. **The tab** lists threads: open ones first, then a collapsed "Resolved (n)"; each by latest activity,
   with author, time, first line, reply count. Clicking one centres its pin clear of the sidebar
   (`setViewport`, zoom kept) and opens it. Resolved threads have no pin until opened from there.
4. **Hidden while presenting** (0002's session state): the layer unmounts and the open thread closes.
5. **Author** = the mesh name from `GET /whoami` (`excalidraw/client/main.go`, from the gateway's
   `X-Mesh-Name`), asked once per page on first use; empty (dev server, no gateway) → the collaboration
   username → "anonymous". **Attribution, not proof**: the name is scene data, and anyone in a room can
   write scene data — a member can sign as another, or edit/delete anyone's comment with a crafted client.
   The UI only offers deleting one's own. (Invariant: bare `X-Mesh-*` headers are never authority.)

## The element: one per comment
A rectangle, 1 × 1 at the pin, `opacity: 0`, stroke and background `"transparent"`, `roughness: 0`,
`locked: true`, and `customData.comment`:
`{ v: 1, thread, author, text, at }` — `thread` = the root's id (its own on the root), `at` = ms epoch;
on the root also `resolved`, `resolvedBy`, `resolvedAt` (absent when open) and `deleted` (see below).
A reply sits on its root's pin. Readers skip malformed data and unknown `v`; text ≤ 5000 chars.
- **Why one per comment**: the room keeps the newest revision of an element whole.
  `packages/excalidraw/data/reconcile.ts` `shouldDiscardRemoteElement`: higher `version` wins, a tie goes
  to the lower `versionNonce`; the pin's patch protocol (`collabMessageFormat.ts`
  `applyElementPatch`) applies a patch only to the exact revision it was made from and otherwise falls
  back to that rule. Two replies to a one-element thread are two edits of one revision: one is lost
  (tested both ways: one element per reply keeps both; a reply list in one element loses one).
  Resolve vs. reply also merge; resolve vs. delete of the same root is last-writer-wins.
- **Delete own**: a reply's element gets `isDeleted`. A root with live replies is emptied
  (`text: ""`, `deleted: true`) so the thread and the others' replies stay; without, it is deleted.
  The last reply going under an emptied root takes the root. One `updateScene`: one undo step.
- Everything is an ordinary `updateScene(…, CaptureUpdateAction.IMMEDIATELY)`: undoable, synced,
  saved with rooms, in share links and `.excalidraw` files — no server change.

## Editor APIs it leans on (check these on a rebase)
`useExcalidrawAPI`, `useExcalidrawStateValue`, `CaptureUpdateAction` from `@excalidraw/excalidraw`;
`newElement`, `newElementWith` from `@excalidraw/element`; deep imports `FilledButton`,
`messageCircleIcon`, `CloseIcon`; `../presentation/usePresentation`, `../data/localStorage`
(`importUsernameFromLocalStorage`). Imperative: `getSceneElements(IncludingDeleted)`,
`getSceneElementsMapIncludingDeleted`, `updateScene`, `onChange`, `onPointerDown`,
`onStateChange(["activeLockedId"])`, `CaptureUpdateAction.NEVER`, `setViewport({ target: bounds, fit: "none", offsets: { ui: true } })`,
`getEditorInterface().canFitSidebar`. App state: `scrollX/Y`, `zoom`, `width`, `height`,
`activeLockedId`, `openSidebar`. Behaviour relied on: host children render as direct children of
`.excalidraw` (the layer sits at `--zIndex-canvasButtons`: above the interactive canvas, under the UI);
loading deletes 0 × 0 elements (`isInvisiblySmallElement`), hence 1 × 1.

## Deliberately absent
Mentions, notifications, reactions, editing text (one's own included), rich text, attachments, moving
a pin, pins that follow a shape, per-comment permissions, locale keys, unread state.

## The brief's `verify:` items (watched in Firefox on the build behind a stand-in gateway, and/or tested)
- **Invisible on canvas, in PNG and SVG**: watched; no pixel at the markers in the PNG. The SVG still
  has one empty `<g stroke-opacity="0">` per comment element (transparent 1 × 1 path, no text). An SVG/PNG
  with "Include drawing data" carries the comments, as a `.excalidraw` file does.
- **Select-all, box selection, eraser**: watched (Ctrl+A/box + Delete, eraser through a pin's point: the
  markers stay, the drawing goes) and tested (select-all). Locked elements are skipped by all three.
- **Unlock**: a click within ~10 px of a pin's point hits the locked marker and the editor would
  offer "unlock"; the controller clears `activeLockedId` for markers (tested with a real click; watched).
  The canvas menu offers "Unlock all" whenever a comment exists; it unlocks markers too, and the
  controller locks them again on the next `onChange` (`CaptureUpdateAction.NEVER`: a correction, not an
  undo step) — tested, and watched (before the fix, select-all then took the markers).
- **Bounds: yes, they widen.** A pin outside the drawing is inside "fit to content" (Shift+1) and the
  export bounds: watched — a far pin added blank margin to the exported PNG/SVG (433 × 324 instead of
  the drawing's 320 × 220). Inside the drawing it changes nothing. Not changed: `packages/` is off-limits.
- **Undo**: a deleted comment comes back with Ctrl+Z, redo removes it again (tested; watched).
- **Reload**: threads, replies and resolved state survive a reload (local storage; watched).
- Not run: two live browsers in one room (the merge is tested on `reconcileElements`), phones/touch, RTL.
