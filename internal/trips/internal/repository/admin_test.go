package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// TestAdminAgainstPostgres runs the staff lookups and SOS handling on a real database as
// msr_core_app.
func TestAdminAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := reqctx.WithActorKind(context.Background(), "STAFF")
	driver, customer, staff := uuid.New(), uuid.New(), uuid.New()
	start := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	tripRef, bookingRef := "TR-"+uuid.NewString()[:8], "BK-"+uuid.NewString()[:8]

	var tripID, bookingID uuid.UUID
	var alert repository.SOS
	err := tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		tripID, err = repo.CreateTrip(ctx, repository.NewTrip{
			Ref: tripRef, DriverID: driver, VehicleID: uuid.New(), VehicleType: "CAR", VehicleName: "Toyota Axio",
			PlateNo: "WP CAR-7001", Origin: repository.Endpoint{Label: "Colombo 03", Lat: 6.9022, Lng: 79.8517},
			Destination: repository.Endpoint{Label: "Negombo", Lat: 7.2083, Lng: 79.8358}, DepartureAt: start, EstArrivalAt: start.Add(time.Hour),
			Price: 120000, Currency: "LKR", Seats: []repository.Seat{{No: 1, Label: "1", Row: 1, Col: 1, Bookable: true}},
		})
		if err != nil {
			return err
		}
		bookingID, err = repo.CreateBooking(ctx, repository.NewBooking{Ref: bookingRef, TripID: tripID, CustomerID: customer,
			SeatNos: []int{1}, Price: 120000, Currency: "LKR", PaymentMethod: "CASH", IdempotencyKey: uuid.NewString()})
		if err != nil {
			return err
		}
		lat, lng := 6.93, 79.86
		alert, err = repo.CreateSOS(ctx, bookingID, customer, &lat, &lng)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Trips by reference, or by driver and departure window; newest departure first.
	from, to := start.Add(-time.Hour), start.Add(time.Hour)
	for name, f := range map[string]repository.TripFilter{
		"ref": {Ref: &tripRef}, "driver and day": {DriverID: &driver, From: &from, To: &to}, "all": {},
	} {
		if ts, err := repo.AdminTrips(ctx, f, nil, 10); err != nil || len(ts) != 1 || ts[0].ID != tripID {
			t.Fatalf("trips by %s: %+v %v", name, ts, err)
		}
	}
	later := start.Add(2 * time.Hour)
	if ts, err := repo.AdminTrips(ctx, repository.TripFilter{DriverID: &driver, From: &to, To: &later}, nil, 10); err != nil || len(ts) != 0 {
		t.Fatalf("trips outside the window: %+v %v", ts, err)
	}
	if ts, err := repo.AdminTrips(ctx, repository.TripFilter{}, &repository.Cursor{At: start, ID: tripID}, 10); err != nil || len(ts) != 0 {
		t.Fatalf("trips after the last: %+v %v", ts, err)
	}

	// Bookings by reference, customer or trip.
	for name, f := range map[string]repository.BookingFilter{"ref": {Ref: &bookingRef}, "customer": {CustomerID: &customer}, "trip": {TripID: &tripID}} {
		if bs, err := repo.AdminBookings(ctx, f, nil, 10); err != nil || len(bs) != 1 || bs[0].ID != bookingID || bs[0].CreatedAt.IsZero() {
			t.Fatalf("bookings by %s: %+v %v", name, bs, err)
		}
	}
	other := uuid.New()
	if bs, err := repo.AdminBookings(ctx, repository.BookingFilter{CustomerID: &other}, nil, 10); err != nil || len(bs) != 0 {
		t.Fatalf("someone else's bookings: %+v %v", bs, err)
	}

	// SOS: the queue, then acknowledged and resolved, each guarded by the status.
	open, err := repo.SOSAlerts(ctx, "OPEN", nil, 10)
	if err != nil || len(open) != 1 || open[0].ID != alert.ID || open[0].BookingRef != bookingRef || open[0].CustomerID != customer ||
		open[0].RaisedBy != customer || open[0].Lat == nil || *open[0].Lat < 6.92 {
		t.Fatalf("open alerts: %+v %v", open, err)
	}
	change := func(fn func(ctx context.Context) error) error { return tx.InTx(ctx, fn) }
	if err := change(func(ctx context.Context) error { return repo.AcknowledgeSOS(ctx, alert.ID, staff) }); err != nil {
		t.Fatal(err)
	}
	if err := change(func(ctx context.Context) error { return repo.AcknowledgeSOS(ctx, alert.ID, staff) }); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("acknowledge twice: %v", err)
	}
	if err := change(func(ctx context.Context) error { return repo.AcknowledgeSOS(ctx, uuid.New(), staff) }); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("acknowledge unknown: %v", err)
	}
	if err := change(func(ctx context.Context) error {
		return repo.ResolveSOS(ctx, alert.ID, "RESOLVED", "Called back; all fine.", uuid.New())
	}); err != nil {
		t.Fatal(err)
	}
	a, err := repo.SOSAlertByID(ctx, alert.ID)
	if err != nil || a.Status != "RESOLVED" || a.AcknowledgedBy == nil || *a.AcknowledgedBy != staff || a.AcknowledgedAt == nil ||
		a.ResolvedAt == nil || a.Notes == nil {
		t.Fatalf("resolved (the first acknowledger is kept): %+v %v", a, err)
	}
	if err := change(func(ctx context.Context) error { return repo.ResolveSOS(ctx, alert.ID, "FALSE_ALARM", "Again", staff) }); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("resolve twice: %v", err)
	}
	if open, _ := repo.SOSAlerts(ctx, "OPEN", nil, 10); len(open) != 0 {
		t.Fatalf("open after resolving: %+v", open)
	}
	if _, err := repo.SOSAlertByID(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown alert: %v", err)
	}
}

// TestPlacesAgainstPostgres adds and edits places as staff do: unique slugs, parents, and
// clearing a nullable field.
func TestPlacesAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := reqctx.WithActorKind(context.Background(), "STAFF")
	str := func(s string) *string { return &s }
	coord := func(f float64) *float64 { return &f }
	create := func(f repository.PlaceFields) (int32, error) {
		var id int32
		err := tx.InTx(ctx, func(ctx context.Context) error {
			var err error
			id, err = repo.CreatePlace(ctx, f)
			return err
		})
		return id, err
	}
	kandy, err := create(repository.PlaceFields{Name: str("Kandy"), Kind: str("CITY"), Slug: str("test-kandy"), Lat: coord(7.29), Lng: coord(80.63)})
	if err != nil {
		t.Fatal(err)
	}
	pera, err := create(repository.PlaceFields{Name: str("Peradeniya"), NameSi: str("පේරාදෙණිය"), Kind: str("TOWN"), Slug: str("test-peradeniya"),
		ParentID: &kandy, Lat: coord(7.27), Lng: coord(80.6)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := create(repository.PlaceFields{Name: str("Again"), Kind: str("TOWN"), Slug: str("test-kandy"), Lat: coord(7), Lng: coord(80)}); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("same slug: %v", err)
	}
	p, err := repo.AdminPlace(ctx, pera)
	if err != nil || p.ParentName == nil || *p.ParentName != "Kandy" || p.Slug != "test-peradeniya" || !p.Active || p.Lat < 7.26 {
		t.Fatalf("peradeniya: %+v %v", p, err)
	}
	if up, err := repo.PlaceAncestors(ctx, pera); err != nil || len(up) != 2 {
		t.Fatalf("ancestors: %v %v", up, err)
	}
	off := false
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		return repo.UpdatePlace(ctx, pera, repository.PlaceFields{SetNameSi: true, SetParent: true, Lat: coord(7.3), Lng: coord(80.7), Active: &off})
	}); err != nil {
		t.Fatal(err)
	}
	if p, _ := repo.AdminPlace(ctx, pera); p.NameSi != nil || p.ParentID != nil || p.Active || p.Lng < 80.69 || p.Name != "Peradeniya" {
		t.Fatalf("edited: %+v", p)
	}
	if within, _ := repo.PlaceWithin(ctx, kandy); len(within) != 1 {
		t.Fatalf("kandy no longer holds peradeniya: %v", within)
	}
	if err := repo.UpdatePlace(ctx, 999999, repository.PlaceFields{Active: &off}); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown place: %v", err)
	}
	q := "perad"
	if page, err := repo.AdminPlaces(ctx, &q, 0, 10); err != nil || len(page) != 1 || page[0].ID != pera {
		t.Fatalf("search: %+v %v", page, err)
	}
	if page, _ := repo.AdminPlaces(ctx, &q, pera, 10); len(page) != 0 {
		t.Fatalf("after the last: %+v", page)
	}
}

// TestUnpaidBookingsAgainstPostgres counts completed bookings without a payment.
func TestUnpaidBookingsAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	ctx := context.Background()
	customer := uuid.New()
	if n, err := repo.UnpaidBookings(ctx, customer); err != nil || n != 0 {
		t.Fatalf("none: %d %v", n, err)
	}
	start := time.Now().Add(2 * time.Hour).UTC()
	err := db.Pool{Pool: pool}.InTx(ctx, func(ctx context.Context) error {
		trip, err := repo.CreateTrip(ctx, repository.NewTrip{
			Ref: "TR-" + uuid.NewString()[:8], DriverID: uuid.New(), VehicleID: uuid.New(), VehicleType: "CAR", VehicleName: "Toyota Axio",
			PlateNo: "WP CAR-8001", Origin: repository.Endpoint{Label: "Colombo", Lat: 6.9, Lng: 79.85},
			Destination: repository.Endpoint{Label: "Negombo", Lat: 7.2, Lng: 79.83}, DepartureAt: start, EstArrivalAt: start.Add(time.Hour),
			Price: 120000, Currency: "LKR", Seats: []repository.Seat{{No: 1, Label: "1", Row: 1, Col: 1, Bookable: true}},
		})
		if err != nil {
			return err
		}
		id, err := repo.CreateBooking(ctx, repository.NewBooking{Ref: "BK-" + uuid.NewString()[:8], TripID: trip, CustomerID: customer,
			SeatNos: []int{1}, Price: 120000, Currency: "LKR", PaymentMethod: "CASH", IdempotencyKey: uuid.NewString()})
		if err != nil {
			return err
		}
		for _, to := range []string{"ONBOARD", "COMPLETED"} {
			if err := repo.SetBookingStatus(ctx, id, repository.Change{From: []string{"CONFIRMED", "ONBOARD"}, To: to}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := repo.UnpaidBookings(ctx, customer); err != nil || n != 1 {
		t.Fatalf("one unpaid: %d %v", n, err)
	}
}
