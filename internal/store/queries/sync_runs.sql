-- name: StartRun :one
INSERT INTO sync_runs (source_id) VALUES ($1) RETURNING *;

-- name: FinishRun :exec
UPDATE sync_runs
SET finished_at = now(), status = $2, fetched = $3, created = $4, updated = $5,
    unchanged = $6, closed = $7, error = $8
WHERE id = $1;

-- name: FailInterruptedRuns :execrows
-- At startup: runs left 'running' by a crash or kill can never finish.
UPDATE sync_runs SET status = 'failed', finished_at = now(), error = 'interrupted: process stopped'
WHERE status = 'running';

-- name: ListRuns :many
SELECT * FROM sync_runs WHERE source_id = $1 ORDER BY started_at DESC LIMIT $2;

-- name: LatestRunPerSource :many
-- Each source's newest run (ADR 0017): one index lookup per source, however long the history.
SELECT r.* FROM sources s
CROSS JOIN LATERAL (
  SELECT * FROM sync_runs WHERE source_id = s.id ORDER BY started_at DESC, id DESC LIMIT 1
) r;

-- name: LastSuccessPerSource :many
-- When each source's newest successful run started: the scheduler's interval counts from it.
SELECT s.id AS source_id, r.started_at FROM sources s
CROSS JOIN LATERAL (
  SELECT started_at FROM sync_runs
  WHERE source_id = s.id AND status = 'succeeded' ORDER BY started_at DESC LIMIT 1
) r;

-- name: SourcesWithUnfinishedRuns :many
-- Sources with any row still marked running (ADR 0017), also behind a newer finished run.
SELECT DISTINCT source_id FROM sync_runs WHERE status = 'running';
