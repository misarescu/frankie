# Planner

(M15, D178) The `planner` role breaks an epic into stories and tasks with blockers. The proposal waits in the approvals inbox (`/approvals?kind=plan`) as an inline tree: a member edits titles, descriptions, blockers and flags, removes items, then approves (the issues are written to the project's git host as drafts, parents and blockers first) or sends it back with feedback. A viewer sees it read-only. An epic's page has `Plan` (`Plan again` after a run or a rejection) and the board has `Plan from idea`, which writes the idea as an epic and plans it.

This instance has no Temporal, so starting the planner answers `planning needs Temporal` (503): `Plan` and `Plan from idea` show that refusal and write nothing; **starting the planner and its run are not verified here**. Everything after the planner returned is: `scripts/seed-plan.sql` seeds the epics `vfy-27` (proposal with a story, three tasks and a loose task, blockers t2 -> t1, t3 -> t2, t4 -> s1; its succeeded planning run `…2227`), `vfy-28` (no plan) and `vfy-29` (a two-task proposal), pointing at issues 150..152 of the fake GitHub.

## Sub-features

- `plan-card` the inbox card: counts (`1 story, 4 tasks, 3 blockers`), the planner's note, the tree (stories with their tasks nested), per item a title field and `Edit description, blockers and flag` (description, flag when the project uses flags, `Waits for` checkboxes that leave out what would make a cycle), `Remove <id>` (a story takes its tasks), `Approve and write N issues`, `Save changes` (once edited), `Send back with feedback` (needs feedback) and `Open <key>`.
- `plan-approve` approving saves unsaved edits, then writes the items through `issuewrite.Writer`; the card leaves the inbox and the epic's `Issues` tab lists the new drafts with their blockers. Side effects: `curl $FAKE_GH/_control/state` (parent, `blockedBy`, type labels), `frankie-verify sql "select key, status, parent_id is not null from issues where created_by = 'verifier'"`.
- `plan-reject` sending back keeps the proposal as `rejected` with the feedback and the person; the epic's page shows `The plan was sent back` and `Plan again`. Without Temporal the planner does not start again (the toast says so).
- `plan-banners` on the epic's page: `A plan waits for approval` (counts, note, `Open in Approvals`) and no `Plan` button while it waits; `The planner is breaking this epic down` only while a plan run is active (not seedable here).
- `plan-viewer` a viewer sees `Viewer role is read-only; ask a member or admin to decide this plan.`, no edit controls and no `Plan`.

## Driving it

Flows (run in this order from a fresh launch, since approving and sending back change the seed): `scripts/run-flows.sh flows/planner-view.json flows/planner-approve.json flows/planner-reject.json`. `planner-view` is read-only and runs in every viewport and theme (it edits locally and does not save); the other two are desktop light. The viewer check is manual: create a viewer with `POST $API/api/users`, sign in as them and open `/approvals?kind=plan`.
