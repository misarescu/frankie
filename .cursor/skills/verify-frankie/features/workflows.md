# Workflows and roles editor

`/projects/<prefix>/workflows` lists what a project's runs resolve (M14, D169, D171): the platform's built-in workflows and roles and the repo's own `.factory/workflows/*.yaml` and `.factory/roles/*.yaml`. The default view is visual: a workflow is a flow of steps with an inspector for the selected one. `Code` switches to the `.factory/` files in a code editor. Both edit the same draft. A member edits, and every edit is checked as you type with the checks a run's snapshot makes; saving writes the change as one commit on a new branch, opens its change request and starts an issue that carries it through the project's checks, a person's approval and the merge queue. A viewer reads.

## Sub-features

- `wf-view` the `Flow` / `Code` tabs with the checks' badge beside them (`passes the checks a run makes`, or the count of problems), and in the header `New workflow`, `New role` and `Save as change` (members). URL: `?workflow=` or `?role=`, `?step=<id>` in the visual view, `?view=code&file=<path>` in the code view.
- `wf-list` one plate beside the steps listing `Workflows` and `Roles` together (stacked above them at phone width): each name with its source, `repo`, `built in` or `new in your change`; the open one carries the primary bar.
- `wf-flow` `Steps`: each step a button (`agent step implement`, `gate step checks`), a parallel group's branches side by side with `Add a reviewer`, `fails back to <step>, up to N times`, `when ...`, `Add a step`.
- `wf-inspector` the selected step: `Role`, `Harness`, `Model` (a listbox with each model's label and catalog price, limited to what the chosen harness can serve), `Budget for this step`, `Gets from earlier steps`, a gate's `Commands`, `When it fails` with `Loops at most`, a group's verdict rule, `Remove step` (disabled with the steps that still name it). Each field rewrites one node of the YAML; comments elsewhere stay.
- `wf-add` `Add a step` (agent, command gate, human gate; goes after the selected step, before the actions that end a run) and `Add a reviewer`.
- `wf-code` the `Files of .factory` tree with `M` / `A` / `D` and built-in files greyed, the editor (`Editor of <path>`) with its path and `N errors · N warnings · checked as you type` above it and each problem as a row under its line, `Problems in other files` with `<file>:<line>` (click jumps to the line), `Preview` following the cursor, `Revert this file`.
- `wf-new` the `New workflow` dialog (name validated, path preview, copy of default-build, bug-fix, build-e2e or minimal) and `New role` (name, `Change code` / `Only read`, harness, model, prompt from a copy or a short starter).
- `wf-remove` `Remove workflow` / `Remove role`, `Reset to built-in` for a repo copy of a built-in, `Discard` for what only the draft has, `Undo the removal`; disabled with the reason when a workflow still runs the role, `.factory/config.yaml` still names the workflow, or it is the platform's own.
- `wf-role` `Harness, model and budget` (each writes one line of the role), `System prompt`, `Edit the role file in the code view`.
- `wf-change` `Your change`: files with add / modify / delete, a note, `Save as change` in the header (enabled when the checks pass), `Discard changes`. `wf-saved` after a save. `wf-viewer` `Your role here does not include editing workflows and roles.`, everything disabled.

## How to get to it (user POV)

- `Workflows` in the sidebar, or the Cmd-K palette; `/projects/<prefix>/workflows`.
- A role's `Used by` and a workflow's `Roles` link to each other; `Open in the code view` under the flow.

## Driving it with browser.mjs

Preconditions: fresh launch and signed in (`../SKILL.md`). `frankie-verify launch` gives `verify/demo` a repository behind `scripts/fake-github.mjs` holding `.factory/config.yaml` (`workflows: {bug: quick-fix}`, plus the stages and Verify targets of `verify.md`, M20), the workflow `quick-fix` (role `coder`), the unused role `docs-writer` with its prompt. Add model providers first (`providers.md`; `POST /api/providers` with the admin token is fine for setup; prices come from the catalogs, so it needs the network) or models are not checked. `$GH` is `http://127.0.0.1:$(sed -n 's/^FAKE_GH_PORT=//p' "$STATE_DIR/state.env")`. A browser `goto` reloads the page and drops the draft: move between pages with links and radios while editing.

- **Visual edit.** `?workflow=default-build`; `click --role button --name "agent step implement"`; `expect --role heading --name implement`; `click --role option --name "Claude Opus 4.5"`; `expect --text "claude-code · Claude Opus 4.5"`. `click --role tab --name Code`; `expect --text "model: anthropic/claude-opus-4-5"` (same edit in the YAML, comments kept).
- **Diagnostic.** In the code view `fill --label "Editor of .factory/workflows/default-build.yaml" --value "<yaml with model: gemini/gemini-3.8-flsh>"`; `expect --text "cannot use provider"`; `click --role button --name "default-build.yaml:12"` scrolls to the underlined line. The problem shows as a row under line 12 (`.cm-dg-error`); `text --role region --name Problems` lists problems of the other files as `file:line message`.
- **New workflow.** `click --role button --name "New workflow"`; `fill --role textbox --name Name --value release-check`; `expect --text ".factory/workflows/release-check.yaml"`; `click --role radio --name "A copy of bug-fix"`; `click --role button --name "Create and edit"`; `expect --text "Passes the checks a run makes"`.
- **New role.** `New role`, name `scout`, `Create and edit`; `Your change` lists `add .factory/roles/scout.yaml` and `.factory/roles/prompts/scout.md`.
- **Save and merge.** `fill --label "Note for the reviewer"`; `click --role button --name "Save as change"`; `expect --text "Saved. Frankie opened change request #1"`. Side effects: `curl -s $GH/_control/repo` (branch `agent/vfy-32/...`, the pull request); `$S/frankie-verify sql "select key, status, labels from issues where 'config-change' = any(labels)"`. `curl -s -X POST $GH/_control/merge/<branch>` plays the merge queue; reload to see the new base.
- **Remove.** An unused repo role: `Remove role`, `expect --text "Removed in your change."`, `Your change` lists the two `delete` files; after save and merge `curl $GH/_control/repo` no longer has them. A role a merged workflow runs (change quick-fix to `docs-writer`, save, merge): `expect --role button --name "Remove role" --disabled`, `expect --text "quick-fix still runs it"`. A repo copy of a built-in (edit `coder`'s budget, save, merge): `Reset to built-in` marks both files `delete`. Server side: `POST /api/projects/vfy/workflows/validate` with `{"files":[{"path":".factory/workflows/quick-fix.yaml","content":"","delete":true}]}` answers `cannot be removed: bug issues still runs it`.
- **Viewer.** Sign in as a viewer (`auth.md`): `expect --text "Your role here does not include editing workflows and roles."`; no New buttons; validate and save answer 403.
- **Flows.** `$S/run-flows.sh --workflows` runs these recipes as scripted flows (next section).
- **Walk.** `/projects/vfy/workflows`, `?workflow=quick-fix&step=implement`, `?workflow=default-build&step=review`, `?workflow=quick-fix&view=code&file=.factory/workflows/quick-fix.yaml`, `?role=coder`, in both viewports and themes (`walk.mjs` needs `"auth"` in the paths file, not `storage`). `/api/models` is read on every load of the page.

## Scripted flows

`scripts/run-flows.sh --workflows` walks the editor on a fresh launch, in desktop and phone, light and dark (`../SKILL.md`, Scripted flows). It needs no other setup: it adds the model provider and resets the fake GitHub per run.

| Flow (`flows/`) | Covers |
|---|---|
| `workflows-edit-and-diagnose.json` | pick a model in the inspector, see it in the flow and the YAML in the code view, and back; a model no provider serves is listed in Problems on its line, underlined, and blocks `Save as change request`; fixing it clears both |
| `workflows-new-and-remove.json` | new workflow from a copy of bug-fix; new role (bad name refused, `Only read`); remove an unused repo role and undo; a role a workflow runs cannot be removed and the page names the workflow |
| `workflows-save-and-reset.json` | edit the built-in `coder`'s budget, save (`Saved. Frankie opened change request #1`, branch and pull request on the fake host), play the merge, reload, `Reset to built-in` marks both files, and a workflow `config.yaml` names cannot be removed |
| `workflows-member-repository.json` | link `verify/other` to vfy as a member, the Repository switcher lists the primary first, switching to the member puts `repo=` in the URL and says which `.factory/` and branch is edited, a role of the member saved opens its change request in the member (the primary's git gets nothing) and its issue names the member (`Repo:`) and starts, then is canceled so the repository can be unlinked, reload keeps the repository, an unlinked `?repo=` is refused, then unlink |

Still needs a person: CodeMirror touch input on a real phone (the flows type through Playwright in a phone-sized viewport, not a touch keyboard), and what happens after a save, which needs Temporal: the checks, the approval in the inbox and the real merge. The viewer's read-only page is not in a flow (it needs a second sign-in): use the Viewer recipe above.

## Gotchas

- The fake host is the only stand-in. Nothing runs the change after it is saved: there is no Temporal, so the `config-change` issue stays `ready` and its checks, the approval and the merge are not exercised; unit and workflow tests cover them.
- A save adds an issue (`vfy-32`...), so the board's issue count changes; start every other feature from a fresh launch.
- The page reads the base branch head only when it opens or refocuses: a merge that happens meanwhile shows after a reload, and a save then answers 409 `reload the page` if it touches a file that moved.
- A full-page screenshot can show the app shell stitched over the content; use viewport screenshots or the walk's.
- zsh does not split `$B`; wrap `browser.mjs` in a script.
