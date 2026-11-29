package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/icarri/icarri-backend/internal/payments/paymentstest"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/wallet"
)

func idem() map[string]string { return map[string]string{"Idempotency-Key": uuid.NewString()} }

func lkr(cents int64) map[string]any { return map[string]any{"amount_cents": cents, "currency": "LKR"} }

func cents(body map[string]any, path ...string) int64 {
	var v any = body
	for _, p := range path {
		v = v.(map[string]any)[p]
	}
	return int64(v.(map[string]any)["amount_cents"].(float64))
}

// newCustomer signs a new customer in and saves their name; it returns the access token and id.
func (a *app) newCustomer(t *testing.T, phone, name string) (string, uuid.UUID) {
	t.Helper()
	_, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody(phone, "CUSTOMER"))
	access := session["access_token"].(string)
	a.call(t, http.MethodPatch, "/v1/me", access, map[string]string{"full_name": name})
	return access, uuid.MustParse(session["me"].(map[string]any)["id"].(string))
}

// TestWalletTopUpFlow tops a wallet up through the fake provider over HTTP, as the app does: start
// the top-up, open the checkout, pay, and poll (PAY-01 to PAY-04).
func TestWalletTopUpFlow(t *testing.T) {
	a := newApp(t)
	customer, _ := a.newCustomer(t, "+94771230601", "Ishan Fernando")

	code, w := a.call(t, http.MethodGet, "/v1/me/wallet", customer, nil)
	if code != 200 || cents(w, "balance") != 0 || w["status"] != "ACTIVE" || cents(w, "limits", "min_top_up") != 10000 {
		t.Fatalf("wallet: %d %v", code, w)
	}

	// PAY-02: Rs. 50 is too little; Rs. 1,000 starts a pending top-up and changes nothing yet.
	if code, body := a.callWith(t, http.MethodPost, "/v1/me/wallet/top-ups", customer, map[string]any{"amount": lkr(5000)}, idem()); code != 422 {
		t.Fatalf("Rs. 50: %d %v", code, body)
	}
	code, tu := a.callWith(t, http.MethodPost, "/v1/me/wallet/top-ups", customer, map[string]any{"amount": lkr(100000)}, idem())
	if code != 201 || tu["status"] != "PENDING" || tu["checkout_url"] == nil {
		t.Fatalf("top-up: %d %v", code, tu)
	}
	if _, w := a.call(t, http.MethodGet, "/v1/me/wallet", customer, nil); cents(w, "balance") != 0 {
		t.Fatal("the balance must wait for the provider")
	}

	// PAY-03: pay on the checkout page; a repeated notification credits nothing more.
	if status := a.payments.Checkout(t, tu["checkout_url"].(string), true); status != 200 {
		t.Fatalf("webhook: %d", status)
	}
	if status := a.payments.Repeat(t); status != 200 {
		t.Fatalf("repeated webhook: %d", status)
	}
	if code, got := a.call(t, http.MethodGet, "/v1/me/wallet/top-ups/"+tu["id"].(string), customer, nil); code != 200 || got["status"] != "SUCCEEDED" {
		t.Fatalf("top-up after paying: %d %v", code, got)
	}
	if _, w := a.call(t, http.MethodGet, "/v1/me/wallet", customer, nil); cents(w, "balance") != 100000 {
		t.Fatalf("balance: %v", w)
	}
	code, history := a.call(t, http.MethodGet, "/v1/me/wallet/transactions?limit=10", customer, nil)
	items := history["items"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["type"] != "TOP_UP" || history["next_cursor"] != nil {
		t.Fatalf("history: %d %v", code, history)
	}

	// PAY-04: a failed payment leaves the balance alone.
	_, failed := a.callWith(t, http.MethodPost, "/v1/me/wallet/top-ups", customer, map[string]any{"amount": lkr(200000)}, idem())
	a.payments.Checkout(t, failed["checkout_url"].(string), false)
	if _, got := a.call(t, http.MethodGet, "/v1/me/wallet/top-ups/"+failed["id"].(string), customer, nil); got["status"] != "FAILED" {
		t.Fatalf("failed top-up: %v", got)
	}
	if _, w := a.call(t, http.MethodGet, "/v1/me/wallet", customer, nil); cents(w, "balance") != 100000 {
		t.Fatalf("balance after a failure: %v", w)
	}

	// Someone else's top-up is not found.
	other, _ := a.newCustomer(t, "+94771230602", "Amali Jayasuriya")
	if code, _ := a.call(t, http.MethodGet, "/v1/me/wallet/top-ups/"+tu["id"].(string), other, nil); code != 404 {
		t.Fatalf("someone else's top-up: %d", code)
	}
}

// TestDriverEarningsAndPayouts pays a ride from a wallet (as trips will), then walks the driver's
// earnings, bank account and early payout over HTTP (PAY-05, PAY-07, PAY-08, PAY-10).
func TestDriverEarningsAndPayouts(t *testing.T) {
	a := newApp(t)
	customer, customerID := a.newCustomer(t, "+94771230611", "Ishan Fernando")
	driver := a.newDriver(t, "+94771230612", "Nimal Perera")
	_, me := a.call(t, http.MethodGet, "/v1/me", driver, nil)
	driverID := uuid.MustParse(me["id"].(string))

	// PAY-10: earnings are a driver endpoint.
	if code, body := a.call(t, http.MethodGet, "/v1/driver/earnings", customer, nil); code != 403 || body["code"] != "forbidden" {
		t.Fatalf("customer on earnings: %d %v", code, body)
	}

	_, tu := a.callWith(t, http.MethodPost, "/v1/me/wallet/top-ups", customer, map[string]any{"amount": lkr(345000)}, idem())
	a.payments.Checkout(t, tu["checkout_url"].(string), true)

	// The trips module will make this call when a customer pays for a ride by wallet.
	client := wallet.NewPaymentsClient(a.payments.Client(), a.payments.URL, paymentstest.Token)
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: customerID})
	_, err := client.PayBookingFromWallet(ctx, connect.NewRequest(&pb.PayBookingFromWalletRequest{
		IdempotencyKey: uuid.NewString(),
		Ride: &pb.Ride{BookingId: uuid.NewString(), CustomerUserId: customerID.String(), DriverUserId: driverID.String(),
			Fare: &pb.Money{AmountCents: 85000, Currency: "LKR"}, ServiceType: pb.ServiceType_SERVICE_TYPE_SEAT_BOOKING,
			VehicleTypeCode: "VAN", RouteLabel: "Colombo → Kandy", EarnedAt: timestamppb.Now()},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, w := a.call(t, http.MethodGet, "/v1/me/wallet", customer, nil); cents(w, "balance") != 260000 {
		t.Fatalf("customer wallet: %v", w)
	}

	// PAY-05: gross Rs. 850, commission Rs. 127.50 at 15%, net Rs. 722.50.
	code, e := a.call(t, http.MethodGet, "/v1/driver/earnings", driver, nil)
	if code != 200 || cents(e, "gross") != 85000 || cents(e, "commission", "amount") != 12750 || cents(e, "net") != 72250 ||
		e["commission"].(map[string]any)["rate_bps"] != float64(1500) || cents(e, "available_for_payout") != 72250 || len(e["items"].([]any)) != 1 {
		t.Fatalf("earnings: %d %v", code, e)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/driver/earnings?week=2026-W99", driver, nil); code != 422 {
		t.Fatalf("bad week: %d %v", code, body)
	}

	// Bank account: the number comes back only as a hint.
	if code, _ := a.call(t, http.MethodGet, "/v1/driver/payout-account", driver, nil); code != 404 {
		t.Fatalf("no account yet: %d", code)
	}
	code, acc := a.call(t, http.MethodPut, "/v1/driver/payout-account", driver, map[string]string{
		"bank_code": "7010", "branch_code": "001", "account_holder_name": "N Perera", "account_number": "001234567890"})
	if code != 200 || acc["account_number_hint"] != "••••7890" || acc["status"] != "PENDING_VERIFICATION" {
		t.Fatalf("account: %d %v", code, acc)
	}

	// PAY-08, then PAY-07 once finance has verified the account.
	payout := func(c int64) (int, map[string]any) {
		return a.callWith(t, http.MethodPost, "/v1/driver/payouts", driver, map[string]any{"amount": lkr(c)}, idem())
	}
	if code, body := payout(100000); code != 409 || body["code"] != "payout_account_unverified" {
		t.Fatalf("unverified: %d %v", code, body)
	}
	a.payments.Repo.VerifyPayoutAccount(driverID)
	if code, body := payout(50000); code != 422 || body["code"] != "payout_below_minimum" {
		t.Fatalf("below minimum: %d %v", code, body)
	}
	if code, body := payout(100000); code != 409 || body["code"] != "payout_above_available" || body["title"] != "You can withdraw up to Rs. 722.50 now." {
		t.Fatalf("above available: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/driver/payouts", driver, nil); code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("payouts: %d %v", code, body)
	}
}

// When Payments can't be reached, money endpoints answer 503 and the rest of the API works.
func TestMoneyEndpointsWhenPaymentsIsDown(t *testing.T) {
	a := newApp(t)
	down := *a
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	down.e = newServer(deps{log: log, tokens: a.tokens, contract: a.contract},
		wallet.New(wallet.NewPaymentsClient(&http.Client{Timeout: time.Second}, "http://127.0.0.1:1", "x"), nil))
	token, _, _ := a.tokens.Issue(reqctx.Principal{UserID: uuid.New(), SessionID: uuid.New(), Audience: reqctx.AudienceApp, Roles: []string{reqctx.RoleCustomer}})
	if code, body := down.call(t, http.MethodGet, "/v1/me/wallet", token, nil); code != 503 || body["code"] != "service_unavailable" {
		t.Fatalf("payments down: %d %v", code, body)
	}
}
