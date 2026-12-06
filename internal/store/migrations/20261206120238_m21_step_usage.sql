-- +goose Up
-- modify "step_runs" table
ALTER TABLE "step_runs" ADD CONSTRAINT "step_runs_cpu_seconds_check" CHECK (cpu_seconds >= (0)::double precision), ADD CONSTRAINT "step_runs_peak_cpu_millicores_check" CHECK (peak_cpu_millicores >= 0), ADD CONSTRAINT "step_runs_peak_memory_bytes_check" CHECK (peak_memory_bytes >= 0), ADD COLUMN "role" text NULL, ADD COLUMN "peak_memory_bytes" bigint NULL, ADD COLUMN "cpu_seconds" double precision NULL, ADD COLUMN "peak_cpu_millicores" integer NULL, ADD COLUMN "pod_created_at" timestamptz NULL, ADD COLUMN "pod_scheduled_at" timestamptz NULL, ADD COLUMN "pod_ready_at" timestamptz NULL, ADD COLUMN "first_output_at" timestamptz NULL;

-- +goose Down
-- reverse: modify "step_runs" table
ALTER TABLE "step_runs" DROP COLUMN "first_output_at", DROP COLUMN "pod_ready_at", DROP COLUMN "pod_scheduled_at", DROP COLUMN "pod_created_at", DROP COLUMN "peak_cpu_millicores", DROP COLUMN "cpu_seconds", DROP COLUMN "peak_memory_bytes", DROP COLUMN "role", DROP CONSTRAINT "step_runs_peak_memory_bytes_check", DROP CONSTRAINT "step_runs_peak_cpu_millicores_check", DROP CONSTRAINT "step_runs_cpu_seconds_check";
