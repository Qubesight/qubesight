// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/guardiumsync"
	"github.com/qubesight/control-plane/internal/secrets"
	"golang.org/x/crypto/ssh"
)

// Guardium integration status values
const (
	GuardiumStatusConnected     = "connected"
	GuardiumStatusFailed        = "failed"
	GuardiumStatusNotConfigured = "not_configured"
)

var uuidRegex = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// DBProvider provides a database connection pool that dynamically updates on credential reload.
type DBProvider interface {
	DB() *sql.DB
}

type staticDBProvider struct {
	db *sql.DB
}

func (s staticDBProvider) DB() *sql.DB {
	return s.db
}

type GuardiumManager struct {
	Repo *db.ClickHouseRepo
	// verbGuard remembers the answer of the stored-verb guard (verb_guard_cache.go).
	verbGuard verbGuardCache
	// ColdSource gives the combined source that replaces the activity table if the range extends into the cold tier (Assurance connects it).
	ColdSource func(ctx context.Context, from, to time.Time) (string, bool)
	// ColdPrune: the archive days the report filters (those that have a counterpart in the dashboard summary) can match; see coldtier_prune.go.
	ColdPrune func(ctx context.Context, from, to time.Time, conds []string, args []any) (*coldPrune, bool)
	// HotCutoff: if the locked archive is open, the moment the hot tier starts (events older than this are read only from the archive in a raw read); ok=false: the archive is closed
	// or could not be read.
	HotCutoff         func(ctx context.Context) (time.Time, bool)
	ReportCatalog     *ReportCatalog
	DB                *sql.DB
	dbProvider        DBProvider
	dbMu              sync.RWMutex
	BaseCtx           context.Context
	ctxMu             sync.RWMutex
	SyncEngine        *guardiumsync.SyncEngine
	groupSyncMu       sync.Mutex
	groupSyncState    groupSyncJob
	objectLookupMu    sync.Mutex
	objectLookupReady bool
	// restoreTablesReady: the restore tables/columns are prepared once per process
	// (running DDL on every API request produced a 20-60 s delay).
	restoreTablesMu     sync.Mutex
	restoreTablesReady  atomic.Bool
	sentenceLookupMu    sync.Mutex
	sentenceLookupReady bool
	// The last incremental refresh moment of the Join caches in a cluster (guardium_join_refresh.go).
	objectJoinDone          chan struct{} // the finish marker of the running refresh
	sentenceJoinDone        chan struct{}
	objectJoinRefreshing    bool // a refresh is running (it runs outside the lock; guardium_join_refresh.go)
	sentenceJoinRefreshing  bool
	objectJoinRefreshedAt   time.Time
	sentenceJoinRefreshedAt time.Time
	// Restore write observability is instance-scoped. Production managers leave
	// these nil and call ClickHouse directly; tests inject them per-manager.
	restoreStageHook        func(stage string, detail interface{})
	restoreBatchSendWrapper func(send func() error) error
	// restoreAttemptLockHook is instance-scoped test-only observability for the
	// inter-process attempt lock. Production managers leave it nil.
	restoreAttemptLockHook func(stage string, attemptDir string) error
	// Health collection keeps its own run guards and schema state. The worker
	// owns the periodic loops; the control-plane only reads the persisted data.
	healthRunMu         sync.Mutex
	healthRunning       bool
	healthSnapshotMu    sync.RWMutex
	healthSnapshotRunMu sync.Mutex
	healthSnapshot      *GuardiumHealthResponse
	healthSnapshotAt    time.Time
	bufferUsageRunMu    sync.Mutex
	bufferUsageRunning  bool
	healthSchemaMu      sync.Mutex
	healthSchemaReady   bool
	snmpSchemaMu        sync.Mutex
	snmpSchemaReady     bool
	snmpPollMu          sync.Mutex
	snmpPreviousMu      sync.Mutex
	snmpPrevious        map[string]guardiumSNMPCounters
	snmpPatchMu         sync.Mutex
	snmpPatchCache      map[string]guardiumSNMPPatchCacheEntry
	snmpCommunityLoad   func(context.Context, string, string) (string, error)
	snmpCommunitySave   func(context.Context, string, string, string) error
	snmpTargetPoll      func(context.Context, guardiumSNMPTarget) GuardiumSNMPSample
	healthRESTCall      guardiumHealthRESTCall
	healthSSHCommand    guardiumHealthSSHCommand
	healthLeaseProvider GuardiumHealthLeaseProvider
	healthLeaseOwner    string
	// healthSettingsLookup is a narrow test seam. Production reads the same
	// encrypted settings source used by all other Guardium operations.
	healthSettingsLookup func(context.Context, string) (*GuardiumFullSettings, error)

	// Report-based instant health (the 5-minute Managed Units / S-TAP / GIM read): table preparation and single-run protection.
	healthReportsSchemaMu    sync.Mutex
	healthReportsSchemaReady bool
	healthReportsRunMu       sync.Mutex
	healthReportsRunning     bool

	// Guardium SSH host key pinning (guardium_ssh_hostkey.go): if sshPins is nil the PostgreSQL store is used (a test seam);
	// auditSink writes the pinning/mismatch events to the self-audit (the control-plane and the worker connect their own audit service).
	sshPins   sshHostKeyStore
	auditMu   sync.RWMutex
	auditSink func(AuditEvent)
}

func NewGuardiumManager(repo *db.ClickHouseRepo) *GuardiumManager {
	// Snapshot, job and audit records are only in PostgreSQL; they are kept in memory until PostgreSQL is connected (not written to ClickHouse).
	return &GuardiumManager{
		Repo:       repo,
		SyncEngine: guardiumsync.NewSyncEngine(),
	}
}

func (gm *GuardiumManager) SetBaseContext(ctx context.Context) {
	gm.ctxMu.Lock()
	defer gm.ctxMu.Unlock()
	gm.BaseCtx = ctx
}

func (gm *GuardiumManager) BaseContext() context.Context {
	gm.ctxMu.RLock()
	defer gm.ctxMu.RUnlock()
	if gm.BaseCtx != nil {
		return gm.BaseCtx
	}
	return context.Background()
}

// MetadataDB is the PostgreSQL settings database (nil if not connected).
func (gm *GuardiumManager) MetadataDB() *sql.DB { return gm.getDB() }

func (gm *GuardiumManager) getDB() *sql.DB {
	gm.dbMu.RLock()
	defer gm.dbMu.RUnlock()
	if gm.dbProvider != nil {
		return gm.dbProvider.DB()
	}
	return gm.DB
}

func (gm *GuardiumManager) SetDB(db *sql.DB) {
	gm.dbMu.Lock()
	defer gm.dbMu.Unlock()
	gm.DB = db
	gm.dbProvider = staticDBProvider{db: db}
	gm.SyncEngine = guardiumsync.NewSyncEngineWithDB(db)
	setGuardiumTLSSource(gm.getDB)
}

func (gm *GuardiumManager) SetDBProvider(provider DBProvider) {
	gm.dbMu.Lock()
	defer gm.dbMu.Unlock()
	gm.dbProvider = provider
	if provider != nil {
		gm.DB = provider.DB()
	}
	gm.SyncEngine = guardiumsync.NewSyncEngineWithProvider(provider)
	setGuardiumTLSSource(gm.getDB)
}

func (gm *GuardiumManager) UpdateDB(newDB *sql.DB) {
	gm.dbMu.Lock()
	defer gm.dbMu.Unlock()
	gm.DB = newDB
	if gm.dbProvider == nil {
		gm.dbProvider = staticDBProvider{db: newDB}
	}
	if gm.SyncEngine != nil {
		gm.SyncEngine.UpdateDB(newDB)
	}
}

func (gm *GuardiumManager) GetSyncEngine() *guardiumsync.SyncEngine {
	gm.dbMu.Lock()
	defer gm.dbMu.Unlock()
	if gm.SyncEngine == nil {
		if gm.dbProvider != nil {
			gm.SyncEngine = guardiumsync.NewSyncEngineWithProvider(gm.dbProvider)
		} else {
			gm.SyncEngine = guardiumsync.NewSyncEngineWithDB(gm.DB)
		}
	}
	return gm.SyncEngine
}

type GuardiumSettings struct {
	Name            string `json:"name"`
	CmIP            string `json:"cm_ip"`
	CliUsername     string `json:"cli_username"`
	Status          string `json:"status"`
	StatusDetail    string `json:"status_detail"`
	ClientID        string `json:"client_id"`
	HasAPIToken     bool   `json:"has_api_token"`
	APITokenMasked  string `json:"api_token_masked,omitempty"`
	APITokenType    string `json:"api_token_type"`
	APIStatus       string `json:"api_status"`
	APIStatusDetail string `json:"api_status_detail"`
	LastCheckedAt   string `json:"last_checked_at"`
}

type GuardiumFullSettings struct {
	Name            string
	CmIP            string
	CliUsername     string
	CliPasswordEnc  string
	Status          string
	StatusDetail    string
	ClientID        string
	ClientSecretEnc string
	APITokenEnc     string
	APITokenType    string
	APIStatus       string
	APIStatusDetail string
	LastCheckedAt   time.Time
}

type GuardiumBootstrapRequest struct {
	Name          string `json:"name"`
	CmIP          string `json:"cm_ip"`
	CliUsername   string `json:"cli_username"`
	CliPassword   string `json:"cli_password"`
	AdminUsername string `json:"admin_username"`
	AdminPassword string `json:"admin_password"`
	// HostKeyFingerprint: the CM SSH host key fingerprint the administrator approved (pinned only if it is the same as the key presented).
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"`
}

type GuardiumBootstrapStep struct {
	Step        string `json:"step"`
	Status      string `json:"status"` // success | error | skipped
	Description string `json:"description"`
	Command     string `json:"command,omitempty"`
	Output      string `json:"output,omitempty"`
	Detail      string `json:"detail,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	// *_en: the English of the same text (shown when the UI is in English; empty for an unknown text). step stays Turkish as the step's identity.
	StepEN        string `json:"step_en,omitempty"`
	DescriptionEN string `json:"description_en,omitempty"`
	DetailEN      string `json:"detail_en,omitempty"`
}

type GuardiumBootstrapResponse struct {
	Status         string                  `json:"status"` // connected | failed
	Detail         string                  `json:"detail"`
	DetailEN       string                  `json:"detail_en,omitempty"` // the English of Detail (empty for an unknown text)
	DurationMs     int64                   `json:"duration_ms"`
	ClientID       string                  `json:"client_id"`
	HasAPIToken    bool                    `json:"has_api_token"`
	APITokenMasked string                  `json:"api_token_masked,omitempty"`
	Steps          []GuardiumBootstrapStep `json:"steps"`
	// If the CM's SSH host key is not approved or has changed: the presented fingerprint (the request is repeated with host_key_fingerprint).
	HostKeyUnknown bool   `json:"host_key_unknown,omitempty"`
	HostKeyChanged bool   `json:"host_key_changed,omitempty"`
	Fingerprint    string `json:"fingerprint,omitempty"`
	KeyType        string `json:"key_type,omitempty"`
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]interface{}{
		"status": "failed",
		"error":  message,
		"detail": message,
	})
}

// --- Credential encryption (AES-256-GCM) ---

func encryptPassword(plain string) (string, error) { return secrets.Encrypt(plain) }

func decryptPassword(enc string) (string, error) { return secrets.Decrypt(enc) }

func maskToken(token string) string {
	if len(token) <= 8 {
		return "••••••••"
	}
	return token[:4] + "••••••••" + token[len(token)-4:]
}

// --- SSH Connection and Command Execution ---

// createSSHClient connects to the Guardium appliance's CLI (port 22). The host key is checked with the rules of guardium_ssh_hostkey.go;
// the password is not sent with an unapproved or changed key.
func (gm *GuardiumManager) createSSHClient(ctx context.Context, cmIP, username, password string, tr sshTrust) (*ssh.Client, error) {
	tr.Purpose = sshPurposeCLI
	return gm.dialGuardiumSSH(ctx, tr, cmIP, 22, username, password)
}

// ExecuteSSHCommand runs a single command in the CLI (background and health jobs: an unregistered key is pinned on the first connection).
func (gm *GuardiumManager) ExecuteSSHCommand(cmIP, username, password, command string) (string, error) {
	client, err := gm.createSSHClient(context.Background(), cmIP, username, password, backgroundSSHTrust(sshPurposeCLI))
	if err != nil {
		return "", fmt.Errorf("ssh dial failed: %w", err)
	}
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		return "", fmt.Errorf("ssh session failed: %w", err)
	}
	defer session.Close()

	modes := ssh.TerminalModes{
		ssh.ECHO:          0,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := session.RequestPty("vt100", 160, 50, modes); err != nil {
		return "", fmt.Errorf("pty request failed: %w", err)
	}

	stdin, err := session.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		return "", err
	}

	if err := session.Shell(); err != nil {
		return "", err
	}

	var outBuf bytes.Buffer
	var mu sync.Mutex
	done := make(chan struct{})

	go func() {
		defer close(done)
		buf := make([]byte, 2048)
		for {
			n, rErr := stdout.Read(buf)
			if n > 0 {
				mu.Lock()
				outBuf.Write(buf[:n])
				mu.Unlock()
			}
			if rErr != nil {
				break
			}
		}
	}()

	// 1. Wait for Guardium welcome banner & CLI prompt (e.g. 'centralalex...> ' or 'System is now operational')
	startTime := time.Now()
	for time.Since(startTime) < 12*time.Second {
		mu.Lock()
		cur := outBuf.String()
		mu.Unlock()

		if strings.Contains(cur, ">") || strings.Contains(cur, "operational") {
			time.Sleep(600 * time.Millisecond)
			break
		}
		time.Sleep(300 * time.Millisecond)
	}

	// 2. Mark current buffer length and send command
	mu.Lock()
	markPos := outBuf.Len()
	mu.Unlock()

	fmt.Fprintf(stdin, "%s\n", command)

	// 3. Wait for command processing (look for 'ID=', 'ok', 'ERROR' or next prompt '>')
	cmdStart := time.Now()
	for time.Since(cmdStart) < 15*time.Second {
		time.Sleep(500 * time.Millisecond)
		mu.Lock()
		var cmdOut string
		if outBuf.Len() > markPos {
			cmdOut = string(outBuf.Bytes()[markPos:])
		}
		mu.Unlock()

		if strings.Contains(cmdOut, "ok") || strings.Contains(cmdOut, "ID=") || (strings.Count(cmdOut, ">") >= 1 && len(cmdOut) > len(command)+5) {
			time.Sleep(400 * time.Millisecond)
			break
		}
	}

	// 4. Exit session
	fmt.Fprintf(stdin, "exit\n")
	stdin.Close()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}

	mu.Lock()
	result := outBuf.String()
	mu.Unlock()

	return result, nil
}

// --- Persistence ---

func (gm *GuardiumManager) saveFullSettings(ctx context.Context, s GuardiumFullSettings) error {
	if s.Name == "" && s.CmIP != "" {
		s.Name = "CM-" + s.CmIP
	}

	db := gm.getDB()
	if db == nil {
		return errNoConfigDB
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO guardium_cm_settings
		(cm_ip, name, cli_username, cli_password_enc, api_token_enc, status, status_detail, client_id,
		 client_secret_enc, api_token_type, api_status, api_status_detail, last_checked_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW(), NOW())
		ON CONFLICT (cm_ip) DO UPDATE
		SET name = EXCLUDED.name, cli_username = EXCLUDED.cli_username, cli_password_enc = EXCLUDED.cli_password_enc, api_token_enc = EXCLUDED.api_token_enc,
		    status = EXCLUDED.status, status_detail = EXCLUDED.status_detail, client_id = EXCLUDED.client_id,
		    client_secret_enc = EXCLUDED.client_secret_enc, api_token_type = EXCLUDED.api_token_type, api_status = EXCLUDED.api_status,
		    api_status_detail = EXCLUDED.api_status_detail, last_checked_at = NOW(), updated_at = NOW()
	`, s.CmIP, s.Name, s.CliUsername, s.CliPasswordEnc, s.APITokenEnc, s.Status, s.StatusDetail, s.ClientID,
		s.ClientSecretEnc, s.APITokenType, s.APIStatus, s.APIStatusDetail); err != nil {
		return fmt.Errorf("failed to save guardium settings to postgres: %w", err)
	}
	return nil
}

// cmSettingsColumns are the guardium_cm_settings read columns (in the same order as scanCMSettings).
const cmSettingsColumns = `cm_ip, name, cli_username, cli_password_enc, status, status_detail, client_id, client_secret_enc, api_token_enc,
	api_token_type, api_status, api_status_detail, last_checked_at`

func scanCMSettings(scan func(...any) error) (GuardiumFullSettings, error) {
	var s GuardiumFullSettings
	var checked sql.NullTime
	err := scan(&s.CmIP, &s.Name, &s.CliUsername, &s.CliPasswordEnc, &s.Status, &s.StatusDetail, &s.ClientID, &s.ClientSecretEnc, &s.APITokenEnc,
		&s.APITokenType, &s.APIStatus, &s.APIStatusDetail, &checked)
	if checked.Valid {
		s.LastCheckedAt = checked.Time
	}
	return s, err
}

// getAllSettingsRows are the connected Central Managers (PostgreSQL; the most recently updated first).
func (gm *GuardiumManager) getAllSettingsRows(ctx context.Context) ([]GuardiumFullSettings, error) {
	db := gm.getDB()
	if db == nil {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT `+cmSettingsColumns+` FROM guardium_cm_settings WHERE cm_ip != '' ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []GuardiumFullSettings
	for rows.Next() {
		s, err := scanCMSettings(rows.Scan)
		if err != nil {
			return nil, err
		}
		list = append(list, s)
	}
	return list, rows.Err()
}

// configuredCMIPs are the connected Central Manager addresses (used as a bound parameter in the ClickHouse health queries).
func (gm *GuardiumManager) configuredCMIPs(ctx context.Context) ([]string, error) {
	db := gm.getDB()
	if db == nil {
		return nil, errNoConfigDB
	}
	rows, err := db.QueryContext(ctx, `SELECT cm_ip FROM guardium_cm_settings WHERE cm_ip != '' ORDER BY cm_ip`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ips := []string{}
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			return nil, err
		}
		ips = append(ips, ip)
	}
	return ips, rows.Err()
}

func (gm *GuardiumManager) getFullSettingsRow(ctx context.Context) (*GuardiumFullSettings, error) {
	list, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		return nil, err
	}
	if len(list) > 0 {
		return &list[0], nil
	}
	return &GuardiumFullSettings{
		Status:    GuardiumStatusNotConfigured,
		APIStatus: GuardiumStatusNotConfigured,
		ClientID:  "qubesight",
	}, nil
}

func (gm *GuardiumManager) getFullSettingsRowByIP(ctx context.Context, cmIP string) (*GuardiumFullSettings, error) {
	if cmIP == "" {
		return gm.getFullSettingsRow(ctx)
	}
	db := gm.getDB()
	if db == nil {
		return nil, errNoConfigDB
	}
	s, err := scanCMSettings(db.QueryRowContext(ctx, `SELECT `+cmSettingsColumns+` FROM guardium_cm_settings WHERE cm_ip = $1`, cmIP).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("guardium settings for IP %s not found", cmIP)
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// --- OAuth 2.0 Bootstrap and REST API Interaction ---

func newGuardiumHTTPClient() *http.Client {
	return &http.Client{
		CheckRedirect: rejectGuardiumRedirect,
		Transport: &http.Transport{
			TLSClientConfig: guardiumTLSConfig(),
		},
		Timeout: 60 * time.Second,
	}
}

type OAuthTokenResponse struct {
	AccessToken  string      `json:"access_token"`
	TokenType    string      `json:"token_type"`
	ExpiresIn    interface{} `json:"expires_in"`
	RefreshToken string      `json:"refresh_token"`
	Scope        string      `json:"scope"`
}

func RequestOAuthToken(cmIP, clientID, clientSecret, username, password string) (string, string, string, error) {
	tokenURL := fmt.Sprintf("https://%s:8443/oauth/token", cmIP)

	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	form.Set("grant_type", "password")
	form.Set("username", username)
	form.Set("password", password)

	req, err := http.NewRequest(http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", "", fmt.Errorf("failed to create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := newGuardiumHTTPClient()
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("oauth token request failed: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "", "", fmt.Errorf("failed to read token response: %w", err)
	}

	bodyStr := strings.TrimSpace(string(bodyBytes))
	if resp.StatusCode >= 400 {
		return "", "", bodyStr, fmt.Errorf("oauth token endpoint error (HTTP %d)", resp.StatusCode)
	}

	// Try JSON parsing
	var tokenResp OAuthTokenResponse
	if err := json.Unmarshal(bodyBytes, &tokenResp); err == nil && tokenResp.AccessToken != "" {
		return tokenResp.AccessToken, tokenResp.RefreshToken, bodyStr, nil
	}

	// Try space-delimited text parsing (e.g. "2NALqAQ1xifDfTF-CBMv1EqART0 uLWNX265NH7fVZqyu3gw-x37ul0")
	parts := strings.Fields(bodyStr)
	if len(parts) >= 1 && len(parts[0]) > 10 {
		accessToken := parts[0]
		refreshToken := ""
		if len(parts) >= 2 {
			refreshToken = parts[1]
		}
		return accessToken, refreshToken, bodyStr, nil
	}

	return "", "", bodyStr, fmt.Errorf("could not parse access token from response")
}

func CallGuardiumREST(cmIP, token, endpoint, method string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	return CallGuardiumRESTWithContext(ctx, cmIP, token, endpoint, method)
}

func CallGuardiumRESTWithContext(ctx context.Context, cmIP, token, endpoint, method string) ([]byte, int, error) {
	if !strings.HasPrefix(endpoint, "/") {
		endpoint = "/" + endpoint
	}
	fullURL := fmt.Sprintf("https://%s:8443%s", cmIP, endpoint)

	release, err := GlobalGuardiumLimiter.Acquire(ctx, cmIP)
	if err != nil {
		return nil, 0, err
	}
	defer release()

	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	client := newGuardiumHTTPClient()
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	return data, resp.StatusCode, err
}

// --- HTTP Handlers ---

type SettingsListResponse struct {
	Integrations    []GuardiumSettings `json:"integrations"`
	HasIntegration  bool               `json:"has_integration"`
	TotalCM         int                `json:"total_cm"`
	Name            string             `json:"name,omitempty"`
	CmIP            string             `json:"cm_ip,omitempty"`
	CliUsername     string             `json:"cli_username,omitempty"`
	Status          string             `json:"status,omitempty"`
	StatusDetail    string             `json:"status_detail,omitempty"`
	ClientID        string             `json:"client_id,omitempty"`
	HasAPIToken     bool               `json:"has_api_token,omitempty"`
	APITokenMasked  string             `json:"api_token_masked,omitempty"`
	APITokenType    string             `json:"api_token_type,omitempty"`
	APIStatus       string             `json:"api_status,omitempty"`
	APIStatusDetail string             `json:"api_status_detail,omitempty"`
	LastCheckedAt   string             `json:"last_checked_at,omitempty"`
}

func (gm *GuardiumManager) SettingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		gm.DeleteSettingsHandler(w, r)
		return
	}
	if r.Method == http.MethodPost {
		gm.UpdateSettingsHandler(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	list, err := gm.getAllSettingsRows(r.Context())
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("ayarlar okunamadı: ", "failed to read settings: ", err))
		return
	}

	var integrations []GuardiumSettings
	for _, s := range list {
		decryptedToken, _ := decryptPassword(s.APITokenEnc)
		hasToken := decryptedToken != ""

		item := GuardiumSettings{
			Name:            s.Name,
			CmIP:            s.CmIP,
			CliUsername:     s.CliUsername,
			Status:          s.Status,
			StatusDetail:    s.StatusDetail,
			ClientID:        s.ClientID,
			HasAPIToken:     hasToken,
			APITokenType:    s.APITokenType,
			APIStatus:       s.APIStatus,
			APIStatusDetail: s.APIStatusDetail,
		}
		if item.Name == "" {
			item.Name = "CM-" + s.CmIP
		}
		if hasToken {
			item.APITokenMasked = maskToken(decryptedToken)
		}
		if !s.LastCheckedAt.IsZero() {
			item.LastCheckedAt = s.LastCheckedAt.UTC().Format(time.RFC3339)
		}
		integrations = append(integrations, item)
	}

	resp := SettingsListResponse{
		Integrations:   integrations,
		HasIntegration: len(integrations) > 0,
		TotalCM:        len(integrations),
	}

	if len(integrations) > 0 {
		first := integrations[0]
		resp.Name = first.Name
		resp.CmIP = first.CmIP
		resp.CliUsername = first.CliUsername
		resp.Status = first.Status
		resp.StatusDetail = first.StatusDetail
		resp.ClientID = first.ClientID
		resp.HasAPIToken = first.HasAPIToken
		resp.APITokenMasked = first.APITokenMasked
		resp.APITokenType = first.APITokenType
		resp.APIStatus = first.APIStatus
		resp.APIStatusDetail = first.APIStatusDetail
		resp.LastCheckedAt = first.LastCheckedAt
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// UpdateSettingsHandler updates the existing CM integration information.
// POST /api/v1/guardium/settings  {cm_ip, name?, cli_username?, cli_password?}
// Fields left empty do not change; the cm_ip identity is fixed (to change it
// delete and bootstrap again - the OAuth client/report definitions are tied to the IP).
func (gm *GuardiumManager) UpdateSettingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req struct {
		CmIP        string `json:"cm_ip"`
		Name        string `json:"name"`
		CliUsername string `json:"cli_username"`
		CliPassword string `json:"cli_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.CmIP) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("cm_ip zorunludur", "cm_ip is required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	existing, err := gm.getFullSettingsRowByIP(ctx, strings.TrimSpace(req.CmIP))
	if err != nil || existing == nil {
		writeJSONErrorLoc(w, http.StatusNotFound, L("entegrasyon bulunamadı: "+req.CmIP, "integration not found: "+req.CmIP))
		return
	}
	if req.Name != "" {
		existing.Name = req.Name
	}
	if req.CliUsername != "" {
		existing.CliUsername = req.CliUsername
	}
	if req.CliPassword != "" {
		enc, encErr := encryptPassword(req.CliPassword)
		if encErr != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("şifre şifrelenemedi: ", "the password could not be encrypted: ", encErr))
			return
		}
		existing.CliPasswordEnc = enc
	}
	if err := gm.saveFullSettings(ctx, *existing); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kaydedilemedi: ", "could not be saved: ", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "success",
		"cm_ip":  existing.CmIP,
		"name":   existing.Name,
	})
}

func (gm *GuardiumManager) DeleteSettingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	cmIP := strings.TrimSpace(r.URL.Query().Get("cm_ip"))
	if cmIP == "" {
		var body struct {
			CmIP string `json:"cm_ip"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		cmIP = strings.TrimSpace(body.CmIP)
	}

	if cmIP == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Silinecek Central Manager IP adresi (cm_ip) belirtilmelidir.", "The IP address of the Central Manager to delete (cm_ip) must be given."))
		return
	}
	if gm.Repo == nil || gm.Repo.Conn == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse bağlantısı yok; entegrasyon silinemedi", "No ClickHouse connection; the integration could not be deleted"))
		return
	}
	postgresDB := gm.getDB()
	if postgresDB == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("PostgreSQL bağlantısı yok; entegrasyon silinemedi", "No PostgreSQL connection; the integration could not be deleted"))
		return
	}

	log.Printf("[Guardium] Deleting: Central Manager IP = %s", cmIP)
	// Clear per-integration state first. In particular, a later re-integration
	// must start the Buff Usage backfill from the beginning of its two-month window.
	for _, table := range []string{
		"guardium_mu_health",
		"guardium_stap_health",
		"guardium_buffer_usage_import_cursor",
		"guardium_buffer_usage_import_events",
		"guardium_buffer_usage_live_cursor",
		"guardium_buffer_usage_reconcile_runs",
	} {
		query := "ALTER TABLE " + table + " DELETE WHERE cm_ip = ? SETTINGS mutations_sync = 1"
		if err := gm.Repo.Conn.Exec(r.Context(), query, cmIP); err != nil {
			log.Printf("[Guardium] could not delete %s (%s): %v", table, cmIP, err)
			writeJSONErrorLoc(w, http.StatusInternalServerError, L(table+" temizlenemedi: "+err.Error(), table+" could not be cleared: "+err.Error()))
			return
		}
	}

	if _, err := postgresDB.ExecContext(r.Context(), "DELETE FROM guardium_cm_settings WHERE cm_ip = $1", cmIP); err != nil {
		log.Printf("[Guardium] could not delete the PostgreSQL integration (%s): %v", cmIP, err)
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("PostgreSQL entegrasyonu silinemedi: ", "PostgreSQL integration could not be deleted: ", err))
		return
	}
	var postgresRows int
	if err := postgresDB.QueryRowContext(r.Context(), "SELECT count(*) FROM guardium_cm_settings WHERE cm_ip = $1", cmIP).Scan(&postgresRows); err != nil || postgresRows != 0 {
		log.Printf("[Guardium] could not verify the PostgreSQL deletion (%s): rows=%d err=%v", cmIP, postgresRows, err)
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("PostgreSQL silme doğrulanamadı", "PostgreSQL deletion could not be verified"))
		return
	}
	if err := gm.purgeGuardiumPoliciesIfNoIntegration(r.Context()); err != nil {
		log.Printf("[Guardium] policy cleanup could not finish (%s): %v", cmIP, err)
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Entegrasyon silindi fakat Guardium politikaları temizlenemedi: ", "The integration was deleted but Guardium policies could not be cleared: ", err))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":    "success",
		"cm_ip":     cmIP,
		"detail":    fmt.Sprintf("Guardium Central Manager (%s) entegrasyonu ve bağlı kolektör/MU kayıtları başarıyla silindi.", cmIP),
		"detail_en": fmt.Sprintf("The Guardium Central Manager (%s) integration and its collector/MU records were deleted successfully.", cmIP),
	})
}

func (gm *GuardiumManager) RecheckHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	gm.checkHealth()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok", "detail":"Sağlık taraması tamamlandı", "detail_en":"Health check completed"}`))
}

// validGuardiumHost verifies that a Guardium address (Central Manager / collector) is a plain IP or host name.
func validGuardiumHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	return net.ParseIP(h) != nil || trapHostnameRE.MatchString(h)
}

func (gm *GuardiumManager) BootstrapHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)

	writeStep := func(step GuardiumBootstrapStep) {
		step = localizeBootstrapStep(safeBootstrapStep(step))
		json.NewEncoder(w).Encode(step)
		w.Write([]byte("\n"))
		if ok {
			flusher.Flush()
		}
	}

	writeFinal := func(resp GuardiumBootstrapResponse) {
		resp.DetailEN = bootstrapEN(resp.Detail)
		json.NewEncoder(w).Encode(resp)
		w.Write([]byte("\n"))
		if ok {
			flusher.Flush()
		}
	}

	var req GuardiumBootstrapRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "Geçersiz istek gövdesi"})
		return
	}

	req.CmIP = strings.TrimSpace(req.CmIP)
	if req.CmIP == "" || req.CliUsername == "" || req.CliPassword == "" {
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "Eksik bilgi"})
		return
	}
	// The Central Manager address is added to the SSH connection and to the "https://<address>:8443/..." addresses: only an IP or a host name (it cannot contain a path, query, credentials or spaces).
	if !validGuardiumHost(req.CmIP) {
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "Central Manager adresi geçerli bir IP adresi ya da ana makine adı değil"})
		return
	}
	if req.AdminUsername == "" {
		req.AdminUsername = "admin"
	}
	// The administrator user name and password are written to the CLI session in a single line as double-quoted grdapi parameters: a line break/control character would inject an extra command line,
	// and a double quote or backslash an extra parameter.
	for _, v := range []string{req.AdminUsername, req.AdminPassword} {
		if !guardiumCLIInputSafe(v) || strings.ContainsAny(v, "\"\\") {
			writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "Yönetici kullanıcı adı ve parolası satır sonu, denetim karakteri, çift tırnak ya da ters eğik çizgi içeremez"})
			return
		}
	}

	start := time.Now()
	clientID := "qubesight"

	// 1. Establish single SSH connection for the entire session
	s1Start := time.Now()
	writeStep(GuardiumBootstrapStep{
		Step:        "1. CLI SSH Bağlantısı (Port 22)",
		Status:      "running",
		Description: "Central Manager'a SSH bağlantısı deneniyor...",
		Command:     fmt.Sprintf("ssh %s@%s:22", req.CliUsername, req.CmIP),
	})

	client, err := gm.createSSHClient(r.Context(), req.CmIP, req.CliUsername, req.CliPassword, interactiveSSHTrust(r, sshPurposeCLI, req.HostKeyFingerprint))
	if hk, isHK := asSSHHostKeyError(err); isHK {
		// The password was not sent: if the administrator sees the fingerprint and approves, the request is repeated with host_key_fingerprint.
		writeStep(GuardiumBootstrapStep{
			Step:        "1. CLI SSH Bağlantısı (Port 22)",
			Status:      "error",
			Description: "Central Manager'ın SSH host anahtarı onay bekliyor.",
			Command:     fmt.Sprintf("ssh %s@%s:22", req.CliUsername, req.CmIP),
			Detail:      hk.Error(),
			DurationMs:  time.Since(s1Start).Milliseconds(),
		})
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: hk.Error(), HostKeyUnknown: hk.Expected == "",
			HostKeyChanged: hk.Expected != "", Fingerprint: hk.Fingerprint, KeyType: hk.KeyType})
		return
	}
	if err != nil {
		writeStep(GuardiumBootstrapStep{
			Step:        "1. CLI SSH Bağlantısı (Port 22)",
			Status:      "error",
			Description: "Central Manager CLI bağlantısı kurulamadı.",
			Command:     fmt.Sprintf("ssh %s@%s:22", req.CliUsername, req.CmIP),
			Output:      err.Error(),
			Detail:      err.Error(),
			DurationMs:  time.Since(s1Start).Milliseconds(),
		})
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "SSH Hatası"})
		return
	}
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "SSH Session Hatası"})
		return
	}
	defer session.Close()

	modes := ssh.TerminalModes{ssh.ECHO: 0, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400}
	if err := session.RequestPty("vt100", 160, 50, modes); err != nil {
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "PTY Hatası"})
		return
	}

	stdin, _ := session.StdinPipe()
	stdout, _ := session.StdoutPipe()
	if err := session.Shell(); err != nil {
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "Shell Hatası"})
		return
	}

	var outBuf bytes.Buffer
	var mu sync.Mutex
	done := make(chan struct{})

	go func() {
		defer close(done)
		buf := make([]byte, 2048)
		for {
			n, rErr := stdout.Read(buf)
			if n > 0 {
				mu.Lock()
				outBuf.Write(buf[:n])
				mu.Unlock()
			}
			if rErr != nil {
				break
			}
		}
	}()

	// Strictly wait for Guardium CLI prompt terminator '>'
	waitForPrompt := func(timeout time.Duration) (string, bool) {
		st := time.Now()
		lastProbe := time.Now()
		for time.Since(st) < timeout {
			mu.Lock()
			cur := outBuf.String()
			mu.Unlock()

			// Check if prompt '>' is present in the buffered stream
			if strings.Contains(cur, ">") {
				time.Sleep(300 * time.Millisecond) // short settle to capture any trailing prompt chars
				mu.Lock()
				res := outBuf.String()
				outBuf.Reset()
				mu.Unlock()
				return res, true
			}

			// If '>' has not arrived yet, send newline every 5 seconds to wake up prompt
			if time.Since(lastProbe) > 5*time.Second {
				fmt.Fprintf(stdin, "\n")
				lastProbe = time.Now()
			}
			time.Sleep(200 * time.Millisecond)
		}

		mu.Lock()
		res := outBuf.String()
		outBuf.Reset()
		mu.Unlock()
		return res, strings.Contains(res, ">")
	}

	runCmd := func(cmd string, timeout time.Duration) string {
		fmt.Fprintf(stdin, "%s\n", cmd)
		res, _ := waitForPrompt(timeout)
		return res
	}

	// Wait strictly for initial Guardium prompt '>' (up to 90s for background component checks)
	banner, hasPrompt := waitForPrompt(90 * time.Second)
	if !hasPrompt {
		writeStep(GuardiumBootstrapStep{
			Step:        "1. CLI SSH Bağlantısı (Port 22)",
			Status:      "error",
			Description: "Guardium CLI promptu ('>') belirlenen sürede alınamadı.",
			Output:      banner,
			DurationMs:  time.Since(s1Start).Milliseconds(),
		})
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "Prompt Hatası ('>' gelmedi)"})
		return
	}

	writeStep(GuardiumBootstrapStep{
		Step:        "1. CLI SSH Bağlantısı (Port 22)",
		Status:      "success",
		Description: "Guardium CLI oturumu başarıyla açıldı (Tek oturum kullanılacak).",
		Command:     fmt.Sprintf("ssh %s@%s:22", req.CliUsername, req.CmIP),
		Output:      banner,
		Detail:      "Bağlantı aktif",
		DurationMs:  time.Since(s1Start).Milliseconds(),
	})

	// 2. Register OAuth Client
	s2Start := time.Now()
	// The user/password parameters bind the client to the admin account: so
	// the token obtained can also make privileged REST calls such as create_user.
	registerCmd := fmt.Sprintf("grdapi register_oauth_client client_id=%s grant_types=\"password\" user=\"%s\" password=\"%s\" redirect_uris=\"https://someApp\" scope=\"read,write\"", clientID, req.AdminUsername, req.AdminPassword)

	writeStep(GuardiumBootstrapStep{
		Step:        "2. OAuth Client Kaydı (grdapi)",
		Status:      "running",
		Description: "Açık olan session üzerinde komut çalıştırılıyor...",
		Command:     registerCmd,
	})

	regOut := runCmd(registerCmd, 45*time.Second)

	var clientSecret string
	if !strings.Contains(regOut, "already exists") && !strings.Contains(regOut, "ERR=6210") {
		matches := uuidRegex.FindAllString(regOut, -1)
		if len(matches) > 0 {
			clientSecret = matches[len(matches)-1]
		}
	}

	if clientSecret == "" || strings.Contains(regOut, "already exists") || strings.Contains(regOut, "ERR=6210") {
		revokeCmd := fmt.Sprintf("grdapi revokeOAuthClient client_id=%s", clientID)
		revOut := runCmd(revokeCmd, 30*time.Second)
		regOut2 := runCmd(registerCmd, 45*time.Second)
		matches := uuidRegex.FindAllString(regOut2, -1)
		if len(matches) > 0 {
			clientSecret = matches[len(matches)-1]
			regOut = fmt.Sprintf("--- 1. Kayıt Denemesi ---\n%s\n--- 2. Revoke İşlemi (%s) ---\n%s\n--- 3. Yeniden Kayıt ---\n%s", regOut, revokeCmd, revOut, regOut2)
		}
	}

	if clientSecret == "" {
		writeStep(GuardiumBootstrapStep{
			Step:        "2. OAuth Client Kaydı (grdapi)",
			Status:      "error",
			Description: "OAuth Client Secret alınamadı.",
			Command:     registerCmd,
			Output:      regOut,
			DurationMs:  time.Since(s2Start).Milliseconds(),
		})
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "Secret alınamadı"})
		return
	}

	writeStep(GuardiumBootstrapStep{
		Step:        "2. OAuth Client Kaydı (grdapi)",
		Status:      "success",
		Description: "OAuth client oluşturuldu ve UUID elde edildi.",
		Command:     registerCmd,
		Output:      regOut,
		Detail:      "Secret: " + clientSecret,
		DurationMs:  time.Since(s2Start).Milliseconds(),
	})

	// 3. Token duration
	s3Start := time.Now()
	expCmd := "grdapi setOAuthTokenExpirationTime expirationTime=2056542708"
	writeStep(GuardiumBootstrapStep{
		Step:        "3. Token Süresi Yapılandırma",
		Status:      "running",
		Description: "Aynı session üzerinde token süresi güncelleniyor...",
		Command:     expCmd,
	})

	expOut := runCmd(expCmd, 30*time.Second)

	writeStep(GuardiumBootstrapStep{
		Step:        "3. Token Süresi Yapılandırma",
		Status:      "success",
		Description: "Token süresi kalıcı (2035) olarak ayarlandı.",
		Command:     expCmd,
		Output:      expOut,
		DurationMs:  time.Since(s3Start).Milliseconds(),
	})

	// CLI oturumunu kapat
	fmt.Fprintf(stdin, "exit\n")

	// 4. REST API Token Request
	s4Start := time.Now()
	cmd4 := fmt.Sprintf("POST https://%s:8443/oauth/token\nclient_id=%s&client_secret=%s...", req.CmIP, clientID, clientSecret[:8])
	writeStep(GuardiumBootstrapStep{
		Step:        "4. REST API Token Talebi",
		Status:      "running",
		Description: "Guardium Web sunucusuna HTTPS POST isteği gönderiliyor...",
		Command:     cmd4,
	})

	accToken, _, rawRes, err := RequestOAuthToken(req.CmIP, clientID, clientSecret, req.AdminUsername, req.AdminPassword)
	if err != nil {
		writeStep(GuardiumBootstrapStep{
			Step:        "4. REST API Token Talebi",
			Status:      "error",
			Description: tokenFailureHint(err),
			Command:     cmd4,
			Output:      rawRes,
			Detail:      err.Error(),
			DurationMs:  time.Since(s4Start).Milliseconds(),
		})
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "API Token alınamadı: " + err.Error()})
		return
	}
	writeStep(GuardiumBootstrapStep{
		Step:        "4. REST API Token Talebi",
		Status:      "success",
		Description: "Kalıcı Bearer Token başarıyla üretildi.",
		Command:     cmd4,
		Output:      rawRes,
		DurationMs:  time.Since(s4Start).Milliseconds(),
	})

	// 5. DB record
	s5Start := time.Now()
	writeStep(GuardiumBootstrapStep{
		Step:        "5. Kalıcı Yapılandırma",
		Status:      "running",
		Description: "Sertifikalar ve API bilgileri şifrelenerek kaydediliyor...",
	})

	cp, _ := encryptPassword(req.CliPassword)
	cs, _ := encryptPassword(clientSecret)
	at, _ := encryptPassword(accToken)

	st := GuardiumFullSettings{
		Name:            strings.TrimSpace(req.Name), // if empty saveFullSettings writes "CM-<ip>"
		CmIP:            req.CmIP,
		CliUsername:     req.CliUsername,
		CliPasswordEnc:  cp,
		Status:          GuardiumStatusConnected,
		StatusDetail:    "CLI ve REST API bağlandı",
		ClientID:        clientID,
		ClientSecretEnc: cs,
		APITokenEnc:     at,
		APITokenType:    "bearer",
		APIStatus:       GuardiumStatusConnected,
		APIStatusDetail: "Doğrulandı",
	}

	if err := gm.saveFullSettings(r.Context(), st); err != nil {
		writeStep(GuardiumBootstrapStep{
			Step:        "5. Kalıcı Yapılandırma",
			Status:      "error",
			Description: "Ayarlar veritabanına kaydedilemedi.",
			Detail:      err.Error(),
			DurationMs:  time.Since(s5Start).Milliseconds(),
		})
		writeFinal(GuardiumBootstrapResponse{Status: GuardiumStatusFailed, Detail: "DB kayıt hatası"})
		return
	}

	writeStep(GuardiumBootstrapStep{
		Step:        "5. Kalıcı Yapılandırma",
		Status:      "success",
		Description: "Bilgiler ClickHouse üzerine şifrelenerek (AES-256-GCM) kaydedildi.",
		DurationMs:  time.Since(s5Start).Milliseconds(),
	})

	// 6. Connect the Guardium alerter to the QubeSight SNMP receiver. The UI does not ask for an IP:
	// the receiver worker's IP is used; in NAT/Docker installs the operator
	// can specify an IP Guardium can reach with QUBESIGHT_PUBLIC_HOST.
	s6Start := time.Now()
	savedSNMP, _ := gm.getSMTPSettings(r.Context()) // if a receiver address was entered on the screen the wizard does not override it
	snmpHost, hostErr := chooseQubeSightSNMPHost(savedSNMP.PublicHost, req.CmIP)
	if hostErr != nil {
		writeStep(GuardiumBootstrapStep{
			Step:        "6. Guardium SNMP → Kafka Akışı",
			Status:      "error",
			Description: "Guardium bağlantısı kaydedildi, ancak SNMP alıcı IP'si belirlenemedi.",
			Detail:      hostErr.Error(),
			DurationMs:  time.Since(s6Start).Milliseconds(),
		})
	} else {
		snmpCfg, cfgErr := gm.getSMTPSettings(r.Context())
		if cfgErr == nil {
			snmpCfg.PublicHost = snmpHost
			// The integration wizard does not ask for an SNMP credential; it configures the Guardium alerter
			// and the QubeSight listener with a shared v2c community.
			snmpCfg.SnmpVersion = "v2c"
			if strings.TrimSpace(snmpCfg.SnmpCommunity) == "" {
				snmpCfg.SnmpCommunity = "qubesight"
			}
			cfgErr = gm.saveSMTPSettings(r.Context(), snmpCfg)
		}
		if cfgErr != nil {
			writeStep(GuardiumBootstrapStep{
				Step:        "6. Guardium SNMP → Kafka Akışı",
				Status:      "error",
				Description: "Guardium bağlantısı kaydedildi, ancak SNMP alıcı ayarı saklanamadı.",
				Detail:      cfgErr.Error(),
				DurationMs:  time.Since(s6Start).Milliseconds(),
			})
		} else {
			applyCtx, applyCancel := context.WithTimeout(r.Context(), 4*time.Minute)
			results, applyErr := gm.applySNMPToGuardium(applyCtx, req.CmIP, accToken, snmpCfg)
			applyCancel()
			for _, result := range results {
				writeStep(GuardiumBootstrapStep{
					Step:        "6. Guardium SNMP → Kafka Akışı",
					Status:      result.Status,
					Description: result.Step + ": " + result.Detail,
					DurationMs:  time.Since(s6Start).Milliseconds(),
				})
			}
			if applyErr != nil {
				writeStep(GuardiumBootstrapStep{
					Step:        "6. Guardium SNMP → Kafka Akışı",
					Status:      "error",
					Description: "Guardium bağlantısı kaydedildi, ancak SNMP akışı tamamlanamadı.",
					Detail:      applyErr.Error(),
					DurationMs:  time.Since(s6Start).Milliseconds(),
				})
			} else {
				writeStep(GuardiumBootstrapStep{
					Step:        "6. Guardium SNMP → Kafka Akışı",
					Status:      "success",
					Description: fmt.Sprintf("Guardium alerter %s:162 adresine yapılandırıldı; trap'ler Vector üzerinden Kafka akışına aktarılıyor.", snmpHost),
					DurationMs:  time.Since(s6Start).Milliseconds(),
				})
			}
		}
	}

	// The first integration data synchronisation (Reports, Policies) is transferred to ClickHouse.
	// Groups are NOT synchronised automatically: the install wizard asks the user,
	// and the flow that gets approval copies them exactly with POST /api/v1/guardium/groups/sync.
	go func() {
		bgCtx, bgCancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer bgCancel()
		log.Printf("[guardium-bootstrap] starting the first integration data sync...")
		_, _ = gm.syncReportsFromGuardium(bgCtx)
		_, _, _ = gm.syncPoliciesFromGuardium(bgCtx)
		log.Printf("[guardium-bootstrap] the first integration data sync finished.")
	}()
	// Start the initial two-month Buff Usage Monitor import after integration is
	// stored. A durable lease keeps this from overlapping the worker schedule.
	go func() {
		if gm.resetBufferImportForCM(req.CmIP) {
			gm.collectBufferUsageForce()
		}
	}()

	writeFinal(GuardiumBootstrapResponse{
		Status:     GuardiumStatusConnected,
		Detail:     "Bağlantı ve API Token oluşturma işlemi başarıyla tamamlandı.",
		DurationMs: time.Since(start).Milliseconds(),
	})
}

// DashboardData represents aggregated health data for the UI
type DashboardData struct {
	TotalCM      int                      `json:"total_cm"`
	TotalMU      int                      `json:"total_mu"`
	TotalSTAP    int                      `json:"total_stap"`
	ActiveSTAP   int                      `json:"active_stap"`
	InactiveSTAP int                      `json:"inactive_stap"`
	Integrations []GuardiumSettings       `json:"integrations"`
	Staps        []map[string]interface{} `json:"staps"`
	MUs          []map[string]interface{} `json:"mus"`
}

// guardiumDashboardQueries produces the MU and S-TAP health queries for the dashboard. Only the connected Central Managers (the list in PostgreSQL, cms) are read.
// The selected Central Manager address (cm_ip) and the list are not added to the query text; they are returned as a bound parameter ("?").
func guardiumDashboardQueries(targetCM string, cms []string) (muQuery, stapQuery string, args []interface{}) {
	muQuery = "SELECT cm_ip, mu_host, status, unit_type, version, timestamp FROM guardium_mu_health WHERE cm_ip IN (?) ORDER BY timestamp DESC LIMIT 100"
	stapQuery = "SELECT cm_ip, stap_host, collector_host, status, version, os_type, timestamp, raw_json FROM guardium_stap_health WHERE cm_ip IN (?) ORDER BY timestamp DESC LIMIT 200"
	args = []interface{}{cms}
	if targetCM != "" && targetCM != "all" {
		muQuery = "SELECT cm_ip, mu_host, status, unit_type, version, timestamp FROM guardium_mu_health WHERE cm_ip = ? AND cm_ip IN (?) ORDER BY timestamp DESC LIMIT 100"
		stapQuery = "SELECT cm_ip, stap_host, collector_host, status, version, os_type, timestamp, raw_json FROM guardium_stap_health WHERE cm_ip = ? AND cm_ip IN (?) ORDER BY timestamp DESC LIMIT 200"
		args = []interface{}{targetCM, cms}
	}
	return muQuery, stapQuery, args
}

func (gm *GuardiumManager) DashboardHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	targetCM := r.URL.Query().Get("cm_ip")
	var data DashboardData

	// 1. Get all integrations
	cmList, _ := gm.getAllSettingsRows(ctx)
	for _, s := range cmList {
		decryptedToken, _ := decryptPassword(s.APITokenEnc)
		hasToken := decryptedToken != ""
		item := GuardiumSettings{
			Name:            s.Name,
			CmIP:            s.CmIP,
			CliUsername:     s.CliUsername,
			Status:          s.Status,
			StatusDetail:    s.StatusDetail,
			ClientID:        s.ClientID,
			HasAPIToken:     hasToken,
			APITokenType:    s.APITokenType,
			APIStatus:       s.APIStatus,
			APIStatusDetail: s.APIStatusDetail,
		}
		if item.Name == "" {
			item.Name = "CM-" + s.CmIP
		}
		if hasToken {
			item.APITokenMasked = maskToken(decryptedToken)
		}
		if !s.LastCheckedAt.IsZero() {
			item.LastCheckedAt = s.LastCheckedAt.UTC().Format(time.RFC3339)
		}
		data.Integrations = append(data.Integrations, item)
	}
	data.TotalCM = len(data.Integrations)

	// 2. Get latest MU counts (only the Central Managers connected in PostgreSQL)
	// cm_ip is a request parameter: it is NEVER added to the SQL text, it goes as a bound parameter (guardiumDashboardQueries).
	cms := []string{""} // if there is no connected CM no row matches
	for _, s := range cmList {
		cms = append(cms, s.CmIP)
	}
	muQuery, stapQuery, queryArgs := guardiumDashboardQueries(targetCM, cms)
	muRows, err := gm.Repo.Conn.Query(ctx, muQuery, queryArgs...)
	if err == nil {
		for muRows.Next() {
			var cm, h, s, ut, v string
			var t time.Time
			muRows.Scan(&cm, &h, &s, &ut, &v, &t)
			found := false
			for _, m := range data.MUs {
				if m["host"] == h && m["cm_ip"] == cm {
					found = true
					break
				}
			}
			if !found {
				data.MUs = append(data.MUs, map[string]interface{}{"cm_ip": cm, "host": h, "status": s, "unit_type": ut, "version": v, "updated_at": t})
				data.TotalMU++
			}
		}
		muRows.Close()
	}

	// 3. Get latest STAP counts (only the connected Central Managers)
	stapRows, err := gm.Repo.Conn.Query(ctx, stapQuery, queryArgs...)
	if err == nil {
		for stapRows.Next() {
			var cm, h, col, s, v, os, raw string
			var t time.Time
			stapRows.Scan(&cm, &h, &col, &s, &v, &os, &t, &raw)

			found := false
			displayHost := h
			if h == "Parsed_From_Message" {
				displayHost = "Bilinmeyen (Ham JSON)"
			}

			for _, st := range data.Staps {
				if st["host"] == displayHost && st["cm_ip"] == cm {
					found = true
					break
				}
			}
			if !found {
				data.Staps = append(data.Staps, map[string]interface{}{"cm_ip": cm, "host": displayHost, "collector_host": col, "status": s, "version": v, "os": os, "updated_at": t, "raw": raw})
				data.TotalSTAP++
				if s == "Active" {
					data.ActiveSTAP++
				} else {
					data.InactiveSTAP++
				}
			}
		}
		stapRows.Close()
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

// SaveSettings persists Guardium configuration settings to the database via GuardiumManager's DB provider.
func (gm *GuardiumManager) SaveSettings(ctx context.Context, s GuardiumFullSettings) error {
	return gm.saveFullSettings(ctx, s)
}

// GetAllSettings queries Guardium configuration settings from the database via GuardiumManager's DB provider.
func (gm *GuardiumManager) GetAllSettings(ctx context.Context) ([]GuardiumFullSettings, error) {
	return gm.getAllSettingsRows(ctx)
}

// tokenFailureHint says the reason when the REST token step fails: on a certificate error it does not blame the password.
func tokenFailureHint(err error) string {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "x509") || strings.Contains(msg, "certificate") || strings.Contains(msg, "tls:") {
		return "Guardium'un HTTPS sertifikası kabul edilmedi (şifre değil): Akış Kaynakları → Guardium → Guardium sertifika doğrulaması."
	}
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "connection refused") || strings.Contains(msg, "no route") {
		return "Guardium Web sunucusuna (8443) ulaşılamadı: adresi ve ağ erişimini denetleyin."
	}
	return "REST API üzerinden token alınamadı: Web GUI admin kullanıcı adı ya da şifresi hatalı olabilir."
}
