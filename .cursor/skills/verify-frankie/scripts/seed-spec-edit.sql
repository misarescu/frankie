-- Verification scaffolding for editing a spec on the issue page (M12, D153,
-- D157): issues vfy-23..vfy-26, applied by `frankie-verify launch` after
-- seed.sql. vfy-23..vfy-25 point at the issues scripts/fake-github.mjs serves
-- (keep the bodies in step); never run this against a real database.
BEGIN;

INSERT INTO issues (id, project_id, number, key, type, title, spec, acceptance_criteria, status, created_by, labels,
                    source_ref, source_updated_at, spec_approved_at, spec_approved_by)
SELECT v.id::uuid, p.id, v.num, 'vfy-' || v.num, 'task', v.title, v.spec, '{}', v.status, 'verify-seed', '{factory}',
       v.source_ref, v.source_updated_at, v.approved_at, v.approved_by
FROM projects p, (VALUES
  ('00000000-0000-7000-8000-000000000123', 23, 'Filter todos by tag', E'Users can filter the todo list by tag.\n\nTouches `internal/todo/list.go`.', 'draft',
     'https://github.com/verify/demo/issues/101', TIMESTAMPTZ '2026-11-28 09:00:00+00', NULL::timestamptz, NULL),
  ('00000000-0000-7000-8000-000000000124', 24, 'Export todos as CSV', 'Add GET /todos.csv returning every todo as CSV.', 'draft',
     'https://github.com/verify/demo/issues/102', TIMESTAMPTZ '2026-11-28 09:00:00+00', NULL, NULL),
  ('00000000-0000-7000-8000-000000000125', 25, 'Soft-delete todos', 'Deleting a todo marks it deleted instead of removing the row.', 'ready',
     'https://github.com/verify/demo/issues/103', NULL, now() - interval '1 day', 'verify-seed'),
  ('00000000-0000-7000-8000-000000000126', 26, 'Rate-limit the todo API', 'Limit each client to 60 requests a minute.', 'refining',
     NULL, NULL, NULL, NULL)
) AS v(id, num, title, spec, status, source_ref, source_updated_at, approved_at, approved_by)
WHERE p.key_prefix = 'vfy';

UPDATE projects SET next_issue_number = 27 WHERE key_prefix = 'vfy';

COMMIT;
