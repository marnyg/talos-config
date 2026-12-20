# 0002-presentation — frames as slides, in the sidebar's presentation tab

Applies to `excalidraw/excalidraw` master @ `9743fa54f920249a594305c9306e8204b6dbeaf7`, alone or after
0001. Replaces the Excalidraw+ advert in the sidebar's "presentation" tab with a working presentation
mode: our own code against the open-source editor, nothing of Excalidraw+ seen or copied. Touches
`excalidraw-app/components/AppSidebar.tsx` (import, the tab's body, a wrapper mounting the on-canvas
controls) and adds `excalidraw-app/presentation/**` and `excalidraw-app/tests/presentation.test.ts(x)`.
No `App.tsx`, `packages/`, dependency or locale key (English strings: `presentation/strings.ts`). The
promo image assets stay, unreferenced.

## What the user gets
1. **Slides are the scene's frames** (`type: "frame"`, not deleted; not AI "magic frames"). With none,
   the tab says "No slides yet: every frame is a slide. Draw one with the Frame tool (F)." (a link).
2. **Order.** Default: *reading order by position* — rows from the top (a frame joins a row when it
   starts above the vertical middle of the row's first frame), each row from the left. Chosen over
   names: no naming discipline needed, visible on the canvas, no reshuffle when a frame is renamed.
   ↑/↓ on a row move a slide (one undoable edit); "Reset to canvas order" forgets the manual order.
3. **The tab** lists slides as index + name ("Frame" when unnamed). Clicking one scrolls the editor to
   the frame (clear of the sidebar) and picks it. No thumbnails (not cheap without re-rendering).
4. **Present** (from the picked slide, else the first; the label says "Present from slide N") and a
   per-slide ▶: view + zen mode, sidebar closed, frame names and outlines off (clipping stays), leftover
   chrome hidden, fullscreen requested (windowed when refused). The slide is fitted whole (`contain`,
   no padding); around a slide of another shape than the screen, the canvas colour covers its neighbours.
5. **Navigation.** next = → ↓ Space PageDown Enter; previous = ← ↑ PageUp Backspace (and Shift+Space);
   Home/End; Esc leaves; no wrap-around. A faint control at the bottom: ‹ · "3 / 12" (click: refit) ·
   › · ✕. Transitions are the editor's viewport animation (450 ms; none under `prefers-reduced-motion`).
   The viewport is locked to the slide (a drag doesn't lose it; zooming in works). Keys are ours only
   while presenting, without Ctrl/Cmd/Alt, outside text fields and editor dialogs. The laser (K) works.
6. **Leaving** (Esc, ✕, the browser's own exit from fullscreen, or the editor's view/zen mode being
   switched off) restores view mode, zen mode, frame rendering, the sidebar and its tab, scroll, zoom,
   scroll constraints and the active tool. Not the selection: the editor clears it on leaving view mode.
7. **Local.** Presenting changes app state only: no element is touched, no history entry made (tested);
   the feature sends nothing. A collaborator who chose to *follow* the presenter sees the slides, as
   with any panning (upstream behaviour, read not run). Remote frame edits are followed while presenting.
8. No link, no request, no analytics event in the added code.

## Where the order is stored
On the frames, nowhere else: `frame.customData.presentation = { order: <integer, 0-based> }`.
- Slides with a numeric `order` come first, ascending; slides without follow in reading order, which
  also breaks ties (a duplicated frame sits next to its original). A frame drawn later goes last.
- A move writes `order = index` to every slide whose stored value differs: the first move numbers the
  whole deck, later ones touch two frames. Other keys in `customData`/`.presentation` are kept. Reset
  removes `order` (and `presentation`/`customData` when that leaves them empty).

## Editor APIs it leans on (check these on a rebase)
- `useExcalidrawAPI`, `useExcalidrawStateValue`, `CaptureUpdateAction`, `applyDarkModeFilter`, `THEME`
  from `@excalidraw/excalidraw`; `newElementWith` from `@excalidraw/element`; by deep import `FilledButton`
  and the icons `playerPlayIcon`, `BringForwardIcon`, `SendBackwardIcon`, `chevronRight`, `CloseIcon`.
- Imperative API: `getAppState`, `getSceneElements`, `getSceneElementsIncludingDeleted`,
  `updateScene({ appState | elements, captureUpdate })`, `setActiveTool`, `onChange`,
  `onStateChange([keys], cb)`, and **`setViewport({ target: bounds, fit: "contain", offsets, lock:
  { scroll, zoom, overscroll }, animation })` / `setViewport(null)`**.
- App state: `viewModeEnabled`, `zenModeEnabled`, `frameRendering {enabled, clip, name, outline}`,
  `openSidebar`, `scrollX/Y`, `zoom`, `scrollConstraints`, `activeTool`, `openDialog/openMenu/contextMenu`.
- Behaviour relied on: host children of `<Excalidraw>` render in every mode; `scrollConstraints` is
  null during an animated `setViewport` and set when it lands (the surround uses that); the editor
  listens for keys on `document` (ours is a capture listener on `window`).
- Editor chrome hidden by class name while presenting (`:has(.presentation-controls)`):
  `.disable-zen-mode`, `.main-menu-trigger`, `.scroll-back-to-content`, `.zoom-actions`.

## Deliberately absent
Speaker notes, transitions other than the viewport animation, remote follow, PDF/PPTX export, presenter
view on a second screen, thumbnails, drag-and-drop reordering, hidden slides, locale keys, the comments tab.

## The context pack's `verify:` items
- `<AppSidebar />` is inside `<Excalidraw>` (`App.tsx:964–1323`, at `:1126`): hooks work, `App.tsx` untouched.
- **`scrollToContent` is not on this pin's imperative API** (only an `initialData` flag). `setViewport`
  replaced it: fit `scale-down | contain | none`, `animation: boolean | {duration}`, per-side `offsets`
  (or `{ ui: true }`), a scroll/zoom `lock`; the target is bounds, a rect, element(s) or an id.
- `updateScene({ appState })` is a plain `setState`: view mode, zen mode and `frameRendering` are set
  and set back that way (the app does not control `viewModeEnabled` by prop).
- `customData` survives: reload from local storage (browser), `serializeAsJSON` → `restoreElements`
  for both `"local"` (.excalidraw) and `"database"` (tests), copy/paste (browser) and
  `duplicateElements` (test), and collaboration — the pin's patch protocol (`SentElements`) sends
  exactly the changed `customData` (test); removing it falls back to sending the element whole (read).
  Not run: two live browsers in one room.
- Tests: `excalidraw-app/tests/*.test.tsx` render the app in jsdom with `window.h`, sidebar included.
  jsdom cannot measure the editor's UI, so the tab-click scroll is asserted as the request made.
- The laser pointer is usable in view mode (`packages/excalidraw/components/App.tsx:5411` allows
  `laser` and `hand`); seen working in a browser.
