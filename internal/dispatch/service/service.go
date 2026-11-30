// Package service holds the dispatch module's business rules: drivers going online (spec TRIP),
// and on-demand ride requests offered to nearby online drivers until one accepts (spec REQ).
//
// Time-based steps happen when someone looks and on a timer: a shift without a heartbeat for 3
// minutes closes when read, and a request is refreshed (stale offers expire, the next nearest
// drivers get offers, a request past its 10 minutes ends) whenever its customer or a nearby driver
// polls. The dispatch.sweep job (Sweep) does both every few seconds for everyone else.
package service

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/dispatch/internal/repository"
	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/profile"
	"github.com/icarri/icarri-backend/internal/trips"
)

// Repository is the storage the service needs.
type Repository interface {
	OpenShift(ctx context.Context, driverID uuid.UUID) (repository.Shift, error)
	OpenShiftByID(ctx context.Context, id uuid.UUID) (repository.Shift, error)
	CreateShift(ctx context.Context, driverID, vehicleID uuid.UUID, at repository.Point) (repository.Shift, error)
	MoveShift(ctx context.Context, shiftID uuid.UUID, at repository.Point) error
	CloseShift(ctx context.Context, shift repository.Shift, reason string) error
	StaleShifts(ctx context.Context, seenBefore time.Time, limit int) ([]repository.Shift, error)
	NearbyShifts(ctx context.Context, at repository.Point, radiusM int, seenSince time.Time, exclude []uuid.UUID, limit int) ([]repository.Candidate, error)

	CreateRequest(ctx context.Context, n repository.NewRequest) (uuid.UUID, error)
	Request(ctx context.Context, id uuid.UUID) (repository.Request, error)
	LockRequest(ctx context.Context, id uuid.UUID) (repository.Request, error)
	RequestByKey(ctx context.Context, customerID uuid.UUID, key string) (repository.Request, error)
	SearchingNear(ctx context.Context, at repository.Point, limit int) ([]uuid.UUID, error)
	SearchingRequest(ctx context.Context, customerID uuid.UUID) (repository.Request, error)
	SearchingRequests(ctx context.Context, limit int) ([]uuid.UUID, error)
	Anonymise(ctx context.Context, userID uuid.UUID) error
	EndRequest(ctx context.Context, id uuid.UUID, to string, accepted *repository.Accepted, reason *string) error

	Offers(ctx context.Context, requestID uuid.UUID) ([]repository.Offer, error)
	Offer(ctx context.Context, id uuid.UUID) (repository.Offer, error)
	LockOffer(ctx context.Context, id uuid.UUID) (repository.Offer, error)
	DriverOffers(ctx context.Context, driverID uuid.UUID, now time.Time) ([]repository.Offer, error)
	CreateOffer(ctx context.Context, n repository.NewOffer) error
	ExpireOffers(ctx context.Context, requestID uuid.UUID, now time.Time) error
	EndPendingOffers(ctx context.Context, requestID uuid.UUID, to string) error
	RespondOffer(ctx context.Context, id uuid.UUID, to string, quoted *int64, reason *string) error

	Emit(ctx context.Context, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) error
}

// Vehicles is what dispatch needs from the fleet module.
type Vehicles interface {
	TripVehicle(ctx context.Context, driverID, vehicleID uuid.UUID) (fleet.TripVehicle, error)
	VehicleTypes(ctx context.Context) ([]fleet.VehicleType, error)
}

// Trips is what dispatch needs from the trips module.
type Trips interface {
	CreateOnDemand(ctx context.Context, o trips.OnDemand) (tripID, bookingID uuid.UUID, err error)
	DriverBusy(ctx context.Context, driverID uuid.UUID) (bool, error)
	DriverTrip(ctx context.Context, driverID, tripID uuid.UUID) (api.DriverTrip, error)
}

// People is what dispatch needs from the profile module.
type People interface {
	Card(ctx context.Context, userID uuid.UUID) (profile.Card, error)
}

// Deps are the other modules dispatch uses.
type Deps struct {
	Vehicles Vehicles
	Trips    Trips
	People   People
}

// Config holds the matching rules.
type Config struct {
	Currency         string
	RequestTTL       time.Duration // a request searches for 10 minutes
	OfferTTL         time.Duration // each offer waits 60 seconds
	MaxOffers        int           // up to 5 drivers at a time
	RadiusM          int           // within 3 km of the pickup
	HeartbeatTimeout time.Duration // a shift closes after 3 minutes without a heartbeat
	MaxAhead         time.Duration // a request may be scheduled up to 7 days ahead
	CityKmh          float64       // to estimate the driver's arrival: 25 km/h in town
	MinFare          int64         // Rs. 50
}

// DefaultConfig is the spec's rules.
func DefaultConfig() Config {
	return Config{Currency: "LKR", RequestTTL: 10 * time.Minute, OfferTTL: 60 * time.Second, MaxOffers: 5, RadiusM: 3000,
		HeartbeatTimeout: 3 * time.Minute, MaxAhead: 7 * 24 * time.Hour, CityKmh: 25, MinFare: 5000}
}

// Service is the dispatch module's business logic.
type Service struct {
	cfg  Config
	tx   db.Transactor
	repo Repository
	deps Deps
	now  func() time.Time
}

// New returns the service.
func New(cfg Config, tx db.Transactor, repo Repository, d Deps) *Service {
	return &Service{cfg: cfg, tx: tx, repo: repo, deps: d, now: time.Now}
}

// Public storage types the handler maps to the contract.
type (
	Point   = repository.Point
	Place   = repository.Place
	Request = repository.Request
	Offer   = repository.Offer
)

func newRef(prefix string) string {
	const alphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	var sb strings.Builder
	sb.WriteString(prefix + "-")
	for _, c := range b {
		sb.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	return sb.String()
}

// ShortName is how a customer appears to drivers: first name and initial.
func ShortName(name string) string {
	w := strings.Fields(name)
	switch len(w) {
	case 0:
		return "Customer"
	case 1:
		return w[0]
	}
	return w[0] + " " + string([]rune(w[1])[0]) + "."
}

func checkPoint(field string, p Point) *problem.FieldError {
	if p.Lat < -90 || p.Lat > 90 || p.Lng < -180 || p.Lng > 180 {
		return &problem.FieldError{Field: field, Code: "range", Message: "Send a valid location."}
	}
	return nil
}

// ---------------------------------------------------------------- shifts

// Shift is whether a driver is online, and with what.
type Shift struct {
	Online       bool
	ID           uuid.UUID
	Vehicle      *fleet.TripVehicle
	WentOnlineAt *time.Time
	LastSeenAt   *time.Time
}

// openShift returns the driver's open shift, closing it first if its heartbeat stopped (TRIP-03).
func (s *Service) openShift(ctx context.Context, driverID uuid.UUID) (repository.Shift, bool, error) {
	sh, err := s.repo.OpenShift(ctx, driverID)
	if errors.Is(err, repository.ErrNotFound) {
		return repository.Shift{}, false, nil
	}
	if err != nil {
		return repository.Shift{}, false, err
	}
	if s.now().Sub(sh.LastSeenAt) > s.cfg.HeartbeatTimeout {
		err := s.tx.InTx(ctx, func(ctx context.Context) error { return s.repo.CloseShift(ctx, sh, "HEARTBEAT_TIMEOUT") })
		return repository.Shift{}, false, err
	}
	return sh, true, nil
}

func (s *Service) shiftView(ctx context.Context, driverID uuid.UUID, sh repository.Shift, online bool) (Shift, error) {
	if !online {
		return Shift{}, nil
	}
	v, err := s.deps.Vehicles.TripVehicle(ctx, driverID, sh.VehicleID)
	if err != nil {
		return Shift{}, err
	}
	at, seen := sh.WentOnlineAt, sh.LastSeenAt
	return Shift{Online: true, ID: sh.ID, Vehicle: &v, WentOnlineAt: &at, LastSeenAt: &seen}, nil
}

// Shift returns whether the driver is online (TRIP-01).
func (s *Service) Shift(ctx context.Context, driverID uuid.UUID) (Shift, error) {
	sh, online, err := s.openShift(ctx, driverID)
	if err != nil {
		return Shift{}, err
	}
	return s.shiftView(ctx, driverID, sh, online)
}

// GoOnline opens a shift with one of the driver's approved vehicles at their location; a vehicle
// that isn't approved is 409 invalid_state (TRIP-02). Going online again moves the shift, or
// switches vehicle.
func (s *Service) GoOnline(ctx context.Context, driverID uuid.UUID, vehicleID *uuid.UUID, at *Point) (Shift, error) {
	var errs []problem.FieldError
	if vehicleID == nil {
		errs = append(errs, problem.FieldError{Field: "vehicle_id", Code: "required", Message: "Choose the vehicle you are driving."})
	}
	if at == nil {
		errs = append(errs, problem.FieldError{Field: "location", Code: "required", Message: "Turn on location to go online."})
	} else if f := checkPoint("location", *at); f != nil {
		errs = append(errs, *f)
	}
	if len(errs) > 0 {
		return Shift{}, problem.Validation(errs...)
	}
	if _, err := s.deps.Vehicles.TripVehicle(ctx, driverID, *vehicleID); err != nil {
		return Shift{}, err
	}
	var sh repository.Shift
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		current, online, err := s.openShift(ctx, driverID)
		if err != nil {
			return err
		}
		if online && current.VehicleID == *vehicleID {
			sh = current
			return s.repo.MoveShift(ctx, current.ID, *at)
		}
		if online {
			if err := s.repo.CloseShift(ctx, current, "MANUAL"); err != nil {
				return err
			}
		}
		if sh, err = s.repo.CreateShift(ctx, driverID, *vehicleID, *at); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "shift", sh.ID, "driver.online", map[string]any{"driver_id": driverID, "shift_id": sh.ID})
	})
	if errors.Is(err, repository.ErrShiftOpen) {
		return s.Shift(ctx, driverID) // a concurrent "go online" won
	}
	if err != nil {
		return Shift{}, err
	}
	return s.Shift(ctx, driverID)
}

// GoOffline closes the driver's shift; their pending offers expire.
func (s *Service) GoOffline(ctx context.Context, driverID uuid.UUID) (Shift, error) {
	sh, online, err := s.openShift(ctx, driverID)
	if err != nil || !online {
		return Shift{}, err
	}
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		if err := s.repo.CloseShift(ctx, sh, "MANUAL"); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "shift", sh.ID, "driver.offline", map[string]any{"driver_id": driverID, "shift_id": sh.ID})
	})
	return Shift{}, err
}

// TakeOffline closes the driver's shift for a reason such as SUSPENDED (profile, when staff
// suspend a driver); it joins the caller's transaction.
func (s *Service) TakeOffline(ctx context.Context, driverID uuid.UUID, reason string) error {
	sh, err := s.repo.OpenShift(ctx, driverID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.repo.CloseShift(ctx, sh, reason) })
}

// Heartbeat records the driver's location while online; offline is 409 invalid_state.
func (s *Service) Heartbeat(ctx context.Context, driverID uuid.UUID, at Point) error {
	if f := checkPoint("location", at); f != nil {
		return problem.Validation(*f)
	}
	sh, online, err := s.openShift(ctx, driverID)
	if err != nil {
		return err
	}
	if !online {
		return problem.InvalidState("You are offline. Go online again.")
	}
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.repo.MoveShift(ctx, sh.ID, at) })
}

// ---------------------------------------------------------------- ride requests

// NewRequest is what a customer sends to request a ride.
type NewRequest struct {
	VehicleType    string
	Pickup         Place
	Dropoff        Place
	Passengers     int
	ScheduledFor   *time.Time
	OfferedFare    *int64
	Currency       string
	PaymentMethod  string
	IdempotencyKey string
}

// RequestView is a ride request as its customer sees it: the driver only after acceptance.
type RequestView struct {
	Request
	Driver  *profile.Card
	Vehicle *api.VehicleSummary
}

var paymentMethods = []string{"WALLET", "CASH", "BANK_TRANSFER"}

// CreateRequest sends a ride request to nearby drivers (REQ-01). One searching request per
// customer (409 active_request_exists, REQ-03); the same idempotency key returns the same request.
func (s *Service) CreateRequest(ctx context.Context, customerID uuid.UUID, in NewRequest) (RequestView, error) {
	if in.Passengers == 0 {
		in.Passengers = 1
	}
	if in.PaymentMethod == "" {
		in.PaymentMethod = "CASH"
	}
	now := s.now()
	var errs []problem.FieldError
	types, err := s.deps.Vehicles.VehicleTypes(ctx)
	if err != nil {
		return RequestView{}, err
	}
	i := slices.IndexFunc(types, func(t fleet.VehicleType) bool { return t.Code == in.VehicleType })
	switch {
	case i < 0:
		errs = append(errs, problem.FieldError{Field: "vehicle_type", Code: "enum", Message: "Choose a vehicle type."})
	case in.Passengers < 1 || in.Passengers > types[i].MaxCapacity:
		errs = append(errs, problem.FieldError{Field: "passenger_count", Code: "range", Message: "That is more passengers than this vehicle carries."})
	}
	for _, p := range []struct {
		field string
		place *Place
	}{{"pickup", &in.Pickup}, {"dropoff", &in.Dropoff}} {
		p.place.Label = strings.TrimSpace(p.place.Label)
		if n := utf8.RuneCountInString(p.place.Label); n < 1 || n > 200 {
			errs = append(errs, problem.FieldError{Field: p.field, Code: "format", Message: "Choose the place on the map."})
		} else if f := checkPoint(p.field, p.place.Point); f != nil {
			errs = append(errs, *f)
		}
	}
	if t := in.ScheduledFor; t != nil && (t.Before(now.Add(-time.Minute)) || t.After(now.Add(s.cfg.MaxAhead))) {
		errs = append(errs, problem.FieldError{Field: "scheduled_for", Code: "range", Message: "Choose a time within the next 7 days."})
	}
	if f := in.OfferedFare; f != nil && (*f < s.cfg.MinFare || in.Currency != s.cfg.Currency) {
		errs = append(errs, problem.FieldError{Field: "offered_fare", Code: "range", Message: "Offer at least Rs. 50."})
	}
	if !slices.Contains(paymentMethods, in.PaymentMethod) {
		errs = append(errs, problem.FieldError{Field: "payment_method", Code: "enum", Message: "Choose wallet, cash or bank transfer."})
	}
	if len(errs) > 0 {
		return RequestView{}, problem.Validation(errs...)
	}
	if existing, err := s.repo.RequestByKey(ctx, customerID, in.IdempotencyKey); err == nil {
		if existing.VehicleType != in.VehicleType || existing.Pickup.Label != in.Pickup.Label || existing.Dropoff.Label != in.Dropoff.Label {
			return RequestView{}, problem.Conflict(problem.CodeIdempotencyKeyReused, "This request was already made with different details.")
		}
		return s.RequestView(ctx, customerID, existing.ID)
	} else if !errors.Is(err, repository.ErrNotFound) {
		return RequestView{}, err
	}

	var id uuid.UUID
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		id, err = s.repo.CreateRequest(ctx, repository.NewRequest{
			Ref: newRef("RQ"), CustomerID: customerID, VehicleType: in.VehicleType, Passengers: in.Passengers,
			Pickup: in.Pickup, Dropoff: in.Dropoff, ScheduledFor: in.ScheduledFor, OfferedFare: in.OfferedFare,
			Currency: s.cfg.Currency, PaymentMethod: in.PaymentMethod, RadiusM: s.cfg.RadiusM, ExpiresAt: now.Add(s.cfg.RequestTTL),
			IdempotencyKey: in.IdempotencyKey,
		})
		if err != nil {
			return err
		}
		if err := s.repo.Emit(ctx, "ride_request", id, "ride_request.created", map[string]any{"ride_request_id": id}); err != nil {
			return err
		}
		return s.refresh(ctx, id)
	})
	switch {
	case errors.Is(err, repository.ErrActiveRequest):
		return RequestView{}, problem.Conflict(problem.CodeActiveRequestExists, "You already have a ride request waiting for a driver.")
	case errors.Is(err, repository.ErrUnknownPlace):
		return RequestView{}, problem.Validation(problem.FieldError{Field: "pickup.place_id", Code: "unknown", Message: "Choose a place from the list."})
	case errors.Is(err, repository.ErrDuplicate):
		existing, err := s.repo.RequestByKey(ctx, customerID, in.IdempotencyKey)
		if err != nil {
			return RequestView{}, err
		}
		return s.RequestView(ctx, customerID, existing.ID)
	case err != nil:
		return RequestView{}, err
	}
	return s.RequestView(ctx, customerID, id)
}

// ActiveRequest returns the customer's searching request, refreshed, or nil (Home).
func (s *Service) ActiveRequest(ctx context.Context, customerID uuid.UUID) (*RequestView, error) {
	r, err := s.repo.SearchingRequest(ctx, customerID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := s.RequestView(ctx, customerID, r.ID)
	if err != nil || v.Status != "SEARCHING" {
		return nil, err // it ended while refreshing
	}
	return &v, nil
}

// DriverState reports whether the driver is online and how many offers wait for them (Home).
func (s *Service) DriverState(ctx context.Context, driverID uuid.UUID) (online bool, pendingOffers int, err error) {
	sh, err := s.Shift(ctx, driverID)
	if err != nil || !sh.Online {
		return false, 0, err
	}
	offers, err := s.Offers(ctx, driverID)
	return true, len(offers), err
}

// ownRequest returns the customer's request, or 404 for anyone else's.
func (s *Service) ownRequest(ctx context.Context, customerID, id uuid.UUID) (Request, error) {
	r, err := s.repo.Request(ctx, id)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && r.CustomerID != customerID) {
		return Request{}, problem.NotFound()
	}
	return r, err
}

// RequestView returns the customer's request, refreshed: once ACCEPTED it carries the driver,
// their vehicle, the agreed fare and the booking (REQ-04).
func (s *Service) RequestView(ctx context.Context, customerID, id uuid.UUID) (RequestView, error) {
	r, err := s.ownRequest(ctx, customerID, id)
	if err != nil {
		return RequestView{}, err
	}
	if r.Status == "SEARCHING" {
		if err := s.tx.InTx(ctx, func(ctx context.Context) error { return s.refresh(ctx, id) }); err != nil {
			return RequestView{}, err
		}
		if r, err = s.repo.Request(ctx, id); err != nil {
			return RequestView{}, err
		}
	}
	v := RequestView{Request: r}
	if r.Status == "ACCEPTED" && r.AcceptedDriver != nil && r.TripID != nil {
		card, err := s.deps.People.Card(ctx, *r.AcceptedDriver)
		if err != nil {
			return RequestView{}, err
		}
		trip, err := s.deps.Trips.DriverTrip(ctx, *r.AcceptedDriver, *r.TripID)
		if err != nil {
			return RequestView{}, err
		}
		v.Driver, v.Vehicle = &card, &trip.Vehicle
	}
	return v, nil
}

// CancelRequest cancels a searching request; its offers are withdrawn. After acceptance the
// booking is cancelled instead (409 invalid_state, REQ-08).
func (s *Service) CancelRequest(ctx context.Context, customerID, id uuid.UUID, reason *string) (RequestView, error) {
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		if _, err := s.ownRequest(ctx, customerID, id); err != nil {
			return err
		}
		if err := s.refresh(ctx, id); err != nil {
			return err
		}
		r, err := s.repo.LockRequest(ctx, id)
		if err != nil {
			return err
		}
		switch r.Status {
		case "SEARCHING":
		case "ACCEPTED":
			return problem.InvalidState("A driver has accepted. Cancel the booking instead.")
		default:
			return problem.InvalidState("This request has already ended.")
		}
		if err := s.repo.EndRequest(ctx, id, "CANCELLED", nil, reason); err != nil {
			return err
		}
		if err := s.repo.EndPendingOffers(ctx, id, "WITHDRAWN"); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "ride_request", id, "ride_request.cancelled", map[string]any{"ride_request_id": id})
	})
	if err != nil {
		return RequestView{}, err
	}
	return s.RequestView(ctx, customerID, id)
}

// refresh brings a searching request up to date, in the caller's transaction: past its 10
// minutes it ends NO_DRIVER_FOUND (REQ-07); otherwise stale offers expire and the next nearest
// eligible drivers get offers, up to 5 at a time (REQ-06).
func (s *Service) refresh(ctx context.Context, id uuid.UUID) error {
	r, err := s.repo.LockRequest(ctx, id)
	if err != nil || r.Status != "SEARCHING" {
		return err
	}
	now := s.now()
	if !now.Before(r.ExpiresAt) {
		if err := s.repo.EndRequest(ctx, id, "NO_DRIVER_FOUND", nil, nil); err != nil {
			return err
		}
		if err := s.repo.EndPendingOffers(ctx, id, "EXPIRED"); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "ride_request", id, "ride_request.no_driver_found", map[string]any{"ride_request_id": id})
	}
	if err := s.repo.ExpireOffers(ctx, id, now); err != nil {
		return err
	}
	offers, err := s.repo.Offers(ctx, id)
	if err != nil {
		return err
	}
	pending, offered := 0, []uuid.UUID{r.CustomerID}
	for _, o := range offers {
		offered = append(offered, o.DriverID)
		if o.Status == "PENDING" {
			pending++
		}
	}
	need := s.cfg.MaxOffers - pending
	if need <= 0 {
		return nil
	}
	candidates, err := s.repo.NearbyShifts(ctx, r.Pickup.Point, r.RadiusM, now.Add(-s.cfg.HeartbeatTimeout), offered, need*4+5)
	if err != nil {
		return err
	}
	for _, c := range candidates {
		if need == 0 {
			break
		}
		ok, err := s.eligible(ctx, r, c)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		eta := int(float64(c.DistanceM) / (s.cfg.CityKmh * 1000 / 3600))
		err = s.repo.CreateOffer(ctx, repository.NewOffer{RequestID: id, DriverID: c.DriverID, ShiftID: c.ShiftID,
			DistanceM: c.DistanceM, EtaS: eta, ExpiresAt: now.Add(s.cfg.OfferTTL)})
		if errors.Is(err, repository.ErrDuplicate) {
			continue
		}
		if err != nil {
			return err
		}
		need--
	}
	return nil
}

// eligible checks a nearby driver: an approved vehicle of the right type with room for the
// passengers (REQ-02), and not busy with another trip.
func (s *Service) eligible(ctx context.Context, r Request, c repository.Candidate) (bool, error) {
	v, err := s.deps.Vehicles.TripVehicle(ctx, c.DriverID, c.VehicleID)
	if _, isProblem := problem.As(err); isProblem {
		return false, nil // no longer approved, or no longer theirs
	}
	if err != nil {
		return false, err
	}
	if v.TypeCode != r.VehicleType || v.Capacity < r.Passengers {
		return false, nil
	}
	busy, err := s.deps.Trips.DriverBusy(ctx, c.DriverID)
	return !busy, err
}

// ---------------------------------------------------------------- offers

// OfferView is an offer as its driver sees it: no phone number before accepting.
type OfferView struct {
	Offer
	Request  Request
	Customer profile.Card
}

// Offers returns the driver's pending offers (REQ-01, REQ-02). Polling also refreshes the
// searching requests near the driver, so a driver who just came online gets offers.
func (s *Service) Offers(ctx context.Context, driverID uuid.UUID) ([]OfferView, error) {
	sh, online, err := s.openShift(ctx, driverID)
	if err != nil || !online {
		return []OfferView{}, err
	}
	if sh.Location != nil {
		ids, err := s.repo.SearchingNear(ctx, *sh.Location, 10)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if err := s.tx.InTx(ctx, func(ctx context.Context) error { return s.refresh(ctx, id) }); err != nil {
				return nil, err
			}
		}
	}
	offers, err := s.repo.DriverOffers(ctx, driverID, s.now())
	if err != nil {
		return nil, err
	}
	out := make([]OfferView, 0, len(offers))
	for _, o := range offers {
		r, err := s.repo.Request(ctx, o.RequestID)
		if err != nil {
			return nil, err
		}
		card, err := s.deps.People.Card(ctx, r.CustomerID)
		if err != nil {
			return nil, err
		}
		out = append(out, OfferView{Offer: o, Request: r, Customer: card})
	}
	return out, nil
}

var offerUnavailable = problem.Conflict(problem.CodeOfferUnavailable, "This ride request is no longer available.")

// ownOffer returns the driver's offer, or 404 for anyone else's (REQ-09). It doesn't lock: callers
// lock the request first, then the offer, the same order as everywhere else.
func (s *Service) ownOffer(ctx context.Context, driverID, offerID uuid.UUID) (Offer, error) {
	o, err := s.repo.Offer(ctx, offerID)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && o.DriverID != driverID) {
		return Offer{}, problem.NotFound()
	}
	return o, err
}

// Accept accepts an offer: the customer's offered fare, or the driver's quote (required when the
// customer offered none, REQ-04). The first acceptance wins; anyone later gets 409
// offer_unavailable (REQ-05). The request becomes an ON_DEMAND trip with the customer's booking.
func (s *Service) Accept(ctx context.Context, driverID, offerID uuid.UUID, quoted *int64, currency string) (api.DriverTrip, error) {
	var tripID uuid.UUID
	unavailable := false
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		o, err := s.ownOffer(ctx, driverID, offerID)
		if err != nil {
			return err
		}
		if err := s.refresh(ctx, o.RequestID); err != nil {
			return err
		}
		r, err := s.repo.LockRequest(ctx, o.RequestID)
		if err != nil {
			return err
		}
		if o, err = s.repo.LockOffer(ctx, offerID); err != nil {
			return err
		}
		now := s.now()
		if r.Status != "SEARCHING" || o.Status != "PENDING" || !now.Before(o.ExpiresAt) {
			unavailable = true // commit what refresh changed, then answer 409
			return nil
		}
		fare := r.OfferedFare
		if fare == nil {
			if quoted == nil {
				return problem.Validation(problem.FieldError{Field: "quoted_fare", Code: "required", Message: "Enter your fare for this ride."})
			}
			if *quoted < s.cfg.MinFare || currency != s.cfg.Currency {
				return problem.Validation(problem.FieldError{Field: "quoted_fare", Code: "range", Message: "Quote at least Rs. 50."})
			}
			fare = quoted
		}
		sh, err := s.repo.OpenShiftByID(ctx, o.ShiftID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.InvalidState("Go online to accept ride requests.")
		}
		if err != nil {
			return err
		}
		vehicle, err := s.deps.Vehicles.TripVehicle(ctx, driverID, sh.VehicleID)
		if err != nil {
			return err
		}
		departure := now
		if r.ScheduledFor != nil && r.ScheduledFor.After(now) {
			departure = *r.ScheduledFor
		}
		var bookingID uuid.UUID
		tripID, bookingID, err = s.deps.Trips.CreateOnDemand(ctx, trips.OnDemand{
			RequestID: r.ID, DriverID: driverID, CustomerID: r.CustomerID, Vehicle: vehicle,
			Pickup:      trips.Endpoint{PlaceID: r.Pickup.PlaceID, Label: r.Pickup.Label, Lat: r.Pickup.Lat, Lng: r.Pickup.Lng},
			Dropoff:     trips.Endpoint{PlaceID: r.Dropoff.PlaceID, Label: r.Dropoff.Label, Lat: r.Dropoff.Lat, Lng: r.Dropoff.Lng},
			DepartureAt: departure, Fare: *fare, Currency: r.Currency, PaymentMethod: r.PaymentMethod,
		})
		if err != nil {
			return err
		}
		if err := s.repo.RespondOffer(ctx, offerID, "ACCEPTED", fare, nil); err != nil {
			return err
		}
		if err := s.repo.EndPendingOffers(ctx, r.ID, "WITHDRAWN"); err != nil {
			return err
		}
		if err := s.repo.EndRequest(ctx, r.ID, "ACCEPTED", &repository.Accepted{DriverID: driverID, Fare: *fare, TripID: tripID, BookingID: bookingID}, nil); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "ride_request", r.ID, "ride_request.accepted", map[string]any{
			"ride_request_id": r.ID, "driver_id": driverID, "trip_id": tripID, "booking_id": bookingID,
		})
	})
	if errors.Is(err, repository.ErrStale) {
		return api.DriverTrip{}, offerUnavailable
	}
	if err != nil {
		return api.DriverTrip{}, err
	}
	if unavailable {
		return api.DriverTrip{}, offerUnavailable
	}
	return s.deps.Trips.DriverTrip(ctx, driverID, tripID)
}

// Reject turns an offer down; the next nearest eligible driver gets one (REQ-06).
func (s *Service) Reject(ctx context.Context, driverID, offerID uuid.UUID, reason *string) error {
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		o, err := s.ownOffer(ctx, driverID, offerID)
		if err != nil {
			return err
		}
		if _, err := s.repo.LockRequest(ctx, o.RequestID); err != nil {
			return err
		}
		if err := s.repo.RespondOffer(ctx, offerID, "REJECTED", nil, reason); err != nil {
			return err
		}
		return s.refresh(ctx, o.RequestID)
	})
	if errors.Is(err, repository.ErrStale) {
		return offerUnavailable
	}
	return err
}
