package chat

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/chat/handler"
	"github.com/icarri/icarri-backend/internal/chat/internal/repository"
	"github.com/icarri/icarri-backend/internal/chat/service"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
)

// Public types the wiring and tests use.
type (
	// Bookings is what chat needs from the trips module.
	Bookings = service.Bookings
	// Repository is the storage the module needs; tests pass an in-memory one.
	Repository = service.Repository
)

// CloseAfter is how long after a booking ends its conversation stays open.
const CloseAfter = service.CloseAfter

// Module is the chat module: wiring and its public API. It implements trips.Chats.
type Module struct{ svc *service.Service }

// New wires the module on PostgreSQL.
func New(pool *pgxpool.Pool, bookings Bookings, log *slog.Logger) *Module {
	return &Module{svc: service.New(db.Pool{Pool: pool}, repository.New(pool), bookings, log)}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(repo Repository, bookings Bookings, log *slog.Logger) *Module {
	return &Module{svc: service.New(db.NoTx{}, repo, bookings, log)}
}

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) { handler.New(m.svc).Register(g) }

// OpenBookingChat opens a confirmed booking's conversation (trips, in its transaction).
func (m *Module) OpenBookingChat(ctx context.Context, bookingID, customerID, driverID uuid.UUID) error {
	return m.svc.OpenBookingChat(ctx, bookingID, customerID, driverID)
}

// EndBookingChats closes the bookings' conversations a day after they ended (trips).
func (m *Module) EndBookingChats(ctx context.Context, bookingIDs []uuid.UUID, endedAt time.Time) error {
	return m.svc.EndBookingChats(ctx, bookingIDs, endedAt)
}

// BookingConversations maps bookings to their conversations (trips shows them on bookings).
func (m *Module) BookingConversations(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	return m.svc.BookingConversations(ctx, bookingIDs)
}

// CloseDue is the chat.close job: conversations past their closing time close, old messages go.
func (m *Module) CloseDue(ctx context.Context) error { return m.svc.CloseDue(ctx) }

// Anonymise removes the user's personal data from this module when their account is anonymised
// (identity's anonymise job, in its transaction).
func (m *Module) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return m.svc.Anonymise(ctx, userID)
}
