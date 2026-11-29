package service_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/rpc"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/profile"
	"github.com/icarri/icarri-backend/internal/trips/service"
	"github.com/icarri/icarri-backend/internal/trips/service/servicetest"
)

// ---------------------------------------------------------------- fakes of the other modules

type vehicles struct {
	byID map[uuid.UUID]fleet.TripVehicle
}

func (v *vehicles) TripVehicle(_ context.Context, _, id uuid.UUID) (fleet.TripVehicle, error) {
	tv, ok := v.byID[id]
	if !ok {
		return fleet.TripVehicle{}, problem.NotFound()
	}
	return tv, nil
}

type people struct{ noCash map[uuid.UUID]bool }

func (p *people) Card(_ context.Context, id uuid.UUID) (profile.Card, error) {
	return profile.Card{DisplayName: "Ishan Fernando", Verified: true, CashPaymentAllowed: !p.noCash[id]}, nil
}

type phones struct{}

func (phones) Phone(_ context.Context, id uuid.UUID) (string, error) {
	return "+9477" + id.String()[:7], nil
}

// payments charges a wallet with a balance per customer, or records cash.
type payments struct {
	mu      sync.Mutex
	balance map[string]int64
	cash    []string
}

func (p *payments) PayBookingFromWallet(_ context.Context, req *connect.Request[pb.PayBookingFromWalletRequest]) (*connect.Response[pb.PayBookingFromWalletResponse], error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := req.Msg.Ride
	if p.balance[r.CustomerUserId] < r.Fare.AmountCents {
		return nil, rpc.FromProblem(problem.Conflict(problem.CodeInsufficientFunds, "Your wallet balance is too low."))
	}
	p.balance[r.CustomerUserId] -= r.Fare.AmountCents
	return connect.NewResponse(&pb.PayBookingFromWalletResponse{PaymentId: uuid.NewString()}), nil
}

func (p *payments) RecordCashPayment(_ context.Context, req *connect.Request[pb.RecordCashPaymentRequest]) (*connect.Response[pb.RecordCashPaymentResponse], error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cash = append(p.cash, req.Msg.Ride.BookingId)
	return connect.NewResponse(&pb.RecordCashPaymentResponse{PaymentId: uuid.NewString()}), nil
}

// Refunds are tested end to end against the real Payments service (cmd/core-api).
func (p *payments) RefundBooking(context.Context, *connect.Request[pb.RefundBookingRequest]) (*connect.Response[pb.RefundBookingResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

func (p *payments) GetBookingRefunds(context.Context, *connect.Request[pb.GetBookingRefundsRequest]) (*connect.Response[pb.GetBookingRefundsResponse], error) {
	return connect.NewResponse(&pb.GetBookingRefundsResponse{}), nil
}

// ---------------------------------------------------------------- fixture

type fixture struct {
	svc      *service.Service
	repo     *servicetest.Repository
	vehicles *vehicles
	people   *people
	payments *payments
	driver   uuid.UUID
	van, car uuid.UUID
}

func setup() *fixture {
	f := &fixture{repo: servicetest.NewRepository(), vehicles: &vehicles{byID: map[uuid.UUID]fleet.TripVehicle{}},
		people: &people{noCash: map[uuid.UUID]bool{}}, payments: &payments{balance: map[string]int64{}}, driver: uuid.New()}
	f.svc = service.New(service.DefaultConfig(), db.NoTx{}, f.repo, service.Deps{Vehicles: f.vehicles, People: f.people, Phones: phones{}, Payments: f.payments})
	f.van, f.car = f.addVan(), f.addCar()
	return f
}

// addVan is a 15-seat HiAce: the driver in seat 0, two seats beside them, rows of three behind.
func (f *fixture) addVan() uuid.UUID {
	id := uuid.New()
	seats := []fleet.TripSeat{{No: 0, Label: "Driver", Row: 1, Col: 3}}
	for n := 1; n <= 15; n++ {
		cell := n - 1
		if cell >= 2 {
			cell++
		}
		seats = append(seats, fleet.TripSeat{No: n, Label: fmt.Sprint(n), Row: 1 + cell/3, Col: 1 + cell%3, Bookable: true})
	}
	f.vehicles.byID[id] = fleet.TripVehicle{ID: id, TypeCode: "VAN", DisplayName: "Toyota HiAce", PlateNo: "WP CAB-1234", Capacity: 15, SeatSelection: true, Seats: seats}
	return id
}

func (f *fixture) addCar() uuid.UUID {
	id := uuid.New()
	var seats []fleet.TripSeat
	for n := 1; n <= 4; n++ {
		seats = append(seats, fleet.TripSeat{No: n, Label: fmt.Sprint(n), Row: 1, Col: n, Bookable: true})
	}
	f.vehicles.byID[id] = fleet.TripVehicle{ID: id, TypeCode: "CAR", DisplayName: "Toyota Axio", PlateNo: "WP CAR-5521", Capacity: 4, Seats: seats}
	return id
}

var (
	colombo = int32(1)
	kandy   = int32(41)
	galle   = int32(63)
)

func place(id *int32, label string, lat, lng float64) service.Endpoint {
	return service.Endpoint{PlaceID: id, Label: label, Lat: lat, Lng: lng}
}

func (f *fixture) post(t *testing.T, vehicle uuid.UUID, departure time.Time, seats int) service.DriverTrip {
	t.Helper()
	trip, err := f.svc.PostTrip(context.Background(), f.driver, service.NewTrip{
		VehicleID: vehicle, Origin: place(&colombo, "Colombo", 6.9271, 79.8612), Destination: place(&kandy, "Kandy", 7.2906, 80.6337),
		DepartureAt: departure, SeatsTotal: seats, Price: 85000, Currency: "LKR",
	})
	if err != nil {
		t.Fatal(err)
	}
	return trip
}

func tomorrow() time.Time { return time.Now().Add(24 * time.Hour).Truncate(time.Minute) }

func (f *fixture) book(t *testing.T, customer, trip uuid.UUID, seats ...int) service.CustomerBooking {
	t.Helper()
	b, err := f.svc.Book(context.Background(), customer, service.NewBooking{TripID: trip, SeatNos: seats, IdempotencyKey: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wantProblem(t *testing.T, err error, status int, code string) *problem.Problem {
	t.Helper()
	p, ok := problem.As(err)
	if !ok || p.Status != status || p.Code != code {
		t.Fatalf("want %d %s, got %v", status, code, err)
	}
	return p
}

func ctx() context.Context { return context.Background() }

// ---------------------------------------------------------------- posting (TRIP)

// TRIP-04 to TRIP-07.
func TestPostTrip(t *testing.T) {
	f := setup()
	trip := f.post(t, f.van, tomorrow(), 15)
	if trip.Status != "SCHEDULED" || trip.SeatsAvailable != 15 || len(trip.Seats) != 16 || trip.Ref[:3] != "TR-" {
		t.Fatalf("trip: %+v", trip.Trip)
	}
	available := 0
	for _, s := range trip.Seats {
		if service.SeatState(s) == "AVAILABLE" {
			available++
		}
	}
	if available != 15 || service.SeatState(trip.Seats[0]) != "UNAVAILABLE" {
		t.Fatalf("seat map: %d available", available)
	}
	// Estimated from the distance (about 94 km at 40 km/h) plus 15 minutes.
	if d := trip.EstArrivalAt.Sub(trip.DepartureAt); d < 2*time.Hour || d > 3*time.Hour {
		t.Fatalf("estimated duration %s", d)
	}
	if f.repo.Cards[f.driver].DisplayName == "" {
		t.Fatal("the driver's card is kept for search results")
	}

	for name, c := range map[string]struct {
		in    service.NewTrip
		field string
	}{
		"in 20 minutes":   {service.NewTrip{VehicleID: f.van, DepartureAt: time.Now().Add(20 * time.Minute), SeatsTotal: 15, Price: 85000, Currency: "LKR"}, "departure_at"},
		"16 seats":        {service.NewTrip{VehicleID: f.van, DepartureAt: tomorrow().Add(48 * time.Hour), SeatsTotal: 16, Price: 85000, Currency: "LKR"}, "seats_total"},
		"Rs. 10 per seat": {service.NewTrip{VehicleID: f.van, DepartureAt: tomorrow().Add(48 * time.Hour), SeatsTotal: 15, Price: 1000, Currency: "LKR"}, "price_per_seat"},
	} {
		c.in.Origin, c.in.Destination = place(&colombo, "Colombo", 6.9271, 79.8612), place(&kandy, "Kandy", 7.2906, 80.6337)
		_, err := f.svc.PostTrip(ctx(), f.driver, c.in)
		if p := wantProblem(t, err, 422, problem.CodeValidationFailed); p.Errors[0].Field != c.field {
			t.Errorf("%s: %+v", name, p.Errors)
		}
	}

	// TRIP-07: the same vehicle 90 minutes later overlaps.
	_, err := f.svc.PostTrip(ctx(), f.driver, service.NewTrip{VehicleID: f.van, Origin: place(&colombo, "Colombo", 6.9271, 79.8612),
		Destination: place(&kandy, "Kandy", 7.2906, 80.6337), DepartureAt: trip.DepartureAt.Add(90 * time.Minute), SeatsTotal: 15, Price: 85000, Currency: "LKR"})
	wantProblem(t, err, 409, problem.CodeTripOverlap)

	// Fewer seats than the layout: the rest show as unavailable.
	small := f.post(t, f.van, tomorrow().Add(72*time.Hour), 10)
	if small.SeatsTotal != 10 || small.SeatsAvailable != 10 {
		t.Fatalf("10 of 15 seats: %+v", small.Trip)
	}
}

// TRIP-08: postings show booked and available seats, and FULL.
func TestDisplayStatus(t *testing.T) {
	f := setup()
	trip := f.post(t, f.car, tomorrow(), 4)
	customer := uuid.New()
	n := 4
	if _, err := f.svc.Book(ctx(), customer, service.NewBooking{TripID: trip.ID, SeatCount: &n, IdempotencyKey: "k"}); err != nil {
		t.Fatal(err)
	}
	list, _, err := f.svc.DriverTrips(ctx(), f.driver, false, 10, "")
	if err != nil || len(list) != 1 || service.DisplayStatus(list[0]) != "FULL" || list[0].SeatsAvailable != 0 {
		t.Fatalf("postings: %+v %v", list, err)
	}
}

// ---------------------------------------------------------------- Find a Ride (BOOK)

// BOOK-01 to BOOK-03.
func TestSearch(t *testing.T) {
	f := setup()
	van := f.post(t, f.van, tomorrow(), 15)
	car := f.post(t, f.car, tomorrow().Add(6*time.Hour), 4)
	n := 4
	if _, err := f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: car.ID, SeatCount: &n, IdempotencyKey: "full"}); err != nil {
		t.Fatal(err)
	}
	customer := uuid.New()
	in := service.SearchInput{FromPlace: colombo, ToPlace: kandy, Date: lktime.Today(tomorrow())} // the Sri Lanka calendar date
	trips, next, err := f.svc.Search(ctx(), customer, in)
	if err != nil || len(trips) != 1 || trips[0].ID != van.ID || next != "" || trips[0].Driver.DisplayName == "" {
		t.Fatalf("search: %+v %v", trips, err)
	}

	cars := "CAR"
	in.VehicleType = &cars
	if trips, _, _ := f.svc.Search(ctx(), customer, in); len(trips) != 0 {
		t.Fatalf("the only car is full: %+v", trips)
	}
	// From a suburb of Colombo doesn't match a trip from Colombo itself, but Colombo matches its suburbs.
	in.VehicleType, in.FromPlace = nil, 2
	if trips, _, _ := f.svc.Search(ctx(), customer, in); len(trips) != 0 {
		t.Fatalf("from Colombo Fort: %+v", trips)
	}
	// The driver doesn't see their own trips.
	in.FromPlace = colombo
	if trips, _, _ := f.svc.Search(ctx(), f.driver, in); len(trips) != 0 {
		t.Fatal("own trips are left out")
	}

	// BOOK-03: departing in 10 minutes is neither found nor bookable.
	f.repo.MoveDeparture(van.ID, time.Now().Add(10*time.Minute))
	in.Date = time.Now()
	if trips, _, _ := f.svc.Search(ctx(), customer, in); len(trips) != 0 {
		t.Fatalf("leaving in 10 minutes: %+v", trips)
	}
	_, err = f.svc.Book(ctx(), customer, service.NewBooking{TripID: van.ID, SeatNos: []int{1}, IdempotencyKey: "late"})
	wantProblem(t, err, 409, problem.CodeInvalidState)

	_, _, err = f.svc.Search(ctx(), customer, service.SearchInput{FromPlace: 999, ToPlace: kandy, Date: tomorrow()})
	wantProblem(t, err, 422, problem.CodeValidationFailed)
}

func TestSearchPages(t *testing.T) {
	f := setup()
	day := tomorrow().Truncate(24 * time.Hour).Add(2 * time.Hour) // 07:30 in Colombo
	for i := range 3 {
		f.driver = uuid.New() // three drivers, three cars
		f.post(t, f.addCar(), day.Add(time.Duration(i)*time.Hour), 4)
	}
	in := service.SearchInput{FromPlace: colombo, ToPlace: kandy, Date: day, Limit: 2}
	first, next, err := f.svc.Search(ctx(), uuid.New(), in)
	if err != nil || len(first) != 2 || next == "" {
		t.Fatalf("first page: %d %q %v", len(first), next, err)
	}
	in.Cursor = next
	rest, next, err := f.svc.Search(ctx(), uuid.New(), in)
	if err != nil || len(rest) != 1 || next != "" || !rest[0].DepartureAt.After(first[1].DepartureAt) {
		t.Fatalf("second page: %d %q %v", len(rest), next, err)
	}
}

// ---------------------------------------------------------------- booking (BOOK)

// BOOK-04, BOOK-05, BOOK-08, BOOK-09, BOOK-10, BOOK-11, BOOK-17.
func TestBookSeats(t *testing.T) {
	f := setup()
	trip := f.post(t, f.van, tomorrow(), 15)
	customer := uuid.New()

	b, err := f.svc.Book(ctx(), customer, service.NewBooking{TripID: trip.ID, SeatNos: []int{6}, IdempotencyKey: "k1"})
	if err != nil || b.Status != "CONFIRMED" || b.Total != 85000 || b.PaymentStatus != "PENDING" || b.PaymentMethod != "CASH" ||
		len(b.SeatLabels) != 1 || b.SeatLabels[0] != "6" || b.DriverPhone == nil || b.Ref[:3] != "BK-" {
		t.Fatalf("booking: %+v %v", b.Booking, err)
	}
	if len(b.Actions) != 2 || b.Actions[0] != "CANCEL" || b.Actions[1] != "SOS" {
		t.Fatalf("actions: %v", b.Actions)
	}
	seats, _ := f.svc.Seats(ctx(), trip.ID)
	if service.SeatState(seats[6]) != "TAKEN" {
		t.Fatalf("seat 6: %+v", seats[6])
	}

	_, err = f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatNos: []int{6}, IdempotencyKey: "k2"})
	wantProblem(t, err, 409, problem.CodeSeatUnavailable) // BOOK-05
	_, err = f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatNos: []int{0}, IdempotencyKey: "k3"})
	wantProblem(t, err, 409, problem.CodeSeatUnavailable) // the driver's seat
	one := 1
	_, err = f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatCount: &one, IdempotencyKey: "k4"})
	wantProblem(t, err, 422, problem.CodeValidationFailed) // BOOK-08
	_, err = f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatNos: []int{99}, IdempotencyKey: "k5"})
	wantProblem(t, err, 422, problem.CodeValidationFailed)

	// BOOK-09: the same key returns the same booking; other details are refused.
	again, err := f.svc.Book(ctx(), customer, service.NewBooking{TripID: trip.ID, SeatNos: []int{6}, IdempotencyKey: "k1"})
	if err != nil || again.ID != b.ID {
		t.Fatalf("retry: %v", err)
	}
	_, err = f.svc.Book(ctx(), customer, service.NewBooking{TripID: trip.ID, SeatNos: []int{7, 8}, IdempotencyKey: "k1"})
	wantProblem(t, err, 409, problem.CodeIdempotencyKeyReused)

	_, err = f.svc.Book(ctx(), f.driver, service.NewBooking{TripID: trip.ID, SeatNos: []int{1}, IdempotencyKey: "own"})
	wantProblem(t, err, 409, problem.CodeInvalidState) // BOOK-10

	_, err = f.svc.CustomerBooking(ctx(), uuid.New(), b.ID)
	wantProblem(t, err, 404, problem.CodeNotFound) // BOOK-11
	_, err = f.svc.CancelBooking(ctx(), uuid.New(), b.ID, nil)
	wantProblem(t, err, 404, problem.CodeNotFound)

	list, _, err := f.svc.CustomerBookings(ctx(), customer, false, 10, "")
	if err != nil || len(list) != 1 || list[0].Trip.ID != trip.ID {
		t.Fatalf("my bookings: %+v %v", list, err)
	}
}

// BOOK-07: trips without seat selection book a number of seats.
func TestBookSeatCount(t *testing.T) {
	f := setup()
	trip := f.post(t, f.car, tomorrow(), 4)
	two, three := 2, 3
	if _, err := f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatCount: &two, IdempotencyKey: "a"}); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatCount: &three, IdempotencyKey: "b"})
	wantProblem(t, err, 409, problem.CodeInsufficientSeats)
	b, err := f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatCount: &two, IdempotencyKey: "c"})
	if err != nil || b.SeatCount != 2 || b.SeatLabels[0] != "3" {
		t.Fatalf("last two seats: %+v %v", b.Booking, err)
	}
	if got, _ := f.svc.Trip(ctx(), trip.ID); got.SeatsAvailable != 0 {
		t.Fatalf("available: %d", got.SeatsAvailable)
	}
	_, err = f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatNos: []int{1}, IdempotencyKey: "d"})
	wantProblem(t, err, 422, problem.CodeValidationFailed)
}

// BOOK-06: of many customers booking the last seat at once, exactly one gets it.
func TestLastSeatRace(t *testing.T) {
	f := setup()
	trip := f.post(t, f.car, tomorrow(), 1)
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			one := 1
			if _, err := f.svc.Book(ctx(), uuid.New(), service.NewBooking{TripID: trip.ID, SeatCount: &one, IdempotencyKey: uuid.NewString()}); err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d customers got the last seat", won)
	}
}

// BOOK-12: cancelling frees the seats at once.
func TestCancelBooking(t *testing.T) {
	f := setup()
	trip := f.post(t, f.van, tomorrow(), 15)
	customer := uuid.New()
	b := f.book(t, customer, trip.ID, 6, 7)
	reason := "Plans changed"
	got, err := f.svc.CancelBooking(ctx(), customer, b.ID, &reason)
	if err != nil || got.Status != "CANCELLED" || *got.CancelledBy != "CUSTOMER" || got.DriverPhone != nil || len(got.Actions) != 0 {
		t.Fatalf("cancelled: %+v %v", got.Booking, err)
	}
	if t2, _ := f.svc.Trip(ctx(), trip.ID); t2.SeatsAvailable != 15 {
		t.Fatalf("seats back: %d", t2.SeatsAvailable)
	}
	f.book(t, uuid.New(), trip.ID, 6) // seat 6 can be booked again
	_, err = f.svc.CancelBooking(ctx(), customer, b.ID, nil)
	wantProblem(t, err, 409, problem.CodeInvalidState)
}

// ---------------------------------------------------------------- running a trip (TRIP)

// TRIP-09 to TRIP-11, then paying (BOOK-13 to BOOK-16) and cash received (TRIP-13).
func TestRunTripAndPay(t *testing.T) {
	f := setup()
	early := f.post(t, f.car, time.Now().Add(2*time.Hour), 4)
	_, err := f.svc.StartTrip(ctx(), f.driver, early.ID)
	wantProblem(t, err, 409, problem.CodeInvalidState) // TRIP-09: 2 hours before

	trip := f.post(t, f.van, time.Now().Add(5*time.Hour), 15) // after the car trip, then moved to 30 minutes from now
	f.repo.MoveDeparture(trip.ID, time.Now().Add(30*time.Minute))
	walletCustomer, cashCustomer, poorCustomer := uuid.New(), uuid.New(), uuid.New()
	f.payments.balance[walletCustomer.String()] = 345000
	f.payments.balance[poorCustomer.String()] = 50000
	wallet := f.book(t, walletCustomer, trip.ID, 6)
	cash := f.book(t, cashCustomer, trip.ID, 7)
	poor := f.book(t, poorCustomer, trip.ID, 8)

	_, err = f.svc.Pay(ctx(), walletCustomer, wallet.ID, "WALLET", "pay-1")
	wantProblem(t, err, 409, problem.CodeInvalidState) // BOOK-16: not on board yet

	started, err := f.svc.StartTrip(ctx(), f.driver, trip.ID)
	if err != nil || started.Status != "BOARDING" || len(started.Passengers) != 3 || started.Passengers[0].Status != "DRIVER_EN_ROUTE" {
		t.Fatalf("start: %+v %v", started.Trip, err)
	}
	_, err = f.svc.DepartTrip(ctx(), f.driver, trip.ID)
	wantProblem(t, err, 409, problem.CodeInvalidState) // TRIP-10: passengers still awaited

	for _, b := range []uuid.UUID{wallet.ID, cash.ID, poor.ID} {
		if _, err := f.svc.MarkArrived(ctx(), f.driver, b); err != nil {
			t.Fatal(err)
		}
		p, err := f.svc.MarkOnboard(ctx(), f.driver, b)
		if err != nil || p.Status != "ONBOARD" || p.Phone == nil {
			t.Fatalf("onboard: %+v %v", p.Booking, err)
		}
	}

	// BOOK-13: paying on board by wallet completes the booking.
	paid, err := f.svc.Pay(ctx(), walletCustomer, wallet.ID, "WALLET", "pay-1")
	if err != nil || paid.PaymentStatus != "PAID" || paid.Status != "COMPLETED" || f.payments.balance[walletCustomer.String()] != 260000 || paid.DriverPhone != nil {
		t.Fatalf("wallet: %+v %v", paid.Booking, err)
	}
	if again, err := f.svc.Pay(ctx(), walletCustomer, wallet.ID, "WALLET", "pay-1"); err != nil || again.PaymentStatus != "PAID" {
		t.Fatalf("a retry changes nothing: %v", err)
	}
	// BOOK-14: too little in the wallet changes nothing.
	_, err = f.svc.Pay(ctx(), poorCustomer, poor.ID, "WALLET", "pay-2")
	wantProblem(t, err, 409, problem.CodeInsufficientFunds)
	if b, _ := f.svc.CustomerBooking(ctx(), poorCustomer, poor.ID); b.Status != "ONBOARD" || b.PaymentStatus != "PENDING" {
		t.Fatalf("unchanged: %+v", b.Booking)
	}
	// BOOK-15: cash waits for the driver.
	due, err := f.svc.Pay(ctx(), cashCustomer, cash.ID, "CASH", "pay-3")
	if err != nil || due.PaymentStatus != "CASH_DUE" || due.Status != "COMPLETED" {
		t.Fatalf("cash: %+v %v", due.Booking, err)
	}

	if _, err := f.svc.DepartTrip(ctx(), f.driver, trip.ID); err != nil {
		t.Fatal(err)
	}
	done, err := f.svc.CompleteTrip(ctx(), f.driver, trip.ID)
	if err != nil || done.Status != "COMPLETED" {
		t.Fatalf("complete: %+v %v", done.Trip, err)
	}
	if b, _ := f.svc.CustomerBooking(ctx(), poorCustomer, poor.ID); b.Status != "COMPLETED" || len(b.Actions) != 1 || b.Actions[0] != "PAY" {
		t.Fatalf("TRIP-11: the unpaid passenger is completed and can still pay: %+v %v", b.Booking, b.Actions)
	}

	// TRIP-13: the driver confirms the cash.
	p, err := f.svc.ConfirmPaymentReceived(ctx(), f.driver, cash.ID, "cash-1")
	if err != nil || p.PaymentStatus != "CASH_COLLECTED" || len(f.payments.cash) != 1 {
		t.Fatalf("cash received: %+v %v", p.Booking, err)
	}
	if _, err := f.svc.ConfirmPaymentReceived(ctx(), f.driver, cash.ID, "cash-1"); err != nil || len(f.payments.cash) != 1 {
		t.Fatalf("confirming again changes nothing: %v", err)
	}

	// TRIP-14: another driver gets 404.
	other := uuid.New()
	_, err = f.svc.DriverTrip(ctx(), other, trip.ID)
	wantProblem(t, err, 404, problem.CodeNotFound)
	_, err = f.svc.MarkOnboard(ctx(), other, wallet.ID)
	wantProblem(t, err, 404, problem.CodeNotFound)
}

func TestNoShow(t *testing.T) {
	f := setup()
	trip := f.post(t, f.van, time.Now().Add(4*time.Hour), 15)
	f.repo.MoveDeparture(trip.ID, time.Now().Add(20*time.Minute))
	b := f.book(t, uuid.New(), trip.ID, 3)
	if _, err := f.svc.StartTrip(ctx(), f.driver, trip.ID); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.MarkNoShow(ctx(), f.driver, b.ID)
	wantProblem(t, err, 409, problem.CodeInvalidState) // not yet: still before departure
	f.repo.MoveDeparture(trip.ID, time.Now().Add(-11*time.Minute))
	p, err := f.svc.MarkNoShow(ctx(), f.driver, b.ID)
	if err != nil || p.Status != "NO_SHOW" || p.Phone != nil {
		t.Fatalf("no-show: %+v %v", p.Booking, err)
	}
	if got, _ := f.svc.Trip(ctx(), trip.ID); got.SeatsAvailable != 15 {
		t.Fatalf("the seat is released: %d", got.SeatsAvailable)
	}
	if d, err := f.svc.DepartTrip(ctx(), f.driver, trip.ID); err != nil || d.Status != "IN_PROGRESS" {
		t.Fatalf("depart with a no-show: %v", err)
	}
}

// TRIP-12: cancelling a trip cancels its bookings.
func TestCancelTrip(t *testing.T) {
	f := setup()
	trip := f.post(t, f.van, tomorrow(), 15)
	var ids []uuid.UUID
	for i := range 3 {
		ids = append(ids, f.book(t, uuid.New(), trip.ID, i+1).ID)
	}
	_, err := f.svc.CancelTrip(ctx(), f.driver, trip.ID, "no")
	wantProblem(t, err, 422, problem.CodeValidationFailed)
	got, err := f.svc.CancelTrip(ctx(), f.driver, trip.ID, "Vehicle breakdown.")
	if err != nil || got.Status != "CANCELLED" || *got.CancelReason != "Vehicle breakdown." || len(got.Passengers) != 0 || len(got.Actions) != 0 {
		t.Fatalf("cancelled trip: %+v %v", got.Trip, err)
	}
	for _, id := range ids {
		b, _ := f.repo.Booking(ctx(), id)
		if b.Status != "CANCELLED" || *b.CancelledBy != "DRIVER" {
			t.Fatalf("booking: %+v", b)
		}
	}
	if past, _, _ := f.svc.DriverTrips(ctx(), f.driver, true, 10, ""); len(past) != 1 {
		t.Fatalf("past trips: %d", len(past))
	}
}

func TestCashNotAllowed(t *testing.T) {
	f := setup()
	trip := f.post(t, f.van, time.Now().Add(4*time.Hour), 15)
	f.repo.MoveDeparture(trip.ID, time.Now().Add(30*time.Minute))
	customer := uuid.New()
	f.people.noCash[customer] = true
	b := f.book(t, customer, trip.ID, 1)
	_, _ = f.svc.StartTrip(ctx(), f.driver, trip.ID)
	_, _ = f.svc.MarkOnboard(ctx(), f.driver, b.ID)
	_, err := f.svc.Pay(ctx(), customer, b.ID, "CASH", "k")
	wantProblem(t, err, 409, problem.CodeInvalidState)
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"Ishan Fernando": "Ishan F.", "Ishara D.": "Ishara D.", "Nimal": "Nimal", "": "Passenger"} {
		if got := service.ShortName(in); got != want {
			t.Errorf("ShortName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := service.Initials("Nimal Perera"); got != "NP" {
		t.Errorf("Initials: %q", got)
	}
	a, b := place(nil, "Colombo", 6.9271, 79.8612), place(nil, "Kandy", 7.2906, 80.6337)
	if d := service.Distance(a, b); d < 90 || d > 100 {
		t.Errorf("Colombo to Kandy: %.1f km", d)
	}
}
