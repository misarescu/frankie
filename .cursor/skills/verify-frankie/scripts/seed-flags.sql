-- Verification scaffolding for feature flags (M13, D159, D161): three flags of
-- verify/demo, named by vfy-7, vfy-9 and vfy-10, each with the rollout stage it
-- was introduced at, and the rollout of new-search waiting at a human gate;
-- applied by `frankie-verify launch` after seed.sql. The project's flags.enabled stays off, so starting
-- the other seeded issues is not refused; verify/other has no flags. Never run
-- this against a real database.
BEGIN;

UPDATE issues SET flag_name = 'new-search' WHERE key = 'vfy-7';
UPDATE issues SET flag_name = 'shelf-v2' WHERE key = 'vfy-9';
UPDATE issues SET flag_name = 'dark-mode' WHERE key = 'vfy-10';

INSERT INTO flags (id, project_id, key, issue_id, release_id, state, percentage, at_full_since, held_reason, stage, created_at, updated_at)
SELECT v.id::uuid, p.id, v.key, i.id, '00000000-0000-7000-8000-000000000601', v.state, v.percentage, v.at_full_since, v.held_reason,
       '{"Name":"rollout","Driver":"flagd","Progressive":true,"Rollback":true,"Steps":[{"name":"internal"},{"name":"test-pool","gate":"none"},{"name":"percentage","percentage":25},{"name":"full"}]}'::jsonb,
       now() - v.age, now() - v.age
FROM projects p
JOIN (VALUES
  ('00000000-0000-7000-8000-000000000f01', 'new-search', 'vfy-7', 'test_pool', 0, NULL::timestamptz, '', interval '2 days'),
  ('00000000-0000-7000-8000-000000000f02', 'shelf-v2', 'vfy-9', 'full', 0, now() - interval '3 days', '', interval '20 days'),
  ('00000000-0000-7000-8000-000000000f03', 'dark-mode', 'vfy-10', 'internal', 0, NULL, 'the test pool step was rejected: accessibility review is open', interval '5 days')
) AS v(id, key, issue_key, state, percentage, at_full_since, held_reason, age) ON true
JOIN issues i ON i.project_id = p.id AND i.key = v.issue_key
WHERE p.key_prefix = 'vfy';

-- shelf-v2 stayed at full past the cleanup days: its "Remove flag shelf-v2"
-- issue is opened on the provider and not yet synced (D163).
UPDATE flags SET cleanup_issue_ref = 'https://github.com/verify/demo/issues/104' WHERE id = '00000000-0000-7000-8000-000000000f02';

-- The rollout of new-search waits for a person to approve the step to 25% of users.
INSERT INTO runs (id, flag_id, workflow_snapshot, workflow_version, temporal_workflow_id, temporal_run_id, status, started_at)
VALUES ('00000000-0000-7000-8000-000000000f51', '00000000-0000-7000-8000-000000000f01', '{}', 'flag-rollout', 'flag/vfy/new-search', 'verify-flag-new-search', 'running', now() - interval '2 hours');

INSERT INTO step_runs (id, run_id, step_id, attempt, kind, status, started_at)
VALUES ('00000000-0000-7000-8000-000000000f61', '00000000-0000-7000-8000-000000000f51', 'percentage-25', 1, 'gate', 'running', now() - interval '2 hours');

INSERT INTO approvals (id, step_run_id, run_id, reason, commit_sha, status, can_request_changes, expires_at)
VALUES ('00000000-0000-7000-8000-000000000f71', '00000000-0000-7000-8000-000000000f61', '00000000-0000-7000-8000-000000000f51',
        E'Roll flag `new-search` out to 25% of users.\n\nThe flag keeps vfy-7: Project skeleton, released in 1234567 behind it. It is shown to the internal users and the test pool now. Approve to show it to 25% of all users, besides the internal users and the test pool, or reject to hold the rollout here: the flag stays where it is and a member can resume it from the project''s Flags page.',
        '1234567890abcdef1234567890abcdef12345678', 'pending', false, now() + interval '70 hours');

COMMIT;
