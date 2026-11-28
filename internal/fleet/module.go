package fleet

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/fleet/handler"
	"github.com/icarri/icarri-backend/internal/fleet/internal/repository"
	"github.com/icarri/icarri-backend/internal/fleet/service"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
)

// Public types other modules use.
type (
	// OnboardingItem is the vehicle line of a driver's onboarding checklist.
	OnboardingItem = service.OnboardingItem
	// Repository is the storage the module needs; tests pass an in-memory one.
	Repository = service.Repository
	// Uploads takes ownership of finished uploads.
	Uploads = service.Uploads
)

// Module is the fleet module: wiring and its public API.
type Module struct{ svc *service.Service }

// New wires the module on PostgreSQL.
func New(pool *pgxpool.Pool, up Uploads) *Module {
	return &Module{svc: service.New(db.Pool{Pool: pool}, repository.New(pool), up)}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(repo Repository, up Uploads) *Module {
	return &Module{svc: service.New(db.NoTx{}, repo, up)}
}

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) { handler.New(m.svc).Register(g) }

// OnboardingItem reports the driver's best vehicle for the onboarding checklist (profile module).
func (m *Module) OnboardingItem(ctx context.Context, driverID uuid.UUID) (OnboardingItem, error) {
	return m.svc.OnboardingItem(ctx, driverID)
}
