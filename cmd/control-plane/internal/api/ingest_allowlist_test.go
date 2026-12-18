// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/ingestallow"
)

func ingestAllowRequest(t *testing.T, h *IngestAllowlistHandler, role auth.Role, method, path string, body any) (int, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if role != "" {
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "u-" + string(role), Username: "u-" + string(role), Role: role}))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

var ingestAllowlistRoutes = []struct{ method, path string }{
	{"GET", "/api/v1/system/ingest-allowlist"},
	{"PUT", "/api/v1/system/ingest-allowlist"},
	{"GET", "/api/v1/system/ingest-allowlist/suggest"},
	{"GET", "/api/v1/system/ingest-allowlist/rejected"},
}

// All endpoints are open only to the administrator; an unauthenticated request gets 401, other roles 403 (the database is never reached).
func TestIngestAllowlistEndpointsAreAdminOnly(t *testing.T) {
	h := &IngestAllowlistHandler{a: &Assurance{}}
	for _, rt := range ingestAllowlistRoutes {
		if code, _ := ingestAllowRequest(t, h, "", rt.method, rt.path, map[string]any{"mode": "off"}); code != http.StatusUnauthorized {
			t.Errorf("kimliksiz %s %s: %d (401 beklenir)", rt.method, rt.path, code)
		}
		for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor, auth.RoleAccessManager} {
			if code, _ := ingestAllowRequest(t, h, role, rt.method, rt.path, map[string]any{"mode": "off"}); code != http.StatusForbidden {
				t.Errorf("%s %s %s: %d (403 beklenir)", role, rt.method, rt.path, code)
			}
		}
		// The administrator passes; 503 if the settings database is absent.
		if code, _ := ingestAllowRequest(t, h, auth.RoleAdmin, rt.method, rt.path, map[string]any{"mode": "off"}); code != http.StatusServiceUnavailable {
			t.Errorf("yönetici %s %s (veritabanı yok): %d (503 beklenir)", rt.method, rt.path, code)
		}
	}
}

func TestLockoutCheckRefusesAnEmptyListOrOneWithoutAnyGuardiumDevice(t *testing.T) {
	devs := []guardiumDevice{{IP: "192.0.2.7", Kind: "cm"}, {IP: "192.0.2.8", Kind: "device"}}
	on := func(cidrs ...string) ingestallow.Setting {
		s := ingestallow.Setting{Mode: ingestallow.ModeEnforce}
		for _, c := range cidrs {
			s.Entries = append(s.Entries, ingestallow.Entry{CIDR: c})
		}
		return s
	}
	if _, err := lockoutCheck(on(), devs); err == nil || !strings.Contains(err.Error(), "boş") {
		t.Fatalf("boş liste reddedilmeli: %v", err)
	}
	if _, err := lockoutCheck(on(), nil); err == nil {
		t.Fatal("cihaz yokken de boş liste reddedilmeli")
	}
	if _, err := lockoutCheck(on("10.0.0.0/8"), devs); err == nil || !strings.Contains(err.Error(), "192.0.2.7") {
		t.Fatalf("hiçbir Guardium cihazı listede değilse reddedilmeli: %v", err)
	}
	w, err := lockoutCheck(on("192.0.2.7"), devs)
	if err != nil || len(w) != 1 || !strings.Contains(w[0], "192.0.2.8") {
		t.Fatalf("eksik cihaz uyarı olmalı: %v %v", w, err)
	}
	if w, err := lockoutCheck(on("192.0.2.0/24"), devs); err != nil || len(w) != 0 {
		t.Fatalf("bütün cihazlar listede: %v %v", w, err)
	}
	if w, err := lockoutCheck(on("10.1.2.3"), nil); err != nil || len(w) != 0 {
		t.Fatalf("tanımlı cihaz yoksa liste yeterli: %v %v", w, err)
	}
	if w, err := lockoutCheck(ingestallow.Setting{Mode: ingestallow.ModeOff}, devs); err != nil || w != nil {
		t.Fatalf("kapatmak her zaman serbest: %v %v", w, err)
	}
}

// An edit is refused only when it makes things worse: a stored list that already excluded every defined Guardium device stays editable.
func TestLockoutCheckEditRefusesOnlyWhenItMakesThingsWorse(t *testing.T) {
	devs := []guardiumDevice{{IP: "192.0.2.7", Kind: "cm"}}
	set := func(mode string, cidrs ...string) ingestallow.Setting {
		s := ingestallow.Setting{Mode: mode}
		for _, c := range cidrs {
			s.Entries = append(s.Entries, ingestallow.Entry{CIDR: c})
		}
		return s
	}
	// The stored list holds the device and the edit removes it: refused (bilingual).
	_, err := lockoutCheckEdit(set(ingestallow.ModeEnforce, "192.0.2.7"), set(ingestallow.ModeEnforce, "198.51.100.5"), devs)
	if err == nil || !strings.Contains(err.Error(), "192.0.2.7") || !strings.Contains(locOfErr(err).EN, "none of the defined Guardium devices") {
		t.Fatalf("removing the only device must be refused in both languages: %v", err)
	}
	// The stored list already held none of the devices: the edit is accepted with a bilingual warning.
	w, err := lockoutCheckEdit(set(ingestallow.ModeEnforce, "203.0.113.1"), set(ingestallow.ModeEnforce, "203.0.113.1", "198.51.100.5"), devs)
	if err != nil || len(w) != 1 || !strings.Contains(w[0].TR, "192.0.2.7") || !strings.Contains(w[0].EN, "192.0.2.7") || w[0].TR == w[0].EN {
		t.Fatalf("edit of a list that already excluded the device must pass with a warning: %v %v", w, err)
	}
	// Turning enforcement on (stored mode off) with no device in the list is a new lock-out: refused, even when the stored list was equally without the device.
	if _, err := lockoutCheckEdit(set(ingestallow.ModeOff, "203.0.113.1"), set(ingestallow.ModeEnforce, "203.0.113.1"), devs); err == nil {
		t.Fatal("switching enforcement on without any device in the list must be refused")
	}
	// A stored off setting that held the device: turning enforcement on with the device removed is refused.
	if _, err := lockoutCheckEdit(set(ingestallow.ModeOff, "192.0.2.7"), set(ingestallow.ModeEnforce, "203.0.113.1"), devs); err == nil {
		t.Fatal("dropping the device while turning enforcement on must be refused")
	}
	// An empty list under enforce is always refused, whatever was stored.
	if _, err := lockoutCheckEdit(set(ingestallow.ModeEnforce, "203.0.113.1"), set(ingestallow.ModeEnforce), devs); err == nil {
		t.Fatal("empty list under enforce must be refused")
	}
	// An edit that keeps a device in the list is clean; turning enforcement off is always free.
	if w, err := lockoutCheckEdit(set(ingestallow.ModeEnforce, "203.0.113.1"), set(ingestallow.ModeEnforce, "192.0.2.0/24"), devs); err != nil || len(w) != 0 {
		t.Fatalf("device covered: %v %v", w, err)
	}
	if w, err := lockoutCheckEdit(set(ingestallow.ModeEnforce, "192.0.2.7"), set(ingestallow.ModeOff), devs); err != nil || w != nil {
		t.Fatalf("turning it off: %v %v", w, err)
	}
}

// Over HTTP: the lab case of the HANA test: a stored enforced list without the defined appliance can still be edited (new sender added),
// while removing the appliance from a list that holds it is refused.
func TestIngestAllowlistPutEditOfListWithoutApplianceDB(t *testing.T) {
	env := newAlertEnv(t)
	ctx := context.Background()
	pg := env.pg
	cfgFile := filepath.Join(t.TempDir(), "vector.yaml")
	if err := os.WriteFile(cfgFile, []byte("sources: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VECTOR_CONFIG_PATH", cfgFile)
	if _, err := pg.Exec(`INSERT INTO guardium_cm_settings (cm_ip, name) VALUES ('192.0.2.7', 'CM-7') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: env.gm, Audit: env.audit}
	pol := NewPolicyManager(nil)
	pol.SetMetadataDB(func() *sql.DB { return pg })
	pol.reloadVector = func() {}
	h := &IngestAllowlistHandler{a: a, pol: pol, notifySNMP: func() {}, snmpStats: func(context.Context) map[string]interface{} { return map[string]interface{}{} }}

	// Stored state written directly: enforced, and the defined appliance 192.0.2.7 is not covered.
	seed := ingestallow.Setting{Mode: ingestallow.ModeEnforce, Entries: []ingestallow.Entry{{CIDR: "203.0.113.1", Note: "other"}}}
	if err := seed.Normalize(); err != nil {
		t.Fatal(err)
	}
	if err := ingestallow.Save(ctx, pg, seed); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/system/ingest-allowlist"
	code, body := ingestAllowRequest(t, h, auth.RoleAdmin, "GET", path, nil)
	if w, _ := body["warnings"].([]any); code != 200 || len(w) != 1 {
		t.Fatalf("the stored state must be reported as a warning: %d %v", code, body)
	}
	// A new sender is added: accepted, with the warning in both languages.
	code, body = ingestAllowRequest(t, h, auth.RoleAdmin, "PUT", path, map[string]any{"mode": "enforce", "entries": []any{
		map[string]any{"cidr": "203.0.113.1"}, map[string]any{"cidr": "198.51.100.5"},
	}})
	if code != 200 {
		t.Fatalf("edit of a list that already excluded the appliance must be accepted: %d %v", code, body)
	}
	wtr, _ := body["warnings"].([]any)
	wen, _ := body["warnings_en"].([]any)
	if len(wtr) != 1 || len(wen) != 1 || !strings.Contains(wtr[0].(string), "192.0.2.7") || !strings.Contains(wen[0].(string), "none of the defined Guardium devices") {
		t.Fatalf("warning in both languages expected: %v", body)
	}
	if s, _ := ingestallow.Load(ctx, pg); len(s.Entries) != 2 {
		t.Fatalf("the edit must be stored: %+v", s)
	}
	// The appliance joins the list: clean, no warning.
	code, body = ingestAllowRequest(t, h, auth.RoleAdmin, "PUT", path, map[string]any{"mode": "enforce", "entries": []any{
		map[string]any{"cidr": "203.0.113.1"}, map[string]any{"cidr": "192.0.2.7"},
	}})
	if w, _ := body["warnings"].([]any); code != 200 || len(w) != 0 {
		t.Fatalf("appliance added: %d %v", code, body)
	}
	// Now the stored list holds the appliance: an edit that removes it is refused, in both languages, and nothing changes.
	code, body = ingestAllowRequest(t, h, auth.RoleAdmin, "PUT", path, map[string]any{"mode": "enforce", "entries": []any{map[string]any{"cidr": "198.51.100.5"}}})
	if code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "192.0.2.7") || !strings.Contains(body["error_en"].(string), "none of the defined Guardium devices") {
		t.Fatalf("removing the appliance must be refused: %d %v", code, body)
	}
	if s, _ := ingestallow.Load(ctx, pg); len(s.Entries) != 2 {
		t.Fatalf("a refused edit must not change the list: %+v", s)
	}
}

func TestIngestAllowlistScoreItemFailsWhileOpenToEverySource(t *testing.T) {
	base := ScoreItem{ID: "ingest_source_allowlist", Status: "info"}
	off := ingestAllowlistScoreItem(&IngestAllowlistBrief{Mode: "off"}, base)
	if off.Status != "fail" || !strings.Contains(off.Answer.TR, "her kaynağa açık") || len(off.Gaps) == 0 {
		t.Fatalf("kapalı: %+v", off)
	}
	on := ingestAllowlistScoreItem(&IngestAllowlistBrief{Mode: "enforce", Entries: 2, UncoveredDevice: []string{}}, base)
	if on.Status != "pass" {
		t.Fatalf("uygulanan: %+v", on)
	}
	partial := ingestAllowlistScoreItem(&IngestAllowlistBrief{Mode: "enforce", Entries: 1, UncoveredDevice: []string{"192.0.2.8"}}, base)
	if partial.Status != "warn" || len(partial.Gaps) == 0 {
		t.Fatalf("eksik cihaz: %+v", partial)
	}
	if got := ingestAllowlistScoreItem(nil, base); got.Status != "info" {
		t.Fatalf("veri yokken bilinmiyor kalmalı: %+v", got)
	}
}

// ---- End-to-end test that requires PostgreSQL (the main session runs it in sequence) ----

// PUT validates, prevents self-lockout, preserves the adder/time, writes the detail to self-audit and regenerates this node's Vector configuration;
// Guardium devices and sources in the counter appear in the suggestions, rejections in the counter appear in the rejected view.
func TestIngestAllowlistPutValidatesAppliesAndAuditsDB(t *testing.T) {
	env := newAlertEnv(t)
	ctx := context.Background()
	pg := env.pg
	cfgFile := filepath.Join(t.TempDir(), "vector.yaml")
	if err := os.WriteFile(cfgFile, []byte("sources: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VECTOR_CONFIG_PATH", cfgFile)
	if _, err := pg.Exec(`INSERT INTO guardium_cm_settings (cm_ip, name) VALUES ('192.0.2.7', 'CM-7') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: env.gm, Audit: env.audit}
	pol := NewPolicyManager(nil)
	pol.SetMetadataDB(func() *sql.DB { return pg })
	pol.reloadVector = func() {}
	reloads := 0
	h := &IngestAllowlistHandler{a: a, pol: pol, notifySNMP: func() { reloads++ }, snmpStats: func(context.Context) map[string]interface{} {
		return map[string]interface{}{"source_rejected": uint64(3), "last_rejected_source": "10.9.9.9", "allowlist_mode": "enforce", "allowlist_entries": 1}
	}}

	// Default: off, empty list.
	code, body := ingestAllowRequest(t, h, auth.RoleAdmin, "GET", "/api/v1/system/ingest-allowlist", nil)
	if code != 200 || body["setting"].(map[string]any)["mode"] != "off" {
		t.Fatalf("varsayılan: %d %v", code, body)
	}
	for _, bad := range []map[string]any{
		{"mode": "enforce", "entries": []any{}},
		{"mode": "enforce", "entries": []any{map[string]any{"cidr": "10.0.0.0/8"}}},
		{"mode": "off", "entries": []any{map[string]any{"cidr": "192.0.2.5/24"}}},
		{"mode": "off", "entries": []any{map[string]any{"cidr": "0.0.0.0/0"}}},
		{"mode": "on"},
	} {
		if code, b := ingestAllowRequest(t, h, auth.RoleAdmin, "PUT", "/api/v1/system/ingest-allowlist", bad); code != http.StatusBadRequest {
			t.Errorf("%v: %d %v (400 beklenir)", bad, code, b)
		}
	}
	if s, _ := ingestallow.Load(ctx, pg); s.Enforcing() || len(s.Entries) != 0 {
		t.Fatalf("reddedilen istekler ayarı değiştirmemeli: %+v", s)
	}

	code, body = ingestAllowRequest(t, h, auth.RoleAdmin, "PUT", "/api/v1/system/ingest-allowlist", map[string]any{"mode": "enforce", "entries": []any{
		map[string]any{"cidr": " 192.0.2.0/24 ", "note": "Guardium"}, map[string]any{"cidr": "10.1.2.3"},
	}})
	if code != 200 {
		t.Fatalf("geçerli liste: %d %v", code, body)
	}
	s, err := ingestallow.Load(ctx, pg)
	if err != nil || !s.Enforcing() || len(s.Entries) != 2 || s.Entries[0].CIDR != "192.0.2.0/24" || s.Entries[0].AddedBy != "u-admin" || s.UpdatedBy != "u-admin" {
		t.Fatalf("kayıt: %+v %v", s, err)
	}
	firstAdded := s.Entries[0].AddedAt
	marker, exists, _ := readVectorMarker(cfgFile)
	if !exists || !strings.HasPrefix(marker, "enforce-") {
		t.Fatalf("Vector yapılandırması yeniden üretilmeli: %q", marker)
	}
	if b, _ := os.ReadFile(cfgFile); !strings.Contains(string(b), `ip_cidr_contains("192.0.2.0/24", peer)`) {
		t.Fatal("yapılandırma listeyi taşımalı")
	}
	if reloads != 1 {
		t.Fatalf("SNMP dinleyicisi listeyi yeniden okumalı: %d", reloads)
	}
	if v := body["vector"].(map[string]any); v["in_sync"] != true {
		t.Fatalf("Vector eşit görünmeli: %v", v)
	}

	// The note changes, a record is added/removed: the adder and time are preserved.
	time.Sleep(10 * time.Millisecond)
	code, _ = ingestAllowRequest(t, h, auth.RoleAdmin, "PUT", "/api/v1/system/ingest-allowlist", map[string]any{"mode": "enforce", "entries": []any{
		map[string]any{"cidr": "192.0.2.0/24", "note": "Guardium birimleri"}, map[string]any{"cidr": "2001:db8::/32"},
	}})
	if code != 200 {
		t.Fatalf("güncelleme: %d", code)
	}
	s, _ = ingestallow.Load(ctx, pg)
	if len(s.Entries) != 2 || !s.Entries[0].AddedAt.Equal(firstAdded) || s.Entries[0].Note != "Guardium birimleri" {
		t.Fatalf("var olan kaydın ekleme bilgisi korunmalı: %+v", s.Entries)
	}

	// Self-audit: the mode change and the details.
	_ = env.audit.Flush(ctx)
	evs, _, err := env.audit.List(ctx, AuditFilter{Actions: []string{"ingest_allowlist_enforce", "ingest_allowlist_updated", "ingest_allowlist_rejected"}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, ev := range evs {
		seen[ev.Action]++
	}
	if seen["ingest_allowlist_enforce"] != 1 || seen["ingest_allowlist_updated"] != 1 || seen["ingest_allowlist_rejected"] < 2 {
		t.Fatalf("denetim kayıtları: %v", seen)
	}

	// Counters: accepted and rejected sources appear in the suggestion and rejection views.
	rec := ingestallow.NewSeenRecorder("t")
	now := time.Now()
	rec.Accept(ingestallow.TransportSyslog, "192.0.2.40", 7, now)
	rec.Reject(ingestallow.TransportSNMP, "10.9.9.9", 4, now, now)
	if err := rec.Flush(ctx, pg); err != nil {
		t.Fatal(err)
	}
	code, body = ingestAllowRequest(t, h, auth.RoleAdmin, "GET", "/api/v1/system/ingest-allowlist/suggest", nil)
	if code != 200 {
		t.Fatalf("öneriler: %d %v", code, body)
	}
	byIP := map[string]map[string]any{}
	for _, x := range body["suggestions"].([]any) {
		m := x.(map[string]any)
		byIP[m["ip"].(string)] = m
	}
	if cm := byIP["192.0.2.7"]; cm == nil || cm["label"] != "CM-7" || cm["covered_by"] != "192.0.2.0/24" {
		t.Fatalf("Guardium CM önerisi: %v", byIP)
	}
	if sy := byIP["192.0.2.40"]; sy == nil || sy["events"].(float64) != 7 {
		t.Fatalf("syslog kaynağı önerisi: %v", byIP)
	}
	code, body = ingestAllowRequest(t, h, auth.RoleAdmin, "GET", "/api/v1/system/ingest-allowlist/rejected", nil)
	if code != 200 || body["total_rejected"].(float64) != 4 || body["snmp"].(map[string]any)["source_rejected"].(float64) != 3 {
		t.Fatalf("reddedilenler: %d %v", code, body)
	}

	// Turning it off is free; the configuration returns to the off marker and the Assurance summary becomes "fail".
	if code, _ := ingestAllowRequest(t, h, auth.RoleAdmin, "PUT", "/api/v1/system/ingest-allowlist", map[string]any{"mode": "off", "entries": []any{}}); code != 200 {
		t.Fatalf("kapatma: %d", code)
	}
	if marker, _, _ := readVectorMarker(cfgFile); !strings.HasPrefix(marker, "off-") {
		t.Fatalf("kapalı işaret: %q", marker)
	}
	b, err := a.ingestAllowlistBrief(ctx)
	if err != nil || b == nil || b.Mode != "off" {
		t.Fatalf("özet: %+v %v", b, err)
	}

	// Sync loop: if the file stayed in another node's old state it is regenerated, if equal it is not touched.
	if err := os.WriteFile(cfgFile, []byte("# qs-ingest-allowlist: enforce-eski\nsources: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed, err := pol.reconcileIngestGate(ctx); err != nil || !changed {
		t.Fatalf("eski işaret yeniden üretilmeli: %v %v", changed, err)
	}
	if changed, err := pol.reconcileIngestGate(ctx); err != nil || changed {
		t.Fatalf("eşit yapılandırma yeniden yazılmamalı: %v %v", changed, err)
	}
}

// In a cluster, when a policy changes from another node, this node's Vector is regenerated by the sync loop (the marker also carries the digest of the policies);
// without a policy change the loop does not touch the file.
func TestVectorReconcileFollowsPolicyChangesFromAnotherNodeDB(t *testing.T) {
	env := newAlertEnv(t)
	ctx := context.Background()
	pg := env.pg
	cfgFile := filepath.Join(t.TempDir(), "vector.yaml")
	if err := os.WriteFile(cfgFile, []byte("sources: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VECTOR_CONFIG_PATH", cfgFile)
	pol := NewPolicyManager(nil)
	pol.SetMetadataDB(func() *sql.DB { return pg })
	reloads := 0
	pol.reloadVector = func() { reloads++ }

	if changed, err := pol.reconcileIngestGate(ctx); err != nil || !changed {
		t.Fatalf("ilk eşitleme yapılandırmayı üretmeli: %v %v", changed, err)
	}
	if changed, err := pol.reconcileIngestGate(ctx); err != nil || changed {
		t.Fatalf("değişiklik yokken yeniden yazılmamalı: %v %v", changed, err)
	}
	// another node's control-plane wrote a new ignore rule (only in PostgreSQL)
	if _, err := pg.ExecContext(ctx, `INSERT INTO system_policies (name, regex_pattern, policy_type, severity, field_mappings) VALUES ('kume-kurali', 'qs_kume_test_[0-9]+', 'IGNORE', 'low', '{}')`); err != nil {
		t.Fatal(err)
	}
	if changed, err := pol.reconcileIngestGate(ctx); err != nil || !changed {
		t.Fatalf("politika değişince yapılandırma yeniden üretilmeli: %v %v", changed, err)
	}
	if b, _ := os.ReadFile(cfgFile); !strings.Contains(string(b), "qs_kume_test_") {
		t.Fatal("yeni kural yapılandırmada olmalı")
	}
	if changed, err := pol.reconcileIngestGate(ctx); err != nil || changed {
		t.Fatalf("eşitlendikten sonra yeniden yazılmamalı: %v %v", changed, err)
	}
	if reloads != 2 {
		t.Fatalf("Vector iki kez yeniden yüklenmeli: %d", reloads)
	}
	marker, _, _ := readVectorMarker(cfgFile)
	if !strings.HasPrefix(marker, "off-") || !strings.Contains(marker, " p=") {
		t.Fatalf("işaret izin listesini ve politikaları taşımalı: %q", marker)
	}
}
