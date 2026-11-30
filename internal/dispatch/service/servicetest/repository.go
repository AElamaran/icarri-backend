// Package servicetest provides an in-memory dispatch repository for tests. It keeps the
// database's rules: one open shift per driver, one searching request per customer, one offer per
// driver and request. Distances are great-circle, like PostGIS geography.
package servicetest

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/dispatch/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/outbox"
)

// Repository is an in-memory dispatch repository.
type Repository struct {
	mu       sync.Mutex
	shifts   map[uuid.UUID]*shiftRow
	requests map[uuid.UUID]*repository.Request
	offers   []*repository.Offer
	Outbox   []string
	Events   *outbox.Memory   // when set, events also go here for the relay (end-to-end tests)
	Now      func() time.Time // the clock for "last seen" and offer times
}

type shiftRow struct {
	repository.Shift
	closed string // the offline reason once closed
}

// NewRepository returns an empty repository.
func NewRepository() *Repository {
	return &Repository{shifts: map[uuid.UUID]*shiftRow{}, requests: map[uuid.UUID]*repository.Request{}, Now: time.Now}
}

// Distance is the great-circle distance in metres.
func Distance(a, b repository.Point) float64 {
	const earthM = 6371000.0
	lat1, lat2 := a.Lat*math.Pi/180, b.Lat*math.Pi/180
	dLat, dLng := lat2-lat1, (b.Lng-a.Lng)*math.Pi/180
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthM * math.Asin(math.Sqrt(h))
}

func (r *Repository) open(driver uuid.UUID) *shiftRow {
	for _, s := range r.shifts {
		if s.DriverID == driver && s.closed == "" {
			return s
		}
	}
	return nil
}

func (r *Repository) OpenShift(_ context.Context, driver uuid.UUID) (repository.Shift, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.open(driver); s != nil {
		return s.Shift, nil
	}
	return repository.Shift{}, repository.ErrNotFound
}

func (r *Repository) OpenShiftByID(_ context.Context, id uuid.UUID) (repository.Shift, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.shifts[id]; ok && s.closed == "" {
		return s.Shift, nil
	}
	return repository.Shift{}, repository.ErrNotFound
}

func (r *Repository) CreateShift(_ context.Context, driver, vehicle uuid.UUID, at repository.Point) (repository.Shift, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open(driver) != nil {
		return repository.Shift{}, repository.ErrShiftOpen
	}
	now, p := r.Now(), at
	s := &shiftRow{Shift: repository.Shift{ID: uuid.New(), DriverID: driver, VehicleID: vehicle, WentOnlineAt: now, Location: &p, LastSeenAt: now}}
	r.shifts[s.ID] = s
	return s.Shift, nil
}

func (r *Repository) MoveShift(_ context.Context, id uuid.UUID, at repository.Point) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.shifts[id]; ok && s.closed == "" {
		p := at
		s.Location, s.LastSeenAt = &p, r.Now()
	}
	return nil
}

func (r *Repository) CloseShift(_ context.Context, sh repository.Shift, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.shifts[sh.ID]; ok && s.closed == "" {
		s.closed = reason
	}
	for _, o := range r.offers {
		if o.DriverID == sh.DriverID && o.Status == "PENDING" {
			o.Status = "EXPIRED"
		}
	}
	return nil
}

// ClosedReason returns why a shift closed, or "" while open (tests).
func (r *Repository) ClosedReason(id uuid.UUID) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.shifts[id].closed
}

func (r *Repository) NearbyShifts(_ context.Context, at repository.Point, radiusM int, since time.Time, exclude []uuid.UUID, limit int) ([]repository.Candidate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	skip := map[uuid.UUID]bool{}
	for _, id := range exclude {
		skip[id] = true
	}
	var out []repository.Candidate
	for _, s := range r.shifts {
		if s.closed != "" || s.Location == nil || s.LastSeenAt.Before(since) || skip[s.DriverID] {
			continue
		}
		if d := Distance(*s.Location, at); d <= float64(radiusM) {
			out = append(out, repository.Candidate{ShiftID: s.ID, DriverID: s.DriverID, VehicleID: s.VehicleID, DistanceM: int(d)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DistanceM < out[j].DistanceM })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (r *Repository) CreateRequest(_ context.Context, n repository.NewRequest) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.requests {
		if q.CustomerID == n.CustomerID && q.IdempotencyKey == n.IdempotencyKey {
			return uuid.Nil, repository.ErrDuplicate
		}
		if q.CustomerID == n.CustomerID && q.Status == "SEARCHING" {
			return uuid.Nil, repository.ErrActiveRequest
		}
	}
	id := uuid.New()
	r.requests[id] = &repository.Request{ID: id, Ref: n.Ref, CustomerID: n.CustomerID, Status: "SEARCHING", VehicleType: n.VehicleType,
		Passengers: n.Passengers, Pickup: n.Pickup, Dropoff: n.Dropoff, ScheduledFor: n.ScheduledFor, OfferedFare: n.OfferedFare,
		Currency: n.Currency, PaymentMethod: n.PaymentMethod, RadiusM: n.RadiusM, ExpiresAt: n.ExpiresAt,
		IdempotencyKey: n.IdempotencyKey, CreatedAt: r.Now()}
	return id, nil
}

func (r *Repository) Request(_ context.Context, id uuid.UUID) (repository.Request, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if q, ok := r.requests[id]; ok {
		return *q, nil
	}
	return repository.Request{}, repository.ErrNotFound
}

// LockRequest is Request: the mutex already serialises everything.
func (r *Repository) LockRequest(ctx context.Context, id uuid.UUID) (repository.Request, error) {
	return r.Request(ctx, id)
}

func (r *Repository) RequestByKey(_ context.Context, customer uuid.UUID, key string) (repository.Request, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.requests {
		if q.CustomerID == customer && q.IdempotencyKey == key {
			return *q, nil
		}
	}
	return repository.Request{}, repository.ErrNotFound
}

func (r *Repository) SearchingRequest(_ context.Context, customer uuid.UUID) (repository.Request, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.requests {
		if q.CustomerID == customer && q.Status == "SEARCHING" {
			return *q, nil
		}
	}
	return repository.Request{}, repository.ErrNotFound
}

func (r *Repository) SearchingNear(_ context.Context, at repository.Point, limit int) ([]uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []uuid.UUID
	for _, q := range r.requests {
		if q.Status == "SEARCHING" && Distance(q.Pickup.Point, at) <= float64(q.RadiusM) && len(out) < limit {
			out = append(out, q.ID)
		}
	}
	return out, nil
}

func (r *Repository) EndRequest(_ context.Context, id uuid.UUID, to string, a *repository.Accepted, reason *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	q, ok := r.requests[id]
	if !ok || q.Status != "SEARCHING" {
		return repository.ErrStale
	}
	now := r.Now()
	q.Status = to
	switch to {
	case "ACCEPTED":
		q.AcceptedDriver, q.AcceptedAt, q.AgreedFare, q.TripID, q.BookingID = &a.DriverID, &now, &a.Fare, &a.TripID, &a.BookingID
	case "CANCELLED":
		q.CancelledAt = &now
	}
	return nil
}

// Expire moves a request's deadline into the past, as if 10 minutes had gone by (tests).
func (r *Repository) Expire(id uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests[id].ExpiresAt = r.Now().Add(-time.Second)
}

// ExpireOffer moves an offer's deadline into the past (tests).
func (r *Repository) ExpireOffer(id uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.offers {
		if o.ID == id {
			o.ExpiresAt = r.Now().Add(-time.Second)
		}
	}
}

func (r *Repository) Offers(_ context.Context, requestID uuid.UUID) ([]repository.Offer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Offer
	for _, o := range r.offers {
		if o.RequestID == requestID {
			out = append(out, *o)
		}
	}
	return out, nil
}

func (r *Repository) Offer(_ context.Context, id uuid.UUID) (repository.Offer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.offers {
		if o.ID == id {
			return *o, nil
		}
	}
	return repository.Offer{}, repository.ErrNotFound
}

// LockOffer is Offer.
func (r *Repository) LockOffer(ctx context.Context, id uuid.UUID) (repository.Offer, error) {
	return r.Offer(ctx, id)
}

func (r *Repository) DriverOffers(_ context.Context, driver uuid.UUID, now time.Time) ([]repository.Offer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Offer
	for _, o := range r.offers {
		if o.DriverID == driver && o.Status == "PENDING" && o.ExpiresAt.After(now) {
			out = append(out, *o)
		}
	}
	return out, nil
}

func (r *Repository) CreateOffer(_ context.Context, n repository.NewOffer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.offers {
		if o.RequestID == n.RequestID && o.DriverID == n.DriverID {
			return repository.ErrDuplicate
		}
	}
	eta := n.EtaS
	r.offers = append(r.offers, &repository.Offer{ID: uuid.New(), RequestID: n.RequestID, DriverID: n.DriverID, ShiftID: n.ShiftID,
		Status: "PENDING", DistanceM: n.DistanceM, EtaS: &eta, ExpiresAt: n.ExpiresAt, CreatedAt: r.Now()})
	return nil
}

func (r *Repository) ExpireOffers(_ context.Context, requestID uuid.UUID, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.offers {
		if o.RequestID == requestID && o.Status == "PENDING" && !o.ExpiresAt.After(now) {
			o.Status = "EXPIRED"
		}
	}
	return nil
}

func (r *Repository) EndPendingOffers(_ context.Context, requestID uuid.UUID, to string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.offers {
		if o.RequestID == requestID && o.Status == "PENDING" {
			o.Status = to
		}
	}
	return nil
}

func (r *Repository) RespondOffer(_ context.Context, id uuid.UUID, to string, quoted *int64, _ *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.offers {
		if o.ID == id {
			if o.Status != "PENDING" {
				return repository.ErrStale
			}
			o.Status, o.Quoted = to, quoted
			return nil
		}
	}
	return repository.ErrStale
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
		r.Events.Add("dispatch", aggregateType, id, eventType, raw)
	}
	return nil
}

func (r *Repository) StaleShifts(_ context.Context, seenBefore time.Time, limit int) ([]repository.Shift, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Shift
	for _, s := range r.shifts {
		if s.closed == "" && s.LastSeenAt.Before(seenBefore) && len(out) < limit {
			out = append(out, s.Shift)
		}
	}
	return out, nil
}

func (r *Repository) SearchingRequests(_ context.Context, limit int) ([]uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []uuid.UUID
	for _, q := range r.requests {
		if q.Status == "SEARCHING" && len(out) < limit {
			out = append(out, q.ID)
		}
	}
	return out, nil
}

// OfferStatuses returns the statuses of a request's offers by driver (tests).
func (r *Repository) OfferStatuses(requestID uuid.UUID) map[uuid.UUID]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[uuid.UUID]string{}
	for _, o := range r.offers {
		if o.RequestID == requestID {
			out[o.DriverID] = o.Status
		}
	}
	return out
}

// SetLastSeen moves a shift's last heartbeat (tests of the 3-minute timeout).
func (r *Repository) SetLastSeen(id uuid.UUID, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shifts[id].LastSeenAt = at
}

func (r *Repository) Anonymise(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.requests {
		if q.CustomerID == userID {
			q.Pickup.Label, q.Dropoff.Label = "Removed", "Removed"
		}
	}
	return nil
}
