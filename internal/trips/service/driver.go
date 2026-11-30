package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/rpc"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// NewTrip is what a driver enters to post availability.
type NewTrip struct {
	VehicleID    uuid.UUID
	Origin       Endpoint
	Destination  Endpoint
	DepartureAt  time.Time
	EstArrivalAt *time.Time
	SeatsTotal   int
	Price        int64
	Currency     string
	Notes        *string
}

// checkEndpoint validates an origin or destination; a place id must be a known place.
func (s *Service) checkEndpoint(ctx context.Context, field string, e Endpoint) (*problem.FieldError, error) {
	if l := utf8.RuneCountInString(strings.TrimSpace(e.Label)); l < 1 || l > 200 || e.Lat < -90 || e.Lat > 90 || e.Lng < -180 || e.Lng > 180 {
		return &problem.FieldError{Field: field, Code: "format", Message: "Choose the place on the map."}, nil
	}
	if e.PlaceID != nil {
		ids, err := s.repo.PlaceWithin(ctx, *e.PlaceID)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			return &problem.FieldError{Field: field + ".place_id", Code: "unknown", Message: "Choose a place from the list."}, nil
		}
	}
	return nil, nil
}

// PostTrip posts a SCHEDULED trip with the driver's approved vehicle (TRIP-04). Departure is 30
// minutes to 60 days ahead (TRIP-05), seats up to what the vehicle offers (TRIP-06), and a driver
// or vehicle can't be on two trips at once (409 trip_overlap, TRIP-07).
func (s *Service) PostTrip(ctx context.Context, driverID uuid.UUID, in NewTrip) (DriverTrip, error) {
	vehicle, err := s.deps.Vehicles.TripVehicle(ctx, driverID, in.VehicleID)
	if err != nil {
		return DriverTrip{}, err
	}
	now := s.now()
	var errs []problem.FieldError
	for _, e := range []struct {
		field string
		ep    Endpoint
	}{{"origin", in.Origin}, {"destination", in.Destination}} {
		f, err := s.checkEndpoint(ctx, e.field, e.ep)
		if err != nil {
			return DriverTrip{}, err
		}
		if f != nil {
			errs = append(errs, *f)
		}
	}
	if in.DepartureAt.Before(now.Add(s.cfg.PostAtLeast)) || in.DepartureAt.After(now.Add(s.cfg.PostAtMost)) {
		errs = append(errs, problem.FieldError{Field: "departure_at", Code: "range", Message: "Leave at least 30 minutes and at most 60 days from now."})
	}
	arrival := in.DepartureAt.Add(time.Duration(Distance(in.Origin, in.Destination)/s.cfg.SpeedKmh*float64(time.Hour)) + s.cfg.ArrivalBuffer)
	if in.EstArrivalAt != nil {
		if !in.EstArrivalAt.After(in.DepartureAt) {
			errs = append(errs, problem.FieldError{Field: "est_arrival_at", Code: "range", Message: "Arrival must be after departure."})
		}
		arrival = *in.EstArrivalAt
	}
	bookable := 0
	for _, seat := range vehicle.Seats {
		if seat.Bookable {
			bookable++
		}
	}
	if in.SeatsTotal < 1 || in.SeatsTotal > bookable {
		errs = append(errs, problem.FieldError{Field: "seats_total", Code: "maximum", Message: "This vehicle has up to " + strconv.Itoa(bookable) + " passenger seats."})
	}
	if in.Currency != s.cfg.Currency || in.Price < s.cfg.MinPrice || in.Price > s.cfg.MaxPrice {
		errs = append(errs, problem.FieldError{Field: "price_per_seat", Code: "range", Message: "Set a price from Rs. 50 to Rs. 100,000 per seat."})
	}
	if in.Notes != nil {
		if n := strings.TrimSpace(*in.Notes); n == "" {
			in.Notes = nil
		} else if utf8.RuneCountInString(n) > 500 {
			errs = append(errs, problem.FieldError{Field: "notes", Code: "length", Message: "Use up to 500 characters."})
		} else {
			in.Notes = &n
		}
	}
	if len(errs) > 0 {
		return DriverTrip{}, problem.Validation(errs...)
	}

	// Offer the first seats_total bookable seats; the rest of the layout shows as unavailable.
	seats := make([]repository.Seat, len(vehicle.Seats))
	offered := 0
	for i, seat := range vehicle.Seats {
		ok := seat.Bookable && offered < in.SeatsTotal
		if ok {
			offered++
		}
		seats[i] = repository.Seat{No: seat.No, Label: seat.Label, Row: seat.Row, Col: seat.Col, Bookable: ok}
	}
	in.Origin.Label, in.Destination.Label = strings.TrimSpace(in.Origin.Label), strings.TrimSpace(in.Destination.Label)

	var id uuid.UUID
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		if err := s.syncCard(ctx, driverID); err != nil {
			return err
		}
		var err error
		id, err = s.repo.CreateTrip(ctx, repository.NewTrip{
			Ref: newRef("TR"), DriverID: driverID, VehicleID: vehicle.ID, VehicleType: vehicle.TypeCode, VehicleName: vehicle.DisplayName,
			PlateNo: vehicle.PlateNo, SeatSelection: vehicle.SeatSelection, Origin: in.Origin, Destination: in.Destination,
			DepartureAt: in.DepartureAt, EstArrivalAt: arrival, Price: in.Price, Currency: in.Currency, Notes: in.Notes, Seats: seats,
		})
		if err != nil {
			return err
		}
		return s.repo.Emit(ctx, "trip", id, "trip.posted", map[string]any{"trip_id": id, "driver_id": driverID})
	})
	if errors.Is(err, repository.ErrOverlap) {
		return DriverTrip{}, problem.Conflict(problem.CodeTripOverlap, "You or this vehicle already have a trip at that time.")
	}
	if err != nil {
		return DriverTrip{}, err
	}
	return s.DriverTrip(ctx, driverID, id)
}

// DisplayStatus is how a trip appears in the driver's postings (TRIP-08).
func DisplayStatus(t Trip) string {
	if t.Status == "SCHEDULED" {
		if t.SeatsAvailable == 0 {
			return "FULL"
		}
		return "ACTIVE"
	}
	return t.Status
}

// DriverTrips lists the driver's trips: upcoming (live) or past.
func (s *Service) DriverTrips(ctx context.Context, driverID uuid.UUID, past bool, limit int, cursor string) ([]Trip, string, error) {
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	n := pageSize(limit)
	trips, err := s.repo.DriverTrips(ctx, driverID, !past, after, n+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(trips) > n {
		trips = trips[:n]
		next = encodeCursor(trips[n-1].DepartureAt, trips[n-1].ID)
	}
	return trips, next, nil
}

// DriverTrip is a trip as its driver sees it: seats, passengers and what they can do now.
type DriverTrip struct {
	Trip
	Seats      []Seat // nil for vehicles without seat selection
	Passengers []Passenger
	Actions    []string // START, DEPART, COMPLETE, CANCEL
}

// Passenger is a booking as the driver sees it.
type Passenger struct {
	Booking
	Phone   *string  // only while the booking is active
	Actions []string // ARRIVED, ONBOARD, NO_SHOW, PAYMENT_RECEIVED
	// ConversationID is the booking's chat with the customer, once there is one.
	ConversationID *uuid.UUID
}

// ownTrip returns the driver's trip, or 404 for anyone else's (TRIP-14).
func (s *Service) ownTrip(ctx context.Context, driverID, tripID uuid.UUID, lock bool) (Trip, error) {
	get := s.repo.Trip
	if lock {
		get = s.repo.LockTrip
	}
	t, err := get(ctx, tripID)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && t.DriverID != driverID) {
		return Trip{}, problem.NotFound()
	}
	return t, err
}

// DriverTrip returns one of the driver's trips with its seat map and passengers.
func (s *Service) DriverTrip(ctx context.Context, driverID, tripID uuid.UUID) (DriverTrip, error) {
	t, err := s.ownTrip(ctx, driverID, tripID, false)
	if err != nil {
		return DriverTrip{}, err
	}
	bookings, err := s.repo.TripBookings(ctx, tripID)
	if err != nil {
		return DriverTrip{}, err
	}
	out := DriverTrip{Trip: t, Passengers: []Passenger{}}
	if t.SeatSelection {
		if out.Seats, err = s.repo.Seats(ctx, tripID); err != nil {
			return DriverTrip{}, err
		}
	}
	settled := true
	for _, b := range bookings {
		if in(b.Status, "HELD", "EXPIRED", "CANCELLED") {
			continue
		}
		p, err := s.passenger(ctx, t, b)
		if err != nil {
			return DriverTrip{}, err
		}
		out.Passengers = append(out.Passengers, p)
		settled = settled && !in(b.Status, cancellable...)
	}
	now := s.now()
	switch t.Status {
	case "SCHEDULED":
		if !now.Before(t.DepartureAt.Add(-s.cfg.StartWindow)) {
			out.Actions = append(out.Actions, "START")
		}
		out.Actions = append(out.Actions, "CANCEL")
	case "BOARDING":
		if settled {
			out.Actions = append(out.Actions, "DEPART")
		}
		out.Actions = append(out.Actions, "CANCEL")
	case "IN_PROGRESS":
		out.Actions = append(out.Actions, "COMPLETE")
	}
	if out.Actions == nil {
		out.Actions = []string{}
	}
	return out, nil
}

func (s *Service) passenger(ctx context.Context, t Trip, b Booking) (Passenger, error) {
	p := Passenger{Booking: b, Actions: []string{}}
	var err error
	if p.ConversationID, err = s.conversation(ctx, b.ID); err != nil {
		return Passenger{}, err
	}
	if in(b.Status, contactBooking...) {
		phone, err := s.deps.Phones.Phone(ctx, b.CustomerID)
		if err != nil {
			return Passenger{}, err
		}
		p.Phone = &phone
	}
	if t.Status == "BOARDING" {
		switch b.Status {
		case "DRIVER_EN_ROUTE":
			p.Actions = append(p.Actions, "ARRIVED", "ONBOARD")
			if !s.now().Before(t.DepartureAt.Add(s.cfg.NoShowAfter)) {
				p.Actions = append(p.Actions, "NO_SHOW")
			}
		case "DRIVER_ARRIVED":
			p.Actions = append(p.Actions, "ONBOARD", "NO_SHOW")
		}
	}
	if b.PaymentStatus == "CASH_DUE" {
		p.Actions = append(p.Actions, "PAYMENT_RECEIVED")
	}
	if s.ratings != nil && s.rateable(b) {
		mine, err := s.myRating(ctx, b.ID, t.DriverID)
		if err != nil {
			return Passenger{}, err
		}
		if mine == nil {
			p.Actions = append(p.Actions, "RATE")
		}
	}
	if in(b.Status, contactBooking...) {
		p.Actions = append(p.Actions, "SOS")
	}
	return p, nil
}

// StartTrip opens boarding from 60 minutes before departure: the trip is BOARDING and its
// confirmed passengers see "On the way" (TRIP-09).
func (s *Service) StartTrip(ctx context.Context, driverID, tripID uuid.UUID) (DriverTrip, error) {
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		t, err := s.ownTrip(ctx, driverID, tripID, true)
		if err != nil {
			return err
		}
		if t.Status != "SCHEDULED" {
			return problem.InvalidState("This trip has already started or ended.")
		}
		if s.now().Before(t.DepartureAt.Add(-s.cfg.StartWindow)) {
			return problem.InvalidState("You can start boarding from 60 minutes before departure.")
		}
		if err := s.repo.SetTripStatus(ctx, tripID, []string{"SCHEDULED"}, "BOARDING", nil); err != nil {
			return err
		}
		if _, err := s.repo.SetTripBookingsStatus(ctx, tripID, repository.Change{From: []string{"CONFIRMED"}, To: "DRIVER_EN_ROUTE"}); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "trip", tripID, "trip.boarding", map[string]any{"trip_id": tripID})
	})
	if err != nil {
		return DriverTrip{}, err
	}
	return s.DriverTrip(ctx, driverID, tripID)
}

// DepartTrip leaves with the boarded passengers once nobody is still awaited (TRIP-10).
func (s *Service) DepartTrip(ctx context.Context, driverID, tripID uuid.UUID) (DriverTrip, error) {
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		t, err := s.ownTrip(ctx, driverID, tripID, true)
		if err != nil {
			return err
		}
		if t.Status != "BOARDING" {
			return problem.InvalidState("Start boarding before departing.")
		}
		bookings, err := s.repo.TripBookings(ctx, tripID)
		if err != nil {
			return err
		}
		for _, b := range bookings {
			if in(b.Status, cancellable...) {
				return problem.InvalidState("Mark every passenger on board or no-show first.")
			}
		}
		if err := s.repo.SetTripStatus(ctx, tripID, []string{"BOARDING"}, "IN_PROGRESS", nil); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "trip", tripID, "trip.departed", map[string]any{"trip_id": tripID})
	})
	if err != nil {
		return DriverTrip{}, err
	}
	return s.DriverTrip(ctx, driverID, tripID)
}

// CompleteTrip finishes the trip and its passengers' bookings (TRIP-11).
func (s *Service) CompleteTrip(ctx context.Context, driverID, tripID uuid.UUID) (DriverTrip, error) {
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		t, err := s.ownTrip(ctx, driverID, tripID, true)
		if err != nil {
			return err
		}
		if t.Status != "IN_PROGRESS" {
			return problem.InvalidState("Depart before completing the trip.")
		}
		if err := s.repo.SetTripStatus(ctx, tripID, []string{"IN_PROGRESS"}, "COMPLETED", nil); err != nil {
			return err
		}
		if _, err := s.repo.SetTripBookingsStatus(ctx, tripID, repository.Change{From: []string{"ONBOARD"}, To: "COMPLETED"}); err != nil {
			return err
		}
		// Every booking's chat closes a day after the trip ends, also for passengers who paid
		// (and so completed) earlier; chats already closing after a cancel or no-show keep their time.
		bookings, err := s.repo.TripBookings(ctx, tripID)
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(bookings))
		for i, b := range bookings {
			ids[i] = b.ID
		}
		if err := s.endChats(ctx, ids...); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "trip", tripID, "trip.completed", map[string]any{"trip_id": tripID})
	})
	if err != nil {
		return DriverTrip{}, err
	}
	return s.DriverTrip(ctx, driverID, tripID)
}

// CancelTrip cancels a trip that hasn't departed, with a reason; every live booking is cancelled
// by the driver and its seats released (TRIP-12).
func (s *Service) CancelTrip(ctx context.Context, driverID, tripID uuid.UUID, reason string) (DriverTrip, error) {
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n < 3 || n > 500 {
		return DriverTrip{}, problem.Validation(problem.FieldError{Field: "reason", Code: "length", Message: "Tell your passengers why (3 to 500 characters)."})
	}
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		t, err := s.ownTrip(ctx, driverID, tripID, true)
		if err != nil {
			return err
		}
		return s.cancelTrip(ctx, t, "DRIVER", reason)
	})
	if err != nil {
		return DriverTrip{}, err
	}
	return s.DriverTrip(ctx, driverID, tripID)
}

// passengerStep moves one booking of the driver's boarding trip.
func (s *Service) passengerStep(ctx context.Context, driverID, bookingID uuid.UUID, step func(Trip, Booking) (repository.Change, error)) (Passenger, error) {
	var trip Trip
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		b, err := s.repo.Booking(ctx, bookingID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		if trip, err = s.ownTrip(ctx, driverID, b.TripID, true); err != nil {
			return err
		}
		c, err := step(trip, b)
		if err != nil {
			return err
		}
		if err := s.repo.SetBookingStatus(ctx, bookingID, c); err != nil {
			return err
		}
		if c.To == "NO_SHOW" {
			if err := s.repo.ReleaseSeats(ctx, []uuid.UUID{bookingID}); err != nil {
				return err
			}
			if err := s.endChats(ctx, bookingID); err != nil {
				return err
			}
		}
		return s.repo.Emit(ctx, "booking", bookingID, "booking."+strings.ToLower(c.To), map[string]any{"booking_id": bookingID, "trip_id": trip.ID})
	})
	if errors.Is(err, repository.ErrStale) {
		return Passenger{}, problem.InvalidState("This booking changed meanwhile. Please refresh.")
	}
	if err != nil {
		return Passenger{}, err
	}
	return s.passengerView(ctx, trip.ID, bookingID)
}

func (s *Service) passengerView(ctx context.Context, tripID, bookingID uuid.UUID) (Passenger, error) {
	t, err := s.repo.Trip(ctx, tripID)
	if err != nil {
		return Passenger{}, err
	}
	b, err := s.repo.Booking(ctx, bookingID)
	if err != nil {
		return Passenger{}, err
	}
	return s.passenger(ctx, t, b)
}

var notBoarding = problem.InvalidState("Start boarding first.")

// MarkArrived says the driver is at the passenger's pickup.
func (s *Service) MarkArrived(ctx context.Context, driverID, bookingID uuid.UUID) (Passenger, error) {
	return s.passengerStep(ctx, driverID, bookingID, func(t Trip, b Booking) (repository.Change, error) {
		if t.Status != "BOARDING" {
			return repository.Change{}, notBoarding
		}
		if b.Status != "DRIVER_EN_ROUTE" {
			return repository.Change{}, problem.InvalidState("This passenger isn't waiting for you.")
		}
		return repository.Change{From: []string{"DRIVER_EN_ROUTE"}, To: "DRIVER_ARRIVED"}, nil
	})
}

// MarkOnboard says the passenger is on board.
func (s *Service) MarkOnboard(ctx context.Context, driverID, bookingID uuid.UUID) (Passenger, error) {
	return s.passengerStep(ctx, driverID, bookingID, func(t Trip, b Booking) (repository.Change, error) {
		if t.Status != "BOARDING" {
			return repository.Change{}, notBoarding
		}
		if !in(b.Status, "DRIVER_EN_ROUTE", "DRIVER_ARRIVED") {
			return repository.Change{}, problem.InvalidState("This passenger isn't waiting for you.")
		}
		return repository.Change{From: []string{"DRIVER_EN_ROUTE", "DRIVER_ARRIVED"}, To: "ONBOARD"}, nil
	})
}

// MarkNoShow says the passenger didn't come: after the driver arrived, or 10 minutes after
// departure. Their seats are released.
func (s *Service) MarkNoShow(ctx context.Context, driverID, bookingID uuid.UUID) (Passenger, error) {
	return s.passengerStep(ctx, driverID, bookingID, func(t Trip, b Booking) (repository.Change, error) {
		if t.Status != "BOARDING" {
			return repository.Change{}, notBoarding
		}
		late := !s.now().Before(t.DepartureAt.Add(s.cfg.NoShowAfter))
		if b.Status != "DRIVER_ARRIVED" && !(b.Status == "DRIVER_EN_ROUTE" && late) {
			return repository.Change{}, problem.InvalidState("Mark the passenger no-show after you arrive, or 10 minutes after departure.")
		}
		return repository.Change{From: []string{"DRIVER_EN_ROUTE", "DRIVER_ARRIVED"}, To: "NO_SHOW"}, nil
	})
}

// ConfirmPaymentReceived records that the driver was paid in cash or by bank transfer: the
// earning goes into their week and the commission into what they owe (TRIP-13). Confirming again
// changes nothing.
func (s *Service) ConfirmPaymentReceived(ctx context.Context, driverID, bookingID uuid.UUID, idempotencyKey string) (Passenger, error) {
	b, err := s.repo.Booking(ctx, bookingID)
	if errors.Is(err, repository.ErrNotFound) {
		return Passenger{}, problem.NotFound()
	}
	if err != nil {
		return Passenger{}, err
	}
	t, err := s.ownTrip(ctx, driverID, b.TripID, false)
	if err != nil {
		return Passenger{}, err
	}
	switch b.PaymentStatus {
	case "CASH_COLLECTED":
		return s.passengerView(ctx, t.ID, bookingID)
	case "CASH_DUE":
	default:
		return Passenger{}, problem.InvalidState("This booking isn't waiting for a cash payment.")
	}
	method := pb.CashMethod_CASH_METHOD_CASH
	if b.PaymentMethod == "BANK_TRANSFER" {
		method = pb.CashMethod_CASH_METHOD_BANK_TRANSFER
	}
	res, err := s.deps.Payments.RecordCashPayment(ctx, connect.NewRequest(&pb.RecordCashPaymentRequest{
		Ride: s.ride(t, b), Method: method, IdempotencyKey: idempotencyKey,
	}))
	if err != nil {
		return Passenger{}, rpc.ToProblem(err)
	}
	paymentID, _ := uuid.Parse(res.Msg.PaymentId)
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		if err := s.repo.SetPayment(ctx, bookingID, b.PaymentMethod, "CASH_COLLECTED", &paymentID); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "booking", bookingID, "booking.cash_collected", map[string]any{"booking_id": bookingID, "payment_id": paymentID})
	})
	if err != nil {
		return Passenger{}, err
	}
	return s.passengerView(ctx, t.ID, bookingID)
}

// ride describes a booking to the Payments service.
func (s *Service) ride(t Trip, b Booking) *pb.Ride {
	service := pb.ServiceType_SERVICE_TYPE_SEAT_BOOKING
	if t.Kind == "ON_DEMAND" {
		service = pb.ServiceType_SERVICE_TYPE_ON_DEMAND_RIDE
	}
	return &pb.Ride{
		BookingId: b.ID.String(), CustomerUserId: b.CustomerID.String(), DriverUserId: t.DriverID.String(),
		Fare: &pb.Money{AmountCents: b.Total, Currency: b.Currency}, ServiceType: service, VehicleTypeCode: t.VehicleType,
		RouteLabel: RouteLabel(t), EarnedAt: timestamppb.New(s.now()),
	}
}
