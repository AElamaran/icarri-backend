package activity

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/activity/handler"
	"github.com/icarri/icarri-backend/internal/activity/internal/repository"
	"github.com/icarri/icarri-backend/internal/activity/service"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/outbox"
)

// Public types the wiring and tests use.
type (
	// Deps are the other modules and services Home is made from.
	Deps = service.Deps
	// Repository is the storage the module needs; tests pass an in-memory one.
	Repository = service.Repository
)

// Module is the activity module: wiring only.
type Module struct{ svc *service.Service }

// New wires the module on PostgreSQL.
func New(pool *pgxpool.Pool, d Deps) *Module {
	return &Module{svc: service.New(repository.New(pool), d)}
}

// NewWithRepository wires the module on the given repository (end-to-end tests).
func NewWithRepository(repo Repository, d Deps) *Module { return &Module{svc: service.New(repo, d)} }

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) { handler.New(m.svc).Register(g) }

// Projector is the outbox consumer that builds Recent Activity from events.
func (m *Module) Projector() outbox.Consumer { return m.svc.Projector() }
