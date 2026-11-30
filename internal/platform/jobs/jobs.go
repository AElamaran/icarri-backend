// Package jobs runs background work on a timer inside a program (ADR 0008). Each job runs at most
// once at a time across every instance: a run takes a PostgreSQL advisory lock named after the job
// and is skipped while another instance holds it. Runs use the SYSTEM actor and a request id
// "job:<name>:<uuid>", so audit columns and logs show them.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Job is a named function run every interval. Run must be idempotent and work in small batches.
type Job struct {
	Name  string // module.action, such as chat.close
	Every time.Duration
	Run   func(ctx context.Context) error
}

// Locker takes a named lock shared by every instance.
type Locker interface {
	// TryLock takes the lock; ok is false while someone else holds it. unlock releases it.
	TryLock(ctx context.Context, name string) (unlock func(), ok bool, err error)
}

// ErrUnknownJob is returned by RunOnce for a name that isn't registered.
var ErrUnknownJob = errors.New("jobs: unknown job")

// Runner runs registered jobs.
type Runner struct {
	log   *slog.Logger
	locks Locker
	jobs  []Job
}

// New returns a runner that takes its locks from locks.
func New(log *slog.Logger, locks Locker) *Runner { return &Runner{log: log, locks: locks} }

// Add registers jobs. Call it before Start.
func (r *Runner) Add(jobs ...Job) { r.jobs = append(r.jobs, jobs...) }

// Names lists the registered jobs.
func (r *Runner) Names() []string {
	out := make([]string, len(r.jobs))
	for i, j := range r.jobs {
		out[i] = j.Name
	}
	return out
}

// Start runs every job on its interval until ctx is done; wait blocks until the runs in flight end.
// The first run of each job starts after a short random delay, so instances don't all start at once.
func (r *Runner) Start(ctx context.Context) (wait func()) {
	var wg sync.WaitGroup
	for _, j := range r.jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			delay := time.Duration(rand.Int64N(int64(min(j.Every, time.Second)) + 1))
			t := time.NewTimer(delay)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
				r.run(ctx, j)
				t.Reset(j.Every)
			}
		}()
	}
	return wg.Wait
}

// RunOnce runs one job now, under its lock (tests and manual runs). It reports whether it ran.
func (r *Runner) RunOnce(ctx context.Context, name string) (bool, error) {
	for _, j := range r.jobs {
		if j.Name == name {
			return r.runLocked(ctx, j)
		}
	}
	return false, fmt.Errorf("%w: %s", ErrUnknownJob, name)
}

func (r *Runner) run(ctx context.Context, j Job) {
	if _, err := r.runLocked(ctx, j); err != nil && ctx.Err() == nil {
		r.log.ErrorContext(ctx, "job failed", "job", j.Name, "error", err)
	}
}

func (r *Runner) runLocked(ctx context.Context, j Job) (ran bool, err error) {
	unlock, ok, err := r.locks.TryLock(ctx, j.Name)
	if err != nil || !ok {
		return false, err
	}
	defer unlock()
	ctx = reqctx.WithRequestID(reqctx.WithActorKind(ctx, "SYSTEM"), "job:"+j.Name+":"+uuid.NewString())
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("jobs: %s panicked: %v", j.Name, p)
		}
	}()
	start := time.Now()
	err = j.Run(ctx)
	if d := time.Since(start); d > j.Every && err == nil {
		r.log.WarnContext(ctx, "job ran longer than its interval", "job", j.Name, "took", d.String())
	}
	return true, err
}

// PGLocks takes session advisory locks on a dedicated connection, held while the job runs.
type PGLocks struct{ Pool *pgxpool.Pool }

// lockKey turns a job name into an advisory lock key; the prefix keeps it apart from other uses.
func lockKey(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("icarri.jobs:" + name))
	return int64(h.Sum64())
}

// TryLock implements Locker.
func (l PGLocks) TryLock(ctx context.Context, name string) (func(), bool, error) {
	conn, err := l.Pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	key := lockKey(name)
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
		conn.Release()
		return nil, false, err
	}
	if !ok {
		conn.Release()
		return nil, false, nil
	}
	return func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, key); err != nil {
			// The lock dies with the session, so drop the connection rather than reuse it.
			_ = conn.Conn().Close(context.WithoutCancel(ctx))
		}
		conn.Release()
	}, true, nil
}

// MemoryLocks is a Locker for one process (tests).
type MemoryLocks struct {
	mu   sync.Mutex
	held map[string]bool
}

// TryLock implements Locker.
func (l *MemoryLocks) TryLock(_ context.Context, name string) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held == nil {
		l.held = map[string]bool{}
	}
	if l.held[name] {
		return nil, false, nil
	}
	l.held[name] = true
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.held, name)
	}, true, nil
}
