-- Verification scaffolding for the split of a story across repositories (M15.1,
-- D189, D198): verify/demo links a second repository, verify/mobile; vfy-30 is a
-- story naming both, whose planning run returned a split that waits in the
-- approvals inbox (the flows approve it) and vfy-31 is a story naming both that
-- nothing has split. Applied by `frankie-verify launch` after seed-plan.sql.
-- vfy-30 and vfy-31 point at issues 153 and 154 of scripts/fake-github.mjs (keep
-- the bodies in step); never run this against a real database.
BEGIN;

INSERT INTO repositories (id, connection_id, full_name, clone_url, base_branch)
SELECT '00000000-0000-7000-8000-000000000a30', r.connection_id, 'verify/mobile', replace(r.clone_url, 'verify/demo', 'verify/mobile'), 'main'
FROM repositories r WHERE r.full_name = 'verify/demo';

INSERT INTO project_repositories (project_id, repository_id, is_primary, position)
SELECT p.id, '00000000-0000-7000-8000-000000000a30', false, 1 FROM projects p WHERE p.key_prefix = 'vfy';

INSERT INTO issues (id, project_id, number, key, type, title, spec, acceptance_criteria, status, created_by, labels,
                    source_ref, source_updated_at, plan_proposal)
SELECT v.id::uuid, p.id, v.num, 'vfy-' || v.num, 'story', v.title, v.spec, '{}', 'draft', 'verify-seed', '{factory,story}',
       v.source_ref, TIMESTAMPTZ '2026-11-28 09:00:00+00', v.plan::jsonb
FROM projects p, (VALUES
  ('00000000-0000-7000-8000-000000000130', 30, 'Show a todo''s share link in the mobile app',
     E'A person who shares a todo can copy its link from the mobile app.\n\nThe link comes from `verify/demo` (the todo endpoint returns it) and is shown in `verify/mobile` (the todo screen).',
     'https://github.com/verify/demo/issues/153',
     '{"kind":"split","state":"proposed","run_id":"00000000-0000-7000-8000-000000002230","summary":"The link is made by the API and only shown by the app, so the app waits for the API release: the app moves to the version that returns it. I read nothing of verify/mobile beyond the story.","items":[
        {"id":"api","type":"task","title":"Return the share link from the todo endpoint","body":"Add `share_url` to the response of `GET /todos/{id}` for a shared todo.\n\nTouches `internal/todo/` and `internal/api/todos.go`.","repository":"verify/demo","contract":"`GET /todos/{id}` returns `share_url`, an absolute URL, only when the todo is shared."},
        {"id":"app","type":"task","title":"Show the share link on the todo screen","body":"Show a Copy link button on the todo screen when the todo has a share link.\n\nTouches `src/screens/Todo.tsx`.","repository":"verify/mobile","contract":"Reads `share_url` from `GET /todos/{id}` and shows the button only when it is present."}],
      "edges":[{"from":"api","to":"app","mode":"released"}]}'),
  ('00000000-0000-7000-8000-000000000131', 31, 'Mark a todo done from the mobile app',
     E'Marking a todo done in the mobile app updates it everywhere.\n\nChanges `verify/demo` (a `PATCH /todos/{id}` that takes `done`) and `verify/mobile` (the checkbox that calls it).',
     'https://github.com/verify/demo/issues/154', NULL)
) AS v(id, num, title, spec, source_ref, plan)
WHERE p.key_prefix = 'vfy';

-- The planning run behind vfy-30's proposal (the story keeps its status).
INSERT INTO runs (id, issue_id, workflow_snapshot, workflow_version, temporal_workflow_id, temporal_run_id, status, started_at, finished_at)
VALUES ('00000000-0000-7000-8000-000000002230', '00000000-0000-7000-8000-000000000130',
        '{"workflow":{"name":"plan","version":1,"steps":[{"id":"plan","agent":{"role":"planner","harness":"claude-code","model":"anthropic/claude-sonnet-5"}}]},"roles":{},"source":"built-in","baseSHA":"0000000000000000000000000000000000000001"}',
        'plan@1', 'plan-vfy-30', 'verify-run-plan-vfy-30', 'succeeded', now() - interval '12 minutes', now() - interval '8 minutes');

UPDATE projects SET next_issue_number = 32 WHERE key_prefix = 'vfy';

COMMIT;
