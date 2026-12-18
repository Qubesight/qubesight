// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/metadata"
)

func signTestToken(t *testing.T, priv *ecdsa.PrivateKey, claims license.LicenseClaims, kid string) string {
	header := license.LicenseHeader{Alg: license.AlgES256, Kid: kid, Typ: "JWT"}
	headerBytes, _ := json.Marshal(header)
	payloadBytes, _ := json.Marshal(claims)
	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(payloadBytes)
	h := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, h[:])
	if err != nil {
		t.Fatalf("sign error: %v", err)
	}
	rBytes, sBytes := r.Bytes(), s.Bytes()
	sigBytes := make([]byte, 64)
	copy(sigBytes[32-len(rBytes):32], rBytes)
	copy(sigBytes[64-len(sBytes):64], sBytes)
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sigBytes)
}

func TestLicenseHandler_GetAndUpload(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keyStore := license.NewTrustedKeyStore()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key gen error: %v", err)
	}
	_ = keyStore.AddPublicKey("k1", &priv.PublicKey)

	mgr := license.NewLicenseManager(repo, keyStore, "dep-1", "node-1")
	if err := mgr.Init(ctx); err != nil {
		t.Fatalf("init error: %v", err)
	}
	handler := NewLicenseHandler(mgr)

	// 1. Initial GET -> community edition
	req := httptest.NewRequest(http.MethodGet, "/api/v1/license", nil)
	w := httptest.NewRecorder()
	handler.HandleGetLicense(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var status license.LicenseStatus
	if err := json.NewDecoder(w.Body).Decode(&status); err != nil {
		t.Fatalf("decode status error: %v", err)
	}
	if status.Edition != "community" || status.Active {
		t.Fatalf("expected community inactive status, got %+v", status)
	}

	// 2. Upload valid license via JSON
	claims := license.LicenseClaims{
		LicenseID:             "lic-api-1",
		CustomerID:            "Enterprise Corp",
		Edition:               "enterprise",
		MaxMonitoredDatabases: 10,
		IssuedAt:              time.Now().Unix(),
		ExpiresAt:             time.Now().Add(30 * 24 * time.Hour).Unix(),
	}
	token := signTestToken(t, priv, claims, "k1")

	bodyBytes, _ := json.Marshal(map[string]string{"token": token})
	uploadReq := httptest.NewRequest(http.MethodPost, "/api/v1/license", bytes.NewReader(bodyBytes))
	uploadReq.Header.Set("Content-Type", "application/json")
	uploadReq.Header.Set("X-User-Email", "admin@enterprisecorp.com")
	w = httptest.NewRecorder()
	handler.HandleUploadLicense(w, uploadReq)
	if w.Code != http.StatusOK {
		t.Fatalf("upload expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var uploadedStatus license.LicenseStatus
	if err := json.NewDecoder(w.Body).Decode(&uploadedStatus); err != nil {
		t.Fatalf("decode uploaded status error: %v", err)
	}
	if uploadedStatus.LicenseID != "lic-api-1" || !uploadedStatus.Active {
		t.Fatalf("expected active lic-api-1, got %+v", uploadedStatus)
	}

	// 3. Upload via multipart form
	var b bytes.Buffer
	writer := multipart.NewWriter(&b)
	part, err := writer.CreateFormFile("license", "qubesight.lic")
	if err != nil {
		t.Fatalf("create form file error: %v", err)
	}
	_, _ = part.Write([]byte(token))
	_ = writer.Close()

	multipartReq := httptest.NewRequest(http.MethodPost, "/api/v1/license", &b)
	multipartReq.Header.Set("Content-Type", writer.FormDataContentType())
	w = httptest.NewRecorder()
	handler.HandleUploadLicense(w, multipartReq)
	if w.Code != http.StatusOK {
		t.Fatalf("multipart upload expected 200, got %d", w.Code)
	}

	// 4. Audit endpoint
	auditReq := httptest.NewRequest(http.MethodGet, "/api/v1/license/audit", nil)
	w = httptest.NewRecorder()
	handler.HandleGetLicenseAudit(w, auditReq)
	if w.Code != http.StatusOK {
		t.Fatalf("audit expected 200, got %d", w.Code)
	}
	var audits []metadata.LicenseAuditEntry
	if err := json.NewDecoder(w.Body).Decode(&audits); err != nil {
		t.Fatalf("decode audits error: %v", err)
	}
	if len(audits) < 2 {
		t.Fatalf("expected at least 2 audit entries, got %d", len(audits))
	}
}

func TestLicenseHandler_MarketplaceAndMetering(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keyStore := license.NewTrustedKeyStore()

	mgr := license.NewLicenseManager(repo, keyStore, "dep-cloud-1", "node-cloud-1")
	// The marketplace adapters are simulators and are not registered in production; the endpoint contract is tested with the simulator.
	mgr.RegisterMarketplaceAdapter(license.NewAWSMarketplaceAdapter())
	mgr.RegisterMarketplaceAdapter(license.NewAzureMarketplaceAdapter())
	mgr.RegisterMarketplaceAdapter(license.NewGCPMarketplaceAdapter())
	if err := mgr.Init(ctx); err != nil {
		t.Fatalf("init error: %v", err)
	}
	handler := NewLicenseHandler(mgr)

	// 1. Activate valid AWS marketplace subscription
	reqBody, _ := json.Marshal(map[string]string{
		"provider":        "aws_marketplace",
		"subscription_id": "sub-test-888",
		"plan_id":         "qubesight-ee-contract",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/license/marketplace", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.HandleMarketplaceActivate(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on marketplace activation, got %d: %s", w.Code, w.Body.String())
	}

	var status license.LicenseStatus
	if err := json.NewDecoder(w.Body).Decode(&status); err != nil {
		t.Fatalf("failed to decode status: %v", err)
	}
	if status.Provider != "aws_marketplace" || status.PlanID != "qubesight-ee-contract" {
		t.Fatalf("unexpected marketplace status: %+v", status)
	}

	// 2. Reject fake plan ID
	fakeBody, _ := json.Marshal(map[string]string{
		"provider":        "aws_marketplace",
		"subscription_id": "sub-fake",
		"plan_id":         "hacked-tier",
	})
	reqFake := httptest.NewRequest(http.MethodPost, "/api/v1/license/marketplace", bytes.NewReader(fakeBody))
	reqFake.Header.Set("Content-Type", "application/json")
	wFake := httptest.NewRecorder()
	handler.HandleMarketplaceActivate(wFake, reqFake)
	if wFake.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for fake plan ID, got %d", wFake.Code)
	}

	// 3. Metering status endpoint
	reqMeter := httptest.NewRequest(http.MethodGet, "/api/v1/license/metering", nil)
	wMeter := httptest.NewRecorder()
	handler.HandleGetMetering(wMeter, reqMeter)
	if wMeter.Code != http.StatusOK {
		t.Fatalf("expected 200 for metering status, got %d", wMeter.Code)
	}

	// 4. Metering flush endpoint
	reqFlush := httptest.NewRequest(http.MethodPost, "/api/v1/license/metering/flush", nil)
	wFlush := httptest.NewRecorder()
	handler.HandleFlushMetering(wFlush, reqFlush)
	if wFlush.Code != http.StatusOK {
		t.Fatalf("expected 200 for metering flush, got %d", wFlush.Code)
	}
}
