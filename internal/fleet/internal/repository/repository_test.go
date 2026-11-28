package repository_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
)

// TestRepositoryAgainstPostgres runs every fleet query on a real database as msr_core_app,
// including the plate and live-document unique indexes the service relies on.
func TestRepositoryAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	owner, stranger := uuid.New(), uuid.New()

	vt, err := repo.VehicleType(ctx, "VAN")
	if err != nil || vt.MaxCapacity != 18 || !vt.SeatSelection || !vt.Active {
		t.Fatalf("van type: %+v %v", vt, err)
	}
	if _, err := repo.VehicleType(ctx, "BOAT"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown type: %v", err)
	}
	if _, err := repo.TemplateLayout(ctx, "VAN", 15); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no templates in a fresh database: %v", err)
	}

	van := repository.NewVehicle{OwnerID: owner, TypeCode: "VAN", Make: "Toyota", Model: "HiAce", PlateNo: "WP CAB-1234", PlateNormalized: "WPCAB1234", Capacity: 15}
	var vehicleID uuid.UUID
	err = tx.InTx(ctx, func(ctx context.Context) error {
		layout, err := repo.CreateLayout(ctx, vanLayout(15))
		if err != nil {
			return err
		}
		van.SeatLayoutID = &layout
		vehicleID, err = repo.CreateVehicle(ctx, van)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	v, err := repo.Vehicle(ctx, owner, vehicleID)
	if err != nil || v.Status != "DRAFT" || !v.IsOwner || v.Layout == nil || *v.Layout != (repository.Layout{Rows: 6, Cols: 3, Seats: 15}) {
		t.Fatalf("vehicle: %+v %v", v, err)
	}
	var seats int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM fleet.seat_layout_seats WHERE layout_id = $1 AND is_bookable`, *van.SeatLayoutID).Scan(&seats); err != nil || seats != 15 {
		t.Fatalf("bookable seats: %d %v", seats, err)
	}
	if _, err := repo.Vehicle(ctx, stranger, vehicleID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("someone else's vehicle: %v", err)
	}
	if vs, err := repo.Vehicles(ctx, owner); err != nil || len(vs) != 1 || vs[0].ID != vehicleID {
		t.Fatalf("vehicles: %+v %v", vs, err)
	}

	// One plate, one active vehicle.
	if taken, err := repo.PlateTaken(ctx, "WPCAB1234"); err != nil || !taken {
		t.Fatalf("plate taken: %v %v", taken, err)
	}
	err = tx.InTx(ctx, func(ctx context.Context) error {
		copy := van
		copy.OwnerID, copy.SeatLayoutID = stranger, nil
		_, err := repo.CreateVehicle(ctx, copy)
		return err
	})
	if !errors.Is(err, repository.ErrPlateTaken) {
		t.Fatalf("same plate: %v", err)
	}

	// Documents: a new one supersedes the live one of its type.
	expiry := time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC)
	add := func(key string) repository.Document {
		t.Helper()
		var d repository.Document
		err := tx.InTx(ctx, func(ctx context.Context) error {
			var err error
			d, err = repo.AddDocument(ctx, repository.NewDocument{
				VehicleID: vehicleID, Type: "INSURANCE", NumberHint: "••••8812", ExpiresOn: &expiry,
				Files: []repository.File{
					{Kind: "DOCUMENT_FRONT", ObjectKey: key + "/front", ContentType: "image/jpeg", Size: 12, SHA256: make([]byte, 32)},
					{Kind: "DOCUMENT_BACK", ObjectKey: key + "/back", ContentType: "image/jpeg", Size: 12, SHA256: make([]byte, 32)},
				},
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	add("uploads/x/1")
	second := add("uploads/x/2")
	docs, err := repo.Documents(ctx, []uuid.UUID{vehicleID})
	if err != nil || len(docs) != 1 || docs[0].ID != second.ID || docs[0].ExpiresOn == nil || !docs[0].ExpiresOn.Equal(expiry) {
		t.Fatalf("documents: %+v %v", docs, err)
	}

	// Status changes are guarded by the expected status.
	if err := tx.InTx(ctx, func(ctx context.Context) error { return repo.SetStatus(ctx, vehicleID, "DRAFT", "PENDING_REVIEW") }); err != nil {
		t.Fatal(err)
	}
	if err := tx.InTx(ctx, func(ctx context.Context) error { return repo.SetStatus(ctx, vehicleID, "DRAFT", "PENDING_REVIEW") }); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("stale status change: %v", err)
	}
}

// vanLayout fills a three-column grid row by row, skipping the driver's cell (row 1, column 3).
// The service builds the real default layouts; this only needs to be valid.
func vanLayout(seats int) repository.NewLayout {
	l := repository.NewLayout{TypeCode: "VAN", Name: "Test van", TotalSeats: seats, Cols: 3}
	l.Seats = append(l.Seats, repository.LayoutSeat{No: 0, Label: "Driver", Row: 1, Col: 3, Kind: "DRIVER"})
	for n := 1; n <= seats; n++ {
		cell := n - 1
		if cell >= 2 {
			cell++ // the driver's cell
		}
		l.Seats = append(l.Seats, repository.LayoutSeat{No: n, Label: fmt.Sprint(n), Row: 1 + cell/3, Col: 1 + cell%3, Kind: "STANDARD", Bookable: true})
	}
	l.Rows = l.Seats[len(l.Seats)-1].Row
	return l
}
