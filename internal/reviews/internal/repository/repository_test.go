package repository_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/reviews/internal/repository"
)

// TestRepositoryAgainstPostgres runs every reviews query on a real database as msr_core_app.
func TestRepositoryAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	driver := uuid.New()
	rate := func(booking, rater uuid.UUID, stars int) (repository.Rating, error) {
		var r repository.Rating
		err := tx.InTx(ctx, func(ctx context.Context) error {
			var err error
			r, err = repo.CreateRating(ctx, repository.Rating{BookingID: booking, RaterID: rater, RateeID: driver, RateeRole: "DRIVER", Stars: stars})
			return err
		})
		return r, err
	}
	first, second := uuid.New(), uuid.New()
	customer := uuid.New()
	r, err := rate(first, customer, 5)
	if err != nil || r.Stars != 5 || r.CreatedAt.IsZero() {
		t.Fatalf("rate: %+v %v", r, err)
	}
	if _, err := rate(first, customer, 4); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("twice: %v", err)
	}
	if _, err := rate(second, uuid.New(), 4); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.Rating(ctx, first, customer); err != nil || got.ID != r.ID {
		t.Fatalf("my rating: %v", err)
	}
	if _, err := repo.Rating(ctx, second, customer); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no rating: %v", err)
	}
	avg, n, err := repo.Average(ctx, driver, "DRIVER")
	if err != nil || n != 2 || avg == nil || *avg != 4.5 {
		t.Fatalf("average: %v %d %v", avg, n, err)
	}
	if avg, n, _ := repo.Average(ctx, driver, "CUSTOMER"); avg != nil || n != 0 {
		t.Fatalf("no customer ratings: %v %d", avg, n)
	}
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		return repo.Emit(ctx, "rating", r.ID, "rating.created", map[string]any{"rating_id": r.ID})
	}); err != nil {
		t.Fatal(err)
	}
}
