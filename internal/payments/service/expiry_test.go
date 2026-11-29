package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/service/servicetest"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/pii"
)

type fakeCheckout struct{}

func (fakeCheckout) Name() string          { return "FAKE" }
func (fakeCheckout) URL(ref string) string { return "http://checkout.test/" + ref }

// An unpaid top-up shows as EXPIRED after 10 minutes, and its checkout link is gone.
func TestTopUpsExpire(t *testing.T) {
	cipher, _ := pii.New(map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}, "k1", bytes.Repeat([]byte{2}, 32))
	svc := New(DefaultConfig(), db.NoTx{}, servicetest.NewRepository(), cipher, fakeCheckout{}, &audit.Memory{})
	user := uuid.New()
	tu, err := svc.CreateTopUp(context.Background(), user, Money{Cents: 100000, Currency: "LKR"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	got, _ := svc.TopUp(context.Background(), user, tu.ID)
	if got.Status != "EXPIRED" || got.CheckoutURL != nil {
		t.Fatalf("expired top-up: %+v", got)
	}
}
