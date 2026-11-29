package service

import (
	"cmp"
	"context"
	"encoding/base64"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Names gives people's full names (the profile module), for the audit log's actors.
type Names interface {
	FullName(ctx context.Context, userID uuid.UUID) (string, error)
}

// AuditSource is another database's audit log (the Payments service's, through the wallet module).
type AuditSource interface {
	AuditEntries(ctx context.Context, f audit.Filter, before *audit.Cursor, limit int) ([]audit.Stored, error)
}

// AuditView is an audit entry as staff see it: from either database, with the actor's name.
type AuditView struct {
	audit.Stored
	EntryID   uuid.UUID // stable across both databases: derived from the source and the row id
	ActorName *string
}

// auditNamespace names entry ids: uuid.NewSHA1(auditNamespace, "core:42").
var auditNamespace = uuid.MustParse("4f6a2c1e-8d3b-5a7f-9e2d-1c4b6a8f0e3d")

// source is one audit log; rank orders entries of the same instant (higher first).
type source struct {
	name string
	rank int
	read func(ctx context.Context, f audit.Filter, before *audit.Cursor, limit int) ([]audit.Stored, error)
}

// AuditLog reads the Core API's and the Payments service's audit logs as one, newest first.
type AuditLog struct {
	sources []source
	names   Names
}

// NewAuditLog reads the Core API's log; UseSources adds the others.
func NewAuditLog(core audit.Reader) *AuditLog {
	return &AuditLog{sources: []source{{name: "core", rank: 1, read: core.Read}}}
}

// Use sets the actors' names and the Payments service's log (set after those modules exist).
func (l *AuditLog) Use(names Names, payments AuditSource) {
	l.names = names
	if payments != nil {
		l.sources = append(l.sources, source{name: "payments", rank: 0, read: payments.AuditEntries})
	}
}

// auditCursor is the last entry of a page: its time, source rank and row id.
type auditCursor struct {
	at   time.Time
	rank int
	id   int64
}

func (c auditCursor) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.at.UnixNano(), 10) + "|" + strconv.Itoa(c.rank) + "|" + strconv.FormatInt(c.id, 10)))
}

func parseAuditCursor(s string) (*auditCursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	parts := strings.Split(string(raw), "|")
	if err != nil || len(parts) != 3 {
		return nil, badCursor
	}
	nanos, e1 := strconv.ParseInt(parts[0], 10, 64)
	rank, e2 := strconv.Atoi(parts[1])
	id, e3 := strconv.ParseInt(parts[2], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return nil, badCursor
	}
	return &auditCursor{at: time.Unix(0, nanos), rank: rank, id: id}, nil
}

var badCursor = problem.Validation(problem.FieldError{Field: "cursor", Code: "format", Message: "Start again from the first page."})

// before is where one source continues after the cursor: entries are ordered by time, then
// source rank, then id, all descending.
func (c *auditCursor) before(rank int) *audit.Cursor {
	switch {
	case c == nil:
		return nil
	case rank == c.rank:
		return &audit.Cursor{At: c.at, ID: c.id}
	case rank < c.rank: // this source's entries at the same instant come after the cursor's
		return &audit.Cursor{At: c.at, AtInclusive: true}
	default:
		return &audit.Cursor{At: c.at}
	}
}

type ranked struct {
	audit.Stored
	src source
}

// Entries returns a page of the merged log, newest first. 422 when from is not before to.
func (l *AuditLog) Entries(ctx context.Context, f audit.Filter, limit int, cursor string) ([]AuditView, string, error) {
	if f.From != nil && f.To != nil && !f.From.Before(*f.To) {
		return nil, "", problem.Validation(problem.FieldError{Field: "to", Code: "range", Message: "Choose an end after the start."})
	}
	c, err := parseAuditCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	var all []ranked
	for _, s := range l.sources {
		entries, err := s.read(ctx, f, c.before(s.rank), limit+1)
		if err != nil {
			return nil, "", err
		}
		for _, e := range entries {
			all = append(all, ranked{Stored: e, src: s})
		}
	}
	slices.SortFunc(all, func(a, b ranked) int {
		if d := b.OccurredAt.Compare(a.OccurredAt); d != 0 {
			return d
		}
		if a.src.rank != b.src.rank {
			return b.src.rank - a.src.rank
		}
		return cmp.Compare(b.ID, a.ID)
	})
	next := ""
	if len(all) > limit {
		all = all[:limit]
		last := all[limit-1]
		next = auditCursor{at: last.OccurredAt, rank: last.src.rank, id: last.ID}.String()
	}
	names := map[uuid.UUID]string{}
	out := make([]AuditView, len(all))
	for i, e := range all {
		out[i] = AuditView{Stored: e.Stored, EntryID: uuid.NewSHA1(auditNamespace, []byte(e.src.name+":"+strconv.FormatInt(e.ID, 10)))}
		if e.ActorID == nil || l.names == nil {
			continue
		}
		name, ok := names[*e.ActorID]
		if !ok {
			if name, err = l.names.FullName(ctx, *e.ActorID); err != nil {
				return nil, "", err
			}
			names[*e.ActorID] = name
		}
		if name != "" {
			n := name
			out[i].ActorName = &n
		}
	}
	return out, next, nil
}
