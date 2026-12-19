package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// DBTX is satisfied by both *sql.DB and *sql.Tx so quota charging can run
// inside a transaction.
type DBTX interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// User is one registered account. PasswordHash is a PHC-format argon2id
// string; TOTPSecret is the AES-GCM encrypted base32 secret (nil when TOTP
// was never set up). Neither is ever serialized to clients.
type User struct {
	ID           uuid.UUID
	Email        string
	PasswordHash string
	Role         string
	TOTPSecret   []byte
	TOTPEnabled  bool
	DisabledAt   *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

const userColumns = `id, email, password_hash, role, totp_secret, totp_enabled, disabled_at, created_at, updated_at`

func scanUser(row *sql.Row) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.TOTPSecret,
		&u.TOTPEnabled, &u.DisabledAt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// CreateUser inserts one account. Email uniqueness is enforced by the
// lower(email) unique index; callers map unique violations to a conflict.
func CreateUser(ctx context.Context, db DBTX, u *User) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO users (id, email, password_hash, role, totp_secret, totp_enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, now(), now())`,
		u.ID, u.Email, u.PasswordHash, u.Role, u.TOTPSecret, u.TOTPEnabled)
	if err != nil {
		return fmt.Errorf("create user: %w", err)
	}
	return nil
}

// GetUserByEmail finds an account case-insensitively.
func GetUserByEmail(ctx context.Context, db DBTX, email string) (*User, error) {
	row := db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE lower(email) = lower($1)`, email)
	return scanUser(row)
}

// GetUserByID finds an account by ID.
func GetUserByID(ctx context.Context, db DBTX, id uuid.UUID) (*User, error) {
	row := db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = $1`, id)
	return scanUser(row)
}

// UpdateUserTOTP stores the encrypted secret and enabled flag.
func UpdateUserTOTP(ctx context.Context, db DBTX, id uuid.UUID, secret []byte, enabled bool) error {
	_, err := db.ExecContext(ctx, `
		UPDATE users SET totp_secret = $2, totp_enabled = $3, updated_at = now() WHERE id = $1`,
		id, secret, enabled)
	if err != nil {
		return fmt.Errorf("update user totp: %w", err)
	}
	return nil
}

// UpdateUserPassword replaces the password hash.
func UpdateUserPassword(ctx context.Context, db DBTX, id uuid.UUID, hash string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1`, id, hash)
	if err != nil {
		return fmt.Errorf("update user password: %w", err)
	}
	return nil
}

// SetUserDisabled disables or re-enables an account. Disabled accounts cannot
// log in and their sessions stop validating.
func SetUserDisabled(ctx context.Context, db DBTX, id uuid.UUID, disabled bool) error {
	var err error
	if disabled {
		_, err = db.ExecContext(ctx, `UPDATE users SET disabled_at = now(), updated_at = now() WHERE id = $1`, id)
	} else {
		_, err = db.ExecContext(ctx, `UPDATE users SET disabled_at = NULL, updated_at = now() WHERE id = $1`, id)
	}
	if err != nil {
		return fmt.Errorf("set user disabled: %w", err)
	}
	return nil
}

// Session is one server-side login session. Only the SHA-256 hash of the
// opaque cookie token is stored.
type Session struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	TokenHash string
	IPHash    string
	CreatedAt time.Time
	ExpiresAt time.Time
	RevokedAt *time.Time
}

// CreateSession inserts one session row.
func CreateSession(ctx context.Context, db DBTX, s *Session) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO sessions (id, user_id, token_hash, ip_hash, created_at, expires_at)
		VALUES ($1, $2, $3, $4, now(), $5)`,
		s.ID, s.UserID, s.TokenHash, s.IPHash, s.ExpiresAt)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// GetValidSession returns the session and its user when the token hash exists,
// is not revoked, and is not expired. The user must not be disabled.
func GetValidSession(ctx context.Context, db DBTX, tokenHash string, now time.Time) (*Session, *User, error) {
	row := db.QueryRowContext(ctx, `
		SELECT s.id, s.user_id, s.token_hash, s.ip_hash, s.created_at, s.expires_at, s.revoked_at,
		       u.id, u.email, u.password_hash, u.role, u.totp_secret, u.totp_enabled, u.disabled_at, u.created_at, u.updated_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > $2 AND u.disabled_at IS NULL`,
		tokenHash, now)
	var s Session
	var u User
	err := row.Scan(&s.ID, &s.UserID, &s.TokenHash, &s.IPHash, &s.CreatedAt, &s.ExpiresAt, &s.RevokedAt,
		&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.TOTPSecret, &u.TOTPEnabled, &u.DisabledAt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("get valid session: %w", err)
	}
	return &s, &u, nil
}

// RevokeSession revokes one session by token hash.
func RevokeSession(ctx context.Context, db DBTX, tokenHash string) error {
	_, err := db.ExecContext(ctx, `UPDATE sessions SET revoked_at = now() WHERE token_hash = $1 AND revoked_at IS NULL`, tokenHash)
	if err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	return nil
}

// RevokeUserSessions revokes every session of a user, optionally keeping one
// (the current session during a password change).
func RevokeUserSessions(ctx context.Context, db DBTX, userID uuid.UUID, exceptTokenHash string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE sessions SET revoked_at = now()
		WHERE user_id = $1 AND revoked_at IS NULL AND token_hash <> $2`, userID, exceptTokenHash)
	if err != nil {
		return fmt.Errorf("revoke user sessions: %w", err)
	}
	return nil
}

// CreateRecoveryCodes inserts hashed single-use recovery codes in one batch.
func CreateRecoveryCodes(ctx context.Context, db *sql.DB, userID uuid.UUID, codeHashes []string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("recovery codes tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, h := range codeHashes {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO recovery_codes (id, user_id, code_hash) VALUES ($1, $2, $3)`,
			uuid.NewString(), userID, h); err != nil {
			return fmt.Errorf("insert recovery code: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("recovery codes commit: %w", err)
	}
	return nil
}

// ConsumeRecoveryCode atomically marks one matching unused code as used and
// reports whether a code matched. Single-use is enforced by the UPDATE
// predicate, so concurrent redeemed attempts cannot both succeed.
func ConsumeRecoveryCode(ctx context.Context, db DBTX, userID uuid.UUID, codeHash string) (bool, error) {
	row := db.QueryRowContext(ctx, `
		UPDATE recovery_codes SET used_at = now()
		WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL
		RETURNING id`, userID, codeHash)
	var id uuid.UUID
	err := row.Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("consume recovery code: %w", err)
	}
	return true, nil
}

// DeleteRecoveryCodes removes all recovery codes of a user (TOTP disabled).
func DeleteRecoveryCodes(ctx context.Context, db DBTX, userID uuid.UUID) error {
	_, err := db.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = $1`, userID)
	if err != nil {
		return fmt.Errorf("delete recovery codes: %w", err)
	}
	return nil
}

// IncrementQuota atomically increments one daily counter and returns the new
// count. The upsert makes concurrent charges safe; callers roll back the
// transaction when the new count exceeds the limit so nothing is consumed.
func IncrementQuota(ctx context.Context, q DBTX, subjectType, subjectHash string, day time.Time) (int, error) {
	row := q.QueryRowContext(ctx, `
		INSERT INTO quota_usage (subject_type, subject_hash, day, count)
		VALUES ($1, $2, $3, 1)
		ON CONFLICT (subject_type, subject_hash, day)
		DO UPDATE SET count = quota_usage.count + 1
		RETURNING count`, subjectType, subjectHash, day)
	var count int
	if err := row.Scan(&count); err != nil {
		return 0, fmt.Errorf("increment quota: %w", err)
	}
	return count, nil
}

// GetQuotaCount reads one daily counter without charging (0 when absent).
func GetQuotaCount(ctx context.Context, q DBTX, subjectType, subjectHash string, day time.Time) (int, error) {
	row := q.QueryRowContext(ctx, `
		SELECT count FROM quota_usage WHERE subject_type = $1 AND subject_hash = $2 AND day = $3`,
		subjectType, subjectHash, day)
	var count int
	err := row.Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("get quota count: %w", err)
	}
	return count, nil
}
