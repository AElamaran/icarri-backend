// Package service is the wallet module's logic: it asks the Payments service, as the signed-in
// user, and turns its answers and errors into what the handler returns.
package service

import (
	"context"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/rpc"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1/paymentsv1connect"
)

// Payments is the Payments service client (generated).
type Payments = paymentsv1connect.PaymentsServiceClient

// Service calls the Payments service for the money screens.
type Service struct {
	payments Payments
	names    Names
}

// New returns the service.
func New(p Payments, names Names) *Service { return &Service{payments: p, names: names} }

// call runs one Payments call and turns its error into the API's problem.
func call[Req, Res any](ctx context.Context, f func(context.Context, *connect.Request[Req]) (*connect.Response[Res], error), req *Req) (*Res, error) {
	res, err := f(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, rpc.ToProblem(err)
	}
	return res.Msg, nil
}

// Wallet returns the user's balance and limits (PAY-01).
func (s *Service) Wallet(ctx context.Context, userID uuid.UUID) (*pb.GetWalletResponse, error) {
	return call(ctx, s.payments.GetWallet, &pb.GetWalletRequest{UserId: userID.String()})
}

// Transactions returns a page of the wallet history.
func (s *Service) Transactions(ctx context.Context, userID uuid.UUID, limit int, cursor string) (*pb.ListWalletTransactionsResponse, error) {
	return call(ctx, s.payments.ListWalletTransactions, &pb.ListWalletTransactionsRequest{UserId: userID.String(), Limit: int32(limit), Cursor: cursor})
}

// CreateTopUp starts a top-up; the Idempotency-Key makes retries return the same one (PAY-02).
func (s *Service) CreateTopUp(ctx context.Context, userID uuid.UUID, amount *pb.Money, idempotencyKey string) (*pb.TopUp, error) {
	res, err := call(ctx, s.payments.CreateTopUp, &pb.CreateTopUpRequest{UserId: userID.String(), Amount: amount, IdempotencyKey: idempotencyKey})
	if err != nil {
		return nil, err
	}
	return res.TopUp, nil
}

// TopUp returns one of the user's top-ups.
func (s *Service) TopUp(ctx context.Context, userID, topUpID uuid.UUID) (*pb.TopUp, error) {
	res, err := call(ctx, s.payments.GetTopUp, &pb.GetTopUpRequest{UserId: userID.String(), TopUpId: topUpID.String()})
	if err != nil {
		return nil, err
	}
	return res.TopUp, nil
}

// Earnings returns the driver's week ("" for this week).
func (s *Service) Earnings(ctx context.Context, driverID uuid.UUID, week string) (*pb.GetEarningsResponse, error) {
	return call(ctx, s.payments.GetEarnings, &pb.GetEarningsRequest{DriverUserId: driverID.String(), Week: week})
}

// PayoutAccount returns the driver's payout bank account.
func (s *Service) PayoutAccount(ctx context.Context, driverID uuid.UUID) (*pb.PayoutAccount, error) {
	res, err := call(ctx, s.payments.GetPayoutAccount, &pb.GetPayoutAccountRequest{DriverUserId: driverID.String()})
	if err != nil {
		return nil, err
	}
	return res.Account, nil
}

// SetPayoutAccount sets or changes the driver's payout bank account.
func (s *Service) SetPayoutAccount(ctx context.Context, driverID uuid.UUID, in *pb.SetPayoutAccountRequest) (*pb.PayoutAccount, error) {
	in.DriverUserId = driverID.String()
	res, err := call(ctx, s.payments.SetPayoutAccount, in)
	if err != nil {
		return nil, err
	}
	return res.Account, nil
}

// Payouts returns a page of the driver's payouts.
func (s *Service) Payouts(ctx context.Context, driverID uuid.UUID, limit int, cursor string) (*pb.ListPayoutsResponse, error) {
	return call(ctx, s.payments.ListPayouts, &pb.ListPayoutsRequest{DriverUserId: driverID.String(), Limit: int32(limit), Cursor: cursor})
}

// RequestPayout asks for an early payout (PAY-07, PAY-08).
func (s *Service) RequestPayout(ctx context.Context, driverID uuid.UUID, amount *pb.Money, idempotencyKey string) (*pb.Payout, error) {
	res, err := call(ctx, s.payments.RequestPayout, &pb.RequestPayoutRequest{DriverUserId: driverID.String(), Amount: amount, IdempotencyKey: idempotencyKey})
	if err != nil {
		return nil, err
	}
	return res.Payout, nil
}
