// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Guardium appliance certificate trust is a product setting (system_settings 'guardium_tls'), not an environment variable: a
// disaster restore brings back the Central Manager credentials from PostgreSQL, and the trust decision has to come back with them
// (lab, Oct 24: the old server's .env said "skip verification", the new one did not, every Guardium call failed with x509).
//
// Modes:
//   - verify: full verification against the system trust store (host name included).
//   - ca: the chain must lead to the administrator's CA (or self-signed appliance certificate); the name is not compared. Guardium
//     appliances present certificates without IP SANs and are addressed by IP, so this is the secure choice for them.
//   - insecure: the appliance's certificate is accepted without verification. This is the default when nothing is stored: Guardium
//     appliances ship self-signed certificates without IP SANs, and a new installation must reach them without an extra step
//     (user decision, Oct 26). An administrator can still choose "ca" (or "verify") in the Guardium settings.
//
// The value is cached for guardiumTLSTTL in every process (control plane and worker), so a change applies within that time.

const (
	settingGuardiumTLS  = "guardium_tls"
	guardiumTLSVerify   = "verify"
	guardiumTLSCA       = "ca"
	guardiumTLSInsecure = "insecure"
	guardiumTLSTTL      = 30 * time.Second
	// guardiumTLSLegacyEnv is read once, to carry an existing installation's choice into PostgreSQL; never after that.
	guardiumTLSLegacyEnv = "GUARDIUM_TLS_INSECURE_SKIP_VERIFY"
)

// GuardiumTLSSettings is the stored setting.
type GuardiumTLSSettings struct {
	Mode        string    `json:"mode"`
	CAPEM       string    `json:"ca_pem,omitempty"`
	FromInstall bool      `json:"from_install,omitempty"` // copied from the legacy environment variable
	UpdatedAt   time.Time `json:"updated_at"`
	UpdatedBy   string    `json:"updated_by,omitempty"`
}

func (s GuardiumTLSSettings) validate() (*x509.CertPool, error) {
	switch s.Mode {
	case guardiumTLSVerify, guardiumTLSInsecure:
		return nil, nil
	case guardiumTLSCA:
		pool, n := x509.NewCertPool(), 0
		rest := []byte(s.CAPEM)
		for {
			var b *pem.Block
			b, rest = pem.Decode(rest)
			if b == nil {
				break
			}
			if b.Type != "CERTIFICATE" {
				continue
			}
			c, err := x509.ParseCertificate(b.Bytes)
			if err != nil {
				return nil, fmt.Errorf("certificate %d cannot be read: %w", n+1, err)
			}
			pool.AddCert(c)
			n++
		}
		if n == 0 {
			return nil, errL("CA kipi için PEM sertifikası verilmedi", "no PEM certificate given for the CA mode")
		}
		return pool, nil
	}
	return nil, fmt.Errorf("unknown mode %q (verify, ca or insecure)", s.Mode)
}

var guardiumTLSState struct {
	mu   sync.Mutex
	src  func() *sql.DB
	at   time.Time
	s    GuardiumTLSSettings
	pool *x509.CertPool
}

// setGuardiumTLSSource tells this process where to read the setting from (the Guardium manager's PostgreSQL).
func setGuardiumTLSSource(src func() *sql.DB) {
	guardiumTLSState.mu.Lock()
	guardiumTLSState.src, guardiumTLSState.at = src, time.Time{}
	guardiumTLSState.mu.Unlock()
}

func invalidateGuardiumTLS() {
	guardiumTLSState.mu.Lock()
	guardiumTLSState.at = time.Time{}
	guardiumTLSState.mu.Unlock()
}

// legacyGuardiumTLS is the choice an installation made before this setting existed (only used to seed PostgreSQL once, or while
// PostgreSQL has never been readable in this process).
func legacyGuardiumTLS() GuardiumTLSSettings {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(guardiumTLSLegacyEnv)), "true") {
		return GuardiumTLSSettings{Mode: guardiumTLSInsecure, FromInstall: true}
	}
	return GuardiumTLSSettings{Mode: guardiumTLSDefault}
}

// guardiumTLSDefault: when no setting has been saved (new installation) Guardium device certificates are accepted (self-signed, without an IP).
const guardiumTLSDefault = guardiumTLSInsecure

// loadGuardiumTLS reads the stored setting; when there is none, the legacy choice is stored (once) and returned.
func loadGuardiumTLS(ctx context.Context, db *sql.DB) (GuardiumTLSSettings, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingGuardiumTLS).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		s := legacyGuardiumTLS()
		if strings.TrimSpace(os.Getenv(guardiumTLSLegacyEnv)) == "" {
			// Nothing to carry over (new installation, or a process without the legacy variable such as the worker): the default
			// applies and nothing is stored, so an installation that still has the variable can store its choice first.
			return s, nil
		}
		s.UpdatedAt, s.UpdatedBy = time.Now().UTC(), "install"
		b, _ := json.Marshal(s)
		if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO NOTHING`,
			settingGuardiumTLS, string(b)); err != nil {
			return s, err
		}
		// Another process may have stored it first: the stored row wins.
		if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingGuardiumTLS).Scan(&raw); err != nil {
			return s, err
		}
	} else if err != nil {
		return GuardiumTLSSettings{}, err
	}
	var s GuardiumTLSSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		return GuardiumTLSSettings{}, fmt.Errorf("guardium_tls setting is not valid JSON: %w", err)
	}
	if s.Mode == "" {
		s.Mode = guardiumTLSVerify
	}
	return s, nil
}

func saveGuardiumTLS(ctx context.Context, db *sql.DB, s GuardiumTLSSettings) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingGuardiumTLS, string(b))
	if err == nil {
		invalidateGuardiumTLS()
	}
	return err
}

// currentGuardiumTLS returns the cached setting, re-reading PostgreSQL after guardiumTLSTTL. When PostgreSQL cannot be read the
// last known value is kept (before the first read: the legacy choice).
func currentGuardiumTLS() (GuardiumTLSSettings, *x509.CertPool) {
	st := &guardiumTLSState
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.at.IsZero() && time.Since(st.at) < guardiumTLSTTL {
		return st.s, st.pool
	}
	if st.at.IsZero() && st.s.Mode == "" {
		st.s = legacyGuardiumTLS()
	}
	var db *sql.DB
	if st.src != nil {
		db = st.src()
	}
	st.at = time.Now()
	if db == nil {
		return st.s, st.pool
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, err := loadGuardiumTLS(ctx, db)
	if err != nil {
		log.Printf("[guardium-tls] setting not read, keeping %q: %v", st.s.Mode, err)
		return st.s, st.pool
	}
	pool, err := s.validate()
	if err != nil {
		// A stored CA that no longer parses must not silently fall back to "no verification": verify fully instead.
		log.Printf("[guardium-tls] stored setting invalid, verifying fully: %v", err)
		s, pool = GuardiumTLSSettings{Mode: guardiumTLSVerify}, nil
	}
	st.s, st.pool = s, pool
	return st.s, st.pool
}

// WarmGuardiumTLS reads the setting once at start-up (and stores a legacy installation's choice in PostgreSQL).
func WarmGuardiumTLS() {
	if s, _ := currentGuardiumTLS(); s.Mode == guardiumTLSInsecure {
		log.Printf("[guardium-tls] Guardium certificate verification is OFF (setting guardium_tls); trust the appliance CA instead in the Guardium settings")
	}
}

// guardiumTLSConfig is the TLS configuration of every Guardium REST client.
func guardiumTLSConfig() *tls.Config {
	s, pool := currentGuardiumTLS()
	return guardiumTLSConfigFor(s, pool)
}

func guardiumTLSConfigFor(s GuardiumTLSSettings, pool *x509.CertPool) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	switch s.Mode {
	case guardiumTLSInsecure:
		cfg.InsecureSkipVerify = true //nolint:gosec // explicit administrator choice, shown as critical in the UI
	case guardiumTLSCA:
		// The standard check compares the name; appliances are addressed by IP and their certificates carry no IP SAN. The chain is
		// verified here instead, against the administrator's CA only.
		cfg.InsecureSkipVerify = true //nolint:gosec // replaced by VerifyPeerCertificate below
		cfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			return verifyGuardiumChain(raw, pool)
		}
	}
	return cfg
}

func verifyGuardiumChain(raw [][]byte, roots *x509.CertPool) error {
	if len(raw) == 0 {
		return errors.New("guardium appliance presented no certificate")
	}
	if roots == nil {
		return errors.New("no trusted Guardium CA configured")
	}
	certs := make([]*x509.Certificate, 0, len(raw))
	for _, b := range raw {
		c, err := x509.ParseCertificate(b)
		if err != nil {
			return fmt.Errorf("guardium certificate cannot be read: %w", err)
		}
		certs = append(certs, c)
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	if _, err := certs[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return fmt.Errorf("guardium certificate is not signed by the trusted CA: %w", err)
	}
	return nil
}

// ---- HTTP ----

type guardiumTLSView struct {
	GuardiumTLSSettings
}

// GET/PUT /api/v1/guardium/tls
func (gm *GuardiumManager) GuardiumTLSHandler(w http.ResponseWriter, r *http.Request) {
	db := gm.getDB()
	if db == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("PostgreSQL kullanılamıyor", "PostgreSQL is not available"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		s, err := loadGuardiumTLS(r.Context(), db)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Guardium TLS ayarı okunamadı: ", "Guardium TLS setting cannot be read: ", err))
			return
		}
		writeJSON(w, http.StatusOK, guardiumTLSView{s})
	case http.MethodPut:
		var in struct {
			Mode  string `json:"mode"`
			CAPEM string `json:"ca_pem"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&in); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz JSON", "invalid JSON"))
			return
		}
		actor, _ := getActorAndRole(r)
		s := GuardiumTLSSettings{Mode: strings.TrimSpace(in.Mode), UpdatedAt: time.Now().UTC(), UpdatedBy: actor}
		if s.Mode == guardiumTLSCA {
			s.CAPEM = strings.TrimSpace(in.CAPEM)
		}
		if _, err := s.validate(); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		if err := saveGuardiumTLS(r.Context(), db, s); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Guardium TLS ayarı kaydedilemedi: ", "Guardium TLS setting cannot be saved: ", err))
			return
		}
		writeJSON(w, http.StatusOK, guardiumTLSView{s})
	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
	}
}

// GuardiumPeerCert describes one certificate an appliance presented.
type GuardiumPeerCert struct {
	Subject    string    `json:"subject"`
	Issuer     string    `json:"issuer"`
	NotAfter   time.Time `json:"not_after"`
	SHA256     string    `json:"sha256"`
	SelfSigned bool      `json:"self_signed"`
	IsCA       bool      `json:"is_ca"`
	PEM        string    `json:"pem"`
}

// GuardiumPeerResult is what one appliance presented.
type GuardiumPeerResult struct {
	Host         string             `json:"host"`
	Role         string             `json:"role"` // central_manager | managed_unit
	Certificates []GuardiumPeerCert `json:"certificates"`
	Accepted     bool               `json:"accepted"`
	Reason       string             `json:"reason,omitempty"`
	Error        string             `json:"error,omitempty"`
}

// guardiumPeerLimit caps how many appliances one request probes.
const guardiumPeerLimit = 32

// POST /api/v1/guardium/tls/peer {"cm_ip": "..."}: the certificate chains a configured Central Manager and its known managed units
// (collectors/aggregators the health rounds reach over REST) present, and whether the current setting accepts each. Only the
// configured Central Manager and the units recorded for it are probed (no arbitrary outbound connections).
func (gm *GuardiumManager) GuardiumTLSPeerHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	var in struct {
		CmIP string `json:"cm_ip"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil || strings.TrimSpace(in.CmIP) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("cm_ip zorunlu", "cm_ip is required"))
		return
	}
	cmIP := strings.TrimSpace(in.CmIP)
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if s, err := gm.getFullSettingsRowByIP(ctx, cmIP); err != nil || s == nil {
		writeJSONErrorLoc(w, http.StatusNotFound, L("yapılandırılmış bir Central Manager değil", "not a configured Central Manager"))
		return
	}
	targets := []GuardiumPeerResult{{Host: cmIP, Role: "central_manager"}}
	for _, h := range gm.knownManagedUnitHosts(ctx, cmIP) {
		if len(targets) >= guardiumPeerLimit {
			break
		}
		if h != cmIP {
			targets = append(targets, GuardiumPeerResult{Host: h, Role: "managed_unit"})
		}
	}
	for i := range targets {
		pctx, pcancel := context.WithTimeout(ctx, 8*time.Second)
		certs, accepted, reason, err := probeGuardiumPeer(pctx, net.JoinHostPort(targets[i].Host, "8443"))
		pcancel()
		if err != nil {
			targets[i].Error = err.Error()
			continue
		}
		targets[i].Certificates, targets[i].Accepted, targets[i].Reason = certs, accepted, reason
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": targets})
}

// knownManagedUnitHosts lists the addresses of the managed units last reported for a Central Manager (health rounds), as the REST
// calls address them: the unit IP, else its host name.
func (gm *GuardiumManager) knownManagedUnitHosts(ctx context.Context, cmIP string) []string {
	if gm.Repo == nil || gm.Repo.Conn == nil {
		return nil
	}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT DISTINCT if(ip != '', ip, host) AS h FROM (
		SELECT mu_host AS host, argMax(mu_ip, timestamp) AS ip FROM guardium_mu_health WHERE cm_ip = ? GROUP BY mu_host) WHERE h != '' ORDER BY h`, cmIP)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if rows.Scan(&h) == nil {
			out = append(out, strings.TrimSpace(h))
		}
	}
	return out
}

func probeGuardiumPeer(ctx context.Context, addr string) ([]GuardiumPeerCert, bool, string, error) {
	d := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}} //nolint:gosec // only reads the chain
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, false, "", err
	}
	defer conn.Close()
	state := conn.(*tls.Conn).ConnectionState()
	var out []GuardiumPeerCert
	var raw [][]byte
	for _, c := range state.PeerCertificates {
		sum := sha256.Sum256(c.Raw)
		out = append(out, GuardiumPeerCert{Subject: c.Subject.String(), Issuer: c.Issuer.String(), NotAfter: c.NotAfter.UTC(),
			SHA256: strings.ToUpper(hex.EncodeToString(sum[:])), SelfSigned: c.Subject.String() == c.Issuer.String(), IsCA: c.IsCA,
			PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))})
		raw = append(raw, c.Raw)
	}
	s, pool := currentGuardiumTLS()
	switch s.Mode {
	case guardiumTLSInsecure:
		return out, true, "verification is off", nil
	case guardiumTLSCA:
		if err := verifyGuardiumChain(raw, pool); err != nil {
			return out, false, err.Error(), nil
		}
		return out, true, "", nil
	}
	host, _, _ := net.SplitHostPort(addr)
	inter := x509.NewCertPool()
	for _, c := range state.PeerCertificates[1:] {
		inter.AddCert(c)
	}
	if len(state.PeerCertificates) == 0 {
		return out, false, "no certificate presented", nil
	}
	if _, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{DNSName: host, Intermediates: inter}); err != nil {
		return out, false, err.Error(), nil
	}
	return out, true, "", nil
}
