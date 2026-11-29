package service

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// UserSummary is a user in the staff search results.
type UserSummary struct {
	UserID   uuid.UUID
	FullName string // empty until the user saves their name
	Account  AccountView
}

// UserDetail is a user's overview for staff.
type UserDetail struct {
	UserSummary
	Facts repository.UserFacts
}

// Users finds users by exact phone number through the blind index, or by part of the name
// (ADM-11). Results show phone hints only.
func (a *Admin) Users(ctx context.Context, query string, limit int, cursor string) ([]UserSummary, string, error) {
	query = strings.TrimSpace(query)
	if e164.MatchString(query) {
		id, found, err := a.deps.Accounts.UserByPhone(ctx, query)
		if err != nil || !found {
			return []UserSummary{}, "", err
		}
		u, err := a.User(ctx, id)
		if p, ok := problem.As(err); ok && p.Status == 404 {
			return []UserSummary{}, "", nil
		}
		if err != nil {
			return nil, "", err
		}
		return []UserSummary{u.UserSummary}, "", nil
	}
	if utf8.RuneCountInString(query) < 2 {
		return nil, "", problem.Validation(problem.FieldError{Field: "query", Code: "length", Message: "Enter a phone number (+94…) or at least 2 letters of a name."})
	}
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	rows, err := a.repo.UsersByName(ctx, query, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.CreatedAt.UnixNano(), 10) + "|" + last.UserID.String()))
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.UserID
	}
	accounts, err := a.deps.Accounts.Accounts(ctx, ids)
	if err != nil {
		return nil, "", err
	}
	out := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		if acc, ok := accounts[r.UserID]; ok {
			out = append(out, UserSummary{UserID: r.UserID, FullName: r.FullName, Account: acc})
		}
	}
	return out, next, nil
}

// User returns a user's overview: the account from identity, the profile facts once they exist.
func (a *Admin) User(ctx context.Context, userID uuid.UUID) (UserDetail, error) {
	accounts, err := a.deps.Accounts.Accounts(ctx, []uuid.UUID{userID})
	if err != nil {
		return UserDetail{}, err
	}
	acc, ok := accounts[userID]
	if !ok {
		return UserDetail{}, problem.NotFound()
	}
	facts, err := a.repo.UserFacts(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		facts, err = repository.UserFacts{CashAllowed: true}, nil
	}
	if err != nil {
		return UserDetail{}, err
	}
	return UserDetail{UserSummary: UserSummary{UserID: userID, FullName: facts.FullName, Account: acc}, Facts: facts}, nil
}

// SuspendUser suspends an account: identity revokes every session, so the refresh token fails,
// a driver's open shift is closed (ADM-07), and requests with an earlier access token are
// refused. Staff can't suspend themselves.
func (a *Admin) SuspendUser(ctx context.Context, userID uuid.UUID, reason string) (UserDetail, error) {
	reason, err := checkReason(reason)
	if err != nil {
		return UserDetail{}, err
	}
	me, err := staffID(ctx)
	if err != nil {
		return UserDetail{}, err
	}
	if me == userID {
		return UserDetail{}, problem.InvalidState("You can't suspend your own account.")
	}
	return a.userDecision(ctx, userID, "user.suspend", reason, "ACTIVE", "SUSPENDED", func(ctx context.Context) error {
		if err := a.deps.Accounts.Suspend(ctx, userID, reason); err != nil {
			return err
		}
		if a.shifts == nil {
			return nil
		}
		return a.shifts.TakeOffline(ctx, userID, "SUSPENDED")
	})
}

// ReactivateUser makes a suspended account active again; the user signs in afresh.
func (a *Admin) ReactivateUser(ctx context.Context, userID uuid.UUID, reason string) (UserDetail, error) {
	reason, err := checkReason(reason)
	if err != nil {
		return UserDetail{}, err
	}
	return a.userDecision(ctx, userID, "user.reactivate", reason, "SUSPENDED", "ACTIVE", func(ctx context.Context) error {
		return a.deps.Accounts.Reactivate(ctx, userID)
	})
}

// userDecision runs an account change and its audit entry in one transaction.
func (a *Admin) userDecision(ctx context.Context, userID uuid.UUID, action, reason, from, to string, change func(ctx context.Context) error) (UserDetail, error) {
	err := a.tx.InTx(ctx, func(ctx context.Context) error {
		if err := change(ctx); err != nil {
			return err
		}
		return a.deps.Audit.Record(ctx, audit.Entry{Action: action, TargetType: "user", TargetID: userID.String(), Reason: &reason,
			Before: map[string]string{"status": from}, After: map[string]string{"status": to}})
	})
	switch {
	case errors.Is(err, ErrNoAccount):
		return UserDetail{}, problem.NotFound()
	case errors.Is(err, ErrAccountStatus):
		return UserDetail{}, problem.InvalidState("This account isn't " + strings.ToLower(from) + ".")
	case err != nil:
		return UserDetail{}, err
	}
	return a.User(ctx, userID)
}
