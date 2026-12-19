// Package queue provides the PostgreSQL-backed persistent job queue. Restarts
// do not lose work; state transitions are transactional and use row locking.
package queue

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"factcheck/internal/storage"
)

// LeaseDuration is how long a worker holds a claimed job before it is
// considered stale and recoverable by another worker.
const LeaseDuration = 5 * time.Minute

var ErrEmpty = errors.New("queue empty")

// Queue wraps the persistent job state.
type Queue struct {
	db *sql.DB
}

func New(db *sql.DB) *Queue { return &Queue{db: db} }

// Claim atomically claims the next queued job (FOR UPDATE SKIP LOCKED).
// Returns ErrEmpty when no job is available.
func (q *Queue) Claim(ctx context.Context, now time.Time) (*storage.Analysis, error) {
	a, err := storage.ClaimNextQueued(ctx, q.db, LeaseDuration, now)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, ErrEmpty
	}
	return a, err
}

// RecoverStale requeues running jobs whose lease expired (worker startup).
func (q *Queue) RecoverStale(ctx context.Context, now time.Time) (int64, error) {
	return storage.RecoverStaleRunning(ctx, q.db, now)
}
