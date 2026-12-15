package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/NobodyOne04/jobradar/internal/ingest"
	"github.com/NobodyOne04/jobradar/internal/store"
)

// RejectedJobs is the matching loop's skip list; nil when matching is off.
type RejectedJobs interface {
	Rejected(version string) []int64
	Rejections() uint64 // grows with every rejection
}

// SyncStatus serves GET /api/v1/sync/status (ADR 0017): has the crawl settled, which sources
// failed or found nothing, and how many jobs still wait for a score.
type SyncStatus struct {
	Pool      *pgxpool.Pool
	Scheduler *ingest.Scheduler
	Matching  RejectedJobs // nil: matching off
	Log       *slog.Logger
}

// Register adds the route to mux.
func (s *SyncStatus) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/sync/status", s.get)
}

type crawlSummary struct {
	Settled     bool `json:"settled"`
	Sources     int  `json:"sources"`
	Enabled     int  `json:"enabled"`
	Queued      int  `json:"queued"`
	Running     int  `json:"running"`
	Stale       int  `json:"stale"`
	OK          int  `json:"ok"`
	Partial     int  `json:"partial"`
	Failed      int  `json:"failed"`
	Empty       int  `json:"empty"`
	NeverSynced int  `json:"never_synced"`
}

type sourceStatus struct {
	ID                   int64          `json:"id"`
	DisplayName          string         `json:"display_name"`
	Kind                 string         `json:"kind"`
	BoardToken           string         `json:"board_token"` // tells unnamed boards apart
	Enabled              bool           `json:"enabled"`
	Activity             *string        `json:"activity"`
	LastRun              *store.SyncRun `json:"last_run"`
	LastSuccessStartedAt *time.Time     `json:"last_success_started_at"`
	EligibleAt           *time.Time     `json:"eligible_at"`
	Warning              *string        `json:"warning"`
}

type profileScoring struct {
	ProfileID int64  `json:"profile_id"`
	Revision  *int32 `json:"revision"`
	Missing   int64  `json:"missing"`
	Rejected  int64  `json:"rejected"`
}

type scoringSummary struct {
	State        string           `json:"state"` // off, no_champion, ok
	ModelVersion *string          `json:"model_version"`
	Done         bool             `json:"done"`
	Profiles     []profileScoring `json:"profiles"`
}

type syncStatusBody struct {
	Crawl   crawlSummary   `json:"crawl"`
	Scoring scoringSummary `json:"scoring"`
	Sources []sourceStatus `json:"sources"`
}

func (s *SyncStatus) get(w http.ResponseWriter, r *http.Request) {
	body, err := s.status(r.Context())
	if err != nil {
		s.Log.Error("sync status", "request_id", RequestID(r.Context()), "error", err)
		WriteProblem(w, http.StatusInternalServerError, "internal error", "")
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// status retries when a sync started or ended while it read, so in-flight work and the
// snapshot describe the same moment.
// rejections is the matcher's rejection counter, 0 when matching is off.
func (s *SyncStatus) rejections() uint64 {
	if s.Matching == nil {
		return 0
	}
	return s.Matching.Rejections()
}

func (s *SyncStatus) status(ctx context.Context) (syncStatusBody, error) {
	for range 3 {
		// Both counters are read before the snapshot and after it: unchanged, the snapshot,
		// the activity and the skip lists describe one moment.
		before, gen := s.Scheduler.Activity()
		rej := s.rejections()
		body, err := s.read(ctx, before)
		if err != nil {
			return body, err
		}
		if _, now := s.Scheduler.Activity(); now == gen && s.rejections() == rej {
			return body, nil
		}
	}
	// Still moving after three tries: say so only for what moved; the next poll corrects it.
	before, gen := s.Scheduler.Activity()
	rej := s.rejections()
	body, err := s.read(ctx, before)
	if _, now := s.Scheduler.Activity(); now != gen {
		body.Crawl.Settled = false
	}
	if s.rejections() != rej {
		body.Scoring.Done = false
	}
	return body, err
}

func (s *SyncStatus) read(ctx context.Context, activity map[int64]string) (syncStatusBody, error) {
	// One snapshot, so a sync finishing between reads cannot pair "settled" with old counts.
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return syncStatusBody{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := store.New(tx)
	sources, err := q.ListSources(ctx)
	if err != nil {
		return syncStatusBody{}, err
	}
	latest, err := q.LatestRunPerSource(ctx)
	if err != nil {
		return syncStatusBody{}, err
	}
	successes, err := q.LastSuccessPerSource(ctx)
	if err != nil {
		return syncStatusBody{}, err
	}
	unfinished, err := q.SourcesWithUnfinishedRuns(ctx)
	if err != nil {
		return syncStatusBody{}, err
	}
	scoring, err := s.scoring(ctx, q)
	if err != nil {
		return syncStatusBody{}, err
	}
	runs := make(map[int64]store.SyncRun, len(latest))
	for _, run := range latest {
		runs[run.SourceID] = run
	}
	orphan := make(map[int64]bool, len(unfinished))
	for _, id := range unfinished {
		orphan[id] = true
	}
	lastSuccess := make(map[int64]time.Time, len(successes))
	for _, row := range successes {
		lastSuccess[row.SourceID] = row.StartedAt
	}

	body := syncStatusBody{Scoring: scoring, Sources: make([]sourceStatus, 0, len(sources))}
	c := &body.Crawl
	c.Sources = len(sources)
	for _, src := range sources {
		st := sourceStatus{ID: src.ID, DisplayName: src.DisplayName, Kind: src.Kind, BoardToken: src.BoardToken, Enabled: src.Enabled}
		if a, ok := activity[src.ID]; ok {
			st.Activity = &a
			if a == "running" {
				c.Running++
			} else {
				c.Queued++
			}
		}
		var lastStart *time.Time
		if run, ok := runs[src.ID]; ok {
			st.LastRun = &run
			lastStart = &run.StartedAt
			st.Warning = warning(run)
		}
		if t, ok := lastSuccess[src.ID]; ok {
			st.LastSuccessStartedAt = &t
		}
		if src.Enabled {
			c.Enabled++
			at := ingest.EligibleAt(s.Scheduler.Syncer.Adapters, src.Kind, s.Scheduler.Interval, st.LastSuccessStartedAt, lastStart)
			st.EligibleAt = &at
			if at.IsZero() {
				created := src.CreatedAt.UTC() // due now; a fixed time, so an unchanged answer stays equal
				st.EligibleAt = &created
			}
		}
		if orphan[src.ID] && st.Activity == nil { // also a row hidden behind a newer success
			stale := "stale"
			st.Activity = &stale // a row nobody finishes; start-up cleanup fails it
			if src.Enabled {
				c.Stale++ // a disabled source's leftover row does not hold the crawl open
			}
		} else if src.Enabled && st.Activity == nil {
			switch {
			case st.LastRun == nil:
				c.NeverSynced++
			case st.LastRun.Status == "failed":
				c.Failed++
			case st.LastRun.Status == "partial":
				c.Partial++
			case st.LastRun.Fetched == 0:
				c.Empty++
			default:
				c.OK++
			}
		}
		body.Sources = append(body.Sources, st)
	}
	c.Settled = c.Queued == 0 && c.Running == 0 && c.Stale == 0
	return body, nil
}

// warning is the run's own note (a first-run "check board_token", or a failed or partial
// run's error), else "fetched 0 jobs" for an empty success.
func warning(run store.SyncRun) *string {
	if run.Error != nil && *run.Error != "" {
		return run.Error
	}
	if run.Status == "succeeded" && run.Fetched == 0 {
		w := "fetched 0 jobs"
		return &w
	}
	return nil
}

func (s *SyncStatus) scoring(ctx context.Context, q *store.Queries) (scoringSummary, error) {
	out := scoringSummary{State: "off", Done: true, Profiles: []profileScoring{}}
	profiles, err := q.ProfilesWithLatestRevision(ctx)
	if err != nil {
		return out, err
	}
	for _, p := range profiles { // listed in every state; counts only with a champion
		ps := profileScoring{ProfileID: p.ProfileID}
		if p.RevisionID != 0 {
			rev := p.Revision
			ps.Revision = &rev
		}
		out.Profiles = append(out.Profiles, ps)
	}
	if s.Matching == nil {
		return out, nil
	}
	// The backend's last recorded activation, the model the worker uses (ADR 0010).
	act, err := q.LatestActivation(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		out.State, out.Done = "no_champion", false
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.State, out.ModelVersion = "ok", &act.Version
	rejected := s.Matching.Rejected(act.Version)
	if rejected == nil {
		rejected = []int64{}
	}
	for i, p := range profiles {
		ps := &out.Profiles[i]
		if p.RevisionID != 0 {
			n, err := q.PendingCounts(ctx, store.PendingCountsParams{
				Skip: rejected, RevisionID: p.RevisionID, ModelVersionID: act.ModelVersionID,
			})
			if err != nil {
				return out, err
			}
			ps.Missing, ps.Rejected = n.Pending-n.Rejected, n.Rejected
		}
		if ps.Missing > 0 {
			out.Done = false
		}
	}
	return out, nil
}
