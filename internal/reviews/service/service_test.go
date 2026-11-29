package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/reviews/service"
	"github.com/icarri/icarri-backend/internal/reviews/service/servicetest"
	"github.com/icarri/icarri-backend/internal/trips"
)

type bookings struct {
	parties   map[uuid.UUID]trips.Parties
	refreshed []uuid.UUID
}

func (b *bookings) BookingParties(_ context.Context, id uuid.UUID) (trips.Parties, error) {
	p, ok := b.parties[id]
	if !ok {
		return trips.Parties{}, problem.NotFound()
	}
	return p, nil
}

func (b *bookings) RefreshCard(_ context.Context, id uuid.UUID) error {
	b.refreshed = append(b.refreshed, id)
	return nil
}

type people struct{ avg map[string]float64 }

func (p *people) SetRating(_ context.Context, id uuid.UUID, role string, avg *float64, count int) error {
	p.avg[role+id.String()] = *avg
	return nil
}

func setup() (*service.Service, *bookings, *people) {
	b, p := &bookings{parties: map[uuid.UUID]trips.Parties{}}, &people{avg: map[string]float64{}}
	return service.New(db.NoTx{}, servicetest.NewRepository(), b, p), b, p
}

func want(t *testing.T, err error, status int, code string) {
	t.Helper()
	if p, ok := problem.As(err); !ok || p.Status != status || p.Code != code {
		t.Fatalf("want %d %s, got %v", status, code, err)
	}
}

func TestRatingRules(t *testing.T) {
	svc, b, p := setup()
	ctx := context.Background()
	customer, driver := uuid.New(), uuid.New()
	done := time.Now().Add(-time.Hour)
	old := time.Now().Add(-8 * 24 * time.Hour)
	completed, stale, cancelled := uuid.New(), uuid.New(), uuid.New()
	b.parties[completed] = trips.Parties{BookingID: completed, CustomerID: customer, DriverID: driver, Status: "COMPLETED", CompletedAt: &done}
	b.parties[stale] = trips.Parties{BookingID: stale, CustomerID: customer, DriverID: driver, Status: "COMPLETED", CompletedAt: &old}
	b.parties[cancelled] = trips.Parties{BookingID: cancelled, CustomerID: customer, DriverID: driver, Status: "CANCELLED"}

	r, err := svc.Rate(ctx, customer, completed, false, 5, nil)
	if err != nil || r.RateeID != driver || r.RateeRole != "DRIVER" {
		t.Fatalf("rate the driver: %+v %v", r, err)
	}
	if p.avg["DRIVER"+driver.String()] != 5 || len(b.refreshed) != 1 || b.refreshed[0] != driver {
		t.Fatalf("the driver's average and card: %v %v", p.avg, b.refreshed)
	}
	_, err = svc.Rate(ctx, customer, completed, false, 4, nil)
	want(t, err, 409, problem.CodeConflict)
	if r, err := svc.Rate(ctx, driver, completed, true, 3, nil); err != nil || r.RateeID != customer || p.avg["CUSTOMER"+customer.String()] != 3 {
		t.Fatalf("rate the customer: %+v %v", r, err)
	}

	_, err = svc.Rate(ctx, customer, stale, false, 5, nil)
	want(t, err, 409, problem.CodeInvalidState) // more than 7 days ago
	_, err = svc.Rate(ctx, customer, cancelled, false, 5, nil)
	want(t, err, 409, problem.CodeInvalidState) // BOOK-18
	_, err = svc.Rate(ctx, uuid.New(), completed, false, 5, nil)
	want(t, err, 404, problem.CodeNotFound)
	_, err = svc.Rate(ctx, customer, completed, true, 5, nil) // a customer posing as the driver
	want(t, err, 404, problem.CodeNotFound)
	_, err = svc.Rate(ctx, customer, completed, false, 6, nil)
	want(t, err, 422, problem.CodeValidationFailed)

	mine, err := svc.MyRating(ctx, completed, customer)
	if err != nil || mine == nil || mine.Stars != 5 {
		t.Fatalf("my rating: %+v %v", mine, err)
	}
	if none, _ := svc.MyRating(ctx, cancelled, customer); none != nil {
		t.Fatal("no rating yet")
	}
}

func TestAverages(t *testing.T) {
	svc, b, p := setup()
	ctx := context.Background()
	driver := uuid.New()
	done := time.Now()
	for _, stars := range []int{5, 4, 4} {
		id := uuid.New()
		b.parties[id] = trips.Parties{BookingID: id, CustomerID: uuid.New(), DriverID: driver, Status: "COMPLETED", CompletedAt: &done}
		if _, err := svc.Rate(ctx, b.parties[id].CustomerID, id, false, stars, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := p.avg["DRIVER"+driver.String()]; got != 4.33 {
		t.Fatalf("average: %v", got)
	}
}
