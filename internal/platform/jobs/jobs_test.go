package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/platform/jobs"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)) }

// TestRunOnce: a run is the SYSTEM actor with a job request id; a held lock skips it (JOB-03); a
// panic becomes an error; an unknown name is refused.
func TestRunOnce(t *testing.T) {
	locks := &jobs.MemoryLocks{}
	r := jobs.New(quiet(), locks)
	var kind, request string
	r.Add(jobs.Job{Name: "test.ok", Every: time.Minute, Run: func(ctx context.Context) error {
		kind, request = reqctx.ActorKind(ctx), reqctx.RequestID(ctx)
		return nil
	}}, jobs.Job{Name: "test.panic", Every: time.Minute, Run: func(context.Context) error { panic("boom") }})
	ctx := context.Background()

	if ran, err := r.RunOnce(ctx, "test.ok"); err != nil || !ran || kind != "SYSTEM" || !strings.HasPrefix(request, "job:test.ok:") {
		t.Fatalf("run: %v %v kind %q request %q", ran, err, kind, request)
	}
	unlock, ok, _ := locks.TryLock(ctx, "test.ok") // another instance runs it
	if !ok {
		t.Fatal("lock")
	}
	if ran, err := r.RunOnce(ctx, "test.ok"); err != nil || ran {
		t.Fatalf("JOB-03 while locked: %v %v", ran, err)
	}
	unlock()
	if ran, err := r.RunOnce(ctx, "test.ok"); err != nil || !ran {
		t.Fatalf("after unlock: %v %v", ran, err)
	}
	if _, err := r.RunOnce(ctx, "test.panic"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("panic: %v", err)
	}
	if _, ok, _ := locks.TryLock(ctx, "test.panic"); !ok {
		t.Fatal("a panicking run kept its lock")
	}
	if _, err := r.RunOnce(ctx, "nope"); !errors.Is(err, jobs.ErrUnknownJob) {
		t.Fatalf("unknown: %v", err)
	}
}

// TestStart runs jobs on their interval until the context ends; wait returns after the last run.
func TestStart(t *testing.T) {
	r := jobs.New(quiet(), &jobs.MemoryLocks{})
	var runs atomic.Int32
	r.Add(jobs.Job{Name: "test.tick", Every: 5 * time.Millisecond, Run: func(context.Context) error {
		runs.Add(1)
		return errors.New("logged, then tried again")
	}})
	ctx, cancel := context.WithCancel(context.Background())
	wait := r.Start(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for runs.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	wait()
	if n := runs.Load(); n < 3 {
		t.Fatalf("runs: %d", n)
	}
}

// TestPGLocksAgainstPostgres: an advisory lock is held by one session at a time (JOB-03).
func TestPGLocksAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	locks := jobs.PGLocks{Pool: pool}
	ctx := context.Background()
	unlock, ok, err := locks.TryLock(ctx, "test.lock")
	if err != nil || !ok {
		t.Fatalf("first: %v %v", ok, err)
	}
	if _, ok, err := locks.TryLock(ctx, "test.lock"); err != nil || ok {
		t.Fatalf("second instance: %v %v", ok, err)
	}
	if u, ok, err := locks.TryLock(ctx, "test.other"); err != nil || !ok {
		t.Fatalf("another job: %v %v", ok, err)
	} else {
		u()
	}
	unlock()
	if u, ok, err := locks.TryLock(ctx, "test.lock"); err != nil || !ok {
		t.Fatalf("after unlock: %v %v", ok, err)
	} else {
		u()
	}
}
