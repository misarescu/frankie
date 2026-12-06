-- name: CreateIssue :one
INSERT INTO issues (id, project_id, number, key, parent_id, type, title, spec, acceptance_criteria, status, priority, source_ref, labels, created_by, file_hints, flag_name)
VALUES (@id, @project_id, @number, @key, sqlc.narg('parent_id'), @type, @title, @spec, @acceptance_criteria, @status, @priority, sqlc.narg('source_ref'), @labels, @created_by, @file_hints, @flag_name)
RETURNING *;

-- name: GetIssue :one
SELECT * FROM issues WHERE id = @id;

-- name: GetIssueByKey :one
SELECT * FROM issues WHERE key = @key;

-- name: GetIssueBySourceRef :one
SELECT * FROM issues WHERE project_id = @project_id AND source_ref = @source_ref;

-- name: ListIssuesByStatus :many
SELECT * FROM issues
WHERE project_id = @project_id AND status = @status
ORDER BY priority DESC, created_at, id;

-- Compare-and-set: only moves the issue if it is still in from_status.
-- name: TransitionIssue :one
UPDATE issues
SET status = @to_status, updated_at = now()
WHERE id = @id AND status = @from_status
RETURNING *;

-- name: SetIssueParent :one
UPDATE issues
SET parent_id = sqlc.narg('parent_id'), updated_at = now()
WHERE id = @id
RETURNING *;

-- An issue a planner's breakdown wrote (D273).
-- name: SetIssuePlanned :exec
UPDATE issues SET planned = true WHERE id = @id AND NOT planned;

-- name: ListIssueChildren :many
SELECT * FROM issues WHERE parent_id = @parent_id
ORDER BY priority DESC, number;

-- The parents that may complete by themselves once their sub-issues are
-- finished (D203, D214): not closed, with no plan waiting or being written,
-- children all finished (merged, released, done or canceled; D273: a status
-- that counts as finished joins this list and domain.IssueStatus.Finished).
-- Whatever the parent's type.
-- name: ListFinishedParentsWithoutPlan :many
SELECT s.* FROM issues s
WHERE s.project_id = @project_id AND s.status IN ('draft', 'ready')
  AND s.closed_at IS NULL AND s.plan_proposal IS NULL
  AND EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = s.id)
  AND NOT EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = s.id AND c.status NOT IN ('merged', 'released', 'done', 'canceled'))
ORDER BY s.number;

-- The hierarchy of a project's issues, for cycle checks (D57).
-- name: ListIssueNodes :many
SELECT id, key, type, parent_id FROM issues WHERE project_id = @project_id;

-- The project's dependencies a split made (D198): `together` and `released`,
-- which only Frankie records, so a sync never removes them (D202).
-- name: ListProjectSplitDependencies :many
SELECT d.issue_id, d.depends_on_id
FROM issue_dependencies d JOIN issues i ON i.id = d.issue_id
WHERE i.project_id = @project_id AND d.mode <> 'blocks';

-- name: ListProjectDependencies :many
SELECT d.issue_id, d.depends_on_id
FROM issue_dependencies d JOIN issues i ON i.id = d.issue_id
WHERE i.project_id = @project_id;

-- name: AddIssueDependency :exec
INSERT INTO issue_dependencies (issue_id, depends_on_id, mode)
VALUES (@issue_id, @depends_on_id, @mode)
ON CONFLICT DO NOTHING;

-- SetIssueDependencyMode records how an issue waits for a blocker, adding the
-- edge when a sync has not (D198): a split's mode wins over the plain blocker a
-- sync read from the host first.
-- name: SetIssueDependencyMode :exec
INSERT INTO issue_dependencies (issue_id, depends_on_id, mode)
VALUES (@issue_id, @depends_on_id, @mode)
ON CONFLICT (issue_id, depends_on_id) DO UPDATE SET mode = EXCLUDED.mode;

-- How each issue this one waits for is waited for (D198).
-- name: ListIssueDependencyModes :many
SELECT depends_on_id, mode FROM issue_dependencies WHERE issue_id = @issue_id;

-- name: RemoveIssueDependency :exec
DELETE FROM issue_dependencies WHERE issue_id = @issue_id AND depends_on_id = @depends_on_id;

-- The issues this one waits for.
-- name: ListIssueDependencies :many
SELECT * FROM issues
WHERE id IN (SELECT depends_on_id FROM issue_dependencies WHERE issue_id = @issue_id)
ORDER BY number;

-- The issues that wait for this one.
-- name: ListIssueDependents :many
SELECT * FROM issues
WHERE id IN (SELECT issue_id FROM issue_dependencies WHERE depends_on_id = @depends_on_id)
ORDER BY number;

-- A project's issues for the board: model spend across all runs, the total
-- with every issue under it (D142), and the latest run. tree pairs each issue
-- with itself and each issue under it; the depth bound stops a loop.
-- name: ListProjectIssues :many
WITH RECURSIVE tree (top_id, sub_id, depth) AS (
  SELECT t.id, t.id, 0 FROM issues t WHERE t.project_id = @project_id
  UNION
  SELECT tree.top_id, c.id, tree.depth + 1 FROM issues c JOIN tree ON c.parent_id = tree.sub_id WHERE tree.depth < 10
)
SELECT sqlc.embed(i),
       (SELECT coalesce(sum(s.cost_usd), 0)::float8
          FROM step_runs s JOIN runs r ON r.id = s.run_id WHERE r.issue_id = i.id) AS cost_usd,
       (SELECT coalesce(sum(s.cost_usd), 0)::float8
          FROM tree JOIN runs r ON r.issue_id = tree.sub_id JOIN step_runs s ON s.run_id = r.id
         WHERE tree.top_id = i.id) AS total_cost_usd,
       -- An issue without runs gets the nil UUID and an empty status.
       coalesce(lr.id, '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS latest_run_id,
       coalesce(lr.status, '')::text AS latest_run_status,
       -- The latest change request (M5.1); an issue without one gets number 0.
       coalesce(lcr.number, 0)::int AS latest_cr_number,
       coalesce(lcr.provider_ref, '')::text AS latest_cr_url,
       coalesce(lcr.status, '')::text AS latest_cr_status,
       -- How many change requests the latest one's run opened: an issue across
       -- several repositories (M15, D175) has one in each.
       coalesce(lcr.run_count, 0)::int AS latest_cr_run_count
FROM issues i
LEFT JOIN LATERAL (
  SELECT r.id, r.status FROM runs r WHERE r.issue_id = i.id ORDER BY r.created_at DESC, r.id DESC LIMIT 1
) lr ON true
LEFT JOIN LATERAL (
  SELECT c.number, c.provider_ref, c.status, (SELECT count(*) FROM change_requests o WHERE o.run_id = c.run_id) AS run_count
  FROM change_requests c WHERE c.issue_id = i.id ORDER BY c.created_at DESC, c.id DESC LIMIT 1
) lcr ON true
WHERE i.project_id = @project_id
ORDER BY i.priority DESC, i.number;

-- Sync from an issue source (D60, D64): a draft takes the source's title, body,
-- labels, type and file hints; once its spec is approved (or the scheduler made it
-- ready), the factory's copy is authoritative. A changed text lifts a rejection.
-- name: UpdateDraftIssueFromSource :one
UPDATE issues
SET title = @title, spec = @spec, labels = @labels, type = @type, file_hints = @file_hints, flag_name = @flag_name,
    source_updated_at = coalesce(sqlc.narg('source_updated_at'), source_updated_at),
    spec_rejected_at = NULL, updated_at = now()
WHERE id = @id AND status = 'draft'
RETURNING *;

-- Asks to start an issue (D62); the first request is kept.
-- name: RequestIssueStart :one
UPDATE issues
SET start_requested_at = coalesce(start_requested_at, now()),
    start_requested_by = coalesce(start_requested_by, @requested_by::text),
    spec_rejected_at = NULL, -- asking again lifts a rejection (D64)
    updated_at = now()
WHERE id = @id
RETURNING *;

-- name: MarkIssueScheduled :exec
UPDATE issues SET scheduled_at = now(), updated_at = now() WHERE id = @id;

-- Every issue as the scheduler sees it (D62). busy: an active run, or started by
-- the scheduler in the last five minutes and still waiting for its run: no run
-- was created around or after that start (the mark is written once the start
-- returns, so its run may be a moment older). A queued member of a change set
-- across issues holds no slot (D199): it waits for its partners, which need the
-- slots to reach the merge queue themselves, so with fewer slots than members
-- the set would never form.
-- needs_approval (D64): a label decides, else the project's specApproval.
-- name: ListSchedIssues :many
SELECT i.id, i.key, i.type, i.parent_id, i.status, i.priority, i.number,
       (i.start_requested_at IS NOT NULL)::boolean AS requested,
       ((EXISTS (SELECT 1 FROM runs r WHERE r.issue_id = i.id AND r.status IN ('pending', 'running'))
         AND NOT (i.status = 'queued' AND EXISTS (SELECT 1 FROM issue_dependencies d
                  WHERE d.mode = 'together' AND (d.issue_id = i.id OR d.depends_on_id = i.id))))
        OR (i.status IN ('ready', 'draft') AND coalesce(i.scheduled_at > now() - interval '5 minutes', false)
            AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.issue_id = i.id AND r.created_at > i.scheduled_at - interval '1 minute')))::boolean AS busy,
       (CASE WHEN 'no-spec-approval' = ANY (i.labels) THEN false
             WHEN 'needs-spec-approval' = ANY (i.labels) THEN true
             ELSE p.spec_approval END)::boolean AS needs_approval,
       (i.spec_rejected_at IS NOT NULL)::boolean AS spec_rejected,
       (i.spec_proposal IS NOT NULL)::boolean AS has_proposal,
       (i.release_not_needed_at IS NOT NULL)::boolean AS release_not_needed,
       (i.stopped_at IS NOT NULL)::boolean AS stopped,
       -- A plan waits for a decision, or is being written (D274): a delegated
       -- issue is a parent waiting for its sub-issues, not one to run again.
       (i.plan_proposal IS NOT NULL)::boolean AS plan_waiting,
       i.labels,
       p.triage_mode,
       -- A triage that says it runs while no run of the issue does lost its
       -- workflow: it counts as none, so the scheduler starts it again (D270).
       (CASE WHEN i.triage->>'state' = 'running'
                  AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.issue_id = i.id AND r.status IN ('pending', 'running'))
             THEN '' ELSE coalesce(i.triage->>'state', '') END)::text AS triage_state
FROM issues i JOIN projects p ON p.id = i.project_id;

-- name: ListAllDependencies :many
SELECT issue_id, depends_on_id, mode FROM issue_dependencies;

-- The dependencies between the sub-issues of one story, in every mode (D199):
-- the members of a change set across issues are joined by the `together` ones,
-- transitively, and the others must not make the change sets wait in a cycle.
-- name: ListDependenciesUnder :many
SELECT d.issue_id, d.depends_on_id, d.mode
FROM issue_dependencies d
JOIN issues a ON a.id = d.issue_id
JOIN issues b ON b.id = d.depends_on_id
WHERE a.parent_id = @story_id AND b.parent_id = @story_id;

-- Whether an issue that has not merged yet waits for this one's release (D191,
-- D199): a merge made by hand then asks for the release the dependent waits for.
-- name: HasReleasedDependentsWaiting :one
SELECT EXISTS (
  SELECT 1 FROM issue_dependencies d JOIN issues i ON i.id = d.issue_id
  WHERE d.depends_on_id = @issue_id AND d.mode = 'released' AND i.status NOT IN ('merged', 'released', 'done', 'canceled')
)::boolean AS waiting;

-- Marks the project's merged issues whose merged change requests all are in the
-- given repositories as needing no release (D199): those repositories declare
-- no stage, so nothing deploys what the issue changed. Issues released, not yet
-- merged, or marked already are left alone.
-- name: MarkReleaseNotNeeded :many
UPDATE issues i SET release_not_needed_at = now(), updated_at = now()
WHERE i.project_id = @project_id AND i.status = 'merged' AND i.release_not_needed_at IS NULL
  AND EXISTS (SELECT 1 FROM change_requests c WHERE c.issue_id = i.id AND c.status = 'merged')
  AND NOT EXISTS (SELECT 1 FROM change_requests c WHERE c.issue_id = i.id AND c.status = 'merged' AND NOT (c.repo = ANY(@repos::text[])))
RETURNING i.id;

-- The versions the first succeeded release that carried an issue gave each
-- repository (D199), for a dependent that waits for it to be released.
-- name: ListIssueReleasedVersions :many
SELECT DISTINCT ON (rv.repo) rv.repo, rv.version, rv.sha
FROM release_issues ri
JOIN releases r ON r.id = ri.release_id AND r.status = 'succeeded'
JOIN release_versions rv ON rv.release_id = r.id AND rv.version <> ''
WHERE ri.issue_id = @issue_id
ORDER BY rv.repo, r.finished_at, r.id;

-- The files an issue's latest change touched (D63).
-- name: SetIssueChangedPaths :exec
UPDATE issues SET changed_paths = @changed_paths, updated_at = now() WHERE id = @id;

-- Issues with the paths they touch, for overlap warnings (D63); finished ones are left out.
-- name: ListPathsIssues :many
SELECT id, key, project_id, status, file_hints, changed_paths FROM issues
WHERE status NOT IN ('merged', 'released', 'done', 'canceled');

-- name: SetSpecApproved :one
UPDATE issues
SET spec_approved_at = now(), spec_approved_by = @approved_by, spec_rejected_at = NULL, spec_feedback = '', updated_at = now()
WHERE id = @id
RETURNING *;

-- Why an issue could not start, shown with it (D195); the text is the same
-- column a rejection's feedback uses, without its hold.
-- name: SetIssueStartFailure :exec
UPDATE issues SET spec_feedback = @reason, updated_at = now() WHERE id = @id;

-- name: RejectSpec :one
UPDATE issues
SET spec_rejected_at = now(), spec_feedback = @feedback, spec_proposal = NULL, updated_at = now()
WHERE id = @id AND status = 'draft'
RETURNING *;

-- The refiner's result for a refining issue (D66).
-- name: SetSpecProposal :one
UPDATE issues SET spec_proposal = @spec_proposal, updated_at = now()
WHERE id = @id AND status = 'refining'
RETURNING *;

-- Approving a refined spec makes it the issue's spec (D66); its flag, when it
-- names one, becomes the issue's (D159).
-- name: ApplySpecProposal :one
UPDATE issues
SET spec = @spec, acceptance_criteria = @acceptance_criteria, file_hints = @file_hints,
    flag_name = CASE WHEN type = 'bug' THEN '' ELSE coalesce(nullif(@flag_name::text, ''), flag_name) END,
    spec_proposal = NULL, updated_at = now()
WHERE id = @id
RETURNING *;

-- A person completes a parent or cancels an issue (D70): the status moves as
-- TransitionIssue does, recording who, when and why.
-- name: CloseIssue :one
UPDATE issues
SET status = @to_status, closed_at = now(), closed_by = @closed_by, close_reason = @close_reason, updated_at = now()
WHERE id = @id AND status = @from_status
RETURNING *;

-- An issue and every issue under it, the issue first, then by depth and number.
-- The hierarchy is at most three deep (D57); the depth bound stops a loop.
-- name: ListIssueSubtree :many
WITH RECURSIVE sub (sub_id, depth) AS (
  SELECT top.id, 0 FROM issues top WHERE top.id = @issue_id
  UNION
  SELECT c.id, sub.depth + 1 FROM issues c JOIN sub ON c.parent_id = sub.sub_id WHERE sub.depth < 10
)
SELECT issues.* FROM issues JOIN sub ON sub.sub_id = issues.id
ORDER BY sub.depth, issues.number;

-- What an issue and every issue under it spent (D142), canceled ones included.
-- name: IssueTotalCost :one
WITH RECURSIVE sub (sub_id, depth) AS (
  SELECT @issue_id::uuid, 0
  UNION
  SELECT c.id, sub.depth + 1 FROM issues c JOIN sub ON c.parent_id = sub.sub_id WHERE sub.depth < 10
)
SELECT coalesce(sum(s.cost_usd), 0)::float8 AS total_cost_usd
FROM sub JOIN runs r ON r.issue_id = sub.sub_id JOIN step_runs s ON s.run_id = r.id;

-- Issues whose provider issue is still to close (D71), oldest first: those a
-- person completed or canceled, and those that merged or were released in a
-- repository other than the project's primary, whose change request carries no
-- "Closes #n" (D195, the number would be the primary's), and, in a project
-- that takes its issues from a tracker connection, every one that merged or was
-- released: no change request closes a Jira or Linear issue (D233), and every
-- one that is done without a change (D271), which has no change request to
-- close it anywhere. The last two kinds have no closed_at, so they are ordered
-- by when they last changed.
-- name: ListIssuesToCloseAtSource :many
SELECT * FROM issues
WHERE source_ref IS NOT NULL AND source_ref <> '' AND source_closed_at IS NULL
  AND ((closed_at IS NOT NULL AND status IN ('merged', 'canceled'))
    OR (status IN ('merged', 'released') AND repository_id IS NOT NULL
        AND NOT EXISTS (SELECT 1 FROM project_repositories pr
                        WHERE pr.project_id = issues.project_id AND pr.repository_id = issues.repository_id AND pr.is_primary))
    OR (status IN ('merged', 'released')
        AND EXISTS (SELECT 1 FROM projects p WHERE p.id = issues.project_id AND p.tracker_connection_id IS NOT NULL))
    OR status = 'done')
ORDER BY coalesce(closed_at, updated_at), number
LIMIT @max_issues;

-- Issues whose run started and whose tracker has not been told (D233), oldest
-- first. One that finished or was canceled before the write is left to its
-- completion.
-- name: ListIssuesToStartAtSource :many
SELECT * FROM issues
WHERE source_ref IS NOT NULL AND source_ref <> '' AND source_started_at IS NULL AND source_closed_at IS NULL
  AND status IN ('running', 'awaiting_human', 'queued')
ORDER BY updated_at, number
LIMIT @max_issues;

-- name: MarkSourceStarted :exec
UPDATE issues SET source_started_at = now() WHERE id = @id AND source_started_at IS NULL;

-- name: MarkSourceClosed :exec
UPDATE issues SET source_closed_at = now() WHERE id = @id AND source_closed_at IS NULL;

-- Whether the issue's running run waits for a person (D91): a pending human
-- gate decision or an unanswered ask-human question on a step still running.
-- name: IssueWaitsForPerson :one
SELECT (EXISTS (SELECT 1 FROM approvals a JOIN step_runs s ON s.id = a.step_run_id JOIN runs r ON r.id = a.run_id
                WHERE r.issue_id = @issue_id::uuid AND r.status = 'running' AND s.status = 'running' AND a.status = 'pending')
     OR EXISTS (SELECT 1 FROM questions q JOIN step_runs s ON s.id = q.step_run_id JOIN runs r ON r.id = q.run_id
                WHERE r.issue_id = @issue_id::uuid AND r.status = 'running' AND s.status = 'running' AND q.status = 'pending'))::boolean AS waits,
       EXISTS (SELECT 1 FROM runs r WHERE r.issue_id = @issue_id::uuid AND r.status = 'running')::boolean AS running;

-- A draft's source text edited in place (D153, D157): the body now on the
-- provider, with its updated_at, as the next sync would read it back. Text
-- changing lifts a rejection, as UpdateDraftIssueFromSource does.
-- name: SetDraftSpecFromSource :one
UPDATE issues
SET spec = @spec, file_hints = @file_hints, flag_name = CASE WHEN type = 'bug' THEN '' ELSE @flag_name::text END, source_updated_at = @source_updated_at,
    spec_rejected_at = NULL, updated_at = now()
WHERE id = @id AND status = 'draft'
RETURNING *;

-- A native draft, or an issue the factory owns the copy of: only Frankie's text changes.
-- name: SetIssueSpecCopy :one
UPDATE issues
SET spec = @spec, file_hints = @file_hints,
    flag_name = CASE WHEN type = 'bug' THEN '' ELSE coalesce(nullif(@flag_name::text, ''), flag_name) END, updated_at = now()
WHERE id = @id AND status = @status
RETURNING *;

-- name: EditSpecProposal :one
UPDATE issues
SET spec_proposal = @spec_proposal, updated_at = now()
WHERE id = @id AND status = 'refining' AND spec_proposal IS NOT NULL
RETURNING *;

-- name: SetIssueSourceUpdatedAt :exec
UPDATE issues SET source_updated_at = @source_updated_at WHERE id = @id;

-- name: CountActiveRunsOfIssue :one
SELECT count(*) FROM runs WHERE issue_id = @issue_id AND status IN ('pending', 'running');

-- name: CreateIssueSpecEdit :one
INSERT INTO issue_spec_edits (id, issue_id, kind, edited_by, note)
VALUES (@id, @issue_id, @kind, @edited_by, @note)
RETURNING *;

-- name: ListIssueSpecEdits :many
SELECT * FROM issue_spec_edits WHERE issue_id = @issue_id ORDER BY created_at, id;

-- name: SetIssueSpecEditNote :exec
UPDATE issue_spec_edits SET note = @note WHERE id = @id;

-- Drafts of a project that have a source ref the last sync did not report
-- (D176): their provider issue may have closed. Oldest first, so a rotating
-- offset reaches all of them.
-- name: ListDraftsOutsideSource :many
SELECT * FROM issues
WHERE project_id = @project_id AND status = 'draft' AND source_ref IS NOT NULL AND source_ref <> ''
  AND NOT (source_ref = ANY(@reported::text[]))
ORDER BY number;

-- The repository an issue's change is made in (D189); null is the project's
-- primary.
-- name: SetIssueRepository :one
UPDATE issues SET repository_id = sqlc.narg('repository_id'), updated_at = now()
WHERE id = @id
RETURNING *;

-- Issues that name a repository, in one project or in all (D189); open_only
-- leaves out the ones that ended.
-- name: CountIssuesOfRepository :one
SELECT count(*) FROM issues
WHERE repository_id = @repository_id
  AND (sqlc.narg('project_id')::uuid IS NULL OR project_id = sqlc.narg('project_id')::uuid)
  AND (NOT @open_only::bool OR status NOT IN ('merged', 'released', 'done', 'canceled'));

-- A person stopped the issue (D226): the scheduler leaves it until someone asks
-- to start it again, so its own start request goes.
-- name: MarkIssueStopped :one
UPDATE issues
SET stopped_at = now(), stopped_by = @stopped_by::text,
    start_requested_at = NULL, start_requested_by = NULL, scheduled_at = NULL,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- Asking to start an issue again lifts a stop on it and on everything under it (D226).
-- name: ClearStoppedUnder :exec
WITH RECURSIVE sub AS (
  SELECT s.id FROM issues s WHERE s.id = @id::uuid
  UNION ALL
  SELECT i.id FROM issues i JOIN sub ON i.parent_id = sub.id
)
UPDATE issues u SET stopped_at = NULL, stopped_by = NULL, updated_at = now()
WHERE u.id IN (SELECT sub.id FROM sub) AND u.stopped_at IS NOT NULL;
