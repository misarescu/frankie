-- Verification scaffolding for preview environments (M20.1, D264): five previews
-- of verify/demo's change requests: vfy-11 ready (two entry points), vfy-17
-- failed, vfy-19 and vfy-20 queued, and vfy-15 removed after its change request
-- merged; applied by `frankie-verify launch` after seed.sql. Never run this
-- against a real database.
BEGIN;

INSERT INTO previews (id, project_id, key, anchor_repo, anchor_number, run_id, status, desired, deployed, entries, error, remove_reason,
                      last_push_at, expires_at, queued_at, removed_at)
SELECT v.id::uuid, p.id, v.key, 'verify/demo', v.number, v.run_id::uuid, v.status, v.desired::jsonb, v.deployed::jsonb, v.entries::jsonb, v.error, v.remove_reason,
       now() - v.pushed, now() + v.ttl, v.queued_at, v.removed_at
FROM projects p
JOIN (VALUES
  ('00000000-0000-7000-8000-000000001001', 'vfy-11', 11, '00000000-0000-7000-8000-000000002111', 'ready',
   '[{"repo":"verify/demo","number":11,"sha":"5d6e7f8000000000000000000000000000000000","role":"entry"},{"repo":"verify/api","sha":"1a2b3c4000000000000000000000000000000000","role":"deployed","base":true}]',
   '[{"repo":"verify/demo","number":11,"sha":"5d6e7f8000000000000000000000000000000000","role":"entry"},{"repo":"verify/api","sha":"1a2b3c4000000000000000000000000000000000","role":"deployed","base":true}]',
   '[{"name":"app","repo":"verify/demo","host":"vfy-11.xmischu.org","upstream":"http://demo.internal/pr-11"},{"name":"admin","repo":"verify/demo","host":"vfy-11-admin.xmischu.org","upstream":"http://demo.internal/pr-11/admin"}]',
   '', NULL, interval '5 hours', interval '67 hours', NULL::timestamptz, NULL::timestamptz),
  ('00000000-0000-7000-8000-000000001002', 'vfy-17', 17, '00000000-0000-7000-8000-000000002117', 'failed',
   '[{"repo":"verify/demo","number":17,"sha":"ee55ff6000000000000000000000000000000000","role":"entry"}]', '[]',
   '[{"name":"app","repo":"verify/demo","host":"vfy-17.xmischu.org","upstream":"http://demo.internal/pr-17"}]',
   'the driver did not become ready within 10m: image pull backoff', NULL, interval '2 days', interval '22 hours', NULL, NULL),
  ('00000000-0000-7000-8000-000000001003', 'vfy-19', 19, '00000000-0000-7000-8000-000000002119', 'queued',
   '[{"repo":"verify/demo","number":19,"sha":"aa11bb2000000000000000000000000000000000","role":"entry"}]', '[]',
   '[{"name":"app","repo":"verify/demo","host":"vfy-19.xmischu.org","upstream":"http://demo.internal/pr-19"}]',
   '', NULL, interval '30 minutes', interval '71 hours', now() - interval '25 minutes', NULL),
  ('00000000-0000-7000-8000-000000001004', 'vfy-20', 20, '00000000-0000-7000-8000-000000002120', 'queued',
   '[{"repo":"verify/demo","number":20,"sha":"cc33dd4000000000000000000000000000000000","role":"entry"}]', '[]',
   '[{"name":"app","repo":"verify/demo","host":"vfy-20.xmischu.org","upstream":"http://demo.internal/pr-20"}]',
   '', NULL, interval '10 minutes', interval '71 hours', now() - interval '8 minutes', NULL),
  ('00000000-0000-7000-8000-000000001005', 'vfy-15', 15, '00000000-0000-7000-8000-000000002115', 'removed',
   '[{"repo":"verify/demo","number":15,"sha":"cc33dd4000000000000000000000000000000000","role":"entry"}]', '[]',
   '[{"name":"app","repo":"verify/demo","host":"vfy-15.xmischu.org","upstream":"http://demo.internal/pr-15"}]',
   '', 'merged', interval '3 days', interval '0', NULL, now() - interval '1 day')
) AS v(id, key, number, run_id, status, desired, deployed, entries, error, remove_reason, pushed, ttl, queued_at, removed_at) ON true
WHERE p.key_prefix = 'vfy';

COMMIT;
