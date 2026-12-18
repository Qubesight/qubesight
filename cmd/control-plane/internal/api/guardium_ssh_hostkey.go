// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"golang.org/x/crypto/ssh"
)

// Guardium SSH host key pinning (SEC-02 #8).
//
// SSH connections to the Guardium CLI (Central Manager and collectors) and to the archive server of the restore environments are opened
// with a password. If the host key is not verified, an attacker on the network path (ARP/DNS/router) can put their own SSH server in between and
// obtain the password. Therefore the key fingerprint of every endpoint (purpose + host:port) is pinned in PostgreSQL (guardium_ssh_host_keys) and the password
// is sent only to a server that presents the pinned key (the host key check happens before authentication).
//
// When there is no record:
//   - Operations where the administrator is on screen (archive connection test and directory discovery, CM integration setup, applying the SNMP setting
//     to the device) do not connect; they return the presented fingerprint (host_key_unknown). When the administrator confirms, the request is repeated with the fingerprint and the
//     key is pinned (pin_source=confirmed, written to the audit). It is the same flow as the SFTP backup location.
//   - Background jobs (scheduled restore, scan, health CLI commands) pin the first key they see (pin_source=first_use) and
//     write this to the audit. Environments and CMs configured before the upgrade thus keep working without interruption; the attacker would have had to
//     intervene only on this first connection, and afterwards, if the key changes, no connection is made.
//
// If the key has changed (host_key_changed), no path connects and a warning is written to the audit; if the key was changed deliberately (device
// reinstalled), the administrator accepts the new fingerprint through the same confirmation flow.

const (
	sshPurposeCLI     = "guardium_cli"     // the CLI of a Guardium device (CM, collector), port 22
	sshPurposeArchive = "guardium_archive" // the archive server of the restore environment (ssh/sftp)

	sshPinConfirmed = "confirmed" // the administrator confirmed the fingerprint
	sshPinFirstUse  = "first_use" // the background job's first connection when there is no record
)

// guardiumHostKeyAlgorithms: the host key type is selected in the same order on every connection (so the pinned fingerprint always belongs to the same
// key). ssh-rsa (SHA-1 signature) stays last for old archive servers; the fingerprint is independent of the signature algorithm.
var guardiumHostKeyAlgorithms = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}

// sshTrust determines the host key decision of a connection.
type sshTrust struct {
	Purpose string
	// Interactive: the administrator is on screen; an unrecorded key is not pinned without confirmation.
	Interactive bool
	// Confirmed: the fingerprint the administrator saw and confirmed ("SHA256:..."); valid only if it is the same as the key the server presents.
	Confirmed string
	// Actor: the person in the audit record ("system" if empty); RequestID: the request ID (for a request that arrives at the worker via the proxy, the person
	// is in the control-plane's request record with the same ID).
	Actor     string
	RequestID string
}

// sshHostKeyError: the server's key is not confirmed (Expected empty) or differs from the pinned key. No password has been sent.
type sshHostKeyError struct {
	Purpose     string
	Address     string
	Fingerprint string // what the server presented
	KeyType     string
	Expected    string // the pinned one ("" = none yet)
}

func (e *sshHostKeyError) Error() string {
	hint := "arşiv ortamının bağlantı sınamasını yeniden çalıştırıp"
	if e.Purpose == sshPurposeCLI {
		hint = "Central Manager için entegrasyon kurulumunu, kolektör için SNMP ayarını cihaza uygulamayı yeniden çalıştırıp"
	}
	if e.Expected == "" {
		return fmt.Sprintf("%s SSH host anahtarı henüz onaylanmadı (sunulan parmak izi %s); parola gönderilmedi. Parmak izini cihazdakiyle karşılaştırıp onaylayın", e.Address, e.Fingerprint)
	}
	return fmt.Sprintf("%s SSH host anahtarı onaylanan anahtardan farklı (beklenen %s, gelen %s); bağlantı kesildi, parola gönderilmedi. Araya giren bir sunucu olabilir. Cihaz bilerek yeniden kurulduysa %s yeni parmak izini onaylayın",
		e.Address, e.Expected, e.Fingerprint, hint)
}

// asSSHHostKeyError looks for a host key error in the error chain (ssh.Dial and upper layers wrap with %w).
func asSSHHostKeyError(err error) (*sshHostKeyError, bool) {
	var hk *sshHostKeyError
	if errors.As(err, &hk) {
		return hk, true
	}
	return nil, false
}

// sshHostKeyFields are the fields the confirmation screen reads (same names as the SFTP backup location flow).
func (e *sshHostKeyError) fields() map[string]any {
	return map[string]any{
		"error":            e.Error(),
		"fingerprint":      e.Fingerprint,
		"key_type":         e.KeyType,
		"host_key_address": e.Address,
		"host_key_unknown": e.Expected == "",
		"host_key_changed": e.Expected != "",
	}
}

// writeSSHHostKeyConflict: 409 and the confirmation fields. Returns false if the error is not about the host key (the caller writes its own response).
func writeSSHHostKeyConflict(w http.ResponseWriter, err error) bool {
	hk, ok := asSSHHostKeyError(err)
	if !ok {
		return false
	}
	writeJSON(w, http.StatusConflict, hk.fields())
	return true
}

// sshPinAddress is the pinning key: lower-case host and port (default 22).
func sshPinAddress(host string, port int) string {
	if port <= 0 {
		port = 22
	}
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	return net.JoinHostPort(h, strconv.Itoa(port))
}

func sameFingerprint(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// sshHostKeyPin is a pinning record.
type sshHostKeyPin struct {
	Purpose     string
	Address     string
	Fingerprint string
	KeyType     string
	Source      string
	PinnedBy    string
}

// sshHostKeyStore is the store of the pinned keys (PostgreSQL in production).
type sshHostKeyStore interface {
	// lookup returns the pinned fingerprint ("" = no record).
	lookup(ctx context.Context, purpose, address string) (string, error)
	// pin writes the record. With replace=false it does not touch an existing record. After writing it returns the valid fingerprint and whether the record was
	// written by this call (with two concurrent first connections, the stored one wins).
	pin(ctx context.Context, p sshHostKeyPin, replace bool) (stored string, written bool, err error)
}

type pgSSHHostKeyStore struct{ db func() *sql.DB }

func (s pgSSHHostKeyStore) conn() (*sql.DB, error) {
	if s.db == nil {
		return nil, errNoConfigDB
	}
	db := s.db()
	if db == nil {
		return nil, errNoConfigDB
	}
	return db, nil
}

func (s pgSSHHostKeyStore) lookup(ctx context.Context, purpose, address string) (string, error) {
	db, err := s.conn()
	if err != nil {
		return "", err
	}
	var fp string
	err = db.QueryRowContext(ctx, `SELECT fingerprint FROM guardium_ssh_host_keys WHERE purpose = $1 AND address = $2`, purpose, address).Scan(&fp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return fp, err
}

func (s pgSSHHostKeyStore) pin(ctx context.Context, p sshHostKeyPin, replace bool) (string, bool, error) {
	db, err := s.conn()
	if err != nil {
		return "", false, err
	}
	q := `INSERT INTO guardium_ssh_host_keys (purpose, address, fingerprint, key_type, pin_source, pinned_by, pinned_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW()) ON CONFLICT (purpose, address) DO NOTHING`
	if replace {
		q = `INSERT INTO guardium_ssh_host_keys (purpose, address, fingerprint, key_type, pin_source, pinned_by, pinned_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW()) ON CONFLICT (purpose, address) DO UPDATE SET fingerprint = EXCLUDED.fingerprint,
		key_type = EXCLUDED.key_type, pin_source = EXCLUDED.pin_source, pinned_by = EXCLUDED.pinned_by, pinned_at = NOW()`
	}
	res, err := db.ExecContext(ctx, q, p.Purpose, p.Address, p.Fingerprint, p.KeyType, p.Source, trunc(p.PinnedBy, 200))
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	stored, err := s.lookup(ctx, p.Purpose, p.Address)
	return stored, n > 0, err
}

func (gm *GuardiumManager) sshHostKeyStore() sshHostKeyStore {
	if gm.sshPins != nil {
		return gm.sshPins
	}
	return pgSSHHostKeyStore{db: gm.getDB}
}

// SetAuditSink binds the place where Guardium operations send their self-audit events (the control-plane and the worker each provide their own service).
func (gm *GuardiumManager) SetAuditSink(sink func(AuditEvent)) {
	gm.auditMu.Lock()
	gm.auditSink = sink
	gm.auditMu.Unlock()
}

func (gm *GuardiumManager) audit(ev AuditEvent) {
	gm.auditMu.RLock()
	sink := gm.auditSink
	gm.auditMu.RUnlock()
	if sink != nil {
		sink(ev)
	}
}

func (gm *GuardiumManager) auditSSHHostKey(tr sshTrust, action, outcome, address string, details map[string]any) {
	actor, role, method := tr.Actor, "admin", "session"
	if actor == "" {
		actor, role, method = "system", "system", "system"
	}
	sev := "info"
	if outcome != "success" {
		sev = "warning"
	}
	details["purpose"] = tr.Purpose
	if tr.RequestID != "" {
		details["request_id"] = tr.RequestID
	}
	gm.audit(AuditEvent{Category: AuditCatConfig, Action: action, Outcome: outcome, Severity: sev, Actor: actor, ActorRole: role, AuthMethod: method,
		TargetType: "guardium_ssh_host_key", TargetID: tr.Purpose + "/" + address, RequestID: tr.RequestID, Details: details})
}

// sshHostKeyCallback enforces the pinned key (rules above). The key check runs before authentication: no password is sent to a
// rejected server. If the store cannot be read, no connection is made.
func (gm *GuardiumManager) sshHostKeyCallback(ctx context.Context, tr sshTrust, address string) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if ctx == nil {
			ctx = context.Background()
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		fp, keyType := ssh.FingerprintSHA256(key), key.Type()
		store := gm.sshHostKeyStore()
		want, err := store.lookup(cctx, tr.Purpose, address)
		if err != nil {
			return fmt.Errorf("%s SSH host anahtarı kaydı okunamadı, bağlanılmadı: %w", address, err)
		}
		if want != "" && sameFingerprint(want, fp) {
			return nil
		}
		hkErr := &sshHostKeyError{Purpose: tr.Purpose, Address: address, Fingerprint: fp, KeyType: keyType, Expected: want}
		switch {
		case sameFingerprint(tr.Confirmed, fp):
			// The administrator saw and confirmed this fingerprint (a new or deliberately changed key).
			if _, _, err := store.pin(cctx, sshHostKeyPin{Purpose: tr.Purpose, Address: address, Fingerprint: fp, KeyType: keyType,
				Source: sshPinConfirmed, PinnedBy: tr.Actor}, true); err != nil {
				return fmt.Errorf("%s SSH host anahtarı kaydedilemedi, bağlanılmadı: %w", address, err)
			}
			action := "guardium_ssh_host_key_pinned"
			if want != "" {
				action = "guardium_ssh_host_key_replaced"
			}
			gm.auditSSHHostKey(tr, action, "success", address, map[string]any{"fingerprint": fp, "key_type": keyType, "previous": want, "source": sshPinConfirmed})
			return nil
		case want == "" && !tr.Interactive:
			stored, written, err := store.pin(cctx, sshHostKeyPin{Purpose: tr.Purpose, Address: address, Fingerprint: fp, KeyType: keyType,
				Source: sshPinFirstUse, PinnedBy: "system"}, false)
			if err != nil {
				return fmt.Errorf("%s SSH host anahtarı kaydedilemedi, bağlanılmadı: %w", address, err)
			}
			if !sameFingerprint(stored, fp) {
				// A concurrent connection pinned a different key first.
				hkErr.Expected = stored
				break
			}
			if written {
				log.Printf("[guardium-ssh] the host key of %s (%s) was pinned at the first connection: %s", address, tr.Purpose, fp)
				gm.auditSSHHostKey(tr, "guardium_ssh_host_key_pinned", "success", address, map[string]any{"fingerprint": fp, "key_type": keyType, "source": sshPinFirstUse})
			}
			return nil
		}
		if hkErr.Expected != "" {
			log.Printf("[guardium-ssh] the host key of %s (%s) does not match: expected %s, got %s; not connected", address, tr.Purpose, hkErr.Expected, fp)
			gm.auditSSHHostKey(tr, "guardium_ssh_host_key_mismatch", "failure", address, map[string]any{"expected": hkErr.Expected, "fingerprint": fp, "key_type": keyType})
		}
		return hkErr
	}
}

// looksLikePasswordPrompt: in keyboard-interactive authentication only a password question is answered. No password is written to anything else the server asks
// (OTP, confirmation, free text): an intervening or malicious server can choose the question text as it likes.
func looksLikePasswordPrompt(q string) bool {
	q = strings.ToLower(q)
	for _, w := range []string{"password", "parola", "şifre", "sifre"} {
		if strings.Contains(q, w) {
			return true
		}
	}
	return false
}

// passwordKeyboardInteractive answers only echo-less password questions with the password; if any other question arrives it abandons the method.
func passwordKeyboardInteractive(password string) ssh.KeyboardInteractiveChallenge {
	return func(_, _ string, questions []string, echos []bool) ([]string, error) {
		answers := make([]string, len(questions))
		for i, q := range questions {
			echo := i < len(echos) && echos[i]
			if echo || !looksLikePasswordPrompt(q) {
				return nil, fmt.Errorf("SSH sunucusu parola dışında bir soru sordu (%q); yanıtlanmadı", trunc(q, 80))
			}
			answers[i] = password
		}
		return answers, nil
	}
}

// dialGuardiumSSH is the common path of Guardium SSH connections: password (and the keyboard-interactive method that answers only the password question)
// with the pinned host key. If the key is rejected, *sshHostKeyError is returned (the confirmation screen reads the fingerprint from it).
func (gm *GuardiumManager) dialGuardiumSSH(ctx context.Context, tr sshTrust, host string, port int, user, password string) (*ssh.Client, error) {
	if port <= 0 {
		port = 22
	}
	check := gm.sshHostKeyCallback(ctx, tr, sshPinAddress(host, port))
	var hkErr *sshHostKeyError
	cfg := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{ssh.Password(password), ssh.KeyboardInteractive(passwordKeyboardInteractive(password))},
		HostKeyCallback: func(h string, a net.Addr, k ssh.PublicKey) error {
			err := check(h, a, k)
			if e, ok := asSSHHostKeyError(err); ok {
				hkErr = e
			}
			return err
		},
		HostKeyAlgorithms: guardiumHostKeyAlgorithms,
		Timeout:           15 * time.Second,
	}
	client, err := ssh.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)), cfg)
	if err != nil && hkErr != nil {
		return nil, hkErr
	}
	return client, err
}

// interactiveSSHTrust is the trust decision for the administrator's on-screen request: the confirmed fingerprint comes from the request. The session user
// is not known at the worker (the request arrives from the control-plane as a proxy); then "arayüz" is written as the person and the request ID provides the matching.
func interactiveSSHTrust(r *http.Request, purpose, confirmed string) sshTrust {
	actor := "arayüz"
	if u, ok := auth.UserFromContext(r.Context()); ok && u != nil && u.Username != "" {
		actor = u.Username
	}
	return sshTrust{Purpose: purpose, Interactive: true, Confirmed: strings.TrimSpace(confirmed), Actor: actor, RequestID: r.Header.Get("X-Request-ID")}
}

// backgroundSSHTrust is for background jobs: if there is no record the first key is pinned (written to the audit).
func backgroundSSHTrust(purpose string) sshTrust { return sshTrust{Purpose: purpose} }
