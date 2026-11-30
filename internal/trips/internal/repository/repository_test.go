package repository_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// TestRepositoryAgainstPostgres runs every trips query on a real database as msr_core_app,
// including the refusals the service relies on: a seat taken twice, overselling, overlapping
// trips, a repeated idempotency key.
func TestRepositoryAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	in := func(fn func(ctx context.Context) error) error { return tx.InTx(ctx, fn) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Places: a city with a suburb, and another city.
	var colombo, fort, kandy int32
	must(pool.QueryRow(ctx, `INSERT INTO ref.places (kind, name_en, slug, centroid, popularity_rank)
		VALUES ('CITY', 'Colombo', 'colombo', 'SRID=4326;POINT(79.8612 6.9271)', 100) RETURNING id`).Scan(&colombo))
	must(pool.QueryRow(ctx, `INSERT INTO ref.places (parent_id, kind, name_en, slug, centroid)
		VALUES ($1, 'SUBURB', 'Colombo Fort', 'colombo-fort', 'SRID=4326;POINT(79.8428 6.9344)') RETURNING id`, colombo).Scan(&fort))
	must(pool.QueryRow(ctx, `INSERT INTO ref.places (kind, name_en, name_si, slug, centroid, popularity_rank)
		VALUES ('CITY', 'Kandy', 'මහනුවර', 'kandy', 'SRID=4326;POINT(80.6337 7.2906)', 90) RETURNING id`).Scan(&kandy))
	places, err := repo.SearchPlaces(ctx, "kan", 10)
	if err != nil || len(places) == 0 || places[0].ID != kandy || math.Abs(places[0].Lat-7.2906) > 1e-6 {
		t.Fatalf("places: %+v %v", places, err)
	}
	if within, err := repo.PlaceWithin(ctx, colombo); err != nil || len(within) != 2 {
		t.Fatalf("Colombo and its suburbs: %v %v", within, err)
	}
	if none, _ := repo.PlaceWithin(ctx, -1); len(none) != 0 {
		t.Fatalf("unknown place: %v", none)
	}

	// Cards: a newer version wins, an older one is ignored.
	driver, customer, other := uuid.New(), uuid.New(), uuid.New()
	must(in(func(ctx context.Context) error {
		if err := repo.UpsertCard(ctx, repository.Card{UserID: driver, DisplayName: "Nimal Perera", Verified: true, Version: 2}); err != nil {
			return err
		}
		if err := repo.UpsertCard(ctx, repository.Card{UserID: driver, DisplayName: "Old Name", Version: 1}); err != nil {
			return err
		}
		return repo.UpsertCard(ctx, repository.Card{UserID: customer, DisplayName: "Ishan Fernando", Version: 1})
	}))

	// A van trip with the driver's seat (0, not bookable) and three passenger seats.
	departure := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	vehicle := uuid.New()
	newTrip := func(start time.Time) repository.NewTrip {
		return repository.NewTrip{
			Ref: "TR-" + uuid.NewString()[:8], DriverID: driver, VehicleID: vehicle, VehicleType: "VAN", VehicleName: "Toyota HiAce",
			PlateNo: "WP CAB-1234", SeatSelection: true,
			Origin:      repository.Endpoint{PlaceID: &colombo, Label: "Colombo", Lat: 6.9271, Lng: 79.8612},
			Destination: repository.Endpoint{PlaceID: &kandy, Label: "Kandy", Lat: 7.2906, Lng: 80.6337},
			DepartureAt: start, EstArrivalAt: start.Add(3 * time.Hour), Price: 85000, Currency: "LKR",
			Seats: []repository.Seat{{No: 0, Label: "Driver", Row: 1, Col: 3}, {No: 1, Label: "1", Row: 1, Col: 1, Bookable: true},
				{No: 2, Label: "2", Row: 1, Col: 2, Bookable: true}, {No: 3, Label: "3", Row: 2, Col: 1, Bookable: true}},
		}
	}
	var tripID uuid.UUID
	must(in(func(ctx context.Context) error {
		var err error
		tripID, err = repo.CreateTrip(ctx, newTrip(departure))
		return err
	}))
	if err := in(func(ctx context.Context) error {
		_, err := repo.CreateTrip(ctx, newTrip(departure.Add(time.Hour)))
		return err
	}); !errors.Is(err, repository.ErrOverlap) {
		t.Fatalf("overlapping trip: %v", err)
	}
	trip, err := repo.Trip(ctx, tripID)
	if err != nil || trip.SeatsTotal != 3 || trip.SeatsAvailable != 3 || trip.Status != "SCHEDULED" || trip.Driver.DisplayName != "Nimal Perera" ||
		!trip.Driver.Verified || math.Abs(trip.Origin.Lat-6.9271) > 1e-6 || *trip.Origin.PlaceID != colombo || !trip.DepartureAt.Equal(departure) {
		t.Fatalf("trip: %+v %v", trip, err)
	}

	// Search.
	dayStart := time.Date(departure.Year(), departure.Month(), departure.Day(), 0, 0, 0, 0, time.UTC).Add(-6 * time.Hour)
	search := repository.Search{FromPlaces: []int32{colombo, fort}, ToPlaces: []int32{kandy}, DayStart: dayStart, DayEnd: dayStart.Add(48 * time.Hour),
		EarliestDeparture: time.Now(), Seats: 1, ExcludeDriver: customer, Limit: 10}
	if found, err := repo.SearchTrips(ctx, search); err != nil || len(found) != 1 || found[0].ID != tripID {
		t.Fatalf("search: %+v %v", found, err)
	}
	cars := "CAR"
	search.VehicleType = &cars
	if found, _ := repo.SearchTrips(ctx, search); len(found) != 0 {
		t.Fatalf("no cars: %+v", found)
	}
	search.VehicleType, search.ExcludeDriver = nil, driver
	if found, _ := repo.SearchTrips(ctx, search); len(found) != 0 {
		t.Fatal("the driver's own trips are left out")
	}

	// Booking takes seats; the database refuses a taken seat, a missing seat and overselling.
	book := func(who uuid.UUID, key string, seats ...int) (uuid.UUID, error) {
		var id uuid.UUID
		err := in(func(ctx context.Context) error {
			var err error
			id, err = repo.CreateBooking(ctx, repository.NewBooking{Ref: "BK-" + uuid.NewString()[:8], TripID: tripID, CustomerID: who, SeatNos: seats,
				Pickup: &repository.Endpoint{Label: "Kollupitiya", Lat: 6.9100, Lng: 79.8500}, Price: 85000, Currency: "LKR",
				PaymentMethod: "CASH", IdempotencyKey: key})
			return err
		})
		return id, err
	}
	bookingID, err := book(customer, "k1", 1, 2)
	must(err)
	if _, err := book(other, "k2", 2); !errors.Is(err, repository.ErrSeatTaken) {
		t.Fatalf("seat 2 twice: %v", err)
	}
	if _, err := book(other, "k3", 9); !errors.Is(err, repository.ErrNoSeat) {
		t.Fatalf("seat 9: %v", err)
	}
	if _, err := book(other, "k4", 3, 0); !errors.Is(err, repository.ErrNoSeats) {
		t.Fatalf("overselling: %v", err)
	}
	if _, err := book(customer, "k1", 3); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("same key: %v", err)
	}
	b, err := repo.Booking(ctx, bookingID)
	if err != nil || b.Status != "CONFIRMED" || b.SeatCount != 2 || b.Total != 170000 || len(b.SeatLabels) != 2 || b.Pickup == nil ||
		math.Abs(b.Pickup.Lat-6.91) > 1e-6 || b.Dropoff != nil || b.Customer.DisplayName != "Ishan Fernando" || b.ConfirmedAt == nil {
		t.Fatalf("booking: %+v %v", b, err)
	}
	if byID, err := repo.BookingsByID(ctx, []uuid.UUID{bookingID, uuid.New()}); err != nil || len(byID) != 1 || byID[bookingID].Ref != b.Ref {
		t.Fatalf("bookings by id: %+v %v", byID, err)
	}
	if trip, _ := repo.Trip(ctx, tripID); trip.SeatsAvailable != 1 {
		t.Fatalf("available after booking: %d", trip.SeatsAvailable)
	}
	seats, err := repo.Seats(ctx, tripID)
	if err != nil || len(seats) != 4 || !seats[1].Taken || seats[3].Taken || seats[0].Bookable {
		t.Fatalf("seats: %+v %v", seats, err)
	}
	if free, err := repo.FreeSeats(ctx, tripID, 5); err != nil || len(free) != 1 || free[0] != 3 {
		t.Fatalf("free seats: %v %v", free, err)
	}
	if got, err := repo.BookingByKey(ctx, customer, "k1"); err != nil || got.ID != bookingID {
		t.Fatalf("by key: %v", err)
	}
	if list, err := repo.CustomerBookings(ctx, customer, true, nil, 10); err != nil || len(list) != 1 {
		t.Fatalf("upcoming: %+v %v", list, err)
	}
	if trips, err := repo.TripsByID(ctx, []uuid.UUID{tripID}); err != nil || trips[tripID].Ref == "" {
		t.Fatalf("by id: %v", err)
	}

	// Status changes: boarding moves the confirmed bookings; a stale change is refused.
	must(in(func(ctx context.Context) error {
		if err := repo.SetTripStatus(ctx, tripID, []string{"SCHEDULED"}, "BOARDING", nil); err != nil {
			return err
		}
		ids, err := repo.SetTripBookingsStatus(ctx, tripID, repository.Change{From: []string{"CONFIRMED"}, To: "DRIVER_EN_ROUTE"})
		if err != nil || len(ids) != 1 || ids[0] != bookingID {
			t.Fatalf("bookings on the way: %v %v", ids, err)
		}
		return nil
	}))
	if err := in(func(ctx context.Context) error {
		return repo.SetTripStatus(ctx, tripID, []string{"SCHEDULED"}, "BOARDING", nil)
	}); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("stale trip change: %v", err)
	}
	if trip, _ := repo.Trip(ctx, tripID); trip.Status != "BOARDING" || trip.StartedAt == nil {
		t.Fatalf("boarding: %+v", trip)
	}
	if list, _ := repo.DriverTrips(ctx, driver, true, nil, 10); len(list) != 1 {
		t.Fatalf("driver's upcoming trips: %d", len(list))
	}

	// Cancelling releases the seats; payment is recorded.
	by, reason := "CUSTOMER", "Plans changed"
	must(in(func(ctx context.Context) error {
		if err := repo.SetPayment(ctx, bookingID, "BANK_TRANSFER", "CASH_DUE", nil); err != nil {
			return err
		}
		if err := repo.SetBookingStatus(ctx, bookingID, repository.Change{From: []string{"DRIVER_EN_ROUTE"}, To: "CANCELLED", CancelledBy: &by, Reason: &reason}); err != nil {
			return err
		}
		return repo.ReleaseSeats(ctx, []uuid.UUID{bookingID})
	}))
	if err := in(func(ctx context.Context) error {
		return repo.SetBookingStatus(ctx, bookingID, repository.Change{From: []string{"ONBOARD"}, To: "COMPLETED"})
	}); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("stale booking change: %v", err)
	}
	b, _ = repo.Booking(ctx, bookingID)
	if b.Status != "CANCELLED" || *b.CancelledBy != "CUSTOMER" || b.CancelledAt == nil || b.PaymentMethod != "BANK_TRANSFER" || b.PaymentStatus != "CASH_DUE" {
		t.Fatalf("cancelled booking: %+v", b)
	}
	if trip, _ := repo.Trip(ctx, tripID); trip.SeatsAvailable != 3 {
		t.Fatalf("seats released: %d", trip.SeatsAvailable)
	}
	if past, _ := repo.CustomerBookings(ctx, customer, false, nil, 10); len(past) != 1 {
		t.Fatalf("past bookings: %d", len(past))
	}

	// Cancelling the trip, and the outbox.
	must(in(func(ctx context.Context) error {
		if err := repo.SetTripStatus(ctx, tripID, []string{"SCHEDULED", "BOARDING"}, "CANCELLED", &reason); err != nil {
			return err
		}
		return repo.Emit(ctx, "trip", tripID, "trip.cancelled", map[string]any{"trip_id": tripID})
	}))
	if trip, _ := repo.Trip(ctx, tripID); trip.Status != "CANCELLED" || trip.CancelledAt == nil || *trip.CancelReason != reason {
		t.Fatalf("cancelled trip: %+v", trip)
	}
	var events int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events WHERE module = 'trips' AND aggregate_id = $1`, tripID).Scan(&events))
	if events != 1 {
		t.Fatalf("outbox: %d", events)
	}
	// A cancelled trip no longer blocks the time slot.
	must(in(func(ctx context.Context) error {
		_, err := repo.CreateTrip(ctx, newTrip(departure.Add(time.Hour)))
		return err
	}))

	// Anonymising the customer: the name on their card and the places and reason on their
	// bookings go; the bookings stay.
	must(in(func(ctx context.Context) error { return repo.Anonymise(ctx, customer) }))
	if b, err := repo.Booking(ctx, bookingID); err != nil || b.Pickup != nil || b.Dropoff != nil || b.CancelReason != nil ||
		b.Customer.DisplayName != "Anonymous" || b.Total == 0 {
		t.Fatalf("anonymised booking: %+v %v", b, err)
	}
}
