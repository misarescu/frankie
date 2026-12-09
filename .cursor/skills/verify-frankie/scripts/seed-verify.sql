-- Verify runs for verify-frankie (M20, D217, D252, D286): the project `vfy` has
-- the three targets of fake-github.mjs's `.factory/config.yaml` (staging, api,
-- prod-smoke) and its feature map. Rows: ...0aNN a Verify run, ...0bNN a piece
-- of its evidence, ...0cNN a finding it filed or a proof it recorded, ...0dNN
-- its agent run, ...0eNN a step of that run, ...0fNN a credential. Applied by
-- `frankie-verify launch` after seed.sql; the control plane runs without
-- Temporal here, so nothing advances them. The two evidence rows' bytes are
-- the fixtures in ../features/fixtures, which walks serve through a file mock
-- until the object store's endpoint (D252, PR C2) exists. Never run this
-- against a real database.
BEGIN;

-- ...0a01: staging after release fedcba9 (the one waiting at the production
-- gate), failed with two findings and one thing it could not cover.
-- ...0a02: staging on its schedule yesterday, passed.
-- ...0a03: api, started by a person, running now.
-- ...0a04: prod-smoke on its schedule, inconclusive.
-- ...0a05: api on its schedule, errored.
INSERT INTO verify_runs (id, project_id, target, trigger, release_id, map_sha, status, summary, report, budget_usd, requested_by, created_at, started_at, finished_at)
SELECT v.id::uuid, p.id, v.target, v.trigger, v.release::uuid, v.map_sha, v.status, v.summary, v.report::jsonb, v.budget, v.req,
       now() - v.age::interval, now() - v.age::interval + interval '20 seconds', CASE WHEN v.done_after IS NULL THEN NULL ELSE now() - v.age::interval + v.done_after::interval END
FROM projects p, (VALUES
  ('00000000-0000-7000-8000-000000000a01', 'staging', 'release', '00000000-0000-7000-8000-000000000602', 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678', 'failed',
   'Search shows nothing for a known title and a shelf cover overlaps its title; sign in works.',
   '{"journeys":[
      {"feature":"login","journey":"Sign in with the admin password and sign out","status":"passed","notes":"Signed in as admin; the shelf page loaded."},
      {"feature":"search","journey":"Find a book by title","status":"failed","notes":"The search for Dune returned no results."},
      {"feature":"shelves","journey":"Add a shelf, rename it, put a book on it","status":"failed","notes":"The cover covers the title of the second book."}],
     "findings":[
      {"fingerprint":"search-known-title-empty","title":"Search finds nothing for a title on the shelf","feature":"search","journey":"Find a book by title",
       "steps":["Open the home page","Type Dune in the search box","Press Enter"],"expected":"The book Dune is in the results.","actual":"The page says No books found, though Dune is on the Currently reading shelf.",
       "evidence":["00000000-0000-7000-8000-000000000b01"],"severity":"high"},
      {"fingerprint":"shelf-cover-overlaps-title","title":"A book cover overlaps its title on a shelf","feature":"shelves","journey":"Add a shelf, rename it, put a book on it",
       "steps":["Open Currently reading","Look at the second book"],"expected":"The title sits under the cover.","actual":"The cover is taller than its card and hides the first line of the title.",
       "evidence":["00000000-0000-7000-8000-000000000b02"],"severity":"low"}],
     "uncovered":[{"feature":"shelves","reason":"Deleting a shelf asks for a confirmation the verifier could not dismiss in the page it was shown."}],
     "summary":"Search shows nothing for a known title and a shelf cover overlaps its title; sign in works."}',
   3.0, '', '40 minutes', '3 minutes'),
  ('00000000-0000-7000-8000-000000000a02', 'staging', 'schedule', NULL, 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678', 'passed',
   'Sign in, search and shelves all worked.',
   '{"journeys":[
      {"feature":"login","journey":"Sign in with the admin password and sign out","status":"passed"},
      {"feature":"search","journey":"Find a book by title","status":"passed"},
      {"feature":"shelves","journey":"Add a shelf, rename it, put a book on it","status":"passed"}],
     "findings":[],"uncovered":[],"summary":"Sign in, search and shelves all worked."}',
   3.0, '', '22 hours', '4 minutes'),
  ('00000000-0000-7000-8000-000000000a03', 'api', 'on-demand', NULL, 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678', 'running',
   '', NULL, 3.0, 'admin', '3 minutes', NULL),
  ('00000000-0000-7000-8000-000000000a04', 'prod-smoke', 'schedule', NULL, 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678', 'inconclusive',
   'The home page loaded; sign in was not tried, the target has no credentials.',
   '{"journeys":[
      {"feature":"login","journey":"Sign in with the admin password and sign out","status":"inconclusive","notes":"ADMIN_PASSWORD is not set for this target."}],
     "findings":[],"uncovered":[{"feature":"search","reason":"Search needs a signed-in session."},{"feature":"shelves","reason":"Shelves need a signed-in session."}],
     "summary":"The home page loaded; sign in was not tried, the target has no credentials."}',
   3.0, '', '3 days', '2 minutes'),
  ('00000000-0000-7000-8000-000000000a05', 'api', 'schedule', NULL, '', 'error',
   'The run ended before it had a report: the verifier session lost its sandbox.', NULL, 3.0, '', '2 days', '1 minute')
) AS v(id, target, trigger, release, map_sha, status, summary, report, budget, req, age, done_after)
WHERE p.key_prefix = 'vfy';

-- The agent run of each Verify run, and what its session spent.
INSERT INTO runs (id, verify_run_id, workflow_snapshot, workflow_version, temporal_workflow_id, temporal_run_id, status, started_at, finished_at)
VALUES
  ('00000000-0000-7000-8000-000000000d01', '00000000-0000-7000-8000-000000000a01', '{}', 'verify', 'verify/vfy/staging/a01', 'verify-run-a01', 'succeeded', now() - interval '40 minutes', now() - interval '37 minutes'),
  ('00000000-0000-7000-8000-000000000d02', '00000000-0000-7000-8000-000000000a02', '{}', 'verify', 'verify/vfy/staging/a02', 'verify-run-a02', 'succeeded', now() - interval '22 hours', now() - interval '21 hours 56 minutes'),
  ('00000000-0000-7000-8000-000000000d03', '00000000-0000-7000-8000-000000000a03', '{}', 'verify', 'verify/vfy/api/a03', 'verify-run-a03', 'running', now() - interval '3 minutes', NULL),
  ('00000000-0000-7000-8000-000000000d04', '00000000-0000-7000-8000-000000000a04', '{}', 'verify', 'verify/vfy/prod-smoke/a04', 'verify-run-a04', 'succeeded', now() - interval '3 days', now() - interval '3 days' + interval '2 minutes'),
  ('00000000-0000-7000-8000-000000000d05', '00000000-0000-7000-8000-000000000a05', '{}', 'verify', 'verify/vfy/api/a05', 'verify-run-a05', 'failed', now() - interval '2 days', now() - interval '2 days' + interval '1 minute');

INSERT INTO step_runs (id, run_id, step_id, attempt, kind, status, cost_usd, input_tokens, output_tokens, started_at, finished_at)
VALUES
  ('00000000-0000-7000-8000-000000000e01', '00000000-0000-7000-8000-000000000d01', 'verify', 1, 'agent', 'succeeded', 1.4200, 210000, 18400, now() - interval '40 minutes', now() - interval '37 minutes'),
  ('00000000-0000-7000-8000-000000000e02', '00000000-0000-7000-8000-000000000d02', 'verify', 1, 'agent', 'succeeded', 0.9100, 140000, 9100, now() - interval '22 hours', now() - interval '21 hours 56 minutes'),
  ('00000000-0000-7000-8000-000000000e03', '00000000-0000-7000-8000-000000000d03', 'verify', 1, 'agent', 'running', 0.2300, 38000, 2100, now() - interval '3 minutes', NULL),
  ('00000000-0000-7000-8000-000000000e04', '00000000-0000-7000-8000-000000000d04', 'verify', 1, 'agent', 'succeeded', 0.1800, 26000, 1700, now() - interval '3 days', now() - interval '3 days' + interval '2 minutes'),
  ('00000000-0000-7000-8000-000000000e05', '00000000-0000-7000-8000-000000000d05', 'verify', 1, 'agent', 'failed', 0.0400, 6000, 200, now() - interval '2 days', now() - interval '2 days' + interval '1 minute');

-- Evidence of the failed staging run: the screenshots of make-evidence.mjs, a
-- response and a log nobody cites.
INSERT INTO verify_evidence (id, verify_run_id, object_key, kind, content_type, size_bytes, caption)
VALUES
  ('00000000-0000-7000-8000-000000000b01', '00000000-0000-7000-8000-000000000a01', 'verify/a01/search-empty.png', 'screenshot', 'image/png', 18422, 'The results page for "dune": No books found.'),
  ('00000000-0000-7000-8000-000000000b02', '00000000-0000-7000-8000-000000000a01', 'verify/a01/shelf-overlap.png', 'screenshot', 'image/png', 21310, 'Currently reading: the cover of the second book hides its title.'),
  ('00000000-0000-7000-8000-000000000b03', '00000000-0000-7000-8000-000000000a01', 'verify/a01/search-response.json', 'response', 'application/json', 212, 'GET /api/books?q=dune answered an empty list.'),
  ('00000000-0000-7000-8000-000000000b04', '00000000-0000-7000-8000-000000000a01', 'verify/a01/console.log', 'log', 'text/plain', 1840, 'The browser console during the search.');

-- What the failed run did with its findings: opened one issue, commented on the
-- open issue a person filed earlier.
INSERT INTO verify_findings (id, verify_run_id, fingerprint, title, action, issue_id, issue_ref)
VALUES
  ('00000000-0000-7000-8000-000000000c01', '00000000-0000-7000-8000-000000000a01', 'search-known-title-empty', 'Search finds nothing for a title on the shelf', 'opened',
   '00000000-0000-7000-8000-000000000112', 'vfy-12'),
  ('00000000-0000-7000-8000-000000000c02', '00000000-0000-7000-8000-000000000a01', 'shelf-cover-overlaps-title', 'A book cover overlaps its title on a shelf', 'commented',
   NULL, 'misarescu/frankie-dummy#41');

-- The proofs the staging runs recorded (D286): run ...0a01, after release
-- fedcba9, proved vfy-7 on the stage with the steps it walked and the evidence
-- that shows it; run ...0a02, a check on staging's schedule, proved vfy-7 in
-- the release v0.1.0. A release row reads "N of M verified" from these, and
-- the issue's page shows its newest proof.
INSERT INTO verify_run_changes (id, verify_run_id, release_id, issue_id, status, notes, steps, evidence_ids, created_at)
VALUES
  ('00000000-0000-7000-8000-000000000c10', '00000000-0000-7000-8000-000000000a01', '00000000-0000-7000-8000-000000000602',
   '00000000-0000-7000-8000-000000000107', 'verified', 'Signed in as admin and opened the skeleton pages; the home page loaded.',
   '["open /","sign in as admin","open /healthz"]'::jsonb, '{00000000-0000-7000-8000-000000000b01,00000000-0000-7000-8000-000000000b02}'::uuid[], now() - interval '38 minutes'),
  ('00000000-0000-7000-8000-000000000c11', '00000000-0000-7000-8000-000000000a02', '00000000-0000-7000-8000-000000000601',
   '00000000-0000-7000-8000-000000000107', 'verified', 'Signed in and the shelf loaded.',
   '["open /","sign in as admin","open the shelf"]'::jsonb, '{}'::uuid[], now() - interval '21 hours 56 minutes');

-- Credentials of two targets: staging has its password, prod-smoke none. The
-- sealed bytes are a stand-in; only the hint is ever read back.
INSERT INTO verify_credentials (id, project_id, target, name, secret_sealed, secret_hint, created_by, updated_by, created_at, updated_at)
SELECT v.id::uuid, p.id, v.target, v.name, '\x00'::bytea, v.hint, 'admin', 'admin', now() - v.age::interval, now() - v.age::interval
FROM projects p, (VALUES
  ('00000000-0000-7000-8000-000000000f01', 'staging', 'ADMIN_PASSWORD', '…9c4e', '9 days'),
  ('00000000-0000-7000-8000-000000000f02', 'staging', 'API_TOKEN', '…71ab', '2 days'),
  ('00000000-0000-7000-8000-000000000f03', 'api', 'API_TOKEN', '…03de', '2 days')
) AS v(id, target, name, hint, age)
WHERE p.key_prefix = 'vfy';

COMMIT;
