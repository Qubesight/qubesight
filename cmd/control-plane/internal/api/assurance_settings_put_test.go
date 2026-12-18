// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"github.com/qubesight/control-plane/internal/capabilities"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/qubesight/control-plane/internal/buildinfo"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.139: settings PUTs do not overwrite the saved setting if there is no setting in the body, they return 400 (decodeJSONSettings).

func settingsDecode(t *testing.T, body string, v any, require ...string) (bool, *httptest.ResponseRecorder) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(body))
	return decodeJSONSettings(rec, req, v, require...), rec
}

// Four settings PUTs ({}, an unrelated field, non-object JSON) return 400 with the real middleware + PostgreSQL; the saved setting stays byte for byte the same.
// Normal saves (LDAP, SSO, SoD, cold tier) work as before through the same endpoints.
func TestSettingsPutsRejectBodiesWithoutSettingsAndKeepStoredConfig(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	e := newIdentityEnv(t)
	e.a.ColdTier = NewColdTierService(e.a)
	admin, code, _ := e.login("admin", "SecretAdminPass123!")
	if code != 200 || admin == "" {
		t.Fatalf("admin girişi: %d", code)
	}
	ctx := context.Background()
	// A saved cold tier setting (must not be turned off, the address/bucket/secret must not be deleted).
	if err := e.a.ColdTier.save(ctx, coldtier.Config{Mode: coldtier.ModeExternal, HotDays: 9, ColdYears: 2, Endpoint: "vault.example:9000", Bucket: "qs-keep-me",
		AccessKey: "AK", SecretKey: "stored-secret", LiveFinalizeHours: 12}.Normalize(), false); err != nil {
		t.Fatal(err)
	}
	coldRaw := func() string {
		var raw string
		if err := e.pg.QueryRowContext(ctx, `SELECT value::text FROM system_settings WHERE key = $1`, settingColdTier).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	// Saved LDAP / SSO / SoD settings: normal saves work.
	// SSO and separation-of-duties enforcement are Enterprise code: a Community build answers 501 for their routes (LDAP and the cold tier are in both builds).
	ee := buildinfo.EnterpriseCode
	if ee {
		if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/sod-policy", map[string]any{"enforce": false}); code != 200 {
			t.Fatalf("SoD {enforce:false} normal kaydı: %d %v", code, b)
		}
	} else if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/sod-policy", map[string]any{"enforce": false}); code != http.StatusNotImplemented || b["capability"] != "enterprise_auth" {
		t.Fatalf("Community: SoD must answer 501 enterprise_auth: %d %v", code, b)
	}
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", map[string]any{"enabled": false, "url": "ldaps://dir.example:636", "base_dn": "dc=keep,dc=me",
		"user_filter": "(&(objectClass=person)(uid={username}))", "username_attr": "uid"}); code != 200 {
		t.Fatalf("LDAP normal kaydı: %d %v", code, b)
	}
	if ee {
		if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/sso", map[string]any{"clear_client_secret": true}); code != 200 {
			t.Fatalf("SSO yalnız clear_client_secret kaydı kabul edilir (gövde çözümü): %d %v", code, b)
		}
		if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/sso", map[string]any{"enabled": false, "provider_name": "KeepMe", "issuer": "https://idp.keep.example", "client_id": "keep-client",
			"public_base_url": "https://qubesight.keep.example"}); code != 200 {
			t.Fatalf("SSO normal kaydı: %d %v", code, b)
		}
	} else if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/sso", map[string]any{"enabled": false}); code != http.StatusNotImplemented || b["capability"] != "enterprise_auth" {
		t.Fatalf("Community: SSO must answer 501 enterprise_auth: %d %v", code, b)
	}
	snapPaths := []string{"/api/v1/assurance/identity/ldap", "/api/v1/assurance/coldtier/config"}
	bodyPaths := []string{"/api/v1/assurance/coldtier/config", "/api/v1/assurance/identity/ldap"}
	if ee {
		snapPaths = append(snapPaths, "/api/v1/assurance/identity/sso", "/api/v1/assurance/identity/sod")
		bodyPaths = append(bodyPaths, "/api/v1/assurance/identity/sso", "/api/v1/assurance/identity/sod-policy")
	}
	snap := func() map[string]string {
		out := map[string]string{"cold": coldRaw()}
		for _, p := range snapPaths {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, p, nil)
			req.Header.Set("Authorization", "Bearer "+admin)
			req.RemoteAddr = "10.20.30.40:5555"
			e.h.ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatalf("GET %s: %d %s", p, rec.Code, rec.Body.String())
			}
			out[p] = rec.Body.String()
		}
		out["ldap_store"] = toJSON(e.store.LDAPConfig())
		out["sso_store"] = toJSON(e.store.SSOConfig())
		out["sod_store"] = toJSON(e.store.SoD())
		return out
	}
	before := snap()
	if !strings.Contains(before["/api/v1/assurance/coldtier/config"], `"qs-keep-me"`) || !strings.Contains(before["/api/v1/assurance/identity/ldap"], "dc=keep,dc=me") ||
		(ee && !strings.Contains(before["/api/v1/assurance/identity/sso"], "KeepMe")) {
		t.Fatalf("başlangıç ayarları beklenen gibi değil: %v", before)
	}
	bodies := []string{`{}`, `{"x":1}`, `{"x":1,"y":{"z":2}}`, `[]`, `"mode"`, `5`, `null`}
	for _, p := range bodyPaths {
		for _, body := range bodies {
			req := httptest.NewRequest(http.MethodPut, p, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+admin)
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = "10.20.30.40:5555"
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT %s %s: HTTP %d, 400 beklenirdi: %s", p, body, rec.Code, rec.Body.String())
			}
			b := rec.Body.String()
			if !strings.Contains(b, `"error_en"`) {
				t.Fatalf("PUT %s %s: iki dilli mesaj beklenirdi: %s", p, body, b)
			}
			if strings.HasPrefix(body, "{") && (!strings.Contains(b, "kayıtlı ayar değiştirilmedi") || !strings.Contains(b, "stored settings were not changed")) {
				t.Fatalf("PUT %s %s: 'kayıtlı ayar değiştirilmedi' iki dilde beklenirdi: %s", p, body, b)
			}
		}
	}
	// The cold tier also requires "mode": there is another setting but no mode.
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/coldtier/config", map[string]any{"hot_days": 30}); code != 400 || !strings.Contains(toJSON(b), "mode") || b["error_en"] == nil {
		t.Fatalf("mode'suz soğuk katman kaydı 400 ve iki dilli olmalı: %d %v", code, b)
	}
	after := snap()
	delete(before, "/api/v1/assurance/identity/sod") // the SoD report carries the generation time; compared with the saved policy sod_store
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s değişti:\n önce:  %s\n sonra: %s", k, v, after[k])
		}
	}
	// Rejected requests still give 401/403 to an unauthorised (roleless) user: the role check runs before the body check.
	if code, _, _ := e.call("", "PUT", "/api/v1/assurance/identity/ldap", map[string]any{}); code != 401 {
		t.Fatalf("oturumsuz istek 401 olmalı: %d", code)
	}
	// The normal cold tier save: works with mode (turning off).
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/coldtier/config", map[string]any{"mode": "off"}); code != 200 || b["mode"] != "off" {
		t.Fatalf("mode:off normal kaydı: %d %v", code, b)
	}
}

// 2.0.139: if the cluster lock was lost during the round the round's error is not written to the node record (and the cold_lag|error alarm); while the lock is held the real error is written.
func TestColdRunErrorCounts(t *testing.T) {
	if !coldRunErrorCounts(false) {
		t.Fatal("kilit tutuluyken hata kaydedilmeli")
	}
	if coldRunErrorCounts(true) {
		t.Fatal("kilit yitirilmişse hata kaydedilmemeli")
	}
}

// A real cluster lock: when the session is killed with pg_terminate_backend Alive returns an error ("lock session check failed"), so runOnce counts the lock as lost.
func TestColdLostLockSessionIsDetectedAsLost(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	key := lockColdTier + 139
	lock, ok, err := clusterTryLockFenced(ctx, pg, key)
	if err != nil || !ok {
		t.Fatalf("kilit alınamadı: %v %v", ok, err)
	}
	defer lock.Release()
	if lock.Alive(ctx) != nil || !coldRunErrorCounts(lock.Alive(ctx) != nil) {
		t.Fatal("tutulan kilit canlı sayılmalı ve hata kaydedilmeli")
	}
	killColdLockHolder(t, pg, key)
	aerr := lock.Alive(ctx)
	if aerr == nil {
		t.Fatal("oturumu sonlandırılan kilit yitirilmiş sayılmalı")
	}
	if coldRunErrorCounts(aerr != nil) {
		t.Fatal("yitirilen kilitte hata kaydedilmemeli")
	}
}

func killColdLockHolder(t *testing.T, pg *sql.DB, key int64) {
	t.Helper()
	hi, lo := advisoryKeyParts(key)
	var n int
	if err := pg.QueryRow(`SELECT count(*) FROM (SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND granted AND classid::bigint = $1 AND objid::bigint = $2 AND objsubid = 1 AND pid <> pg_backend_pid()) x`, hi, lo).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("kilidi tutan oturum bulunamadı")
	}
	time.Sleep(300 * time.Millisecond)
}

// runOnce end to end: the store address returns 500 to every request (round error); while lockLoss=true the server terminates the PostgreSQL session holding the lock on the first request
// (imitating a failover or pg_terminate_backend). If the lock is lost there is NO error in the node record; while the lock is held the real error is recorded.
func TestColdRunOnceRecordsRealErrorButNotLostLockError(t *testing.T) {
	for _, lockLoss := range []bool{false, true} {
		name := "real error with the lock held"
		if lockLoss {
			name = "lock lost during the round"
		}
		t.Run(name, func(t *testing.T) {
			gm, _ := testGM(t)
			pg := testutil.Postgres(t)
			gm.SetDB(pg)
			a := NewAssurance(gm)
			s := a.ColdTier
			reachForceUp(s) // what is tested is the store returning HTTP 500 (a real round error); the gate counts as open in this test
			killed := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if lockLoss {
					select {
					case killed <- struct{}{}:
						killColdLockHolder(t, pg, lockColdTier)
					default:
					}
				}
				http.Error(w, "boom", http.StatusInternalServerError)
			}))
			defer srv.Close()
			u, _ := url.Parse(srv.URL)
			cfg := coldtier.Config{Mode: coldtier.ModeExternal, HotDays: 7, ColdYears: 1, Endpoint: u.Host, Bucket: "qs-err-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12],
				AccessKey: "AK", SecretKey: "SK", LiveFinalizeHours: 12}.Normalize()
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			if err := s.save(ctx, cfg, false); err != nil {
				t.Fatal(err)
			}
			var lv time.Time
			s.runOnce(ctx, &lv)
			select {
			case <-killed:
				if !lockLoss {
					t.Fatal("kilit yalnız lockLoss=true iken sonlandırılmalı")
				}
			default:
				if lockLoss {
					t.Fatal("tur depoya hiç ulaşmadı: kilit sonlandırılamadı, test bir şey kanıtlamaz")
				}
			}
			s.mu.Lock()
			lastErr := s.lastErr
			s.mu.Unlock()
			beat, _ := s.runnerBeat(ctx)
			if lockLoss {
				if lastErr != "" || beat.Error != "" {
					t.Fatalf("kilit yitirilince hata kaydedilmemeli: lastErr=%q beat.Error=%q", lastErr, beat.Error)
				}
				return
			}
			if lastErr == "" {
				t.Fatal("kilit tutuluyken gerçek hata kaydedilmeli (düğüm hatası/alarm)")
			}
		})
	}
}
