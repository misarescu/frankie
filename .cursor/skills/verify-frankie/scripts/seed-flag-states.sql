-- Verification scaffolding for a release verified in both flag states (M13,
-- D162): release 0610 of verify/demo shipped vfy-7 (flag new-search), passed
-- staging with the flags off and failed it with the flags on, and was rolled
-- back. Applied by `frankie-verify launch` after seed.sql. Never run this
-- against a real database.
BEGIN;

INSERT INTO releases (id, project_id, repo, sha, status, reason, bump, notes, notes_source, finished_at)
SELECT '00000000-0000-7000-8000-000000000610', p.id, 'verify/demo', 'd1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1', 'rolled_back',
       'staging: verification failed with the flags on: 1 of 14 requests failed', 'minor', E'## v0.3.0\n\n- New search (vfy-7)', 'agent', now() - interval '200 minutes'
FROM projects p WHERE p.key_prefix = 'vfy';

INSERT INTO release_issues (release_id, issue_id, position)
SELECT '00000000-0000-7000-8000-000000000610', i.id, 1 FROM issues i JOIN projects p ON p.id = i.project_id WHERE p.key_prefix = 'vfy' AND i.key = 'vfy-7';

INSERT INTO deployments (id, release_id, stage, driver, status, reason, verification, flag_verifications, started_at, finished_at) VALUES
  ('00000000-0000-7000-8000-000000000710', '00000000-0000-7000-8000-000000000610', 'staging', 'flux', 'rolled_back',
   'staging: verification failed with the flags on: 1 of 14 requests failed; rolled back to v0.2.0',
   '{"passed":false,"summary":"1 of 14 requests failed","flag_state":"on","failures":[{"test":"search/new-search ranks by title","issueKeys":["vfy-7"],"message":"expected the new ranking"}]}',
   '[{"passed":true,"summary":"13 requests passed","flag_state":"off"},{"passed":false,"summary":"1 of 14 requests failed","flag_state":"on","failures":[{"test":"search/new-search ranks by title","issueKeys":["vfy-7"],"message":"expected the new ranking"}]}]',
   now() - interval '215 minutes', now() - interval '200 minutes');

COMMIT;
