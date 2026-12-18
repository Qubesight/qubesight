// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestBUG05_RealBrowserWorkflow executes the end-to-end browser authentication flow
// (login -> protected route -> unauthorized mutation blocked -> logout -> old session rejected)
// using headless Brave (Chromium) driven by scripts/browser_auth_flow.js.
func TestBUG05_RealBrowserWorkflow(t *testing.T) {
	browserPath := ""
	candidates := []string{
		os.Getenv("BROWSER_EXECUTABLE_PATH"),
		"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
		"/usr/bin/brave-browser",
		"/usr/bin/google-chrome",
		"/usr/bin/chromium",
		"/usr/bin/chromium-browser",
	}
	for _, name := range []string{"brave-browser", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if resolved, err := exec.LookPath(name); err == nil {
			candidates = append(candidates, resolved)
		}
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
			browserPath = candidate
			break
		}
	}
	if browserPath == "" {
		t.Skip("Brave or Chromium executable not found; set BROWSER_EXECUTABLE_PATH for the real browser test")
	}

	os.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SuperSecurePassword123!")

	store, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to initialize session store: %v", err)
	}
	authHandler := NewAuthHandler(store)

	mux := http.NewServeMux()

	// 1. Static Login Page
	mux.HandleFunc("/login.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`<!DOCTYPE html>
<html>
<head><title>Qubesight Auth Test</title></head>
<body>
  <h1>Qubesight Control Plane Auth Test</h1>
</body>
</html>`))
	})

	// 2. Auth handlers
	mux.HandleFunc("/api/v1/auth/login", authHandler.LoginHandler)
	mux.HandleFunc("/api/v1/auth/logout", authHandler.LogoutHandler)
	mux.HandleFunc("/api/v1/auth/me", authHandler.MeHandler)

	// 3. Protected user resource
	mux.HandleFunc("/api/v1/assets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok","items":[]}`))
	})

	// Wrap with AuthMiddleware
	server := httptest.NewServer(AuthMiddleware(store)(mux))
	defer server.Close()

	// Locate repo root
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current directory: %v", err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", "..", "..", ".."))
	scriptPath := filepath.Join(repoRoot, "scripts", "browser_auth_flow.js")

	nodeModulesPath := filepath.Join(repoRoot, "ui", "node_modules")

	if _, serr := os.Stat(scriptPath); os.IsNotExist(serr) {
		t.Skip("scripts/browser_auth_flow.js is not in this tree (the Community export does not carry the browser harness)")
	}
	cmd := exec.Command("node", scriptPath)
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("TEST_SERVER_URL=%s", server.URL),
		fmt.Sprintf("NODE_PATH=%s", nodeModulesPath),
		fmt.Sprintf("BROWSER_EXECUTABLE_PATH=%s", browserPath),
	)
	cmd.Dir = repoRoot

	output, err := cmd.CombinedOutput()
	t.Logf("Browser Test Output:\n%s", string(output))

	if err != nil {
		t.Fatalf("Browser verification failed: %v\nOutput:\n%s", err, string(output))
	}
}
