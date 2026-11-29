package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// TestSafetyAgainstPostgres covers booking parties, SOS alerts and the "driver is busy" check.
func TestSafetyAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	driver, customer, request := uuid.New(), uuid.New(), uuid.New()
	start := time.Now().Add(time.Hour).UTC()

	var tripID, bookingID uuid.UUID
	err := tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		tripID, err = repo.CreateTrip(ctx, repository.NewTrip{
			Ref: "TR-" + uuid.NewString()[:8], DriverID: driver, VehicleID: uuid.New(), VehicleType: "CAR", VehicleName: "Toyota Axio",
			PlateNo: "WP CAR-5521", Origin: repository.Endpoint{Label: "Colombo 03", Lat: 6.9022, Lng: 79.8517},
			Destination: repository.Endpoint{Label: "Negombo", Lat: 7.2083, Lng: 79.8358}, DepartureAt: start, EstArrivalAt: start.Add(time.Hour),
			Price: 120000, Currency: "LKR", Seats: []repository.Seat{{No: 1, Label: "1", Row: 1, Col: 1, Bookable: true}}, FromRequest: &request,
		})
		if err != nil {
			return err
		}
		bookingID, err = repo.CreateBooking(ctx, repository.NewBooking{Ref: "BK-" + uuid.NewString()[:8], TripID: tripID, CustomerID: customer,
			SeatNos: []int{1}, Price: 120000, Currency: "LKR", PaymentMethod: "CASH", IdempotencyKey: "ride-request:" + request.String()})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if trip, _ := repo.Trip(ctx, tripID); trip.Kind != "ON_DEMAND" {
		t.Fatalf("kind: %s", trip.Kind)
	}
	if busy, err := repo.DriverBusy(ctx, driver); err != nil || !busy {
		t.Fatalf("a driver with an accepted ride is busy: %v %v", busy, err)
	}
	if busy, _ := repo.DriverBusy(ctx, uuid.New()); busy {
		t.Fatal("another driver isn't busy")
	}

	p, err := repo.BookingParties(ctx, bookingID)
	if err != nil || p.CustomerID != customer || p.DriverID != driver || p.TripID != tripID || p.Status != "CONFIRMED" {
		t.Fatalf("parties: %+v %v", p, err)
	}
	if _, err := repo.BookingParties(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown booking: %v", err)
	}

	lat, lng := 6.93, 79.86
	var withLocation, without repository.SOS
	err = tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		if withLocation, err = repo.CreateSOS(ctx, bookingID, customer, &lat, &lng); err != nil {
			return err
		}
		without, err = repo.CreateSOS(ctx, bookingID, driver, nil, nil)
		return err
	})
	if err != nil || withLocation.Status != "OPEN" || without.Status != "OPEN" || withLocation.ID == without.ID {
		t.Fatalf("SOS: %+v %+v %v", withLocation, without, err)
	}
	var located bool
	if err := pool.QueryRow(ctx, `SELECT location IS NOT NULL FROM trips.sos_alerts WHERE id = $1`, withLocation.ID).Scan(&located); err != nil || !located {
		t.Fatalf("location stored: %v %v", located, err)
	}
}
