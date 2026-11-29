package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/activity"
	"github.com/icarri/icarri-backend/internal/activity/service/servicetest"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/wallet"
)

// ride is a booking and the people on it, run over HTTP.
type ride struct {
	driver, customer  string
	tripID, bookingID string
}

// bookedRide posts a van trip and books seat 1 for a new customer; it returns before boarding.
func (a *app) bookedRide(t *testing.T, n int) ride {
	t.Helper()
	driver, _, vanID := a.approvedDriver(t, fmt.Sprintf("+9477126%04d", n), "Nimal Perera", fmt.Sprintf("WP CAB-%04d", n))
	code, trip := a.callWith(t, http.MethodPost, "/v1/driver/trips", driver, map[string]any{
		"vehicle_id": vanID, "origin": map[string]any{"label": "Colombo", "place_id": 1, "lat": 6.9271, "lng": 79.8612},
		"destination":  map[string]any{"label": "Kandy", "place_id": 41, "lat": 7.2906, "lng": 80.6337},
		"departure_at": time.Now().Add(5 * time.Hour).UTC().Format(time.RFC3339), "seats_total": 15, "price_per_seat": lkr(85000),
	}, idem())
	if code != 201 {
		t.Fatalf("post: %d %v", code, trip)
	}
	customer, _ := a.newCustomer(t, fmt.Sprintf("+9477127%04d", n), "Ishan Fernando")
	code, b := a.callWith(t, http.MethodPost, "/v1/customer/bookings", customer, map[string]any{"trip_id": trip["id"], "seat_nos": []int{1}}, idem())
	if code != 201 {
		t.Fatalf("book: %d %v", code, b)
	}
	return ride{driver: driver, customer: customer, tripID: trip["id"].(string), bookingID: b["id"].(string)}
}

// complete runs the ride to the end with a cash payment.
func (a *app) complete(t *testing.T, r ride) {
	t.Helper()
	a.trips.MoveDeparture(uuid.MustParse(r.tripID), time.Now().Add(20*time.Minute))
	for _, step := range []struct{ token, path string }{
		{r.driver, "/v1/driver/trips/" + r.tripID + "/start"},
		{r.driver, "/v1/driver/bookings/" + r.bookingID + "/onboard"},
	} {
		if code, body := a.call(t, http.MethodPost, step.path, step.token, nil); code != 200 {
			t.Fatalf("%s: %d %v", step.path, code, body)
		}
	}
	if code, body := a.callWith(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/pay", r.customer, map[string]any{"method": "CASH"}, idem()); code != 200 {
		t.Fatalf("pay: %d %v", code, body)
	}
	for _, step := range []string{"depart", "complete"} {
		if code, body := a.call(t, http.MethodPost, "/v1/driver/trips/"+r.tripID+"/"+step, r.driver, nil); code != 200 {
			t.Fatalf("%s: %d %v", step, code, body)
		}
	}
}

func actions(body map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, a := range body["allowed_actions"].([]any) {
		out[a.(string)] = true
	}
	return out
}

// TestRatingsAndSOS: SOS while the ride is active, then both sides rate each other once
// (BOOK-18 and the driver's side).
func TestRatingsAndSOS(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 1)

	_, b := a.call(t, http.MethodGet, "/v1/customer/bookings/"+r.bookingID, r.customer, nil)
	if !actions(b)["SOS"] || actions(b)["RATE"] {
		t.Fatalf("a confirmed booking offers SOS, not RATE: %v", b["allowed_actions"])
	}
	code, sos := a.call(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/sos", r.customer, map[string]any{"location": map[string]float64{"lat": 6.93, "lng": 79.86}})
	if code != 201 || sos["status"] != "OPEN" || sos["emergency_number"] != "119" {
		t.Fatalf("customer SOS: %d %v", code, sos)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/bookings/"+r.bookingID+"/sos", r.driver, nil); code != 201 {
		t.Fatalf("driver SOS: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/rating", r.customer, map[string]any{"stars": 5}); code != 409 || body["code"] != "invalid_state" {
		t.Fatalf("rating before the ride ends: %d %v", code, body)
	}

	a.complete(t, r)
	_, b = a.call(t, http.MethodGet, "/v1/customer/bookings/"+r.bookingID, r.customer, nil)
	if !actions(b)["RATE"] || actions(b)["SOS"] {
		t.Fatalf("a completed booking offers RATE, not SOS: %v", b["allowed_actions"])
	}
	if code, body := a.call(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/sos", r.customer, nil); code != 409 {
		t.Fatalf("SOS after the ride: %d %v", code, body)
	}

	// BOOK-18: 5 stars once; the rating shows on the booking and on the driver's card.
	code, rating := a.call(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/rating", r.customer, map[string]any{"stars": 5, "comment": "On time and very friendly."})
	if code != 201 || rating["stars"] != float64(5) {
		t.Fatalf("rate: %d %v", code, rating)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/rating", r.customer, map[string]any{"stars": 4}); code != 409 || body["code"] != "conflict" {
		t.Fatalf("second rating: %d %v", code, body)
	}
	_, b = a.call(t, http.MethodGet, "/v1/customer/bookings/"+r.bookingID, r.customer, nil)
	if b["my_rating"] == nil || actions(b)["RATE"] {
		t.Fatalf("rated booking: %v", b)
	}
	if _, trip := a.call(t, http.MethodGet, "/v1/customer/trips/"+r.tripID, r.customer, nil); trip["driver"].(map[string]any)["rating_count"] != float64(1) ||
		trip["driver"].(map[string]any)["rating_avg"] != float64(5) {
		t.Fatalf("driver card: %v", trip["driver"])
	}

	// The driver rates the passenger.
	_, dt := a.call(t, http.MethodGet, "/v1/driver/trips/"+r.tripID, r.driver, nil)
	if !actions(dt["passengers"].([]any)[0].(map[string]any))["RATE"] {
		t.Fatalf("the driver can rate the passenger: %v", dt["passengers"])
	}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/bookings/"+r.bookingID+"/rating", r.driver, map[string]any{"stars": 4}); code != 201 {
		t.Fatalf("driver rates: %d %v", code, body)
	}
	stranger, _ := a.newCustomer(t, "+94771239999", "Ravi Kumar")
	if code, _ := a.call(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/rating", stranger, map[string]any{"stars": 1}); code != 404 {
		t.Fatalf("someone else's booking: %d", code)
	}
}

// TestHome covers both Home screens (HOME-01 to HOME-06).
func TestHome(t *testing.T) {
	a := newApp(t)

	// HOME-02: a new customer.
	newbie, _ := a.newCustomer(t, "+94771240001", "Amali Jayasuriya")
	code, home := a.call(t, http.MethodGet, "/v1/customer/home", newbie, nil)
	if code != 200 || home["greeting_name"] != "Amali" || home["active_booking"] != nil || home["active_ride_request"] != nil ||
		len(home["recent_activity"].([]any)) != 0 || cents(home, "wallet") != 0 || len(home["degraded"].([]any)) != 0 {
		t.Fatalf("HOME-02: %d %v", code, home)
	}

	// HOME-01: a customer with a confirmed booking.
	r := a.bookedRide(t, 2)
	if _, home := a.call(t, http.MethodGet, "/v1/customer/home", r.customer, nil); home["active_booking"].(map[string]any)["id"] != r.bookingID {
		t.Fatalf("HOME-01: %v", home)
	}

	// HOME-03: a customer can't open driver Home; HOME-04: an onboarding driver can.
	if code, _ := a.call(t, http.MethodGet, "/v1/driver/home", newbie, nil); code != 403 {
		t.Fatalf("HOME-03: %d", code)
	}
	onboarding := a.newDriver(t, "+94771240002", "Kasun Perera")
	if code, home := a.call(t, http.MethodGet, "/v1/driver/home", onboarding, nil); code != 200 || home["driver_status"] != "ONBOARDING" || home["online"] != false {
		t.Fatalf("HOME-04: %d %v", code, home)
	}

	// HOME-05: an online driver with an offer waiting; their next trip shows.
	code, home = a.call(t, http.MethodGet, "/v1/driver/home", r.driver, nil)
	if code != 200 || home["driver_status"] != "APPROVED" || home["next_trip"].(map[string]any)["id"] != r.tripID || home["this_week"] == nil {
		t.Fatalf("driver home: %d %v", code, home)
	}
	driver := a.onlineCarDriver(t, "+94771240003", "Sunil Silva", "WP CAR-4001", 6.9361, 79.8612)
	a.callWith(t, http.MethodPost, "/v1/customer/ride-requests", newbie, map[string]any{
		"vehicle_type": "CAR", "pickup": map[string]any{"label": "Colombo 03", "lat": 6.9271, "lng": 79.8612},
		"dropoff": map[string]any{"label": "Negombo", "lat": 7.2083, "lng": 79.8358}}, idem())
	if _, home := a.call(t, http.MethodGet, "/v1/driver/home", driver, nil); home["online"] != true || home["pending_offer_count"] != float64(1) {
		t.Fatalf("HOME-05: %v", home)
	}
	if _, home := a.call(t, http.MethodGet, "/v1/customer/home", newbie, nil); home["active_ride_request"] == nil {
		t.Fatalf("the searching request shows on Home: %v", home)
	}

	// HOME-06: 30 items page as 20 and 10.
	_, me := a.call(t, http.MethodGet, "/v1/me", newbie, nil)
	user := uuid.MustParse(me["id"].(string))
	for i := range 30 {
		a.activity.Add(user, servicetest.Item{Type: "BOOKING_CONFIRMED", TitleKey: "activity.booking_confirmed",
			TitleParams: map[string]string{"from": "Colombo", "to": "Kandy"}, SubjectType: "BOOKING", SubjectID: uuid.New(),
			OccurredAt: time.Now().Add(-time.Duration(i) * time.Minute)})
	}
	code, page := a.call(t, http.MethodGet, "/v1/me/activity?limit=20", newbie, nil)
	if code != 200 || len(page["items"].([]any)) != 20 || page["next_cursor"] == nil {
		t.Fatalf("first page: %d %v", code, len(page["items"].([]any)))
	}
	_, rest := a.call(t, http.MethodGet, "/v1/me/activity?limit=20&cursor="+page["next_cursor"].(string), newbie, nil)
	if len(rest["items"].([]any)) != 10 || rest["next_cursor"] != nil {
		t.Fatalf("second page: %v", rest)
	}
	if _, home := a.call(t, http.MethodGet, "/v1/customer/home", newbie, nil); len(home["recent_activity"].([]any)) != 5 {
		t.Fatalf("Home shows the latest 5: %v", home["recent_activity"])
	}
}

// HOME-07: with Payments down, Home still answers, without the wallet.
func TestHomeWhenPaymentsIsDown(t *testing.T) {
	a := newApp(t)
	down := *a
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	payments := wallet.NewPaymentsClient(&http.Client{Timeout: time.Second}, "http://127.0.0.1:1", "x")
	down.e = newServer(deps{log: log, tokens: a.tokens, contract: a.contract},
		activity.NewWithRepository(servicetest.NewRepository(), activity.Deps{Profiles: fakeMe{}, Trips: noTrips{}, Dispatch: noDispatch{}, Payments: payments, Log: log}))
	token, _, _ := a.tokens.Issue(reqctx.Principal{UserID: uuid.New(), SessionID: uuid.New(), Audience: reqctx.AudienceApp, Roles: []string{reqctx.RoleCustomer, reqctx.RoleDriver}})
	code, home := down.call(t, http.MethodGet, "/v1/customer/home", token, nil)
	if code != 200 || home["wallet"] != nil || home["degraded"].([]any)[0] != "wallet" {
		t.Fatalf("customer home: %d %v", code, home)
	}
	code, home = down.call(t, http.MethodGet, "/v1/driver/home", token, nil)
	if code != 200 || home["wallet"] != nil || home["today"] != nil || len(home["degraded"].([]any)) != 2 {
		t.Fatalf("driver home: %d %v", code, home)
	}
}
