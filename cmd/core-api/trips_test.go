package main

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// approvedDriver signs a driver up with an approved van, as onboarding and staff review would
// leave them; it returns the token, the driver id and the van id.
func (a *app) approvedDriver(t *testing.T, phone, name, plate string) (string, uuid.UUID, string) {
	t.Helper()
	token := a.newDriver(t, phone, name)
	_, me := a.call(t, http.MethodGet, "/v1/me", token, nil)
	id := uuid.MustParse(me["id"].(string))
	code, van := a.call(t, http.MethodPost, "/v1/driver/vehicles", token, map[string]any{
		"vehicle_type": "VAN", "make": "Toyota", "model": "HiAce", "plate_no": plate, "passenger_capacity": 15})
	if code != 201 {
		t.Fatalf("van: %d %v", code, van)
	}
	a.fleet.Approve(uuid.MustParse(van["id"].(string)))
	a.profiles.ApproveDriver(id)
	return token, id, van["id"].(string)
}

// TestFindBookRideAndPay walks a whole ride over HTTP, as the two apps do: the driver posts a trip,
// a customer finds it and books seat 6, the driver runs the trip, and the customer pays by wallet
// (BOOK-01, BOOK-04, BOOK-13, BOOK-17, TRIP-04, TRIP-09 to TRIP-11, TRIP-15).
func TestFindBookRideAndPay(t *testing.T) {
	a := newApp(t)

	// TRIP-15: posting needs an approved driver.
	onboarding := a.newDriver(t, "+94771230701", "Kasun Perera")
	if code, body := a.callWith(t, http.MethodPost, "/v1/driver/trips", onboarding, map[string]any{
		"vehicle_id": uuid.NewString(), "origin": map[string]any{"label": "Colombo", "lat": 6.9271, "lng": 79.8612},
		"destination":  map[string]any{"label": "Kandy", "lat": 7.2906, "lng": 80.6337},
		"departure_at": time.Now().Add(26 * time.Hour).UTC().Format(time.RFC3339), "seats_total": 4, "price_per_seat": lkr(85000),
	}, idem()); code != 403 || body["code"] != "driver_not_approved" {
		t.Fatalf("onboarding driver: %d %v", code, body)
	}

	driver, _, vanID := a.approvedDriver(t, "+94771230702", "Nimal Perera", "WP CAB-1234")
	departure := time.Now().Add(26 * time.Hour).UTC().Truncate(time.Minute)
	code, trip := a.callWith(t, http.MethodPost, "/v1/driver/trips", driver, map[string]any{
		"vehicle_id":   vanID,
		"origin":       map[string]any{"label": "Colombo", "place_id": 1, "lat": 6.9271, "lng": 79.8612},
		"destination":  map[string]any{"label": "Kandy", "place_id": 41, "lat": 7.2906, "lng": 80.6337},
		"departure_at": departure.Format(time.RFC3339), "seats_total": 15, "price_per_seat": lkr(85000),
		"notes": "Stops at Kadawatha and Kegalle.",
	}, idem())
	if code != 201 || trip["display_status"] != "ACTIVE" || trip["seats_available"] != float64(15) || len(trip["seat_map"].(map[string]any)["seats"].([]any)) != 16 {
		t.Fatalf("TRIP-04 post: %d %v", code, trip)
	}
	tripID := trip["id"].(string)

	// Reference data for the search form.
	if code, body := a.call(t, http.MethodGet, "/v1/ref/places?query=Kan", "", nil); code != 200 || body["items"].([]any)[0].(map[string]any)["name"] != "Kandy" {
		t.Fatalf("places: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/ref/vehicle-types", "", nil); code != 200 || len(body["items"].([]any)) != 5 {
		t.Fatalf("vehicle types: %d %v", code, body)
	}

	// BOOK-01: the customer finds it.
	customer, _ := a.newCustomer(t, "+94771230703", "Ishan Fernando")
	q := url.Values{"from_place_id": {"1"}, "to_place_id": {"41"}, "date": {departure.In(time.FixedZone("LK", 19800)).Format(time.DateOnly)}}
	code, found := a.call(t, http.MethodGet, "/v1/customer/trips?"+q.Encode(), customer, nil)
	items := found["items"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["driver"].(map[string]any)["display_name"] != "Nimal Perera" {
		t.Fatalf("search: %d %v", code, found)
	}
	if code, detail := a.call(t, http.MethodGet, "/v1/customer/trips/"+tripID, customer, nil); code != 200 || detail["vehicle_plate_no"] != "WP CAB-1234" {
		t.Fatalf("ride details: %d %v", code, detail)
	}

	// BOOK-04: book seat 6; the seat map shows it taken; BOOK-17: the driver's phone is shown.
	code, booking := a.callWith(t, http.MethodPost, "/v1/customer/bookings", customer, map[string]any{"trip_id": tripID, "seat_nos": []int{6}, "payment_method": "WALLET"}, idem())
	if code != 201 || booking["status"] != "CONFIRMED" || cents(booking, "fare", "total") != 85000 || booking["driver"].(map[string]any)["phone"] == nil {
		t.Fatalf("book: %d %v", code, booking)
	}
	bookingID := booking["id"].(string)
	_, seatMap := a.call(t, http.MethodGet, "/v1/customer/trips/"+tripID+"/seats", customer, nil)
	for _, s := range seatMap["seats"].([]any) {
		if seat := s.(map[string]any); seat["seat_no"] == float64(6) && seat["state"] != "TAKEN" {
			t.Fatalf("seat 6: %v", seat)
		}
	}
	if code, body := a.callWith(t, http.MethodPost, "/v1/customer/bookings", customer, map[string]any{"trip_id": tripID, "seat_nos": []int{6}}, idem()); code != 409 || body["code"] != "seat_unavailable" {
		t.Fatalf("seat 6 again: %d %v", code, body)
	}
	if code, list := a.call(t, http.MethodGet, "/v1/customer/bookings?scope=upcoming", customer, nil); code != 200 || len(list["items"].([]any)) != 1 {
		t.Fatalf("my bookings: %d %v", code, list)
	}

	// The driver sees the passenger; BOOK-16: paying before boarding is refused.
	if code, body := a.callWith(t, http.MethodPost, "/v1/customer/bookings/"+bookingID+"/pay", customer, map[string]any{"method": "WALLET"}, idem()); code != 409 || body["code"] != "invalid_state" {
		t.Fatalf("pay before boarding: %d %v", code, body)
	}
	code, postings := a.call(t, http.MethodGet, "/v1/driver/trips", driver, nil)
	if code != 200 || postings["items"].([]any)[0].(map[string]any)["seats_booked"] != float64(1) {
		t.Fatalf("postings: %d %v", code, postings)
	}

	// TRIP-09: boarding opens an hour before departure.
	if code, body := a.call(t, http.MethodPost, "/v1/driver/trips/"+tripID+"/start", driver, nil); code != 409 {
		t.Fatalf("start a day early: %d %v", code, body)
	}
	a.trips.MoveDeparture(uuid.MustParse(tripID), time.Now().Add(30*time.Minute))
	code, boarding := a.call(t, http.MethodPost, "/v1/driver/trips/"+tripID+"/start", driver, nil)
	passenger := boarding["passengers"].([]any)[0].(map[string]any)
	if code != 200 || boarding["status"] != "BOARDING" || passenger["status"] != "DRIVER_EN_ROUTE" || passenger["display_name"] != "Ishan F." || passenger["phone"] == nil {
		t.Fatalf("start: %d %v", code, boarding)
	}
	for _, step := range []string{"arrived", "onboard"} {
		if code, p := a.call(t, http.MethodPost, "/v1/driver/bookings/"+bookingID+"/"+step, driver, nil); code != 200 {
			t.Fatalf("%s: %d %v", step, code, p)
		}
	}

	// BOOK-13: top up, then pay on board by wallet.
	_, tu := a.callWith(t, http.MethodPost, "/v1/me/wallet/top-ups", customer, map[string]any{"amount": lkr(345000)}, idem())
	a.payments.Checkout(t, tu["checkout_url"].(string), true)
	code, paid := a.callWith(t, http.MethodPost, "/v1/customer/bookings/"+bookingID+"/pay", customer, map[string]any{"method": "WALLET"}, idem())
	if code != 200 || paid["payment"].(map[string]any)["status"] != "PAID" || paid["status"] != "COMPLETED" || paid["driver"].(map[string]any)["phone"] != nil {
		t.Fatalf("pay: %d %v", code, paid)
	}
	if _, w := a.call(t, http.MethodGet, "/v1/me/wallet", customer, nil); cents(w, "balance") != 260000 {
		t.Fatalf("wallet after paying: %v", w)
	}

	// TRIP-10, TRIP-11: depart and complete; the driver's week shows the ride.
	for _, step := range []string{"depart", "complete"} {
		if code, body := a.call(t, http.MethodPost, "/v1/driver/trips/"+tripID+"/"+step, driver, nil); code != 200 {
			t.Fatalf("%s: %d %v", step, code, body)
		}
	}
	if _, e := a.call(t, http.MethodGet, "/v1/driver/earnings", driver, nil); cents(e, "gross") != 85000 || cents(e, "net") != 72250 {
		t.Fatalf("earnings: %v", e)
	}
	if _, list := a.call(t, http.MethodGet, "/v1/customer/bookings?scope=past", customer, nil); len(list["items"].([]any)) != 1 {
		t.Fatalf("past bookings: %v", list)
	}
}

// TestCashRide pays by cash: the customer chooses cash on board, the driver confirms it
// (BOOK-15, TRIP-13), and a trip is cancelled with its bookings (TRIP-12).
func TestCashRideAndCancelledTrip(t *testing.T) {
	a := newApp(t)
	driver, _, vanID := a.approvedDriver(t, "+94771230711", "Nimal Perera", "WP CAB-1234")
	post := func(departure time.Time) string {
		code, trip := a.callWith(t, http.MethodPost, "/v1/driver/trips", driver, map[string]any{
			"vehicle_id": vanID, "origin": map[string]any{"label": "Colombo", "place_id": 1, "lat": 6.9271, "lng": 79.8612},
			"destination":  map[string]any{"label": "Kandy", "place_id": 41, "lat": 7.2906, "lng": 80.6337},
			"departure_at": departure.UTC().Format(time.RFC3339), "seats_total": 15, "price_per_seat": lkr(85000),
		}, idem())
		if code != 201 {
			t.Fatalf("post: %d %v", code, trip)
		}
		return trip["id"].(string)
	}
	tripID := post(time.Now().Add(5 * time.Hour))
	customer, _ := a.newCustomer(t, "+94771230712", "Amali Jayasuriya")
	_, booking := a.callWith(t, http.MethodPost, "/v1/customer/bookings", customer, map[string]any{"trip_id": tripID, "seat_nos": []int{3}}, idem())
	bookingID := booking["id"].(string)

	a.trips.MoveDeparture(uuid.MustParse(tripID), time.Now().Add(20*time.Minute))
	a.call(t, http.MethodPost, "/v1/driver/trips/"+tripID+"/start", driver, nil)
	a.call(t, http.MethodPost, "/v1/driver/bookings/"+bookingID+"/onboard", driver, nil)
	code, due := a.callWith(t, http.MethodPost, "/v1/customer/bookings/"+bookingID+"/pay", customer, map[string]any{"method": "CASH"}, idem())
	if code != 200 || due["payment"].(map[string]any)["status"] != "CASH_DUE" {
		t.Fatalf("BOOK-15 cash: %d %v", code, due)
	}
	code, p := a.callWith(t, http.MethodPost, "/v1/driver/bookings/"+bookingID+"/payment-received", driver, nil, idem())
	if code != 200 || p["payment"].(map[string]any)["status"] != "CASH_COLLECTED" {
		t.Fatalf("TRIP-13 cash received: %d %v", code, p)
	}
	if _, e := a.call(t, http.MethodGet, "/v1/driver/earnings", driver, nil); cents(e, "gross") != 85000 || cents(e, "cash_commission_owed") != 12750 {
		t.Fatalf("earnings: %v", e)
	}

	// TRIP-12: a later trip is cancelled with its bookings.
	a.call(t, http.MethodPost, "/v1/driver/trips/"+tripID+"/depart", driver, nil)
	a.call(t, http.MethodPost, "/v1/driver/trips/"+tripID+"/complete", driver, nil)
	later := post(time.Now().Add(48 * time.Hour))
	_, b2 := a.callWith(t, http.MethodPost, "/v1/customer/bookings", customer, map[string]any{"trip_id": later, "seat_nos": []int{1, 2}}, idem())
	if code, body := a.call(t, http.MethodPost, "/v1/driver/trips/"+later+"/cancel", driver, map[string]string{"reason": "Vehicle breakdown."}); code != 200 || body["status"] != "CANCELLED" {
		t.Fatalf("cancel trip: %d %v", code, body)
	}
	if _, got := a.call(t, http.MethodGet, "/v1/customer/bookings/"+b2["id"].(string), customer, nil); got["status"] != "CANCELLED" || got["cancelled_by"] != "DRIVER" {
		t.Fatalf("booking of a cancelled trip: %v", got)
	}

	// TRIP-14 and BOOK-11: other people's trips and bookings are not found.
	other, _, _ := a.approvedDriver(t, "+94771230713", "Sunil Silva", "WP CAB-5678")
	if code, _ := a.call(t, http.MethodGet, "/v1/driver/trips/"+tripID, other, nil); code != 404 {
		t.Fatalf("someone else's trip: %d", code)
	}
	stranger, _ := a.newCustomer(t, "+94771230714", "Ravi Kumar")
	if code, _ := a.call(t, http.MethodGet, "/v1/customer/bookings/"+bookingID, stranger, nil); code != 404 {
		t.Fatalf("someone else's booking: %d", code)
	}
}

// BOOK-19: someone without the CUSTOMER role can't search.
func TestSearchNeedsTheCustomerRole(t *testing.T) {
	a := newApp(t)
	token, _, _ := a.tokens.Issue(reqctx.Principal{UserID: uuid.New(), SessionID: uuid.New(), Audience: reqctx.AudienceApp, Roles: []string{reqctx.RoleDriver}})
	path := fmt.Sprintf("/v1/customer/trips?from_place_id=1&to_place_id=41&date=%s", time.Now().Format(time.DateOnly))
	if code, body := a.call(t, http.MethodGet, path, token, nil); code != 403 || body["code"] != "forbidden" {
		t.Fatalf("driver-only user: %d %v", code, body)
	}
}
