package auth

import (
	"strings"
	"testing"
	"time"
)

func TestPasswordHashRoundtrip(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("unexpected hash format: %q", hash)
	}
	if !VerifyPassword(hash, "correct horse battery staple") {
		t.Fatal("correct password must verify")
	}
	if VerifyPassword(hash, "wrong password") {
		t.Fatal("wrong password must not verify")
	}
	if VerifyPassword(hash, "") {
		t.Fatal("empty password must not verify")
	}
	// Salted: two hashes of the same password differ.
	hash2, _ := HashPassword("correct horse battery staple")
	if hash == hash2 {
		t.Fatal("hashes must be salted (unique per call)")
	}
}

func TestVerifyPasswordRejectsMalformed(t *testing.T) {
	for _, phc := range []string{
		"",
		"plaintext",
		"$argon2id$v=19$m=65536,t=3,p=2$short$AAAA",
		"$argon2id$v=16$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=999999999,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=65536,t=99,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$bcrypt$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	} {
		if VerifyPassword(phc, "anything") {
			t.Errorf("malformed hash must not verify: %q", phc)
		}
	}
}

func TestValidatePassword(t *testing.T) {
	if err := ValidatePassword("short"); err == nil {
		t.Fatal("short password must be rejected")
	}
	if err := ValidatePassword(strings.Repeat("a", MinPasswordLen)); err != nil {
		t.Fatalf("min-length password must be accepted: %v", err)
	}
	if err := ValidatePassword(strings.Repeat("a", MaxPasswordLen+1)); err == nil {
		t.Fatal("over-long password must be rejected (argon2 DoS bound)")
	}
}

func TestValidateEmail(t *testing.T) {
	good := map[string]string{
		"User@Example.COM": "user@example.com",
		"  a@b.co  ":       "a@b.co",
	}
	for in, want := range good {
		got, err := ValidateEmail(in)
		if err != nil || got != want {
			t.Errorf("ValidateEmail(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "a", "no-at-sign", "a@", "@b.co", "a b@c.de", "a@b", "a@.com", "a@b.", strings.Repeat("a", 300) + "@b.co"} {
		if _, err := ValidateEmail(bad); err == nil {
			t.Errorf("ValidateEmail(%q) must fail", bad)
		}
	}
}

// RFC 6238 Appendix B test vectors (SHA-1). The shared secret is the ASCII
// string "12345678901234567890"; base32 is GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ.
// Vectors are 8-digit; we compare the last 6 digits.
func TestTOTPRFC6238Vectors(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	cases := []struct {
		unix int64
		want string // 6-digit truncation of the RFC 8-digit value
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	}
	for _, tc := range cases {
		got, err := TOTPCode(secret, time.Unix(tc.unix, 0))
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("T=%d: code = %s, want %s", tc.unix, got, tc.want)
		}
	}
}

func TestVerifyTOTPWindow(t *testing.T) {
	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	code, err := TOTPCode(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyTOTP(secret, code, now) {
		t.Fatal("current code must verify")
	}
	// ±1 step drift is accepted.
	prev, _ := TOTPCode(secret, now.Add(-30*time.Second))
	next, _ := TOTPCode(secret, now.Add(30*time.Second))
	if !VerifyTOTP(secret, prev, now) || !VerifyTOTP(secret, next, now) {
		t.Fatal("±1 step drift must verify")
	}
	// ±2 steps is outside the window.
	far, _ := TOTPCode(secret, now.Add(60*time.Second))
	if VerifyTOTP(secret, far, now) {
		t.Fatal("±2 step drift must not verify")
	}
	if VerifyTOTP(secret, "000000", now) && code != "000000" {
		t.Fatal("wrong code must not verify")
	}
	if VerifyTOTP(secret, "12345", now) || VerifyTOTP(secret, "abcdef", now) {
		t.Fatal("malformed codes must not verify")
	}
}

func TestGenerateTOTPSecretFormat(t *testing.T) {
	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) != 32 {
		t.Fatalf("secret length = %d, want 32 base32 chars", len(secret))
	}
	if _, err := TOTPCode(secret, time.Now()); err != nil {
		t.Fatalf("generated secret must be usable: %v", err)
	}
}

func TestOTPAuthURI(t *testing.T) {
	uri := OTPAuthURI("JBSWY3DPEHPK3PXP", "user@example.com", "Nexora")
	for _, want := range []string{"otpauth://totp/", "secret=JBSWY3DPEHPK3PXP", "issuer=Nexora", "digits=6", "period=30", "user%40example.com"} {
		if !strings.Contains(uri, want) {
			t.Errorf("URI %q missing %q", uri, want)
		}
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, err := GenerateRecoveryCodes(RecoveryCodeCount)
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != RecoveryCodeCount {
		t.Fatalf("got %d codes", len(codes))
	}
	seen := map[string]bool{}
	for _, c := range codes {
		if !IsRecoveryCodeShape(c) {
			t.Errorf("code %q has wrong shape", c)
		}
		if seen[c] {
			t.Errorf("duplicate code %q", c)
		}
		seen[c] = true
	}
	if IsRecoveryCodeShape("123456") || IsRecoveryCodeShape("abcd-efgh") {
		t.Fatal("non-recovery shapes must not match")
	}
}

func TestCryptoRoundtrip(t *testing.T) {
	s := &Service{key: make([]byte, 32)}
	for i := range s.key {
		s.key[i] = byte(i)
	}
	plain := []byte("JBSWY3DPEHPK3PXP")
	enc, err := s.encryptSecret(plain)
	if err != nil {
		t.Fatal(err)
	}
	if string(enc) == string(plain) {
		t.Fatal("ciphertext must differ from plaintext")
	}
	dec, err := s.decryptSecret(enc)
	if err != nil {
		t.Fatal(err)
	}
	if string(dec) != string(plain) {
		t.Fatal("roundtrip mismatch")
	}
	// Tampering must fail authentication.
	enc[0] ^= 0xff
	if _, err := s.decryptSecret(enc); err == nil {
		t.Fatal("tampered ciphertext must not decrypt")
	}
	// Wrong key must fail.
	other := &Service{key: make([]byte, 32)}
	if _, err := other.decryptSecret(enc); err == nil {
		t.Fatal("wrong key must not decrypt")
	}
}

func TestTokensAndHashes(t *testing.T) {
	tok1, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	tok2, _ := randomToken()
	if tok1 == tok2 {
		t.Fatal("tokens must be unique")
	}
	if len(tok1) != 43 {
		t.Fatalf("token length = %d, want 43 (256-bit base64url)", len(tok1))
	}
	if hashToken(tok1) == tok1 {
		t.Fatal("hash must differ from token")
	}
	if hashToken(tok1) != hashToken(tok1) {
		t.Fatal("hash must be deterministic")
	}
	s := &Service{key: []byte("0123456789abcdef0123456789abcdef")}
	if s.HashIP("1.2.3.4") == "1.2.3.4" || s.HashIP("1.2.3.4") != s.HashIP("1.2.3.4") {
		t.Fatal("IP hash must be keyed, deterministic, and not raw")
	}
	if s.HashIP("1.2.3.4") == s.HashIP("1.2.3.5") {
		t.Fatal("different IPs must hash differently")
	}
	if s.HashBrowserID("x") == s.HashIP("x") {
		t.Fatal("IP and browser hashes must be domain-separated")
	}
}

func TestNewServiceKeyValidation(t *testing.T) {
	if _, err := NewService(nil, nil, []byte("short"), nil); err == nil {
		t.Fatal("short key must be rejected")
	}
	if _, err := NewService(nil, nil, make([]byte, 32), nil); err != nil {
		t.Fatalf("32-byte key must be accepted: %v", err)
	}
}

func TestRoleLimits(t *testing.T) {
	if RoleAnonymous.DailyLimit() != 3 || RoleNormal.DailyLimit() != 30 {
		t.Fatal("anonymous/normal limits wrong")
	}
	if RoleUnlimited.DailyLimit() != 0 || RoleAdmin.DailyLimit() != 0 {
		t.Fatal("unlimited/admin must have no limit")
	}
	if !ValidRole("normal") || !ValidRole("unlimited") || !ValidRole("admin") || ValidRole("superuser") || ValidRole("anonymous") {
		t.Fatal("ValidRole must accept exactly the three account roles")
	}
}

func TestDayWindow(t *testing.T) {
	day, reset := dayWindow(time.Date(2026, 3, 15, 23, 59, 59, 0, time.UTC))
	if day.Hour() != 0 || day.Day() != 15 {
		t.Fatalf("day = %v", day)
	}
	if reset.Day() != 16 || reset.Hour() != 0 {
		t.Fatalf("reset = %v", reset)
	}
}
