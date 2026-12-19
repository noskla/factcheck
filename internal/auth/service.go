package auth

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"factcheck/internal/storage"
)

// LoginResult is the outcome of a password login: either a session token or a
// pending token when a second factor is required.
type LoginResult struct {
	SessionToken string
	PendingToken string
	TOTPRequired bool
	User         *storage.User
}

// MeInfo is the /api/auth/me payload.
type MeInfo struct {
	Authenticated bool      `json:"authenticated"`
	Email         string    `json:"email,omitempty"`
	Role          Role      `json:"role"`
	TOTPEnabled   bool      `json:"totp_enabled"`
	QuotaUsed     int       `json:"quota_used"`
	QuotaLimit    int       `json:"quota_limit"` // 0 = unlimited
	QuotaResetAt  time.Time `json:"quota_reset_at"`
}

// Brute-force protection windows (in-memory, per process; see ADR 0006).
const (
	authWindow       = 5 * time.Minute
	authMaxPerWindow = 30
	loginFailWindow  = 15 * time.Minute
	loginMaxFailures = 10
)

// ErrSessionInvalid marks an absent, expired, or revoked session token.
var ErrSessionInvalid = errors.New("invalid or expired session")

// ErrForbidden marks authenticated-but-unauthorized access.
var ErrForbidden = errors.New("forbidden")

// ErrTOTPAlreadyEnabled marks a repeated enrollment attempt.
var ErrTOTPAlreadyEnabled = errors.New("two-factor authentication is already enabled")

// Register creates a normal account and starts its first session.
func (s *Service) Register(ctx context.Context, email, password, ipHash string) (string, *storage.User, error) {
	if !s.allowAuthAttempt(ipHash) {
		return "", nil, ErrTooManyAttempts
	}
	s.recordAuthAttempt(ipHash)
	email, err := ValidateEmail(email)
	if err != nil {
		return "", nil, err
	}
	if err := ValidatePassword(password); err != nil {
		return "", nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return "", nil, err
	}
	user := &storage.User{ID: uuid.New(), Email: email, PasswordHash: hash, Role: string(RoleNormal)}
	if err := storage.CreateUser(ctx, s.DB, user); err != nil {
		if uniqueViolation(err) {
			return "", nil, ErrEmailTaken
		}
		return "", nil, err
	}
	token, err := s.createSession(ctx, user.ID, ipHash)
	if err != nil {
		return "", nil, err
	}
	return token, user, nil
}

// Login verifies email+password. Responses are uniform whether the account
// exists or not; when TOTP is enabled a short-lived pending token is returned
// instead of a session.
func (s *Service) Login(ctx context.Context, email, password, ipHash string) (*LoginResult, error) {
	if !s.allowAuthAttempt(ipHash) {
		return nil, ErrTooManyAttempts
	}
	s.recordAuthAttempt(ipHash)
	normalized, err := ValidateEmail(email)
	if err != nil {
		// Uniform response; do not reveal format expectations at login.
		return nil, ErrInvalidCredentials
	}
	if s.loginLocked(normalized) {
		return nil, ErrTooManyAttempts
	}
	user, err := storage.GetUserByEmail(ctx, s.DB, normalized)
	if err != nil || user.DisabledAt != nil {
		// Equalize timing against the missing-account path.
		_ = VerifyPassword(s.dummyHash, password)
		s.recordLoginFailure(normalized)
		return nil, ErrInvalidCredentials
	}
	if !VerifyPassword(user.PasswordHash, password) {
		s.recordLoginFailure(normalized)
		return nil, ErrInvalidCredentials
	}
	s.clearLoginFailures(normalized)
	if user.TOTPEnabled {
		pending, err := s.newPendingLogin(user.ID)
		if err != nil {
			return nil, err
		}
		return &LoginResult{TOTPRequired: true, PendingToken: pending, User: user}, nil
	}
	token, err := s.createSession(ctx, user.ID, ipHash)
	if err != nil {
		return nil, err
	}
	return &LoginResult{SessionToken: token, User: user}, nil
}

// CompleteLogin finishes a pending 2FA login with a TOTP or recovery code.
func (s *Service) CompleteLogin(ctx context.Context, pendingToken, code, ipHash string) (string, error) {
	if !s.allowAuthAttempt(ipHash) {
		return "", ErrTooManyAttempts
	}
	s.recordAuthAttempt(ipHash)
	key := hashToken(pendingToken)

	s.mu.Lock()
	p, ok := s.pending[key]
	if !ok || s.Clock.Now().After(p.ExpiresAt) {
		delete(s.pending, key)
		s.mu.Unlock()
		return "", ErrPendingExpired
	}
	if p.Attempts >= MaxTOTPAttempts {
		delete(s.pending, key)
		s.mu.Unlock()
		return "", ErrTooManyAttempts
	}
	p.Attempts++
	userID := p.UserID
	s.mu.Unlock()

	fail := func(err error) (string, error) {
		// The pending login stays until the entry check above rejects it at
		// MaxTOTPAttempts (then deletes it), so callers see a clear
		// too-many-attempts signal rather than a silent expiry.
		return "", err
	}

	user, err := storage.GetUserByID(ctx, s.DB, userID)
	if err != nil || user.DisabledAt != nil || !user.TOTPEnabled {
		return fail(ErrInvalidCredentials)
	}

	var verified bool
	if IsRecoveryCodeShape(code) {
		verified, err = storage.ConsumeRecoveryCode(ctx, s.DB, userID, hashToken(strings.ToLower(strings.TrimSpace(code))))
		if err != nil {
			return "", err
		}
	} else {
		secret, derr := s.decryptSecret(user.TOTPSecret)
		if derr != nil {
			return "", derr
		}
		verified = VerifyTOTP(string(secret), code, s.Clock.Now())
	}
	if !verified {
		return fail(ErrInvalidCredentials)
	}
	s.mu.Lock()
	delete(s.pending, key)
	s.mu.Unlock()
	return s.createSession(ctx, userID, ipHash)
}

// ValidateSessionToken resolves a session cookie to its user. ErrSessionInvalid
// is returned for absent, expired, revoked, or disabled-account tokens.
func (s *Service) ValidateSessionToken(ctx context.Context, token string) (*storage.User, error) {
	if token == "" {
		return nil, ErrSessionInvalid
	}
	_, user, err := storage.GetValidSession(ctx, s.DB, hashToken(token), s.Clock.Now())
	if errors.Is(err, storage.ErrNotFound) {
		return nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, err
	}
	return user, nil
}

// Logout revokes one session token.
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	return storage.RevokeSession(ctx, s.DB, hashToken(token))
}

// Me returns the caller's identity and today's quota usage.
func (s *Service) Me(ctx context.Context, c Caller) (*MeInfo, error) {
	info := &MeInfo{Authenticated: !c.Anonymous(), Role: c.Role}
	if !c.Anonymous() {
		user, err := storage.GetUserByID(ctx, s.DB, *c.UserID)
		if err != nil {
			return nil, err
		}
		info.Email = user.Email
		info.Role = Role(user.Role)
		info.TOTPEnabled = user.TOTPEnabled
	}
	used, limit, resetAt, err := s.Usage(ctx, c)
	if err != nil {
		return nil, err
	}
	info.QuotaUsed = used
	info.QuotaLimit = limit
	info.QuotaResetAt = resetAt
	return info, nil
}

// SetupTOTP starts enrollment: generates a secret, stores it encrypted with
// enabled=false, and returns the secret plus the otpauth:// URI. A user with
// TOTP already enabled must disable it first.
func (s *Service) SetupTOTP(ctx context.Context, userID uuid.UUID) (string, string, error) {
	user, err := storage.GetUserByID(ctx, s.DB, userID)
	if err != nil {
		return "", "", err
	}
	if user.TOTPEnabled {
		return "", "", ErrTOTPAlreadyEnabled
	}
	secret, err := GenerateTOTPSecret()
	if err != nil {
		return "", "", err
	}
	enc, err := s.encryptSecret([]byte(secret))
	if err != nil {
		return "", "", err
	}
	if err := storage.UpdateUserTOTP(ctx, s.DB, userID, enc, false); err != nil {
		return "", "", err
	}
	return secret, OTPAuthURI(secret, user.Email, "Nexora"), nil
}

// EnableTOTP verifies the first code and activates 2FA, returning the
// one-time recovery codes (shown exactly once; only hashes are stored).
func (s *Service) EnableTOTP(ctx context.Context, userID uuid.UUID, code string) ([]string, error) {
	user, err := storage.GetUserByID(ctx, s.DB, userID)
	if err != nil {
		return nil, err
	}
	if user.TOTPEnabled {
		return nil, ErrTOTPAlreadyEnabled
	}
	if len(user.TOTPSecret) == 0 {
		return nil, ErrTOTPNotEnabled
	}
	secret, err := s.decryptSecret(user.TOTPSecret)
	if err != nil {
		return nil, err
	}
	if !VerifyTOTP(string(secret), code, s.Clock.Now()) {
		return nil, ErrInvalidCredentials
	}
	if err := storage.UpdateUserTOTP(ctx, s.DB, userID, user.TOTPSecret, true); err != nil {
		return nil, err
	}
	codes, err := GenerateRecoveryCodes(RecoveryCodeCount)
	if err != nil {
		return nil, err
	}
	hashes := make([]string, len(codes))
	for i, c := range codes {
		hashes[i] = hashToken(strings.ToLower(c))
	}
	if err := storage.DeleteRecoveryCodes(ctx, s.DB, userID); err != nil {
		return nil, err
	}
	if err := storage.CreateRecoveryCodes(ctx, s.DB, userID, hashes); err != nil {
		return nil, err
	}
	return codes, nil
}

// DisableTOTP turns off 2FA after verifying the account password or a valid
// TOTP code, and deletes all recovery codes.
func (s *Service) DisableTOTP(ctx context.Context, userID uuid.UUID, verification string) error {
	user, err := storage.GetUserByID(ctx, s.DB, userID)
	if err != nil {
		return err
	}
	if !user.TOTPEnabled {
		return ErrTOTPNotEnabled
	}
	ok := VerifyPassword(user.PasswordHash, verification)
	if !ok {
		secret, derr := s.decryptSecret(user.TOTPSecret)
		if derr != nil {
			return derr
		}
		ok = VerifyTOTP(string(secret), verification, s.Clock.Now())
	}
	if !ok {
		return ErrInvalidCredentials
	}
	if err := storage.UpdateUserTOTP(ctx, s.DB, userID, nil, false); err != nil {
		return err
	}
	return storage.DeleteRecoveryCodes(ctx, s.DB, userID)
}

// ChangePassword verifies the current password, stores the new hash, and
// revokes every other session of the user. currentToken is the raw session
// cookie value of the session to keep (hashed internally).
func (s *Service) ChangePassword(ctx context.Context, userID uuid.UUID, currentToken, oldPassword, newPassword string) error {
	user, err := storage.GetUserByID(ctx, s.DB, userID)
	if err != nil {
		return err
	}
	if !VerifyPassword(user.PasswordHash, oldPassword) {
		return ErrInvalidCredentials
	}
	if err := ValidatePassword(newPassword); err != nil {
		return err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := storage.UpdateUserPassword(ctx, s.DB, userID, hash); err != nil {
		return err
	}
	return storage.RevokeUserSessions(ctx, s.DB, userID, hashToken(currentToken))
}

// CreateUser is the operator CLI path: creates an account with an explicit
// role (normal, unlimited, admin).
func (s *Service) CreateUser(ctx context.Context, email, password, role string) (*storage.User, error) {
	email, err := ValidateEmail(email)
	if err != nil {
		return nil, err
	}
	if err := ValidatePassword(password); err != nil {
		return nil, err
	}
	if !ValidRole(role) {
		return nil, ErrInvalidRole
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	user := &storage.User{ID: uuid.New(), Email: email, PasswordHash: hash, Role: role}
	if err := storage.CreateUser(ctx, s.DB, user); err != nil {
		if uniqueViolation(err) {
			return nil, ErrEmailTaken
		}
		return nil, err
	}
	return user, nil
}

// ResetPassword is the operator recovery path (no SMTP exists for self-service
// reset). It revokes all sessions of the account.
func (s *Service) ResetPassword(ctx context.Context, email, newPassword string) error {
	email, err := ValidateEmail(email)
	if err != nil {
		return err
	}
	if err := ValidatePassword(newPassword); err != nil {
		return err
	}
	user, err := storage.GetUserByEmail(ctx, s.DB, email)
	if err != nil {
		return err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := storage.UpdateUserPassword(ctx, s.DB, user.ID, hash); err != nil {
		return err
	}
	return storage.RevokeUserSessions(ctx, s.DB, user.ID, "")
}

// RequireAdmin authorizes admin capabilities: the caller must be an admin
// with TOTP enabled (mandatory admin 2FA). Ready for the future admin panel.
func (s *Service) RequireAdmin(ctx context.Context, c Caller) error {
	if c.Anonymous() || c.Role != RoleAdmin {
		return ErrForbidden
	}
	user, err := storage.GetUserByID(ctx, s.DB, *c.UserID)
	if err != nil {
		return ErrForbidden
	}
	if !user.TOTPEnabled {
		return ErrAdminTOTPRequired
	}
	return nil
}

// createSession issues a new opaque session token and stores only its hash.
func (s *Service) createSession(ctx context.Context, userID uuid.UUID, ipHash string) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	sess := &storage.Session{
		ID:        uuid.New(),
		UserID:    userID,
		TokenHash: hashToken(token),
		IPHash:    ipHash,
		ExpiresAt: s.Clock.Now().Add(SessionTTL),
	}
	if err := storage.CreateSession(ctx, s.DB, sess); err != nil {
		return "", err
	}
	return token, nil
}

// newPendingLogin stores a short-lived pending 2FA login (hash only).
func (s *Service) newPendingLogin(userID uuid.UUID) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	now := s.Clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, p := range s.pending {
		if now.After(p.ExpiresAt) {
			delete(s.pending, k)
		}
	}
	s.pending[hashToken(token)] = &pendingLogin{UserID: userID, ExpiresAt: now.Add(PendingLoginTTL)}
	return token, nil
}

// --- Brute-force protection (in-memory, per process) ---

// allowAuthAttempt reports whether this IP is within the auth rate window.
func (s *Service) allowAuthAttempt(ipHash string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Clock.Now()
	kept := s.pruneLocked(s.ipWindow[ipHash], now, authWindow)
	if len(kept) >= authMaxPerWindow {
		s.ipWindow[ipHash] = kept
		return false
	}
	s.ipWindow[ipHash] = kept
	return true
}

// recordAuthAttempt counts one auth request against the IP window.
func (s *Service) recordAuthAttempt(ipHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Clock.Now()
	s.ipWindow[ipHash] = append(s.pruneLocked(s.ipWindow[ipHash], now, authWindow), now)
	if len(s.ipWindow) > 10000 {
		s.purgeOldLocked(now)
	}
}

// loginLocked reports whether the account is temporarily locked out after
// repeated failures.
func (s *Service) loginLocked(email string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Clock.Now()
	kept := s.pruneLocked(s.failures[email], now, loginFailWindow)
	s.failures[email] = kept
	return len(kept) >= loginMaxFailures
}

// recordLoginFailure counts one failed login against the account.
func (s *Service) recordLoginFailure(email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Clock.Now()
	s.failures[email] = append(s.pruneLocked(s.failures[email], now, loginFailWindow), now)
}

// clearLoginFailures resets the account's failure count after a success.
func (s *Service) clearLoginFailures(email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failures, email)
}

// pruneLocked drops timestamps outside the window. Caller holds s.mu.
func (s *Service) pruneLocked(times []time.Time, now time.Time, window time.Duration) []time.Time {
	cutoff := now.Add(-window)
	kept := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	return kept
}

// purgeOldLocked drops stale entries from the IP window map. Caller holds s.mu.
func (s *Service) purgeOldLocked(now time.Time) {
	for k, times := range s.ipWindow {
		kept := s.pruneLocked(times, now, authWindow)
		if len(kept) == 0 {
			delete(s.ipWindow, k)
		} else {
			s.ipWindow[k] = kept
		}
	}
}
