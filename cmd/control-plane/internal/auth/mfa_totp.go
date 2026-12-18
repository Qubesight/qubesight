// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- RFC 6238's default algorithm; all authenticator apps interoperate with HMAC-SHA1
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
)

// TOTP (RFC 6238 / HOTP RFC 4226): the first method of the built-in two-step verification. The parameters are the defaults of Google Authenticator, Microsoft Authenticator,
// Apple Passwords, 1Password, Bitwarden and Authy; for that reason they are NOT configurable (an incompatible choice would lock the user out).
const (
	totpDigits      = 6
	totpPeriodSecs  = 30
	totpSecretBytes = 20 // 160 bits (RFC 4226 section 4 recommendation)
	totpSkewSteps   = 1  // +/-30 s clock skew
)

var totpB32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// mfaNow is the clock of the verification (pinned in tests).
var mfaNow = time.Now

// NewTOTPSecret generates a new shared secret (160 bits, unpadded uppercase base32).
func NewTOTPSecret() (string, error) {
	b := make([]byte, totpSecretBytes)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", fmt.Errorf("totp secret: %w", err)
	}
	return totpB32.EncodeToString(b), nil
}

// decodeTOTPSecret tolerates the formats a user may paste (lowercase, spaces, dashes).
func decodeTOTPSecret(s string) ([]byte, error) {
	s = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(s)))
	b, err := totpB32.DecodeString(s)
	if err != nil || len(b) < 10 {
		return nil, errors.New("invalid TOTP secret")
	}
	return b, nil
}

// hotp applies the RFC 4226 section 5.3 dynamic truncation.
func hotp(key []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	m := hmac.New(sha1.New, key)
	_, _ = m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := (uint32(sum[off])&0x7f)<<24 | uint32(sum[off+1])<<16 | uint32(sum[off+2])<<8 | uint32(sum[off+3])
	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, bin%mod)
}

// TOTPStepAt is the 30 s time-step counter of an instant.
func TOTPStepAt(t time.Time) int64 { return t.Unix() / totpPeriodSecs }

// TOTPCodeAt generates the valid code at the given instant (for tests and offline tools; server verification uses MatchTOTP).
func TOTPCodeAt(secretB32 string, t time.Time) (string, error) {
	key, err := decodeTOTPSecret(secretB32)
	if err != nil {
		return "", err
	}
	step := TOTPStepAt(t)
	if step < 0 {
		return "", errors.New("time before epoch")
	}
	return hotp(key, uint64(step), totpDigits), nil
}

// NormalizeTOTPCode reduces the code a user typed (spaces/dashes allowed: "123 456") to six ASCII digits.
func NormalizeTOTPCode(s string) (string, bool) {
	s = strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(s))
	if len(s) != totpDigits {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return "", false
		}
	}
	return s, true
}

// MatchTOTP checks the code in constant time against the steps [now-1, now+1]. Only a step STRICTLY GREATER than lastStep is accepted: the code of the same or an older
// step does not pass a second time (replay/shoulder-surfing protection). It returns the matched step; the caller must store it atomically.
func MatchTOTP(secretB32, code string, now time.Time, lastStep int64) (int64, bool) {
	norm, ok := NormalizeTOTPCode(code)
	if !ok {
		return 0, false
	}
	key, err := decodeTOTPSecret(secretB32)
	if err != nil {
		return 0, false
	}
	cur := TOTPStepAt(now)
	matched := int64(-1)
	for d := int64(-totpSkewSteps); d <= totpSkewSteps; d++ { // all three steps are always computed (no early exit)
		step := cur + d
		if step < 0 {
			continue
		}
		eq := subtle.ConstantTimeCompare([]byte(hotp(key, uint64(step), totpDigits)), []byte(norm)) == 1
		if eq && step > lastStep && step > matched {
			matched = step
		}
	}
	if matched < 0 {
		return 0, false
	}
	return matched, true
}

// MFAIssuer is the provider name shown in the authenticator app (can be changed with QUBESIGHT_MFA_ISSUER: to tell apart several
// installations with the same user name).
func MFAIssuer() string {
	if v := strings.TrimSpace(os.Getenv("QUBESIGHT_MFA_ISSUER")); v != "" && len(v) <= 64 {
		return v
	}
	return "QubeSight"
}

// OTPAuthURI builds the "otpauth://" address for the QR/key entry of authenticator apps.
func OTPAuthURI(issuer, account, secretB32 string) string {
	q := url.Values{}
	q.Set("secret", secretB32)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(totpDigits))
	q.Set("period", fmt.Sprint(totpPeriodSecs))
	// url.Values writes a space as '+'; most otpauth parsers expect %20.
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}
