// Package auth implements user accounts, server-side sessions, TOTP
// two-factor authentication, recovery codes, and daily analysis quotas.
//
// Security invariants (see docs/adr/0006):
//   - Passwords are argon2id-hashed; hashes never leave the server.
//   - Session/pending/recovery tokens are stored only as SHA-256 hashes.
//   - TOTP secrets are encrypted at rest with AES-256-GCM keyed by
//     AUTH_SECRET_KEY; IP addresses and browser IDs are stored only as
//     HMAC-SHA256 hashes keyed by the same secret.
//   - No credential-shaped value is ever logged.
//   - Login responses are uniform: no account-existence oracle.
package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"factcheck/internal/storage"
)

// Role is an account role. RoleAnonymous is not stored; it is the identity of
// unauthenticated requests.
type Role string

const (
	RoleAnonymous Role = "anonymous"
	RoleNormal    Role = "normal"
	RoleUnlimited Role = "unlimited"
	RoleAdmin     Role = "admin"
)

// ValidRole reports whether a stored role string is one of the account roles.
func ValidRole(r string) bool {
	return r == string(RoleNormal) || r == string(RoleUnlimited) || r == string(RoleAdmin)
}

// DailyLimit returns the per-UTC-day analysis quota for a role; 0 means
// unlimited.
func (r Role) DailyLimit() int {
	switch r {
	case RoleAnonymous:
		return AnonymousDailyLimit
	case RoleNormal:
		return NormalDailyLimit
	default:
		return 0
	}
}

const (
	// AnonymousDailyLimit is the unauthenticated per-UTC-day quota, counted
	// against both the IP and the browser-ID counter.
	AnonymousDailyLimit = 3
	// NormalDailyLimit is the registered normal-user per-UTC-day quota.
	NormalDailyLimit = 30
	// SessionTTL is the absolute session lifetime.
	SessionTTL = 30 * 24 * time.Hour
	// PendingLoginTTL bounds a half-completed 2FA login.
	PendingLoginTTL = 5 * time.Minute
	// MaxTOTPAttempts bounds code attempts per pending login.
	MaxTOTPAttempts = 5
	// RecoveryCodeCount is how many single-use codes enrollment returns.
	RecoveryCodeCount = 10
)

// Caller is the resolved identity of one request.
type Caller struct {
	UserID      *uuid.UUID // nil for anonymous requests
	Role        Role
	ScopeKey    string // WebSocket ticket scope: "u:<id>" or "a:<browserHash>"
	IPHash      string // anonymous quota subject (HMAC of IP)
	BrowserHash string // anonymous quota subject (HMAC of browser cookie); "" when absent
}

// Anonymous reports whether the caller is unauthenticated.
func (c Caller) Anonymous() bool { return c.UserID == nil }

// AnonymousCaller builds the identity of an unauthenticated request from the
// HMAC-hashed IP and browser cookie values.
func AnonymousCaller(ipHash, browserHash string) Caller {
	c := Caller{Role: RoleAnonymous, IPHash: ipHash, BrowserHash: browserHash}
	if browserHash != "" {
		c.ScopeKey = "a:" + browserHash
	} else {
		c.ScopeKey = "a:ip:" + ipHash
	}
	return c
}

// UserCaller builds the identity of an authenticated request.
func UserCaller(u *storage.User) Caller {
	id := u.ID
	return Caller{
		UserID:   &id,
		Role:     Role(u.Role),
		ScopeKey: "u:" + u.ID.String(),
	}
}

// Decision is the outcome of charging one quota unit.
type Decision struct {
	Allowed bool
	Limit   int       // daily limit; 0 = unlimited
	Used    int       // consumed today (including this charge when allowed)
	ResetAt time.Time // next UTC midnight
}

// Clock supplies the current time.
type Clock interface{ Now() time.Time }

// RealClock reads the system clock in UTC.
type RealClock struct{}

// Now implements Clock.
func (RealClock) Now() time.Time { return time.Now().UTC() }

// Sentinel errors. Login-related errors are deliberately uniform so responses
// never reveal whether an account exists.
var (
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrEmailTaken         = errors.New("an account with this email already exists")
	ErrInvalidEmail       = errors.New("invalid email address")
	ErrWeakPassword       = errors.New("password does not meet the policy")
	ErrTooManyAttempts    = errors.New("too many attempts; try again later")
	ErrPendingExpired     = errors.New("login session expired; sign in again")
	ErrTOTPRequired       = errors.New("two-factor authentication is required")
	ErrTOTPNotEnabled     = errors.New("two-factor authentication is not enabled")
	ErrInvalidRole        = errors.New("invalid role")
	ErrAdminTOTPRequired  = errors.New("admin accounts must enable two-factor authentication")
)

// Service implements accounts, sessions, 2FA, and quotas.
type Service struct {
	DB     *sql.DB
	Clock  Clock
	Logger *slog.Logger

	key []byte // AUTH_SECRET_KEY: AES-GCM key + HMAC key, 32 bytes

	// dummyHash equalizes login timing when the account does not exist.
	dummyHash string

	mu       sync.Mutex
	pending  map[string]*pendingLogin // SHA-256(token) → pending 2FA login
	ipWindow map[string][]time.Time   // IP hash → recent auth attempt times
	failures map[string][]time.Time   // account key → recent failed login times
}

// pendingLogin is a half-completed login waiting for a second factor.
type pendingLogin struct {
	UserID    uuid.UUID
	ExpiresAt time.Time
	Attempts  int
}

// NewService builds the auth service. key must be exactly 32 bytes
// (AUTH_SECRET_KEY, base64-decoded by the caller).
func NewService(db *sql.DB, clock Clock, key []byte, logger *slog.Logger) (*Service, error) {
	if len(key) != 32 {
		return nil, errors.New("auth: AUTH_SECRET_KEY must decode to exactly 32 bytes")
	}
	if clock == nil {
		clock = RealClock{}
	}
	dummyInput, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("auth: dummy hash input: %w", err)
	}
	dummyHash, err := HashPassword(dummyInput)
	if err != nil {
		return nil, fmt.Errorf("auth: dummy hash: %w", err)
	}
	return &Service{
		DB:        db,
		Clock:     clock,
		Logger:    logger,
		key:       key,
		dummyHash: dummyHash,
		pending:   map[string]*pendingLogin{},
		ipWindow:  map[string][]time.Time{},
		failures:  map[string][]time.Time{},
	}, nil
}

// dayWindow returns the UTC day start and the next UTC midnight for a time.
func dayWindow(t time.Time) (day time.Time, resetAt time.Time) {
	u := t.UTC()
	day = time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	return day, day.Add(24 * time.Hour)
}
