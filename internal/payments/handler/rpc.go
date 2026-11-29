// Package handler is the Payments service's network layer: the msr.payments.v1 connect service
// the Core API calls, and the card provider's checkout and webhook. It maps between proto
// messages and the service; no rules, no SQL.
package handler

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/icarri/icarri-backend/internal/payments/service"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/rpc"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1/paymentsv1connect"
)

// RPC serves msr.payments.v1.PaymentsService.
type RPC struct {
	svc *service.Service
	log *slog.Logger
}

var _ paymentsv1connect.PaymentsServiceHandler = (*RPC)(nil)

// NewRPC returns the connect service.
func NewRPC(svc *service.Service, log *slog.Logger) *RPC { return &RPC{svc: svc, log: log} }

// fail turns a service error into a connect error, logging anything that isn't a problem.
func (h *RPC) fail(ctx context.Context, method string, err error) error {
	if _, ok := problem.As(err); !ok {
		h.log.ErrorContext(ctx, "payments: "+method+" failed", "error", err)
	}
	return rpc.FromProblem(err)
}

// requireKey refuses a state-changing call without an idempotency key.
func requireKey(key string) error {
	if strings.TrimSpace(key) == "" {
		return problem.Validation(problem.FieldError{Field: "idempotency_key", Code: "required", Message: "Required."})
	}
	return nil
}

func id(field, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, problem.Validation(problem.FieldError{Field: field, Code: "format", Message: "Must be a UUID."})
	}
	return u, nil
}

func money(m service.Money) *pb.Money { return &pb.Money{AmountCents: m.Cents, Currency: m.Currency} }

func fromMoney(m *pb.Money) service.Money {
	if m == nil {
		return service.Money{}
	}
	return service.Money{Cents: m.AmountCents, Currency: m.Currency}
}

func ts(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

// name is the database spelling of a proto enum value: SERVICE_TYPE_PARCEL → PARCEL.
func name(v interface{ String() string }, prefix string) string {
	return strings.TrimPrefix(v.String(), prefix)
}

func (h *RPC) GetWallet(ctx context.Context, req *connect.Request[pb.GetWalletRequest]) (*connect.Response[pb.GetWalletResponse], error) {
	user, err := id("user_id", req.Msg.UserId)
	if err != nil {
		return nil, h.fail(ctx, "GetWallet", err)
	}
	w, err := h.svc.Wallet(ctx, user)
	if err != nil {
		return nil, h.fail(ctx, "GetWallet", err)
	}
	return connect.NewResponse(&pb.GetWalletResponse{
		Balance: money(w.Balance), Status: pb.WalletStatus(pb.WalletStatus_value["WALLET_STATUS_"+w.Status]),
		MinTopUp: money(w.MinTopUp), MaxTopUp: money(w.MaxTopUp), MaxBalance: money(w.MaxBalance),
	}), nil
}

func (h *RPC) ListWalletTransactions(ctx context.Context, req *connect.Request[pb.ListWalletTransactionsRequest]) (*connect.Response[pb.ListWalletTransactionsResponse], error) {
	user, err := id("user_id", req.Msg.UserId)
	if err != nil {
		return nil, h.fail(ctx, "ListWalletTransactions", err)
	}
	items, next, err := h.svc.Transactions(ctx, user, int(req.Msg.Limit), req.Msg.Cursor)
	if err != nil {
		return nil, h.fail(ctx, "ListWalletTransactions", err)
	}
	out := &pb.ListWalletTransactionsResponse{NextCursor: next, Items: make([]*pb.WalletTransaction, len(items))}
	for i, t := range items {
		tx := &pb.WalletTransaction{
			Id: t.ID.String(), Type: pb.TransactionType(pb.TransactionType_value["TRANSACTION_TYPE_"+t.Type]),
			Direction: pb.Direction(pb.Direction_value["DIRECTION_"+t.Direction]), Amount: money(t.Amount),
			BalanceAfter: money(t.BalanceAfter), OccurredAt: timestamppb.New(t.At),
		}
		if t.ReferenceType != "" {
			tx.Reference = &pb.Reference{Type: pb.ReferenceType(pb.ReferenceType_value["REFERENCE_TYPE_"+t.ReferenceType]), Id: t.ReferenceID.String()}
		}
		out.Items[i] = tx
	}
	return connect.NewResponse(out), nil
}

func topUp(t service.TopUp) *pb.TopUp {
	return &pb.TopUp{
		Id: t.ID.String(), Status: pb.TopUpStatus(pb.TopUpStatus_value["TOP_UP_STATUS_"+t.Status]), Amount: money(t.Amount),
		CheckoutUrl: t.CheckoutURL, ExpiresAt: ts(t.ExpiresAt), FailureReason: t.FailureReason, CreatedAt: timestamppb.New(t.CreatedAt),
	}
}

func (h *RPC) CreateTopUp(ctx context.Context, req *connect.Request[pb.CreateTopUpRequest]) (*connect.Response[pb.CreateTopUpResponse], error) {
	user, err := id("user_id", req.Msg.UserId)
	if err == nil {
		err = requireKey(req.Msg.IdempotencyKey)
	}
	if err != nil {
		return nil, h.fail(ctx, "CreateTopUp", err)
	}
	t, err := h.svc.CreateTopUp(ctx, user, fromMoney(req.Msg.Amount), req.Msg.IdempotencyKey)
	if err != nil {
		return nil, h.fail(ctx, "CreateTopUp", err)
	}
	return connect.NewResponse(&pb.CreateTopUpResponse{TopUp: topUp(t)}), nil
}

func (h *RPC) GetTopUp(ctx context.Context, req *connect.Request[pb.GetTopUpRequest]) (*connect.Response[pb.GetTopUpResponse], error) {
	user, err := id("user_id", req.Msg.UserId)
	if err != nil {
		return nil, h.fail(ctx, "GetTopUp", err)
	}
	topUpID, err := uuid.Parse(req.Msg.TopUpId)
	if err != nil {
		return nil, h.fail(ctx, "GetTopUp", problem.NotFound())
	}
	t, err := h.svc.TopUp(ctx, user, topUpID)
	if err != nil {
		return nil, h.fail(ctx, "GetTopUp", err)
	}
	return connect.NewResponse(&pb.GetTopUpResponse{TopUp: topUp(t)}), nil
}

func ride(r *pb.Ride) (service.Ride, error) {
	if r == nil {
		return service.Ride{}, problem.Validation(problem.FieldError{Field: "ride", Code: "required", Message: "Required."})
	}
	booking, err := id("ride.booking_id", r.BookingId)
	if err != nil {
		return service.Ride{}, err
	}
	customer, err := id("ride.customer_user_id", r.CustomerUserId)
	if err != nil {
		return service.Ride{}, err
	}
	driver, err := id("ride.driver_user_id", r.DriverUserId)
	if err != nil {
		return service.Ride{}, err
	}
	out := service.Ride{
		BookingID: booking, CustomerID: customer, DriverID: driver, Fare: fromMoney(r.Fare),
		ServiceType: name(r.ServiceType, "SERVICE_TYPE_"), VehicleType: r.VehicleTypeCode, RouteLabel: r.RouteLabel,
	}
	if r.EarnedAt != nil {
		out.EarnedAt = r.EarnedAt.AsTime()
	}
	return out, nil
}

func earning(e service.Earning) *pb.EarningItem {
	lkr := func(c int64) *pb.Money { return &pb.Money{AmountCents: c, Currency: "LKR"} }
	return &pb.EarningItem{
		Id: e.ID.String(), BookingId: e.BookingID.String(), ServiceType: pb.ServiceType(pb.ServiceType_value["SERVICE_TYPE_"+e.ServiceType]),
		CollectionMethod: pb.CollectionMethod(pb.CollectionMethod_value["COLLECTION_METHOD_"+e.Collection]), RouteLabel: e.RouteLabel,
		Gross: lkr(e.Gross), Commission: lkr(e.Commission), Net: lkr(e.Net), CommissionRateBps: int32(e.Bps), EarnedAt: timestamppb.New(e.EarnedAt),
	}
}

func (h *RPC) PayBookingFromWallet(ctx context.Context, req *connect.Request[pb.PayBookingFromWalletRequest]) (*connect.Response[pb.PayBookingFromWalletResponse], error) {
	r, err := ride(req.Msg.Ride)
	if err == nil {
		err = requireKey(req.Msg.IdempotencyKey)
	}
	if err != nil {
		return nil, h.fail(ctx, "PayBookingFromWallet", err)
	}
	p, err := h.svc.PayFromWallet(ctx, r, req.Msg.IdempotencyKey)
	if err != nil {
		return nil, h.fail(ctx, "PayBookingFromWallet", err)
	}
	out := &pb.PayBookingFromWalletResponse{PaymentId: p.PaymentID.String(), Earning: earning(p.Earning)}
	if p.WalletBalance != nil {
		out.WalletBalance = money(*p.WalletBalance)
	}
	return connect.NewResponse(out), nil
}

func (h *RPC) RecordCashPayment(ctx context.Context, req *connect.Request[pb.RecordCashPaymentRequest]) (*connect.Response[pb.RecordCashPaymentResponse], error) {
	r, err := ride(req.Msg.Ride)
	if err == nil {
		err = requireKey(req.Msg.IdempotencyKey)
	}
	if err != nil {
		return nil, h.fail(ctx, "RecordCashPayment", err)
	}
	p, err := h.svc.RecordCash(ctx, r, name(req.Msg.Method, "CASH_METHOD_"), req.Msg.IdempotencyKey)
	if err != nil {
		return nil, h.fail(ctx, "RecordCashPayment", err)
	}
	return connect.NewResponse(&pb.RecordCashPaymentResponse{PaymentId: p.PaymentID.String(), Earning: earning(p.Earning)}), nil
}

func (h *RPC) GetEarnings(ctx context.Context, req *connect.Request[pb.GetEarningsRequest]) (*connect.Response[pb.GetEarningsResponse], error) {
	driver, err := id("driver_user_id", req.Msg.DriverUserId)
	if err != nil {
		return nil, h.fail(ctx, "GetEarnings", err)
	}
	e, err := h.svc.Earnings(ctx, driver, req.Msg.Week)
	if err != nil {
		return nil, h.fail(ctx, "GetEarnings", err)
	}
	out := &pb.GetEarningsResponse{
		Week: e.Week, StartDate: e.Start.Format(time.DateOnly), EndDate: e.End.Format(time.DateOnly),
		Gross: money(e.Gross), CommissionRateBps: int32(e.RateBps), Commission: money(e.Commission), Net: money(e.Net),
		RideCount: int32(e.RideCount), ParcelCount: int32(e.ParcelCount), CashCommissionOwed: money(e.CashCommissionOwed),
		AvailableForPayout: money(e.Available), NextPayoutDate: e.NextPayout.Format(time.DateOnly),
		Items: make([]*pb.EarningItem, len(e.Items)),
	}
	for i, it := range e.Items {
		out.Items[i] = earning(it)
	}
	return connect.NewResponse(out), nil
}

func payoutAccount(a service.PayoutAccount) *pb.PayoutAccount {
	return &pb.PayoutAccount{
		Id: a.ID.String(), BankCode: a.BankCode, BranchCode: a.BranchCode, AccountHolderName: a.Holder, AccountNumberHint: a.NumberHint,
		Status: pb.PayoutAccountStatus(pb.PayoutAccountStatus_value["PAYOUT_ACCOUNT_STATUS_"+a.Status]), PayoutsAllowedAfter: timestamppb.New(a.AllowedAfter),
	}
}

func (h *RPC) GetPayoutAccount(ctx context.Context, req *connect.Request[pb.GetPayoutAccountRequest]) (*connect.Response[pb.GetPayoutAccountResponse], error) {
	driver, err := id("driver_user_id", req.Msg.DriverUserId)
	if err != nil {
		return nil, h.fail(ctx, "GetPayoutAccount", err)
	}
	a, err := h.svc.PayoutAccount(ctx, driver)
	if err != nil {
		return nil, h.fail(ctx, "GetPayoutAccount", err)
	}
	return connect.NewResponse(&pb.GetPayoutAccountResponse{Account: payoutAccount(a)}), nil
}

func (h *RPC) SetPayoutAccount(ctx context.Context, req *connect.Request[pb.SetPayoutAccountRequest]) (*connect.Response[pb.SetPayoutAccountResponse], error) {
	driver, err := id("driver_user_id", req.Msg.DriverUserId)
	if err != nil {
		return nil, h.fail(ctx, "SetPayoutAccount", err)
	}
	a, err := h.svc.SetPayoutAccount(ctx, driver, service.BankAccount{
		BankCode: req.Msg.BankCode, BranchCode: req.Msg.BranchCode, Holder: req.Msg.AccountHolderName, Number: req.Msg.AccountNumber,
	})
	if err != nil {
		return nil, h.fail(ctx, "SetPayoutAccount", err)
	}
	return connect.NewResponse(&pb.SetPayoutAccountResponse{Account: payoutAccount(a)}), nil
}

func payout(p service.Payout) *pb.Payout {
	return &pb.Payout{
		Id: p.ID.String(), PayoutRef: p.Ref, Kind: pb.PayoutKind(pb.PayoutKind_value["PAYOUT_KIND_"+p.Kind]),
		Amount: &pb.Money{AmountCents: p.Amount, Currency: "LKR"}, Status: pb.PayoutStatus(pb.PayoutStatus_value["PAYOUT_STATUS_"+p.Status]),
		RequestedAt: timestamppb.New(p.RequestedAt), PaidAt: ts(p.PaidAt), FailureReason: p.FailureReason,
	}
}

func (h *RPC) ListPayouts(ctx context.Context, req *connect.Request[pb.ListPayoutsRequest]) (*connect.Response[pb.ListPayoutsResponse], error) {
	driver, err := id("driver_user_id", req.Msg.DriverUserId)
	if err != nil {
		return nil, h.fail(ctx, "ListPayouts", err)
	}
	items, next, err := h.svc.Payouts(ctx, driver, int(req.Msg.Limit), req.Msg.Cursor)
	if err != nil {
		return nil, h.fail(ctx, "ListPayouts", err)
	}
	out := &pb.ListPayoutsResponse{NextCursor: next, Items: make([]*pb.Payout, len(items))}
	for i, p := range items {
		out.Items[i] = payout(p)
	}
	return connect.NewResponse(out), nil
}

func (h *RPC) RequestPayout(ctx context.Context, req *connect.Request[pb.RequestPayoutRequest]) (*connect.Response[pb.RequestPayoutResponse], error) {
	driver, err := id("driver_user_id", req.Msg.DriverUserId)
	if err == nil {
		err = requireKey(req.Msg.IdempotencyKey)
	}
	if err != nil {
		return nil, h.fail(ctx, "RequestPayout", err)
	}
	p, err := h.svc.RequestPayout(ctx, driver, fromMoney(req.Msg.Amount), req.Msg.IdempotencyKey)
	if err != nil {
		return nil, h.fail(ctx, "RequestPayout", err)
	}
	return connect.NewResponse(&pb.RequestPayoutResponse{Payout: payout(p)}), nil
}
