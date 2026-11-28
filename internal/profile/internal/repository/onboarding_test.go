package repository_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// TestOnboardingAgainstPostgres runs the onboarding queries on a real database as msr_core_app,
// including the unique indexes the service relies on (ONB-04) and the status history trigger.
func TestOnboardingAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	driver, other := uuid.New(), uuid.New()

	newDoc := func(owner uuid.UUID, bidx string, key string) repository.NewDriverDocument {
		return repository.NewDriverDocument{
			DriverID: owner, Type: "NIC", NumberEnc: []byte("ciphertext"), NumberBidx: []byte(bidx), NumberHint: "••••5678",
			Files: []repository.DocumentFile{{Side: "SINGLE", ObjectKey: key, ContentType: "application/pdf", Size: 15, SHA256: make([]byte, 32)}},
		}
	}

	var first repository.DriverDocument
	err := tx.InTx(ctx, func(ctx context.Context) error {
		for _, id := range []uuid.UUID{driver, other} {
			if err := repo.CreateProfile(ctx, id, repository.Names{FullName: "Test Driver"}); err != nil {
				return err
			}
			if err := repo.CreateDriver(ctx, id, "INDIVIDUAL", nil); err != nil {
				return err
			}
		}
		var err error
		first, err = repo.AddDriverDocument(ctx, newDoc(driver, "bidx-1", "uploads/a/1"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != "PENDING" || first.NumberHint != "••••5678" || first.CreatedAt.IsZero() {
		t.Fatalf("document: %+v", first)
	}

	if taken, err := repo.DocumentNumberTaken(ctx, other, "NIC", []byte("bidx-1")); err != nil || !taken {
		t.Fatalf("taken for another driver: %v %v", taken, err)
	}
	if taken, err := repo.DocumentNumberTaken(ctx, driver, "NIC", []byte("bidx-1")); err != nil || taken {
		t.Fatalf("not taken for its own driver: %v %v", taken, err)
	}

	// The unique index stops a second account using the number, even past the service's check.
	err = tx.InTx(ctx, func(ctx context.Context) error {
		_, err := repo.AddDriverDocument(ctx, newDoc(other, "bidx-1", "uploads/b/1"))
		return err
	})
	if !errors.Is(err, repository.ErrNumberTaken) {
		t.Fatalf("same number, other account: %v", err)
	}

	// A new NIC supersedes the old one.
	var second repository.DriverDocument
	err = tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		second, err = repo.AddDriverDocument(ctx, newDoc(driver, "bidx-1", "uploads/a/2"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	docs, err := repo.DriverDocuments(ctx, driver)
	if err != nil || len(docs) != 1 || docs[0].ID != second.ID {
		t.Fatalf("documents: %+v %v", docs, err)
	}

	// Status changes are guarded by the expected status and recorded in the history.
	if r, err := repo.DriverRejection(ctx, driver); err != nil || r != nil {
		t.Fatalf("no rejection yet: %v %v", r, err)
	}
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		return repo.SetDriverStatus(ctx, driver, "ONBOARDING", "PENDING_REVIEW")
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		return repo.SetDriverStatus(ctx, driver, "ONBOARDING", "PENDING_REVIEW")
	}); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("stale status change: %v", err)
	}
	reject := reqctx.WithReason(reqctx.WithActorKind(ctx, "STAFF"), "Blurred licence")
	if err := tx.InTx(reject, func(ctx context.Context) error {
		return repo.SetDriverStatus(ctx, driver, "PENDING_REVIEW", "REJECTED")
	}); err != nil {
		t.Fatal(err)
	}
	if r, err := repo.DriverRejection(ctx, driver); err != nil || r == nil || *r != "Blurred licence" {
		t.Fatalf("rejection reason: %v %v", r, err)
	}
	if d, _ := repo.Driver(ctx, driver); d.Status != "REJECTED" {
		t.Fatalf("status: %s", d.Status)
	}
}
