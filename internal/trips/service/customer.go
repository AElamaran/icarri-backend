package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/rpc"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// SearchInput is a "Find a Ride" query.
type SearchInput struct {
	FromPlace, ToPlace int32
	Date               time.Time // a date (midnight UTC), read in Asia/Colombo
	Seats              int
	VehicleType        *string
	Limit              int
	Cursor             string
}

// Search finds bookable trips (BOOK-01, BOOK-02): scheduled, leaving 15 minutes or more from now
// on the date, from and to the places (or places inside them), with enough seats. The caller's
// own trips are left out.
func (s *Service) Search(ctx context.Context, customerID uuid.UUID, in SearchInput) ([]Trip, string, error) {
	if in.Seats == 0 {
		in.Seats = 1
	}
	if in.Seats < 1 || in.Seats > s.cfg.MaxSeatsPerBooking {
		return nil, "", problem.Validation(problem.FieldError{Field: "seats", Code: "range", Message: "Search for 1 to 6 seats."})
	}
	after, err := decodeCursor(in.Cursor)
	if err != nil {
		return nil, "", err
	}
	from, err := s.repo.PlaceWithin(ctx, in.FromPlace)
	if err != nil {
		return nil, "", err
	}
	to, err := s.repo.PlaceWithin(ctx, in.ToPlace)
	if err != nil {
		return nil, "", err
	}
	var errs []problem.FieldError
	if len(from) == 0 {
		errs = append(errs, problem.FieldError{Field: "from_place_id", Code: "unknown", Message: "Choose where you leave from."})
	}
	if len(to) == 0 {
		errs = append(errs, problem.FieldError{Field: "to_place_id", Code: "unknown", Message: "Choose where you are going."})
	}
	if len(errs) > 0 {
		return nil, "", problem.Validation(errs...)
	}
	dayStart := time.Date(in.Date.Year(), in.Date.Month(), in.Date.Day(), 0, 0, 0, 0, lktime.Zone)
	n := pageSize(in.Limit)
	trips, err := s.repo.SearchTrips(ctx, repository.Search{
		FromPlaces: from, ToPlaces: to, DayStart: dayStart, DayEnd: dayStart.AddDate(0, 0, 1),
		EarliestDeparture: s.now().Add(s.cfg.BookingCutoff), Seats: in.Seats, VehicleType: in.VehicleType,
		ExcludeDriver: customerID, After: after, Limit: n + 1,
	})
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

// Trip returns a trip for Ride Details.
func (s *Service) Trip(ctx context.Context, tripID uuid.UUID) (Trip, error) {
	t, err := s.repo.Trip(ctx, tripID)
	if errors.Is(err, repository.ErrNotFound) {
		return Trip{}, problem.NotFound()
	}
	return t, err
}

// SeatState is a seat on the customer's seat map; it never says who took a seat.
func SeatState(seat Seat) string {
	switch {
	case !seat.Bookable:
		return "UNAVAILABLE"
	case seat.Taken:
		return "TAKEN"
	}
	return "AVAILABLE"
}

// Seats returns a trip's seat map.
func (s *Service) Seats(ctx context.Context, tripID uuid.UUID) ([]Seat, error) {
	if _, err := s.Trip(ctx, tripID); err != nil {
		return nil, err
	}
	return s.repo.Seats(ctx, tripID)
}

// NewBooking is what a customer sends to book seats.
type NewBooking struct {
	TripID         uuid.UUID
	SeatNos        []int // trips with seat selection
	SeatCount      *int  // trips without
	Pickup         *Endpoint
	Dropoff        *Endpoint
	PaymentMethod  string // WALLET, CASH (default) or BANK_TRANSFER; it can change when paying
	IdempotencyKey string
}

// CustomerBooking is a booking as its customer sees it.
type CustomerBooking struct {
	Booking
	Trip        Trip
	DriverPhone *string // only while the booking is active (BOOK-17)
	MyRating    *Rating // the customer's rating of the driver
	// ConversationID is the booking's chat with the driver, once there is one.
	ConversationID *uuid.UUID
	Actions        []string // CANCEL, PAY, RATE, SOS
}

var paymentMethods = []string{"WALLET", "CASH", "BANK_TRANSFER"}

// Book books seats on a trip: CONFIRMED, paid at the end (BOOK-04). A seat someone else holds is
// 409 seat_unavailable (BOOK-05, BOOK-06); too few seats left is 409 insufficient_seats (BOOK-07).
// The same idempotency key returns the same booking; with other details it is 409
// idempotency_key_reused (BOOK-09).
func (s *Service) Book(ctx context.Context, customerID uuid.UUID, in NewBooking) (CustomerBooking, error) {
	if in.PaymentMethod == "" {
		in.PaymentMethod = "CASH"
	}
	if !slices.Contains(paymentMethods, in.PaymentMethod) {
		return CustomerBooking{}, problem.Validation(problem.FieldError{Field: "payment_method", Code: "enum", Message: "Choose wallet, cash or bank transfer."})
	}
	for _, e := range []*Endpoint{in.Pickup, in.Dropoff} {
		if e != nil {
			e.Label = strings.TrimSpace(e.Label)
		}
	}
	if existing, err := s.repo.BookingByKey(ctx, customerID, in.IdempotencyKey); err == nil {
		if existing.TripID != in.TripID || existing.PaymentMethod != in.PaymentMethod || existing.SeatCount != seatCount(in) {
			return CustomerBooking{}, problem.Conflict(problem.CodeIdempotencyKeyReused, "This request was already made with different details.")
		}
		return s.CustomerBooking(ctx, customerID, existing.ID)
	} else if !errors.Is(err, repository.ErrNotFound) {
		return CustomerBooking{}, err
	}

	var id uuid.UUID
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		t, err := s.repo.LockTrip(ctx, in.TripID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		switch {
		case t.DriverID == customerID:
			return problem.InvalidState("You can't book your own trip.") // BOOK-10
		case t.Status != "SCHEDULED" || t.DepartureAt.Before(s.now().Add(s.cfg.BookingCutoff)):
			return problem.InvalidState("This trip can no longer be booked.") // BOOK-03
		}
		seats, err := s.chooseSeats(ctx, t, in)
		if err != nil {
			return err
		}
		if err := s.syncCard(ctx, customerID); err != nil {
			return err
		}
		id, err = s.repo.CreateBooking(ctx, repository.NewBooking{
			Ref: newRef("BK"), TripID: t.ID, CustomerID: customerID, SeatNos: seats, Pickup: in.Pickup, Dropoff: in.Dropoff,
			Price: t.Price, Currency: t.Currency, PaymentMethod: in.PaymentMethod, IdempotencyKey: in.IdempotencyKey,
		})
		if err != nil {
			return err
		}
		if err := s.openChat(ctx, id, customerID, t.DriverID); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "booking", id, "booking.confirmed", map[string]any{"booking_id": id, "trip_id": t.ID, "seat_count": len(seats)})
	})
	switch {
	case errors.Is(err, repository.ErrSeatTaken):
		return CustomerBooking{}, problem.Conflict(problem.CodeSeatUnavailable, "Someone just took that seat. Please choose another.")
	case errors.Is(err, repository.ErrNoSeats):
		return CustomerBooking{}, problem.Conflict(problem.CodeInsufficientSeats, "Not enough seats are left on this trip.")
	case errors.Is(err, repository.ErrNoSeat):
		return CustomerBooking{}, problem.Validation(problem.FieldError{Field: "seat_nos", Code: "unknown", Message: "Choose seats from the seat map."})
	case errors.Is(err, repository.ErrDuplicate): // a concurrent retry won
		existing, err := s.repo.BookingByKey(ctx, customerID, in.IdempotencyKey)
		if err != nil {
			return CustomerBooking{}, err
		}
		return s.CustomerBooking(ctx, customerID, existing.ID)
	case err != nil:
		return CustomerBooking{}, err
	}
	return s.CustomerBooking(ctx, customerID, id)
}

func seatCount(in NewBooking) int {
	if in.SeatCount != nil {
		return *in.SeatCount
	}
	return len(in.SeatNos)
}

// chooseSeats checks the requested seats, or picks the lowest free ones on trips without seat
// selection. The database still has the last word under concurrency (booking_seats_taken_key).
func (s *Service) chooseSeats(ctx context.Context, t Trip, in NewBooking) ([]int, error) {
	if t.SeatSelection {
		if len(in.SeatNos) == 0 || in.SeatCount != nil {
			return nil, problem.Validation(problem.FieldError{Field: "seat_nos", Code: "required", Message: "Choose your seats on the seat map."}) // BOOK-08
		}
	} else if in.SeatCount == nil || len(in.SeatNos) > 0 {
		return nil, problem.Validation(problem.FieldError{Field: "seat_count", Code: "required", Message: "Choose how many seats you need."})
	}
	n := seatCount(in)
	if n < 1 || n > s.cfg.MaxSeatsPerBooking {
		return nil, problem.Validation(problem.FieldError{Field: "seat_count", Code: "range", Message: "Book 1 to 6 seats."})
	}
	if !t.SeatSelection {
		free, err := s.repo.FreeSeats(ctx, t.ID, n)
		if err != nil {
			return nil, err
		}
		if len(free) < n {
			return nil, repository.ErrNoSeats
		}
		return free, nil
	}
	all, err := s.repo.Seats(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	bySeat := map[int]Seat{}
	for _, seat := range all {
		bySeat[seat.No] = seat
	}
	seen := map[int]bool{}
	for _, no := range in.SeatNos {
		seat, ok := bySeat[no]
		switch {
		case !ok || seen[no]:
			return nil, repository.ErrNoSeat
		case !seat.Bookable || seat.Taken:
			return nil, repository.ErrSeatTaken
		}
		seen[no] = true
	}
	return slices.Clone(in.SeatNos), nil
}

// ownBooking returns the customer's booking, or 404 for anyone else's (BOOK-11).
func (s *Service) ownBooking(ctx context.Context, customerID, bookingID uuid.UUID) (Booking, error) {
	b, err := s.repo.Booking(ctx, bookingID)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && b.CustomerID != customerID) {
		return Booking{}, problem.NotFound()
	}
	return b, err
}

// CustomerBooking returns one of the customer's bookings with its trip and what they can do now.
func (s *Service) CustomerBooking(ctx context.Context, customerID, bookingID uuid.UUID) (CustomerBooking, error) {
	b, err := s.ownBooking(ctx, customerID, bookingID)
	if err != nil {
		return CustomerBooking{}, err
	}
	t, err := s.repo.Trip(ctx, b.TripID)
	if err != nil {
		return CustomerBooking{}, err
	}
	out := CustomerBooking{Booking: b, Trip: t, Actions: []string{}}
	if in(b.Status, contactBooking...) {
		phone, err := s.deps.Phones.Phone(ctx, t.DriverID)
		if err != nil {
			return CustomerBooking{}, err
		}
		out.DriverPhone = &phone
	}
	if out.MyRating, err = s.myRating(ctx, b.ID, customerID); err != nil {
		return CustomerBooking{}, err
	}
	if out.ConversationID, err = s.conversation(ctx, b.ID); err != nil {
		return CustomerBooking{}, err
	}
	if in(b.Status, cancellable...) {
		out.Actions = append(out.Actions, "CANCEL")
	}
	if in(b.Status, "ONBOARD", "COMPLETED") && in(b.PaymentStatus, "PENDING", "FAILED") {
		out.Actions = append(out.Actions, "PAY")
	}
	if s.ratings != nil && out.MyRating == nil && s.rateable(b) {
		out.Actions = append(out.Actions, "RATE")
	}
	if in(b.Status, contactBooking...) {
		out.Actions = append(out.Actions, "SOS")
	}
	return out, nil
}

// BookingCard is a booking in the customer's lists.
type BookingCard struct {
	Booking
	Trip Trip
}

// CustomerBookings lists the customer's bookings: upcoming (live) or past.
func (s *Service) CustomerBookings(ctx context.Context, customerID uuid.UUID, past bool, limit int, cursor string) ([]BookingCard, string, error) {
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	n := pageSize(limit)
	bookings, err := s.repo.CustomerBookings(ctx, customerID, !past, after, n+1)
	if err != nil {
		return nil, "", err
	}
	more := len(bookings) > n
	if more {
		bookings = bookings[:n]
	}
	ids := make([]uuid.UUID, len(bookings))
	for i, b := range bookings {
		ids[i] = b.TripID
	}
	trips, err := s.repo.TripsByID(ctx, ids)
	if err != nil {
		return nil, "", err
	}
	out := make([]BookingCard, len(bookings))
	for i, b := range bookings {
		out[i] = BookingCard{Booking: b, Trip: trips[b.TripID]}
	}
	next := ""
	if more {
		last := out[n-1]
		next = encodeCursor(last.Trip.DepartureAt, last.ID)
	}
	return out, next, nil
}

// CancelBooking cancels a booking before boarding; its seats are free again at once (BOOK-12).
func (s *Service) CancelBooking(ctx context.Context, customerID, bookingID uuid.UUID, reason *string) (CustomerBooking, error) {
	if reason != nil {
		r := strings.TrimSpace(*reason)
		if len([]rune(r)) > 500 {
			return CustomerBooking{}, problem.Validation(problem.FieldError{Field: "reason", Code: "length", Message: "Use up to 500 characters."})
		}
		if reason = &r; r == "" {
			reason = nil
		}
	}
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		b, err := s.ownBooking(ctx, customerID, bookingID)
		if err != nil {
			return err
		}
		if _, err := s.repo.LockTrip(ctx, b.TripID); err != nil {
			return err
		}
		if !in(b.Status, cancellable...) {
			return problem.InvalidState("This booking can no longer be cancelled.")
		}
		by := "CUSTOMER"
		if err := s.repo.SetBookingStatus(ctx, bookingID, repository.Change{From: cancellable, To: "CANCELLED", CancelledBy: &by, Reason: reason}); err != nil {
			return err
		}
		if err := s.repo.ReleaseSeats(ctx, []uuid.UUID{bookingID}); err != nil {
			return err
		}
		if err := s.endChats(ctx, bookingID); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "booking", bookingID, "booking.cancelled", map[string]any{"booking_id": bookingID, "trip_id": b.TripID, "by": by})
	})
	if errors.Is(err, repository.ErrStale) {
		return CustomerBooking{}, problem.InvalidState("This booking changed meanwhile. Please refresh.")
	}
	if err != nil {
		return CustomerBooking{}, err
	}
	return s.CustomerBooking(ctx, customerID, bookingID)
}

// Pay completes and pays a ride once the customer is on board or the trip has ended. WALLET
// charges the wallet at once (BOOK-13; 409 insufficient_funds changes nothing, BOOK-14); CASH and
// BANK_TRANSFER wait for the driver to confirm (BOOK-15). Not yet on board is 409 invalid_state
// (BOOK-16). Paying an ONBOARD booking also completes it.
func (s *Service) Pay(ctx context.Context, customerID, bookingID uuid.UUID, method, idempotencyKey string) (CustomerBooking, error) {
	if !slices.Contains(paymentMethods, method) {
		return CustomerBooking{}, problem.Validation(problem.FieldError{Field: "method", Code: "enum", Message: "Choose wallet, cash or bank transfer."})
	}
	b, err := s.ownBooking(ctx, customerID, bookingID)
	if err != nil {
		return CustomerBooking{}, err
	}
	if b.PaymentMethod == method && in(b.PaymentStatus, "PAID", "CASH_DUE", "CASH_COLLECTED") {
		return s.CustomerBooking(ctx, customerID, bookingID) // a retry: already done
	}
	if !in(b.Status, "ONBOARD", "COMPLETED") {
		return CustomerBooking{}, problem.InvalidState("You can pay once you are on board.")
	}
	if !in(b.PaymentStatus, "PENDING", "FAILED") {
		return CustomerBooking{}, problem.InvalidState("This booking is already paid.")
	}
	if method != "WALLET" {
		card, err := s.deps.People.Card(ctx, customerID)
		if err != nil {
			return CustomerBooking{}, err
		}
		if !card.CashPaymentAllowed {
			return CustomerBooking{}, problem.InvalidState("Please pay this ride by wallet.")
		}
	}
	t, err := s.repo.Trip(ctx, b.TripID)
	if err != nil {
		return CustomerBooking{}, err
	}

	status, paymentID := "CASH_DUE", (*uuid.UUID)(nil)
	if method == "WALLET" {
		// Payments charges first; its idempotency key makes a retry after a failure here safe.
		res, err := s.deps.Payments.PayBookingFromWallet(ctx, connect.NewRequest(&pb.PayBookingFromWalletRequest{
			Ride: s.ride(t, b), IdempotencyKey: idempotencyKey,
		}))
		if err != nil {
			return CustomerBooking{}, rpc.ToProblem(err)
		}
		id, _ := uuid.Parse(res.Msg.PaymentId)
		status, paymentID = "PAID", &id
	}
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		if err := s.repo.SetPayment(ctx, bookingID, method, status, paymentID); err != nil {
			return err
		}
		if b.Status == "ONBOARD" {
			if err := s.repo.SetBookingStatus(ctx, bookingID, repository.Change{From: []string{"ONBOARD"}, To: "COMPLETED"}); err != nil && !errors.Is(err, repository.ErrStale) {
				return err
			}
		}
		return s.repo.Emit(ctx, "booking", bookingID, "booking.payment_"+strings.ToLower(status), map[string]any{"booking_id": bookingID, "method": method})
	})
	if err != nil {
		return CustomerBooking{}, err
	}
	return s.CustomerBooking(ctx, customerID, bookingID)
}
