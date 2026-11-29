package rpc_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/platform/rpc"
	"github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1/paymentsv1connect"
)

// fakeWallet answers GetWallet with what the interceptor gave it, or with the error it is told to.
type fakeWallet struct {
	paymentsv1connect.UnimplementedPaymentsServiceHandler
	err  error
	seen context.Context
}

func (f *fakeWallet) GetWallet(ctx context.Context, _ *connect.Request[paymentsv1.GetWalletRequest]) (*connect.Response[paymentsv1.GetWalletResponse], error) {
	f.seen = ctx
	if f.err != nil {
		return nil, rpc.FromProblem(f.err)
	}
	return connect.NewResponse(&paymentsv1.GetWalletResponse{Balance: &paymentsv1.Money{AmountCents: 345000, Currency: "LKR"}}), nil
}

func serve(t *testing.T, h *fakeWallet, serverToken, clientToken string) paymentsv1connect.PaymentsServiceClient {
	t.Helper()
	path, handler := paymentsv1connect.NewPaymentsServiceHandler(h, connect.WithInterceptors(rpc.ServerInterceptor(serverToken)))
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return paymentsv1connect.NewPaymentsServiceClient(srv.Client(), srv.URL, connect.WithInterceptors(rpc.ClientInterceptor(clientToken)))
}

func TestCallerContextCrossesTheCall(t *testing.T) {
	h := &fakeWallet{}
	client := serve(t, h, "secret", "secret")
	user := uuid.New()
	ctx := reqctx.WithActorKind(reqctx.WithPrincipal(reqctx.WithRequestID(context.Background(), "req-1"), reqctx.Principal{UserID: user}), "DRIVER")
	res, err := client.GetWallet(ctx, connect.NewRequest(&paymentsv1.GetWalletRequest{UserId: user.String()}))
	if err != nil || res.Msg.Balance.AmountCents != 345000 {
		t.Fatalf("%v %v", res, err)
	}
	p, ok := reqctx.PrincipalFrom(h.seen)
	if !ok || p.UserID != user || reqctx.RequestID(h.seen) != "req-1" || reqctx.ActorKind(h.seen) != "DRIVER" {
		t.Fatalf("server context: %v %v %q %q", p, ok, reqctx.RequestID(h.seen), reqctx.ActorKind(h.seen))
	}
}

func TestWrongCredentialIsRefused(t *testing.T) {
	client := serve(t, &fakeWallet{}, "secret", "guess")
	_, err := client.GetWallet(context.Background(), connect.NewRequest(&paymentsv1.GetWalletRequest{}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("want unauthenticated, got %v", err)
	}
	// The Core API reports a credential problem as an internal error, never as the user's fault.
	if p, ok := problem.As(rpc.ToProblem(err)); !ok || p.Status != 500 {
		t.Fatalf("mapped: %v", p)
	}
}

func TestProblemsSurviveTheRoundTrip(t *testing.T) {
	for _, want := range []*problem.Problem{
		problem.Conflict(problem.CodeInsufficientFunds, "Your wallet balance is too low."),
		problem.Conflict(problem.CodePayoutAboveAvailable, "You can withdraw up to Rs. 800."),
		problem.Unprocessable(problem.CodePayoutBelowMinimum, "The minimum payout is Rs. 1,000."),
		problem.Validation(problem.FieldError{Field: "amount", Code: "minimum", Message: "At least Rs. 100."}),
		problem.NotFound(),
	} {
		client := serve(t, &fakeWallet{err: want}, "s", "s")
		_, err := client.GetWallet(context.Background(), connect.NewRequest(&paymentsv1.GetWalletRequest{}))
		got, ok := problem.As(rpc.ToProblem(err))
		if !ok || got.Status != want.Status || got.Code != want.Code || len(got.Errors) != len(want.Errors) {
			t.Fatalf("%s: got %+v", want.Code, got)
		}
		if want.Status == 409 && got.Title != want.Title {
			t.Errorf("%s: title %q", want.Code, got.Title)
		}
	}
}

func TestInternalErrorsHideTheCause(t *testing.T) {
	client := serve(t, &fakeWallet{err: errors.New("pq: relation does not exist")}, "s", "s")
	_, err := client.GetWallet(context.Background(), connect.NewRequest(&paymentsv1.GetWalletRequest{}))
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("code: %v", err)
	}
	var ce *connect.Error
	if errors.As(err, &ce) && ce.Message() != "internal error" {
		t.Fatalf("the cause leaked: %q", ce.Message())
	}
}

func TestUnreachableServiceIs503(t *testing.T) {
	client := paymentsv1connect.NewPaymentsServiceClient(http.DefaultClient, "http://127.0.0.1:1", connect.WithInterceptors(rpc.ClientInterceptor("s")))
	_, err := client.GetWallet(context.Background(), connect.NewRequest(&paymentsv1.GetWalletRequest{}))
	if p, ok := problem.As(rpc.ToProblem(err)); !ok || p.Status != 503 || p.Code != problem.CodeServiceUnavailable {
		t.Fatalf("got %v", rpc.ToProblem(err))
	}
}
