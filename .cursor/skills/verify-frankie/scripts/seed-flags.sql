-- Verification scaffolding for feature flags (M13, D159): three flags of
-- verify/demo, named by vfy-7, vfy-9 and vfy-10, applied by `frankie-verify
-- launch` after seed.sql. The project's flags.enabled stays off, so starting
-- the other seeded issues is not refused; verify/other has no flags. Never run
-- this against a real database.
BEGIN;

UPDATE issues SET flag_name = 'new-search' WHERE key = 'vfy-7';
UPDATE issues SET flag_name = 'shelf-v2' WHERE key = 'vfy-9';
UPDATE issues SET flag_name = 'dark-mode' WHERE key = 'vfy-10';

INSERT INTO flags (id, project_id, key, issue_id, state, percentage, at_full_since, held_reason, created_at, updated_at)
SELECT v.id::uuid, p.id, v.key, i.id, v.state, v.percentage, v.at_full_since, v.held_reason, now() - v.age, now() - v.age
FROM projects p
JOIN (VALUES
  ('00000000-0000-7000-8000-000000000f01', 'new-search', 'vfy-7', 'percentage', 25, NULL::timestamptz, '', interval '2 days'),
  ('00000000-0000-7000-8000-000000000f02', 'shelf-v2', 'vfy-9', 'full', 0, now() - interval '3 days', '', interval '20 days'),
  ('00000000-0000-7000-8000-000000000f03', 'dark-mode', 'vfy-10', 'internal', 0, NULL, 'the test pool step was rejected: accessibility review is open', interval '5 days')
) AS v(id, key, issue_key, state, percentage, at_full_since, held_reason, age) ON true
JOIN issues i ON i.project_id = p.id AND i.key = v.issue_key
WHERE p.key_prefix = 'vfy';

COMMIT;
