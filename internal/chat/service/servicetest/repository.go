// Package servicetest provides an in-memory chat repository for tests. Like the database, it lets
// only participants post, stores a client_message_id once per conversation and moves read
// positions only forward.
package servicetest

import (
	"context"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/chat/internal/repository"
)

// Repository is an in-memory chat repository.
type Repository struct {
	mu       sync.Mutex
	Chats    map[uuid.UUID]*Conversation // by id
	messages []repository.Message
	seq      int64
}

// Conversation is a stored conversation; tests may change Status and ClosesAt.
type Conversation struct {
	ID          uuid.UUID
	ContextType string
	ContextID   uuid.UUID
	Status      string
	ClosesAt    *time.Time
	ClosedAt    *time.Time
	CreatedAt   time.Time
	Members     []*Member
}

// Member is a participant with their read position.
type Member struct {
	repository.Member
	LastRead *int64
}

// NewRepository returns an empty repository.
func NewRepository() *Repository { return &Repository{Chats: map[uuid.UUID]*Conversation{}} }

func (r *Repository) byContext(contextType string, contextID uuid.UUID) *Conversation {
	for _, c := range r.Chats {
		if c.ContextType == contextType && c.ContextID == contextID {
			return c
		}
	}
	return nil
}

func (c *Conversation) member(userID uuid.UUID) *Member {
	for _, m := range c.Members {
		if m.UserID == userID {
			return m
		}
	}
	return nil
}

func (r *Repository) Open(_ context.Context, contextType string, contextID uuid.UUID, members []repository.Member) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.byContext(contextType, contextID)
	if c == nil {
		c = &Conversation{ID: uuid.New(), ContextType: contextType, ContextID: contextID, Status: "OPEN", CreatedAt: time.Now()}
		r.Chats[c.ID] = c
	}
	for _, m := range members {
		if c.member(m.UserID) == nil {
			c.Members = append(c.Members, &Member{Member: m})
		}
	}
	return c.ID, nil
}

func (r *Repository) SetClosesAt(_ context.Context, contextType string, contextIDs []uuid.UUID, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range contextIDs {
		if c := r.byContext(contextType, id); c != nil && c.Status == "OPEN" && c.ClosesAt == nil {
			t := at
			c.ClosesAt = &t
		}
	}
	return nil
}

func (r *Repository) ConversationIDs(_ context.Context, contextType string, contextIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[uuid.UUID]uuid.UUID{}
	for _, id := range contextIDs {
		if c := r.byContext(contextType, id); c != nil {
			out[id] = c.ID
		}
	}
	return out, nil
}

func (r *Repository) last(conversationID uuid.UUID) *repository.Message {
	for i := len(r.messages) - 1; i >= 0; i-- {
		if r.messages[i].ConversationID == conversationID {
			m := r.messages[i]
			return &m
		}
	}
	return nil
}

func (r *Repository) Conversations(_ context.Context, userID uuid.UUID, after *repository.Cursor, limit int) ([]repository.Conversation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Conversation
	for _, c := range r.Chats {
		me := c.member(userID)
		if me == nil {
			continue
		}
		row := repository.Conversation{ID: c.ID, ContextType: c.ContextType, ContextID: c.ContextID, Status: c.Status, ClosesAt: c.ClosesAt,
			MyRole: me.Role, Last: r.last(c.ID), ActiveAt: c.CreatedAt}
		for _, m := range c.Members {
			if m.UserID != userID && (m.Role == "CUSTOMER" || m.Role == "DRIVER") {
				id, role := m.UserID, m.Role
				row.OtherID, row.OtherRole = &id, &role
				break
			}
		}
		if row.Last != nil {
			row.ActiveAt = row.Last.CreatedAt
		}
		for _, m := range r.messages {
			if m.ConversationID == c.ID && (me.LastRead == nil || m.ID > *me.LastRead) && (m.SenderID == nil || *m.SenderID != userID) {
				row.Unread++
			}
		}
		if after == nil || row.ActiveAt.Before(after.At) || (row.ActiveAt.Equal(after.At) && uuidLess(row.ID, after.ID)) {
			out = append(out, row)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ActiveAt.Equal(out[j].ActiveAt) {
			return out[i].ActiveAt.After(out[j].ActiveAt)
		}
		return uuidLess(out[j].ID, out[i].ID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func uuidLess(a, b uuid.UUID) bool { return slices.Compare(a[:], b[:]) < 0 }

func (r *Repository) Membership(_ context.Context, conversationID, userID uuid.UUID) (repository.Membership, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.Chats[conversationID]
	if !ok || c.member(userID) == nil {
		return repository.Membership{}, repository.ErrNotFound
	}
	m := c.member(userID)
	return repository.Membership{Role: m.Role, LastRead: m.LastRead, Status: c.Status, ClosesAt: c.ClosesAt}, nil
}

func (r *Repository) Messages(_ context.Context, conversationID uuid.UUID, p repository.Page) ([]repository.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Message
	if p.AfterID != nil {
		for _, m := range r.messages {
			if m.ConversationID == conversationID && m.ID > *p.AfterID && len(out) < p.Limit {
				out = append(out, m)
			}
		}
		return out, nil
	}
	for i := len(r.messages) - 1; i >= 0 && len(out) < p.Limit; i-- {
		m := r.messages[i]
		if m.ConversationID == conversationID && (p.BeforeID == nil || m.ID < *p.BeforeID) {
			out = append(out, m)
		}
	}
	return out, nil
}

func (r *Repository) AddMessage(_ context.Context, n repository.NewMessage) (repository.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.Chats[n.ConversationID]
	if !ok || c.member(n.SenderID) == nil {
		return repository.Message{}, repository.ErrNotFound // the database's composite foreign key
	}
	for _, m := range r.messages {
		if m.ConversationID == n.ConversationID && m.ClientMessageID == n.ClientMessageID {
			return repository.Message{}, repository.ErrDuplicate
		}
	}
	r.seq++
	sender := n.SenderID
	m := repository.Message{ID: r.seq, ConversationID: n.ConversationID, SenderID: &sender, Kind: "TEXT", Body: n.Body,
		ClientMessageID: n.ClientMessageID, CreatedAt: time.Now()}
	r.messages = append(r.messages, m)
	return m, nil
}

func (r *Repository) MessageByClientID(_ context.Context, conversationID, clientID uuid.UUID) (repository.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.messages {
		if m.ConversationID == conversationID && m.ClientMessageID == clientID {
			return m, nil
		}
	}
	return repository.Message{}, repository.ErrNotFound
}

func (r *Repository) MarkRead(_ context.Context, conversationID, userID uuid.UUID, upTo int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	found := slices.ContainsFunc(r.messages, func(m repository.Message) bool { return m.ConversationID == conversationID && m.ID == upTo })
	if !found {
		return false, nil
	}
	if c, ok := r.Chats[conversationID]; ok {
		if m := c.member(userID); m != nil && (m.LastRead == nil || *m.LastRead < upTo) {
			v := upTo
			m.LastRead = &v
		}
	}
	return true, nil
}

// CloseAt moves a conversation's closing time, as if the booking had ended earlier.
func (r *Repository) CloseAt(conversationID uuid.UUID, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.Chats[conversationID]; ok {
		c.ClosesAt = &at
	}
}

func (r *Repository) CloseDue(_ context.Context, now time.Time, limit int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for _, c := range r.Chats {
		if c.Status == "OPEN" && c.ClosesAt != nil && !c.ClosesAt.After(now) && n < int64(limit) {
			at := now
			c.Status, c.ClosedAt = "CLOSED", &at
			n++
		}
	}
	return n, nil
}

func (r *Repository) PurgeMessages(_ context.Context, before time.Time, limit int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.messages[:0]
	var n int64
	for _, m := range r.messages {
		if m.CreatedAt.Before(before) && n < int64(limit) {
			n++
			continue
		}
		kept = append(kept, m)
	}
	r.messages = kept
	return n, nil
}

// Status returns a conversation's stored status and when it closed (tests).
func (r *Repository) Status(conversationID uuid.UUID) (string, *time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.Chats[conversationID]; ok {
		return c.Status, c.ClosedAt
	}
	return "", nil
}

func (r *Repository) Anonymise(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, m := range r.messages {
		if m.SenderID != nil && *m.SenderID == userID && !m.Redacted {
			r.messages[i].Body, r.messages[i].Redacted = "This message was removed.", true
		}
	}
	return nil
}
