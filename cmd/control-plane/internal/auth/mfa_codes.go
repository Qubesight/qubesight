// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

// Recovery codes: single-use codes that rescue the login if the authenticator device is lost. 10 of them; each 10 characters (XXXXX-XXXXX),
// confusable characters (0/O, 1/I/L, U) are not in the alphabet: 30 symbols -> ~49 bits. The plain text is shown to the user only at the moment it is generated;
// what is stored is an HMAC digest with the server key (even if the database alone is captured the codes cannot be tried offline).
const (
	recoveryCodeCount  = 10
	recoveryCodeLength = 10
	recoveryAlphabet   = "ABCDEFGHJKMNPQRSTVWXYZ23456789"
)

// randomRecoveryCode produces a code from the alphabet with uniform distribution (rejection sampling).
func randomRecoveryCode() (string, error) {
	out := make([]byte, 0, recoveryCodeLength)
	buf := make([]byte, 32)
	limit := byte(256 - 256%len(recoveryAlphabet)) // 240: a multiple of 30; above it is discarded, so there is no modulo bias
	for len(out) < recoveryCodeLength {
		if _, err := io.ReadFull(rand.Reader, buf); err != nil {
			return "", fmt.Errorf("recovery code: %w", err)
		}
		for _, b := range buf {
			if b >= limit {
				continue
			}
			out = append(out, recoveryAlphabet[int(b)%len(recoveryAlphabet)])
			if len(out) == recoveryCodeLength {
				break
			}
		}
	}
	return string(out), nil
}

func formatRecoveryCode(canonical string) string {
	if len(canonical) != recoveryCodeLength {
		return canonical
	}
	return canonical[:5] + "-" + canonical[5:]
}

// GenerateRecoveryCodes produces the new codes ("XXXXX-XXXXX") to be shown to the user once; all are different from each other.
func GenerateRecoveryCodes() ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, recoveryCodeCount)
	for len(out) < recoveryCodeCount {
		c, err := randomRecoveryCode()
		if err != nil {
			return nil, err
		}
		if seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, formatRecoveryCode(c))
	}
	return out, nil
}

// NormalizeRecoveryCode reduces the code the user typed (lower case, spaces, hyphens allowed) to the canonical form; false if the format or alphabet does not fit.
func NormalizeRecoveryCode(s string) (string, bool) {
	s = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(s)))
	if len(s) != recoveryCodeLength {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(recoveryAlphabet, s[i]) < 0 {
			return "", false
		}
	}
	return s, true
}

// recoveryKey is the sub-key derived from the MFA key (see mfaKey) for MFA recovery digests (if the key changes the codes become invalid too; it is documented).
func recoveryKey() []byte {
	m := hmac.New(sha256.New, mfaKey())
	_, _ = m.Write([]byte("qubesight/mfa/recovery/v1"))
	return m.Sum(nil)
}

// recoveryCodeHash is the stored digest of the code (bound to the user): the same code does not give the same digest on another account.
func recoveryCodeHash(userID, canonical string) string {
	m := hmac.New(sha256.New, recoveryKey())
	_, _ = m.Write([]byte(userID))
	_, _ = m.Write([]byte{0})
	_, _ = m.Write([]byte(canonical))
	return hex.EncodeToString(m.Sum(nil))
}
