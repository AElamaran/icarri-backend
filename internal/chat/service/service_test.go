package service_test

import (
	"slices"
	"testing"

	"github.com/icarri/icarri-backend/internal/chat/service"
)

// TestFlags: contact details are allowed in messages but noted for moderation.
func TestFlags(t *testing.T) {
	for _, c := range []struct {
		body string
		want []string
	}{
		{"I'll be at the main gate.", nil},
		{"White van, plate WP CAB-0061, seat 3 at 10:30.", nil},
		{"Fare is Rs. 2,500 each.", nil},
		{"Call me on 0771234567", []string{"phone"}},
		{"WhatsApp +94 77 123 4567", []string{"phone"}},
		{"077-123-4567 if you can't find me", []string{"phone"}},
		{"Mail nimal@example.com", []string{"email"}},
		{"Pin: https://maps.app.goo.gl/abc", []string{"link"}},
		{"See www.icarri.lk", []string{"link"}},
		{"Book on mytaxi.lk instead, 0771234567", []string{"phone", "link"}},
	} {
		if got := service.Flags(c.body); !slices.Equal(got, c.want) {
			t.Errorf("Flags(%q) = %v, want %v", c.body, got, c.want)
		}
	}
}
