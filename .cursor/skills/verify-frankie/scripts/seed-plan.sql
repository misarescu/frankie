-- Verification scaffolding for the planner (M15, D178): the epic vfy-27, whose
-- planning run returned a breakdown that waits in the approvals inbox (the
-- flows approve it), vfy-28, an epic nothing has planned, and vfy-29, a second
-- breakdown (the flows send it back). Applied by `frankie-verify launch` after
-- seed-spec-edit.sql. vfy-27..vfy-29 point at issues 150..152 of
-- scripts/fake-github.mjs (keep the bodies in step); never run this against a
-- real database.
BEGIN;

INSERT INTO issues (id, project_id, number, key, type, title, spec, acceptance_criteria, status, created_by, labels,
                    source_ref, source_updated_at, plan_proposal)
SELECT v.id::uuid, p.id, v.num, 'vfy-' || v.num, 'epic', v.title, v.spec, '{}', 'draft', 'verify-seed', '{factory,epic}',
       v.source_ref, TIMESTAMPTZ '2026-11-28 09:00:00+00', v.plan::jsonb
FROM projects p, (VALUES
  ('00000000-0000-7000-8000-000000000127', 27, 'Share todo lists with a team',
     E'A person can invite teammates to a todo list and they all see the same todos.\n\nTouches `internal/todo/` and `web/src/lists/`.',
     'https://github.com/verify/demo/issues/150',
     '{"state":"proposed","run_id":"00000000-0000-7000-8000-000000002227","summary":"I read the epic as sharing a list with named teammates, not public links. I assumed members can edit every todo of a shared list and only the owner can remove it. The invite dialog waits for the endpoint, which waits for the table.","items":[
        {"id":"s1","type":"story","title":"Invite a teammate to a todo list","body":"A list owner invites a teammate by email; the teammate then sees the list.\n\nTouches `internal/todo/` and `web/src/lists/`."},
        {"id":"t1","type":"task","title":"Store list members","body":"Add a `list_members` table (list id, user id, role) and a store with add, remove and list.\n\nTouches `internal/todo/members.go`.","parent":"s1"},
        {"id":"t2","type":"task","title":"POST /lists/{id}/invites","body":"Add the endpoint that invites a teammate by email. Only the owner may call it; it answers 409 for a member already on the list.\n\nTouches `internal/api/invites.go`.","parent":"s1","blocked_by":["t1"]},
        {"id":"t3","type":"task","title":"Invite dialog on the list page","body":"A dialog on the list page with an email field, calling the invite endpoint and showing its refusal.\n\nTouches `web/src/lists/InviteDialog.tsx`.","parent":"s1","blocked_by":["t2"]},
        {"id":"t4","type":"task","title":"Document sharing in the README","body":"A short section on inviting teammates and what a member may do.","blocked_by":["s1"]}]}'),
  ('00000000-0000-7000-8000-000000000128', 28, 'Todo reminders by email',
     'Send a reminder email the morning a todo is due.',
     'https://github.com/verify/demo/issues/151', NULL),
  ('00000000-0000-7000-8000-000000000129', 29, 'Offline mode for the todo app',
     'The app keeps working without a network and syncs when it is back.',
     'https://github.com/verify/demo/issues/152',
     '{"state":"proposed","summary":"I planned a local cache first and the sync after it.","items":[
        {"id":"t1","type":"task","title":"Cache todos in IndexedDB","body":"Read and write todos through a local cache.\n\nTouches `web/src/cache/`."},
        {"id":"t2","type":"task","title":"Sync queued changes when back online","body":"Replay the queued writes in order and resolve conflicts by last write.\n\nTouches `web/src/sync/`.","blocked_by":["t1"]}]}')
) AS v(id, num, title, spec, source_ref, plan)
WHERE p.key_prefix = 'vfy';

-- The planning run behind vfy-27's proposal (the epic keeps its status).
INSERT INTO runs (id, issue_id, workflow_snapshot, workflow_version, temporal_workflow_id, temporal_run_id, status, started_at, finished_at)
VALUES ('00000000-0000-7000-8000-000000002227', '00000000-0000-7000-8000-000000000127',
        '{"workflow":{"name":"plan","version":1,"steps":[{"id":"plan","agent":{"role":"planner","harness":"claude-code","model":"anthropic/claude-sonnet-5"}}]},"roles":{},"source":"built-in","baseSHA":"0000000000000000000000000000000000000001"}',
        'plan@1', 'plan-vfy-27', 'verify-run-plan-vfy-27', 'succeeded', now() - interval '20 minutes', now() - interval '14 minutes');

UPDATE projects SET next_issue_number = 30 WHERE key_prefix = 'vfy';

COMMIT;
