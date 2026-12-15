# GET /api/v1/sync/status

ADR [0017](../adr/0017-sync-status-overview.adr). Read-only, no parameters; one database
snapshot per call.

```json
{
  "crawl": {"settled": true, "sources": 22, "enabled": 22, "queued": 0, "running": 0, "stale": 0,
            "ok": 18, "partial": 0, "failed": 0, "empty": 1, "never_synced": 0},
  "scoring": {"state": "ok", "model_version": "7", "done": false,
              "profiles": [{"profile_id": 1, "revision": 3, "missing": 12, "rejected": 0}]},
  "sources": [
    {"id": 8, "display_name": "Spotify", "kind": "lever", "board_token": "spotify", "enabled": true, "activity": null,
     "last_run": {"id": 901, "source_id": 8, "status": "succeeded", "started_at": "…", "finished_at": "…",
                  "fetched": 0, "created": 0, "updated": 0, "unchanged": 0, "closed": 0, "error": null},
     "last_success_started_at": "…", "eligible_at": "…", "warning": "fetched 0 jobs"}
  ]
}
```

- `crawl.settled`: nothing `queued`, `running` or `stale` (stale counts enabled sources only);
  the last attempts have finished. A response read while a sync started or ended is re-read.
  Freshness is in the counts beside it. `ok`, `partial`, `failed`, `empty` and
  `never_synced` count enabled sources with nothing in flight, by their newest run.
- `activity`: `queued` (accepted, waiting for a slot or its lock), `running`, `stale` (a
  `running` row no sync holds, also one older than `last_run`; start-up cleanup fails it), or `null`.
- `last_run` counters are posting counts: `created` can be a new posting of an existing
  job, `closed` a closed posting whose job stays open.
- `eligible_at`: earliest time the scheduler may pick the source on its own; `null` when
  disabled. The tick and the concurrency slots can make the real start later.
- `warning`: the run's own note or error, else `fetched 0 jobs` for an empty success.
- `scoring.state`: `off` (matching disabled; `done` is true), `no_champion` (never done),
  `ok`. `missing`: open jobs without a current score, minus `rejected` (jobs the matcher
  rejected, which the worker skips until restart). Every profile is listed in every state;
  counts are 0 unless `state` is `ok`. `revision: null`: a profile without one.
