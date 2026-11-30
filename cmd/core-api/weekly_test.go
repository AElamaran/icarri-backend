package main

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// TestWeeklyPayouts: once a week has ended, the payouts.weekly job turns a driver's available
// earnings into one WEEKLY payout request for finance; a driver without a ready bank account or
// below the minimum carries over. Running it again changes nothing.
func TestWeeklyPayouts(t *testing.T) {
	a := newApp(t)
	customer, customerID := a.newCustomer(t, "+94771272001", "Ishan Fernando")
	ready := a.newDriver(t, "+94771272002", "Nimal Perera")
	_, me := a.call(t, http.MethodGet, "/v1/me", ready, nil)
	readyID := uuid.MustParse(me["id"].(string))
	waiting := a.newDriver(t, "+94771272003", "Kamal Silva")
	_, me = a.call(t, http.MethodGet, "/v1/me", waiting, nil)
	waitingID := uuid.MustParse(me["id"].(string))

	a.earn(t, customer, customerID, readyID, 1000000)   // Rs. 10,000 at 15%: Rs. 8,500 net
	a.earn(t, customer, customerID, waitingID, 1000000) // the same, but no bank account
	a.call(t, http.MethodPut, "/v1/driver/payout-account", ready, map[string]string{
		"bank_code": "7010", "branch_code": "001", "account_holder_name": "N Perera", "account_number": "001234567890"})
	a.payments.Repo.VerifyPayoutAccount(readyID)
	finance, _ := a.staff(t, "+94771272091", "Fara One", "FINANCE")
	ctx := context.Background()

	if err := a.payments.Mod.WeeklyPayouts(ctx); err != nil { // the week hasn't ended
		t.Fatal(err)
	}
	if _, queue := a.call(t, http.MethodGet, "/v1/admin/payouts", finance, nil); len(queue["items"].([]any)) != 0 {
		t.Fatalf("paid out mid-week: %v", queue)
	}

	a.payments.Repo.EndWeeks()
	for i := 0; i < 2; i++ {
		if err := a.payments.Mod.WeeklyPayouts(ctx); err != nil {
			t.Fatal(err)
		}
	}
	_, queue := a.call(t, http.MethodGet, "/v1/admin/payouts", finance, nil)
	items := queue["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("one weekly payout: %v", queue)
	}
	p := items[0].(map[string]any)
	if p["kind"] != "WEEKLY" || p["status"] != "REQUESTED" || p["amount"].(map[string]any)["amount_cents"] != float64(850000) {
		t.Fatalf("weekly payout: %v", p)
	}
	if got := a.payments.Repo.SettlementStatuses(readyID); !slices.Equal(got, []string{"PAYOUT_CREATED"}) {
		t.Fatalf("ready driver's week: %v", got)
	}
	if got := a.payments.Repo.SettlementStatuses(waitingID); !slices.Equal(got, []string{"CALCULATED"}) {
		t.Fatalf("carried over: %v", got)
	}
	// The money is spoken for: nothing is left to request early.
	if code, body := a.callWith(t, http.MethodPost, "/v1/driver/payouts", ready, map[string]any{"amount": lkr(100000)}, idem()); code != 409 {
		t.Fatalf("early payout on top: %d %v", code, body)
	}
}
