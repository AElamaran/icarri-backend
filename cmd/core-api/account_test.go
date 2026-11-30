package main

import (
	"net/http"
	"testing"
	"time"
)

// TestSavedAddresses checks PROF-07 and PROF-08 over HTTP: one HOME at most, one default, OTHER
// needs a name, and nobody touches another user's addresses.
func TestSavedAddresses(t *testing.T) {
	a := newApp(t)
	me, _ := a.newCustomer(t, "+94771270601", "Ishan Fernando")
	other, _ := a.newCustomer(t, "+94771270602", "Nuwan Silva")
	home := map[string]any{"label_kind": "HOME", "address_text": "12 Flower Road, Colombo 07", "place_id": 1, "lat": 6.9108, "lng": 79.8607, "is_default": true}

	code, h := a.call(t, http.MethodPost, "/v1/me/addresses", me, home)
	if code != 201 || h["is_default"] != true || h["place_id"] != float64(1) {
		t.Fatalf("home: %d %v", code, h)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/me/addresses", me, home); code != 409 || body["code"] != "conflict" {
		t.Fatalf("PROF-08 second home: %d %v", code, body)
	}
	gym := map[string]any{"label_kind": "OTHER", "address_text": "Fitness Hub, Nugegoda", "lat": 6.86, "lng": 79.89}
	if code, body := a.call(t, http.MethodPost, "/v1/me/addresses", me, gym); code != 422 {
		t.Fatalf("OTHER without a name: %d %v", code, body)
	}
	gym["label"], gym["is_default"] = "Gym", true
	code, g := a.call(t, http.MethodPost, "/v1/me/addresses", me, gym)
	if code != 201 || g["label"] != "Gym" || g["is_default"] != true {
		t.Fatalf("gym: %d %v", code, g)
	}
	code, list := a.call(t, http.MethodGet, "/v1/me/addresses", me, nil)
	items := list["items"].([]any)
	if code != 200 || len(items) != 2 || items[0].(map[string]any)["id"] != g["id"] || items[1].(map[string]any)["is_default"] != false {
		t.Fatalf("one default, first: %d %v", code, list)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/me/addresses", me, map[string]any{"label_kind": "WORK", "address_text": "Somewhere", "place_id": 999, "lat": 7, "lng": 80}); code != 422 {
		t.Fatalf("unknown place: %d %v", code, body)
	}

	path := "/v1/me/addresses/" + h["id"].(string)
	if code, body := a.call(t, http.MethodPatch, path, me, map[string]any{"address_text": "14 Flower Road, Colombo 07", "place_id": nil}); code != 200 ||
		body["address_text"] != "14 Flower Road, Colombo 07" || body["place_id"] != nil || body["label_kind"] != "HOME" {
		t.Fatalf("edit: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodPatch, "/v1/me/addresses/"+g["id"].(string), me, map[string]any{"label": nil}); code != 422 {
		t.Fatalf("clearing an OTHER's name: %d", code)
	}
	// PROF-07: another user's address is not found.
	if code, _ := a.call(t, http.MethodPatch, path, other, map[string]any{"address_text": "Mine now"}); code != 404 {
		t.Fatalf("PROF-07 edit: %d", code)
	}
	if code, _ := a.call(t, http.MethodDelete, path, other, nil); code != 404 {
		t.Fatalf("PROF-07 delete: %d", code)
	}
	if code, _ := a.call(t, http.MethodDelete, path, me, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if _, list := a.call(t, http.MethodGet, "/v1/me/addresses", me, nil); len(list["items"].([]any)) != 1 {
		t.Fatalf("after delete: %v", list)
	}

	// Up to 10 addresses (422 limit_reached).
	for i := 0; i < 9; i++ {
		a.call(t, http.MethodPost, "/v1/me/addresses", me, map[string]any{"label_kind": "OTHER", "label": "Place", "address_text": "Some place", "lat": 7, "lng": 80})
	}
	if code, body := a.call(t, http.MethodPost, "/v1/me/addresses", me, map[string]any{"label_kind": "OTHER", "label": "One more", "address_text": "Some place", "lat": 7, "lng": 80}); code != 422 || body["code"] != "limit_reached" {
		t.Fatalf("eleventh: %d %v", code, body)
	}
}

// TestEmergencyContacts checks PROF-06: three at most, a number once, numbers only as hints, and
// a primary contact always while any remain.
func TestEmergencyContacts(t *testing.T) {
	a := newApp(t)
	me, _ := a.newCustomer(t, "+94771270701", "Ishan Fernando")
	add := func(name, phone string, primary bool) (int, map[string]any) {
		return a.call(t, http.MethodPost, "/v1/me/emergency-contacts", me, map[string]any{"full_name": name, "phone": phone, "relationship": "Sister", "is_primary": primary})
	}
	code, first := add("Dilani Fernando", "+94711238890", false)
	if code != 201 || first["is_primary"] != true || first["phone_hint"] != "+94 71 ••• 8890" {
		t.Fatalf("the first contact is primary: %d %v", code, first)
	}
	if code, body := add("Dilani again", "+94711238890", false); code != 409 || body["code"] != "conflict" {
		t.Fatalf("PROF-06 same number: %d %v", code, body)
	}
	code, second := add("Kamal Fernando", "+94711238891", true)
	if code != 201 || second["is_primary"] != true {
		t.Fatalf("a new primary: %d %v", code, second)
	}
	add("Ruwan Perera", "+94711238892", false)
	if code, body := add("Fourth", "+94711238893", false); code != 422 || body["code"] != "limit_reached" {
		t.Fatalf("PROF-06 fourth: %d %v", code, body)
	}
	_, list := a.call(t, http.MethodGet, "/v1/me/emergency-contacts", me, nil)
	if items := list["items"].([]any); len(items) != 3 || items[0].(map[string]any)["id"] != second["id"] {
		t.Fatalf("primary first: %v", list)
	}
	if code, _ := a.call(t, http.MethodDelete, "/v1/me/emergency-contacts/"+second["id"].(string), me, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	_, list = a.call(t, http.MethodGet, "/v1/me/emergency-contacts", me, nil)
	if items := list["items"].([]any); len(items) != 2 || items[0].(map[string]any)["is_primary"] != true {
		t.Fatalf("a primary remains: %v", list)
	}
}

// TestAccountDeletion checks PROF-09: refused with an active booking; otherwise 202, the account
// is PENDING_DELETION and every session ends; signing in again cancels it.
func TestAccountDeletion(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 51)
	if code, body := a.call(t, http.MethodPost, "/v1/me/deletion-request", r.customer, nil); code != 409 || body["code"] != "invalid_state" {
		t.Fatalf("PROF-09 with a booking: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/me/deletion-request", r.driver, nil); code != 409 || body["code"] != "invalid_state" {
		t.Fatalf("a driver with a trip: %d %v", code, body)
	}

	const phone = "+94771270801"
	_, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody(phone, "CUSTOMER"))
	access, refresh := session["access_token"].(string), session["refresh_token"].(string)
	a.call(t, http.MethodPatch, "/v1/me", access, map[string]string{"full_name": "Leaving Soon"})
	code, del := a.call(t, http.MethodPost, "/v1/me/deletion-request", access, nil)
	if code != 202 || del["status"] != "PENDING_DELETION" {
		t.Fatalf("PROF-09 deletion: %d %v", code, del)
	}
	after, _ := time.Parse(time.RFC3339, del["delete_after"].(string))
	if d := time.Until(after); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Fatalf("delete after %v", after)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/me", access, nil); code != 401 {
		t.Fatalf("the session ended: %d", code)
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/auth/token/refresh", "", map[string]string{"refresh_token": refresh}); code != 401 {
		t.Fatalf("refresh after deletion: %d", code)
	}
	if n := len(a.idRepo.Deletions); n != 1 || a.idRepo.Deletions[0].Status != "RECEIVED" {
		t.Fatalf("deletion requests: %+v", a.idRepo.Deletions)
	}

	// Signing in again cancels the deletion.
	_, session = a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody(phone, "CUSTOMER"))
	if code, me := a.call(t, http.MethodGet, "/v1/me", session["access_token"].(string), nil); code != 200 || me["display_name"] != "Leaving Soon" {
		t.Fatalf("back again: %d %v", code, me)
	}
	if a.idRepo.Deletions[0].Status != "REJECTED" {
		t.Fatalf("the request is cancelled: %+v", a.idRepo.Deletions)
	}
	if e := a.audit.Find("account.delete_request"); len(e) != 1 || e[0].TargetType != "USER" {
		t.Fatalf("audit: %+v", e)
	}
}

// TestLegalDocuments: the Terms and Privacy versions in force, for the sign-in screen.
func TestLegalDocuments(t *testing.T) {
	a := newApp(t)
	code, body := a.call(t, http.MethodGet, "/v1/ref/legal-documents", "", nil)
	if code != 200 || len(body["items"].([]any)) != 2 {
		t.Fatalf("legal documents: %d %v", code, body)
	}
	if d := body["items"].([]any)[0].(map[string]any); d["version"] != "2026-11" || d["effective_from"] != "2026-11-01" {
		t.Fatalf("document: %v", d)
	}
}
