package repository_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// TestRepositoryAgainstPostgres runs every profile query on a real database as msr_core_app.
func TestRepositoryAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	ctx := context.Background()
	userID := uuid.New()

	err := db.Pool{Pool: pool}.InTx(ctx, func(ctx context.Context) error {
		if _, err := repo.Names(ctx, userID); !errors.Is(err, repository.ErrNotFound) {
			t.Fatalf("no profile yet: %v", err)
		}
		if err := repo.CreateProfile(ctx, userID, repository.Names{FullName: "Ishan Fernando"}); err != nil {
			return err
		}
		preferred := "Ishan"
		if err := repo.UpdateNames(ctx, userID, nil, true, &preferred); err != nil {
			return err
		}
		n, err := repo.Names(ctx, userID)
		if err != nil || n.FullName != "Ishan Fernando" || n.PreferredName == nil || *n.PreferredName != "Ishan" {
			t.Fatalf("names: %+v %v", n, err)
		}
		if err := repo.UpdateNames(ctx, userID, nil, true, nil); err != nil {
			return err
		}
		if n, _ := repo.Names(ctx, userID); n.PreferredName != nil {
			t.Fatal("preferred name not cleared")
		}

		c, err := repo.Customer(ctx, userID)
		if err != nil || c.RatingAvg != nil || c.RatingCount != 0 {
			t.Fatalf("customer: %+v %v", c, err)
		}
		if _, err := repo.Driver(ctx, userID); !errors.Is(err, repository.ErrNotFound) {
			t.Fatalf("no driver yet: %v", err)
		}
		if err := repo.CreateDriver(ctx, userID, "INDIVIDUAL", nil); err != nil {
			return err
		}
		d, err := repo.Driver(ctx, userID)
		if err != nil || d.Status != "ONBOARDING" || d.OperatorKind != "INDIVIDUAL" {
			t.Fatalf("driver: %+v %v", d, err)
		}
		if ok, err := repo.IDVerified(ctx, userID); err != nil || ok {
			t.Fatalf("id verified: %v %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
