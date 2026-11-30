package idempotency

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore keeps keys in platform.idempotency_keys.
type PGStore struct{ pool *pgxpool.Pool }

// NewPGStore returns a Store backed by PostgreSQL.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

func (s *PGStore) Begin(ctx context.Context, k Key, hash []byte, ttl time.Duration) (*Record, error) {
	for attempt := 0; attempt < 2; attempt++ {
		tag, err := s.pool.Exec(ctx, `
			INSERT INTO platform.idempotency_keys (user_id, scope, idem_key, request_hash, expires_at)
			VALUES ($1, $2, $3, $4, now() + make_interval(secs => $5))
			ON CONFLICT (user_id, scope, idem_key) DO NOTHING`,
			k.UserID, k.Scope, k.Value, hash, ttl.Seconds())
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 1 {
			return nil, nil
		}

		var (
			r       Record
			status  string
			code    *int16
			expired bool
		)
		err = s.pool.QueryRow(ctx, `
			SELECT status, request_hash, response_code, response_body, expires_at < now()
			  FROM platform.idempotency_keys
			 WHERE user_id = $1 AND scope = $2 AND idem_key = $3`,
			k.UserID, k.Scope, k.Value).Scan(&status, &r.RequestHash, &code, &r.Body, &expired)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // released between our insert and select: try to claim it again
		}
		if err != nil {
			return nil, err
		}
		if expired {
			if _, err := s.pool.Exec(ctx, `
				DELETE FROM platform.idempotency_keys
				 WHERE user_id = $1 AND scope = $2 AND idem_key = $3 AND expires_at < now()`,
				k.UserID, k.Scope, k.Value); err != nil {
				return nil, err
			}
			continue
		}
		r.InProgress = status == "IN_PROGRESS"
		if code != nil {
			r.Status = int(*code)
		}
		return &r, nil
	}
	return nil, errors.New("idempotency: could not claim key")
}

func (s *PGStore) Complete(ctx context.Context, k Key, status int, body []byte) error {
	var jsonBody any
	if len(body) > 0 {
		jsonBody = string(body)
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE platform.idempotency_keys
		   SET status = 'COMPLETED', response_code = $4, response_body = $5::jsonb
		 WHERE user_id = $1 AND scope = $2 AND idem_key = $3 AND status = 'IN_PROGRESS'`,
		k.UserID, k.Scope, k.Value, status, jsonBody)
	return err
}

func (s *PGStore) Release(ctx context.Context, k Key) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM platform.idempotency_keys
		 WHERE user_id = $1 AND scope = $2 AND idem_key = $3 AND status = 'IN_PROGRESS'`,
		k.UserID, k.Scope, k.Value)
	return err
}

// Purge deletes expired keys, up to limit, and reports how many (the platform.purge job).
func (s *PGStore) Purge(ctx context.Context, now time.Time, limit int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM platform.idempotency_keys WHERE (user_id, scope, idem_key) IN (
			SELECT user_id, scope, idem_key FROM platform.idempotency_keys WHERE expires_at < $1 LIMIT $2)`, now, limit)
	return tag.RowsAffected(), err
}
