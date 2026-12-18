// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
)

// Helper to sign a JWS token with an existing ECDSA P-256 key.
func signES256Token(t *testing.T, priv *ecdsa.PrivateKey, claims LicenseClaims, kid string) string {
	header := LicenseHeader{
		Alg: AlgES256,
		Kid: kid,
		Typ: "JWT",
	}

	headerBytes, _ := json.Marshal(header)
	payloadBytes, _ := json.Marshal(claims)

	headerB64 := base64.RawURLEncoding.EncodeToString(headerBytes)
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := headerB64 + "." + payloadB64

	hash := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, hash[:])
	if err != nil {
		t.Fatalf("failed to sign ecdsa hash: %v", err)
	}

	// 64-byte raw signature: 32 bytes R || 32 bytes S
	rBytes := r.Bytes()
	sBytes := s.Bytes()
	sigBytes := make([]byte, 64)
	copy(sigBytes[32-len(rBytes):32], rBytes)
	copy(sigBytes[64-len(sBytes):64], sBytes)

	sigB64 := base64.RawURLEncoding.EncodeToString(sigBytes)
	return signingInput + "." + sigB64
}

// Helper to generate an ECDSA P-256 test key pair and sign a JWS token.
func generateES256Token(t *testing.T, claims LicenseClaims, kid string) (string, *ecdsa.PrivateKey) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate ecdsa key: %v", err)
	}
	return signES256Token(t, priv, claims, kid), priv
}

// Helper to sign a JWS token with an existing Ed25519 key.
func signEdDSAToken(t *testing.T, priv ed25519.PrivateKey, claims LicenseClaims, kid string) string {
	header := LicenseHeader{
		Alg: AlgEdDSA,
		Kid: kid,
		Typ: "JWT",
	}

	headerBytes, _ := json.Marshal(header)
	payloadBytes, _ := json.Marshal(claims)

	headerB64 := base64.RawURLEncoding.EncodeToString(headerBytes)
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := headerB64 + "." + payloadB64

	sigBytes := ed25519.Sign(priv, []byte(signingInput))
	sigB64 := base64.RawURLEncoding.EncodeToString(sigBytes)
	return signingInput + "." + sigB64
}

// Helper to generate an Ed25519 test key pair and sign a JWS token.
func generateEdDSAToken(t *testing.T, claims LicenseClaims, kid string) (string, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate ed25519 key: %v", err)
	}
	_ = pub
	return signEdDSAToken(t, priv, claims, kid), priv
}

// 1. Valid Offline License Verification (ES256 & EdDSA)
func TestEE01_ValidLicenseVerification(t *testing.T) {
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	claims := LicenseClaims{
		LicenseID:             "lic-test-001",
		CustomerID:            "cust-enterprise-bank",
		Edition:               "enterprise",
		Entitlements:          []string{"all", "guardium_sync", "sso"},
		IssuedAt:              now.Add(-24 * time.Hour).Unix(),
		NotBefore:             now.Add(-24 * time.Hour).Unix(),
		ExpiresAt:             now.Add(365 * 24 * time.Hour).Unix(),
		GracePeriodDays:       14,
		DeploymentID:          "deploy-prod-01",
		NodeBindings:          []string{"*"},
		MaxMonitoredDatabases: 50,
	}

	// 1.1 ES256 Signature Verification
	tokenES, privES := generateES256Token(t, claims, "key-es256-1")
	_ = keyStore.AddPublicKey("key-es256-1", &privES.PublicKey)

	parsedES, err := ValidateToken(tokenES, keyStore, now, "deploy-prod-01", "node-1", time.Time{})
	if err != nil {
		t.Fatalf("expected valid ES256 license to pass, got: %v", err)
	}
	if parsedES.LicenseID != "lic-test-001" || parsedES.CustomerID != "cust-enterprise-bank" {
		t.Fatalf("claims mismatch: %+v", parsedES)
	}

	// 1.2 EdDSA Signature Verification
	tokenEd, privEd := generateEdDSAToken(t, claims, "key-eddsa-1")
	_ = keyStore.AddPublicKey("key-eddsa-1", privEd.Public())

	parsedEd, err := ValidateToken(tokenEd, keyStore, now, "deploy-prod-01", "node-1", time.Time{})
	if err != nil {
		t.Fatalf("expected valid EdDSA license to pass, got: %v", err)
	}
	if parsedEd.LicenseID != "lic-test-001" {
		t.Fatalf("claims mismatch: %+v", parsedEd)
	}
}

// 2. Tampered Signature & Payload Corruption
func TestEE01_TamperedSignatureAndPayload(t *testing.T) {
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	claims := LicenseClaims{
		LicenseID:  "lic-tamper-01",
		CustomerID: "cust-tamper",
		Edition:    "enterprise",
		IssuedAt:   now.Add(-1 * time.Hour).Unix(),
		ExpiresAt:  now.Add(24 * time.Hour).Unix(),
	}

	token, priv := generateES256Token(t, claims, "key-es")
	_ = keyStore.AddPublicKey("key-es", &priv.PublicKey)

	parts := strings.Split(token, ".")

	// 2.1 Corrupted signature - deterministically alter the FIRST base64
	// character so the decoded signature bytes provably differ. (Replacing the
	// last two characters with "AA" was a 1-in-4096 flake: an ES256 signature
	// whose base64 happened to already end in "AA" was left unmodified and
	// validated successfully.)
	tamperedSigBytes := []byte(parts[2])
	if tamperedSigBytes[0] == 'A' {
		tamperedSigBytes[0] = 'B'
	} else {
		tamperedSigBytes[0] = 'A'
	}
	tamperedToken := parts[0] + "." + parts[1] + "." + string(tamperedSigBytes)
	if _, err := ValidateToken(tamperedToken, keyStore, now, "", "", time.Time{}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature on tampered signature, got: %v", err)
	}

	// 2.2 Corrupted payload (attacker attempts to increase max databases)
	claims.MaxMonitoredDatabases = 9999
	tamperedPayloadBytes, _ := json.Marshal(claims)
	tamperedPayloadB64 := base64.RawURLEncoding.EncodeToString(tamperedPayloadBytes)
	tamperedToken2 := parts[0] + "." + tamperedPayloadB64 + "." + parts[2]
	if _, err := ValidateToken(tamperedToken2, keyStore, now, "", "", time.Time{}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature on modified payload, got: %v", err)
	}
}

// 3. Prohibited Algorithm 'none' and Unsupported Algorithms
func TestEE01_ProhibitedAlgorithms(t *testing.T) {
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	claims := LicenseClaims{
		LicenseID:  "lic-alg-test",
		CustomerID: "cust-1",
		Edition:    "enterprise",
	}
	claimsB64 := base64.RawURLEncoding.EncodeToString([]byte(`{"license_id":"1","customer_id":"c","edition":"ee"}`))

	// 3.1 Prohibited algorithm 'none'
	headerNone := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","kid":"test"}`))
	tokenNone := headerNone + "." + claimsB64 + "."
	if _, err := ValidateToken(tokenNone, keyStore, now, "", "", time.Time{}); !errors.Is(err, ErrAlgorithmNoneForbidden) {
		t.Fatalf("expected ErrAlgorithmNoneForbidden, got: %v", err)
	}

	// 3.2 Unsupported algorithm (HS256 symmetric or RSA)
	headerHS := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","kid":"test"}`))
	tokenHS := headerHS + "." + claimsB64 + ".c2lnbmF0dXJl"
	if _, err := ValidateToken(tokenHS, keyStore, now, "", "", time.Time{}); !errors.Is(err, ErrUnsupportedAlgorithm) {
		t.Fatalf("expected ErrUnsupportedAlgorithm, got: %v", err)
	}

	// 3.3 Unknown key ID
	tokenES, priv := generateES256Token(t, claims, "unknown-kid-999")
	_ = keyStore.AddPublicKey("known-kid", &priv.PublicKey)
	if _, err := ValidateToken(tokenES, keyStore, now, "", "", time.Time{}); !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("expected ErrUnknownKeyID on unknown kid, got: %v", err)
	}
}

// 4. Time Window and Expiry Checks (not-before, expired, grace period)
func TestEE01_TimeWindowValidation(t *testing.T) {
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	// 4.1 Not yet valid (future not_before)
	claimsFuture := LicenseClaims{
		LicenseID:  "lic-future",
		CustomerID: "cust-1",
		Edition:    "enterprise",
		NotBefore:  now.Add(24 * time.Hour).Unix(),
		ExpiresAt:  now.Add(48 * time.Hour).Unix(),
	}
	tokenFuture, priv := generateES256Token(t, claimsFuture, "key-1")
	_ = keyStore.AddPublicKey("key-1", &priv.PublicKey)

	if _, err := ValidateToken(tokenFuture, keyStore, now, "", "", time.Time{}); !errors.Is(err, ErrLicenseNotYetValid) {
		t.Fatalf("expected ErrLicenseNotYetValid, got: %v", err)
	}

	// 4.2 Expired beyond grace period
	claimsExpired := LicenseClaims{
		LicenseID:       "lic-expired",
		CustomerID:      "cust-1",
		Edition:         "enterprise",
		NotBefore:       now.Add(-30 * 24 * time.Hour).Unix(),
		ExpiresAt:       now.Add(-10 * 24 * time.Hour).Unix(),
		GracePeriodDays: 5, // Expired 10 days ago with 5 days grace -> total expired
	}
	tokenExpired := signES256Token(t, priv, claimsExpired, "key-1")
	if _, err := ValidateToken(tokenExpired, keyStore, now, "", "", time.Time{}); !errors.Is(err, ErrLicenseExpired) {
		t.Fatalf("expected ErrLicenseExpired, got: %v", err)
	}

	// 4.3 Expired but within grace period
	claimsGrace := LicenseClaims{
		LicenseID:       "lic-grace",
		CustomerID:      "cust-1",
		Edition:         "enterprise",
		NotBefore:       now.Add(-30 * 24 * time.Hour).Unix(),
		ExpiresAt:       now.Add(-2 * 24 * time.Hour).Unix(),
		GracePeriodDays: 14, // 12 days of grace remaining
	}
	tokenGrace := signES256Token(t, priv, claimsGrace, "key-1")
	parsedGrace, err := ValidateToken(tokenGrace, keyStore, now, "", "", time.Time{})
	if err != nil {
		t.Fatalf("expected token in grace period to be parsed, got: %v", err)
	}
	if parsedGrace.LicenseID != "lic-grace" {
		t.Fatal("expected parsed grace token")
	}
}

// 5. System Clock Rollback Protection
func TestEE01_SystemClockRollbackDetection(t *testing.T) {
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	claims := LicenseClaims{
		LicenseID:  "lic-clock",
		CustomerID: "cust-1",
		Edition:    "enterprise",
		NotBefore:  now.Add(-48 * time.Hour).Unix(),
		ExpiresAt:  now.Add(48 * time.Hour).Unix(),
	}
	token, priv := generateES256Token(t, claims, "key-1")
	_ = keyStore.AddPublicKey("key-1", &priv.PublicKey)

	// Recorded last_seen_time is 1 hour in the future relative to 'now' (simulating clock rolled back by 1 hour)
	futureLastSeen := now.Add(1 * time.Hour)
	_, err := ValidateToken(token, keyStore, now, "", "", futureLastSeen)
	if !errors.Is(err, ErrClockRollbackDetected) {
		t.Fatalf("expected ErrClockRollbackDetected, got: %v", err)
	}

	// Minor clock jitter within 5 minutes allowance should pass
	slightJitter := now.Add(2 * time.Minute)
	_, err = ValidateToken(token, keyStore, now, "", "", slightJitter)
	if err != nil {
		t.Fatalf("minor clock jitter within 5 min should pass, got: %v", err)
	}
}

// 6. Deployment and Node Bindings Validation
func TestEE01_DeploymentAndNodeBindings(t *testing.T) {
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	claims := LicenseClaims{
		LicenseID:    "lic-bind",
		CustomerID:   "cust-1",
		Edition:      "enterprise",
		DeploymentID: "cluster-alpha",
		NodeBindings: []string{"node-01", "node-02"},
		ExpiresAt:    now.Add(24 * time.Hour).Unix(),
	}
	token, priv := generateES256Token(t, claims, "key-1")
	_ = keyStore.AddPublicKey("key-1", &priv.PublicKey)

	// 6.1 Correct deployment and allowed node
	_, err := ValidateToken(token, keyStore, now, "cluster-alpha", "node-01", time.Time{})
	if err != nil {
		t.Fatalf("expected matching deployment and node to pass: %v", err)
	}

	// 6.2 Mismatched deployment ID
	_, err = ValidateToken(token, keyStore, now, "cluster-beta", "node-01", time.Time{})
	if !errors.Is(err, ErrDeploymentMismatch) {
		t.Fatalf("expected ErrDeploymentMismatch, got: %v", err)
	}

	// 6.3 Disallowed node ID
	_, err = ValidateToken(token, keyStore, now, "cluster-alpha", "node-09", time.Time{})
	if !errors.Is(err, ErrNodeBindingMismatch) {
		t.Fatalf("expected ErrNodeBindingMismatch, got: %v", err)
	}
}

// 7. Atomic Upload, Limit Enforcement, and Preserving Current License on Error
func TestEE01_AtomicUploadAndLimitEnforcement(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	// Register 3 active database assets
	for i := 1; i <= 3; i++ {
		_ = repo.RegisterAsset(ctx, &metadata.Asset{
			ID:         fmt.Sprintf("db-%d", i),
			Name:       fmt.Sprintf("Prod DB %d", i),
			SourceType: metadata.SourceTypeKinesis,
			SourceID:   "kin-1",
			Engine:     "postgresql",
			Host:       "10.0.0.1",
			Port:       5432,
			DBName:     fmt.Sprintf("prod_%d", i),
			Status:     "active",
		})
	}

	mgr := NewLicenseManager(repo, keyStore, "deploy-1", "node-1")
	if err := mgr.Init(ctx); err != nil {
		t.Fatalf("mgr init failed: %v", err)
	}

	// 7.1 Upload license with max_monitored_databases = 5 (passes)
	claims5 := LicenseClaims{
		LicenseID:             "lic-5",
		CustomerID:            "cust-1",
		Edition:               "enterprise",
		MaxMonitoredDatabases: 5,
		ExpiresAt:             now.Add(30 * 24 * time.Hour).Unix(),
	}
	token5, priv := generateES256Token(t, claims5, "k1")
	_ = keyStore.AddPublicKey("k1", &priv.PublicKey)

	status, err := mgr.UploadLicense(ctx, token5, "admin@corp.internal")
	if err != nil {
		t.Fatalf("expected upload to succeed: %v", err)
	}
	if !status.Valid || !status.Active || status.MaxMonitoredDatabases != 5 || status.CurrentMonitoredDatabases != 3 {
		t.Fatalf("unexpected status after upload: %+v", status)
	}

	// 7.2 A license smaller than the limit (2 < 3 active) is NOT REJECTED: it activates, the overage warning is returned and the audit record says so.
	claims2 := LicenseClaims{
		LicenseID:             "lic-2",
		CustomerID:            "cust-1",
		Edition:               "enterprise",
		MaxMonitoredDatabases: 2,
		ExpiresAt:             now.Add(30 * 24 * time.Hour).Unix(),
	}
	token2 := signES256Token(t, priv, claims2, "k1")
	st2, err := mgr.UploadLicense(ctx, token2, "admin@corp.internal")
	if err != nil {
		t.Fatalf("undersized license must be accepted with a warning, got: %v", err)
	}
	if st2.LicenseID != "lic-2" || st2.Edition != "enterprise" || !st2.Active || st2.MessageCode != MessageOverEntitlement ||
		st2.OverEntitlement == nil || st2.OverEntitlement.Current != 3 || st2.OverEntitlement.Max != 2 || st2.OverEntitlement.Simulated {
		t.Fatalf("undersized license status: %+v (over=%+v)", st2, st2.OverEntitlement)
	}
	if !mgr.IsEnterprise() {
		t.Fatal("Enterprise must stay on with an undersized license")
	}
	audits, _ := mgr.GetAuditLogs(ctx, 5)
	if len(audits) == 0 || audits[0].Action != "activate" || audits[0].LicenseID != "lic-2" || !strings.Contains(audits[0].Details, "accepted below current usage: 3 monitored databases > limit 2") {
		t.Fatalf("audit must record the undersized activation: %+v", audits)
	}

	// Restore: when the 5-seat license is loaded again the overage ends (the rest of the test continues on lic-5).
	if st5, err := mgr.UploadLicense(ctx, token5, "admin@corp.internal"); err != nil || st5.OverEntitlement != nil || st5.MessageCode != MessageActive {
		t.Fatalf("re-upload of lic-5: %+v, %v", st5, err)
	}

	// 7.3 verify current active license is lic-5
	currentStatus, err := mgr.GetStatus(ctx)
	if err != nil {
		t.Fatalf("failed to get status: %v", err)
	}
	if currentStatus.LicenseID != "lic-5" {
		t.Fatalf("expected active license to remain 'lic-5', got: %s", currentStatus.LicenseID)
	}

	// 7.4 Check adding assets when limit reached
	if err := mgr.CheckAssetLimit(ctx, 1); err != nil { // 3 + 1 = 4 <= 5 -> ok
		t.Fatalf("expected adding 1 asset to be within limit: %v", err)
	}
	if err := mgr.CheckAssetLimit(ctx, 3); !errors.Is(err, ErrAssetLimitExceeded) { // 3 + 3 = 6 > 5 -> exceed
		t.Fatalf("expected ErrAssetLimitExceeded when adding 3 assets, got: %v", err)
	}

	// 7.5 Restart simulation: create a new manager pointing to the same repository
	mgrRestarted := NewLicenseManager(repo, keyStore, "deploy-1", "node-1")
	if err := mgrRestarted.Init(ctx); err != nil {
		t.Fatalf("restarted manager init failed: %v", err)
	}
	restartedStatus, err := mgrRestarted.GetStatus(ctx)
	if err != nil {
		t.Fatalf("failed to get status after restart: %v", err)
	}
	if restartedStatus.LicenseID != "lic-5" || !restartedStatus.Active {
		t.Fatalf("expected active license to persist across restart, got: %+v", restartedStatus)
	}
}

// 8. Key Rotation Test
func TestEE01_KeyRotation(t *testing.T) {
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	// Initial key
	claims1 := LicenseClaims{LicenseID: "lic-old", CustomerID: "cust", Edition: "enterprise", ExpiresAt: now.Add(24 * time.Hour).Unix()}
	tokenOld, privOld := generateES256Token(t, claims1, "kid-2026-v1")
	_ = keyStore.AddPublicKey("kid-2026-v1", &privOld.PublicKey)

	// Rotated key
	claims2 := LicenseClaims{LicenseID: "lic-new", CustomerID: "cust", Edition: "enterprise", ExpiresAt: now.Add(24 * time.Hour).Unix()}
	tokenNew, privNew := generateES256Token(t, claims2, "kid-2026-v2")
	_ = keyStore.AddPublicKey("kid-2026-v2", &privNew.PublicKey)

	// Both keys are trusted during overlap period
	if _, err := ValidateToken(tokenOld, keyStore, now, "", "", time.Time{}); err != nil {
		t.Fatalf("tokenOld must be valid during overlap: %v", err)
	}
	if _, err := ValidateToken(tokenNew, keyStore, now, "", "", time.Time{}); err != nil {
		t.Fatalf("tokenNew must be valid: %v", err)
	}

	// Revoke old key
	keyStore.RemovePublicKey("kid-2026-v1")
	if _, err := ValidateToken(tokenOld, keyStore, now, "", "", time.Time{}); !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("expected ErrUnknownKeyID after revoking old key, got: %v", err)
	}
	// New key remains valid
	if _, err := ValidateToken(tokenNew, keyStore, now, "", "", time.Time{}); err != nil {
		t.Fatalf("tokenNew must remain valid: %v", err)
	}
}
