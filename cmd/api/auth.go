package main

// HTTP wrappers for the auth service (internal/auth owns all logic), cookie
// helpers, the AUTH_SECRET_KEY loader, and the operator CLI paths. Handlers
// here are thin: validation, sessions, 2FA, and quotas live in internal/auth.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"

	"golang.org/x/term"

	"factcheck/internal/auth"
	"factcheck/internal/storage"
)

const (
	sessionCookieName = "fc_session"
	browserCookieName = "fc_browser"
)

// loadAuthKey reads AUTH_SECRET_KEY (base64 of exactly 32 bytes). It keys
// AES-GCM encryption of TOTP secrets and HMAC hashing of IPs/browser IDs.
func loadAuthKey() ([]byte, error) {
	raw := strings.TrimSpace(os.Getenv("AUTH_SECRET_KEY"))
	if raw == "" {
		return nil, errors.New("AUTH_SECRET_KEY is not set; generate one with: openssl rand -base64 32")
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return nil, errors.New("AUTH_SECRET_KEY must be base64 of exactly 32 bytes")
	}
	return key, nil
}

// secureCookies reports whether cookies should carry the Secure attribute:
// everywhere except loopback development.
func (s *apiServer) secureCookies(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return !(host == "localhost" || host == "127.0.0.1" || host == "::1")
}

func (s *apiServer) sessionCookie(r *http.Request, token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secureCookies(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

func (s *apiServer) clearSessionCookie(r *http.Request) *http.Cookie {
	c := s.sessionCookie(r, "", -1)
	return c
}

func (s *apiServer) browserCookie(r *http.Request, id string) *http.Cookie {
	return &http.Cookie{
		Name:     browserCookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secureCookies(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   365 * 24 * 3600,
	}
}

// sessionToken reads the raw session cookie value ("" when absent).
func sessionToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil {
		return c.Value
	}
	return ""
}

// requireUser returns the authenticated caller or writes a 401 and returns
// false. Admin capabilities additionally go through auth.RequireAdmin.
func (s *apiServer) requireUser(w http.ResponseWriter, r *http.Request) (auth.Caller, bool) {
	c := callerFrom(r)
	if c.Anonymous() {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not signed in"})
		return c, false
	}
	return c, true
}

// publicUser serializes an account without any credential material.
func publicUser(u *storage.User) map[string]any {
	return map[string]any{
		"email":        u.Email,
		"role":         u.Role,
		"totp_enabled": u.TOTPEnabled,
	}
}

// writeAuthError maps sentinel errors to uniform HTTP responses. invalidMsg
// is the message used for credential failures (endpoint-specific wording;
// never reveals whether an account exists).
func (s *apiServer) writeAuthError(w http.ResponseWriter, err error, invalidMsg string) {
	status := http.StatusInternalServerError
	msg := "internal error"
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		status, msg = http.StatusUnauthorized, invalidMsg
	case errors.Is(err, auth.ErrSessionInvalid):
		status, msg = http.StatusUnauthorized, "not signed in"
	case errors.Is(err, auth.ErrPendingExpired):
		status, msg = http.StatusUnauthorized, "login session expired; sign in again"
	case errors.Is(err, auth.ErrEmailTaken):
		status, msg = http.StatusConflict, "an account with this email already exists"
	case errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrInvalidEmail), errors.Is(err, auth.ErrInvalidRole):
		status, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, auth.ErrTooManyAttempts):
		status, msg = http.StatusTooManyRequests, "too many attempts; try again later"
	case errors.Is(err, auth.ErrForbidden):
		status, msg = http.StatusForbidden, "forbidden"
	case errors.Is(err, auth.ErrAdminTOTPRequired):
		status, msg = http.StatusForbidden, err.Error()
	case errors.Is(err, auth.ErrTOTPNotEnabled), errors.Is(err, auth.ErrTOTPAlreadyEnabled):
		status, msg = http.StatusConflict, err.Error()
	default:
		// Auth errors never embed credentials; safe to log for operators.
		s.logger.Error("auth request", "error", err)
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

// decodeJSON body into v with a hard size cap.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return false
	}
	return true
}

// ipHashOf returns the keyed hash of the request's client IP.
func (s *apiServer) ipHashOf(r *http.Request) string {
	return s.auth.HashIP(clientIP(r, s.trustProxy))
}

func (s *apiServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	token, user, err := s.auth.Register(r.Context(), req.Email, req.Password, s.ipHashOf(r))
	if err != nil {
		s.writeAuthError(w, err, "invalid email or password")
		return
	}
	http.SetCookie(w, s.sessionCookie(r, token, int(auth.SessionTTL.Seconds())))
	writeJSON(w, http.StatusCreated, map[string]any{"status": "ok", "user": publicUser(user)})
}

func (s *apiServer) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	res, err := s.auth.Login(r.Context(), req.Email, req.Password, s.ipHashOf(r))
	if err != nil {
		s.writeAuthError(w, err, "invalid email or password")
		return
	}
	if res.TOTPRequired {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":        "totp_required",
			"pending_token": res.PendingToken,
		})
		return
	}
	http.SetCookie(w, s.sessionCookie(r, res.SessionToken, int(auth.SessionTTL.Seconds())))
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "user": publicUser(res.User)})
}

func (s *apiServer) handleTOTPLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PendingToken string `json:"pending_token"`
		Code         string `json:"code"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	token, err := s.auth.CompleteLogin(r.Context(), req.PendingToken, req.Code, s.ipHashOf(r))
	if err != nil {
		s.writeAuthError(w, err, "invalid or expired code")
		return
	}
	http.SetCookie(w, s.sessionCookie(r, token, int(auth.SessionTTL.Seconds())))
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *apiServer) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.Logout(r.Context(), sessionToken(r)); err != nil {
		s.writeAuthError(w, err, "invalid credentials")
		return
	}
	http.SetCookie(w, s.clearSessionCookie(r))
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *apiServer) handleMe(w http.ResponseWriter, r *http.Request) {
	info, err := s.auth.Me(r.Context(), callerFrom(r))
	if err != nil {
		s.writeAuthError(w, err, "invalid credentials")
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *apiServer) handleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	secret, uri, err := s.auth.SetupTOTP(r.Context(), *caller.UserID)
	if err != nil {
		s.writeAuthError(w, err, "invalid credentials")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"secret": secret, "otpauth_uri": uri})
}

func (s *apiServer) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	codes, err := s.auth.EnableTOTP(r.Context(), *caller.UserID, req.Code)
	if err != nil {
		s.writeAuthError(w, err, "invalid code")
		return
	}
	// Recovery codes are returned exactly once; only hashes are stored.
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "recovery_codes": codes})
}

func (s *apiServer) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Verification string `json:"verification"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.auth.DisableTOTP(r.Context(), *caller.UserID, req.Verification); err != nil {
		s.writeAuthError(w, err, "invalid password or code")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *apiServer) handlePasswordChange(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.auth.ChangePassword(r.Context(), *caller.UserID, sessionToken(r), req.OldPassword, req.NewPassword); err != nil {
		s.writeAuthError(w, err, "invalid password")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// --- Operator CLI (no server started) ---

// promptPassword reads a password from the terminal without echo.
func promptPassword(prompt string) (string, error) {
	fmt.Print(prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	return string(b), nil
}

// promptPasswordTwice reads and confirms a new password.
func promptPasswordTwice() (string, error) {
	p1, err := promptPassword("Password (min 12 characters): ")
	if err != nil {
		return "", err
	}
	p2, err := promptPassword("Repeat password: ")
	if err != nil {
		return "", err
	}
	if p1 != p2 {
		return "", errors.New("passwords do not match")
	}
	return p1, nil
}

func runCreateUser(ctx context.Context, authSvc *auth.Service, email, role string) {
	password, err := promptPasswordTwice()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	user, err := authSvc.CreateUser(ctx, email, password, role)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fmt.Printf("created %s account for %s (id %s)\n", user.Role, user.Email, user.ID)
	if user.Role == "admin" {
		fmt.Println("note: admin capabilities require TOTP 2FA enrollment (mandatory for admins)")
	}
}

func runResetPassword(ctx context.Context, authSvc *auth.Service, email string) {
	password, err := promptPasswordTwice()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if err := authSvc.ResetPassword(ctx, email, password); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fmt.Printf("password reset for %s; all sessions revoked\n", email)
}
