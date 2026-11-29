package fleet

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/fleet/handler"
	"github.com/icarri/icarri-backend/internal/fleet/internal/repository"
	"github.com/icarri/icarri-backend/internal/fleet/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
)

// Public types other modules use.
type (
	// OnboardingItem is the vehicle line of a driver's onboarding checklist.
	OnboardingItem = service.OnboardingItem
	// AdminVehicle is a vehicle as staff see it.
	AdminVehicle = service.AdminVehicle
	// Names gives owner names for staff screens (the profile module).
	Names = service.Names
	// Uploads takes ownership of finished uploads.
	Uploads = service.Uploads
	// TripVehicle is an approved vehicle a driver may post a trip with, and its seats.
	TripVehicle = service.TripVehicle
	// TripSeat is one seat a trip can offer.
	TripSeat = service.TripSeat
	// VehicleType is a kind of vehicle and its seat limits.
	VehicleType = service.VehicleType
)

// Repository is the storage the module needs; tests pass an in-memory one.
type Repository interface {
	service.Repository
	service.AdminRepository
}

// Module is the fleet module: wiring and its public API.
type Module struct {
	svc   *service.Service
	admin *service.Admin
}

// New wires the module on PostgreSQL; staff decisions are recorded in the audit log.
func New(pool *pgxpool.Pool, up Uploads, rec audit.Recorder) *Module {
	repo := repository.New(pool)
	return &Module{svc: service.New(db.Pool{Pool: pool}, repo, up), admin: service.NewAdmin(db.Pool{Pool: pool}, repo, rec)}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(repo Repository, up Uploads, rec audit.Recorder) *Module {
	return &Module{svc: service.New(db.NoTx{}, repo, up), admin: service.NewAdmin(db.NoTx{}, repo, rec)}
}

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) {
	handler.New(m.svc).Register(g)
	handler.NewAdmin(m.admin).Register(g)
}

// UseNames sets where owner names come from (profile depends on fleet, so it is linked later).
func (m *Module) UseNames(n Names) { m.admin.UseNames(n) }

// OwnerVehicles returns an owner's vehicles in the contract's shape (the driver review screen).
func (m *Module) OwnerVehicles(ctx context.Context, ownerID uuid.UUID) ([]api.AdminVehicle, error) {
	vs, err := m.admin.OwnerVehicles(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	out := make([]api.AdminVehicle, len(vs))
	for i, v := range vs {
		out[i] = handler.AdminVehicleAPI(v)
	}
	return out, nil
}

// FileKey returns the object key of a vehicle document file (staff downloads).
func (m *Module) FileKey(ctx context.Context, fileID uuid.UUID) (string, error) {
	return m.admin.FileKey(ctx, fileID)
}

// ErrFileNotFound means no vehicle file has the id.
var ErrFileNotFound = service.ErrFileNotFound

// TripVehicle returns the driver's approved vehicle and its seats (trips).
func (m *Module) TripVehicle(ctx context.Context, driverID, vehicleID uuid.UUID) (TripVehicle, error) {
	return m.svc.TripVehicle(ctx, driverID, vehicleID)
}

// VehicleTypes lists the active vehicle types (dispatch checks ride requests against them).
func (m *Module) VehicleTypes(ctx context.Context) ([]VehicleType, error) {
	return m.svc.VehicleTypes(ctx)
}

// OnboardingItem reports the driver's best vehicle for the onboarding checklist (profile module).
func (m *Module) OnboardingItem(ctx context.Context, driverID uuid.UUID) (OnboardingItem, error) {
	return m.svc.OnboardingItem(ctx, driverID)
}
