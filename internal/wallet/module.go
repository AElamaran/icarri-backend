package wallet

import (
	"net/http"

	"connectrpc.com/connect"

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

// Module is the wallet module: wiring only.
type Module struct{ svc *service.Service }

// New wires the module on a Payments client.
func New(p Payments) *Module { return &Module{svc: service.New(p)} }

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) { handler.New(m.svc).Register(g) }
