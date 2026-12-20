# 0003-no-plus — no Excalidraw+

Applies to `excalidraw/excalidraw` master @ `9743fa54f920249a594305c9306e8204b6dbeaf7` after 0000–0002.
Excalidraw+ is the hosted paid product; we don't use it, so the app no longer advertises it, links to it,
signs in to it or exports to it. Only render sites and the sign-in cookie go; no file is deleted.

## What disappears (all under `excalidraw-app/`)
- **Top right**: the "Try Excalidraw+ / 14-day free trial" (or "Sign in") banner — `App.tsx`.
- **Main menu**: the "Excalidraw+" link and the "Sign up" / "Sign in" link — `components/AppMainMenu.tsx`.
- **Welcome screen**: the "Sign up" item, and the signed-in heading "Did you want to go to the
  Excalidraw+ instead?" — `components/AppWelcomeScreen.tsx`.
- **Export dialog**: the "Export to Excalidraw+" card (`UIOptions.canvasActions.export.renderCustomUI`) —
  it uploaded the scene to our store, then opened app.excalidraw.com with the key in the URL.
- **Command palette**: "Excalidraw+", "Sign up" / "Sign in / Go to Excalidraw+", and the export-to-Excalidraw+
  command — `App.tsx`.
- **"Load from file" over a scene**: the third choice of the overwrite dialog, export to Excalidraw+ — `App.tsx`.
- **`/excalidraw-plus-export`**: no longer renders `ExcalidrawPlusIframeExport` (the page Excalidraw+ frames to
  pull the scene by `postMessage`); the path is now just the app — `App.tsx`.
- **The sign-in cookie**: `COOKIES` and `isExcalidrawPlusSignedUser` (`document.cookie` has `excplus-auth`)
  are deleted from `app_constants.ts`, so nothing reads it; a new upstream reader fails typecheck here.
  `components/AppFooter.tsx` showed the encryption badge to guests only; it now always shows.

## What stays, and why
- `components/ExcalidrawPlusPromoBanner.tsx`, `ExportToExcalidrawPlus.tsx` (0001 edits its import),
  `ExcalidrawPlusIframeExport.tsx`: unreferenced, so not in the bundle; deleting them is a bigger diff to rebase.
- `app_routes.ts` and `vercel.json` keep the route: upstream's `tests/appRoutes.test.ts` ties them together, and
  the service worker serving the app on that path is harmless.
- Locale strings (`packages/`, untouched): in the bundle, rendered by nothing of ours.
- The footer's "end-to-end encryption" badge, linking a blog post on plus.excalidraw.com, and the help
  dialog's blog link: information, not a promo (same class as the GitHub/Discord links).
- AI (`components/AI.tsx`, the TTD chat in `packages/`): their Excalidraw+ upsell shows only on a `429` from the
  AI backend, which our build has none of (`VITE_APP_AI_BACKEND=`).
- The comments tab's advert in `AppSidebar.tsx`: replaced by its own patch.
- `excalidraw/client/client.env` blanks `VITE_APP_PLUS_LP` / `VITE_APP_PLUS_APP`, so a link that comes back
  in a rebase (or one of the above) points at our origin, not excalidraw.com.

## Test
`tests/noPlus.test.tsx` renders the app with the `excplus-auth` cookie set before the modules load, and finds
no banner, "Excalidraw+", "Sign up"/"Sign in", trial text or Excalidraw+ link on the welcome screen, in the main
menu, the export dialog (upstream's two cards stay) or the command palette. It fails on 0000–0002 alone.

## Hook points for a rebase
`rg -n 'isExcalidrawPlusSignedUser|ExcalidrawPlus|exportToPlus|VITE_APP_PLUS_|excalidrawPlus' excalidraw-app`
should list only the three unreferenced files, `app_routes.ts`, `AI.tsx`, `AppSidebar.tsx`, `vite-env.d.ts` and the test.
In `App.tsx`: the `<Region area="top-right">` items, `UIOptions.canvasActions.export`, `<OverwriteConfirmDialog>`,
the `commands` list of `<CommandPalette>`, and the top of `ExcalidrawApp`.
