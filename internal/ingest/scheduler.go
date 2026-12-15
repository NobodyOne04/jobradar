package ingest

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/NobodyOne04/jobradar/internal/store"
)

const defaultDBTimeout = 10 * time.Second

// ErrSyncRunning means another sync of the same source holds its lock.
var ErrSyncRunning = errors.New("a sync of this source is already running")

// Scheduler syncs every enabled source whose last successful sync is older than Interval.
// Catch-up after downtime needs no special code: overdue sources are simply due (ADR 0005).
type Scheduler struct {
	Syncer      *Syncer
	Interval    time.Duration // SYNC_INTERVAL
	Concurrency int           // SYNC_CONCURRENCY
	Tick        time.Duration // how often to look for due sources
	Log         *slog.Logger

	once  sync.Once
	slots chan struct{} // at most Concurrency syncs at once, scheduled or manual

	// What is in flight, for GET /api/v1/sync/status (ADR 0017). In memory: one backend
	// process (ADR 0003), so it ends with the process, as the syncs do.
	mu      sync.Mutex
	pending map[int64]int  // accepted syncs per source, waiting or running
	running map[int64]bool // the one sync per source that holds its lock
	gen     uint64         // bumped on every change, so a reader can tell it moved
}

// Activity is "queued" or "running" for each source with a sync in flight, and a generation
// that changes whenever that does.
func (s *Scheduler) Activity() (map[int64]string, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int64]string, len(s.pending))
	for id, n := range s.pending {
		if n > 0 {
			out[id] = "queued"
		}
	}
	for id, r := range s.running {
		if r {
			out[id] = "running"
		}
	}
	return out, s.gen
}

// Enqueue marks a sync of source id as accepted until done is called, so the status shows it
// before it gets a slot or its lock.
func (s *Scheduler) Enqueue(id int64) (done func()) {
	finish := s.enqueue(id)
	return func() { finish(false) }
}

// Accepted is a sync shown as queued from the moment it was accepted; hand it to SyncAccepted.
type Accepted func(ran bool)

// Accept marks a sync of src as accepted (ADR 0017): the API calls it before answering 202,
// the schedule before dispatching, so one entry lives from acceptance to the recorded run.
func (s *Scheduler) Accept(id int64) Accepted { return s.enqueue(id) }

// enqueue returns finish(ran): it ends this attempt once, clearing the running flag in the
// same step when this attempt ran, so a finished sync is never shown as queued in between.
func (s *Scheduler) enqueue(id int64) func(ran bool) {
	s.mu.Lock()
	if s.pending == nil {
		s.pending, s.running = map[int64]int{}, map[int64]bool{}
	}
	s.pending[id]++
	s.gen++
	s.mu.Unlock()
	var once sync.Once
	return func(ran bool) {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if ran {
				delete(s.running, id)
			}
			if s.pending[id]--; s.pending[id] <= 0 {
				delete(s.pending, id)
			}
			s.gen++
		})
	}
}

func (s *Scheduler) setRunning(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running[id] = true
	s.gen++
}

// Run checks for due sources every Tick until ctx is cancelled, then waits for running syncs.
func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(s.Tick)
	defer ticker.Stop()
	for {
		due, err := store.New(s.Syncer.Pool).ListDueSources(ctx, s.Interval.Seconds())
		if err != nil && ctx.Err() == nil {
			s.Log.Error("list due sources", "error", err)
		}
		var wg sync.WaitGroup
		for _, src := range due {
			// A feed in its cooldown is listed as due but would be skipped: never dispatch it,
			// so the status does not show it queued (the check repeats under the lock).
			var tooSoon *TooSoonError
			if err := CheckMinInterval(ctx, s.Syncer.Pool, s.Syncer.Adapters, src, time.Now()); errors.As(err, &tooSoon) {
				continue
			}
			accepted := s.Accept(src.ID) // in /sync/status from the moment it is dispatched
			wg.Go(func() {
				var tooSoon *TooSoonError
				if err := s.SyncAccepted(ctx, src, accepted); err != nil && !errors.Is(err, ErrSyncRunning) &&
					!errors.As(err, &tooSoon) && ctx.Err() == nil {
					s.Log.Warn("sync failed", "source_id", src.ID, "error", err)
				}
			})
		}
		// Due sources stay due until their sync succeeds, so wait for this batch before
		// listing again; otherwise a slow sync would be started twice.
		wg.Wait()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// SyncLocked runs one sync of src. It waits for one of Concurrency slots (shared by the
// schedule and manual syncs), then holds the source's Postgres advisory lock so two syncs of
// one source never overlap, even across processes. The whole sync runs on the one connection
// that holds the lock: a sync never needs a second connection, so a full pool cannot
// deadlock it.
func (s *Scheduler) SyncLocked(ctx context.Context, src store.Source) error {
	return s.SyncAccepted(ctx, src, s.Accept(src.ID))
}

// SyncAccepted is SyncLocked for a sync already accepted with Accept; it ends the entry.
func (s *Scheduler) SyncAccepted(ctx context.Context, src store.Source, finish Accepted) error {
	defer finish(false) // every early return: waited, skipped, or failed before running
	s.once.Do(func() { s.slots = make(chan struct{}, max(1, s.Concurrency)) })
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}

	conn, err := s.Syncer.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	// Session-level lock: it lives on this connection, held until unlock or release.
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", src.ID).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return ErrSyncRunning
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultDBTimeout)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", src.ID)
	}()
	// Checked under the lock, so two callers cannot both pass it.
	if err := CheckMinInterval(ctx, conn, s.Syncer.Adapters, src, time.Now()); err != nil {
		return err
	}
	s.setRunning(src.ID)
	_, err = s.Syncer.SyncOn(ctx, conn, src)
	finish(true) // before the unlock: done as soon as the run is recorded
	return err
}
