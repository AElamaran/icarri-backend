package uploads

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisTickets keeps tickets in Redis, shared by every API instance.
type RedisTickets struct{ client *redis.Client }

// NewRedisTickets returns Tickets backed by Redis.
func NewRedisTickets(c *redis.Client) *RedisTickets { return &RedisTickets{client: c} }

func (r *RedisTickets) Put(ctx context.Context, id string, value []byte, ttl time.Duration) error {
	return r.client.Set(ctx, "upload:"+id, value, ttl).Err()
}

// Take reads and deletes the ticket atomically (GETDEL), so it can be claimed only once.
func (r *RedisTickets) Take(ctx context.Context, id string) ([]byte, error) {
	b, err := r.client.GetDel(ctx, "upload:"+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return b, err
}

// MemoryTickets keeps tickets in process (tests and single-instance tools).
type MemoryTickets struct {
	mu  sync.Mutex
	m   map[string]memTicket
	Now func() time.Time
}

type memTicket struct {
	value []byte
	until time.Time
}

// NewMemoryTickets returns empty in-process Tickets.
func NewMemoryTickets() *MemoryTickets {
	return &MemoryTickets{m: map[string]memTicket{}, Now: time.Now}
}

func (m *MemoryTickets) Put(_ context.Context, id string, value []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m[id] = memTicket{value: value, until: m.Now().Add(ttl)}
	return nil
}

func (m *MemoryTickets) Take(_ context.Context, id string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.m[id]
	delete(m.m, id)
	if !ok || !m.Now().Before(t.until) {
		return nil, nil
	}
	return t.value, nil
}
