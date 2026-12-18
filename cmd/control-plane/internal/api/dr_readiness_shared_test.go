// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"

	"net"
	"net/http"
	"net/http/httptest"

	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/s3lite/s3litetest"
	"github.com/qubesight/control-plane/internal/testutil"
)

type drEnv struct {
	t     *testing.T
	gm    *GuardiumManager
	conn  clickhouse.Conn
	pg    *sql.DB
	audit *AuditService
	a     *Assurance
	// the "components" probed live
	kafka, vector *net.TCPListener
	web           *httptest.Server
}

func listen(t *testing.T) *net.TCPListener {
	t.Helper()
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return ln
}

func newDREnv(t *testing.T) *drEnv {
	t.Helper()
	e := &drEnv{t: t}
	e.gm, e.conn = testGM(t)
	e.pg = testutil.Postgres(t)
	e.gm.SetDB(e.pg)
	e.audit = NewAuditService(func() *sql.DB { return e.pg })
	e.a = &Assurance{GM: e.gm, Audit: e.audit, Notify: NewNotifyService(func() *sql.DB { return e.pg }, e.audit)}
	e.a.ColdTier = NewColdTierService(e.a)
	e.a.Backup = NewBackupService(e.a)
	e.a.DR = NewDRService(e.a)
	e.a.Backup.now = time.Now
	e.kafka, e.vector = listen(t), listen(t)
	e.web = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(e.web.Close)
	t.Setenv("KAFKA_BROKERS", e.kafka.Addr().String())
	t.Setenv("VECTOR_ADDR", e.vector.Addr().String())
	t.Setenv("WORKER_URL", e.web.URL)
	t.Setenv("MINIO_ADDR", strings.TrimPrefix(e.web.URL, "http://"))
	t.Setenv("BACKUP_ENCRYPTION_KEY", "dr-test-key")
	cfg := DefaultBackupConfig()
	cfg.LocalDir = t.TempDir()
	if err := e.a.Backup.SaveConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *drEnv) topology(replicas ...Replica) TopologyConfig {
	t := TopologyConfig{
		Zones:      []TopologyZone{{ID: "a", Name: "Ankara DC", Kind: "primary"}, {ID: "b", Name: "İstanbul DR", Kind: "dr"}},
		Placements: map[string]Placement{},
		Replicas:   replicas,
		Targets:    DRTargets{RPOMinutes: 60, RTOMinutes: 120},
	}
	for _, c := range []string{"clickhouse", "postgres", "redpanda", "worker", "minio", "restore_mysql", "vector"} {
		t.Placements[c] = Placement{Zone: "a", Role: "standalone"}
	}
	return t
}

func instanceByID(r DRReadiness, id string) InstanceView {
	for _, in := range r.Instances {
		if in.ID == id {
			return in
		}
	}
	return InstanceView{}
}

func zoneFailure(r DRReadiness, zone string) ZoneFailure {
	for _, z := range r.ZoneFailures {
		if z.Zone == zone {
			return z
		}
	}
	return ZoneFailure{}
}

func checkStatus(cs []AssuranceCheck, key string) string {
	for _, c := range cs {
		if c.Key == key {
			return c.Status
		}
	}
	return ""
}

func fptr(f float64) *float64 { return &f }

func TestBackupHTTPEndpointsAndRoles(t *testing.T) {
	e := newDREnv(t)
	h := newHTTPHarness(t, e.a)
	fake := s3litetest.Start(t)

	if code, _ := h.do("access_manager", "iam", "GET", "/api/v1/assurance/backup/overview", nil); code != 403 {
		t.Fatalf("access_manager yedek panelini görememeli: %d", code)
	}
	if code, _ := h.do("auditor", "aud", "POST", "/api/v1/assurance/backup/run", nil); code != 403 {
		t.Fatalf("denetçi yedek başlatamamalı: %d", code)
	}
	// Configuration: the secret key does not come back.
	code, body := h.do("admin", "root", "GET", "/api/v1/assurance/backup/config", nil)
	cfg := body["config"].(map[string]any)
	if code != 200 || body["configured"] != true {
		t.Fatalf("yapılandırma: %d %v", code, body)
	}
	cfg["s3"] = map[string]any{"enabled": true, "endpoint": fake.Client.Endpoint, "bucket": "b", "prefix": "qs", "access_key": "AK", "secret_key": "SK", "path_style": true}
	// The setting cannot be saved before the backup password is set; the auditor cannot set the password, the administrator does.
	if code, _ := h.do("admin", "root", "PUT", "/api/v1/assurance/backup/config", cfg); code != 400 {
		t.Fatalf("parolasız ayar kaydı reddedilmeli: %d", code)
	}
	if code, _ := h.do("auditor", "aud", "PUT", "/api/v1/assurance/backup/key", map[string]string{"passphrase": "dr-http-parolasi-2026", "confirm": "dr-http-parolasi-2026"}); code != 403 {
		t.Fatalf("denetçi parola belirleyememeli: %d", code)
	}
	if code, kb := h.do("admin", "root", "PUT", "/api/v1/assurance/backup/key", map[string]string{"passphrase": "dr-http-parolasi-2026", "confirm": "dr-http-parolasi-2026"}); code != 200 || kb["set"] != true {
		t.Fatalf("yönetici parola belirlemeli: %d %v", code, kb)
	}
	code, body = h.do("admin", "root", "PUT", "/api/v1/assurance/backup/config", cfg)
	if code != 200 || body["config"].(map[string]any)["s3_secret_key_set"] != true {
		t.Fatalf("yapılandırma kaydı: %d %v", code, body)
	}
	if strings.Contains(fmt.Sprint(body), "SK") && strings.Contains(fmt.Sprint(body["config"]), "secret_key:SK") {
		t.Fatal("gizli anahtar dönmemeli")
	}
	cfg["retention_count"] = 0
	if code, _ = h.do("admin", "root", "PUT", "/api/v1/assurance/backup/config", cfg); code != 400 {
		t.Fatalf("geçersiz yapılandırma: %d", code)
	}
	// Take a backup, verify.
	code, body = h.do("admin", "root", "POST", "/api/v1/assurance/backup/run", map[string]any{"kind": "postgres"})
	if code != 200 || body["status"] != "success" || len(body["destinations"].([]any)) != 2 {
		t.Fatalf("yedek: %d %v", code, body)
	}
	id := int64(body["id"].(float64))
	code, body = h.do("admin", "root", "POST", "/api/v1/assurance/backup/runs/"+jsonInt(id)+"/verify", nil)
	if code != 200 || body["ok"] != true {
		t.Fatalf("doğrulama: %d %v", code, body)
	}
	if code, _ = h.do("admin", "root", "POST", "/api/v1/assurance/backup/runs/9999/verify", nil); code != 404 {
		t.Fatalf("olmayan yedek: %d", code)
	}
	// Panel (the auditor can read).
	code, body = h.do("auditor", "aud", "GET", "/api/v1/assurance/backup/overview", nil)
	if code != 200 || body["postgres"].(map[string]any)["offsite"] != true || len(body["checks"].([]any)) < 6 || len(body["runs"].([]any)) != 1 {
		t.Fatalf("panel: %d %v", code, body)
	}
	if code, body = h.do("auditor", "aud", "GET", "/api/v1/assurance/backup/runs?kind=postgres", nil); code != 200 || len(body["runs"].([]any)) != 1 {
		t.Fatalf("koşular: %d %v", code, body)
	}
	// Guardium evidence: if the ga_* tables do not exist it returns "unavailable" (not an error).
	code, body = h.do("auditor", "aud", "GET", "/api/v1/assurance/guardium/backup", nil)
	if code != 200 || body["available"] != false {
		t.Fatalf("guardium yedek kanıtı: %d %v", code, body)
	}
	// Self-audit.
	_ = e.audit.Flush(context.Background())
	evs, _, _ := e.audit.List(context.Background(), AuditFilter{Categories: []string{AuditCatBackup}, Limit: 50})
	seen := map[string]bool{}
	for _, x := range evs {
		seen[x.Action] = true
	}
	for _, want := range []string{"backup_config_changed", "backup_config_change_failed", "backup_requested", "backup_completed", "backup_verified"} {
		if !seen[want] {
			t.Errorf("self-audit kaydı eksik: %s (var: %v)", want, keysOf(seen))
		}
	}
}
