package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/NobodyOne04/jobradar/internal/ingest"
	"github.com/NobodyOne04/jobradar/internal/ingest/greenhouse"
	"github.com/NobodyOne04/jobradar/internal/ingest/remotive"
	"github.com/NobodyOne04/jobradar/internal/store"
	"github.com/NobodyOne04/jobradar/internal/testdb"
)

type fakeRejected []int64

func (f fakeRejected) Rejected(string) []int64 { return f }
func (f fakeRejected) Rejections() uint64      { return uint64(len(f)) }

func statusAPI(pool *pgxpool.Pool, matching RejectedJobs) (http.Handler, *ingest.Scheduler) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sched := &ingest.Scheduler{
		Syncer: &ingest.Syncer{Pool: pool, Log: log,
			Adapters: ingest.NewRegistry(greenhouse.New(ingest.NewHTTPClient(1000)), remotive.New())},
		Interval: 6 * time.Hour, Concurrency: 1, Log: log,
	}
	s := &SyncStatus{Pool: pool, Scheduler: sched, Matching: matching, Log: log}
	return NewHandler(log, readyOK, 5*time.Second, []string{"example.com"}, s.Register), sched
}

func getStatus(t *testing.T, h http.Handler) syncStatusBody {
	t.Helper()
	rec := do(h, http.MethodGet, "/api/v1/sync/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body syncStatusBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func mkSource(t *testing.T, q *store.Queries, kind, token string) store.Source {
	t.Helper()
	src, err := q.CreateSource(context.Background(), store.CreateSourceParams{
		Kind: kind, BoardToken: token, DisplayName: token, Config: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// run records a finished run; status "running" leaves it open.
func run(t *testing.T, q *store.Queries, src store.Source, status string, fetched int32, note *string) {
	t.Helper()
	ctx := context.Background()
	r, err := q.StartRun(ctx, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status == "running" {
		return
	}
	if err := q.FinishRun(ctx, store.FinishRunParams{ID: r.ID, Status: status, Fetched: fetched, Error: note}); err != nil {
		t.Fatal(err)
	}
}

func bySource(body syncStatusBody) map[string]sourceStatus {
	out := map[string]sourceStatus{}
	for _, s := range body.Sources {
		out[s.DisplayName] = s
	}
	return out
}

func TestSyncStatusCrawl(t *testing.T) {
	st := testdb.Migrated(t)
	q := store.New(st.Pool)
	h, sched := statusAPI(st.Pool, nil)
	ctx := context.Background()

	// Empty database: nothing in flight, so settled, and matching off counts as done.
	body := getStatus(t, h)
	if !body.Crawl.Settled || body.Crawl.Sources != 0 || !body.Scoring.Done || body.Scoring.State != "off" {
		t.Fatalf("empty: %+v %+v", body.Crawl, body.Scoring)
	}

	never := mkSource(t, q, "greenhouse", "never")
	ok := mkSource(t, q, "greenhouse", "ok")
	run(t, q, ok, "succeeded", 12, nil)
	failed := mkSource(t, q, "greenhouse", "failed")
	boom := "fetch: 500"
	run(t, q, failed, "failed", 0, &boom)
	partial := mkSource(t, q, "greenhouse", "partial")
	cut := "listing truncated"
	run(t, q, partial, "partial", 3, &cut)
	firstEmpty := mkSource(t, q, "greenhouse", "first-empty")
	check := "no jobs: check board_token"
	run(t, q, firstEmpty, "succeeded", 0, &check)
	laterEmpty := mkSource(t, q, "greenhouse", "later-empty")
	run(t, q, laterEmpty, "succeeded", 5, nil)
	run(t, q, laterEmpty, "succeeded", 0, nil)
	stale := mkSource(t, q, "greenhouse", "stale")
	run(t, q, stale, "running", 0, nil)
	hidden := mkSource(t, q, "greenhouse", "hidden") // a lost FinishRun, then a success
	run(t, q, hidden, "running", 0, nil)
	run(t, q, hidden, "succeeded", 3, nil)
	disabled := mkSource(t, q, "greenhouse", "disabled")
	off := false
	if _, err := q.UpdateSource(ctx, store.UpdateSourceParams{ID: disabled.ID, Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	_ = never

	body = getStatus(t, h)
	c := body.Crawl
	want := crawlSummary{Settled: false, Sources: 9, Enabled: 8, Stale: 2, OK: 1, Partial: 1, Failed: 1, Empty: 2, NeverSynced: 1}
	if c != want {
		t.Fatalf("crawl = %+v, want %+v", c, want)
	}
	srcs := bySource(body)
	if w := srcs["first-empty"].Warning; w == nil || *w != check {
		t.Errorf("first empty run keeps its own note, got %v", w)
	}
	if w := srcs["later-empty"].Warning; w == nil || *w != "fetched 0 jobs" {
		t.Errorf("later empty run: %v", w)
	}
	if w := srcs["failed"].Warning; w == nil || *w != boom {
		t.Errorf("failed run repeats its error: %v", w)
	}
	if a := srcs["stale"].Activity; a == nil || *a != "stale" {
		t.Errorf("an open run nobody holds is stale: %v", a)
	}
	if a := srcs["hidden"].Activity; a == nil || *a != "stale" {
		t.Errorf("an open run behind a newer success is stale too: %v", a)
	}
	if srcs["disabled"].EligibleAt != nil {
		t.Error("a disabled source is never eligible")
	}
	if srcs["never"].EligibleAt == nil || time.Since(*srcs["never"].EligibleAt) > time.Minute {
		t.Error("a never-synced source is eligible now")
	}
	if e, s := srcs["ok"].EligibleAt, srcs["ok"].LastSuccessStartedAt; e == nil || s == nil || !e.Equal(s.Add(6*time.Hour)) {
		t.Errorf("eligible = last success start + interval: %v %v", e, s)
	}

	// A disabled source's leftover running row is shown on it but does not hold the crawl open.
	for _, src := range []store.Source{stale, hidden} {
		if _, err := q.UpdateSource(ctx, store.UpdateSourceParams{ID: src.ID, Enabled: &off}); err != nil {
			t.Fatal(err)
		}
	}
	if body = getStatus(t, h); body.Crawl.Stale != 0 || !body.Crawl.Settled || *bySource(body)["stale"].Activity != "stale" {
		t.Fatalf("disabled stale: %+v", body.Crawl)
	}

	// Accepted work shows before it runs, also for a disabled source synced by hand.
	done := sched.Enqueue(disabled.ID)
	body = getStatus(t, h)
	if body.Crawl.Queued != 1 || body.Crawl.Settled {
		t.Fatalf("queued: %+v", body.Crawl)
	}
	if a := bySource(body)["disabled"].Activity; a == nil || *a != "queued" {
		t.Fatalf("activity %v", a)
	}
	done()
	done() // idempotent
	if body = getStatus(t, h); body.Crawl.Queued != 0 {
		t.Fatalf("after done: %+v", body.Crawl)
	}
}

func TestSyncStatusScoring(t *testing.T) {
	st, ids := jobsFixture(t) // activation v1; "Pending Role" and "Stale Role" lack a v1 result
	q := store.New(st.Pool)
	if _, err := q.CreateProfile(context.Background(), "no-revision-yet"); err != nil {
		t.Fatal(err)
	}

	h, _ := statusAPI(st.Pool, fakeRejected{ids["Pending Role"]})
	s := getStatus(t, h).Scoring
	if s.State != "ok" || s.ModelVersion == nil || *s.ModelVersion != "1" || s.Done {
		t.Fatalf("scoring = %+v", s)
	}
	if len(s.Profiles) != 2 {
		t.Fatalf("profiles = %+v", s.Profiles)
	}
	p := s.Profiles[0]
	if p.Revision == nil || *p.Revision != 1 || p.Missing != 1 || p.Rejected != 1 {
		t.Errorf("anna: %+v (want 1 missing, 1 rejected)", p)
	}
	if s.Profiles[1].Revision != nil || s.Profiles[1].Missing != 0 {
		t.Errorf("a profile without a revision: %+v", s.Profiles[1])
	}

	// Only rejected jobs left: done, the worker will not retry them.
	h, _ = statusAPI(st.Pool, fakeRejected{ids["Pending Role"], ids["Stale Role"]})
	if s := getStatus(t, h).Scoring; !s.Done || s.Profiles[0].Missing != 0 || s.Profiles[0].Rejected != 2 {
		t.Errorf("only rejected left: %+v", s)
	}
}

func TestSyncStatusNoChampionIsNeverDone(t *testing.T) {
	st := testdb.Migrated(t)
	h, _ := statusAPI(st.Pool, fakeRejected{})
	if _, err := store.New(st.Pool).CreateProfile(context.Background(), "anna"); err != nil {
		t.Fatal(err)
	}
	if s := getStatus(t, h).Scoring; s.State != "no_champion" || s.Done || len(s.Profiles) != 1 {
		t.Fatalf("scoring = %+v", s)
	}
	// Matching off: done, profiles still listed.
	h, _ = statusAPI(st.Pool, nil)
	if s := getStatus(t, h).Scoring; s.State != "off" || !s.Done || len(s.Profiles) != 1 {
		t.Fatalf("off: %+v", s)
	}
}

// Through the real paths (ADR 0017): a manual sync is queued before its 202, running while
// the adapter fetches, refused while it runs (Remotive's cooldown), and settled after.
func TestSyncStatusFollowsAManualSync(t *testing.T) {
	st := testdb.Migrated(t)
	fixture, err := os.ReadFile("../ingest/remotive/testdata/remote-jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	hit, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit <- struct{}{}
		<-release
		_, _ = w.Write(fixture)
	}))
	t.Cleanup(feed.Close)
	t.Cleanup(unblock) // runs first: a failed assertion must not leave the handler blocked
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sched := &ingest.Scheduler{Syncer: &ingest.Syncer{Pool: st.Pool, Log: log,
		Adapters: ingest.NewRegistry(&remotive.Adapter{Client: ingest.NewHTTPClient(1000), FeedURL: feed.URL})},
		Interval: 6 * time.Hour, Concurrency: 1, Log: log}
	src := &Sources{Queries: store.New(st.Pool), Scheduler: sched, Log: log, Background: context.Background()}
	status := &SyncStatus{Pool: st.Pool, Scheduler: sched, Log: log}
	h := NewHandler(log, readyOK, 5*time.Second, []string{"example.com"}, src.Register, status.Register)

	if rec := do(h, "POST", "/api/v1/sources", `{"kind":"remotive","board_token":"all","config":{"category":"data"}}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/api/v1/sources/1/sync", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("sync: %d %s", rec.Code, rec.Body)
	}
	if c := getStatus(t, h).Crawl; c.Settled || c.Queued+c.Running != 1 {
		t.Fatalf("accepted sync not shown: %+v", c)
	}
	select {
	case <-hit:
	case <-time.After(30 * time.Second):
		t.Fatal("the sync never fetched")
	}
	if c := getStatus(t, h).Crawl; c.Running != 1 || c.Queued != 0 || c.Settled {
		t.Fatalf("fetching: %+v", c)
	}
	if rec := do(h, "POST", "/api/v1/sources/1/sync", ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second sync while running: %d", rec.Code)
	}
	if c := getStatus(t, h).Crawl; c.Running != 1 || c.Queued != 0 {
		t.Fatalf("a refused sync left activity: %+v", c)
	}
	unblock()
	src.Wait()
	if c := getStatus(t, h).Crawl; !c.Settled || c.OK != 1 || c.Running+c.Queued+c.Stale != 0 {
		t.Fatalf("after the run: %+v", c)
	}
}
