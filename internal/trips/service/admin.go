package service

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/platform/rpc"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// AdminRepository is the storage the staff side needs.
type AdminRepository interface {
	AdminTrips(ctx context.Context, f repository.TripFilter, after *repository.Cursor, limit int) ([]repository.Trip, error)
	AdminBookings(ctx context.Context, f repository.BookingFilter, after *repository.Cursor, limit int) ([]repository.Booking, error)
	SOSAlerts(ctx context.Context, status string, after *repository.Cursor, limit int) ([]repository.SOSAlert, error)
	SOSAlertByID(ctx context.Context, id uuid.UUID) (repository.SOSAlert, error)
	AcknowledgeSOS(ctx context.Context, id, staff uuid.UUID) error
	ResolveSOS(ctx context.Context, id uuid.UUID, outcome, notes string, staff uuid.UUID) error

	UnpaidBookings(ctx context.Context, customerID uuid.UUID) (int, error)
	Anonymise(ctx context.Context, userID uuid.UUID) error
	AdminPlaces(ctx context.Context, query *string, after int32, limit int) ([]repository.AdminPlace, error)
	AdminPlace(ctx context.Context, id int32) (repository.AdminPlace, error)
	PlaceAncestors(ctx context.Context, id int32) ([]int32, error)
	CreatePlace(ctx context.Context, f repository.PlaceFields) (int32, error)
	UpdatePlace(ctx context.Context, id int32, f repository.PlaceFields) error
}

// TripQuery is a staff trip search; zero fields match everything.
type TripQuery struct {
	Ref      string
	DriverID *uuid.UUID
	Date     *time.Time // a Sri Lanka calendar date
}

// BookingQuery is a staff booking search; zero fields match everything.
type BookingQuery struct {
	Ref        string
	CustomerID *uuid.UUID
	TripID     *uuid.UUID
}

// AdminBooking is a booking with its trip's reference and what was refunded.
type AdminBooking struct {
	Booking
	TripRef  string
	Refunded *int64 // cents in the booking's currency; nil without a refund
}

// SOSAlert is an alert as stored.
type SOSAlert = repository.SOSAlert

// SOSView is an alert with who raised it and who is handling it.
type SOSView struct {
	SOSAlert
	RaisedByName       string
	RaisedByRole       string // CUSTOMER or DRIVER
	Phone              string // the raiser's full number, so support can call back; empty if gone
	AcknowledgedByName *string
}

// ErrNoPhone is what Phones returns when the account has no number any more.
var ErrNoPhone = errors.New("trips: no phone number")

func nonEmpty(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

func staffID(ctx context.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

// AdminTrips finds trips by reference, or by driver and date, latest departure first.
func (s *Service) AdminTrips(ctx context.Context, q TripQuery, limit int, cursor string) ([]Trip, string, error) {
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	f := repository.TripFilter{Ref: nonEmpty(q.Ref), DriverID: q.DriverID}
	if q.Date != nil {
		from := time.Date(q.Date.Year(), q.Date.Month(), q.Date.Day(), 0, 0, 0, 0, lktime.Zone)
		to := from.AddDate(0, 0, 1)
		f.From, f.To = &from, &to
	}
	n := pageSize(limit)
	trips, err := s.repo.AdminTrips(ctx, f, after, n+1)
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

// StaffCancelTrip cancels a trip that hasn't departed, and every live booking on it, as STAFF
// with the reason, and records it in the audit log.
func (s *Service) StaffCancelTrip(ctx context.Context, tripID uuid.UUID, reason string) (Trip, error) {
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n < 3 || n > 500 {
		return Trip{}, problem.Validation(problem.FieldError{Field: "reason", Code: "length", Message: "Give a reason (3 to 500 characters)."})
	}
	err := s.tx.InTx(reqctx.WithReason(ctx, reason), func(ctx context.Context) error {
		t, err := s.repo.LockTrip(ctx, tripID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		if err := s.cancelTrip(ctx, t, "STAFF", reason); err != nil {
			return err
		}
		return s.deps.Audit.Record(ctx, audit.Entry{Action: "trip.cancel", TargetType: "TRIP", TargetID: tripID.String(), Reason: &reason,
			Before: map[string]string{"status": t.Status}, After: map[string]string{"status": "CANCELLED"}})
	})
	if err != nil {
		return Trip{}, err
	}
	return s.repo.Trip(ctx, tripID)
}

// cancelTrip cancels a locked trip that hasn't departed and its live bookings, releasing seats.
func (s *Service) cancelTrip(ctx context.Context, t Trip, by, reason string) error {
	if !in(t.Status, "SCHEDULED", "BOARDING") {
		return problem.InvalidState("A trip that has departed, finished or been cancelled can't be cancelled.")
	}
	if err := s.repo.SetTripStatus(ctx, t.ID, []string{"SCHEDULED", "BOARDING"}, "CANCELLED", &reason); err != nil {
		return err
	}
	ids, err := s.repo.SetTripBookingsStatus(ctx, t.ID, repository.Change{From: liveBooking, To: "CANCELLED", CancelledBy: &by, Reason: &reason})
	if err != nil {
		return err
	}
	if err := s.repo.ReleaseSeats(ctx, ids); err != nil {
		return err
	}
	if err := s.endChats(ctx, ids...); err != nil {
		return err
	}
	return s.repo.Emit(ctx, "trip", t.ID, "trip.cancelled", map[string]any{"trip_id": t.ID, "cancelled_by": by, "cancelled_bookings": ids})
}

// AdminBookings finds bookings by reference, customer or trip, newest first.
func (s *Service) AdminBookings(ctx context.Context, q BookingQuery, limit int, cursor string) ([]AdminBooking, string, error) {
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	n := pageSize(limit)
	bookings, err := s.repo.AdminBookings(ctx, repository.BookingFilter{Ref: nonEmpty(q.Ref), CustomerID: q.CustomerID, TripID: q.TripID}, after, n+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(bookings) > n {
		bookings = bookings[:n]
		next = encodeCursor(bookings[n-1].CreatedAt, bookings[n-1].ID)
	}
	ids := make([]uuid.UUID, 0, len(bookings))
	for _, b := range bookings {
		ids = append(ids, b.TripID)
	}
	trips, err := s.repo.TripsByID(ctx, ids)
	if err != nil {
		return nil, "", err
	}
	refunds, err := s.refunds(ctx, bookings)
	if err != nil {
		return nil, "", err
	}
	out := make([]AdminBooking, len(bookings))
	for i, b := range bookings {
		out[i] = AdminBooking{Booking: b, TripRef: trips[b.TripID].Ref}
		if cents, ok := refunds[b.ID]; ok {
			out[i].Refunded = &cents
		}
	}
	return out, next, nil
}

// refunds asks Payments for the refunded amounts of the bookings marked REFUNDED (none: no call).
func (s *Service) refunds(ctx context.Context, bookings []Booking) (map[uuid.UUID]int64, error) {
	var ids []string
	for _, b := range bookings {
		if b.PaymentStatus == "REFUNDED" {
			ids = append(ids, b.ID.String())
		}
	}
	out := map[uuid.UUID]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	res, err := s.deps.Payments.GetBookingRefunds(ctx, connect.NewRequest(&pb.GetBookingRefundsRequest{BookingIds: ids}))
	if err != nil {
		return nil, rpc.ToProblem(err)
	}
	for id, m := range res.Msg.Refunded {
		if u, err := uuid.Parse(id); err == nil {
			out[u] = m.AmountCents
		}
	}
	return out, nil
}

// StaffRefund refunds a wallet-paid booking to the customer's wallet (ADM-10): Payments refunds
// first, at most once and at most the amount paid, and its idempotency key makes a retry after a
// failure here safe; then the booking is marked REFUNDED. Payments audits it with the money.
func (s *Service) StaffRefund(ctx context.Context, bookingID uuid.UUID, amount int64, currency, reason, idempotencyKey string) (AdminBooking, error) {
	me, err := staffID(ctx)
	if err != nil {
		return AdminBooking{}, err
	}
	b, err := s.repo.Booking(ctx, bookingID)
	if errors.Is(err, repository.ErrNotFound) {
		return AdminBooking{}, problem.NotFound()
	}
	if err != nil {
		return AdminBooking{}, err
	}
	if b.PaymentMethod != "WALLET" || !in(b.PaymentStatus, "PAID", "REFUNDED") {
		return AdminBooking{}, problem.Conflict(problem.CodeConflict, "Only a booking paid from the wallet can be refunded to the wallet.")
	}
	res, err := s.deps.Payments.RefundBooking(ctx, connect.NewRequest(&pb.RefundBookingRequest{
		BookingId: bookingID.String(), Amount: &pb.Money{AmountCents: amount, Currency: currency}, Reason: reason,
		StaffUserId: me.String(), IdempotencyKey: idempotencyKey,
	}))
	if err != nil {
		return AdminBooking{}, rpc.ToProblem(err)
	}
	err = s.tx.InTx(reqctx.WithReason(ctx, reason), func(ctx context.Context) error {
		if err := s.repo.SetPayment(ctx, bookingID, "WALLET", "REFUNDED", b.PaymentIntentID); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "booking", bookingID, "booking.payment_refunded", map[string]any{
			"booking_id": bookingID, "refund_id": res.Msg.RefundId, "amount_cents": res.Msg.Refunded.GetAmountCents(), "currency": currency,
		})
	})
	if err != nil {
		return AdminBooking{}, err
	}
	out, _, err := s.AdminBookings(ctx, BookingQuery{Ref: b.Ref}, 1, "")
	if err != nil || len(out) == 0 {
		return AdminBooking{}, err
	}
	return out[0], nil
}

var sosStatuses = []string{"OPEN", "ACKNOWLEDGED", "RESOLVED", "FALSE_ALARM"}

// SOSAlerts returns the alerts in a status (OPEN by default), oldest first.
func (s *Service) SOSAlerts(ctx context.Context, status string, limit int, cursor string) ([]SOSView, string, error) {
	if status == "" {
		status = "OPEN"
	}
	if !in(status, sosStatuses...) {
		return nil, "", problem.Validation(problem.FieldError{Field: "status", Code: "enum", Message: "Unknown status."})
	}
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	n := pageSize(limit)
	alerts, err := s.repo.SOSAlerts(ctx, status, after, n+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(alerts) > n {
		alerts = alerts[:n]
		next = encodeCursor(alerts[n-1].CreatedAt, alerts[n-1].ID)
	}
	names := map[uuid.UUID]string{}
	out := make([]SOSView, len(alerts))
	for i, a := range alerts {
		if out[i], err = s.sosView(ctx, a, names); err != nil {
			return nil, "", err
		}
	}
	return out, next, nil
}

// AcknowledgeSOS marks an open alert as being handled by the signed-in staff member.
func (s *Service) AcknowledgeSOS(ctx context.Context, id uuid.UUID) (SOSView, error) {
	return s.sosChange(ctx, id, "sos.acknowledge", nil, func(ctx context.Context, me uuid.UUID) error {
		return s.repo.AcknowledgeSOS(ctx, id, me)
	})
}

// ResolveSOS closes an alert as RESOLVED or FALSE_ALARM with notes (ADM-09).
func (s *Service) ResolveSOS(ctx context.Context, id uuid.UUID, outcome, notes string) (SOSView, error) {
	notes = strings.TrimSpace(notes)
	if n := utf8.RuneCountInString(notes); n < 3 || n > 2000 {
		return SOSView{}, problem.Validation(problem.FieldError{Field: "notes", Code: "length", Message: "Say what happened (3 to 2000 characters)."})
	}
	if !in(outcome, "RESOLVED", "FALSE_ALARM") {
		return SOSView{}, problem.Validation(problem.FieldError{Field: "outcome", Code: "enum", Message: "Choose RESOLVED or FALSE_ALARM."})
	}
	return s.sosChange(ctx, id, "sos.resolve", &notes, func(ctx context.Context, me uuid.UUID) error {
		return s.repo.ResolveSOS(ctx, id, outcome, notes, me)
	})
}

// sosChange runs an alert change and its audit entry in one transaction.
func (s *Service) sosChange(ctx context.Context, id uuid.UUID, action string, reason *string, change func(ctx context.Context, me uuid.UUID) error) (SOSView, error) {
	me, err := staffID(ctx)
	if err != nil {
		return SOSView{}, err
	}
	var before, after SOSAlert
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		if before, err = s.repo.SOSAlertByID(ctx, id); err != nil {
			return err
		}
		if err := change(ctx, me); err != nil {
			return err
		}
		if after, err = s.repo.SOSAlertByID(ctx, id); err != nil {
			return err
		}
		return s.deps.Audit.Record(ctx, audit.Entry{Action: action, TargetType: "SOS_ALERT", TargetID: id.String(), Reason: reason,
			Before: map[string]string{"status": before.Status}, After: map[string]string{"status": after.Status}})
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return SOSView{}, problem.NotFound()
	case errors.Is(err, repository.ErrStale):
		return SOSView{}, problem.InvalidState("This alert is already " + strings.ToLower(before.Status) + ".")
	case err != nil:
		return SOSView{}, err
	}
	return s.sosView(ctx, after, map[uuid.UUID]string{})
}

// sosView adds names and the raiser's phone number; names caches names across a page.
func (s *Service) sosView(ctx context.Context, a SOSAlert, names map[uuid.UUID]string) (SOSView, error) {
	v := SOSView{SOSAlert: a, RaisedByRole: "DRIVER"}
	if a.RaisedBy == a.CustomerID {
		v.RaisedByRole = "CUSTOMER"
	}
	var err error
	if v.RaisedByName, err = s.displayName(ctx, a.RaisedBy, names); err != nil {
		return SOSView{}, err
	}
	if a.AcknowledgedBy != nil {
		name, err := s.displayName(ctx, *a.AcknowledgedBy, names)
		if err != nil {
			return SOSView{}, err
		}
		v.AcknowledgedByName = &name
	}
	phone, err := s.deps.Phones.Phone(ctx, a.RaisedBy)
	if err != nil && !errors.Is(err, ErrNoPhone) {
		return SOSView{}, err
	}
	v.Phone = phone
	return v, nil
}

// displayName is the person's card name, or empty before they have saved one.
func (s *Service) displayName(ctx context.Context, id uuid.UUID, names map[uuid.UUID]string) (string, error) {
	if n, ok := names[id]; ok {
		return n, nil
	}
	c, err := s.deps.People.Card(ctx, id)
	if p, ok := problem.As(err); ok && p.Code == problem.CodeProfileIncomplete {
		err = nil
	}
	if err != nil {
		return "", err
	}
	names[id] = c.DisplayName
	return c.DisplayName, nil
}

// Staff place types the handler uses.
type (
	AdminPlace  = repository.AdminPlace
	PlaceFields = repository.PlaceFields
)

// AdminPlaces pages through places by id, inactive ones too; query matches part of the name.
func (s *Service) AdminPlaces(ctx context.Context, query string, limit int, cursor string) ([]AdminPlace, string, error) {
	var after int64
	if cursor != "" {
		var err error
		if after, err = strconv.ParseInt(cursor, 10, 32); err != nil || after < 0 {
			return nil, "", badCursor
		}
	}
	n := pageSize(limit)
	places, err := s.repo.AdminPlaces(ctx, nonEmpty(query), int32(after), n+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(places) > n {
		places = places[:n]
		next = strconv.Itoa(int(places[n-1].ID))
	}
	return places, next, nil
}

// checkParent refuses a parent that doesn't exist or would put the place inside itself.
func (s *Service) checkParent(ctx context.Context, id int32, parent *int32) error {
	if parent == nil {
		return nil
	}
	up, err := s.repo.PlaceAncestors(ctx, *parent)
	if err != nil {
		return err
	}
	if len(up) == 0 {
		return problem.Validation(problem.FieldError{Field: "parent_id", Code: "not_found", Message: "There is no such parent place."})
	}
	if id != 0 && slices.Contains(up, id) {
		return problem.Conflict(problem.CodeConflict, "A place can't be inside itself.")
	}
	return nil
}

// CreatePlace adds a place (409 conflict when the slug is taken), with an audit entry.
func (s *Service) CreatePlace(ctx context.Context, f PlaceFields) (AdminPlace, error) {
	var out AdminPlace
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		if err := s.checkParent(ctx, 0, f.ParentID); err != nil {
			return err
		}
		id, err := s.repo.CreatePlace(ctx, f)
		if errors.Is(err, repository.ErrDuplicate) {
			return problem.Conflict(problem.CodeConflict, "Another place has this slug.")
		}
		if err != nil {
			return err
		}
		if out, err = s.repo.AdminPlace(ctx, id); err != nil {
			return err
		}
		return s.deps.Audit.Record(ctx, audit.Entry{Action: "place.create", TargetType: "PLACE", TargetID: strconv.Itoa(int(id)), After: out})
	})
	return out, err
}

// UpdatePlace edits a place; taking one out of service hides it from search. Coordinates change
// together.
func (s *Service) UpdatePlace(ctx context.Context, id int32, f PlaceFields) (AdminPlace, error) {
	if (f.Lat == nil) != (f.Lng == nil) {
		return AdminPlace{}, problem.Validation(problem.FieldError{Field: "lat", Code: "together", Message: "Send lat and lng together."})
	}
	var out AdminPlace
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		before, err := s.repo.AdminPlace(ctx, id)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		if f.SetParent {
			if err := s.checkParent(ctx, id, f.ParentID); err != nil {
				return err
			}
		}
		if err := s.repo.UpdatePlace(ctx, id, f); err != nil {
			return err
		}
		if out, err = s.repo.AdminPlace(ctx, id); err != nil {
			return err
		}
		return s.deps.Audit.Record(ctx, audit.Entry{Action: "place.update", TargetType: "PLACE", TargetID: strconv.Itoa(int(id)), Before: before, After: out})
	})
	return out, err
}

// DeletionBlocker says why the account can't be deleted yet: a live booking, trips scheduled or
// under way, or a ride not paid for. "" when nothing holds it up.
func (s *Service) DeletionBlocker(ctx context.Context, userID uuid.UUID) (string, error) {
	bookings, err := s.repo.CustomerBookings(ctx, userID, true, nil, 1)
	if err != nil {
		return "", err
	}
	if len(bookings) > 0 {
		return "You have an active booking. Cancel it or finish the ride first.", nil
	}
	trips, err := s.repo.DriverTrips(ctx, userID, true, nil, 1)
	if err != nil {
		return "", err
	}
	if len(trips) > 0 {
		return "You have trips scheduled or under way. Cancel or finish them first.", nil
	}
	unpaid, err := s.repo.UnpaidBookings(ctx, userID)
	if err != nil {
		return "", err
	}
	if unpaid > 0 {
		return "You have a ride that isn't paid for yet. Pay for it first.", nil
	}
	return "", nil
}

// Anonymise removes the name on the user's card and the places on their bookings.
func (s *Service) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.repo.Anonymise(ctx, userID) })
}
