// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// ValidateToken parses, cryptographically verifies, and checks business rules for a license token.
func ValidateToken(
	rawToken string,
	keyStore *TrustedKeyStore,
	now time.Time,
	currentDeploymentID string,
	currentNodeID string,
	lastSeenTime time.Time,
) (*LicenseClaims, error) {
	rawToken = strings.TrimSpace(rawToken)
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, ErrInvalidTokenFormat
	}

	// 1. Decode and Validate Header
	headerBytes, err := base64DecodeRaw(parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: failed to decode JWS header: %v", ErrInvalidTokenFormat, err)
	}

	var header LicenseHeader
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, fmt.Errorf("%w: failed to parse JWS header: %v", ErrInvalidTokenFormat, err)
	}

	alg := strings.TrimSpace(header.Alg)
	if strings.EqualFold(alg, "none") {
		return nil, ErrAlgorithmNoneForbidden
	}
	if !AllowedAlgorithms[alg] {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedAlgorithm, alg)
	}

	if strings.TrimSpace(header.Kid) == "" {
		return nil, fmt.Errorf("%w: empty kid", ErrUnknownKeyID)
	}

	pubKey, ok := keyStore.GetPublicKey(header.Kid)
	if !ok {
		return nil, fmt.Errorf("%w: kid=%s", ErrUnknownKeyID, header.Kid)
	}

	// 2. Cryptographic Signature Verification
	sigBytes, err := base64DecodeRaw(parts[2])
	if err != nil {
		return nil, fmt.Errorf("%w: failed to decode signature: %v", ErrInvalidTokenFormat, err)
	}

	signingInput := parts[0] + "." + parts[1]

	switch alg {
	case AlgES256:
		ecdsaPub, ok := pubKey.(*ecdsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("%w: public key for kid=%s is not ECDSA", ErrInvalidSignature, header.Kid)
		}
		hash := sha256.Sum256([]byte(signingInput))
		if !verifyES256Signature(ecdsaPub, hash[:], sigBytes) {
			return nil, ErrInvalidSignature
		}

	case AlgEdDSA:
		edPub, ok := pubKey.(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("%w: public key for kid=%s is not Ed25519", ErrInvalidSignature, header.Kid)
		}
		if !ed25519.Verify(edPub, []byte(signingInput), sigBytes) {
			return nil, ErrInvalidSignature
		}
	}

	// 3. Decode Payload
	payloadBytes, err := base64DecodeRaw(parts[1])
	if err != nil {
		return nil, fmt.Errorf("%w: failed to decode payload: %v", ErrInvalidTokenFormat, err)
	}

	var claims LicenseClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, fmt.Errorf("%w: failed to parse claims: %v", ErrInvalidTokenFormat, err)
	}

	// 4. Validate Claims Structure
	if strings.TrimSpace(claims.LicenseID) == "" {
		return nil, fmt.Errorf("%w: license_id is required", ErrInvalidTokenFormat)
	}
	if strings.TrimSpace(claims.CustomerID) == "" {
		return nil, fmt.Errorf("%w: customer_id is required", ErrInvalidTokenFormat)
	}
	if strings.TrimSpace(claims.Edition) == "" {
		return nil, fmt.Errorf("%w: edition is required", ErrInvalidTokenFormat)
	}
	if claims.Provider == "" {
		claims.Provider = string(ProviderOffline)
	} else {
		claims.Provider = string(NormalizeProvider(claims.Provider))
	}
	if claims.OfferType == "" {
		claims.OfferType = string(OfferContract)
	}

	// 5. Time Window & Expiry Checks
	nowUnix := now.UTC().Unix()
	if claims.NotBefore > 0 && nowUnix < claims.NotBefore {
		return nil, fmt.Errorf("%w: effective from %s", ErrLicenseNotYetValid, time.Unix(claims.NotBefore, 0).UTC())
	}

	graceSec := int64(claims.GracePeriodDays) * 86400
	if claims.ExpiresAt > 0 && nowUnix > (claims.ExpiresAt+graceSec) {
		return nil, fmt.Errorf("%w: expired on %s (grace period: %d days)", ErrLicenseExpired, time.Unix(claims.ExpiresAt, 0).UTC(), claims.GracePeriodDays)
	}

	// 6. System Clock Rollback Check (5 min skew allowance)
	if !lastSeenTime.IsZero() {
		if now.Before(lastSeenTime.Add(-5 * time.Minute)) {
			return nil, fmt.Errorf("%w: current time %s is before recorded time %s", ErrClockRollbackDetected, now.Format(time.RFC3339), lastSeenTime.Format(time.RFC3339))
		}
	}

	// 7. Deployment ID Binding
	if claims.DeploymentID != "" && currentDeploymentID != "" {
		if claims.DeploymentID != currentDeploymentID {
			return nil, fmt.Errorf("%w: license deployment=%s, current=%s", ErrDeploymentMismatch, claims.DeploymentID, currentDeploymentID)
		}
	}

	// 8. Node ID Bindings
	// Cloud marketplace licenses are bound to fixed deployment identity; ephemeral pod/node replicas
	// must never invalidate the license during horizontal scale-out.
	isMarketplace := claims.Provider != string(ProviderOffline)
	if !isMarketplace && len(claims.NodeBindings) > 0 && currentNodeID != "" {
		allowed := false
		for _, b := range claims.NodeBindings {
			if b == "*" || b == currentNodeID {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, fmt.Errorf("%w: node %s not in allowed list %v", ErrNodeBindingMismatch, currentNodeID, claims.NodeBindings)
		}
	}

	return &claims, nil
}

func base64DecodeRaw(s string) ([]byte, error) {
	// Support raw URL encoding (no padding) and standard URL encoding
	if m := len(s) % 4; m != 0 {
		s += strings.Repeat("=", 4-m)
	}
	return base64.URLEncoding.DecodeString(s)
}

func verifyES256Signature(pub *ecdsa.PublicKey, hash, sig []byte) bool {
	// Try RFC 7515 raw 64-byte format (32-byte R || 32-byte S)
	if len(sig) == 64 {
		r := new(big.Int).SetBytes(sig[:32])
		s := new(big.Int).SetBytes(sig[32:])
		if ecdsa.Verify(pub, hash, r, s) {
			return true
		}
	}

	// Try ASN.1 DER format
	var asn1Sig struct {
		R, S *big.Int
	}
	if _, err := asn1.Unmarshal(sig, &asn1Sig); err == nil {
		if ecdsa.Verify(pub, hash, asn1Sig.R, asn1Sig.S) {
			return true
		}
	}

	return false
}
