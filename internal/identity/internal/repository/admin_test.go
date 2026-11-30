package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// TestStaffQueriesAgainstPostgres runs the staff account queries on a real database as
// msr_core_app: accounts with roles, session state, suspension and revoking every session.
func TestStaffQueriesAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := reqctx.WithActorKind(context.Background(), "STAFF")
	in := func(fn func(ctx context.Context) error) {
		t.Helper()
		if err := tx.InTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}

	userID, sessionID, otherSession := uuid.New(), uuid.New(), uuid.New()
	in(func(ctx context.Context) error {
		if err := repo.CreateUser(ctx, repository.NewUser{ID: userID, PhoneEnc: []byte{1}, PhoneBidx: []byte("bidx-staff"), PhoneHint: "+94 77 ••• 0701", Language: "en"}); err != nil {
			return err
		}
		for _, role := range []string{"DRIVER", "CUSTOMER"} {
			if err := repo.GrantRole(ctx, userID, role); err != nil {
				return err
			}
		}
		for _, id := range []uuid.UUID{sessionID, otherSession} {
			if err := repo.CreateSession(ctx, repository.Session{ID: id, UserID: userID, App: "MOBILE_APP", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				return err
			}
			if err := repo.CreateRefreshToken(ctx, uuid.New(), id, []byte("hash-"+id.String()), time.Now().Add(time.Hour)); err != nil {
				return err
			}
		}
		return repo.RecordSignIn(ctx, userID)
	})

	users, err := repo.StaffUsers(ctx, []uuid.UUID{userID, uuid.New()})
	if err != nil || len(users) != 1 {
		t.Fatalf("staff users: %+v %v", users, err)
	}
	if u := users[0]; u.Status != "ACTIVE" || len(u.Roles) != 2 || u.Roles[0] != "CUSTOMER" || u.LastLoginAt == nil || u.CreatedAt.IsZero() || u.PhoneHint == "" {
		t.Fatalf("staff user: %+v", u)
	}

	if status, open, err := repo.SessionState(ctx, userID, sessionID); err != nil || status != "ACTIVE" || !open {
		t.Fatalf("open session: %s %v %v", status, open, err)
	}
	if _, open, err := repo.SessionState(ctx, userID, uuid.New()); err != nil || open {
		t.Fatalf("unknown session: %v %v", open, err)
	}
	if _, _, err := repo.SessionState(ctx, uuid.New(), sessionID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown user: %v", err)
	}

	// Suspension is guarded by the expected status and ends every session and refresh token.
	reason := "Fraud report"
	in(func(ctx context.Context) error {
		if err := repo.SetUserStatus(ctx, userID, "ACTIVE", "SUSPENDED", &reason); err != nil {
			return err
		}
		return repo.RevokeUserSessions(ctx, userID, "USER_SUSPENDED")
	})
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		return repo.SetUserStatus(ctx, userID, "ACTIVE", "SUSPENDED", &reason)
	}); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("suspend twice: %v", err)
	}
	if users, _ := repo.StaffUsers(ctx, []uuid.UUID{userID}); users[0].Status != "SUSPENDED" || users[0].SuspendedReason == nil || *users[0].SuspendedReason != reason {
		t.Fatalf("suspended: %+v", users[0])
	}
	for _, id := range []uuid.UUID{sessionID, otherSession} {
		if _, open, _ := repo.SessionState(ctx, userID, id); open {
			t.Fatalf("session %s still open", id)
		}
		if tok, err := repo.RefreshTokenByHash(ctx, []byte("hash-"+id.String())); err != nil || !tok.Revoked || !tok.SessionRevoked {
			t.Fatalf("refresh token of %s: %+v %v", id, tok, err)
		}
	}
	var reasons int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM identity.sessions WHERE user_id = $1 AND revoke_reason = 'USER_SUSPENDED'`, userID).Scan(&reasons); err != nil || reasons != 2 {
		t.Fatalf("revoke reasons: %d %v", reasons, err)
	}

	in(func(ctx context.Context) error { return repo.SetUserStatus(ctx, userID, "SUSPENDED", "ACTIVE", nil) })
	if status, err := repo.UserStatus(ctx, userID); err != nil || status != "ACTIVE" {
		t.Fatalf("reactivated: %s %v", status, err)
	}
	if users, _ := repo.StaffUsers(ctx, []uuid.UUID{userID}); users[0].SuspendedReason != nil {
		t.Fatalf("reason kept after reactivation: %+v", users[0])
	}
}

// TestDeletionRequestsAgainstPostgres records a deletion request and cancels it on sign-in.
func TestDeletionRequestsAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	user := uuid.New()
	err := tx.InTx(ctx, func(ctx context.Context) error {
		if err := repo.CreateUser(ctx, repository.NewUser{ID: user, PhoneEnc: []byte{1}, PhoneBidx: []byte("bidx-delete"), PhoneHint: "+94 77 ••• 0801", Language: "en"}); err != nil {
			return err
		}
		if err := repo.SetUserStatus(ctx, user, "ACTIVE", "PENDING_DELETION", nil); err != nil {
			return err
		}
		return repo.CreateDeletionRequest(ctx, user, time.Now().Add(30*24*time.Hour))
	})
	if err != nil {
		t.Fatal(err)
	}
	status := func() string {
		var s string
		if err := pool.QueryRow(ctx, `SELECT status FROM identity.data_subject_requests WHERE user_id = $1 AND request_type = 'DELETE'`, user).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := status(); s != "RECEIVED" {
		t.Fatalf("request: %s", s)
	}
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		if err := repo.RecordSignIn(ctx, user); err != nil {
			return err
		}
		return repo.CancelDeletionRequests(ctx, user)
	}); err != nil {
		t.Fatal(err)
	}
	if s := status(); s != "REJECTED" {
		t.Fatalf("after signing in: %s", s)
	}
	if st, _ := repo.UserStatus(ctx, user); st != "ACTIVE" {
		t.Fatalf("user: %s", st)
	}
}

// TestAnonymiseAgainstPostgres: a due deletion request is found, the account loses its sign-in
// identifiers within the table's constraints, and the request is completed.
func TestAnonymiseAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	user := uuid.New()
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		if err := repo.CreateUser(ctx, repository.NewUser{ID: user, PhoneEnc: []byte{1}, PhoneBidx: []byte("bidx-anonymise"), PhoneHint: "+94 77 ••• 0802", Language: "en"}); err != nil {
			return err
		}
		if err := repo.SetUserStatus(ctx, user, "ACTIVE", "PENDING_DELETION", nil); err != nil {
			return err
		}
		return repo.CreateDeletionRequest(ctx, user, time.Now().Add(-time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	var request uuid.UUID
	due, err := repo.DueDeletions(ctx, time.Now(), 1000)
	for _, d := range due {
		if d.UserID == user {
			request = d.RequestID
		}
	}
	if err != nil || request == uuid.Nil {
		t.Fatalf("due: %+v %v", due, err)
	}
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		if err := repo.AnonymiseUser(ctx, user); err != nil {
			return err
		}
		return repo.CompleteDeletion(ctx, request)
	}); err != nil {
		t.Fatal(err)
	}
	var status string
	var hint *string
	var bidx []byte
	if err := pool.QueryRow(ctx, `SELECT status, phone_hint, phone_bidx FROM identity.users WHERE id = $1`, user).Scan(&status, &hint, &bidx); err != nil ||
		status != "ANONYMISED" || hint != nil || bidx != nil {
		t.Fatalf("user: %s %v %v %v", status, hint, bidx, err)
	}
	if err := tx.InTx(ctx, func(ctx context.Context) error { return repo.AnonymiseUser(ctx, user) }); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("twice: %v", err)
	}
	if after, _ := repo.DueDeletions(ctx, time.Now(), 1000); len(after) != len(due)-1 {
		t.Fatalf("still due: %+v", after)
	}
	// The number is free for a new account.
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		return repo.CreateUser(ctx, repository.NewUser{ID: uuid.New(), PhoneEnc: []byte{1}, PhoneBidx: []byte("bidx-anonymise"), PhoneHint: "+94 77 ••• 0802", Language: "en"})
	}); err != nil {
		t.Fatalf("sign up again: %v", err)
	}
}
