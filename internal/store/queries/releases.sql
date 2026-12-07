-- Releases and their deployments (D110). Stages are project configuration;
-- a deployment names its stage.

-- Inserts nothing when the project already has a release of the same commits.
-- name: InsertRelease :one
INSERT INTO releases (id, project_id, repo, sha, member_key)
VALUES (@id, @project_id, @repo, @sha, @member_key)
ON CONFLICT (project_id, repo, sha, member_key) DO NOTHING
RETURNING *;

-- name: InsertReleaseCommit :exec
INSERT INTO release_commits (release_id, repo, sha, position)
VALUES (@release_id, @repo, @sha, @position);

-- The commits a release records, in the project's repository order.
-- name: ListReleaseCommits :many
SELECT repo, sha FROM release_commits WHERE release_id = @release_id ORDER BY position;

-- name: GetRelease :one
SELECT * FROM releases WHERE id = @id;

-- name: GetReleaseByCommit :one
SELECT * FROM releases WHERE project_id = @project_id AND repo = @repo AND sha = @sha AND member_key = @member_key;

-- Newest first.
-- name: ListReleasesForProject :many
SELECT * FROM releases WHERE project_id = @project_id
ORDER BY created_at DESC, id DESC
LIMIT @max_rows;

-- Links the issues a release contains: the project's merged issues whose change
-- requests in the release's repositories each merged no later than the one that
-- made that repository's commit, in the order they merged (D110, D180). A commit
-- no recorded merge made (e.g. one a person pushed, or a member's current head)
-- contains every merged change request of its repository. Change requests merged
-- before merges were timed count from their last update, which was their merge.
-- An issue's change requests in a repository count by the earliest.
-- name: LinkReleaseIssues :exec
WITH upto AS (
  SELECT rc.repo, coalesce(
    (SELECT max(coalesce(c.merged_at, c.updated_at)) FROM change_requests c
     WHERE c.repo = rc.repo AND c.status = 'merged' AND c.merge_sha = rc.sha),
    now()) AS t
  FROM release_commits rc WHERE rc.release_id = @release_id
), per_repo AS (
  SELECT cr.issue_id, min(coalesce(cr.merged_at, cr.updated_at)) AS merged_at, upto.t
  FROM change_requests cr
  JOIN upto ON upto.repo = cr.repo
  WHERE cr.status = 'merged'
  GROUP BY cr.issue_id, cr.repo, upto.t
), merged AS (
  SELECT i.id, min(p.merged_at) AS merged_at
  FROM issues i
  JOIN per_repo p ON p.issue_id = i.id
  WHERE i.project_id = @project_id AND i.status = 'merged'
  GROUP BY i.id
  HAVING bool_and(p.merged_at <= p.t)
)
INSERT INTO release_issues (release_id, issue_id, position)
SELECT @release_id, m.id, row_number() OVER (ORDER BY m.merged_at, m.id)
FROM merged m;

-- name: ListReleaseIssueIDs :many
SELECT issue_id FROM release_issues WHERE release_id = @release_id ORDER BY position;

-- A reason, when given, replaces the earlier one.
-- name: TransitionRelease :one
UPDATE releases
SET status      = @to_status::text,
    reason      = CASE WHEN @reason::text <> '' THEN @reason::text ELSE reason END,
    finished_at = CASE WHEN @to_status::text IN ('succeeded', 'failed', 'rolled_back') THEN coalesce(finished_at, now()) ELSE finished_at END,
    updated_at  = now()
WHERE id = @id AND status = @from_status::text
RETURNING *;

-- Inserts nothing when the release already has a deployment to the stage.
-- name: InsertDeployment :one
INSERT INTO deployments (id, release_id, stage, driver, repo)
VALUES (@id, @release_id, @stage, @driver, @repo)
ON CONFLICT (release_id, stage) DO NOTHING
RETURNING *;

-- name: GetDeployment :one
SELECT * FROM deployments WHERE id = @id;

-- name: GetDeploymentByStage :one
SELECT * FROM deployments WHERE release_id = @release_id AND stage = @stage;

-- The deployments of the project's releases of @repo to @stage that started
-- before @before, newest first, each with the commit of @repo it deployed:
-- release_commits, else the release's own commit when @repo is its primary
-- (a release made before D180). A deployment recorded before D185 has an
-- empty repo, which means its release's primary (D281).
-- name: StageDeploymentsBefore :many
SELECT d.release_id, d.status, d.started_at, d.finished_at,
       coalesce(rc.sha, CASE WHEN r.repo = @repo::text THEN r.sha END, '')::text AS sha
FROM deployments d
JOIN releases r ON r.id = d.release_id
LEFT JOIN release_commits rc ON rc.release_id = d.release_id AND rc.repo = @repo::text
WHERE r.project_id = @project_id AND d.stage = @stage::text AND coalesce(nullif(d.repo, ''), r.repo) = @repo::text
  AND d.started_at < @before::timestamptz
ORDER BY d.started_at DESC, d.id DESC
LIMIT 20;

-- In the order they started.
-- name: ListDeployments :many
SELECT * FROM deployments WHERE release_id = @release_id ORDER BY created_at, id;

-- A reason, when given, replaces the earlier one.
-- name: TransitionDeployment :one
UPDATE deployments
SET status      = @to_status::text,
    reason      = CASE WHEN @reason::text <> '' THEN @reason::text ELSE reason END,
    started_at  = CASE WHEN @to_status::text = 'in_progress' THEN coalesce(started_at, now()) ELSE started_at END,
    finished_at = CASE WHEN @to_status::text IN ('succeeded', 'failed', 'rolled_back') THEN coalesce(finished_at, now()) ELSE finished_at END,
    updated_at  = now()
WHERE id = @id AND status = @from_status::text
RETURNING *;

-- name: SetDeploymentDriverState :one
UPDATE deployments SET driver_state = @driver_state, updated_at = now()
WHERE id = @id
RETURNING *;

-- Records how the stage's verification ended (D130), replacing an earlier
-- record of it.
-- name: SetDeploymentVerification :one
UPDATE deployments SET verification = @verification, updated_at = now()
WHERE id = @id
RETURNING *;

-- Records how the verification of one flag state ended (D162): it is the
-- deployment's latest verification and takes its place in the list of the flag
-- states', replacing an earlier record of the same state.
-- name: AddDeploymentFlagVerification :one
UPDATE deployments SET
  verification = @verification::jsonb,
  flag_verifications = coalesce((
    SELECT jsonb_agg(e ORDER BY n)
    FROM jsonb_array_elements(coalesce(flag_verifications, '[]'::jsonb)) WITH ORDINALITY AS t(e, n)
    WHERE e ->> 'flag_state' IS DISTINCT FROM (@verification::jsonb ->> 'flag_state')
  ), '[]'::jsonb) || jsonb_build_array(@verification::jsonb),
  updated_at = now()
WHERE id = @id
RETURNING *;

-- Records the bug issue a failed verification opened, once: the first one stays.
-- name: SetReleaseBugIssue :one
UPDATE releases SET bug_issue_ref = coalesce(bug_issue_ref, @bug_issue_ref::text), updated_at = now()
WHERE id = @id
RETURNING *;

-- Records what the release agent, or its fallback, prepared (D129).
-- name: SetReleaseNotes :one
UPDATE releases
SET bump = @bump::text, notes = @notes::text, notes_source = @notes_source::text, updated_at = now()
WHERE id = @id
RETURNING *;

-- Records the version a release got, its provider release and why publishing
-- it failed (D129); a release gets its version once it is in progress, for a
-- stage whose driver publishes it (D196).
-- name: SetReleaseVersion :one
UPDATE releases
SET version = @version::text, provider_release_url = @provider_release_url::text, publish_error = @publish_error::text, updated_at = now()
WHERE id = @id AND status IN ('in_progress', 'succeeded')
RETURNING *;

-- The version each repository of a release got (D186), in the project's order.
-- name: ListReleaseVersions :many
SELECT * FROM release_versions WHERE release_id = @release_id ORDER BY position;

-- Records what the release agent, or its fallback, prepared for a repository of
-- the release (D129, D186), creating the repository's row with its commit. A
-- repository the release does not record has none.
-- name: UpsertReleaseVersionNotes :one
INSERT INTO release_versions (release_id, repo, sha, position, bump, notes, notes_source)
SELECT r.id, @repo::text, coalesce(rc.sha, r.sha), coalesce(rc.position, 1), @bump::text, @notes::text, @notes_source::text
FROM releases r
LEFT JOIN release_commits rc ON rc.release_id = r.id AND rc.repo = @repo::text
WHERE r.id = @release_id AND (rc.repo IS NOT NULL OR r.repo = @repo::text)
ON CONFLICT (release_id, repo) DO UPDATE
SET bump = EXCLUDED.bump, notes = EXCLUDED.notes, notes_source = EXCLUDED.notes_source, updated_at = now()
RETURNING *;

-- Records the version a repository of a release in progress or succeeded got,
-- its provider release and why publishing it failed (D129, D186, D196).
-- name: UpsertReleaseVersion :one
INSERT INTO release_versions (release_id, repo, sha, position, version, provider_release_url, publish_error)
SELECT r.id, @repo::text, coalesce(rc.sha, r.sha), coalesce(rc.position, 1), @version::text, @provider_release_url::text, @publish_error::text
FROM releases r
LEFT JOIN release_commits rc ON rc.release_id = r.id AND rc.repo = @repo::text
WHERE r.id = @release_id AND r.status IN ('in_progress', 'succeeded') AND (rc.repo IS NOT NULL OR r.repo = @repo::text)
ON CONFLICT (release_id, repo) DO UPDATE
SET version = EXCLUDED.version, provider_release_url = EXCLUDED.provider_release_url, publish_error = EXCLUDED.publish_error, updated_at = now()
RETURNING *;

-- The newest version a release of the project, other than the one excluded,
-- gave a repository, with the commit it names (D129, D186).
-- name: LatestRepoVersion :one
SELECT rv.version, rv.sha FROM release_versions rv
JOIN releases r ON r.id = rv.release_id
WHERE r.project_id = @project_id AND rv.repo = @repo AND rv.version <> '' AND rv.release_id <> @exclude_release_id
ORDER BY r.finished_at DESC NULLS LAST, r.created_at DESC, r.id DESC
LIMIT 1;

-- Records the repositories of the release's commits the stage's driver did not
-- deploy (D180), replacing an earlier record.
-- name: SetDeploymentNotDeployed :one
UPDATE deployments SET not_deployed = @not_deployed::text[], updated_at = now()
WHERE id = @id
RETURNING *;
