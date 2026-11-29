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

// TestAdminAgainstPostgres runs the staff review queries on a real database as msr_core_app: the
// queue with its filters, documents with files, document review and driver decisions, with the
// rejection reason read back from the status history.
func TestAdminAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	staff := reqctx.WithActorKind(ctx, "STAFF")
	driver, other, reviewer := uuid.New(), uuid.New(), uuid.New()

	var nic repository.DriverDocument
	err := tx.InTx(ctx, func(ctx context.Context) error {
		for id, name := range map[uuid.UUID]string{driver: "Kasun 100% Perera", other: "Nuwan Silva"} {
			if err := repo.CreateProfile(ctx, id, repository.Names{FullName: name}); err != nil {
				return err
			}
			if err := repo.CreateDriver(ctx, id, "INDIVIDUAL", nil); err != nil {
				return err
			}
		}
		var err error
		nic, err = repo.AddDriverDocument(ctx, repository.NewDriverDocument{
			DriverID: driver, Type: "NIC", NumberEnc: []byte("ciphertext"), NumberBidx: []byte("bidx-admin"), NumberHint: "••••5678",
			Files: []repository.DocumentFile{
				{Side: "FRONT", ObjectKey: "uploads/d/front", ContentType: "image/jpeg", Size: 10, SHA256: make([]byte, 32)},
				{Side: "BACK", ObjectKey: "uploads/d/back", ContentType: "image/jpeg", Size: 11, SHA256: make([]byte, 32)},
			},
		})
		if err != nil {
			return err
		}
		return repo.SetDriverStatus(ctx, driver, "ONBOARDING", "PENDING_REVIEW")
	})
	if err != nil {
		t.Fatal(err)
	}

	// The queue and its filters; LIKE wildcards in a name are matched literally.
	pending, literal, wildcard := "PENDING_REVIEW", "100%", "%"
	ds, err := repo.AdminDrivers(ctx, repository.DriverFilter{Status: &pending}, nil, 10)
	if err != nil || len(ds) != 1 || ds[0].UserID != driver || ds[0].SubmittedAt == nil || !ds[0].SortAt.Equal(*ds[0].SubmittedAt) {
		t.Fatalf("queue: %+v %v", ds, err)
	}
	if ds, err := repo.AdminDrivers(ctx, repository.DriverFilter{Name: &literal}, nil, 10); err != nil || len(ds) != 1 {
		t.Fatalf("name search: %+v %v", ds, err)
	}
	if ds, err := repo.AdminDrivers(ctx, repository.DriverFilter{Name: &wildcard}, nil, 10); err != nil || len(ds) != 1 {
		t.Fatalf("a %% is literal: %+v %v", ds, err)
	}
	if ds, err := repo.AdminDrivers(ctx, repository.DriverFilter{UserIDs: []uuid.UUID{other}}, nil, 10); err != nil || len(ds) != 1 || ds[0].Status != "ONBOARDING" {
		t.Fatalf("by id: %+v %v", ds, err)
	}
	all, err := repo.AdminDrivers(ctx, repository.DriverFilter{}, nil, 1)
	if err != nil || len(all) != 1 {
		t.Fatalf("first page: %+v %v", all, err)
	}
	if rest, err := repo.AdminDrivers(ctx, repository.DriverFilter{}, &repository.Cursor{At: all[0].SortAt, ID: all[0].UserID}, 10); err != nil ||
		len(rest) != 1 || rest[0].UserID == all[0].UserID {
		t.Fatalf("second page: %+v %v", rest, err)
	}
	if _, err := repo.AdminDriverByID(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown driver: %v", err)
	}

	docs, err := repo.AdminDocuments(ctx, driver)
	if err != nil || len(docs) != 1 || docs[0].ID != nic.ID || len(docs[0].Files) != 2 || docs[0].DriverID != driver {
		t.Fatalf("documents: %+v %v", docs, err)
	}
	if key, err := repo.FileKey(ctx, docs[0].Files[0].ID); err != nil || key != "uploads/d/back" && key != "uploads/d/front" {
		t.Fatalf("file key: %q %v", key, err)
	}
	if _, err := repo.FileKey(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown file: %v", err)
	}

	// Document review is guarded by PENDING.
	err = tx.InTx(staff, func(ctx context.Context) error {
		owner, docType, status, err := repo.LockDocument(ctx, nic.ID)
		if err != nil || owner != driver || docType != "NIC" || status != "PENDING" {
			t.Errorf("locked document: %v %s %s %v", owner, docType, status, err)
		}
		return repo.ReviewDocument(ctx, nic.ID, "APPROVED", reviewer, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.InTx(staff, func(ctx context.Context) error {
		return repo.ReviewDocument(ctx, nic.ID, "REJECTED", reviewer, &literal)
	}); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("review twice: %v", err)
	}
	if docs, _ := repo.AdminDocuments(ctx, driver); docs[0].Status != "APPROVED" || docs[0].ReviewedAt == nil {
		t.Fatalf("reviewed: %+v", docs[0])
	}

	// Decisions: rejected with the request's reason, then approved, suspended and reinstated.
	decide := func(reason string, from []string, to string, suspend *string) error {
		return tx.InTx(reqctx.WithReason(staff, reason), func(ctx context.Context) error {
			if _, err := repo.LockDriver(ctx, driver); err != nil {
				return err
			}
			return repo.DecideDriver(ctx, driver, from, to, reviewer, suspend)
		})
	}
	if err := decide("Licence missing", []string{"PENDING_REVIEW"}, "REJECTED", nil); err != nil {
		t.Fatal(err)
	}
	if d, _ := repo.AdminDriverByID(ctx, driver); d.Status != "REJECTED" || d.RejectionReason == nil || *d.RejectionReason != "Licence missing" {
		t.Fatalf("rejected: %+v", d)
	}
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		return repo.SetDriverStatus(ctx, driver, "REJECTED", "PENDING_REVIEW")
	}); err != nil {
		t.Fatal(err)
	}
	if err := decide("Documents checked", []string{"PENDING_REVIEW"}, "APPROVED", nil); err != nil {
		t.Fatal(err)
	}
	first, _ := repo.AdminDriverByID(ctx, driver)
	if first.Status != "APPROVED" || first.ApprovedAt == nil {
		t.Fatalf("approved: %+v", first)
	}
	why := "Repeated late cancellations"
	if err := decide(why, []string{"APPROVED"}, "SUSPENDED", &why); err != nil {
		t.Fatal(err)
	}
	if d, _ := repo.AdminDriverByID(ctx, driver); d.Status != "SUSPENDED" || d.SuspendedReason == nil || *d.SuspendedReason != why {
		t.Fatalf("suspended: %+v", d)
	}
	if err := decide("Appeal accepted", []string{"SUSPENDED"}, "APPROVED", nil); err != nil {
		t.Fatal(err)
	}
	if d, _ := repo.AdminDriverByID(ctx, driver); d.Status != "APPROVED" || d.SuspendedReason != nil || !d.ApprovedAt.Equal(*first.ApprovedAt) {
		t.Fatalf("reinstated keeps the first approval: %+v", d)
	}
	if err := decide("Again", []string{"SUSPENDED"}, "APPROVED", nil); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("stale decision: %v", err)
	}
	if _, err := repo.LockDriver(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("lock unknown driver: %v", err)
	}
}

// TestUsersAgainstPostgres runs the staff user queries: search by name and the profile facts.
func TestUsersAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	customer, driver := uuid.New(), uuid.New()
	err := tx.InTx(ctx, func(ctx context.Context) error {
		if err := repo.CreateProfile(ctx, customer, repository.Names{FullName: "Ravi Kumar"}); err != nil {
			return err
		}
		if err := repo.CreateProfile(ctx, driver, repository.Names{FullName: "Ravindu Silva"}); err != nil {
			return err
		}
		return repo.CreateDriver(ctx, driver, "INDIVIDUAL", nil)
	})
	if err != nil {
		t.Fatal(err)
	}

	users, err := repo.UsersByName(ctx, "ravi", nil, 10)
	if err != nil || len(users) != 2 || users[0].CreatedAt.IsZero() {
		t.Fatalf("by name: %+v %v", users, err)
	}
	if page, err := repo.UsersByName(ctx, "ravi", &repository.Cursor{At: users[0].CreatedAt, ID: users[0].UserID}, 10); err != nil ||
		len(page) != 1 || page[0].UserID != users[1].UserID {
		t.Fatalf("second page: %+v %v", page, err)
	}
	if none, err := repo.UsersByName(ctx, "_", nil, 10); err != nil || len(none) != 0 {
		t.Fatalf("an underscore is literal: %+v %v", none, err)
	}

	f, err := repo.UserFacts(ctx, customer)
	if err != nil || f.FullName != "Ravi Kumar" || !f.CashAllowed || f.DriverStatus != nil {
		t.Fatalf("customer facts: %+v %v", f, err)
	}
	if f, err := repo.UserFacts(ctx, driver); err != nil || f.DriverStatus == nil || *f.DriverStatus != "ONBOARDING" {
		t.Fatalf("driver facts: %+v %v", f, err)
	}
	if _, err := repo.UserFacts(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no profile yet: %v", err)
	}
}
