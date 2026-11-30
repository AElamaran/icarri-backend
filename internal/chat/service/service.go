// Package service holds the chat module's business rules (docs/specs/shared/chat.md): a booking's
// customer and driver message each other from confirmation until 24 hours after the booking ends;
// a resend never duplicates; only participants read or write.
package service

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/chat/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/trips"
)

// CloseAfter is how long after a booking ends its conversation stays open (CHAT-04).
const CloseAfter = 24 * time.Hour

// KeepMessages is how long messages are kept (docs/database/README.md).
const KeepMessages = 180 * 24 * time.Hour

const (
	contextBooking = "BOOKING"
	maxBody        = 2000
	defaultLimit   = 30
	maxLimit       = 100
	removedBody    = "This message was removed."
)

// Repository is the storage the service needs.
type Repository interface {
	Open(ctx context.Context, contextType string, contextID uuid.UUID, members []repository.Member) (uuid.UUID, error)
	SetClosesAt(ctx context.Context, contextType string, contextIDs []uuid.UUID, at time.Time) error
	ConversationIDs(ctx context.Context, contextType string, contextIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error)
	Conversations(ctx context.Context, userID uuid.UUID, after *repository.Cursor, limit int) ([]repository.Conversation, error)
	Membership(ctx context.Context, conversationID, userID uuid.UUID) (repository.Membership, error)
	Messages(ctx context.Context, conversationID uuid.UUID, p repository.Page) ([]repository.Message, error)
	AddMessage(ctx context.Context, n repository.NewMessage) (repository.Message, error)
	MessageByClientID(ctx context.Context, conversationID, clientID uuid.UUID) (repository.Message, error)
	MarkRead(ctx context.Context, conversationID, userID uuid.UUID, upTo int64) (bool, error)
	CloseDue(ctx context.Context, now time.Time, limit int) (int64, error)
	PurgeMessages(ctx context.Context, before time.Time, limit int) (int64, error)
	Anonymise(ctx context.Context, userID uuid.UUID) error
}

// Bookings is what chat needs from the trips module.
type Bookings interface {
	BookingChats(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]trips.BookingChat, error)
}

// Service is the chat module's business logic.
type Service struct {
	tx       db.Transactor
	repo     Repository
	bookings Bookings
	log      *slog.Logger
	now      func() time.Time
}

// New returns the service.
func New(tx db.Transactor, repo Repository, bookings Bookings, log *slog.Logger) *Service {
	return &Service{tx: tx, repo: repo, bookings: bookings, log: log, now: time.Now}
}

// OpenBookingChat opens a confirmed booking's conversation between its customer and driver
// (CHAT-01); it does nothing if one exists. It joins the caller's transaction.
func (s *Service) OpenBookingChat(ctx context.Context, bookingID, customerID, driverID uuid.UUID) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error {
		_, err := s.repo.Open(ctx, contextBooking, bookingID, []repository.Member{
			{UserID: customerID, Role: "CUSTOMER"}, {UserID: driverID, Role: "DRIVER"},
		})
		return err
	})
}

// EndBookingChats closes the bookings' conversations 24 hours after they ended (CHAT-04).
func (s *Service) EndBookingChats(ctx context.Context, bookingIDs []uuid.UUID, endedAt time.Time) error {
	if len(bookingIDs) == 0 {
		return nil
	}
	return s.tx.InTx(ctx, func(ctx context.Context) error {
		return s.repo.SetClosesAt(ctx, contextBooking, bookingIDs, endedAt.Add(CloseAfter))
	})
}

// BookingConversations maps bookings to their conversations.
func (s *Service) BookingConversations(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	return s.repo.ConversationIDs(ctx, contextBooking, bookingIDs)
}

// Message is a message as one participant sees it.
type Message struct {
	ID              int64
	Sender          string // ME, OTHER or SYSTEM
	Kind            string // TEXT or SYSTEM
	Body            string
	ClientMessageID *uuid.UUID // only on the reader's own messages
	SentAt          time.Time
}

func view(m repository.Message, me uuid.UUID) Message {
	out := Message{ID: m.ID, Sender: "OTHER", Kind: m.Kind, Body: m.Body, SentAt: m.CreatedAt}
	switch {
	case m.SenderID == nil:
		out.Sender = "SYSTEM"
	case *m.SenderID == me:
		out.Sender = "ME"
		id := m.ClientMessageID
		out.ClientMessageID = &id
	}
	if m.Redacted {
		out.Body = removedBody
	}
	return out
}

// Conversation is one of the user's conversations.
type Conversation struct {
	ID            uuid.UUID
	ContextType   string
	ContextID     uuid.UUID
	Ref           *string
	Title         *string
	OtherName     string
	OtherInitials string
	OtherRole     string // CUSTOMER or DRIVER
	Status        string // OPEN or CLOSED
	ClosesAt      *time.Time
	Last          *Message
	Unread        int
}

// closed says whether a conversation is read-only: closed by the job, or past its closing time
// (checked on read until the job runs).
func (s *Service) closed(status string, closesAt *time.Time) bool {
	return status == "CLOSED" || (closesAt != nil && !s.now().Before(*closesAt))
}

// Conversations lists the user's conversations, latest activity first (CHAT-01).
func (s *Service) Conversations(ctx context.Context, userID uuid.UUID, limit int, cursor string) ([]Conversation, string, error) {
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	n := pageSize(limit)
	rows, err := s.repo.Conversations(ctx, userID, after, n+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > n {
		rows = rows[:n]
		next = encodeCursor(rows[n-1].ActiveAt, rows[n-1].ID)
	}
	var bookingIDs []uuid.UUID
	for _, c := range rows {
		if c.ContextType == contextBooking {
			bookingIDs = append(bookingIDs, c.ContextID)
		}
	}
	chats := map[uuid.UUID]trips.BookingChat{}
	if len(bookingIDs) > 0 {
		if chats, err = s.bookings.BookingChats(ctx, bookingIDs); err != nil {
			return nil, "", err
		}
	}
	out := make([]Conversation, len(rows))
	for i, c := range rows {
		out[i] = s.conversation(c, chats, userID)
	}
	return out, next, nil
}

func (s *Service) conversation(c repository.Conversation, chats map[uuid.UUID]trips.BookingChat, me uuid.UUID) Conversation {
	out := Conversation{ID: c.ID, ContextType: c.ContextType, ContextID: c.ContextID, Status: "OPEN", ClosesAt: c.ClosesAt, Unread: c.Unread}
	if s.closed(c.Status, c.ClosesAt) {
		out.Status = "CLOSED"
	}
	if c.Last != nil {
		m := view(*c.Last, me)
		out.Last = &m
	}
	out.OtherRole = "DRIVER"
	if c.OtherRole != nil {
		out.OtherRole = *c.OtherRole
	} else if c.MyRole == "DRIVER" {
		out.OtherRole = "CUSTOMER"
	}
	if b, ok := chats[c.ContextID]; ok && c.ContextType == contextBooking {
		out.Ref, out.Title = &b.Ref, &b.Title
		out.OtherName, out.OtherInitials = b.DriverName, b.DriverInitials
		if out.OtherRole == "CUSTOMER" {
			out.OtherName, out.OtherInitials = b.CustomerName, b.CustomerInitials
		}
	}
	if strings.TrimSpace(out.OtherName) == "" {
		out.OtherName, out.OtherInitials = "Icarri user", "IU"
	}
	return out
}

// member returns the user's place in the conversation; 404 when they aren't in it (CHAT-03).
func (s *Service) member(ctx context.Context, conversationID, userID uuid.UUID) (repository.Membership, error) {
	m, err := s.repo.Membership(ctx, conversationID, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return m, problem.NotFound()
	}
	return m, err
}

// Messages returns a page of the conversation: the newest messages, those before beforeID
// (newest first), or only those after afterID (oldest first) for polling (CHAT-05). hasMore
// says another page follows in the same direction.
func (s *Service) Messages(ctx context.Context, userID, conversationID uuid.UUID, beforeID, afterID *int64, limit int) ([]Message, bool, error) {
	if beforeID != nil && afterID != nil {
		return nil, false, problem.Validation(problem.FieldError{Field: "after_id", Code: "exclusive", Message: "Use before_id or after_id, not both."})
	}
	if _, err := s.member(ctx, conversationID, userID); err != nil {
		return nil, false, err
	}
	n := pageSize(limit)
	rows, err := s.repo.Messages(ctx, conversationID, repository.Page{BeforeID: beforeID, AfterID: afterID, Limit: n + 1})
	if err != nil {
		return nil, false, err
	}
	more := len(rows) > n
	if more {
		rows = rows[:n]
	}
	out := make([]Message, len(rows))
	for i, m := range rows {
		out[i] = view(m, userID)
	}
	return out, more, nil
}

var reused = problem.Conflict(problem.CodeConflict, "This client_message_id was already used for another message.")

// Send posts a text message. A resend with the same client_message_id returns the stored message
// (CHAT-02); a closed conversation is 409 invalid_state (CHAT-04); 1 to 2,000 characters (CHAT-06).
func (s *Service) Send(ctx context.Context, userID, conversationID, clientID uuid.UUID, body string) (Message, error) {
	body = strings.TrimSpace(body)
	if n := utf8.RuneCountInString(body); n == 0 || n > maxBody {
		return Message{}, problem.Validation(problem.FieldError{Field: "body", Code: "length", Message: "Write 1 to 2,000 characters."})
	}
	var stored repository.Message
	created := false
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		m, err := s.member(ctx, conversationID, userID)
		if err != nil {
			return err
		}
		resent := func() error {
			prev, err := s.repo.MessageByClientID(ctx, conversationID, clientID)
			if err != nil {
				return err
			}
			if prev.SenderID == nil || *prev.SenderID != userID || prev.Body != body {
				return reused
			}
			stored = prev
			return nil
		}
		switch err := resent(); {
		case err == nil:
			return nil
		case !errors.Is(err, repository.ErrNotFound):
			return err
		}
		if s.closed(m.Status, m.ClosesAt) {
			return problem.InvalidState("This chat has closed. Contact support if you still need help with this ride.")
		}
		stored, err = s.repo.AddMessage(ctx, repository.NewMessage{ConversationID: conversationID, SenderID: userID, Body: body, ClientMessageID: clientID})
		if errors.Is(err, repository.ErrDuplicate) {
			return resent() // sent twice at once
		}
		created = err == nil
		return err
	})
	if err != nil {
		return Message{}, err
	}
	if f := Flags(body); created && len(f) > 0 {
		// Contact details are allowed but noted for moderation, by id only: the text stays out of logs.
		s.log.InfoContext(ctx, "chat message flagged for moderation", "conversation_id", conversationID, "message_id", stored.ID, "flags", f)
	}
	return view(stored, userID), nil
}

// MarkRead marks the conversation read up to a message; the read position never moves back. A
// message from another conversation is 422.
func (s *Service) MarkRead(ctx context.Context, userID, conversationID uuid.UUID, upTo int64) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error {
		if _, err := s.member(ctx, conversationID, userID); err != nil {
			return err
		}
		found, err := s.repo.MarkRead(ctx, conversationID, userID, upTo)
		if err != nil {
			return err
		}
		if !found {
			return problem.Validation(problem.FieldError{Field: "up_to_message_id", Code: "unknown", Message: "Choose a message from this chat."})
		}
		return nil
	})
}

var (
	phonePattern = regexp.MustCompile(`\+?\d(?:[\s-]?\d){8,}`)
	emailPattern = regexp.MustCompile(`[^\s@]+@[^\s@]+\.[^\s@]+`)
	linkPattern  = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+|\b[a-z0-9-]+\.(?:com|lk|net|org|me|io|app)\b`)
)

// Flags names the contact details a message contains (phone, email, link), for moderation.
func Flags(body string) []string {
	var out []string
	if phonePattern.MatchString(body) {
		out = append(out, "phone")
	}
	if emailPattern.MatchString(body) {
		out = append(out, "email")
	}
	if linkPattern.MatchString(emailPattern.ReplaceAllString(body, "")) {
		out = append(out, "link")
	}
	return out
}

func pageSize(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	return min(limit, maxLimit)
}

var badCursor = problem.Validation(problem.FieldError{Field: "cursor", Code: "format", Message: "Start again from the first page."})

func encodeCursor(at time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(at.UnixNano(), 10) + "|" + id.String()))
}

func decodeCursor(s string) (*repository.Cursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	at, id, ok := strings.Cut(string(raw), "|")
	if err != nil || !ok {
		return nil, badCursor
	}
	nanos, err := strconv.ParseInt(at, 10, 64)
	u, uerr := uuid.Parse(id)
	if err != nil || uerr != nil {
		return nil, badCursor
	}
	return &repository.Cursor{At: time.Unix(0, nanos).UTC(), ID: u}, nil
}

// CloseDue is the chat.close job: conversations past their closing time become CLOSED (JOB-06)
// and messages older than 180 days are deleted, a batch per run.
func (s *Service) CloseDue(ctx context.Context) error {
	now := s.now()
	return s.tx.InTx(ctx, func(ctx context.Context) error {
		if _, err := s.repo.CloseDue(ctx, now, 500); err != nil {
			return err
		}
		_, err := s.repo.PurgeMessages(ctx, now.Add(-KeepMessages), 1000)
		return err
	})
}

// Anonymise removes the text of every message the user sent.
func (s *Service) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.repo.Anonymise(ctx, userID) })
}
