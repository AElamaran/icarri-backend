package reviews

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/reviews/handler"
	"github.com/icarri/icarri-backend/internal/reviews/internal/repository"
	"github.com/icarri/icarri-backend/internal/reviews/service"
	"github.com/icarri/icarri-backend/internal/trips"
)

// Public types the wiring and tests use.
type (
	// Bookings is what reviews needs from the trips module.
	Bookings = service.Bookings
	// People is what reviews needs from the profile module.
	People = service.People
	// Repository is the storage the module needs; tests pass an in-memory one.
	Repository = service.Repository
)

// Module is the reviews module: wiring and its public API.
type Module struct{ svc *service.Service }

// New wires the module on PostgreSQL.
func New(pool *pgxpool.Pool, bookings Bookings, people People) *Module {
	return &Module{svc: service.New(db.Pool{Pool: pool}, repository.New(pool), bookings, people)}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(repo Repository, bookings Bookings, people People) *Module {
	return &Module{svc: service.New(db.NoTx{}, repo, bookings, people)}
}

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) { handler.New(m.svc).Register(g) }

// MyRating returns the rater's rating on a booking, or nil (trips shows it on bookings).
func (m *Module) MyRating(ctx context.Context, bookingID, raterID uuid.UUID) (*trips.Rating, error) {
	return m.svc.MyRating(ctx, bookingID, raterID)
}

// Anonymise removes the user's personal data from this module when their account is anonymised
// (identity's anonymise job, in its transaction).
func (m *Module) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return m.svc.Anonymise(ctx, userID)
}
