package tests

// Integration tests for accounts, sessions, TOTP 2FA, and daily quotas.
// They run against the real (disposable) test database with the in-package
// harness; no external provider is contacted.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"factcheck/internal/auth"
	"factcheck/internal/storage"
)

// newAuthService builds an auth service on the harness DB/clock with a
// deterministic test key.
func newAuthService(h *harness) *auth.Service {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	svc, err := auth.NewService(h.db, h.clock, key, slog.Default())
	if err != nil {
		h.t.Fatal(err)
	}
	return svc
}

const testPassword = "correct horse battery staple"

func TestIntegration_AuthRegisterLoginLogout(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)

	// Weak password and bad email are rejected before any DB write.
	if _, _, err := svc.Register(ctx, "a@example.com", "short", "ip1"); !errors.Is(err, auth.ErrWeakPassword) {
		t.Fatalf("weak password: err=%v", err)
	}
	if _, _, err := svc.Register(ctx, "not-an-email", testPassword, "ip1"); !errors.Is(err, auth.ErrInvalidEmail) {
		t.Fatalf("bad email: err=%v", err)
	}

	token, user, err := svc.Register(ctx, "User@Example.COM", testPassword, "ip1")
	if err != nil {
		t.Fatal(err)
	}
	if user.Role != "normal" || user.Email != "user@example.com" {
		t.Fatalf("user = %+v", user)
	}
	if token == "" {
		t.Fatal("register must return a session token")
	}
	// Duplicate email (case-insensitive) conflicts.
	if _, _, err := svc.Register(ctx, "user@example.com", testPassword, "ip1"); !errors.Is(err, auth.ErrEmailTaken) {
		t.Fatalf("duplicate email: err=%v", err)
	}

	// Session validates and resolves the user.
	resolved, err := svc.ValidateSessionToken(ctx, token)
	if err != nil || resolved.ID != user.ID {
		t.Fatalf("validate session: %v %+v", err, resolved)
	}

	// Me reports identity and the normal-user quota.
	me, err := svc.Me(ctx, auth.UserCaller(user))
	if err != nil {
		t.Fatal(err)
	}
	if !me.Authenticated || me.Email != "user@example.com" || me.QuotaLimit != 30 {
		t.Fatalf("me = %+v", me)
	}

	// Login: wrong password is a uniform error; correct password starts a
	// session (no TOTP enrolled yet).
	if _, err := svc.Login(ctx, "user@example.com", "wrong-password-123", "ip1"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("wrong password: err=%v", err)
	}
	// Unknown account gets the same uniform error (no oracle).
	if _, err := svc.Login(ctx, "ghost@example.com", testPassword, "ip1"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("unknown account: err=%v", err)
	}
	login, err := svc.Login(ctx, "user@example.com", testPassword, "ip1")
	if err != nil {
		t.Fatal(err)
	}
	if login.TOTPRequired || login.SessionToken == "" {
		t.Fatalf("login = %+v", login)
	}

	// Logout revokes the session.
	if err := svc.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ValidateSessionToken(ctx, token); !errors.Is(err, auth.ErrSessionInvalid) {
		t.Fatalf("revoked session must not validate: %v", err)
	}
}

func TestIntegration_TOTPFlow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)

	_, user, err := svc.Register(ctx, "totp@example.com", testPassword, "ip1")
	if err != nil {
		t.Fatal(err)
	}

	// Enrollment: setup returns secret + URI; wrong code fails; right code
	// enables and returns one-time recovery codes.
	secret, uri, err := svc.SetupTOTP(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if secret == "" || uri == "" {
		t.Fatal("setup must return secret and otpauth URI")
	}
	if _, err := svc.EnableTOTP(ctx, user.ID, "000000"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("wrong enrollment code: err=%v", err)
	}
	code, err := auth.TOTPCode(secret, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := svc.EnableTOTP(ctx, user.ID, code)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovery) != auth.RecoveryCodeCount {
		t.Fatalf("recovery codes = %d", len(recovery))
	}
	// Re-enrollment is refused while enabled.
	if _, _, err := svc.SetupTOTP(ctx, user.ID); !errors.Is(err, auth.ErrTOTPAlreadyEnabled) {
		t.Fatalf("re-setup while enabled: err=%v", err)
	}

	// Login now requires the second factor.
	login, err := svc.Login(ctx, "totp@example.com", testPassword, "ip1")
	if err != nil {
		t.Fatal(err)
	}
	if !login.TOTPRequired || login.PendingToken == "" {
		t.Fatalf("login = %+v", login)
	}
	// Wrong codes are bounded: 5 attempts exhaust the pending login.
	for i := 0; i < auth.MaxTOTPAttempts; i++ {
		if _, err := svc.CompleteLogin(ctx, login.PendingToken, "999999", "ip1"); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("attempt %d: err=%v", i, err)
		}
	}
	if _, err := svc.CompleteLogin(ctx, login.PendingToken, code, "ip1"); !errors.Is(err, auth.ErrTooManyAttempts) {
		t.Fatalf("exhausted pending login: err=%v", err)
	}

	// A fresh pending login accepts the current TOTP code.
	login2, err := svc.Login(ctx, "totp@example.com", testPassword, "ip1")
	if err != nil {
		t.Fatal(err)
	}
	code2, _ := auth.TOTPCode(secret, h.clock.Now())
	sessionToken, err := svc.CompleteLogin(ctx, login2.PendingToken, code2, "ip1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ValidateSessionToken(ctx, sessionToken); err != nil {
		t.Fatalf("2FA session must validate: %v", err)
	}

	// Recovery code login works once; reuse fails.
	login3, _ := svc.Login(ctx, "totp@example.com", testPassword, "ip1")
	if _, err := svc.CompleteLogin(ctx, login3.PendingToken, recovery[0], "ip1"); err != nil {
		t.Fatalf("recovery code login: %v", err)
	}
	login4, _ := svc.Login(ctx, "totp@example.com", testPassword, "ip1")
	if _, err := svc.CompleteLogin(ctx, login4.PendingToken, recovery[0], "ip1"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("reused recovery code must fail: %v", err)
	}

	// Disable requires the password or a valid code.
	if err := svc.DisableTOTP(ctx, user.ID, "wrong-verification"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("disable with wrong verification: %v", err)
	}
	if err := svc.DisableTOTP(ctx, user.ID, testPassword); err != nil {
		t.Fatal(err)
	}
	me, _ := svc.Me(ctx, auth.UserCaller(user))
	if me.TOTPEnabled {
		t.Fatal("TOTP must be disabled")
	}
	// Password login works again without a second factor.
	if login, err := svc.Login(ctx, "totp@example.com", testPassword, "ip1"); err != nil || login.TOTPRequired {
		t.Fatalf("login after disable: %+v %v", login, err)
	}
}

func TestIntegration_AdminRequireAdmin(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)

	admin, err := svc.CreateUser(ctx, "admin@example.com", testPassword, "admin")
	if err != nil {
		t.Fatal(err)
	}
	normal, err := svc.CreateUser(ctx, "normal@example.com", testPassword, "normal")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser(ctx, "x@example.com", testPassword, "superuser"); !errors.Is(err, auth.ErrInvalidRole) {
		t.Fatalf("invalid role: %v", err)
	}

	// Anonymous and normal callers are forbidden.
	if err := svc.RequireAdmin(ctx, auth.AnonymousCaller("ip", "browser")); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("anonymous: %v", err)
	}
	if err := svc.RequireAdmin(ctx, auth.UserCaller(normal)); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("normal user: %v", err)
	}
	// Admin without TOTP is gated (mandatory admin 2FA).
	if err := svc.RequireAdmin(ctx, auth.UserCaller(admin)); !errors.Is(err, auth.ErrAdminTOTPRequired) {
		t.Fatalf("admin without TOTP: %v", err)
	}
	// Admin with TOTP enrolled passes.
	secret, _, err := svc.SetupTOTP(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := auth.TOTPCode(secret, h.clock.Now())
	if _, err := svc.EnableTOTP(ctx, admin.ID, code); err != nil {
		t.Fatal(err)
	}
	if err := svc.RequireAdmin(ctx, auth.UserCaller(admin)); err != nil {
		t.Fatalf("admin with TOTP must pass: %v", err)
	}
}

func TestIntegration_ChangePasswordRevokesOtherSessions(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)

	token1, user, err := svc.Register(ctx, "pw@example.com", testPassword, "ip1")
	if err != nil {
		t.Fatal(err)
	}
	login, err := svc.Login(ctx, "pw@example.com", testPassword, "ip1")
	if err != nil {
		t.Fatal(err)
	}
	token2 := login.SessionToken

	newPassword := "a brand new passphrase 456"
	if err := svc.ChangePassword(ctx, user.ID, token1, "wrong-old-password", newPassword); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("wrong old password: %v", err)
	}
	if err := svc.ChangePassword(ctx, user.ID, token1, testPassword, newPassword); err != nil {
		t.Fatal(err)
	}
	// The current session survives; the other is revoked.
	if _, err := svc.ValidateSessionToken(ctx, token1); err != nil {
		t.Fatalf("current session must survive: %v", err)
	}
	if _, err := svc.ValidateSessionToken(ctx, token2); !errors.Is(err, auth.ErrSessionInvalid) {
		t.Fatalf("other session must be revoked: %v", err)
	}
	// Old password no longer works; new one does.
	if _, err := svc.Login(ctx, "pw@example.com", testPassword, "ip1"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("old password must fail: %v", err)
	}
	if _, err := svc.Login(ctx, "pw@example.com", newPassword, "ip1"); err != nil {
		t.Fatalf("new password must work: %v", err)
	}
}

func TestIntegration_AnonymousQuota(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)
	h.service.Quota = svc

	ipHash := svc.HashIP("203.0.113.7")
	browserHash := svc.HashBrowserID("browser-1")
	caller := auth.AnonymousCaller(ipHash, browserHash)

	urls := []string{
		"https://quota.example.com/a/1",
		"https://quota.example.com/a/2",
		"https://quota.example.com/a/3",
		"https://quota.example.com/a/4",
	}
	for i, u := range urls[:3] {
		resp, code, err := h.service.Submit(ctx, u, caller)
		if err != nil || code != 202 {
			t.Fatalf("submit %d: code=%d err=%v", i, code, err)
		}
		if resp.Status != "queued" {
			t.Fatalf("submit %d status=%q", i, resp.Status)
		}
	}
	// The 4th distinct submission is over the anonymous limit of 3.
	resp, code, err := h.service.Submit(ctx, urls[3], caller)
	if err != nil {
		t.Fatal(err)
	}
	if code != 429 || resp.Status != "rate_limited" {
		t.Fatalf("over-limit submit: code=%d status=%q", code, resp.Status)
	}
	if resp.QuotaLimit != 3 || resp.QuotaUsed != 3 || resp.QuotaResetAt == "" {
		t.Fatalf("quota fields: %+v", resp)
	}
	// No analysis row may exist for the rejected submission.
	var count int
	if err := h.db.QueryRowContext(ctx, `SELECT count(*) FROM analyses`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("analyses = %d, want 3 (over-limit submission must leave no row)", count)
	}

	// The dual counter: same IP with a fresh browser is still blocked, and
	// the same browser with a fresh IP is still blocked.
	otherBrowser := auth.AnonymousCaller(ipHash, svc.HashBrowserID("browser-2"))
	if _, code, _ := h.service.Submit(ctx, "https://quota.example.com/a/5", otherBrowser); code != 429 {
		t.Fatalf("same IP, new browser: code=%d, want 429", code)
	}
	otherIP := auth.AnonymousCaller(svc.HashIP("203.0.113.8"), browserHash)
	if _, code, _ := h.service.Submit(ctx, "https://quota.example.com/a/6", otherIP); code != 429 {
		t.Fatalf("same browser, new IP: code=%d, want 429", code)
	}
	// A fresh IP AND browser is allowed.
	fresh := auth.AnonymousCaller(svc.HashIP("203.0.113.9"), svc.HashBrowserID("browser-3"))
	if _, code, _ := h.service.Submit(ctx, "https://quota.example.com/a/7", fresh); code != 202 {
		t.Fatalf("fresh identity: code=%d, want 202", code)
	}

	// Cache hits are free even over quota: run one job to completion, then
	// resubmit its URL.
	h.fetcher.setDoc(urls[0], 200, "text/html", articleBody)
	h.programEvidence(3)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("job status=%q", done.Status)
	}
	cached, code, err := h.service.Submit(ctx, urls[0], caller)
	if err != nil {
		t.Fatal(err)
	}
	if code != 200 || cached.Status != "cached_success" {
		t.Fatalf("cache hit over quota: code=%d status=%q", code, cached.Status)
	}

	// The window resets at the next UTC day.
	h.clock.Advance(25 * time.Hour)
	if _, code, _ := h.service.Submit(ctx, "https://quota.example.com/a/8", caller); code != 202 {
		t.Fatalf("after day rollover: code=%d, want 202", code)
	}
}

func TestIntegration_NormalAndUnlimitedQuota(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)
	h.service.Quota = svc

	normal, err := svc.CreateUser(ctx, "normalq@example.com", testPassword, "normal")
	if err != nil {
		t.Fatal(err)
	}
	unlimited, err := svc.CreateUser(ctx, "unlimitedq@example.com", testPassword, "unlimited")
	if err != nil {
		t.Fatal(err)
	}

	// Seed the normal user's counter at 29 of 30 for today (harness clock day).
	day := h.clock.Now().UTC().Format("2006-01-02")
	if _, err := h.db.ExecContext(ctx, `
		INSERT INTO quota_usage (subject_type, subject_hash, day, count)
		VALUES ('user', $1, $2, 29)`, normal.ID.String(), day); err != nil {
		t.Fatal(err)
	}
	caller := auth.UserCaller(normal)
	// The 30th is allowed...
	if _, code, _ := h.service.Submit(ctx, "https://q.example.com/n/1", caller); code != 202 {
		t.Fatalf("30th submit: code=%d, want 202", code)
	}
	// ...the 31st is not.
	resp, code, _ := h.service.Submit(ctx, "https://q.example.com/n/2", caller)
	if code != 429 || resp.QuotaLimit != 30 {
		t.Fatalf("31st submit: code=%d resp=%+v", code, resp)
	}

	// Unlimited role is never charged, regardless of counter state.
	if _, err := h.db.ExecContext(ctx, `
		INSERT INTO quota_usage (subject_type, subject_hash, day, count)
		VALUES ('user', $1, $2, 9999)`, unlimited.ID.String(), day); err != nil {
		t.Fatal(err)
	}
	if _, code, _ := h.service.Submit(ctx, "https://q.example.com/u/1", auth.UserCaller(unlimited)); code != 202 {
		t.Fatalf("unlimited submit: code=%d, want 202", code)
	}
}

func TestIntegration_QuotaChargeAtomic(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)

	caller := auth.AnonymousCaller(svc.HashIP("198.51.100.1"), svc.HashBrowserID("atomic-browser"))
	const concurrent = 12
	var wg sync.WaitGroup
	allowed := make(chan bool, concurrent)
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := svc.Charge(ctx, caller)
			if err != nil {
				t.Errorf("charge: %v", err)
				return
			}
			allowed <- d.Allowed
		}()
	}
	wg.Wait()
	close(allowed)
	n := 0
	for a := range allowed {
		if a {
			n++
		}
	}
	if n != auth.AnonymousDailyLimit {
		t.Fatalf("allowed = %d, want exactly %d (atomic charging)", n, auth.AnonymousDailyLimit)
	}
}

func TestIntegration_LoginBruteForceProtection(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)

	if _, _, err := svc.Register(ctx, "bf@example.com", testPassword, "ip-bf"); err != nil {
		t.Fatal(err)
	}
	// Repeated failures lock the account temporarily.
	for i := 0; i < 10; i++ {
		if _, err := svc.Login(ctx, "bf@example.com", "wrong-password-"+fmt.Sprint(i), "ip-bf"); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("failure %d: err=%v", i, err)
		}
	}
	// Even the correct password is refused while locked.
	if _, err := svc.Login(ctx, "bf@example.com", testPassword, "ip-bf"); !errors.Is(err, auth.ErrTooManyAttempts) {
		t.Fatalf("locked account: err=%v", err)
	}
	// The lockout expires with the window.
	h.clock.Advance(16 * time.Minute)
	if _, err := svc.Login(ctx, "bf@example.com", testPassword, "ip-bf"); err != nil {
		t.Fatalf("after lockout window: %v", err)
	}

	// Per-IP auth rate window: 30 attempts allowed, the 31st refused.
	for i := 0; i < 30; i++ {
		_, _, _ = svc.Register(ctx, fmt.Sprintf("rate%d@example.com", i), testPassword, "ip-rate")
	}
	if _, _, err := svc.Register(ctx, "rate31@example.com", testPassword, "ip-rate"); !errors.Is(err, auth.ErrTooManyAttempts) {
		t.Fatalf("IP rate window: err=%v", err)
	}
	// A different IP is unaffected.
	if _, _, err := svc.Register(ctx, "rate-other@example.com", testPassword, "ip-other"); err != nil {
		t.Fatalf("other IP must be unaffected: %v", err)
	}
}

func TestIntegration_OperatorResetPassword(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	svc := newAuthService(h)

	token, user, err := svc.Register(ctx, "reset@example.com", testPassword, "ip1")
	if err != nil {
		t.Fatal(err)
	}
	newPassword := "operator set passphrase 789"
	if err := svc.ResetPassword(ctx, "reset@example.com", newPassword); err != nil {
		t.Fatal(err)
	}
	// All sessions revoked; old password dead; new password works.
	if _, err := svc.ValidateSessionToken(ctx, token); !errors.Is(err, auth.ErrSessionInvalid) {
		t.Fatalf("sessions must be revoked: %v", err)
	}
	if _, err := svc.Login(ctx, "reset@example.com", testPassword, "ip1"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("old password must fail: %v", err)
	}
	login, err := svc.Login(ctx, "reset@example.com", newPassword, "ip1")
	if err != nil || login.SessionToken == "" {
		t.Fatalf("new password login: %+v %v", login, err)
	}
	_ = user
	// Unknown account reset fails without creating anything.
	if err := svc.ResetPassword(ctx, "ghost@example.com", newPassword); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("unknown account reset: %v", err)
	}
}
