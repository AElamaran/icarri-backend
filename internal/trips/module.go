package trips

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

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
)

// DefaultConfig is the spec's limits.
func DefaultConfig() Config { return service.DefaultConfig() }

// Module is the trips module: wiring only.
type Module struct{ svc *service.Service }

// New wires the module on PostgreSQL.
func New(pool *pgxpool.Pool, d Deps) *Module {
	return &Module{svc: service.New(service.DefaultConfig(), db.Pool{Pool: pool}, repository.New(pool), d)}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(cfg Config, repo Repository, d Deps) *Module {
	return &Module{svc: service.New(cfg, db.NoTx{}, repo, d)}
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

// DriverTrip returns the driver's trip in the contract's shape (dispatch answers an accepted
// offer with it).
func (m *Module) DriverTrip(ctx context.Context, driverID, tripID uuid.UUID) (api.DriverTrip, error) {
	t, err := m.svc.DriverTrip(ctx, driverID, tripID)
	if err != nil {
		return api.DriverTrip{}, err
	}
	return handler.DriverTripAPI(t), nil
}
