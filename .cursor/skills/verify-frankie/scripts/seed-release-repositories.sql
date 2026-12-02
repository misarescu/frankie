-- Verification scaffolding for releases of a project of two repositories (M15.1,
-- D185, D186): release 0620 of verify/demo versioned both repositories and
-- deployed a stage of each (staging of verify/demo, store of verify/mobile);
-- release 0621 changed only verify/mobile, so the primary was not bumped.
-- Applied by `frankie-verify launch` after seed.sql. Never run this against a
-- real database.
BEGIN;

INSERT INTO releases (id, project_id, repo, sha, member_key, status, bump, notes, notes_source, version, provider_release_url, finished_at)
SELECT '00000000-0000-7000-8000-000000000620', p.id, 'verify/demo', 'a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0', 'verify/mobile@b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0',
       'succeeded', 'patch', E'- Fix search paging (vfy-7)', 'agent', 'v0.4.1', 'https://github.com/verify/demo/releases/tag/v0.4.1', now() - interval '30 minutes'
FROM projects p WHERE p.key_prefix = 'vfy';

INSERT INTO release_commits (release_id, repo, sha, position) VALUES
  ('00000000-0000-7000-8000-000000000620', 'verify/demo', 'a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0', 1),
  ('00000000-0000-7000-8000-000000000620', 'verify/mobile', 'b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0', 2);

INSERT INTO release_versions (release_id, repo, sha, position, bump, notes, notes_source, version, provider_release_url) VALUES
  ('00000000-0000-7000-8000-000000000620', 'verify/demo', 'a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0', 1, 'patch', E'- Fix search paging (vfy-7)', 'agent', 'v0.4.1',
   'https://github.com/verify/demo/releases/tag/v0.4.1'),
  ('00000000-0000-7000-8000-000000000620', 'verify/mobile', 'b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0', 2, 'minor', E'- Search opens the book on a tap (vfy-7)', 'agent', 'v0.2.0',
   'https://github.com/verify/mobile/releases/tag/v0.2.0');

INSERT INTO release_issues (release_id, issue_id, position)
SELECT '00000000-0000-7000-8000-000000000620', i.id, 1 FROM issues i JOIN projects p ON p.id = i.project_id WHERE p.key_prefix = 'vfy' AND i.key = 'vfy-7';

INSERT INTO deployments (id, release_id, stage, driver, repo, status, verification, started_at, finished_at) VALUES
  ('00000000-0000-7000-8000-000000000720', '00000000-0000-7000-8000-000000000620', 'staging', 'flux', 'verify/demo', 'succeeded',
   '{"passed":true,"summary":"12 of 12 requests passed"}', now() - interval '45 minutes', now() - interval '40 minutes'),
  ('00000000-0000-7000-8000-000000000721', '00000000-0000-7000-8000-000000000620', 'store', 'github-releases', 'verify/mobile', 'succeeded',
   '{"passed":true,"summary":"not verified"}', now() - interval '39 minutes', now() - interval '35 minutes');

INSERT INTO releases (id, project_id, repo, sha, member_key, status, bump, notes, notes_source, finished_at)
SELECT '00000000-0000-7000-8000-000000000621', p.id, 'verify/demo', 'a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0', 'verify/mobile@c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0',
       'succeeded', '', '', '', now() - interval '10 minutes'
FROM projects p WHERE p.key_prefix = 'vfy';

INSERT INTO release_commits (release_id, repo, sha, position) VALUES
  ('00000000-0000-7000-8000-000000000621', 'verify/demo', 'a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0', 1),
  ('00000000-0000-7000-8000-000000000621', 'verify/mobile', 'c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0', 2);

INSERT INTO release_versions (release_id, repo, sha, position, bump, notes, notes_source, version, provider_release_url) VALUES
  ('00000000-0000-7000-8000-000000000621', 'verify/mobile', 'c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0', 2, 'patch', E'- Fix the crash on launch', 'fallback', 'v0.2.1',
   'https://github.com/verify/mobile/releases/tag/v0.2.1');

INSERT INTO deployments (id, release_id, stage, driver, repo, status, started_at, finished_at) VALUES
  ('00000000-0000-7000-8000-000000000722', '00000000-0000-7000-8000-000000000621', 'store', 'github-releases', 'verify/mobile', 'succeeded',
   now() - interval '14 minutes', now() - interval '11 minutes');

UPDATE releases SET created_at = finished_at - interval '15 minutes'
WHERE id IN ('00000000-0000-7000-8000-000000000620', '00000000-0000-7000-8000-000000000621');

COMMIT;
