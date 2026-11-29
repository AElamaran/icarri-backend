package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/lktime"
)

// TestUserSuspension walks finding and suspending a user over HTTP: search by exact phone or
// name shows hints only (ADM-11), suspension ends the sessions, refuses earlier access tokens and
// closes the driver's shift (ADM-07), and reactivation needs a fresh sign-in.
func TestUserSuspension(t *testing.T) {
	a := newApp(t)
	const phone = "+94771240701"
	_, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody(phone, "DRIVER"))
	access, refresh := session["access_token"].(string), session["refresh_token"].(string)
	id := session["me"].(map[string]any)["id"].(string)
	a.call(t, http.MethodPatch, "/v1/me", access, map[string]string{"full_name": "Ravi Kumar"})
	_, car := a.call(t, http.MethodPost, "/v1/driver/vehicles", access, map[string]any{
		"vehicle_type": "CAR", "make": "Toyota", "model": "Axio", "plate_no": "WP CAR-0701", "passenger_capacity": 4})
	a.fleet.Approve(uuid.MustParse(car["id"].(string)))
	a.profiles.ApproveDriver(uuid.MustParse(id))
	online := map[string]any{"online": true, "vehicle_id": car["id"], "location": map[string]float64{"lat": 6.9271, "lng": 79.8612}}
	if code, body := a.call(t, http.MethodPut, "/v1/driver/shift", access, online); code != 200 {
		t.Fatalf("online: %d %v", code, body)
	}
	admin, adminID := a.staff(t, "+94771240791", "Ama Admin", "ADMIN")
	support, _ := a.staff(t, "+94771240792", "Sita Support", "SUPPORT")

	if code, _ := a.call(t, http.MethodGet, "/v1/admin/users?query=ravi", support, nil); code != 403 {
		t.Fatalf("support without user.suspend: %d", code)
	}

	// ADM-11: exact phone through the blind index, or part of the name; hints only.
	code, found := a.call(t, http.MethodGet, "/v1/admin/users?query=%2B94771240701", admin, nil)
	if code != 200 || len(found["items"].([]any)) != 1 || strings.Contains(fmt.Sprint(found), phone) {
		t.Fatalf("by phone: %d %v", code, found)
	}
	if u := found["items"].([]any)[0].(map[string]any); u["user_id"] != id || !strings.Contains(u["phone_hint"].(string), "•") ||
		!strings.Contains(fmt.Sprint(u["roles"]), "DRIVER") || u["full_name"] != "Ravi Kumar" {
		t.Fatalf("found user: %v", u)
	}
	for q, want := range map[string]int{"ravi": 1, "%2B94771249999": 0, "nobody": 0} {
		if code, body := a.call(t, http.MethodGet, "/v1/admin/users?query="+q, admin, nil); code != 200 || len(body["items"].([]any)) != want {
			t.Fatalf("search %s: %d %v", q, code, body)
		}
	}
	code, user := a.call(t, http.MethodGet, "/v1/admin/users/"+id, admin, nil)
	if code != 200 || user["status"] != "ACTIVE" || user["driver_status"] != "APPROVED" || user["last_login_at"] == nil || user["cash_payment_allowed"] != true {
		t.Fatalf("user: %d %v", code, user)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/admin/users/"+uuid.NewString(), admin, nil); code != 404 {
		t.Fatalf("unknown user: %d", code)
	}

	// Suspending needs a reason, and staff can't suspend themselves.
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/users/"+id+"/suspend", admin, map[string]string{}); code != 422 {
		t.Fatalf("suspend without reason: %d", code)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/users/"+adminID+"/suspend", admin, map[string]string{"reason": "Testing"}); code != 409 {
		t.Fatalf("suspend yourself: %d %v", code, body)
	}
	code, user = a.call(t, http.MethodPost, "/v1/admin/users/"+id+"/suspend", admin, map[string]string{"reason": "Fraud report under review"})
	if code != 200 || user["status"] != "SUSPENDED" || user["suspended_reason"] != "Fraud report under review" {
		t.Fatalf("suspend: %d %v", code, user)
	}

	// ADM-07: the earlier access token, the refresh token and a new sign-in are all refused.
	if code, body := a.call(t, http.MethodGet, "/v1/driver/shift", access, nil); code != 403 || body["code"] != "account_suspended" {
		t.Fatalf("access token after suspension: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/auth/token/refresh", "", map[string]string{"refresh_token": refresh}); code != 401 || body["code"] != "session_revoked" {
		t.Fatalf("refresh after suspension: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody(phone, "DRIVER")); code != 403 || body["code"] != "account_suspended" {
		t.Fatalf("sign-in while suspended: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/users/"+id+"/suspend", admin, map[string]string{"reason": "Again"}); code != 409 {
		t.Fatalf("suspend twice: %d", code)
	}
	if e := a.audit.Find("user.suspend"); len(e) != 1 || e[0].ActorID != adminID || e[0].Reason == nil {
		t.Fatalf("suspend audit: %+v", e)
	}

	// Reactivated, the user signs in afresh; the old token stays dead and the shift stays closed.
	code, user = a.call(t, http.MethodPost, "/v1/admin/users/"+id+"/reactivate", admin, map[string]string{"reason": "Cleared after review"})
	if code != 200 || user["status"] != "ACTIVE" || user["suspended_reason"] != nil {
		t.Fatalf("reactivate: %d %v", code, user)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/driver/shift", access, nil); code != 401 || body["code"] != "session_revoked" {
		t.Fatalf("old token after reactivation: %d %v", code, body)
	}
	_, session = a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody(phone, "DRIVER"))
	if code, body := a.call(t, http.MethodGet, "/v1/driver/shift", session["access_token"].(string), nil); code != 200 || body["online"] != false {
		t.Fatalf("shift after reactivation: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/users/"+id+"/reactivate", admin, map[string]string{"reason": "Again"}); code != 409 {
		t.Fatalf("reactivate an active user: %d", code)
	}
}

// TestLogoutEndsTheAccessToken checks that an access token stops working when its session is
// logged out, not only when it expires.
func TestLogoutEndsTheAccessToken(t *testing.T) {
	a := newApp(t)
	_, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody("+94771240711", "CUSTOMER"))
	access := session["access_token"].(string)
	if code, _ := a.call(t, http.MethodGet, "/v1/me", access, nil); code != 200 {
		t.Fatalf("me: %d", code)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/auth/logout", access, map[string]string{"refresh_token": session["refresh_token"].(string)}); code != 204 {
		t.Fatalf("logout: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/me", access, nil); code != 401 || body["code"] != "session_revoked" {
		t.Fatalf("me after logout: %d %v", code, body)
	}
}

// TestTripsBookingsAndSOS walks the support side over HTTP: looking up trips and bookings,
// working an SOS alert from open to resolved (ADM-09), and cancelling a trip as staff.
func TestTripsBookingsAndSOS(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 31)
	support, supportID := a.staff(t, "+94771240891", "Sita Support", "SUPPORT")
	admin, _ := a.staff(t, "+94771240892", "Ama Admin", "ADMIN")
	finance, _ := a.staff(t, "+94771240893", "Fara Finance", "FINANCE")

	// Any staff member can look trips and bookings up.
	code, bookings := a.call(t, http.MethodGet, "/v1/admin/bookings?trip_id="+r.tripID, support, nil)
	if code != 200 || len(bookings["items"].([]any)) != 1 {
		t.Fatalf("bookings by trip: %d %v", code, bookings)
	}
	b := bookings["items"].([]any)[0].(map[string]any)
	if b["id"] != r.bookingID || b["customer_name"] != "Ishan Fernando" || b["status"] != "CONFIRMED" || b["refunded"] != nil {
		t.Fatalf("booking: %v", b)
	}
	for _, q := range []string{"ref=" + b["booking_ref"].(string), "customer_user_id=" + b["customer_user_id"].(string)} {
		if code, body := a.call(t, http.MethodGet, "/v1/admin/bookings?"+q, finance, nil); code != 200 || len(body["items"].([]any)) != 1 {
			t.Fatalf("bookings by %s: %d %v", q, code, body)
		}
	}
	code, trips := a.call(t, http.MethodGet, "/v1/admin/trips?ref="+b["trip_ref"].(string), support, nil)
	if code != 200 || len(trips["items"].([]any)) != 1 {
		t.Fatalf("trip by ref: %d %v", code, trips)
	}
	trip := trips["items"].([]any)[0].(map[string]any)
	if trip["id"] != r.tripID || trip["driver_name"] != "Nimal Perera" || trip["seats_available"] != float64(14) || trip["status"] != "SCHEDULED" {
		t.Fatalf("trip: %v", trip)
	}
	day := time.Now().Add(5 * time.Hour).In(lktime.Zone)
	for date, want := range map[string]int{day.Format(time.DateOnly): 1, day.AddDate(0, 0, 1).Format(time.DateOnly): 0} {
		path := "/v1/admin/trips?driver_user_id=" + trip["driver_user_id"].(string) + "&date=" + date
		if code, body := a.call(t, http.MethodGet, path, support, nil); code != 200 || len(body["items"].([]any)) != want {
			t.Fatalf("trips on %s: %d %v", date, code, body)
		}
	}

	// ADM-09: the customer presses SOS; support sees it with the number to call back.
	if code, body := a.call(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/sos", r.customer, map[string]any{"location": map[string]float64{"lat": 6.93, "lng": 79.86}}); code != 201 {
		t.Fatalf("SOS: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/admin/sos-alerts", finance, nil); code != 403 {
		t.Fatalf("finance without sos.handle: %d", code)
	}
	code, queue := a.call(t, http.MethodGet, "/v1/admin/sos-alerts", support, nil)
	if code != 200 || len(queue["items"].([]any)) != 1 {
		t.Fatalf("SOS queue: %d %v", code, queue)
	}
	alert := queue["items"].([]any)[0].(map[string]any)
	raised := alert["raised_by"].(map[string]any)
	if alert["status"] != "OPEN" || alert["booking_id"] != r.bookingID || raised["role"] != "CUSTOMER" ||
		raised["display_name"] != "Ishan Fernando" || raised["phone"] != "+94771270031" || alert["location"] == nil {
		t.Fatalf("alert: %v", alert)
	}
	alertID := alert["id"].(string)
	code, alert = a.call(t, http.MethodPost, "/v1/admin/sos-alerts/"+alertID+"/acknowledge", support, nil)
	if code != 200 || alert["status"] != "ACKNOWLEDGED" || alert["acknowledged_by_name"] != "Sita Support" || alert["acknowledged_at"] == nil {
		t.Fatalf("acknowledge: %d %v", code, alert)
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/sos-alerts/"+alertID+"/acknowledge", admin, nil); code != 409 {
		t.Fatalf("acknowledge twice: %d", code)
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/sos-alerts/"+alertID+"/resolve", support, map[string]string{"outcome": "RESOLVED", "notes": "ok"}); code != 422 {
		t.Fatalf("resolve with short notes: %d", code)
	}
	notes := "Called the customer; the driver had stopped for fuel."
	code, alert = a.call(t, http.MethodPost, "/v1/admin/sos-alerts/"+alertID+"/resolve", support, map[string]string{"outcome": "RESOLVED", "notes": notes})
	if code != 200 || alert["status"] != "RESOLVED" || alert["resolved_at"] == nil || alert["acknowledged_at"] == nil || alert["resolution_notes"] != notes {
		t.Fatalf("resolve: %d %v", code, alert)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/admin/sos-alerts", support, nil); code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("open queue after resolving: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/admin/sos-alerts?status=RESOLVED", support, nil); code != 200 || len(body["items"].([]any)) != 1 {
		t.Fatalf("resolved alerts: %d %v", code, body)
	}
	if e := a.audit.Find("sos.acknowledge"); len(e) != 1 || e[0].ActorID != supportID {
		t.Fatalf("acknowledge audit: %+v", e)
	}
	if e := a.audit.Find("sos.resolve"); len(e) != 1 || e[0].Reason == nil || *e[0].Reason != notes {
		t.Fatalf("resolve audit: %+v", e)
	}

	// Cancelling a trip needs user.suspend and a reason; every booking is cancelled by STAFF.
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/trips/"+r.tripID+"/cancel", support, map[string]string{"reason": "Driver unwell"}); code != 403 {
		t.Fatalf("support cancels: %d", code)
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/trips/"+r.tripID+"/cancel", admin, map[string]string{}); code != 422 {
		t.Fatalf("cancel without reason: %d", code)
	}
	code, trip = a.call(t, http.MethodPost, "/v1/admin/trips/"+r.tripID+"/cancel", admin, map[string]string{"reason": "Driver unwell"})
	if code != 200 || trip["status"] != "CANCELLED" || trip["cancel_reason"] != "Driver unwell" || trip["seats_available"] != float64(15) {
		t.Fatalf("cancel: %d %v", code, trip)
	}
	_, bookings = a.call(t, http.MethodGet, "/v1/admin/bookings?trip_id="+r.tripID, admin, nil)
	if b := bookings["items"].([]any)[0].(map[string]any); b["status"] != "CANCELLED" || b["cancelled_by"] != "STAFF" || b["cancel_reason"] != "Driver unwell" {
		t.Fatalf("booking after cancel: %v", b)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/customer/bookings/"+r.bookingID, r.customer, nil); code != 200 || body["status"] != "CANCELLED" {
		t.Fatalf("customer's booking: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/trips/"+r.tripID+"/cancel", admin, map[string]string{"reason": "Again"}); code != 409 {
		t.Fatalf("cancel twice: %d", code)
	}
	if e := a.audit.Find("trip.cancel"); len(e) != 1 {
		t.Fatalf("cancel audit: %+v", e)
	}
}
