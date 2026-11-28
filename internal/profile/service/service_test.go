package service

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/profile/service/servicetest"
)

// fakeAccounts stands in for the identity module.
type fakeAccounts struct {
	accounts map[uuid.UUID]*identity.Account
}

func (f *fakeAccounts) Account(_ context.Context, id uuid.UUID) (identity.Account, error) {
	a, ok := f.accounts[id]
	if !ok {
		return identity.Account{}, identity.ErrNoAccount
	}
	return *a, nil
}

func (f *fakeAccounts) UpdateContact(_ context.Context, id uuid.UUID, c identity.Contact) error {
	a := f.accounts[id]
	if c.Language != nil {
		a.Language = *c.Language
	}
	if c.SetEmail {
		hint := "set"
		a.EmailHint = &hint
	}
	return nil
}

func (f *fakeAccounts) GrantRole(_ context.Context, id uuid.UUID, role string) error {
	f.accounts[id].Roles = append(f.accounts[id].Roles, role)
	return nil
}

type fixture struct {
	svc      *Service
	repo     *servicetest.Repository
	accounts *fakeAccounts
}

func newFixture(roles ...string) (*fixture, uuid.UUID) {
	id := uuid.New()
	acc := &fakeAccounts{accounts: map[uuid.UUID]*identity.Account{
		id: {UserID: id, Status: "ACTIVE", PhoneHint: "+94 77 ••• 4567", Language: "en", Roles: roles},
	}}
	repo := servicetest.NewRepository()
	return &fixture{svc: New(db.NoTx{}, repo, acc), repo: repo, accounts: acc}, id
}

func ptr(s string) *string { return &s }

func TestNewUserHasNoProfileYet(t *testing.T) {
	f, id := newFixture("CUSTOMER")
	me, err := f.svc.Me(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if me.ProfileComplete || me.FullName != nil || me.DisplayName != "+94 77 ••• 4567" || me.Initials != "" || !me.CustomerMode || me.Driver != nil {
		t.Fatalf("got %+v", me)
	}
}

// PROF-10: the first save must include the name, and completes the profile.
func TestPROF10_FirstSaveNeedsTheName(t *testing.T) {
	f, id := newFixture("CUSTOMER")
	ctx := context.Background()
	_, err := f.svc.Update(ctx, id, Update{Language: ptr("si")})
	if p, ok := problem.As(err); !ok || p.Status != 422 || p.Errors[0].Field != "full_name" {
		t.Fatalf("want 422 on full_name, got %v", err)
	}
	me, err := f.svc.Update(ctx, id, Update{FullName: ptr("  Ishan Fernando "), Language: ptr("si")})
	if err != nil {
		t.Fatal(err)
	}
	if !me.ProfileComplete || *me.FullName != "Ishan Fernando" || me.DisplayName != "Ishan Fernando" || me.Initials != "IF" || me.Language != "si" || me.Customer == nil {
		t.Fatalf("got %+v", me)
	}
}

// PROF-04: names must be 2 to 120 characters.
func TestPROF04_NameLength(t *testing.T) {
	f, id := newFixture("CUSTOMER")
	_, err := f.svc.Update(context.Background(), id, Update{FullName: ptr("I")})
	if p, ok := problem.As(err); !ok || p.Status != 422 {
		t.Fatalf("got %v", err)
	}
}

func TestPreferredNameIsShownAndCanBeCleared(t *testing.T) {
	f, id := newFixture("CUSTOMER")
	ctx := context.Background()
	if _, err := f.svc.Update(ctx, id, Update{FullName: ptr("Ishan Fernando")}); err != nil {
		t.Fatal(err)
	}
	me, _ := f.svc.Update(ctx, id, Update{SetPreferredName: true, PreferredName: ptr("Ishan")})
	if me.DisplayName != "Ishan" {
		t.Fatalf("display %q", me.DisplayName)
	}
	me, _ = f.svc.Update(ctx, id, Update{SetPreferredName: true})
	if me.DisplayName != "Ishan Fernando" || me.PreferredName != nil {
		t.Fatalf("after clearing: %+v", me)
	}
}

// PROF-12: a user who signed up as a driver gets a driver profile when the name is saved.
func TestPROF12_DriverProfileOnCompletion(t *testing.T) {
	f, id := newFixture("CUSTOMER", "DRIVER")
	ctx := context.Background()
	before, _ := f.svc.Me(ctx, id)
	if before.Driver == nil || before.Driver.Status != "ONBOARDING" {
		t.Fatalf("driver mode before completion: %+v", before.Driver)
	}
	if _, err := f.svc.Update(ctx, id, Update{FullName: ptr("Nimal Perera")}); err != nil {
		t.Fatal(err)
	}
	if d, ok := f.repo.Drivers[id]; !ok || d.Status != "ONBOARDING" {
		t.Fatalf("driver profile not created: %+v", d)
	}
}

// PROF-05: a customer can apply once, after completing the profile.
func TestPROF05_DriverApplication(t *testing.T) {
	f, id := newFixture("CUSTOMER")
	ctx := context.Background()
	_, err := f.svc.ApplyAsDriver(ctx, id, "INDIVIDUAL", nil)
	if p, ok := problem.As(err); !ok || p.Code != problem.CodeProfileIncomplete {
		t.Fatalf("before name: %v", err)
	}
	_, _ = f.svc.Update(ctx, id, Update{FullName: ptr("Ishan Fernando")})
	me, err := f.svc.ApplyAsDriver(ctx, id, "INDIVIDUAL", nil)
	if err != nil || me.Driver == nil || me.Driver.Status != "ONBOARDING" || !slices.Contains(me.Roles, "DRIVER") {
		t.Fatalf("apply: %+v %v", me, err)
	}
	_, err = f.svc.ApplyAsDriver(ctx, id, "INDIVIDUAL", nil)
	if p, ok := problem.As(err); !ok || p.Status != 409 {
		t.Fatalf("second application: %v", err)
	}
}

func TestBusinessDriversNeedABusinessName(t *testing.T) {
	f, id := newFixture("CUSTOMER")
	_, _ = f.svc.Update(context.Background(), id, Update{FullName: ptr("Lanka Travels Owner")})
	_, err := f.svc.ApplyAsDriver(context.Background(), id, "BUSINESS", nil)
	if p, ok := problem.As(err); !ok || p.Status != 422 {
		t.Fatalf("got %v", err)
	}
}

func TestStaffRolesAreNotShownToApps(t *testing.T) {
	f, id := newFixture("CUSTOMER", "ADMIN")
	me, _ := f.svc.Me(context.Background(), id)
	if !slices.Equal(me.Roles, []string{"CUSTOMER"}) {
		t.Fatalf("roles %v", me.Roles)
	}
}

func TestInitials(t *testing.T) {
	for in, want := range map[string]string{"Ishan Fernando": "IF", "nimal": "N", "Ishara D.": "ID", "A B C": "AB", "  ": ""} {
		if got := initials(in); got != want {
			t.Errorf("initials(%q) = %q, want %q", in, got, want)
		}
	}
}
