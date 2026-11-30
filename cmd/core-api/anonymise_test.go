package main

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// TestAnonymiseDeletedAccount: 30 days after a deletion request the identity.anonymise job removes
// the person (phone, name, addresses, contacts, messages, comments, activity) and keeps the records
// the business needs (the booking, its fare, the stars). The phone number can sign up afresh.
func TestAnonymiseDeletedAccount(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 81)
	_, me := a.call(t, http.MethodGet, "/v1/me", r.customer, nil)
	customerID := uuid.MustParse(me["id"].(string))
	a.call(t, http.MethodPost, "/v1/me/addresses", r.customer, map[string]any{"label_kind": "HOME", "address_text": "12 Flower Road", "lat": 6.91, "lng": 79.86})
	a.call(t, http.MethodPost, "/v1/me/emergency-contacts", r.customer, map[string]any{"full_name": "Dilani Fernando", "phone": "+94711238890", "relationship": "Sister"})
	_, list := a.call(t, http.MethodGet, "/v1/me/conversations", r.customer, nil)
	conv := list["items"].([]any)[0].(map[string]any)["id"].(string)
	a.call(t, http.MethodPost, "/v1/me/conversations/"+conv+"/messages", r.customer, map[string]any{"client_message_id": uuid.NewString(), "body": "I'm at 12 Flower Road."})
	a.complete(t, r)
	a.call(t, http.MethodPost, "/v1/customer/bookings/"+r.bookingID+"/rating", r.customer, map[string]any{"stars": 5, "comment": "Lovely ride, Nimal."})
	a.runJob(t, "outbox.relay")

	if code, body := a.call(t, http.MethodPost, "/v1/me/deletion-request", r.customer, nil); code != 202 {
		t.Fatalf("deletion request: %d %v", code, body)
	}
	a.runJob(t, "identity.anonymise")
	if u := a.idRepo.Users[customerID]; u.Status != "PENDING_DELETION" {
		t.Fatalf("anonymised before the grace period: %s", u.Status)
	}

	a.idRepo.AgeDeletions() // 30 days later
	a.runJob(t, "identity.anonymise")
	a.runJob(t, "identity.anonymise") // nothing left to do
	if u := a.idRepo.Users[customerID]; u.Status != "ANONYMISED" || u.PhoneEnc != nil || u.PhoneHint != "" {
		t.Fatalf("account: %+v", u.User)
	}
	if d := a.idRepo.Deletions[0]; d.Status != "COMPLETED" {
		t.Fatalf("request: %+v", d)
	}
	if n := a.profiles.Profiles[customerID]; n.FullName != "Anonymous" || n.PreferredName != nil {
		t.Fatalf("profile: %+v", n)
	}
	if e := a.audit.Find("account.anonymise"); len(e) != 1 || e[0].TargetID != customerID.String() {
		t.Fatalf("audit: %+v", e)
	}

	// The driver still sees the booking and its fare, without the person.
	_, trip := a.call(t, http.MethodGet, "/v1/driver/trips/"+r.tripID, r.driver, nil)
	p := trip["passengers"].([]any)[0].(map[string]any)
	if p["display_name"] != "Anonymous" || p["pickup"] != nil || p["fare_total"] == nil {
		t.Fatalf("passenger: %v", p)
	}
	_, msgs := a.call(t, http.MethodGet, "/v1/me/conversations/"+conv+"/messages", r.driver, nil)
	if body := msgs["items"].([]any)[0].(map[string]any)["body"]; body != "This message was removed." {
		t.Fatalf("message: %v", body)
	}
	_, list = a.call(t, http.MethodGet, "/v1/me/conversations", r.driver, nil)
	if other := list["items"].([]any)[0].(map[string]any)["other_party"].(map[string]any); other["display_name"] != "Anonymous" {
		t.Fatalf("chat name: %v", other)
	}

	// The phone number signs up as a new, empty account.
	_, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody("+94771270081", "CUSTOMER"))
	_, fresh := a.call(t, http.MethodGet, "/v1/me", session["access_token"].(string), nil)
	if fresh["id"] == customerID.String() {
		t.Fatal("the old account came back")
	}
	if items := a.activityTypes(t, session["access_token"].(string)); len(items) != 0 {
		t.Fatalf("a new account's activity: %v", items)
	}
}
