package servicetest

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
)

func (m *Repository) StaffUsers(_ context.Context, ids []uuid.UUID) ([]repository.StaffUser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []repository.StaffUser
	for _, id := range ids {
		u, ok := m.Users[id]
		if !ok {
			continue
		}
		roles := slices.Clone(m.Roles[id])
		slices.Sort(roles)
		if roles == nil {
			roles = []string{}
		}
		out = append(out, repository.StaffUser{User: u.User, Roles: roles, CreatedAt: u.Created, LastLoginAt: u.LastLogin, SuspendedReason: u.SuspendedReason})
	}
	return out, nil
}

func (m *Repository) UserStatus(_ context.Context, id uuid.UUID) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.Users[id]
	if !ok {
		return "", repository.ErrNotFound
	}
	return u.Status, nil
}

func (m *Repository) SetUserStatus(_ context.Context, id uuid.UUID, from, to string, reason *string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.Users[id]
	if !ok || u.Status != from {
		return repository.ErrStale
	}
	u.Status, u.SuspendedReason = to, nil
	if to == "SUSPENDED" {
		u.SuspendedReason = reason
	}
	return nil
}

func (m *Repository) RevokeUserSessions(_ context.Context, userID uuid.UUID, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.Sessions {
		if s.UserID != userID || s.Revoked != "" {
			continue
		}
		s.Revoked = reason
		for _, t := range m.Tokens {
			if t.SessionID == id {
				t.Revoked = true
			}
		}
	}
	return nil
}

func now() *time.Time {
	t := time.Now()
	return &t
}

func (m *Repository) SessionState(_ context.Context, userID, sessionID uuid.UUID) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.Users[userID]
	if !ok {
		return "", false, repository.ErrNotFound
	}
	s, ok := m.Sessions[sessionID]
	return u.Status, ok && s.UserID == userID && s.Revoked == "" && time.Now().Before(s.ExpiresAt), nil
}

// DeletionRequest is a recorded account deletion request (tests read them).
type DeletionRequest struct {
	ID     uuid.UUID
	UserID uuid.UUID
	DueAt  time.Time
	Status string // RECEIVED; REJECTED once the user signed in again; COMPLETED once anonymised
}

func (m *Repository) CreateDeletionRequest(_ context.Context, userID uuid.UUID, dueAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Deletions = append(m.Deletions, DeletionRequest{ID: uuid.New(), UserID: userID, DueAt: dueAt, Status: "RECEIVED"})
	return nil
}

func (m *Repository) CancelDeletionRequests(_ context.Context, userID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.Deletions {
		if m.Deletions[i].UserID == userID && m.Deletions[i].Status == "RECEIVED" {
			m.Deletions[i].Status = "REJECTED"
		}
	}
	return nil
}

func (m *Repository) DueDeletions(_ context.Context, now time.Time, limit int) ([]repository.DueDeletion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []repository.DueDeletion
	for _, d := range m.Deletions {
		if u, ok := m.Users[d.UserID]; ok && d.Status == "RECEIVED" && !d.DueAt.After(now) && u.Status == "PENDING_DELETION" && len(out) < limit {
			out = append(out, repository.DueDeletion{RequestID: d.ID, UserID: d.UserID})
		}
	}
	return out, nil
}

func (m *Repository) AnonymiseUser(_ context.Context, userID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.Users[userID]
	if !ok || u.Status != "PENDING_DELETION" {
		return repository.ErrStale
	}
	for k, id := range m.ByPhone {
		if id == userID {
			delete(m.ByPhone, k)
		}
	}
	u.Status, u.PhoneEnc, u.PhoneHint, u.EmailHint, u.LastLogin = "ANONYMISED", nil, "", nil, nil
	return nil
}

func (m *Repository) CompleteDeletion(_ context.Context, requestID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.Deletions {
		if m.Deletions[i].ID == requestID {
			m.Deletions[i].Status = "COMPLETED"
		}
	}
	return nil
}

// AgeDeletions moves every open deletion request's due time into the past (tests).
func (m *Repository) AgeDeletions() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.Deletions {
		if m.Deletions[i].Status == "RECEIVED" {
			m.Deletions[i].DueAt = time.Now().Add(-time.Minute)
		}
	}
}
