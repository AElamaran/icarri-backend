package main

import (
	"context"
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

// earn gives the driver a net earning: the customer tops up and pays a ride by wallet, as the
// trips module does when a ride is paid.
func (a *app) earn(t *testing.T, customer string, customerID, driverID uuid.UUID, fare int64) {
	t.Helper()
	for left := fare; left > 0; left -= 5000000 {
		_, tu := a.callWith(t, http.MethodPost, "/v1/me/wallet/top-ups", customer, map[string]any{"amount": lkr(min(left, 5000000))}, idem())
		a.payments.Checkout(t, tu["checkout_url"].(string), true)
	}
	client := wallet.NewPaymentsClient(a.payments.Client(), a.payments.URL, paymentstest.Token)
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: customerID})
	if _, err := client.PayBookingFromWallet(ctx, connect.NewRequest(&pb.PayBookingFromWalletRequest{
		IdempotencyKey: uuid.NewString(),
		Ride: &pb.Ride{BookingId: uuid.NewString(), CustomerUserId: customerID.String(), DriverUserId: driverID.String(),
			Fare: &pb.Money{AmountCents: fare, Currency: "LKR"}, ServiceType: pb.ServiceType_SERVICE_TYPE_SEAT_BOOKING,
			VehicleTypeCode: "VAN", RouteLabel: "Colombo → Jaffna", EarnedAt: timestamppb.Now()},
	})); err != nil {
		t.Fatal(err)
	}
}

// TestPayoutApprovals walks finance over HTTP: verifying the bank account, the payout queue, two
// approvers above Rs. 50,000 (ADM-08, PAY-09), sending and paying, and a failed transfer whose
// amount returns to the driver.
func TestPayoutApprovals(t *testing.T) {
	a := newApp(t)
	customer, customerID := a.newCustomer(t, "+94771250601", "Ishan Fernando")
	driver := a.newDriver(t, "+94771250602", "Nimal Perera")
	_, me := a.call(t, http.MethodGet, "/v1/me", driver, nil)
	driverID := uuid.MustParse(me["id"].(string))
	a.earn(t, customer, customerID, driverID, 8000000) // Rs. 80,000 at 15%: Rs. 68,000 net
	financeOne, _ := a.staff(t, "+94771250691", "Fara One", "FINANCE")
	financeTwo, _ := a.staff(t, "+94771250692", "Fara Two", "FINANCE")
	support, _ := a.staff(t, "+94771250693", "Sita Support", "SUPPORT")

	// The bank account is verified by finance; payouts open after the cool-down.
	_, acc := a.call(t, http.MethodPut, "/v1/driver/payout-account", driver, map[string]string{
		"bank_code": "7010", "branch_code": "001", "account_holder_name": "N Perera", "account_number": "001234567890"})
	verify := "/v1/admin/payout-accounts/" + acc["id"].(string) + "/verify"
	if code, _ := a.call(t, http.MethodPost, verify, support, nil); code != 403 {
		t.Fatalf("support verifies: %d", code)
	}
	if code, body := a.call(t, http.MethodPost, verify, financeOne, nil); code != 200 || body["status"] != "VERIFIED" || body["account_number_hint"] != "••••7890" {
		t.Fatalf("verify: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodPost, verify, financeTwo, nil); code != 409 {
		t.Fatalf("verify twice: %d", code)
	}
	a.payments.Repo.VerifyPayoutAccount(driverID) // the 48-hour cool-down has passed

	request := func(cents int64) string {
		t.Helper()
		code, p := a.callWith(t, http.MethodPost, "/v1/driver/payouts", driver, map[string]any{"amount": lkr(cents)}, idem())
		if code != 201 {
			t.Fatalf("request: %d %v", code, p)
		}
		return p["id"].(string)
	}
	big := request(6000000) // Rs. 60,000

	code, queue := a.call(t, http.MethodGet, "/v1/admin/payouts", financeOne, nil)
	if code != 200 || len(queue["items"].([]any)) != 1 {
		t.Fatalf("queue: %d %v", code, queue)
	}
	if p := queue["items"].([]any)[0].(map[string]any); p["id"] != big || p["driver_name"] != "Nimal Perera" || p["needs_second_approver"] != true ||
		p["account"].(map[string]any)["account_number_hint"] != "••••7890" {
		t.Fatalf("queued payout: %v", p)
	}

	// ADM-08: the same approver twice is refused; a second finance user completes it.
	action := func(token, id, step string, body any) (int, map[string]any) {
		return a.call(t, http.MethodPost, "/v1/admin/payouts/"+id+"/"+step, token, body)
	}
	if code, p := action(financeOne, big, "approve", nil); code != 200 || p["status"] != "PENDING_APPROVAL" || p["approved_by_name"] != "Fara One" {
		t.Fatalf("first approval: %d %v", code, p)
	}
	if code, p := action(financeOne, big, "approve", nil); code != 409 || p["code"] != "second_approver_required" {
		t.Fatalf("ADM-08 same approver: %d %v", code, p)
	}
	if code, _ := action(financeOne, big, "mark-sent", nil); code != 409 {
		t.Fatalf("send before approval: %d", code)
	}
	if code, p := action(financeTwo, big, "approve", nil); code != 200 || p["status"] != "APPROVED" || p["second_approver_name"] != "Fara Two" ||
		p["needs_second_approver"] != false {
		t.Fatalf("second approval: %d %v", code, p)
	}

	// Sent: the money leaves the driver's earnings; paid with the bank's reference.
	if code, p := action(financeOne, big, "mark-sent", nil); code != 200 || p["status"] != "SENT" {
		t.Fatalf("sent: %d %v", code, p)
	}
	if _, e := a.call(t, http.MethodGet, "/v1/driver/earnings", driver, nil); cents(e, "available_for_payout") != 800000 {
		t.Fatalf("available after sending Rs. 60,000: %v", e["available_for_payout"])
	}
	if code, _ := action(financeOne, big, "mark-paid", map[string]string{}); code != 422 {
		t.Fatalf("paid without reference: %d", code)
	}
	if code, p := action(financeOne, big, "mark-paid", map[string]string{"bank_reference": "CEFT-20261130-000123"}); code != 200 ||
		p["status"] != "PAID" || p["bank_reference"] != "CEFT-20261130-000123" || p["paid_at"] == nil {
		t.Fatalf("paid: %d %v", code, p)
	}

	// Up to Rs. 50,000 one approval is enough; a failed transfer returns the money.
	small := request(500000) // Rs. 5,000
	if code, p := action(financeOne, small, "approve", nil); code != 200 || p["status"] != "APPROVED" {
		t.Fatalf("small approval: %d %v", code, p)
	}
	action(financeTwo, small, "mark-sent", nil)
	if _, e := a.call(t, http.MethodGet, "/v1/driver/earnings", driver, nil); cents(e, "available_for_payout") != 300000 {
		t.Fatalf("available while sent: %v", e["available_for_payout"])
	}
	if code, _ := action(financeOne, small, "mark-failed", map[string]string{}); code != 422 {
		t.Fatalf("failed without reason: %d", code)
	}
	if code, p := action(financeOne, small, "mark-failed", map[string]string{"reason": "Account closed by the bank"}); code != 200 ||
		p["status"] != "FAILED" || p["failure_reason"] != "Account closed by the bank" {
		t.Fatalf("failed: %d %v", code, p)
	}
	if _, e := a.call(t, http.MethodGet, "/v1/driver/earnings", driver, nil); cents(e, "available_for_payout") != 800000 {
		t.Fatalf("available after the failure: %v", e["available_for_payout"])
	}
	if code, body := a.call(t, http.MethodGet, "/v1/admin/payouts?status=PAID", financeTwo, nil); code != 200 || len(body["items"].([]any)) != 1 {
		t.Fatalf("paid payouts: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/admin/payouts", support, nil); code != 403 {
		t.Fatalf("support on payouts: %d", code)
	}
	if n := len(a.payments.Audit.Find("payout.approve")); n != 3 {
		t.Fatalf("approvals audited: %d", n)
	}
}

// TestRefundToWallet checks ADM-10: a wallet-paid booking of Rs. 850 refunded twice credits the
// wallet once; the second refund is 409 conflict.
func TestRefundToWallet(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 41)
	_, tu := a.callWith(t, http.MethodPost, "/v1/me/wallet/top-ups", r.customer, map[string]any{"amount": lkr(345000)}, idem())
	a.payments.Checkout(t, tu["checkout_url"].(string), true)
	a.trips.MoveDeparture(uuid.MustParse(r.tripID), time.Now().Add(20*time.Minute))
	a.call(t, http.MethodPost, "/v1/driver/trips/"+r.tripID+"/start", r.driver, nil)
	a.call(t, http.MethodPost, "/v1/driver/bookings/"+r.bookingID+"/onboard", r.driver, nil)
	if code, body := a.callWith(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/pay", r.customer, map[string]any{"method": "WALLET"}, idem()); code != 200 {
		t.Fatalf("pay: %d %v", code, body)
	}
	finance, _ := a.staff(t, "+94771250791", "Fara One", "FINANCE")
	support, _ := a.staff(t, "+94771250792", "Sita Support", "SUPPORT")
	refund := map[string]any{"amount": lkr(85000), "reason": "Air conditioning was broken."}
	path := "/v1/admin/bookings/" + r.bookingID + "/refund"

	if code, _ := a.callWith(t, http.MethodPost, path, support, refund, idem()); code != 403 {
		t.Fatalf("support refunds: %d", code)
	}
	if code, body := a.callWith(t, http.MethodPost, path, finance, map[string]any{"amount": lkr(90000), "reason": "Too much"}, idem()); code != 422 {
		t.Fatalf("more than paid: %d %v", code, body)
	}
	key := idem()
	code, b := a.callWith(t, http.MethodPost, path, finance, refund, key)
	if code != 200 || b["payment"].(map[string]any)["status"] != "REFUNDED" || cents(b, "refunded") != 85000 {
		t.Fatalf("refund: %d %v", code, b)
	}
	if _, w := a.call(t, http.MethodGet, "/v1/me/wallet", r.customer, nil); cents(w, "balance") != 345000 {
		t.Fatalf("wallet after the refund: %v", w)
	}

	// The same key replays the first answer; a new refund is refused.
	if code, again := a.callWith(t, http.MethodPost, path, finance, refund, key); code != 200 || cents(again, "refunded") != 85000 {
		t.Fatalf("replay: %d %v", code, again)
	}
	if code, body := a.callWith(t, http.MethodPost, path, finance, refund, idem()); code != 409 || body["code"] != "conflict" {
		t.Fatalf("ADM-10 second refund: %d %v", code, body)
	}
	if _, w := a.call(t, http.MethodGet, "/v1/me/wallet", r.customer, nil); cents(w, "balance") != 345000 {
		t.Fatalf("credited once: %v", w)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/admin/bookings?trip_id="+r.tripID, support, nil); code != 200 ||
		cents(body["items"].([]any)[0].(map[string]any), "refunded") != 85000 {
		t.Fatalf("lookup shows the refund: %d %v", code, body)
	}
	_, txns := a.call(t, http.MethodGet, "/v1/me/wallet/transactions", r.customer, nil)
	if first := txns["items"].([]any)[0].(map[string]any); first["type"] != "REFUND" {
		t.Fatalf("latest wallet transaction: %v", first)
	}
	if e := a.payments.Audit.Find("booking.refund"); len(e) != 1 || e[0].Reason == nil {
		t.Fatalf("refund audit: %+v", e)
	}
}

// TestCommissionRules checks scheduling rates: only in the future, never before a scheduled rate,
// and the current rate ends when the new one starts.
func TestCommissionRules(t *testing.T) {
	a := newApp(t)
	finance, _ := a.staff(t, "+94771250891", "Fara One", "FINANCE")
	code, rules := a.call(t, http.MethodGet, "/v1/admin/commission-rules", finance, nil)
	if code != 200 || len(rules["items"].([]any)) != 3 {
		t.Fatalf("rules: %d %v", code, rules)
	}
	at := func(d time.Duration) string {
		return time.Now().Add(d).UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	schedule := func(bps int, from string) (int, map[string]any) {
		return a.call(t, http.MethodPost, "/v1/admin/commission-rules", finance, map[string]any{"service_type": "SEAT_BOOKING", "rate_bps": bps, "effective_from": from})
	}
	if code, body := schedule(1200, at(-time.Hour)); code != 422 {
		t.Fatalf("a past rate: %d %v", code, body)
	}
	tomorrow := at(24 * time.Hour)
	if code, body := schedule(1200, tomorrow); code != 201 || body["rate_bps"] != float64(1200) || body["effective_until"] != nil {
		t.Fatalf("schedule: %d %v", code, body)
	}
	if code, body := schedule(1300, at(12*time.Hour)); code != 409 {
		t.Fatalf("before a scheduled rate: %d %v", code, body)
	}
	if code, body := schedule(1100, at(48*time.Hour)); code != 201 {
		t.Fatalf("after the scheduled rate: %d %v", code, body)
	}
	_, rules = a.call(t, http.MethodGet, "/v1/admin/commission-rules", finance, nil)
	var seat []map[string]any
	for _, it := range rules["items"].([]any) {
		if r := it.(map[string]any); r["service_type"] == "SEAT_BOOKING" {
			seat = append(seat, r)
		}
	}
	if len(seat) != 3 || seat[0]["effective_until"] != tomorrow || seat[1]["rate_bps"] != float64(1200) || seat[2]["effective_until"] != nil {
		t.Fatalf("seat booking rates: %v", seat)
	}
	if n := len(a.payments.Audit.Find("commission_rule.schedule")); n != 2 {
		t.Fatalf("schedules audited: %d", n)
	}
}
