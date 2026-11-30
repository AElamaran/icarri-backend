package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/dispatch/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
)

// TestRepositoryAgainstPostgres runs every dispatch query on a real database as msr_core_app,
// including the PostGIS distance queries and the rules the service relies on: one open shift,
// one searching request per customer, one offer per driver, one winner.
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
	pickup := repository.Point{Lat: 6.9271, Lng: 79.8612}
	near := func(km float64) repository.Point {
		return repository.Point{Lat: pickup.Lat + km*0.009, Lng: pickup.Lng}
	}

	// Shifts: one open per driver.
	driverA, driverB, driverFar := uuid.New(), uuid.New(), uuid.New()
	var shiftA, shiftB repository.Shift
	must(in(func(ctx context.Context) error {
		var err error
		if shiftA, err = repo.CreateShift(ctx, driverA, uuid.New(), near(1)); err != nil {
			return err
		}
		if shiftB, err = repo.CreateShift(ctx, driverB, uuid.New(), near(2)); err != nil {
			return err
		}
		_, err = repo.CreateShift(ctx, driverFar, uuid.New(), near(5))
		return err
	}))
	if err := in(func(ctx context.Context) error {
		_, err := repo.CreateShift(ctx, driverA, uuid.New(), pickup)
		return err
	}); !errors.Is(err, repository.ErrShiftOpen) {
		t.Fatalf("a second open shift: %v", err)
	}
	if got, err := repo.OpenShift(ctx, driverA); err != nil || got.ID != shiftA.ID || got.Location == nil || got.Location.Lat < 6.93 {
		t.Fatalf("open shift: %+v %v", got, err)
	}
	must(in(func(ctx context.Context) error { return repo.MoveShift(ctx, shiftA.ID, near(0.5)) }))

	// Nearby: within 3 km, nearest first, leaving out the excluded.
	seen := time.Now().Add(-3 * time.Minute)
	got, err := repo.NearbyShifts(ctx, pickup, 3000, seen, nil, 10)
	if err != nil || len(got) != 2 || got[0].DriverID != driverA || got[0].DistanceM < 400 || got[0].DistanceM > 600 || got[1].DriverID != driverB {
		t.Fatalf("nearby: %+v %v", got, err)
	}
	if got, _ := repo.NearbyShifts(ctx, pickup, 3000, seen, []uuid.UUID{driverA}, 10); len(got) != 1 || got[0].DriverID != driverB {
		t.Fatalf("excluding A: %+v", got)
	}
	if got, _ := repo.NearbyShifts(ctx, pickup, 3000, time.Now().Add(time.Minute), nil, 10); len(got) != 0 {
		t.Fatalf("stale heartbeats: %+v", got)
	}

	// Requests: one searching per customer, one per idempotency key, known places only.
	customer := uuid.New()
	newRequest := func(key string, place *int32) repository.NewRequest {
		return repository.NewRequest{Ref: "RQ-" + uuid.NewString()[:8], CustomerID: customer, VehicleType: "CAR", Passengers: 1,
			Pickup:   repository.Place{Label: "Colombo 03", PlaceID: place, Point: pickup},
			Dropoff:  repository.Place{Label: "Negombo", Point: repository.Point{Lat: 7.2083, Lng: 79.8358}},
			Currency: "LKR", PaymentMethod: "CASH", RadiusM: 3000, ExpiresAt: time.Now().Add(10 * time.Minute), IdempotencyKey: key}
	}
	var requestID uuid.UUID
	must(in(func(ctx context.Context) error {
		var err error
		requestID, err = repo.CreateRequest(ctx, newRequest("k1", nil))
		return err
	}))
	if err := in(func(ctx context.Context) error { _, err := repo.CreateRequest(ctx, newRequest("k2", nil)); return err }); !errors.Is(err, repository.ErrActiveRequest) {
		t.Fatalf("second searching request: %v", err)
	}
	unknown := int32(-1)
	other := newRequest("k3", &unknown)
	other.CustomerID = uuid.New()
	if err := in(func(ctx context.Context) error { _, err := repo.CreateRequest(ctx, other); return err }); !errors.Is(err, repository.ErrUnknownPlace) {
		t.Fatalf("unknown place: %v", err)
	}
	r, err := repo.Request(ctx, requestID)
	if err != nil || r.Status != "SEARCHING" || r.Pickup.Lat < 6.92 || r.RadiusM != 3000 || r.Passengers != 1 {
		t.Fatalf("request: %+v %v", r, err)
	}
	if byKey, err := repo.RequestByKey(ctx, customer, "k1"); err != nil || byKey.ID != requestID {
		t.Fatalf("by key: %v", err)
	}
	if ids, err := repo.SearchingNear(ctx, near(1), 10); err != nil || len(ids) != 1 || ids[0] != requestID {
		t.Fatalf("searching near: %v %v", ids, err)
	}

	// Offers: once per driver; expiry; one winner; withdrawing the rest.
	offer := func(driver uuid.UUID, shift uuid.UUID, expires time.Time) error {
		return in(func(ctx context.Context) error {
			return repo.CreateOffer(ctx, repository.NewOffer{RequestID: requestID, DriverID: driver, ShiftID: shift, DistanceM: 500, EtaS: 72, ExpiresAt: expires})
		})
	}
	must(offer(driverA, shiftA.ID, time.Now().Add(time.Minute)))
	must(offer(driverB, shiftB.ID, time.Now().Add(-time.Second)))
	if err := offer(driverA, shiftA.ID, time.Now().Add(time.Minute)); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("second offer to a driver: %v", err)
	}
	if mine, err := repo.DriverOffers(ctx, driverA, time.Now()); err != nil || len(mine) != 1 || *mine[0].EtaS != 72 {
		t.Fatalf("driver offers: %+v %v", mine, err)
	}
	must(in(func(ctx context.Context) error { return repo.ExpireOffers(ctx, requestID, time.Now()) }))
	offers, err := repo.Offers(ctx, requestID)
	if err != nil || len(offers) != 2 {
		t.Fatalf("offers: %+v %v", offers, err)
	}
	statuses := map[uuid.UUID]string{}
	var offerA repository.Offer
	for _, o := range offers {
		statuses[o.DriverID] = o.Status
		if o.DriverID == driverA {
			offerA = o
		}
	}
	if statuses[driverA] != "PENDING" || statuses[driverB] != "EXPIRED" {
		t.Fatalf("after expiry: %v", statuses)
	}

	fare := int64(120000)
	must(in(func(ctx context.Context) error {
		if _, err := repo.LockRequest(ctx, requestID); err != nil {
			return err
		}
		if _, err := repo.LockOffer(ctx, offerA.ID); err != nil {
			return err
		}
		if err := repo.RespondOffer(ctx, offerA.ID, "ACCEPTED", &fare, nil); err != nil {
			return err
		}
		if err := repo.EndPendingOffers(ctx, requestID, "WITHDRAWN"); err != nil {
			return err
		}
		return repo.EndRequest(ctx, requestID, "ACCEPTED", &repository.Accepted{DriverID: driverA, Fare: fare, TripID: uuid.New(), BookingID: uuid.New()}, nil)
	}))
	if err := in(func(ctx context.Context) error { return repo.RespondOffer(ctx, offerA.ID, "REJECTED", nil, nil) }); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("responding twice: %v", err)
	}
	if err := in(func(ctx context.Context) error { return repo.EndRequest(ctx, requestID, "CANCELLED", nil, nil) }); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("ending an accepted request: %v", err)
	}
	r, _ = repo.Request(ctx, requestID)
	if r.Status != "ACCEPTED" || *r.AgreedFare != 120000 || *r.AcceptedDriver != driverA || r.BookingID == nil || r.AcceptedAt == nil {
		t.Fatalf("accepted: %+v", r)
	}
	// A new request is allowed once the first is no longer searching.
	must(in(func(ctx context.Context) error { _, err := repo.CreateRequest(ctx, newRequest("k4", nil)); return err }))

	// Closing a shift expires the driver's pending offers.
	must(in(func(ctx context.Context) error { return repo.CloseShift(ctx, shiftB, "MANUAL") }))
	if _, err := repo.OpenShift(ctx, driverB); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("closed shift: %v", err)
	}
	if _, err := repo.OpenShiftByID(ctx, shiftB.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("closed shift by id: %v", err)
	}

	must(in(func(ctx context.Context) error {
		return repo.Emit(ctx, "ride_request", requestID, "ride_request.accepted", map[string]any{"ride_request_id": requestID})
	}))
	var events int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events WHERE module = 'dispatch' AND aggregate_id = $1`, requestID).Scan(&events))
	if events != 1 {
		t.Fatalf("outbox: %d", events)
	}

	// The sweep: open shifts silent since before a time, and searching requests.
	has := func(list []repository.Shift, id uuid.UUID) bool {
		for _, s := range list {
			if s.ID == id {
				return true
			}
		}
		return false
	}
	stale, err := repo.StaleShifts(ctx, time.Now().Add(time.Hour), 1000)
	if err != nil || !has(stale, shiftA.ID) || has(stale, shiftB.ID) {
		t.Fatalf("stale shifts: %+v %v", stale, err)
	}
	if recent, _ := repo.StaleShifts(ctx, time.Now().Add(-time.Hour), 1000); has(recent, shiftA.ID) {
		t.Fatal("a shift seen just now is stale")
	}
	if searching, err := repo.SearchingRequests(ctx, 1000); err != nil || len(searching) == 0 {
		t.Fatalf("searching requests: %v %v", searching, err)
	}
}

// TestAnonymiseRequestsAgainstPostgres: the places of a deleted customer's requests are blurred.
func TestAnonymiseRequestsAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	customer := uuid.New()
	var id uuid.UUID
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		id, err = repo.CreateRequest(ctx, repository.NewRequest{Ref: "RQ-ANON0001", CustomerID: customer, VehicleType: "CAR", Passengers: 1,
			Pickup:   repository.Place{Label: "12 Flower Road", Point: repository.Point{Lat: 6.912345, Lng: 79.861234}},
			Dropoff:  repository.Place{Label: "Negombo", Point: repository.Point{Lat: 7.208312, Lng: 79.835812}},
			Currency: "LKR", PaymentMethod: "CASH", RadiusM: 5000, ExpiresAt: time.Now().Add(10 * time.Minute), IdempotencyKey: "anon-1"})
		if err != nil {
			return err
		}
		return repo.Anonymise(ctx, customer)
	}); err != nil {
		t.Fatal(err)
	}
	r, err := repo.Request(ctx, id)
	if err != nil || r.Pickup.Label != "Removed" || r.Dropoff.Label != "Removed" || r.Pickup.Lat != 6.91 || r.Pickup.Lng != 79.86 {
		t.Fatalf("blurred: %+v %v", r, err)
	}
}
