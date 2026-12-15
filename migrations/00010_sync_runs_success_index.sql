-- +goose Up
-- The newest successful run per source, read by the scheduler (ListDueSources) and by
-- GET /api/v1/sync/status on every poll (ADR 0017), without walking failed runs.
CREATE INDEX sync_runs_source_succeeded ON sync_runs (source_id, started_at DESC)
    WHERE status = 'succeeded';
-- Rows still marked running: few, but /sync/status looks for them behind newer runs too.
CREATE INDEX sync_runs_running ON sync_runs (source_id) WHERE status = 'running';

-- +goose Down
DROP INDEX sync_runs_running;
DROP INDEX sync_runs_source_succeeded;
