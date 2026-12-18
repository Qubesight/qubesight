// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

// SignToken produces the content of an offline license file (.lic): a JWS whose header is `alg: EdDSA`, `kid: DefaultRootKeyID`, signed with the RELEASE SIGNING key.
// Only the publisher tool (qubesight-patch license) uses it; the private key never enters the product. The product verifies this file with ValidateToken and with the signing key
// embedded in the product (NewEmbeddedTrustedKeyStore).
func SignToken(priv ed25519.PrivateKey, claims LicenseClaims) (string, error) {
	return SignTokenKID(priv, DefaultRootKeyID, claims)
}

// SignTokenKID is the form of SignToken that chooses the key ID (kid) in the header. It is only for tests and end-to-end test licenses
// (a disposable test key, kid = the key's own ID; only a `-tags qs_testlicense` build or a fake channel accepts it).
func SignTokenKID(priv ed25519.PrivateKey, kid string, claims LicenseClaims) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("licence signing key must be an Ed25519 private key")
	}
	if strings.TrimSpace(claims.LicenseID) == "" || strings.TrimSpace(claims.CustomerID) == "" || strings.TrimSpace(claims.Edition) == "" {
		return "", errors.New("license_id, customer_id and edition are required")
	}
	if claims.Entitlements == nil {
		claims.Entitlements = []string{}
	}
	h, err := json.Marshal(LicenseHeader{Alg: AlgEdDSA, Kid: kid, Typ: "JWT"})
	if err != nil {
		return "", err
	}
	p, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	input := enc.EncodeToString(h) + "." + enc.EncodeToString(p)
	return input + "." + enc.EncodeToString(ed25519.Sign(priv, []byte(input))), nil
}
