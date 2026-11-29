package service_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/dispatch/service"
	"github.com/icarri/icarri-backend/internal/dispatch/service/servicetest"
	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/profile"
	"github.com/icarri/icarri-backend/internal/trips"
)

// ---------------------------------------------------------------- fakes of the other modules

type vehicles struct {
	mu       sync.Mutex
	byID     map[uuid.UUID]fleet.TripVehicle
	approved map[uuid.UUID]bool
}

func (v *vehicles) TripVehicle(_ context.Context, _, id uuid.UUID) (fleet.TripVehicle, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	tv, ok := v.byID[id]
	if !ok {
		return fleet.TripVehicle{}, problem.NotFound()
	}
	if !v.approved[id] {
		return fleet.TripVehicle{}, problem.InvalidState("This vehicle isn't approved yet.")
	}
	return tv, nil
}

func (v *vehicles) VehicleTypes(context.Context) ([]fleet.VehicleType, error) {
	return []fleet.VehicleType{{Code: "CAR", MaxCapacity: 6}, {Code: "VAN", MaxCapacity: 18}}, nil
}

type tripsFake struct {
	mu      sync.Mutex
	busy    map[uuid.UUID]bool
	created []trips.OnDemand
}

func (t *tripsFake) CreateOnDemand(_ context.Context, o trips.OnDemand) (uuid.UUID, uuid.UUID, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.created = append(t.created, o)
	t.busy[o.DriverID] = true
	return uuid.New(), uuid.New(), nil
}

func (t *tripsFake) DriverBusy(_ context.Context, id uuid.UUID) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.busy[id], nil
}

func (t *tripsFake) DriverTrip(_ context.Context, _, id uuid.UUID) (api.DriverTrip, error) {
	return api.DriverTrip{Id: id, Kind: "ON_DEMAND", Vehicle: api.VehicleSummary{VehicleType: "CAR", DisplayName: "Toyota Axio", PlateNo: "WP CAR-5521"}}, nil
}

type people struct{}

func (people) Card(context.Context, uuid.UUID) (profile.Card, error) {
	return profile.Card{DisplayName: "Ishara Dias", Verified: true, CashPaymentAllowed: true}, nil
}

// ---------------------------------------------------------------- fixture

// pickup is Colombo; 0.009 degrees of latitude is about a kilometre.
var pickup = service.Point{Lat: 6.9271, Lng: 79.8612}

func near(km float64) service.Point {
	return service.Point{Lat: pickup.Lat + km*0.009, Lng: pickup.Lng}
}

type fixture struct {
	svc      *service.Service
	repo     *servicetest.Repository
	vehicles *vehicles
	trips    *tripsFake
}

func setup() *fixture {
	f := &fixture{repo: servicetest.NewRepository(), vehicles: &vehicles{byID: map[uuid.UUID]fleet.TripVehicle{}, approved: map[uuid.UUID]bool{}},
		trips: &tripsFake{busy: map[uuid.UUID]bool{}}}
	f.svc = service.New(service.DefaultConfig(), db.NoTx{}, f.repo, service.Deps{Vehicles: f.vehicles, Trips: f.trips, People: people{}})
	return f
}

// driver adds a driver with an approved vehicle of the type, online at the point.
func (f *fixture) driver(t *testing.T, typ string, at service.Point) uuid.UUID {
	t.Helper()
	driver, vehicle := uuid.New(), uuid.New()
	f.vehicles.mu.Lock()
	f.vehicles.byID[vehicle] = fleet.TripVehicle{ID: vehicle, TypeCode: typ, DisplayName: "Toyota Axio", PlateNo: "WP CAR-5521", Capacity: 4}
	f.vehicles.approved[vehicle] = true
	f.vehicles.mu.Unlock()
	if _, err := f.svc.GoOnline(context.Background(), driver, &vehicle, &at); err != nil {
		t.Fatal(err)
	}
	return driver
}

func (f *fixture) request(t *testing.T, customer uuid.UUID, offered *int64) service.RequestView {
	t.Helper()
	r, err := f.svc.CreateRequest(context.Background(), customer, service.NewRequest{
		VehicleType: "CAR", Pickup: service.Place{Label: "Colombo 03", Point: pickup},
		Dropoff:     service.Place{Label: "Negombo", Point: service.Point{Lat: 7.2083, Lng: 79.8358}},
		OfferedFare: offered, Currency: "LKR", IdempotencyKey: uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *fixture) offers(t *testing.T, driver uuid.UUID) []service.OfferView {
	t.Helper()
	o, err := f.svc.Offers(context.Background(), driver)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func wantProblem(t *testing.T, err error, status int, code string) {
	t.Helper()
	if p, ok := problem.As(err); !ok || p.Status != status || p.Code != code {
		t.Fatalf("want %d %s, got %v", status, code, err)
	}
}

func ctx() context.Context { return context.Background() }

// ---------------------------------------------------------------- shifts

// TRIP-01 to TRIP-03.
func TestShift(t *testing.T) {
	f := setup()
	driver := f.driver(t, "CAR", pickup)
	s, err := f.svc.Shift(ctx(), driver)
	if err != nil || !s.Online || s.Vehicle == nil || s.Vehicle.TypeCode != "CAR" {
		t.Fatalf("TRIP-01: %+v %v", s, err)
	}
	if err := f.svc.Heartbeat(ctx(), driver, near(0.2)); err != nil {
		t.Fatal(err)
	}

	// TRIP-02: a vehicle that isn't approved.
	pending := uuid.New()
	f.vehicles.byID[pending] = fleet.TripVehicle{ID: pending, TypeCode: "CAR", Capacity: 4}
	_, err = f.svc.GoOnline(ctx(), uuid.New(), &pending, &pickup)
	wantProblem(t, err, 409, problem.CodeInvalidState)
	_, err = f.svc.GoOnline(ctx(), uuid.New(), nil, nil)
	wantProblem(t, err, 422, problem.CodeValidationFailed)

	// TRIP-03: no heartbeat for 3 minutes closes the shift; no new offers reach the driver.
	f.repo.SetLastSeen(s.ID, time.Now().Add(-4*time.Minute))
	if s, _ := f.svc.Shift(ctx(), driver); s.Online {
		t.Fatal("the shift should have closed")
	}
	if reason := f.repo.ClosedReason(s.ID); reason != "HEARTBEAT_TIMEOUT" {
		t.Fatalf("closed with %q", reason)
	}
	wantProblem(t, f.svc.Heartbeat(ctx(), driver, pickup), 409, problem.CodeInvalidState)
	f.request(t, uuid.New(), nil)
	if o := f.offers(t, driver); len(o) != 0 {
		t.Fatalf("an offline driver got offers: %d", len(o))
	}

	other := f.driver(t, "CAR", pickup)
	if s, err := f.svc.GoOffline(ctx(), other); err != nil || s.Online {
		t.Fatalf("offline: %+v %v", s, err)
	}
}

// ---------------------------------------------------------------- requests and offers

// REQ-01, REQ-02.
func TestOffersGoToNearbyEligibleDrivers(t *testing.T) {
	f := setup()
	near1 := f.driver(t, "CAR", near(1))
	far := f.driver(t, "CAR", near(5))
	van := f.driver(t, "VAN", near(0.5))
	busy := f.driver(t, "CAR", near(0.3))
	f.trips.busy[busy] = true
	offline := f.driver(t, "CAR", near(0.4))
	_, _ = f.svc.GoOffline(ctx(), offline)

	r := f.request(t, uuid.New(), nil)
	if r.Status != "SEARCHING" || !r.ExpiresAt.After(time.Now().Add(9*time.Minute)) {
		t.Fatalf("request: %+v", r.Request)
	}
	got := f.offers(t, near1)
	if len(got) != 1 || got[0].Request.ID != r.ID || got[0].Customer.DisplayName == "" || got[0].DistanceM < 900 || got[0].DistanceM > 1100 {
		t.Fatalf("REQ-01: %+v", got)
	}
	for name, d := range map[string]uuid.UUID{"5 km away": far, "with a van": van, "busy": busy, "offline": offline} {
		if o := f.offers(t, d); len(o) != 0 {
			t.Errorf("REQ-02: the driver %s got an offer", name)
		}
	}
}

// REQ-03.
func TestOneActiveRequest(t *testing.T) {
	f := setup()
	customer := uuid.New()
	f.request(t, customer, nil)
	_, err := f.svc.CreateRequest(ctx(), customer, service.NewRequest{VehicleType: "CAR", Pickup: service.Place{Label: "A", Point: pickup},
		Dropoff: service.Place{Label: "B", Point: near(5)}, IdempotencyKey: uuid.NewString()})
	wantProblem(t, err, 409, problem.CodeActiveRequestExists)
	_, err = f.svc.CreateRequest(ctx(), uuid.New(), service.NewRequest{VehicleType: "CAR", Passengers: 9, Pickup: service.Place{Label: "A", Point: pickup},
		Dropoff: service.Place{Label: "B", Point: near(5)}, IdempotencyKey: uuid.NewString()})
	wantProblem(t, err, 422, problem.CodeValidationFailed)
}

// REQ-04, REQ-05, REQ-09.
func TestAccept(t *testing.T) {
	f := setup()
	first, second := f.driver(t, "CAR", near(1)), f.driver(t, "CAR", near(1.5))
	customer := uuid.New()
	r := f.request(t, customer, nil)
	o1, o2 := f.offers(t, first)[0], f.offers(t, second)[0]

	_, err := f.svc.Accept(ctx(), uuid.New(), o1.ID, nil, "")
	wantProblem(t, err, 404, problem.CodeNotFound) // REQ-09
	_, err = f.svc.Accept(ctx(), first, o1.ID, nil, "")
	wantProblem(t, err, 422, problem.CodeValidationFailed) // REQ-04: no quote

	fare := int64(120000)
	trip, err := f.svc.Accept(ctx(), first, o1.ID, &fare, "LKR")
	if err != nil || trip.Kind != "ON_DEMAND" {
		t.Fatalf("accept: %+v %v", trip, err)
	}
	got, _ := f.svc.RequestView(ctx(), customer, r.ID)
	if got.Status != "ACCEPTED" || *got.AgreedFare != 120000 || got.BookingID == nil || got.Driver == nil || got.Vehicle == nil {
		t.Fatalf("REQ-04 accepted: %+v", got)
	}
	if c := f.trips.created; len(c) != 1 || c[0].Fare != 120000 || c[0].CustomerID != customer || c[0].PaymentMethod != "CASH" {
		t.Fatalf("on-demand trip: %+v", c)
	}
	_, err = f.svc.Accept(ctx(), second, o2.ID, &fare, "LKR")
	wantProblem(t, err, 409, problem.CodeOfferUnavailable) // REQ-05
	if s := f.repo.OfferStatuses(r.ID); s[first] != "ACCEPTED" || s[second] != "WITHDRAWN" {
		t.Fatalf("offers: %v", s)
	}
}

func TestAcceptAgreesToTheOfferedFare(t *testing.T) {
	f := setup()
	driver := f.driver(t, "CAR", near(1))
	offered := int64(150000)
	r := f.request(t, uuid.New(), &offered)
	o := f.offers(t, driver)[0]
	quoted := int64(99999)
	if _, err := f.svc.Accept(ctx(), driver, o.ID, &quoted, "LKR"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.RequestView(ctx(), r.CustomerID, r.ID); *got.AgreedFare != 150000 {
		t.Fatalf("agreed: %d", *got.AgreedFare)
	}
}

// REQ-05 under real concurrency: exactly one driver wins.
func TestAcceptRace(t *testing.T) {
	f := setup()
	var drivers []uuid.UUID
	for i := range 5 {
		drivers = append(drivers, f.driver(t, "CAR", near(0.5+float64(i)*0.1)))
	}
	f.request(t, uuid.New(), nil)
	offers := map[uuid.UUID]uuid.UUID{} // every offer first, then the race
	for _, d := range drivers {
		offers[d] = f.offers(t, d)[0].ID
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for d, offerID := range offers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fare := int64(100000)
			if _, err := f.svc.Accept(ctx(), d, offerID, &fare, "LKR"); err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d drivers won", won)
	}
}

// REQ-06: when a driver rejects, the next nearest gets an offer.
func TestRejectPassesToTheNextDriver(t *testing.T) {
	f := setup()
	var drivers []uuid.UUID
	for i := range 6 {
		drivers = append(drivers, f.driver(t, "CAR", near(0.2+float64(i)*0.3)))
	}
	r := f.request(t, uuid.New(), nil)
	if o := f.offers(t, drivers[5]); len(o) != 0 {
		t.Fatal("only the 5 nearest get offers at first")
	}
	reason := "Too far"
	if err := f.svc.Reject(ctx(), drivers[0], f.offers(t, drivers[0])[0].ID, &reason); err != nil {
		t.Fatal(err)
	}
	if o := f.offers(t, drivers[5]); len(o) != 1 || o[0].Request.ID != r.ID {
		t.Fatalf("the sixth driver: %+v", o)
	}
	if o := f.offers(t, drivers[0]); len(o) != 0 {
		t.Fatal("a rejected offer is not offered again")
	}
}

func TestExpiredOfferPassesToTheNextDriver(t *testing.T) {
	f := setup()
	var drivers []uuid.UUID
	for i := range 6 {
		drivers = append(drivers, f.driver(t, "CAR", near(0.2+float64(i)*0.3)))
	}
	f.request(t, uuid.New(), nil)
	f.repo.ExpireOffer(f.offers(t, drivers[0])[0].ID)
	if o := f.offers(t, drivers[5]); len(o) != 1 {
		t.Fatal("an offer that ran out of time goes to the next driver")
	}
}

// REQ-07: no acceptance in 10 minutes.
func TestNoDriverFound(t *testing.T) {
	f := setup()
	driver := f.driver(t, "CAR", near(1))
	customer := uuid.New()
	r := f.request(t, customer, nil)
	f.repo.Expire(r.ID)
	got, err := f.svc.RequestView(ctx(), customer, r.ID)
	if err != nil || got.Status != "NO_DRIVER_FOUND" {
		t.Fatalf("REQ-07: %+v %v", got.Request, err)
	}
	if s := f.repo.OfferStatuses(r.ID); s[driver] != "EXPIRED" {
		t.Fatalf("offers: %v", s)
	}
	f.request(t, customer, nil) // the customer may ask again
}

// REQ-08.
func TestCancelRequest(t *testing.T) {
	f := setup()
	driver := f.driver(t, "CAR", near(1))
	customer := uuid.New()
	r := f.request(t, customer, nil)
	got, err := f.svc.CancelRequest(ctx(), customer, r.ID, nil)
	if err != nil || got.Status != "CANCELLED" || f.repo.OfferStatuses(r.ID)[driver] != "WITHDRAWN" {
		t.Fatalf("cancel: %+v %v", got.Request, err)
	}
	_, err = f.svc.CancelRequest(ctx(), uuid.New(), r.ID, nil)
	wantProblem(t, err, 404, problem.CodeNotFound)

	r2 := f.request(t, customer, nil)
	fare := int64(100000)
	if _, err := f.svc.Accept(ctx(), driver, f.offers(t, driver)[0].ID, &fare, "LKR"); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.CancelRequest(ctx(), customer, r2.ID, nil)
	wantProblem(t, err, 409, problem.CodeInvalidState)
}

func TestRequestIdempotency(t *testing.T) {
	f := setup()
	customer := uuid.New()
	in := service.NewRequest{VehicleType: "CAR", Pickup: service.Place{Label: "Colombo 03", Point: pickup},
		Dropoff: service.Place{Label: "Negombo", Point: near(30)}, IdempotencyKey: "k"}
	a, err := f.svc.CreateRequest(ctx(), customer, in)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := f.svc.CreateRequest(ctx(), customer, in); err != nil || b.ID != a.ID {
		t.Fatalf("the same key returns the same request: %v", err)
	}
	in.Dropoff.Label = "Kandy"
	_, err = f.svc.CreateRequest(ctx(), customer, in)
	wantProblem(t, err, 409, problem.CodeIdempotencyKeyReused)
}
