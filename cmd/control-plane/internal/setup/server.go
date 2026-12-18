// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

//go:embed web/*
var WebFS embed.FS

var storageSizePattern = regexp.MustCompile(`^[0-9]+(Gi|Ti|Pi)$`)

const (
	// DefaultBootstrapTokenTTL bounds the time in which the out-of-band token
	// can be exchanged (single use).
	DefaultBootstrapTokenTTL = 15 * time.Minute
	// DefaultSetupSessionTTL bounds the owner session created by the exchange. It is
	// deliberately longer than the token window: filling in the wizard and, above all,
	// installing and starting the services (image load, compose up, health wait) can
	// take longer than 15 minutes, and the single-use token cannot be exchanged again.
	DefaultSetupSessionTTL = 2 * time.Hour
	BootstrapTokenFileName = "setup_bootstrap_token"
	BootstrapStateFileName = ".setup_bootstrap_state.json"
	SetupSessionCookieName = "qs_setup_session"
)

// SetupServerOptions controls bootstrap token lifetime and is primarily useful
// for deterministic acceptance tests. Production callers should use the
// default constructor.
type SetupServerOptions struct {
	TokenTTL time.Duration
	// SessionTTL is the lifetime of the owner session issued by the token exchange (default DefaultSetupSessionTTL).
	SessionTTL time.Duration
	Now        func() time.Time
	// ProbeClient is an optional HTTP client used by the ClickHouse probe.
	// Production callers leave this nil and get the standard network client;
	// deterministic tests may provide a transport without opening a socket.
	ProbeClient *http.Client
	// LocalDeploy enables really installing and starting the services on this machine in a single-host install (the CLI default).
	// If nil, the wizard only prepares configuration/secrets.
	LocalDeploy *LocalDeployOptions
}

type bootstrapState struct {
	TokenHash        string     `json:"token_hash"`
	IssuedAt         time.Time  `json:"issued_at"`
	ExpiresAt        time.Time  `json:"expires_at"`
	UsedAt           *time.Time `json:"used_at,omitempty"`
	SessionHash      string     `json:"session_hash,omitempty"`
	SessionExpiresAt time.Time  `json:"session_expires_at,omitempty"`
}

// SetupPlan represents backward-compatible user-configured bootstrap choices.
type SetupPlan struct {
	AdminUser      string `json:"admin_user"`
	AdminPassword  string `json:"admin_password"`
	DeploymentMode string `json:"deployment_mode"`
	ClickHouseMode string `json:"clickhouse_mode"`
	StorageSize    string `json:"storage_size"`
}

// SetupServer implements the DB-independent offline setup HTTP service.
type SetupServer struct {
	// Token is retained for the setup CLI/tests as an out-of-band value. It is
	// never rendered into HTML, URL query parameters, cookies, or API bodies.
	Token            string
	BundleDir        string
	ManifestPath     string
	TrustedPublicKey ed25519.PublicKey
	SecretsDir       string
	Executor         *PrivilegedExecutor
	UpgradeMgr       *UpgradeManager

	mu            sync.RWMutex
	isLocked      bool
	validatedPlan *DetailedSetupPlan
	bootstrap     bootstrapState
	now           func() time.Time
	probeClient   *http.Client
	sessionTTL    time.Duration
}

// NewSetupServerWithOptions is the configurable constructor for the setup
// server. Bootstrap credentials are persisted so a process restart does not
// silently rotate an unconsumed token or resurrect a consumed one.
func NewSetupServerWithOptions(bundleDir, manifestPath, secretsDir string, trustedPubKey ed25519.PublicKey, options SetupServerOptions) (*SetupServer, error) {
	if options.TokenTTL <= 0 {
		options.TokenTTL = DefaultBootstrapTokenTTL
	}
	if options.SessionTTL <= 0 {
		options.SessionTTL = DefaultSetupSessionTTL
	}
	if options.Now == nil {
		options.Now = time.Now
	}

	if manifestPath == "" && bundleDir != "" {
		manifestPath = filepath.Join(bundleDir, "manifest.json")
	}
	if secretsDir == "" {
		secretsDir = "./secrets"
	}
	secretsDir = filepath.Clean(secretsDir)
	if err := os.MkdirAll(secretsDir, DefaultSecretDirPerm); err != nil {
		return nil, fmt.Errorf("failed to create setup secrets directory: %w", err)
	}
	if err := os.Chmod(secretsDir, DefaultSecretDirPerm); err != nil {
		return nil, fmt.Errorf("failed to secure setup secrets directory: %w", err)
	}
	lockPath := filepath.Join(secretsDir, ".setup_locked")
	if fileExists(lockPath) {
		now := options.Now().UTC()
		if err := invalidateBootstrapToken(secretsDir, now); err != nil {
			return nil, fmt.Errorf("failed to seal locked setup credentials: %w", err)
		}
		state, err := loadBootstrapState(filepath.Join(secretsDir, BootstrapStateFileName))
		if err != nil {
			return nil, fmt.Errorf("failed to load locked setup state: %w", err)
		}
		executor := NewPrivilegedExecutor(secretsDir, filepath.Join(secretsDir, "qubesight.conf"))
		executor.SetOfflineBundle(bundleDir, trustedPubKey)
		executor.SetLocalDeploy(options.LocalDeploy)
		upgradeMgr := NewUpgradeManager(secretsDir, "2.0.0", trustedPubKey, executor)
		return &SetupServer{
			BundleDir:        bundleDir,
			ManifestPath:     manifestPath,
			TrustedPublicKey: trustedPubKey,
			SecretsDir:       secretsDir,
			Executor:         executor,
			UpgradeMgr:       upgradeMgr,
			isLocked:         true,
			bootstrap:        state,
			now:              options.Now,
			probeClient:      options.ProbeClient,
			sessionTTL:       options.SessionTTL,
		}, nil
	}

	tokenPath := BootstrapTokenPath(secretsDir)
	token, tokenCreated, err := EnsureSecretFile(tokenPath)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize setup bootstrap token: %w", err)
	}
	if decoded, err := hex.DecodeString(token); err != nil || len(decoded) < MinSecretBytes {
		return nil, errors.New("setup bootstrap token file is invalid; refusing to start")
	}

	statePath := filepath.Join(secretsDir, BootstrapStateFileName)
	state, err := loadBootstrapState(statePath)
	if errors.Is(err, os.ErrNotExist) {
		if !tokenCreated {
			return nil, errors.New("setup bootstrap state is missing for an existing token; refusing to start")
		}
		now := options.Now().UTC()
		state = bootstrapState{
			TokenHash: tokenHash(token),
			IssuedAt:  now,
			ExpiresAt: now.Add(options.TokenTTL),
		}
		if err := writeBootstrapState(statePath, state); err != nil {
			return nil, fmt.Errorf("failed to persist setup bootstrap state: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("failed to load setup bootstrap state: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(state.TokenHash), []byte(tokenHash(token))) != 1 {
		return nil, errors.New("setup bootstrap token and state do not match; refusing to start")
	}

	executor := NewPrivilegedExecutor(secretsDir, filepath.Join(secretsDir, "qubesight.conf"))
	executor.SetOfflineBundle(bundleDir, trustedPubKey)
	executor.SetLocalDeploy(options.LocalDeploy)
	isLocked := false
	if _, err := os.Stat(filepath.Join(secretsDir, ".setup_locked")); err == nil {
		isLocked = true
	}

	upgradeMgr := NewUpgradeManager(secretsDir, "2.0.0", trustedPubKey, executor)

	return &SetupServer{
		Token:            token,
		BundleDir:        bundleDir,
		ManifestPath:     manifestPath,
		TrustedPublicKey: trustedPubKey,
		SecretsDir:       secretsDir,
		Executor:         executor,
		UpgradeMgr:       upgradeMgr,
		isLocked:         isLocked,
		bootstrap:        state,
		now:              options.Now,
		probeClient:      options.ProbeClient,
		sessionTTL:       options.SessionTTL,
	}, nil
}

// BootstrapTokenPath returns the owner-readable path from which the operator
// can obtain the out-of-band token. The token itself is never printed by the
// setup server or embedded in a URL.
func BootstrapTokenPath(secretsDir string) string {
	if secretsDir == "" {
		secretsDir = "./secrets"
	}
	return filepath.Join(filepath.Clean(secretsDir), BootstrapTokenFileName)
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func loadBootstrapState(path string) (bootstrapState, error) {
	if err := enforcePrivateFilePermissions(path); err != nil {
		return bootstrapState{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return bootstrapState{}, err
	}
	var state bootstrapState
	if err := json.Unmarshal(data, &state); err != nil {
		return bootstrapState{}, fmt.Errorf("invalid bootstrap state: %w", err)
	}
	if state.TokenHash == "" || state.IssuedAt.IsZero() || state.ExpiresAt.IsZero() {
		return bootstrapState{}, errors.New("incomplete bootstrap state")
	}
	return state, nil
}

func writeBootstrapState(path string, state bootstrapState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmpPath, append(data, '\n'), DefaultSecretFilePerm); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, DefaultSecretFilePerm); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return enforcePrivateFilePermissions(path)
}

func invalidateBootstrapToken(secretsDir string, now time.Time) error {
	statePath := filepath.Join(secretsDir, BootstrapStateFileName)
	state, err := loadBootstrapState(statePath)
	if errors.Is(err, os.ErrNotExist) {
		usedAt := now
		state = bootstrapState{
			TokenHash: tokenHash("permanently-locked"),
			IssuedAt:  now,
			ExpiresAt: now,
			UsedAt:    &usedAt,
		}
	} else if err != nil {
		return err
	} else {
		usedAt := now
		state.UsedAt = &usedAt
		state.ExpiresAt = now
	}
	if err := writeBootstrapState(statePath, state); err != nil {
		return err
	}
	if err := os.Remove(BootstrapTokenPath(secretsDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Router returns an http.Handler with all setup routes and security middlewares configured.
func (s *SetupServer) Router() http.Handler {
	mux := http.NewServeMux()

	// 1. Static Web Assets (embedded, zero CDN)
	webSub, err := fs.Sub(WebFS, "web")
	if err == nil {
		mux.Handle("/web/", http.StripPrefix("/web/", http.FileServer(http.FS(webSub))))
	}

	// 2. Root HTML UI handler
	mux.HandleFunc("/", s.handleIndex)

	// 3. Health check (unauthenticated)
	mux.HandleFunc("/healthz", s.handleHealthz)

	// 4. One-time out-of-band bootstrap token exchange. This endpoint is the
	// only place where the bootstrap token is accepted.
	mux.HandleFunc("/api/setup/session", s.handleSetupSession)

	// 5. Authenticated API Endpoints
	mux.HandleFunc("/api/preflight", s.requireUnlocked(s.requireAuth(s.handlePreflight)))
	mux.HandleFunc("/api/bundle/verify", s.requireUnlocked(s.requireAuth(s.handleVerifyBundle)))
	mux.HandleFunc("/api/plan/validate", s.requireUnlocked(s.requireAuth(s.handleValidatePlan)))
	mux.HandleFunc("/api/plan/preview", s.requireUnlocked(s.requireAuth(s.handlePreviewPlan)))
	mux.HandleFunc("/api/plan/probe-db", s.requireUnlocked(s.requireAuth(s.handleProbeDB)))
	mux.HandleFunc("/api/plan/apply", s.requireUnlocked(s.requireAuth(s.handleApplyPlan)))
	mux.HandleFunc("/api/plan/resume", s.requireUnlocked(s.requireAuth(s.handleResumePlan)))
	mux.HandleFunc("/api/plan/progress", s.requireAuth(s.handleProgress))
	mux.HandleFunc("/api/hosts/probe", s.requireUnlocked(s.requireAuth(s.handleProbeHosts)))
	mux.HandleFunc("/api/capacity/recommend", s.requireUnlocked(s.requireAuth(s.handleCapacityRecommend)))
	mux.HandleFunc("/api/backup/sftp/check", s.requireUnlocked(s.requireAuth(s.handleBackupSFTPCheck)))
	mux.HandleFunc("/api/status", s.requireAuth(s.handleStatus))
	mux.HandleFunc("/api/setup/lock", s.requireAuth(s.handleLock))
	mux.HandleFunc("/api/setup/diagnostics", s.requireAuth(s.handleDiagnostics))
	mux.HandleFunc("/api/upgrade/verify", s.requireAuth(s.handleUpgradeVerify))
	mux.HandleFunc("/api/upgrade/apply", s.requireAuth(s.handleUpgradeApply))
	mux.HandleFunc("/api/upgrade/status", s.requireAuth(s.handleUpgradeStatus))

	return s.securityMiddleware(mux)
}

func (s *SetupServer) securityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Strict CSP preventing any external egress or injection
		w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data:; connect-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if _, present := r.URL.Query()["token"]; present {
			// Bootstrap credentials must never be accepted in or exposed through
			// URLs. Apply this before dispatch so health, static, UI, and API
			// routes all have the same rejection behavior.
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "bootstrap token must not be supplied in URL", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *SetupServer) authenticateRequest(r *http.Request) bool {
	if r.URL.Query().Get("token") != "" || r.Header.Get("X-Setup-Token") != "" {
		return false
	}

	credential := ""
	if cookie, err := r.Cookie(SetupSessionCookieName); err == nil && cookie != nil {
		credential = cookie.Value
	}
	if credential == "" {
		// This header is useful for non-browser local operators without putting
		// the one-time bootstrap token in the request URL.
		credential = r.Header.Get("X-Setup-Session")
	}
	if credential == "" {
		return false
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.bootstrap.SessionHash == "" || s.bootstrap.SessionExpiresAt.IsZero() {
		return false
	}
	if !s.now().UTC().Before(s.bootstrap.SessionExpiresAt) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tokenHash(credential)), []byte(s.bootstrap.SessionHash)) == 1
}

func (s *SetupServer) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authenticateRequest(r) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":   "unauthorized",
				"message": "Valid setup token required to access offline setup API",
			})
			return
		}
		next(w, r)
	}
}

func (s *SetupServer) setupPermanentlyLocked() bool {
	s.mu.RLock()
	locked := s.isLocked
	s.mu.RUnlock()
	return locked || s.Executor.IsLocked() || fileExists(filepath.Join(s.SecretsDir, ".setup_locked"))
}

func (s *SetupServer) requireUnlocked(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.setupPermanentlyLocked() {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusLocked)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":   "setup_locked",
				"message": "Setup has already been completed and permanently locked.",
			})
			return
		}
		next(w, r)
	}
}

func (s *SetupServer) handleSetupSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.setupPermanentlyLocked() {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusLocked)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "setup_locked", "message": "Setup is permanently locked"})
		return
	}

	bootstrapToken := strings.TrimSpace(r.Header.Get("X-Setup-Token"))
	if bootstrapToken == "" {
		writeSetupAuthError(w, http.StatusUnauthorized)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	if s.bootstrap.UsedAt != nil || !now.Before(s.bootstrap.ExpiresAt) {
		writeSetupAuthError(w, http.StatusUnauthorized)
		return
	}
	if subtle.ConstantTimeCompare([]byte(tokenHash(bootstrapToken)), []byte(s.bootstrap.TokenHash)) != 1 {
		writeSetupAuthError(w, http.StatusUnauthorized)
		return
	}

	session, err := GenerateCSPRNGSecret(MinSecretBytes)
	if err != nil {
		writeSetupAuthError(w, http.StatusInternalServerError)
		return
	}
	usedAt := now
	previous := s.bootstrap
	s.bootstrap.UsedAt = &usedAt
	s.bootstrap.SessionHash = tokenHash(session)
	s.bootstrap.SessionExpiresAt = now.Add(s.sessionTTL)
	if err := writeBootstrapState(filepath.Join(s.SecretsDir, BootstrapStateFileName), s.bootstrap); err != nil {
		s.bootstrap = previous
		writeSetupAuthError(w, http.StatusInternalServerError)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SetupSessionCookieName,
		Value:    session,
		Path:     "/",
		Expires:  s.bootstrap.SessionExpiresAt,
		MaxAge:   maxCookieAge(s.bootstrap.SessionExpiresAt.Sub(now)),
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":     "authenticated",
		"expires_at": s.bootstrap.SessionExpiresAt,
	})
}

func maxCookieAge(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	seconds := int(d / time.Second)
	if seconds < 1 {
		return 1
	}
	return seconds
}

func writeSetupAuthError(w http.ResponseWriter, status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":   "unauthorized",
		"message": "Valid setup bootstrap token required",
	})
}

func (s *SetupServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	content, err := WebFS.ReadFile("web/index.html")
	if err != nil {
		http.Error(w, "Setup UI template not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(content)
}

func (s *SetupServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "ok",
		"mode":   "offline-setup",
	})
}

func (s *SetupServer) handlePreflight(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx := r.Context()
	results := RunPreflightChecks(ctx, s.SecretsDir)

	allPassed := true
	for _, res := range results {
		if !res.Passed {
			allPassed = false
			break
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"all_passed": allPassed,
		"checks":     results,
	})
}

func (s *SetupServer) handleVerifyBundle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	manifestPath := s.ManifestPath
	if manifestPath == "" || !fileExists(manifestPath) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(BundleValidationReport{
			Valid:          false,
			SignatureValid: false,
			TargetValid:    false,
			FilesValid:     false,
			Errors:         []string{fmt.Sprintf("Bundle manifest not found at %q", manifestPath)},
			HostInfo:       DetectHostOS(),
		})
		return
	}

	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(BundleValidationReport{
			Valid:          false,
			SignatureValid: false,
			TargetValid:    false,
			FilesValid:     false,
			Errors:         []string{fmt.Sprintf("Failed to load manifest: %v", err)},
			HostInfo:       DetectHostOS(),
		})
		return
	}

	report := manifest.ValidateFullBundle(s.BundleDir, s.TrustedPublicKey)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(report)
}

func (s *SetupServer) handleValidatePlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.isLocked || s.Executor.IsLocked() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusLocked)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "setup_locked",
			"message": "Setup has already been completed and locked. Further modifications are prohibited.",
		})
		return
	}

	var plan SetupPlan
	if err := json.NewDecoder(r.Body).Decode(&plan); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "bad_request",
			"message": "Invalid JSON payload",
		})
		return
	}

	// Validate Plan Fields
	if err := validatePlan(&plan); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "validation_failed",
			"message": err.Error(),
		})
		return
	}

	detailed := DefaultDetailedSetupPlan()
	detailed.AdminUser = plan.AdminUser
	detailed.AdminPassword = plan.AdminPassword
	detailed.DeploymentMode = DeploymentMode(plan.DeploymentMode)
	detailed.ClickHouse.Mode = ClickHouseMode(plan.ClickHouseMode)
	if plan.StorageSize != "" {
		detailed.Resources.ClickHouseStorageSize = plan.StorageSize
	}
	_ = detailed.Validate()
	s.validatedPlan = detailed

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"valid":   true,
		"message": "Plan validated successfully",
		"plan": map[string]string{
			"admin_user":      plan.AdminUser,
			"deployment_mode": plan.DeploymentMode,
			"clickhouse_mode": plan.ClickHouseMode,
			"storage_size":    plan.StorageSize,
		},
	})
}

func (s *SetupServer) handlePreviewPlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var plan DetailedSetupPlan
	if err := json.NewDecoder(r.Body).Decode(&plan); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "bad_request",
			"message": fmt.Sprintf("Invalid plan payload: %v", err),
		})
		return
	}

	if err := plan.Validate(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "validation_failed",
			"message": err.Error(),
		})
		return
	}

	s.mu.Lock()
	if s.isLocked || s.Executor.IsLocked() {
		s.mu.Unlock()
		plan.ZeroizeCredentials()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusLocked)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "setup_locked",
			"message": "Setup has already been completed and locked.",
		})
		return
	}
	s.validatedPlan = &plan
	// Build the response snapshot before releasing s.mu. Apply can zeroize the
	// server-owned plan immediately after acquiring the executor lease; reading
	// the mutable plan after unlock would race with that zeroization.
	preview := plan.SanitizedPreview()
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"valid":   true,
		"preview": preview,
	})
}

func (s *SetupServer) handleProbeDB(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Endpoint string `json:"endpoint"`
		Port     int    `json:"port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid payload"})
		return
	}

	if req.Port <= 0 {
		req.Port = 8123
	}
	if req.Endpoint == "" {
		req.Endpoint = "127.0.0.1"
	}

	addr := net.JoinHostPort(req.Endpoint, fmt.Sprintf("%d", req.Port))
	// A TCP handshake alone is not enough to establish that the endpoint is a
	// ClickHouse HTTP service: a listener can accept and immediately close the
	// connection. Probe the deterministic HTTP /ping contract instead.
	probeURL := (&url.URL{Scheme: "http", Host: addr, Path: "/ping"}).String()
	client := s.probeClient
	if client == nil {
		client = &http.Client{
			Timeout: 1500 * time.Millisecond,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: &http.Transport{
				Proxy: nil,
			},
		}
	}
	response, err := client.Get(probeURL)
	connected := false
	if err == nil {
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		connected = response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"endpoint":  req.Endpoint,
		"port":      req.Port,
		"connected": connected,
		"message":   fmt.Sprintf("HTTP /ping probe to %s result: connected=%t", addr, connected),
	})
}

func (s *SetupServer) handleApplyPlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.mu.Lock()
	if s.isLocked || s.Executor.IsLocked() {
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusLocked)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "setup_locked",
			"message": "Setup has already been completed and locked.",
		})
		return
	}

	plan := s.validatedPlan
	if plan == nil {
		// Attempt to read from body if not previously validated
		var p DetailedSetupPlan
		if err := json.NewDecoder(r.Body).Decode(&p); err == nil {
			if err := p.Validate(); err == nil {
				plan = &p
				s.validatedPlan = plan
			}
		}
	}

	if plan == nil {
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "plan_required",
			"message": "Valid setup plan must be provided or previewed before applying.",
		})
		return
	}

	// Acquire single execution lease
	leaseOwner := r.RemoteAddr
	started, err := s.Executor.AcquireLeaseIfNeeded(plan, leaseOwner)
	if err != nil {
		// Do not retain credentials from a rejected apply attempt either.
		plan.ZeroizeCredentials()
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "lease_conflict",
			"message": err.Error(),
		})
		return
	}
	// The executor now owns an independent plan snapshot. Clear the HTTP-layer
	// copy immediately so plaintext credentials do not remain in server state.
	plan.ZeroizeCredentials()
	s.mu.Unlock()

	if started {
		// Launch execution in background goroutine. Idempotent replays only
		// observe the already-running lease and must not start another run.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), s.Executor.ApplyTimeout())
			defer cancel()
			_ = s.Executor.ExecutePlan(ctx)
		}()
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "applying",
		"message": "Setup plan execution started successfully in background.",
	})
}

func (s *SetupServer) handleProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	status, step, pct, events, _ := s.Executor.Snapshot()
	// handleLock updates isLocked under s.mu. Read the flag under the same
	// lock so concurrent progress polling and the permanent-lock transition do
	// not race.
	s.mu.RLock()
	isLocked := s.isLocked
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":           status,
		"current_step":     step,
		"progress_percent": pct,
		"events":           events,
		"is_locked":        status == StatusLocked || isLocked,
		// The console address if the services were really started in a single-host install; false if only configuration was prepared.
		"services_started": s.Executor.ServicesStarted(),
		"console_url":      s.Executor.ConsoleURL(),
	})
}

func (s *SetupServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	execStatus, currentStep, progressPercent, events, executorPlanPreview := s.Executor.Snapshot()
	state := "ready"
	if s.isLocked || execStatus == StatusLocked {
		state = "locked"
	} else if execStatus == StatusRunning {
		state = "applying"
	} else if s.validatedPlan != nil {
		state = "plan_validated"
	}

	response := map[string]interface{}{
		"state":     state,
		"is_locked": s.isLocked || execStatus == StatusLocked,
		"has_plan":  s.validatedPlan != nil,
		"host":      DetectHostOS(),
		"progress": map[string]interface{}{
			"status":           execStatus,
			"current_step":     currentStep,
			"progress_percent": progressPercent,
			// Refresh must restore the same redacted event journal that the
			// progress endpoint exposes. Events are already secret-redacted by
			// the executor before they reach this response.
			"events":           events,
			"services_started": s.Executor.ServicesStarted(),
			"console_url":      s.Executor.ConsoleURL(),
		},
	}
	// A refresh must be able to restore the review screen without persisting
	// or re-displaying credentials. Only the server-side redacted preview is
	// sent to the browser.
	if executorPlanPreview != nil {
		response["plan_preview"] = executorPlanPreview
	} else if s.validatedPlan != nil {
		response["plan_preview"] = s.validatedPlan.SanitizedPreview()
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func (s *SetupServer) handleLock(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := s.Executor.PermanentLock(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(err.Error(), "running") {
			w.WriteHeader(http.StatusConflict)
		} else {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "lock_failed", "message": RedactSecrets(err.Error())})
		return
	}

	s.mu.Lock()
	s.isLocked = true
	s.validatedPlan = nil
	now := s.now().UTC()
	s.bootstrap.UsedAt = &now
	s.bootstrap.ExpiresAt = now
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "locked",
		"message": "Setup wizard permanently locked.",
	})
}

type ProbeHostsRequest struct {
	Hosts []HostSpec `json:"hosts"`
}

type ProbeHostsResponse struct {
	Results []RemotePreflightResult `json:"results"`
	Passed  bool                    `json:"passed"`
}

func (s *SetupServer) handleProbeHosts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req ProbeHostsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid JSON", "message": err.Error()})
		return
	}

	if len(req.Hosts) == 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "missing hosts", "message": "At least one host must be provided"})
		return
	}

	dummyPlan := DefaultDetailedSetupPlan()
	dummyPlan.DeploymentMode = DeploymentDistributed
	dummyPlan.Hosts = req.Hosts

	allPassed := true
	results := make([]RemotePreflightResult, 0, len(req.Hosts))

	for _, h := range req.Hosts {
		exec, err := s.Executor.execFactory(r.Context(), h)
		if err != nil {
			results = append(results, RemotePreflightResult{
				HostID: h.ID,
				Passed: false,
				Errors: []string{fmt.Sprintf("SSH connection failure: %v", err)},
			})
			allPassed = false
			continue
		}

		res := runBoundedRemotePreflight(r.Context(), h, NewAllowlistedOperationExecutor(exec, 10*time.Second), dummyPlan)
		_ = exec.Close()
		if !res.Passed {
			allPassed = false
		}
		results = append(results, res)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ProbeHostsResponse{
		Results: results,
		Passed:  allPassed,
	})
}

func (s *SetupServer) handleResumePlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// The HTTP lock endpoint records the permanent lock on SetupServer, while
	// a completed execution records it on the executor. Resume must honor both
	// sources; otherwise /api/setup/lock can be followed by a successful 200
	// resume response.
	s.mu.RLock()
	isLocked := s.isLocked || s.Executor.IsLocked()
	s.mu.RUnlock()
	if isLocked {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "locked", "message": "Setup wizard is locked; execution prohibited"})
		return
	}

	if err := s.Executor.PrepareResume(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "resume_unavailable", "message": RedactSecrets(err.Error())})
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), s.Executor.ApplyTimeout())
		defer cancel()
		_ = s.Executor.ExecutePlan(ctx)
	}()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":  "resumed",
		"message": "Resumed installation execution from journal.",
	})
}

func validatePlan(p *SetupPlan) error {
	p.AdminUser = strings.TrimSpace(p.AdminUser)
	if p.AdminUser == "" {
		return errors.New("administrator username is required")
	}
	if err := validateAdminUsername(p.AdminUser); err != nil {
		return err
	}

	// Password validation: minimum 10 characters, upper, lower, number, special char
	if len(p.AdminPassword) < 10 {
		return errors.New("administrator password must be at least 10 characters")
	}
	var hasUpper, hasLower, hasDigit, hasSpecial bool
	for _, c := range p.AdminPassword {
		switch {
		case unicode.IsUpper(c):
			hasUpper = true
		case unicode.IsLower(c):
			hasLower = true
		case unicode.IsDigit(c):
			hasDigit = true
		case unicode.IsPunct(c) || unicode.IsSymbol(c):
			hasSpecial = true
		}
	}
	if !hasUpper || !hasLower || !hasDigit || !hasSpecial {
		return errors.New("administrator password must contain uppercase, lowercase, digit, and special characters")
	}

	if p.DeploymentMode != "single_host" && p.DeploymentMode != "distributed" {
		return fmt.Errorf("invalid deployment mode: %s (expected single_host or distributed)", p.DeploymentMode)
	}

	if p.ClickHouseMode != "new" && p.ClickHouseMode != "existing" {
		return fmt.Errorf("invalid clickhouse mode: %s (expected new or existing)", p.ClickHouseMode)
	}

	p.StorageSize = strings.TrimSpace(p.StorageSize)
	if p.StorageSize != "" && !storageSizePattern.MatchString(p.StorageSize) {
		return fmt.Errorf("invalid storage size format: %q (expected format like 500Gi, 2Ti, 10Ti)", p.StorageSize)
	}

	return nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (s *SetupServer) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	confPath := filepath.Join(s.SecretsDir, "qubesight.conf")
	bundle, err := GenerateDiagnosticBundle(r.Context(), s.SecretsDir, confPath, s.Executor)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "diagnostic_failed", "message": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(bundle)
}

func (s *SetupServer) handleUpgradeVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		BundleDir string `json:"bundle_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		req.BundleDir = s.BundleDir
	}
	if req.BundleDir == "" {
		req.BundleDir = s.BundleDir
	}

	manifest, err := s.UpgradeMgr.VerifyUpgradePackage(req.BundleDir)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":   "verification_failed",
			"message": err.Error(),
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"valid":           true,
		"current_version": s.UpgradeMgr.GetCurrentVersion(),
		"target_version":  manifest.Release,
		"manifest":        manifest,
	})
}

func (s *SetupServer) handleUpgradeApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var spec UpgradeSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_request", "message": "Invalid JSON"})
		return
	}
	if spec.BundleDir == "" {
		spec.BundleDir = s.BundleDir
	}

	result, err := s.UpgradeMgr.ApplyUpgrade(r.Context(), spec)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(result)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *SetupServer) handleUpgradeStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.mu.RLock()
	isLocked := s.isLocked
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"current_version": s.UpgradeMgr.GetCurrentVersion(),
		"is_locked":       isLocked || s.Executor.IsLocked(),
	})
}
