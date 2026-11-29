// Package handler is the wallet module's HTTP layer. It maps between the contract's types and the
// Payments service's messages; no rules.
package handler

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/wallet/service"
)

// Handler serves the money endpoints.
type Handler struct{ svc *service.Service }

// New returns the handler.
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// Register adds the routes. The wallet is for every signed-in user; earnings and payouts are
// driver endpoints that work before approval, so a driver can always see what they are owed.
func (h *Handler) Register(g httpx.Groups) {
	g.Me.GET("/wallet", h.wallet)
	g.Me.GET("/wallet/transactions", h.transactions)
	g.Me.POST("/wallet/top-ups", h.createTopUp, g.Idempotent)
	g.Me.GET("/wallet/top-ups/:topUpId", h.topUp)
	g.Driver.GET("/earnings", h.earnings)
	g.Driver.GET("/payout-account", h.payoutAccount)
	g.Driver.PUT("/payout-account", h.setPayoutAccount)
	g.Driver.GET("/payouts", h.payouts)
	g.Driver.POST("/payouts", h.requestPayout, g.Idempotent)
	h.registerAdmin(g)
}

func caller(c echo.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

// page reads limit and cursor; the contract has already checked their format.
func page(c echo.Context) (int, string) {
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	return limit, c.QueryParam("cursor")
}

func money(m *pb.Money) api.Money {
	if m == nil {
		return api.Money{Currency: "LKR"}
	}
	return api.Money{AmountCents: m.AmountCents, Currency: m.Currency}
}

// parseID reads an id from the Payments service, which only sends ids it made; a malformed one
// becomes the zero UUID rather than a panic in the request path.
func parseID(s string) uuid.UUID {
	id, _ := uuid.Parse(s)
	return id
}

func toPB(m api.Money) *pb.Money { return &pb.Money{AmountCents: m.AmountCents, Currency: m.Currency} }

// enum is the contract's spelling of a proto enum value: TOP_UP_STATUS_PENDING → PENDING.
func enum(v interface{ String() string }, prefix string) string {
	return strings.TrimPrefix(v.String(), prefix)
}

func date(s string) openapi_types.Date {
	t, _ := time.Parse(time.DateOnly, s)
	return openapi_types.Date{Time: t}
}

func (h *Handler) wallet(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	w, err := h.svc.Wallet(c.Request().Context(), me)
	if err != nil {
		return err
	}
	out := api.Wallet{Balance: money(w.Balance), Status: api.WalletStatus(enum(w.Status, "WALLET_STATUS_"))}
	out.Limits.MinTopUp, out.Limits.MaxTopUp, out.Limits.MaxBalance = money(w.MinTopUp), money(w.MaxTopUp), money(w.MaxBalance)
	return c.JSON(http.StatusOK, out)
}

var descriptionKeys = map[string]string{
	"TOP_UP": "wallet.top_up", "RIDE_PAYMENT": "wallet.ride_payment", "REFUND": "wallet.refund", "REWARD": "wallet.reward", "ADJUSTMENT": "wallet.adjustment",
}

func (h *Handler) transactions(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	limit, cursor := page(c)
	res, err := h.svc.Transactions(c.Request().Context(), me, limit, cursor)
	if err != nil {
		return err
	}
	items := make([]api.WalletTransaction, len(res.Items))
	for i, t := range res.Items {
		typ := enum(t.Type, "TRANSACTION_TYPE_")
		key := descriptionKeys[typ]
		items[i] = api.WalletTransaction{
			Id: parseID(t.Id), Type: api.WalletTransactionType(typ), Direction: api.WalletTransactionDirection(enum(t.Direction, "DIRECTION_")),
			Amount: money(t.Amount), BalanceAfter: money(t.BalanceAfter), DescriptionKey: &key, OccurredAt: t.OccurredAt.AsTime(),
		}
		if r := t.Reference; r != nil {
			items[i].Reference = &struct {
				Id   openapi_types.UUID                 `json:"id"`
				Type api.WalletTransactionReferenceType `json:"type"`
			}{Id: parseID(r.Id), Type: api.WalletTransactionReferenceType(enum(r.Type, "REFERENCE_TYPE_"))}
		}
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(res.NextCursor)})
}

func nextCursor(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func topUp(t *pb.TopUp) api.TopUp {
	out := api.TopUp{
		Id: parseID(t.Id), Status: api.TopUpStatus(enum(t.Status, "TOP_UP_STATUS_")), Amount: money(t.Amount),
		CheckoutUrl: t.CheckoutUrl, FailureReason: t.FailureReason, CreatedAt: t.CreatedAt.AsTime(),
	}
	if t.ExpiresAt != nil {
		at := t.ExpiresAt.AsTime()
		out.ExpiresAt = &at
	}
	return out
}

func (h *Handler) createTopUp(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.TopUpInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	t, err := h.svc.CreateTopUp(c.Request().Context(), me, toPB(in.Amount), c.Request().Header.Get("Idempotency-Key"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, topUp(t))
}

func (h *Handler) topUp(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Param("topUpId"))
	if err != nil {
		return problem.NotFound()
	}
	t, err := h.svc.TopUp(c.Request().Context(), me, id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, topUp(t))
}

func (h *Handler) earnings(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	e, err := h.svc.Earnings(c.Request().Context(), me, c.QueryParam("week"))
	if err != nil {
		return err
	}
	out := api.Earnings{
		Week: e.Week, StartDate: date(e.StartDate), EndDate: date(e.EndDate), Gross: money(e.Gross), Net: money(e.Net),
		RideCount: int(e.RideCount), ParcelCount: int(e.ParcelCount), CashCommissionOwed: money(e.CashCommissionOwed),
		AvailableForPayout: money(e.AvailableForPayout), NextPayoutDate: date(e.NextPayoutDate), Items: make([]api.EarningItem, len(e.Items)),
	}
	out.Commission.RateBps, out.Commission.Amount = int(e.CommissionRateBps), money(e.Commission)
	for i, it := range e.Items {
		out.Items[i] = api.EarningItem{
			Id: parseID(it.Id), BookingId: parseID(it.BookingId), ServiceType: api.EarningItemServiceType(enum(it.ServiceType, "SERVICE_TYPE_")),
			CollectionMethod: api.EarningItemCollectionMethod(enum(it.CollectionMethod, "COLLECTION_METHOD_")), RouteLabel: it.RouteLabel,
			Gross: money(it.Gross), Commission: money(it.Commission), Net: money(it.Net), EarnedAt: it.EarnedAt.AsTime(),
		}
	}
	return c.JSON(http.StatusOK, out)
}

func payoutAccount(a *pb.PayoutAccount) api.PayoutAccount {
	return api.PayoutAccount{
		Id: parseID(a.Id), BankCode: a.BankCode, BranchCode: a.BranchCode, AccountHolderName: a.AccountHolderName,
		AccountNumberHint: a.AccountNumberHint, Status: api.PayoutAccountStatus(enum(a.Status, "PAYOUT_ACCOUNT_STATUS_")),
		PayoutsAllowedAfter: a.PayoutsAllowedAfter.AsTime(),
	}
}

func (h *Handler) payoutAccount(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	a, err := h.svc.PayoutAccount(c.Request().Context(), me)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, payoutAccount(a))
}

func (h *Handler) setPayoutAccount(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.PayoutAccountInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	a, err := h.svc.SetPayoutAccount(c.Request().Context(), me, &pb.SetPayoutAccountRequest{
		BankCode: in.BankCode, BranchCode: in.BranchCode, AccountHolderName: in.AccountHolderName, AccountNumber: in.AccountNumber,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, payoutAccount(a))
}

func payout(p *pb.Payout) api.Payout {
	out := api.Payout{
		Id: parseID(p.Id), PayoutRef: p.PayoutRef, Kind: api.PayoutKind(enum(p.Kind, "PAYOUT_KIND_")), Amount: money(p.Amount),
		Status: api.PayoutStatus(enum(p.Status, "PAYOUT_STATUS_")), RequestedAt: p.RequestedAt.AsTime(), FailureReason: p.FailureReason,
	}
	if p.PaidAt != nil {
		at := p.PaidAt.AsTime()
		out.PaidAt = &at
	}
	return out
}

func (h *Handler) payouts(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	limit, cursor := page(c)
	res, err := h.svc.Payouts(c.Request().Context(), me, limit, cursor)
	if err != nil {
		return err
	}
	items := make([]api.Payout, len(res.Items))
	for i, p := range res.Items {
		items[i] = payout(p)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(res.NextCursor)})
}

func (h *Handler) requestPayout(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.PayoutRequestInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	p, err := h.svc.RequestPayout(c.Request().Context(), me, toPB(in.Amount), c.Request().Header.Get("Idempotency-Key"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, payout(p))
}
