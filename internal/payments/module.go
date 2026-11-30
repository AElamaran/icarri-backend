package payments

import (
	"context"
	"log/slog"
	"net/http"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/payments/handler"
	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/payments/service"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/rpc"
	"github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1/paymentsv1connect"
)

// Public types the wiring and tests use.
type (
	Config     = service.Config
	Cipher     = service.Cipher
	Repository = service.Repository
)

// DefaultConfig is the spec's money limits.
func DefaultConfig() Config { return service.DefaultConfig() }

// Deps are what the service needs besides its storage.
type Deps struct {
	Config       Config
	Cipher       Cipher
	ServiceToken string // the credential the Core API must present
	PublicURL    string // where the apps reach the checkout pages
	Log          *slog.Logger
	Audit        audit.Store // staff actions; New keeps them in the payments database
}

// Module is the Payments & Wallet service: wiring only.
type Module struct {
	svc      *service.Service
	checkout *handler.FakeCheckout
	token    string
	log      *slog.Logger
}

// New wires the service on its PostgreSQL database.
func New(pool *pgxpool.Pool, d Deps) *Module {
	d.Audit = audit.New(pool)
	return wire(db.Pool{Pool: pool}, repository.New(pool), d)
}

// NewWithRepository wires the service on the given repository without database transactions
// (tests with an in-memory repository and an audit.Memory).
func NewWithRepository(repo Repository, d Deps) *Module { return wire(db.NoTx{}, repo, d) }

func wire(tx db.Transactor, repo Repository, d Deps) *Module {
	// The checkout's signing secret is derived from the service credential, so it is never a
	// separate value to configure, and nobody without the credential can confirm a payment.
	checkout := handler.NewFakeCheckout(d.PublicURL, []byte("fake-checkout:"+d.ServiceToken))
	svc := service.New(d.Config, tx, repo, d.Cipher, checkout, d.Audit)
	checkout.Bind(svc, d.Log)
	return &Module{svc: svc, checkout: checkout, token: d.ServiceToken, log: d.Log}
}

// Handler serves the connect service (service credential required) and the card provider's
// checkout page and webhook.
func (m *Module) Handler() http.Handler {
	mux := http.NewServeMux()
	path, h := paymentsv1connect.NewPaymentsServiceHandler(handler.NewRPC(m.svc, m.log),
		connect.WithInterceptors(rpc.ServerInterceptor(m.token)))
	mux.Handle(path, h)
	m.checkout.Routes(mux)
	return mux
}

// WeeklyPayouts is the payouts.weekly job: each ended week becomes a payout request for finance,
// or its money carries over.
func (m *Module) WeeklyPayouts(ctx context.Context) error { return m.svc.WeeklyPayouts(ctx) }
