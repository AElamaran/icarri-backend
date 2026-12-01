// Package repository is the chat module's database access: conversations, their participants and
// messages. Only the chat module can import it. Every query is parameterised (ADR 0007). The
// database lets only participants post (composite foreign key), stores a resend once (unique
// client_message_id per conversation) and keeps bodies between 1 and 2,000 characters.
package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Errors the service acts on.
var (
	ErrNotFound  = errors.New("chat: not found")
	ErrDuplicate = errors.New("chat: client_message_id already used")
)

// Repository implements the chat service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// Member is a participant of a conversation.
type Member struct {
	UserID uuid.UUID
	Role   string // CUSTOMER, DRIVER or SUPPORT
}

// Open creates the conversation of a booking or ride request with its participants, or returns
// the one that exists (adding any missing participant).
func (r *Repository) Open(ctx context.Context, contextType string, contextID uuid.UUID, members []Member) (uuid.UUID, error) {
	q := db.Q(ctx, r.pool)
	var id uuid.UUID
	err := q.QueryRow(ctx, `
		INSERT INTO chat.conversations (context_type, context_id) VALUES ($1, $2)
		ON CONFLICT (context_type, context_id) DO NOTHING
		RETURNING id`, contextType, contextID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = q.QueryRow(ctx, `SELECT id FROM chat.conversations WHERE context_type = $1 AND context_id = $2`, contextType, contextID).Scan(&id)
	}
	if err != nil {
		return uuid.Nil, err
	}
	users, roles := make([]uuid.UUID, len(members)), make([]string, len(members))
	for i, m := range members {
		users[i], roles[i] = m.UserID, m.Role
	}
	_, err = q.Exec(ctx, `
		INSERT INTO chat.conversation_participants (conversation_id, user_id, participant_role)
		SELECT $1, u, r FROM unnest($2::uuid[], $3::text[]) AS m (u, r)
		ON CONFLICT (conversation_id, user_id) DO NOTHING`, id, users, roles)
	return id, err
}

// SetClosesAt sets when the open conversations of these contexts close, unless already set.
func (r *Repository) SetClosesAt(ctx context.Context, contextType string, contextIDs []uuid.UUID, at time.Time) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE chat.conversations SET closes_at = $3
		 WHERE context_type = $1 AND context_id = ANY($2) AND status = 'OPEN' AND closes_at IS NULL`, contextType, contextIDs, at)
	return err
}

// ConversationIDs maps contexts to their conversations; contexts without one are left out.
func (r *Repository) ConversationIDs(ctx context.Context, contextType string, contextIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT context_id, id FROM chat.conversations WHERE context_type = $1 AND context_id = ANY($2)`, contextType, contextIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]uuid.UUID{}
	for rows.Next() {
		var ctxID, id uuid.UUID
		if err := rows.Scan(&ctxID, &id); err != nil {
			return nil, err
		}
		out[ctxID] = id
	}
	return out, rows.Err()
}

// Message is one chat message.
type Message struct {
	ID              int64
	ConversationID  uuid.UUID
	SenderID        *uuid.UUID // nil for SYSTEM messages
	Kind            string     // TEXT, SYSTEM or LOCATION
	Body            string
	ClientMessageID uuid.UUID
	Redacted        bool
	CreatedAt       time.Time
}

// Conversation is one of a user's conversations: their place in it, the other party, the latest
// message and how many messages from others they haven't read.
type Conversation struct {
	ID          uuid.UUID
	ContextType string
	ContextID   uuid.UUID
	Status      string
	ClosesAt    *time.Time
	MyRole      string
	OtherID     *uuid.UUID // the first other customer or driver
	OtherRole   *string
	Last        *Message
	Unread      int
	ActiveAt    time.Time // the latest message, or when the conversation opened
}

// Cursor is a keyset position in a user's conversation list.
type Cursor struct {
	At time.Time
	ID uuid.UUID
}

// Conversations returns the user's conversations, latest activity first, after the cursor.
func (r *Repository) Conversations(ctx context.Context, userID uuid.UUID, after *Cursor, limit int) ([]Conversation, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.At, &after.ID
	}
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT c.id, c.context_type, c.context_id, c.status, c.closes_at, p.participant_role,
		       o.user_id, o.participant_role,
		       m.id, m.sender_user_id, m.kind, m.body, m.client_message_id, m.redacted_at IS NOT NULL, m.created_at,
		       coalesce(m.created_at, c.created_at) AS active_at,
		       (SELECT count(*) FROM chat.messages u
		         WHERE u.conversation_id = c.id AND u.id > coalesce(p.last_read_message_id, 0)
		           AND u.sender_user_id IS DISTINCT FROM p.user_id)::int
		  FROM chat.conversation_participants p
		  JOIN chat.conversations c ON c.id = p.conversation_id
		  LEFT JOIN LATERAL (SELECT x.user_id, x.participant_role FROM chat.conversation_participants x
		                      WHERE x.conversation_id = c.id AND x.user_id <> p.user_id AND x.participant_role IN ('CUSTOMER', 'DRIVER')
		                      ORDER BY x.created_at, x.user_id LIMIT 1) o ON true
		  LEFT JOIN LATERAL (SELECT y.id, y.sender_user_id, y.kind, y.body, y.client_message_id, y.redacted_at, y.created_at
		                      FROM chat.messages y WHERE y.conversation_id = c.id ORDER BY y.id DESC LIMIT 1) m ON true
		 WHERE p.user_id = $1
		   AND ($2::timestamptz IS NULL OR (coalesce(m.created_at, c.created_at), c.id) < ($2, $3::uuid))
		 ORDER BY active_at DESC, c.id DESC
		 LIMIT $4`, userID, at, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Conversation, error) {
		var c Conversation
		var mID *int64
		var mSender, mClient *uuid.UUID
		var mKind, mBody *string
		var mRedacted bool
		var mAt *time.Time
		err := row.Scan(&c.ID, &c.ContextType, &c.ContextID, &c.Status, &c.ClosesAt, &c.MyRole, &c.OtherID, &c.OtherRole,
			&mID, &mSender, &mKind, &mBody, &mClient, &mRedacted, &mAt, &c.ActiveAt, &c.Unread)
		if err == nil && mID != nil {
			c.Last = &Message{ID: *mID, ConversationID: c.ID, SenderID: mSender, Kind: *mKind, Body: *mBody,
				ClientMessageID: *mClient, Redacted: mRedacted, CreatedAt: *mAt}
		}
		return c, err
	})
}

// Membership is a user's place in a conversation, with the conversation's state.
type Membership struct {
	Role     string
	LastRead *int64
	Status   string
	ClosesAt *time.Time
}

// Membership returns the user's place in the conversation, or ErrNotFound when they aren't in it.
func (r *Repository) Membership(ctx context.Context, conversationID, userID uuid.UUID) (Membership, error) {
	var m Membership
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT p.participant_role, p.last_read_message_id, c.status, c.closes_at
		  FROM chat.conversation_participants p JOIN chat.conversations c ON c.id = p.conversation_id
		 WHERE p.conversation_id = $1 AND p.user_id = $2`, conversationID, userID).Scan(&m.Role, &m.LastRead, &m.Status, &m.ClosesAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Membership{}, ErrNotFound
	}
	return m, err
}

// Page picks messages: older than BeforeID (newest first), newer than AfterID (oldest first), or
// the newest.
type Page struct {
	BeforeID *int64
	AfterID  *int64
	Limit    int
}

const messageColumns = `id, conversation_id, sender_user_id, kind, body, client_message_id, redacted_at IS NOT NULL, created_at`

func scanMessage(row pgx.Row) (Message, error) {
	var m Message
	err := row.Scan(&m.ID, &m.ConversationID, &m.SenderID, &m.Kind, &m.Body, &m.ClientMessageID, &m.Redacted, &m.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	return m, err
}

// Messages returns a page of the conversation's messages.
func (r *Repository) Messages(ctx context.Context, conversationID uuid.UUID, p Page) ([]Message, error) {
	var rows pgx.Rows
	var err error
	if p.AfterID != nil {
		rows, err = db.Q(ctx, r.pool).Query(ctx, `SELECT `+messageColumns+` FROM chat.messages
			 WHERE conversation_id = $1 AND id > $2 ORDER BY id LIMIT $3`, conversationID, *p.AfterID, p.Limit)
	} else {
		rows, err = db.Q(ctx, r.pool).Query(ctx, `SELECT `+messageColumns+` FROM chat.messages
			 WHERE conversation_id = $1 AND ($2::bigint IS NULL OR id < $2) ORDER BY id DESC LIMIT $3`, conversationID, p.BeforeID, p.Limit)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Message, error) { return scanMessage(row) })
}

// NewMessage is a message to store.
type NewMessage struct {
	ConversationID  uuid.UUID
	SenderID        uuid.UUID
	Body            string
	ClientMessageID uuid.UUID
}

// AddMessage stores a TEXT message; ErrDuplicate when the client_message_id was used already.
func (r *Repository) AddMessage(ctx context.Context, n NewMessage) (Message, error) {
	m, err := scanMessage(db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO chat.messages (conversation_id, sender_user_id, kind, body, client_message_id)
		VALUES ($1, $2, 'TEXT', $3, $4)
		ON CONFLICT (conversation_id, client_message_id) DO NOTHING
		RETURNING `+messageColumns, n.ConversationID, n.SenderID, n.Body, n.ClientMessageID))
	if errors.Is(err, ErrNotFound) {
		return Message{}, ErrDuplicate
	}
	return m, err
}

// MessageByClientID returns the message stored with the client_message_id, or ErrNotFound.
func (r *Repository) MessageByClientID(ctx context.Context, conversationID, clientID uuid.UUID) (Message, error) {
	return scanMessage(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+messageColumns+` FROM chat.messages
		 WHERE conversation_id = $1 AND client_message_id = $2`, conversationID, clientID))
}

// MarkRead moves the user's read position forward to a message of the conversation (never back).
// It reports false when the conversation has no such message.
func (r *Repository) MarkRead(ctx context.Context, conversationID, userID uuid.UUID, upTo int64) (bool, error) {
	var found bool
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		WITH msg AS (SELECT 1 FROM chat.messages WHERE conversation_id = $1 AND id = $3),
		     upd AS (UPDATE chat.conversation_participants SET last_read_message_id = $3
		              WHERE conversation_id = $1 AND user_id = $2 AND EXISTS (SELECT 1 FROM msg)
		                AND (last_read_message_id IS NULL OR last_read_message_id < $3)
		             RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM msg)`, conversationID, userID, upTo).Scan(&found)
	return found, err
}

// CloseDue closes open conversations whose closing time has come, up to limit, and reports how many.
func (r *Repository) CloseDue(ctx context.Context, now time.Time, limit int) (int64, error) {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE chat.conversations SET status = 'CLOSED', closed_at = $1
		 WHERE id IN (SELECT id FROM chat.conversations WHERE status = 'OPEN' AND closes_at <= $1 ORDER BY closes_at LIMIT $2)`, now, limit)
	return tag.RowsAffected(), err
}

// PurgeMessages deletes messages sent before the time, up to limit, and reports how many.
func (r *Repository) PurgeMessages(ctx context.Context, before time.Time, limit int) (int64, error) {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		DELETE FROM chat.messages WHERE id IN (SELECT id FROM chat.messages WHERE created_at < $1 ORDER BY id LIMIT $2)`, before, limit)
	return tag.RowsAffected(), err
}

// Anonymise removes the text of every message the user sent.
func (r *Repository) Anonymise(ctx context.Context, userID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE chat.messages SET body = 'This message was removed.', redacted_at = now(), redaction_reason = 'ACCOUNT_DELETED'
		 WHERE sender_user_id = $1 AND redacted_at IS NULL`, userID)
	return err
}
