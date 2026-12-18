// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/backupkey"
	"github.com/qubesight/control-plane/internal/recovery"
)

// Testing the backup password: the same thing that will be done in a disaster, without deleting servers. The key definition is read with the key id in the header of the LATEST settings
// backup in the backup location and opened with the given password; the server keys in the escrow are compared with this server's (if the same,
// the encrypted values restored - integration passwords, MFA secrets, the GUI certificate key - can also be opened on the new installation). The password
// is not stored, it does not appear in the response or in the audit record.

// PassphraseCheck is the result of the test.
type PassphraseCheck struct {
	OK            bool      `json:"ok"`
	Reason        string    `json:"reason,omitempty"` // wrong_passphrase | no_destination | no_backup | unreadable | default_key_backup
	Detail        string    `json:"detail,omitempty"`
	Backup        string    `json:"backup,omitempty"`
	KeyID         string    `json:"key_id,omitempty"`
	SourceHost    string    `json:"source_host,omitempty"`
	SourceVersion string    `json:"source_version,omitempty"`
	EscrowAt      time.Time `json:"escrow_created_at,omitempty"`
	// EscrowMatches: the server keys in the escrow are the same as this server's active keys.
	EscrowMatches bool `json:"escrow_matches_server"`
}

// VerifyPassphrase verifies that the password opens the latest backup in the backup location.
func (s *BackupService) VerifyPassphrase(ctx context.Context, pass string) (PassphraseCheck, error) {
	var out PassphraseCheck
	cfg := s.Config(ctx)
	dest, err := s.backupDestination(ctx, cfg)
	if err != nil {
		out.Reason, out.Detail = "no_destination", err.Error()
		return out, nil
	}
	if dest == nil {
		out.Reason = "no_destination"
		return out, nil
	}
	defer dest.Close()
	name, err := recovery.LatestBackup(ctx, dest, "")
	if err != nil {
		out.Reason, out.Detail = "no_backup", err.Error()
		return out, nil
	}
	out.Backup = name
	rc, err := dest.Get(ctx, name)
	if err != nil {
		out.Reason, out.Detail = "unreadable", err.Error()
		return out, nil
	}
	keyID, err := recovery.ArchiveKeyID(bufio.NewReaderSize(rc, 1<<12))
	rc.Close()
	if err != nil {
		out.Reason, out.Detail = "unreadable", err.Error()
		return out, nil
	}
	out.KeyID = keyID
	// If the latest backup was taken with the default password (the password was just set) the entered password does not open it: saying "wrong password" would be misleading.
	if keys, err := s.loadBackupKeys(ctx); err == nil {
		for _, k := range keys {
			if k.desc.KeyID == keyID && k.desc.Default && pass != "" && pass != backupkey.DefaultPassphrase {
				out.Reason = "default_key_backup"
				return out, nil
			}
		}
	}
	_, b, err := recovery.UnlockBackup(ctx, dest, keyID, pass)
	switch {
	case errors.Is(err, backupkey.ErrWrongPassphrase):
		out.Reason = "wrong_passphrase"
		return out, nil
	case err != nil:
		out.Reason, out.Detail = "unreadable", err.Error()
		return out, nil
	}
	out.OK, out.SourceHost, out.SourceVersion, out.EscrowAt = true, b.SourceHost, b.SourceVersion, b.CreatedAt
	cur := recovery.Current(BuildVersion)
	out.EscrowMatches = true
	for _, k := range recovery.AllowedEnv {
		if cur.Env[k] != b.Env[k] {
			out.EscrowMatches = false
		}
	}
	return out, nil
}

// handleBackupKeyVerify: POST /api/v1/assurance/backup/key/verify {"passphrase": "..."}. Administrator only; every attempt is written to the audit.
func (a *Assurance) handleBackupKeyVerify(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	var in struct {
		Passphrase string `json:"passphrase"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Passphrase) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("parola gerekli", "password required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	res, err := s.VerifyPassphrase(ctx, in.Passphrase)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	outcome := "success"
	if !res.OK {
		outcome = "failure"
	}
	a.auditReq(r, AuditCatBackup, "backup_passphrase_verify", outcome, "backup_key", res.KeyID,
		map[string]any{"backup": res.Backup, "reason": res.Reason, "escrow_matches_server": res.EscrowMatches})
	writeJSON(w, http.StatusOK, res)
}
