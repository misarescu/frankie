-- +goose Up
-- modify "gate_results" table
ALTER TABLE "gate_results" DROP CONSTRAINT "gate_results_gate_type_check", ADD CONSTRAINT "gate_results_gate_type_check" CHECK (gate_type = ANY (ARRAY['command'::text, 'agent-verdict'::text, 'human'::text, 'provider-checks'::text, 'preserve'::text, 'preview'::text, 'tests-unchanged'::text]));
-- modify "issues" table
ALTER TABLE "issues" DROP CONSTRAINT "issues_status_check", ADD CONSTRAINT "issues_status_check" CHECK (status = ANY (ARRAY['draft'::text, 'refining'::text, 'ready'::text, 'running'::text, 'awaiting_human'::text, 'queued'::text, 'merged'::text, 'released'::text, 'done'::text, 'failed'::text, 'canceled'::text]));

-- +goose Down
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP CONSTRAINT "issues_status_check", ADD CONSTRAINT "issues_status_check" CHECK (status = ANY (ARRAY['draft'::text, 'refining'::text, 'ready'::text, 'running'::text, 'awaiting_human'::text, 'queued'::text, 'merged'::text, 'released'::text, 'failed'::text, 'canceled'::text]));
-- reverse: modify "gate_results" table
ALTER TABLE "gate_results" DROP CONSTRAINT "gate_results_gate_type_check", ADD CONSTRAINT "gate_results_gate_type_check" CHECK (gate_type = ANY (ARRAY['command'::text, 'agent-verdict'::text, 'human'::text, 'provider-checks'::text, 'preserve'::text, 'preview'::text]));
