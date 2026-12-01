-- +goose Up
-- create "agent_issues" table
CREATE TABLE "agent_issues" (
  "step_run_id" uuid NOT NULL,
  "request_id" text NOT NULL,
  "run_id" uuid NOT NULL,
  "issue_id" uuid NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("step_run_id", "request_id"),
  CONSTRAINT "agent_issues_issue_id_key" UNIQUE ("issue_id"),
  CONSTRAINT "agent_issues_issue_id_fkey" FOREIGN KEY ("issue_id") REFERENCES "issues" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "agent_issues_run_id_fkey" FOREIGN KEY ("run_id") REFERENCES "runs" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "agent_issues_step_run_id_fkey" FOREIGN KEY ("step_run_id") REFERENCES "step_runs" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION
);

-- +goose Down
-- reverse: create "agent_issues" table
DROP TABLE "agent_issues";
