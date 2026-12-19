package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"
)

// TOTP parameters (RFC 6238): SHA-1, 30-second step, 6 digits.
const (
	totpPeriod = 30
	totpDigits = 6
	totpSkew   = 1 // accepted steps before/after the current one
)

// base32NoPadding is the RFC 4648 base32 alphabet without padding, as used by
// authenticator apps for shared secrets.
var base32NoPadding = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateTOTPSecret returns a new 160-bit random secret, base32-encoded
// (32 characters) for manual entry into authenticator apps.
func GenerateTOTPSecret() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("totp secret: %w", err)
	}
	return base32NoPadding.EncodeToString(b), nil
}

// TOTPCode computes the RFC 6238 code for a base32 secret at time t.
func TOTPCode(secretB32 string, t time.Time) (string, error) {
	secret, err := base32NoPadding.DecodeString(strings.ToUpper(strings.TrimSpace(secretB32)))
	if err != nil {
		return "", fmt.Errorf("totp secret decode: %w", err)
	}
	counter := uint64(t.UTC().Unix() / totpPeriod)
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, counter)
	mac := hmac.New(sha1.New, secret)
	mac.Write(buf)
	sum := mac.Sum(nil)
	// Dynamic truncation (RFC 4226).
	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset])&0x7f)<<24 |
		uint32(sum[offset+1])<<16 |
		uint32(sum[offset+2])<<8 |
		uint32(sum[offset+3])
	mod := uint32(1)
	for i := 0; i < totpDigits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", totpDigits, code%mod), nil
}

// VerifyTOTP checks a 6-digit code against the secret within ±totpSkew steps.
// Comparison is constant-time.
func VerifyTOTP(secretB32, code string, t time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return false
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return false
		}
	}
	for step := -totpSkew; step <= totpSkew; step++ {
		want, err := TOTPCode(secretB32, t.Add(time.Duration(step*totpPeriod)*time.Second))
		if err != nil {
			return false
		}
		if constantTimeEqual(want, code) {
			return true
		}
	}
	return false
}

// OTPAuthURI builds the otpauth:// enrollment URI shown to the user. The
// label parts are query-escaped so '@' and friends are percent-encoded as
// authenticator apps expect (issuer is a constant and emails are validated
// to contain no spaces, so QueryEscape's '+' for space cannot occur).
func OTPAuthURI(secretB32, account, issuer string) string {
	label := url.QueryEscape(issuer) + ":" + url.QueryEscape(account)
	q := url.Values{}
	q.Set("secret", secretB32)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// recoveryAlphabet avoids ambiguous characters (0/O, 1/I/l) for hand entry.
const recoveryAlphabet = "23456789abcdefghjkmnpqrstuvwxyz"

// GenerateRecoveryCodes returns n single-use recovery codes in
// xxxx-xxxx-xxxx form (~59 bits of entropy each).
func GenerateRecoveryCodes(n int) ([]string, error) {
	codes := make([]string, 0, n)
	for i := 0; i < n; i++ {
		var b strings.Builder
		for j := 0; j < 12; j++ {
			if j > 0 && j%4 == 0 {
				b.WriteByte('-')
			}
			idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(recoveryAlphabet))))
			if err != nil {
				return nil, fmt.Errorf("recovery code: %w", err)
			}
			b.WriteByte(recoveryAlphabet[idx.Int64()])
		}
		codes = append(codes, b.String())
	}
	return codes, nil
}

// IsRecoveryCodeShape reports whether a submitted code has the recovery-code
// shape (as opposed to a 6-digit TOTP code).
func IsRecoveryCodeShape(code string) bool {
	return strings.Count(code, "-") == 2 && len(code) == 14
}
