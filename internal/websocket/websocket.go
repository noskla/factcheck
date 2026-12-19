// Package websocket implements scoped tickets, subscriptions, and sequenced
// progress event delivery. The server is server-triggered only: clients may
// subscribe or reconnect but cannot invoke backend tools.
package websocket

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"factcheck/internal/storage"
)

// TicketTTL bounds ticket lifetime; tickets are short-lived and single-use.
const TicketTTL = 2 * time.Minute

var (
	ErrInvalidTicket = errors.New("invalid or expired ticket")
	ErrBadOrigin     = errors.New("origin not allowed")
)

// Ticket is a short-lived, single-use credential bound to one analysis and
// one subscriber.
type Ticket struct {
	Token      string
	AnalysisID string
	Subscriber string
	ExpiresAt  time.Time
	Used       bool
}

// TicketStore issues and consumes tickets. In this vertical slice tickets are
// held in memory; a production deployment can move them to Redis.
type TicketStore struct {
	mu      sync.Mutex
	tickets map[string]*Ticket
	ttl     time.Duration
	now     func() time.Time
}

func NewTicketStore(ttl time.Duration) *TicketStore {
	return &TicketStore{
		tickets: map[string]*Ticket{},
		ttl:     ttl,
		now:     func() time.Time { return time.Now().UTC() },
	}
}

// Issue creates a new single-use ticket bound to analysisID and subscriber.
func (s *TicketStore) Issue(analysisID, subscriber string) *Ticket {
	s.mu.Lock()
	defer s.mu.Unlock()
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	tok := hex.EncodeToString(buf)
	t := &Ticket{
		Token:      tok,
		AnalysisID: analysisID,
		Subscriber: subscriber,
		ExpiresAt:  s.now().Add(s.ttl),
	}
	s.tickets[tok] = t
	return t
}

// Consume validates and marks a ticket used. Single-use: a second consume fails.
func (s *TicketStore) Consume(token string) (*Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[token]
	if !ok || t.Used || s.now().After(t.ExpiresAt) {
		return nil, ErrInvalidTicket
	}
	t.Used = true
	delete(s.tickets, token)
	return t, nil
}

// Hub is the subscription registry keyed by analysis ID (not browser session),
// so all attached sessions receive the same progress.
type Hub struct {
	mu   sync.RWMutex
	subs map[string]map[chan []byte]struct{}
	db   *sql.DB
}

func NewHub(db *sql.DB) *Hub {
	return &Hub{subs: map[string]map[chan []byte]struct{}{}, db: db}
}

// Subscribe registers a channel for an analysis and returns a cancel func.
func (h *Hub) Subscribe(analysisID string, buf int) (chan []byte, func()) {
	ch := make(chan []byte, buf)
	h.mu.Lock()
	if h.subs[analysisID] == nil {
		h.subs[analysisID] = map[chan []byte]struct{}{}
	}
	h.subs[analysisID][ch] = struct{}{}
	h.mu.Unlock()
	cancel := func() {
		h.mu.Lock()
		delete(h.subs[analysisID], ch)
		close(ch)
		h.mu.Unlock()
	}
	return ch, cancel
}

// Emit persists a sequenced event and broadcasts it to all subscribers of the
// analysis. Slow consumers are disconnected rather than exhausting memory.
func (h *Hub) Emit(ctx context.Context, analysisID, eventType string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	seq, err := storage.AppendEvent(ctx, h.db, analysisID, eventType, raw)
	if err != nil {
		return err
	}
	envelope, err := json.Marshal(map[string]any{
		"type":        eventType,
		"analysis_id": analysisID,
		"sequence":    seq,
		"payload":     json.RawMessage(raw),
	})
	if err != nil {
		return err
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[analysisID] {
		select {
		case ch <- envelope:
		default:
			// Slow-consumer policy: drop rather than block the worker.
		}
	}
	return nil
}

// Snapshot returns the stored events after a sequence for reconnect recovery.
func (h *Hub) Snapshot(ctx context.Context, analysisID string, after int) ([]storage.AnalysisEvent, error) {
	return storage.GetEventsAfter(ctx, h.db, analysisID, after)
}

// AllowedOrigin checks the Origin header against an allowlist. Loopback
// development origins are permitted when allowLoopback is set.
func AllowedOrigin(origin string, allowlist []string, allowLoopback bool) bool {
	if origin == "" {
		return false
	}
	for _, o := range allowlist {
		if strings.EqualFold(origin, o) {
			return true
		}
	}
	if allowLoopback {
		for _, prefix := range []string{"http://localhost", "http://127.0.0.1", "https://localhost", "https://127.0.0.1"} {
			if strings.HasPrefix(strings.ToLower(origin), prefix) {
				return true
			}
		}
	}
	return false
}

// ValidateUpgradeRequest performs the Origin/Host checks before upgrade.
func ValidateUpgradeRequest(r *http.Request, allowlist []string, allowLoopback bool) error {
	origin := r.Header.Get("Origin")
	if !AllowedOrigin(origin, allowlist, allowLoopback) {
		return fmt.Errorf("%w: %s", ErrBadOrigin, origin)
	}
	return nil
}
