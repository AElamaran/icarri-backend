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

// TestExtrasAgainstPostgres runs the saved address and emergency contact queries on a real
// database as msr_core_app, with the unique indexes the service relies on.
func TestExtrasAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	user, stranger := uuid.New(), uuid.New()
	in := func(fn func(ctx context.Context) error) error { return tx.InTx(ctx, fn) }
	if err := repo.LockProfile(ctx, user); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no profile yet: %v", err)
	}
	if err := in(func(ctx context.Context) error {
		return repo.CreateProfile(ctx, user, repository.Names{FullName: "Ishan Fernando"})
	}); err != nil {
		t.Fatal(err)
	}
	s := func(v string) *string { return &v }
	f := func(v float64) *float64 { return &v }
	address := func(kind string, label *string, def bool) (uuid.UUID, error) {
		var id uuid.UUID
		err := in(func(ctx context.Context) error {
			if err := repo.LockProfile(ctx, user); err != nil {
				return err
			}
			if def {
				if err := repo.ClearDefaultAddress(ctx, user); err != nil {
					return err
				}
			}
			var err error
			id, err = repo.CreateAddress(ctx, user, repository.AddressFields{Kind: &kind, Label: label, Text: s("12 Flower Road"), Lat: f(6.91), Lng: f(79.86), Default: &def})
			return err
		})
		return id, err
	}
	home, err := address("HOME", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := address("HOME", nil, false); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("second home: %v", err)
	}
	gym, err := address("OTHER", s("Gym"), true)
	if err != nil {
		t.Fatal(err)
	}
	list, err := repo.Addresses(ctx, user)
	if err != nil || len(list) != 2 || list[0].ID != gym || !list[0].Default || list[1].Default || list[1].Lat < 6.9 {
		t.Fatalf("addresses: %+v %v", list, err)
	}
	unknown := int32(999999)
	if err := in(func(ctx context.Context) error {
		return repo.UpdateAddress(ctx, user, home, repository.AddressFields{SetPlace: true, PlaceID: &unknown})
	}); !errors.Is(err, repository.ErrNoPlace) {
		t.Fatalf("unknown place: %v", err)
	}
	if err := in(func(ctx context.Context) error {
		return repo.UpdateAddress(ctx, user, home, repository.AddressFields{SetLabel: true, Label: s("Home sweet home"), Lat: f(6.92), Lng: f(79.87)})
	}); err != nil {
		t.Fatal(err)
	}
	if a, err := repo.Address(ctx, user, home); err != nil || a.Label == nil || a.Lat < 6.915 {
		t.Fatalf("edited: %+v %v", a, err)
	}
	if err := in(func(ctx context.Context) error {
		return repo.UpdateAddress(ctx, user, gym, repository.AddressFields{SetLabel: true})
	}); err == nil {
		t.Fatal("an OTHER address lost its name")
	}
	if err := repo.UpdateAddress(ctx, stranger, home, repository.AddressFields{Text: s("Mine")}); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("someone else's: %v", err)
	}
	if gone, err := repo.DeleteAddress(ctx, stranger, home); err != nil || gone {
		t.Fatalf("someone else's delete: %v %v", gone, err)
	}
	if gone, err := repo.DeleteAddress(ctx, user, home); err != nil || !gone {
		t.Fatalf("delete: %v %v", gone, err)
	}

	contact := func(name, bidx string, primary bool) (repository.Contact, error) {
		var c repository.Contact
		err := in(func(ctx context.Context) error {
			if primary {
				if err := repo.ClearPrimaryContact(ctx, user); err != nil {
					return err
				}
			}
			var err error
			c, err = repo.CreateContact(ctx, repository.NewContact{UserID: user, FullName: name, PhoneEnc: []byte("enc"), PhoneBidx: []byte(bidx),
				PhoneHint: "+94 71 ••• 8890", Primary: primary})
			return err
		})
		return c, err
	}
	first, err := contact("Dilani", "bidx-1", true)
	if err != nil || !first.Primary {
		t.Fatalf("first: %+v %v", first, err)
	}
	if _, err := contact("Again", "bidx-1", false); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("same number: %v", err)
	}
	second, err := contact("Kamal", "bidx-2", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := contact("Ruwan", "bidx-3", false); err != nil {
		t.Fatal(err)
	}
	if err := in(func(ctx context.Context) error {
		gone, err := repo.DeleteContact(ctx, user, second.ID)
		if !gone && err == nil {
			t.Error("not deleted")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cs, err := repo.Contacts(ctx, user)
	if err != nil || len(cs) != 2 || cs[0].ID != first.ID || !cs[0].Primary || cs[1].Primary {
		t.Fatalf("the oldest becomes primary: %+v %v", cs, err)
	}
}
