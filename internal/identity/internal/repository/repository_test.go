package repository_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
)

// TestRepositoryAgainstPostgres runs every identity query on a real database as msr_core_app.
func TestRepositoryAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	in := func(fn func(ctx context.Context) error) {
		t.Helper()
		if err := tx.InTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}

	userID, bidx := uuid.New(), []byte("phone-index-ishan")
	in(func(ctx context.Context) error {
		return repo.CreateUser(ctx, repository.NewUser{ID: userID, PhoneEnc: []byte{1, 2, 3}, PhoneBidx: bidx, PhoneHint: "+94 77 ••• 4567", Language: "en"})
	})

	// A second account with the same phone is refused by the unique index.
	err := tx.InTx(ctx, func(ctx context.Context) error {
		return repo.CreateUser(ctx, repository.NewUser{ID: uuid.New(), PhoneEnc: []byte{9}, PhoneBidx: bidx, PhoneHint: "x", Language: "en"})
	})
	if _, dup := db.ConstraintError(err, db.CodeUniqueViolation); !dup {
		t.Fatalf("duplicate phone: %v", err)
	}

	in(func(ctx context.Context) error {
		u, err := repo.UserByPhoneIndex(ctx, bidx)
		if err != nil || u.ID != userID || u.Status != "ACTIVE" || u.PhoneHint != "+94 77 ••• 4567" {
			t.Fatalf("lookup: %+v %v", u, err)
		}
		if _, err := repo.UserByPhoneIndex(ctx, []byte("nobody")); !errors.Is(err, repository.ErrNotFound) {
			t.Fatalf("unknown phone: %v", err)
		}
		for range 2 { // granting twice is harmless
			if err := repo.GrantRole(ctx, userID, "CUSTOMER"); err != nil {
				return err
			}
		}
		roles, err := repo.ActiveRoles(ctx, userID)
		if err != nil || !slices.Equal(roles, []string{"CUSTOMER"}) {
			t.Fatalf("roles: %v %v", roles, err)
		}
		return repo.RecordSignIn(ctx, userID)
	})

	var sessionID uuid.UUID
	in(func(ctx context.Context) error {
		dev := repository.Device{UserID: userID, App: "MOBILE_APP", Platform: "ANDROID", Fingerprint: []byte("install-1")}
		d1, err := repo.UpsertDevice(ctx, dev)
		if err != nil {
			return err
		}
		d2, err := repo.UpsertDevice(ctx, dev)
		if err != nil || d1 != d2 {
			t.Fatalf("same install must be one device: %v %v %v", d1, d2, err)
		}
		sessionID = uuid.New()
		if err := repo.CreateSession(ctx, repository.Session{ID: sessionID, UserID: userID, DeviceID: &d1, App: "MOBILE_APP", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			return err
		}
		return repo.CreateRefreshToken(ctx, uuid.New(), sessionID, []byte("hash-1"), time.Now().Add(time.Hour))
	})

	in(func(ctx context.Context) error {
		rt, err := repo.RefreshTokenByHash(ctx, []byte("hash-1"))
		if err != nil || rt.SessionID != sessionID || rt.UserID != userID || rt.Rotated || rt.Revoked || rt.SessionApp != "MOBILE_APP" || rt.UserStatus != "ACTIVE" {
			t.Fatalf("refresh token: %+v %v", rt, err)
		}
		newID := uuid.New()
		if err := repo.CreateRefreshToken(ctx, newID, sessionID, []byte("hash-2"), time.Now().Add(time.Hour)); err != nil {
			return err
		}
		if err := repo.MarkRotated(ctx, rt.ID, newID); err != nil {
			return err
		}
		if again, _ := repo.RefreshTokenByHash(ctx, []byte("hash-1")); !again.Rotated {
			t.Fatal("rotation not recorded")
		}
		return repo.RevokeSession(ctx, sessionID, "LOGOUT")
	})
	in(func(ctx context.Context) error {
		rt, _ := repo.RefreshTokenByHash(ctx, []byte("hash-2"))
		if !rt.Revoked || !rt.SessionRevoked {
			t.Fatalf("revocation not recorded: %+v", rt)
		}
		return nil
	})

	in(func(ctx context.Context) error {
		email := &repository.Email{Enc: []byte{7}, Bidx: []byte("email-index"), Hint: ptr("ish•••@mail.com")}
		lang := "si"
		if err := repo.UpdateContact(ctx, userID, email, &lang); err != nil {
			return err
		}
		u, _ := repo.UserByID(ctx, userID)
		if u.EmailHint == nil || *u.EmailHint != "ish•••@mail.com" || u.Language != "si" {
			t.Fatalf("contact: %+v", u)
		}
		return nil
	})
}

func TestLegalVersionsAndConsent(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	ctx := context.Background()
	err := db.Pool{Pool: pool}.InTx(ctx, func(ctx context.Context) error {
		userID := uuid.New()
		if err := repo.CreateUser(ctx, repository.NewUser{ID: userID, PhoneEnc: []byte{1}, PhoneBidx: []byte("p"), PhoneHint: "h", Language: "en"}); err != nil {
			return err
		}
		docID := uuid.New()
		if _, err := db.Q(ctx, pool).Exec(ctx, `
			INSERT INTO identity.legal_document_versions (id, doc_type, version, effective_at, content_url, content_sha256)
			VALUES ($1, 'TERMS', '2026-11', now() - interval '1 day', '/legal/terms/2026-11', '\x01')`, docID); err != nil {
			return err
		}
		current, err := repo.CurrentLegalVersions(ctx)
		if err != nil || len(current) != 1 || current[0].ID != docID || current[0].Version != "2026-11" {
			t.Fatalf("current versions: %+v %v", current, err)
		}
		if ok, _ := repo.HasConsented(ctx, userID, docID); ok {
			t.Fatal("no consent yet")
		}
		if err := repo.RecordConsent(ctx, userID, "TERMS", docID, "MOBILE_APP", nil); err != nil {
			return err
		}
		if ok, _ := repo.HasConsented(ctx, userID, docID); !ok {
			t.Fatal("consent not recorded")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func ptr(s string) *string { return &s }
