# M18 theme mockup

The HTML mocks Mihai chose the Franky theme from (M18, D223), validated on 2026-12-04. They load fonts from Google Fonts and axe-core from cdnjs; the app itself bundles its fonts.

- `index.html`: the review page and the source of truth, as published (it replaced an earlier local copy on 2026-12-04, D225). Every Frankie page mocked in the Shipwright palette and Blueprint shapes, in light and dark, at desktop and 390px, with an inspection sheet that runs contrast, text size, focus, target size, reflow, motion and axe-core checks live. Its tokens include the fixes those checks forced. Also published as https://claude.ai/artifact/HrWhZjobHEfd1UY8zrsLe5.
- `rail.html`: an earlier mock of the progress rail (running current, merged breath). Older token values; take colours from `index.html`.
- `heartbeat.html`: the heartbeat blink, timed from a recorded turn signal (770ms). Older token values.
- `running-step.html`: the running step's turning diamond and scan. Older token values.

The port into `web/` departs from `index.html` only where the real pages' checks required it (D223): the dark `--edge` is `#7483c2`, and the surfaces the mock did not define were chosen for contrast. `.cursor/skills/verify-frankie/scripts/theme-check.mjs` runs the same kinds of checks on the real pages.
