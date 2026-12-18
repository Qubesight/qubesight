// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/updater"
)

// harnessDocker answers the two calls the upload path and the status view make; nothing else is reached.
type harnessDocker struct{ updater.DockerAPI }

func (harnessDocker) Ping(context.Context) (updater.Info, error) {
	return updater.Info{Arch: "arm64"}, nil
}
func (harnessDocker) Replicas(context.Context, string) ([]updater.Replica, error) {
	return nil, nil
}

// TestPatchUploadBrowserHarness is not a test of its own: with QS_PATCH_UPLOAD_E2E_ADDR set it serves the real patch API
// (the control plane's /api/v1/admin/patches routes in front of the real updater, its upload slot and resumable
// uploads, over a stub Docker) and a minimal session for the UI, so that scripts/patch-e2e/upload-resume-ui.cjs can drive
// the browser against it through `next dev`. It writes a signed package of QS_PATCH_UPLOAD_E2E_MB MiB (default 24) to
// QS_PATCH_UPLOAD_E2E_PKG and a second, different one next to it, and runs until the file QS_PATCH_UPLOAD_E2E_STOP exists.
// The user is "alice" (admin) unless the request carries the cookie qs_e2e_user=<name>.
func TestPatchUploadBrowserHarness(t *testing.T) {
	addr := os.Getenv("QS_PATCH_UPLOAD_E2E_ADDR")
	if addr == "" {
		t.Skip("browser harness: set QS_PATCH_UPLOAD_E2E_ADDR (see scripts/patch-e2e/upload-resume-ui.cjs)")
	}
	pkgPath, stopFile := os.Getenv("QS_PATCH_UPLOAD_E2E_PKG"), os.Getenv("QS_PATCH_UPLOAD_E2E_STOP")
	if pkgPath == "" || stopFile == "" {
		t.Fatal("QS_PATCH_UPLOAD_E2E_PKG and QS_PATCH_UPLOAD_E2E_STOP are required")
	}
	mb, _ := strconv.Atoi(os.Getenv("QS_PATCH_UPLOAD_E2E_MB"))
	if mb <= 0 {
		mb = 24
	}
	dir := t.TempDir()
	stack := filepath.Join(dir, "stack")
	if err := os.MkdirAll(stack, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stack, ".env"), []byte("QUBESIGHT_VERSION=2.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	trust := patch.NewTrustStore()
	trust.Add("e2e", pub)
	build := func(path, id string) {
		img := filepath.Join(dir, id+".tar")
		f, err := os.Create(img)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.CopyN(f, rand.Reader, int64(mb)<<20); err != nil {
			t.Fatal(err)
		}
		f.Close()
		m := patch.Manifest{ID: id, Version: "2.1.0", Title: "Browser E2E " + id, MinInstalled: "2.0.0", Architecture: "arm64", RollbackSafe: true,
			Schema: patch.SchemaSpec{Policy: patch.PolicyNone},
			Services: []patch.ServiceSpec{{Name: "control-plane", Strategy: patch.ServicePolicy["control-plane"][0],
				Image: patch.ImageSpec{Ref: patch.RepoFor("control-plane") + ":2.1.0", ID: "sha256:" + strings.Repeat("0", 64), File: "payload/images/control-plane.tar"}}}}
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := patch.Build(out, patch.BuildInput{Manifest: m, Sources: map[string]string{"payload/images/control-plane.tar": img}}, priv); err != nil {
			t.Fatalf("build: %v", err)
		}
		out.Close()
	}
	build(pkgPath, "2.1.0-e2e")
	build(pkgPath+".other.qspatch", "2.1.0-e2e-other")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := updater.OpenStore(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	eng := updater.NewEngine(ctx, updater.Config{StackDir: stack, Limits: patch.Limits{MaxPackageBytes: 2 << 30}}, st, harnessDocker{}, nil, trust)
	ups, err := updater.OpenUploads(st.UploadsDir(), 2<<30)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := strconv.Atoi(os.Getenv("QS_PATCH_UPLOAD_E2E_IDLE")); v > 0 {
		ups.Idle = time.Duration(v) * time.Second
	}
	upd := httptest.NewServer((&updater.Server{Eng: eng, Token: "e2e-updater-token", MaxUpload: 2 << 30, Uploads: ups}).Handler())
	defer upd.Close()

	t.Setenv("UPDATER_URL", upd.URL)
	t.Setenv("UPDATER_API_TOKEN", "e2e-updater-token")
	a := &Assurance{}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	mux := http.NewServeMux()
	a.RegisterPatchRoutes(mux)
	user := func(r *http.Request) string {
		if c, err := r.Cookie("qs_e2e_user"); err == nil && c.Value != "" {
			return c.Value
		}
		return "alice"
	}
	mux.HandleFunc("GET /api/v1/auth/me", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"id": user(r), "username": user(r), "role": "admin"})
	})
	mux.HandleFunc("GET /api/v1/system/capabilities", func(w http.ResponseWriter, r *http.Request) {
		caps, modules := map[string]bool{}, []any{}
		for _, id := range []string{"analytics", "policies", "audit_logs", "reports", "topology", "ingest_kinesis", "ingest_eventhub", "ingest_filebeat",
			"ingest_guardium_live", "ingest_guardium_restore", "guardium_management", "enterprise_auth", "alert_delivery", "dead_mans_switch",
			"offline_license", "disaster_recovery", "ha_cluster", "immutable_vault"} {
			caps[id] = false
			modules = append(modules, map[string]any{"id": id, "name": id, "description": id, "category": "core", "enabled": false, "required": false})
		}
		writeJSON(w, http.StatusOK, map[string]any{"schema_version": 1, "edition": "community", "capabilities": caps, "modules": modules,
			"has_guardium_live": false, "has_guardium_archive": false, "has_guardium": false, "filebeat_enabled": false, "eventhub_enabled": false,
			"kinesis_enabled": false, "timestamp": time.Now().Unix()})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
	})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.ContextWithUser(r.Context(), &auth.User{Username: user(r), Role: auth.RoleAdmin})
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: CorrelationAndTimingMiddleware(h), ReadTimeout: 30 * time.Second, WriteTimeout: 10 * time.Minute}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	ready, _ := json.Marshal(map[string]string{"api": "http://" + ln.Addr().String(), "pkg": pkgPath, "other": pkgPath + ".other.qspatch"})
	t.Logf("harness ready: %s", ready)
	if f := os.Getenv("QS_PATCH_UPLOAD_E2E_READY"); f != "" {
		_ = os.WriteFile(f, ready, 0o600)
	}
	for {
		if _, err := os.Stat(stopFile); err == nil {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}
