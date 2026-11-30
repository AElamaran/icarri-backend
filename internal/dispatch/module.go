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

// RequestFacts is what Recent Activity says about a ride request.
type RequestFacts = service.RequestFacts

// RequestFacts describes a ride request for Recent Activity (the activity projector).
func (m *Module) RequestFacts(ctx context.Context, id uuid.UUID) (RequestFacts, error) {
	return m.svc.RequestFacts(ctx, id)
}

// Sweep is the dispatch.sweep job: stale shifts close and searching requests move on without a poll.
func (m *Module) Sweep(ctx context.Context) error { return m.svc.Sweep(ctx) }

// Anonymise removes the user's personal data from this module when their account is anonymised
// (identity's anonymise job, in its transaction).
func (m *Module) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return m.svc.Anonymise(ctx, userID)
}
