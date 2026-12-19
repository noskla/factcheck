package auth

import (
	"context"
	"fmt"
	"time"

	"factcheck/internal/storage"
)

// Charge consumes one unit of the caller's daily quota atomically. Unlimited
// roles (unlimited, admin) are never charged. Anonymous callers are charged
// against BOTH the IP and the browser-ID counter inside one transaction; the
// charge is rolled back when either counter would exceed the limit, so
// rejected attempts consume nothing. Registered callers use a single
// per-user counter.
func (s *Service) Charge(ctx context.Context, c Caller) (Decision, error) {
	limit := c.Role.DailyLimit()
	day, resetAt := dayWindow(s.Clock.Now())
	if limit == 0 {
		return Decision{Allowed: true, Limit: 0, ResetAt: resetAt}, nil
	}
	if c.Anonymous() {
		return s.chargeAnonymous(ctx, c, limit, day, resetAt)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Decision{}, fmt.Errorf("quota tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	count, err := storage.IncrementQuota(ctx, tx, "user", c.UserID.String(), day)
	if err != nil {
		return Decision{}, err
	}
	if count > limit {
		// Rollback: the exceeded attempt consumes nothing.
		return Decision{Allowed: false, Limit: limit, Used: count - 1, ResetAt: resetAt}, nil
	}
	if err := tx.Commit(); err != nil {
		return Decision{}, fmt.Errorf("quota commit: %w", err)
	}
	return Decision{Allowed: true, Limit: limit, Used: count, ResetAt: resetAt}, nil
}

// chargeAnonymous charges the dual IP+browser counters in one transaction.
func (s *Service) chargeAnonymous(ctx context.Context, c Caller, limit int, day, resetAt time.Time) (Decision, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Decision{}, fmt.Errorf("quota tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ipCount, err := storage.IncrementQuota(ctx, tx, "ip", c.IPHash, day)
	if err != nil {
		return Decision{}, err
	}
	browserCount := 0
	if c.BrowserHash != "" {
		browserCount, err = storage.IncrementQuota(ctx, tx, "browser", c.BrowserHash, day)
		if err != nil {
			return Decision{}, err
		}
	}
	worst := ipCount
	if browserCount > worst {
		worst = browserCount
	}
	if ipCount > limit || (c.BrowserHash != "" && browserCount > limit) {
		// Rollback: the exceeded attempt consumes nothing on either counter.
		return Decision{Allowed: false, Limit: limit, Used: worst - 1, ResetAt: resetAt}, nil
	}
	if err := tx.Commit(); err != nil {
		return Decision{}, fmt.Errorf("quota commit: %w", err)
	}
	return Decision{Allowed: true, Limit: limit, Used: worst, ResetAt: resetAt}, nil
}

// Usage reads today's quota consumption without charging (for /api/auth/me
// and limit displays).
func (s *Service) Usage(ctx context.Context, c Caller) (used, limit int, resetAt time.Time, err error) {
	limit = c.Role.DailyLimit()
	day, resetAt := dayWindow(s.Clock.Now())
	if limit == 0 {
		return 0, 0, resetAt, nil
	}
	if c.Anonymous() {
		ipCount, err := storage.GetQuotaCount(ctx, s.DB, "ip", c.IPHash, day)
		if err != nil {
			return 0, 0, time.Time{}, err
		}
		browserCount := 0
		if c.BrowserHash != "" {
			browserCount, err = storage.GetQuotaCount(ctx, s.DB, "browser", c.BrowserHash, day)
			if err != nil {
				return 0, 0, time.Time{}, err
			}
		}
		if browserCount > ipCount {
			ipCount = browserCount
		}
		return ipCount, limit, resetAt, nil
	}
	count, err := storage.GetQuotaCount(ctx, s.DB, "user", c.UserID.String(), day)
	if err != nil {
		return 0, 0, time.Time{}, err
	}
	return count, limit, resetAt, nil
}
