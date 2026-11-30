package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestChat walks CHAT-01 to CHAT-06 over HTTP: a booked ride's customer and driver message each
// other until 24 hours after the ride ends.
func TestChat(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 61)
	outsider, _ := a.newCustomer(t, "+94771270901", "Kamal Silva")

	// CHAT-01: both sides see the booking's conversation, and the booking links to it.
	code, list := a.call(t, http.MethodGet, "/v1/me/conversations", r.customer, nil)
	if code != 200 || len(list["items"].([]any)) != 1 || list["next_cursor"] != nil {
		t.Fatalf("CHAT-01 customer: %d %v", code, list)
	}
	conv := list["items"].([]any)[0].(map[string]any)
	ctx, other := conv["context"].(map[string]any), conv["other_party"].(map[string]any)
	if ctx["type"] != "BOOKING" || ctx["id"] != r.bookingID || !strings.HasPrefix(ctx["reference"].(string), "BK") || !strings.Contains(ctx["title"].(string), " → ") ||
		other["role"] != "DRIVER" || other["display_name"] != "Nimal Perera" || other["initials"] != "NP" ||
		conv["status"] != "OPEN" || conv["closes_at"] != nil || conv["unread_count"] != float64(0) || conv["last_message"] != nil {
		t.Fatalf("CHAT-01 conversation: %v", conv)
	}
	id := conv["id"].(string)
	if _, b := a.call(t, http.MethodGet, "/v1/customer/bookings/"+r.bookingID, r.customer, nil); b["conversation_id"] != id {
		t.Fatalf("booking links to its chat: %v", b["conversation_id"])
	}
	_, list = a.call(t, http.MethodGet, "/v1/me/conversations", r.driver, nil)
	if items := list["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != id ||
		items[0].(map[string]any)["other_party"].(map[string]any)["display_name"] != "Ishan F." {
		t.Fatalf("CHAT-01 driver: %v", list)
	}
	_, trip := a.call(t, http.MethodGet, "/v1/driver/trips/"+r.tripID, r.driver, nil)
	if p := trip["passengers"].([]any)[0].(map[string]any); p["conversation_id"] != id {
		t.Fatalf("passenger links to the chat: %v", p)
	}

	path := "/v1/me/conversations/" + id + "/messages"
	send := func(token, clientID, body string) (int, map[string]any) {
		return a.call(t, http.MethodPost, path, token, map[string]any{"client_message_id": clientID, "body": body})
	}
	// CHAT-02: a resend is stored once and answered with the same message.
	cid := uuid.NewString()
	code, first := send(r.customer, cid, "I'll be at the main gate.")
	if code != 201 || first["sender"] != "ME" || first["kind"] != "TEXT" || first["client_message_id"] != cid {
		t.Fatalf("send: %d %v", code, first)
	}
	if code, again := send(r.customer, cid, "I'll be at the main gate."); code != 201 || again["id"] != first["id"] {
		t.Fatalf("CHAT-02 resend: %d %v", code, again)
	}
	if code, body := send(r.customer, cid, "Something else"); code != 409 || body["code"] != "conflict" {
		t.Fatalf("a client_message_id for another text: %d %v", code, body)
	}
	// CHAT-06: 1 to 2,000 characters.
	for _, body := range []string{"", "   ", strings.Repeat("a", 2001)} {
		if code, p := send(r.customer, uuid.NewString(), body); code != 422 || p["code"] != "validation_failed" {
			t.Fatalf("CHAT-06 %d characters: %d %v", len(body), code, p)
		}
	}
	code, reply := send(r.driver, uuid.NewString(), "White van, WP CAB-0061. Call 0771234567 if you can't find it.")
	if code != 201 || reply["sender"] != "ME" {
		t.Fatalf("reply: %d %v", code, reply)
	}
	_, list = a.call(t, http.MethodGet, "/v1/me/conversations", r.customer, nil)
	conv = list["items"].([]any)[0].(map[string]any)
	if last := conv["last_message"].(map[string]any); conv["unread_count"] != float64(1) || last["id"] != reply["id"] || last["sender"] != "OTHER" || last["client_message_id"] != nil {
		t.Fatalf("unread and latest: %v", conv)
	}

	// CHAT-05: after_id returns only newer messages, oldest first; before_id pages back.
	firstID := fmt.Sprint(int64(first["id"].(float64)))
	code, page := a.call(t, http.MethodGet, path+"?after_id="+firstID, r.customer, nil)
	if items := page["items"].([]any); code != 200 || len(items) != 1 || items[0].(map[string]any)["id"] != reply["id"] || page["has_more"] != false {
		t.Fatalf("CHAT-05 after_id: %d %v", code, page)
	}
	_, page = a.call(t, http.MethodGet, path+"?limit=1", r.customer, nil)
	if items := page["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != reply["id"] || page["has_more"] != true {
		t.Fatalf("newest page: %v", page)
	}
	_, page = a.call(t, http.MethodGet, path+"?before_id="+fmt.Sprint(int64(reply["id"].(float64))), r.customer, nil)
	if items := page["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != first["id"] || page["has_more"] != false {
		t.Fatalf("before_id: %v", page)
	}
	if code, _ := a.call(t, http.MethodGet, path+"?after_id=1&before_id=9", r.customer, nil); code != 422 {
		t.Fatalf("both directions: %d", code)
	}

	// Reading moves the unread count; an id from elsewhere is 422.
	read := "/v1/me/conversations/" + id + "/read"
	if code, _ := a.call(t, http.MethodPost, read, r.customer, map[string]any{"up_to_message_id": reply["id"]}); code != 204 {
		t.Fatalf("read: %d", code)
	}
	if code, _ := a.call(t, http.MethodPost, read, r.customer, map[string]any{"up_to_message_id": 999999}); code != 422 {
		t.Fatalf("read an unknown message: %d", code)
	}
	if _, list = a.call(t, http.MethodGet, "/v1/me/conversations", r.customer, nil); list["items"].([]any)[0].(map[string]any)["unread_count"] != float64(0) {
		t.Fatalf("after reading: %v", list)
	}

	// CHAT-03: someone else's conversation is not found.
	if code, _ := a.call(t, http.MethodGet, path, outsider, nil); code != 404 {
		t.Fatalf("CHAT-03 read: %d", code)
	}
	if code, _ := send(outsider, uuid.NewString(), "Hello?"); code != 404 {
		t.Fatalf("CHAT-03 send: %d", code)
	}
	if code, _ := a.call(t, http.MethodPost, read, outsider, map[string]any{"up_to_message_id": reply["id"]}); code != 404 {
		t.Fatalf("CHAT-03 mark read: %d", code)
	}
	if _, list := a.call(t, http.MethodGet, "/v1/me/conversations", outsider, nil); len(list["items"].([]any)) != 0 {
		t.Fatalf("an outsider's list: %v", list)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/me/conversations/"+uuid.NewString()+"/messages", r.customer, nil); code != 404 {
		t.Fatalf("unknown conversation: %d", code)
	}

	// CHAT-04: the ride ending closes the chat 24 hours later; then it is read-only.
	a.complete(t, r)
	_, list = a.call(t, http.MethodGet, "/v1/me/conversations", r.customer, nil)
	conv = list["items"].([]any)[0].(map[string]any)
	closes, _ := time.Parse(time.RFC3339, conv["closes_at"].(string))
	if d := time.Until(closes); conv["status"] != "OPEN" || d < 23*time.Hour || d > 25*time.Hour {
		t.Fatalf("closes a day after the ride: %v", conv)
	}
	a.chat.CloseAt(uuid.MustParse(id), time.Now().Add(-time.Minute))
	if code, body := send(r.customer, uuid.NewString(), "Thanks!"); code != 409 || body["code"] != "invalid_state" {
		t.Fatalf("CHAT-04 send: %d %v", code, body)
	}
	if code, again := send(r.customer, cid, "I'll be at the main gate."); code != 201 || again["id"] != first["id"] {
		t.Fatalf("a resend after closing still answers: %d %v", code, again)
	}
	if code, page := a.call(t, http.MethodGet, path, r.customer, nil); code != 200 || len(page["items"].([]any)) != 2 {
		t.Fatalf("CHAT-04 read: %d %v", code, page)
	}
	if _, list = a.call(t, http.MethodGet, "/v1/me/conversations", r.driver, nil); list["items"].([]any)[0].(map[string]any)["status"] != "CLOSED" {
		t.Fatalf("closed: %v", list)
	}
}

// TestChatClosesWhenTheTripIsCancelled: a cancelled booking's chat closes 24 hours later too.
func TestChatClosesWhenTheTripIsCancelled(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 62)
	if code, body := a.call(t, http.MethodPost, "/v1/driver/trips/"+r.tripID+"/cancel", r.driver, map[string]string{"reason": "Van broke down"}); code != 200 {
		t.Fatalf("cancel: %d %v", code, body)
	}
	_, list := a.call(t, http.MethodGet, "/v1/me/conversations", r.customer, nil)
	conv := list["items"].([]any)[0].(map[string]any)
	if conv["status"] != "OPEN" || conv["closes_at"] == nil {
		t.Fatalf("closing after a cancel: %v", conv)
	}
}
