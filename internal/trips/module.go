package trips

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/identity"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/trips/handler"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
	"github.com/icarri/icarri-backend/internal/trips/service"
)

// Public types the wiring and tests use.
type (
	// Deps are the other modules and services trips uses.
	Deps = service.Deps
	// Repository is the storage the module needs; tests pass an in-memory one.
	Repository = service.Repository
	// Config holds the booking and posting limits.
	Config = service.Config
	// OnDemand is an accepted ride request to turn into a trip and its booking.
	OnDemand = service.OnDemand
	// Endpoint is a pickup, drop-off, origin or destination.
	Endpoint = service.Endpoint
	// Rating is a star rating someone gave on a booking.
	Rating = service.Rating
	// Ratings is where bookings get their ratings from (the reviews module).
	Ratings = service.Ratings
	// Parties are who is on a booking and where it stands.
	Parties = service.Parties
	// Chats is where bookings keep their conversations (the chat module).
	Chats = service.Chats
	// BookingChat is how a booking appears in chat.
	BookingChat = service.BookingChat
	// BookingFacts and TripFacts are what Recent Activity says about bookings and trips.
	BookingFacts = service.BookingFacts
	TripFacts    = service.TripFacts
)

// RatingWindow is how long after completion a booking can be rated.
const RatingWindow = service.RatingWindow

// DefaultConfig is the spec's limits.
func DefaultConfig() Config { return service.DefaultConfig() }

// Module is the trips module: wiring only.
type Module struct{ svc *service.Service }

// New wires the module on PostgreSQL.
func New(pool *pgxpool.Pool, d Deps) *Module {
	return &Module{svc: service.New(service.DefaultConfig(), db.Pool{Pool: pool}, repository.New(pool), adapt(d))}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(cfg Config, repo Repository, d Deps) *Module {
	return &Module{svc: service.New(cfg, db.NoTx{}, repo, adapt(d))}
}

func adapt(d Deps) Deps {
	if d.Phones != nil {
		d.Phones = phones{d.Phones}
	}
	return d
}

// phones maps identity's "no such account" to the service's "no phone number".
type phones struct{ service.Phones }

func (p phones) Phone(ctx context.Context, userID uuid.UUID) (string, error) {
	n, err := p.Phones.Phone(ctx, userID)
	if errors.Is(err, identity.ErrNoAccount) {
		return "", service.ErrNoPhone
	}
	return n, err
}

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) { handler.New(m.svc).Register(g) }

// CreateOnDemand turns an accepted ride request into a trip and a booking, in the caller's
// transaction (dispatch).
func (m *Module) CreateOnDemand(ctx context.Context, o OnDemand) (tripID, bookingID uuid.UUID, err error) {
	return m.svc.CreateOnDemand(ctx, o)
}

// DriverBusy reports whether the driver is on a trip or has an accepted ride to do (dispatch).
func (m *Module) DriverBusy(ctx context.Context, driverID uuid.UUID) (bool, error) {
	return m.svc.DriverBusy(ctx, driverID)
}

// UseRatings sets where bookings get their ratings from (reviews depends on trips, so it is
// linked after both exist).
func (m *Module) UseRatings(r Ratings) { m.svc.UseRatings(r) }

// BookingParties returns a booking's customer, driver and status (reviews).
func (m *Module) BookingParties(ctx context.Context, bookingID uuid.UUID) (Parties, error) {
	return m.svc.BookingParties(ctx, bookingID)
}

// RefreshCard copies a person's card again after their ratings changed (reviews).
func (m *Module) RefreshCard(ctx context.Context, userID uuid.UUID) error {
	return m.svc.RefreshCard(ctx, userID)
}

// ActiveBooking returns the customer's next or current booking for Home, or nil (activity).
func (m *Module) ActiveBooking(ctx context.Context, customerID uuid.UUID) (*api.BookingCard, error) {
	b, err := m.svc.ActiveBooking(ctx, customerID)
	if err != nil || b == nil {
		return nil, err
	}
	card := handler.BookingCardAPI(*b)
	return &card, nil
}

// NextTrip returns the driver's next live trip for Home, or nil (activity).
func (m *Module) NextTrip(ctx context.Context, driverID uuid.UUID) (*api.DriverTripSummary, error) {
	t, err := m.svc.NextTrip(ctx, driverID)
	if err != nil || t == nil {
		return nil, err
	}
	s := handler.DriverTripSummaryAPI(*t)
	return &s, nil
}

// DriverTrip returns the driver's trip in the contract's shape (dispatch answers an accepted
// offer with it).
func (m *Module) DriverTrip(ctx context.Context, driverID, tripID uuid.UUID) (api.DriverTrip, error) {
	t, err := m.svc.DriverTrip(ctx, driverID, tripID)
	if err != nil {
		return api.DriverTrip{}, err
	}
	return handler.DriverTripAPI(t), nil
}

// DeletionBlocker says why the account can't be deleted yet (identity asks before a deletion).
func (m *Module) DeletionBlocker(ctx context.Context, userID uuid.UUID) (string, error) {
	return m.svc.DeletionBlocker(ctx, userID)
}

// UseChats sets where bookings keep their conversations (chat depends on trips, so it is linked
// after both exist).
func (m *Module) UseChats(c Chats) { m.svc.UseChats(c) }

// BookingChats describes bookings for the chat list: reference, title and each side's name.
func (m *Module) BookingChats(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]BookingChat, error) {
	return m.svc.BookingChats(ctx, bookingIDs)
}

// BookingFacts describes a booking for Recent Activity (the activity projector).
func (m *Module) BookingFacts(ctx context.Context, bookingID uuid.UUID) (BookingFacts, error) {
	return m.svc.BookingFacts(ctx, bookingID)
}

// TripFacts describes a trip and its bookings for Recent Activity (the activity projector).
func (m *Module) TripFacts(ctx context.Context, tripID uuid.UUID) (TripFacts, error) {
	return m.svc.TripFacts(ctx, tripID)
}

// Anonymise removes the user's personal data from this module when their account is anonymised
// (identity's anonymise job, in its transaction).
func (m *Module) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return m.svc.Anonymise(ctx, userID)
}
