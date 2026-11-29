package trips

import (
	"github.com/jackc/pgx/v5/pgxpool"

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
