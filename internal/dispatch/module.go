package dispatch

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/dispatch/handler"
	"github.com/icarri/icarri-backend/internal/dispatch/internal/repository"
	"github.com/icarri/icarri-backend/internal/dispatch/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
)

// Public types the wiring and tests use.
type (
	// Deps are the other modules dispatch uses.
	Deps = service.Deps
	// Repository is the storage the module needs; tests pass an in-memory one.
	Repository = service.Repository
	// Config holds the matching rules.
	Config = service.Config
)

// DefaultConfig is the spec's matching rules.
func DefaultConfig() Config { return service.DefaultConfig() }

// Module is the dispatch module: wiring only.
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

// TakeOffline closes the driver's shift (profile calls it when staff suspend a driver).
func (m *Module) TakeOffline(ctx context.Context, driverID uuid.UUID, reason string) error {
	return m.svc.TakeOffline(ctx, driverID, reason)
}

// ActiveRequest returns the customer's searching ride request, or nil (Home).
func (m *Module) ActiveRequest(ctx context.Context, customerID uuid.UUID) (*api.CustomerRideRequest, error) {
	v, err := m.svc.ActiveRequest(ctx, customerID)
	if err != nil || v == nil {
		return nil, err
	}
	r := handler.RequestAPI(*v)
	return &r, nil
}

// DriverState reports whether the driver is online and how many offers wait for them (Home).
func (m *Module) DriverState(ctx context.Context, driverID uuid.UUID) (online bool, pendingOffers int, err error) {
	return m.svc.DriverState(ctx, driverID)
}

// DeletionBlocker says why the account can't be deleted yet: a ride request still searching, or
// the driver online. "" when nothing holds it up (identity asks before a deletion).
func (m *Module) DeletionBlocker(ctx context.Context, userID uuid.UUID) (string, error) {
	req, err := m.ActiveRequest(ctx, userID)
	if err != nil {
		return "", err
	}
	if req != nil {
		return "You are looking for a ride. Cancel the request first.", nil
	}
	online, _, err := m.DriverState(ctx, userID)
	if err != nil {
		return "", err
	}
	if online {
		return "You are online. Go offline first.", nil
	}
	return "", nil
}
