package wallet

import (
	"context"
	"net/http"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/rpc"
	"github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1/paymentsv1connect"
	"github.com/icarri/icarri-backend/internal/wallet/handler"
	"github.com/icarri/icarri-backend/internal/wallet/service"
)

// Payments is the generated Payments service client.
type Payments = service.Payments

// NewPaymentsClient connects to the Payments service with the service credential; every call
// carries the caller's id, request id and actor kind so Payments' audit trail matches ours.
func NewPaymentsClient(httpClient *http.Client, baseURL, token string) Payments {
	return paymentsv1connect.NewPaymentsServiceClient(httpClient, baseURL, connect.WithInterceptors(rpc.ClientInterceptor(token)))
}

// Names gives people's full names (the profile module), for the finance screens.
type Names = service.Names

// Module is the wallet module: wiring only.
type Module struct{ svc *service.Service }

// New wires the module on a Payments client; names may be nil where no admin route is used.
func New(p Payments, names Names) *Module { return &Module{svc: service.New(p, names)} }

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) { handler.New(m.svc).Register(g) }

// AuditEntries reads the Payments service's audit entries, newest first (the admin audit log
// merges them with the Core API's).
func (m *Module) AuditEntries(ctx context.Context, f audit.Filter, before *audit.Cursor, limit int) ([]audit.Stored, error) {
	return m.svc.AuditEntries(ctx, f, before, limit)
}

// DeletionBlocker says why the account can't be deleted yet (identity asks before a deletion).
func (m *Module) DeletionBlocker(ctx context.Context, userID uuid.UUID) (string, error) {
	return m.svc.DeletionBlocker(ctx, userID)
}
