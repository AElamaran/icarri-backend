// Package servicetest provides an in-memory trips repository for tests. It keeps the database's
// rules: a seat has one holder, a trip can't be oversold, a driver or vehicle can't be on two live
// trips at once, and an idempotency key books once.
package servicetest

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/outbox"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// Repository is an in-memory trips repository.
type Repository struct {
	mu       sync.Mutex
	places   []place
	Cards    map[uuid.UUID]repository.Card
	trips    map[uuid.UUID]*tripRow
	bookings map[uuid.UUID]*bookingRow
	seq      int
	Outbox   []string       // event types, in order
	Events   *outbox.Memory // when set, events also go here for the relay (end-to-end tests)
	sos      map[uuid.UUID]*repository.SOSAlert
}

type place struct {
	repository.Place
	parent   *int32
	slug     string
	rank     int
	inactive bool
}

type tripRow struct {
	repository.Trip
	seats []repository.Seat
	seq   int
}

type bookingRow struct {
	repository.Booking
	seats    []int
	released bool
	seq      int
}

// NewRepository returns a repository with a few places: Colombo with its suburbs, Kandy, Galle.
func NewRepository() *Repository {
	r := &Repository{Cards: map[uuid.UUID]repository.Card{}, trips: map[uuid.UUID]*tripRow{}, bookings: map[uuid.UUID]*bookingRow{},
		sos: map[uuid.UUID]*repository.SOSAlert{}}
	colombo := int32(1)
	for _, p := range []place{
		{Place: repository.Place{ID: 1, Name: "Colombo", Kind: "CITY", Lat: 6.9271, Lng: 79.8612}},
		{Place: repository.Place{ID: 2, Name: "Colombo Fort", Kind: "SUBURB", Lat: 6.9344, Lng: 79.8428}, parent: &colombo},
		{Place: repository.Place{ID: 3, Name: "Nugegoda", Kind: "SUBURB", Lat: 6.8649, Lng: 79.8997}, parent: &colombo},
		{Place: repository.Place{ID: 41, Name: "Kandy", Kind: "CITY", Lat: 7.2906, Lng: 80.6337}},
		{Place: repository.Place{ID: 63, Name: "Galle", Kind: "CITY", Lat: 6.0535, Lng: 80.2210}},
	} {
		r.places = append(r.places, p)
	}
	return r
}

func (r *Repository) next() int { r.seq++; return r.seq }

func (r *Repository) SearchPlaces(_ context.Context, query string, limit int) ([]repository.Place, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Place
	for _, p := range r.places {
		if !p.inactive && strings.HasPrefix(strings.ToLower(p.Name), strings.ToLower(query)) && len(out) < limit {
			out = append(out, p.Place)
		}
	}
	return out, nil
}

func (r *Repository) PlaceWithin(_ context.Context, id int32) ([]int32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int32
	for _, p := range r.places {
		if !p.inactive && (p.ID == id || (p.parent != nil && *p.parent == id)) {
			out = append(out, p.ID)
		}
	}
	return out, nil
}

func (r *Repository) UpsertCard(_ context.Context, c repository.Card) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.Cards[c.UserID]; !ok || old.Version <= c.Version {
		r.Cards[c.UserID] = c
	}
	return nil
}

func (r *Repository) Emit(_ context.Context, aggregateType string, id uuid.UUID, eventType string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Outbox = append(r.Outbox, eventType)
	if r.Events != nil {
		r.Events.Add("trips", aggregateType, id, eventType, raw)
	}
	return nil
}

func live(status string) bool {
	return status == "SCHEDULED" || status == "BOARDING" || status == "IN_PROGRESS"
}

func (r *Repository) CreateTrip(_ context.Context, n repository.NewTrip) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.trips {
		if live(t.Status) && (t.DriverID == n.DriverID || t.VehicleID == n.VehicleID) &&
			n.DepartureAt.Before(t.EstArrivalAt) && t.DepartureAt.Before(n.EstArrivalAt) {
			return uuid.Nil, repository.ErrOverlap
		}
	}
	offered := 0
	for _, s := range n.Seats {
		if s.Bookable {
			offered++
		}
	}
	id := uuid.New()
	kind := "SCHEDULED"
	if n.FromRequest != nil {
		kind = "ON_DEMAND"
	}
	r.trips[id] = &tripRow{Trip: repository.Trip{
		ID: id, Ref: n.Ref, Kind: kind, Status: "SCHEDULED", DriverID: n.DriverID, VehicleID: n.VehicleID,
		VehicleType: n.VehicleType, VehicleName: n.VehicleName, PlateNo: n.PlateNo, SeatSelection: n.SeatSelection,
		Origin: n.Origin, Destination: n.Destination, DepartureAt: n.DepartureAt, EstArrivalAt: n.EstArrivalAt,
		Price: n.Price, Currency: n.Currency, SeatsTotal: offered, SeatsAvailable: offered, Notes: n.Notes,
	}, seats: append([]repository.Seat(nil), n.Seats...), seq: r.next()}
	return id, nil
}

func (r *Repository) view(t *tripRow) repository.Trip {
	out := t.Trip
	out.Driver = r.Cards[t.DriverID]
	out.Driver.UserID = t.DriverID
	return out
}

func (r *Repository) Trip(_ context.Context, id uuid.UUID) (repository.Trip, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.trips[id]
	if !ok {
		return repository.Trip{}, repository.ErrNotFound
	}
	return r.view(t), nil
}

// LockTrip is Trip: the mutex already serialises everything.
func (r *Repository) LockTrip(ctx context.Context, id uuid.UUID) (repository.Trip, error) {
	return r.Trip(ctx, id)
}

func (r *Repository) TripsByID(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]repository.Trip, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[uuid.UUID]repository.Trip{}
	for _, id := range ids {
		if t, ok := r.trips[id]; ok {
			out[id] = r.view(t)
		}
	}
	return out, nil
}

func contains(ids []int32, id *int32) bool {
	if id == nil {
		return false
	}
	for _, v := range ids {
		if v == *id {
			return true
		}
	}
	return false
}

func after(t repository.Trip, c *repository.Cursor, asc bool) bool {
	if c == nil {
		return true
	}
	if asc {
		return t.DepartureAt.After(c.At) || (t.DepartureAt.Equal(c.At) && t.ID.String() > c.ID.String())
	}
	return t.DepartureAt.Before(c.At) || (t.DepartureAt.Equal(c.At) && t.ID.String() < c.ID.String())
}

func (r *Repository) sorted(match func(*tripRow) bool, asc bool) []repository.Trip {
	var out []repository.Trip
	for _, t := range r.trips {
		if match(t) {
			out = append(out, r.view(t))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.DepartureAt.Equal(b.DepartureAt) {
			return a.DepartureAt.Before(b.DepartureAt) == asc
		}
		return (a.ID.String() < b.ID.String()) == asc
	})
	return out
}

func (r *Repository) SearchTrips(_ context.Context, s repository.Search) ([]repository.Trip, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	earliest := s.DayStart
	if s.EarliestDeparture.After(earliest) {
		earliest = s.EarliestDeparture
	}
	all := r.sorted(func(t *tripRow) bool {
		return t.Status == "SCHEDULED" && t.Kind == "SCHEDULED" && contains(s.FromPlaces, t.Origin.PlaceID) && contains(s.ToPlaces, t.Destination.PlaceID) &&
			!t.DepartureAt.Before(earliest) && t.DepartureAt.Before(s.DayEnd) && t.SeatsAvailable >= s.Seats &&
			(s.VehicleType == nil || *s.VehicleType == t.VehicleType) && t.DriverID != s.ExcludeDriver
	}, true)
	var out []repository.Trip
	for _, t := range all {
		if after(t, s.After, true) && len(out) < s.Limit {
			out = append(out, t)
		}
	}
	return out, nil
}

func (r *Repository) DriverTrips(_ context.Context, driver uuid.UUID, upcoming bool, c *repository.Cursor, limit int) ([]repository.Trip, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := r.sorted(func(t *tripRow) bool { return t.DriverID == driver && live(t.Status) == upcoming }, upcoming)
	var out []repository.Trip
	for _, t := range all {
		if after(t, c, upcoming) && len(out) < limit {
			out = append(out, t)
		}
	}
	return out, nil
}

func (r *Repository) takenBy(tripID uuid.UUID, no int) *bookingRow {
	for _, b := range r.bookings {
		if b.TripID == tripID && !b.released {
			for _, s := range b.seats {
				if s == no {
					return b
				}
			}
		}
	}
	return nil
}

func (r *Repository) Seats(_ context.Context, tripID uuid.UUID) ([]repository.Seat, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.trips[tripID]
	if !ok {
		return nil, nil
	}
	out := make([]repository.Seat, len(t.seats))
	for i, s := range t.seats {
		s.Taken = r.takenBy(tripID, s.No) != nil
		out[i] = s
	}
	return out, nil
}

func has(set []string, s string) bool {
	for _, v := range set {
		if v == s {
			return true
		}
	}
	return false
}

func (r *Repository) SetTripStatus(_ context.Context, id uuid.UUID, from []string, to string, reason *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.trips[id]
	if !ok || !has(from, t.Status) {
		return repository.ErrStale
	}
	now := time.Now()
	t.Status = to
	switch to {
	case "BOARDING":
		t.StartedAt = &now
	case "COMPLETED":
		t.CompletedAt = &now
	case "CANCELLED":
		t.CancelledAt, t.CancelReason = &now, reason
	}
	return nil
}

func (r *Repository) DriverBusy(_ context.Context, driver uuid.UUID) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.trips {
		if t.DriverID == driver && (t.Status == "BOARDING" || t.Status == "IN_PROGRESS" || (t.Kind == "ON_DEMAND" && t.Status == "SCHEDULED")) {
			return true, nil
		}
	}
	return false, nil
}

func (r *Repository) BookingParties(_ context.Context, id uuid.UUID) (repository.Parties, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bookings[id]
	if !ok {
		return repository.Parties{}, repository.ErrNotFound
	}
	return repository.Parties{BookingID: id, TripID: b.TripID, CustomerID: b.CustomerID, DriverID: r.trips[b.TripID].DriverID,
		Status: b.Status, CompletedAt: b.CompletedAt}, nil
}

func (r *Repository) CreateSOS(_ context.Context, bookingID, raisedBy uuid.UUID, lat, lng *float64) (repository.SOS, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Outbox = append(r.Outbox, "sos.created")
	b := r.bookings[bookingID]
	s := &repository.SOSAlert{ID: uuid.New(), BookingID: bookingID, BookingRef: b.Ref, RaisedBy: raisedBy, CustomerID: b.CustomerID,
		Lat: lat, Lng: lng, Status: "OPEN", CreatedAt: time.Now()}
	r.sos[s.ID] = s
	return repository.SOS{ID: s.ID, BookingID: bookingID, Status: s.Status, CreatedAt: s.CreatedAt}, nil
}

// MoveDeparture changes a trip's departure, as if time had passed (tests).
func (r *Repository) MoveDeparture(id uuid.UUID, departure time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.trips[id]
	d := t.EstArrivalAt.Sub(t.DepartureAt)
	t.DepartureAt, t.EstArrivalAt = departure, departure.Add(d)
}

func (r *Repository) FreeSeats(_ context.Context, tripID uuid.UUID, n int) ([]int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int
	for _, s := range r.trips[tripID].seats {
		if s.Bookable && r.takenBy(tripID, s.No) == nil && len(out) < n {
			out = append(out, s.No)
		}
	}
	return out, nil
}

func (r *Repository) CreateBooking(_ context.Context, n repository.NewBooking) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.bookings {
		if b.CustomerID == n.CustomerID && b.IdempotencyKey == n.IdempotencyKey {
			return uuid.Nil, repository.ErrDuplicate
		}
	}
	t := r.trips[n.TripID]
	labels := map[int]string{}
	for _, s := range t.seats {
		labels[s.No] = s.Label
	}
	var seatLabels []string
	for _, no := range n.SeatNos {
		label, ok := labels[no]
		if !ok {
			return uuid.Nil, repository.ErrNoSeat
		}
		if r.takenBy(n.TripID, no) != nil {
			return uuid.Nil, repository.ErrSeatTaken
		}
		seatLabels = append(seatLabels, label)
	}
	if t.SeatsAvailable < len(n.SeatNos) {
		return uuid.Nil, repository.ErrNoSeats
	}
	t.SeatsAvailable -= len(n.SeatNos)
	id, now := uuid.New(), time.Now()
	total := n.Price * int64(len(n.SeatNos))
	r.bookings[id] = &bookingRow{Booking: repository.Booking{
		ID: id, Ref: n.Ref, TripID: n.TripID, CustomerID: n.CustomerID, Status: "CONFIRMED", SeatCount: len(n.SeatNos), SeatLabels: seatLabels,
		Pickup: n.Pickup, Dropoff: n.Dropoff, Price: n.Price, Subtotal: total, Total: total, Currency: n.Currency,
		PaymentMethod: n.PaymentMethod, PaymentStatus: "PENDING", IdempotencyKey: n.IdempotencyKey, ConfirmedAt: &now, CreatedAt: now,
	}, seats: append([]int(nil), n.SeatNos...), seq: r.next()}
	return id, nil
}

func (r *Repository) bview(b *bookingRow) repository.Booking {
	out := b.Booking
	out.Customer = r.Cards[b.CustomerID]
	out.Customer.UserID = b.CustomerID
	return out
}

func (r *Repository) Booking(_ context.Context, id uuid.UUID) (repository.Booking, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bookings[id]
	if !ok {
		return repository.Booking{}, repository.ErrNotFound
	}
	return r.bview(b), nil
}

func (r *Repository) BookingsByID(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]repository.Booking, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[uuid.UUID]repository.Booking{}
	for _, id := range ids {
		if b, ok := r.bookings[id]; ok {
			out[id] = r.bview(b)
		}
	}
	return out, nil
}

func (r *Repository) BookingByKey(_ context.Context, customer uuid.UUID, key string) (repository.Booking, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.bookings {
		if b.CustomerID == customer && b.IdempotencyKey == key {
			return r.bview(b), nil
		}
	}
	return repository.Booking{}, repository.ErrNotFound
}

func (r *Repository) TripBookings(_ context.Context, tripID uuid.UUID) ([]repository.Booking, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rows []*bookingRow
	for _, b := range r.bookings {
		if b.TripID == tripID {
			rows = append(rows, b)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
	out := make([]repository.Booking, len(rows))
	for i, b := range rows {
		out[i] = r.bview(b)
	}
	return out, nil
}

var liveBookings = []string{"HELD", "CONFIRMED", "DRIVER_EN_ROUTE", "DRIVER_ARRIVED", "ONBOARD"}

func (r *Repository) CustomerBookings(_ context.Context, customer uuid.UUID, upcoming bool, c *repository.Cursor, limit int) ([]repository.Booking, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	type item struct {
		b   *bookingRow
		dep time.Time
	}
	var all []item
	for _, b := range r.bookings {
		if b.CustomerID == customer && has(liveBookings, b.Status) == upcoming {
			all = append(all, item{b, r.trips[b.TripID].DepartureAt})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].dep.Equal(all[j].dep) {
			return all[i].dep.Before(all[j].dep) == upcoming
		}
		return (all[i].b.ID.String() < all[j].b.ID.String()) == upcoming
	})
	var out []repository.Booking
	for _, it := range all {
		if c != nil {
			later := it.dep.After(c.At) || (it.dep.Equal(c.At) && it.b.ID.String() > c.ID.String())
			earlier := it.dep.Before(c.At) || (it.dep.Equal(c.At) && it.b.ID.String() < c.ID.String())
			if (upcoming && !later) || (!upcoming && !earlier) {
				continue
			}
		}
		if len(out) < limit {
			out = append(out, r.bview(it.b))
		}
	}
	return out, nil
}

func (r *Repository) apply(b *bookingRow, c repository.Change) {
	now := time.Now()
	b.Status = c.To
	switch c.To {
	case "ONBOARD":
		b.BoardedAt = &now
	case "COMPLETED":
		b.CompletedAt = &now
	case "CANCELLED":
		b.CancelledAt, b.CancelledBy, b.CancelReason = &now, c.CancelledBy, c.Reason
	}
}

func (r *Repository) SetBookingStatus(_ context.Context, id uuid.UUID, c repository.Change) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bookings[id]
	if !ok || !has(c.From, b.Status) {
		return repository.ErrStale
	}
	r.apply(b, c)
	return nil
}

func (r *Repository) SetTripBookingsStatus(_ context.Context, tripID uuid.UUID, c repository.Change) ([]uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []uuid.UUID
	for _, b := range r.bookings {
		if b.TripID == tripID && has(c.From, b.Status) {
			r.apply(b, c)
			ids = append(ids, b.ID)
		}
	}
	return ids, nil
}

func (r *Repository) ReleaseSeats(_ context.Context, ids []uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		if b, ok := r.bookings[id]; ok && !b.released {
			b.released = true
			r.trips[b.TripID].SeatsAvailable += len(b.seats)
		}
	}
	return nil
}

func (r *Repository) SetPayment(_ context.Context, id uuid.UUID, method, status string, paymentID *uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.bookings[id]
	b.PaymentMethod, b.PaymentStatus = method, status
	if paymentID != nil {
		b.PaymentIntentID = paymentID
	}
	return nil
}
