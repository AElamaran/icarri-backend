package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// TestAdminAgainstPostgres runs the staff review queries on a real database as msr_core_app:
// the queue, files, document review and vehicle decisions guarded by the expected status.
func TestAdminAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	staff := reqctx.WithActorKind(ctx, "STAFF")
	owner, reviewer := uuid.New(), uuid.New()

	var vehicleID uuid.UUID
	var doc repository.Document
	expiry := time.Now().AddDate(1, 0, 0).UTC().Truncate(24 * time.Hour)
	err := tx.InTx(ctx, func(ctx context.Context) error {
		layout, err := repo.CreateLayout(ctx, vanLayout(15))
		if err != nil {
			return err
		}
		vehicleID, err = repo.CreateVehicle(ctx, repository.NewVehicle{OwnerID: owner, TypeCode: "VAN", Make: "Toyota", Model: "HiAce",
			PlateNo: "WP CAB-5555", PlateNormalized: "WPCAB5555", Capacity: 15, SeatLayoutID: &layout})
		if err != nil {
			return err
		}
		doc, err = repo.AddDocument(ctx, repository.NewDocument{VehicleID: vehicleID, Type: "INSURANCE", NumberHint: "••••1234", ExpiresOn: &expiry,
			Files: []repository.File{{Kind: "DOCUMENT_FRONT", ObjectKey: "uploads/v/front", ContentType: "image/jpeg", Size: 12, SHA256: make([]byte, 32)}}})
		if err != nil {
			return err
		}
		return repo.SetStatus(ctx, vehicleID, "DRAFT", "PENDING_REVIEW")
	})
	if err != nil {
		t.Fatal(err)
	}

	pending, plate := "PENDING_REVIEW", "WPCAB5555"
	if vs, err := repo.AdminVehicles(ctx, &pending, nil, nil, 10); err != nil || len(vs) != 1 || vs[0].ID != vehicleID {
		t.Fatalf("queue: %+v %v", vs, err)
	}
	if vs, err := repo.AdminVehicles(ctx, nil, &plate, nil, 10); err != nil || len(vs) != 1 {
		t.Fatalf("by plate: %+v %v", vs, err)
	}
	if vs, err := repo.AdminVehicles(ctx, &pending, nil, &repository.Cursor{At: time.Now().Add(time.Hour), ID: uuid.Nil}, 10); err != nil || len(vs) != 0 {
		t.Fatalf("after the last page: %+v %v", vs, err)
	}
	if v, err := repo.AdminVehicle(ctx, vehicleID); err != nil || v.OwnerID != owner || v.Layout == nil {
		t.Fatalf("vehicle: %+v %v", v, err)
	}
	if _, err := repo.AdminVehicle(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown vehicle: %v", err)
	}
	if vs, err := repo.OwnerVehicles(ctx, owner); err != nil || len(vs) != 1 {
		t.Fatalf("owner's vehicles: %+v %v", vs, err)
	}

	files, err := repo.DocumentFiles(ctx, []uuid.UUID{doc.ID})
	if err != nil || len(files) != 1 || files[0].DocumentID != doc.ID || files[0].ContentType != "image/jpeg" {
		t.Fatalf("files: %+v %v", files, err)
	}
	if key, err := repo.FileKey(ctx, files[0].ID); err != nil || key != "uploads/v/front" {
		t.Fatalf("file key: %q %v", key, err)
	}
	if _, err := repo.FileKey(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown file: %v", err)
	}

	// Reviewing a document, then deciding the vehicle; both are guarded by the expected status.
	err = tx.InTx(staff, func(ctx context.Context) error {
		d, err := repo.LockDocument(ctx, doc.ID)
		if err != nil || d.Status != "PENDING" || d.VehicleID != vehicleID {
			t.Errorf("locked document: %+v %v", d, err)
		}
		return repo.ReviewDocument(ctx, doc.ID, "APPROVED", reviewer, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.InTx(staff, func(ctx context.Context) error {
		return repo.ReviewDocument(ctx, doc.ID, "APPROVED", reviewer, nil)
	}); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("review twice: %v", err)
	}
	if _, err := repo.LockDocument(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown document: %v", err)
	}

	reason := "Plate unreadable"
	if err := tx.InTx(staff, func(ctx context.Context) error {
		return repo.DecideVehicle(ctx, vehicleID, []string{"PENDING_REVIEW"}, "REJECTED", reviewer, &reason)
	}); err != nil {
		t.Fatal(err)
	}
	if v, _ := repo.AdminVehicle(ctx, vehicleID); v.Status != "REJECTED" || v.RejectionReason == nil || *v.RejectionReason != reason {
		t.Fatalf("rejected: %+v", v)
	}
	if err := tx.InTx(staff, func(ctx context.Context) error {
		return repo.DecideVehicle(ctx, vehicleID, []string{"REJECTED"}, "APPROVED", reviewer, nil)
	}); err != nil {
		t.Fatal(err)
	}
	var approvedBy uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT approved_by_user_id FROM fleet.vehicles WHERE id = $1 AND approved_at IS NOT NULL AND rejection_reason IS NULL`,
		vehicleID).Scan(&approvedBy); err != nil || approvedBy != reviewer {
		t.Fatalf("approval stamp: %v %v", approvedBy, err)
	}
	if err := tx.InTx(staff, func(ctx context.Context) error {
		return repo.DecideVehicle(ctx, vehicleID, []string{"PENDING_REVIEW"}, "APPROVED", reviewer, nil)
	}); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("stale decision: %v", err)
	}
}

// TestVehicleTypesAgainstPostgres edits a vehicle type as staff do; the database keeps the
// default capacity within the maximum.
func TestVehicleTypesAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := reqctx.WithActorKind(context.Background(), "STAFF")
	all, err := repo.AllVehicleTypes(ctx)
	if err != nil || len(all) != 5 {
		t.Fatalf("all types: %+v %v", all, err)
	}
	off, order, name := false, 9, "Mini bus"
	var bus repository.VehicleType
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		bus, err = repo.UpdateVehicleType(ctx, "BUS", repository.VehicleTypeChange{Name: &name, SortOrder: &order, Active: &off})
		return err
	}); err != nil || bus.Name != name || bus.Active || bus.SortOrder != 9 || !bus.SeatSelection {
		t.Fatalf("bus: %+v %v", bus, err)
	}
	if active, _ := repo.VehicleTypes(ctx); len(active) != 4 {
		t.Fatalf("active types: %+v", active)
	}
	tooMany := 70
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		_, err := repo.UpdateVehicleType(ctx, "VAN", repository.VehicleTypeChange{DefaultCapacity: &tooMany})
		return err
	}); err == nil {
		t.Fatal("a default above the maximum was stored")
	}
	if _, err := repo.UpdateVehicleType(ctx, "BOAT", repository.VehicleTypeChange{Active: &off}); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown type: %v", err)
	}
}
