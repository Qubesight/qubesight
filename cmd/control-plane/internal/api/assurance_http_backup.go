// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/secrets"
)

var backupReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAuditor}

func (a *Assurance) backupSvc(w http.ResponseWriter) *BackupService {
	if a.Backup == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("yedekleme servisi hazır değil", "the backup service is not ready"))
		return nil
	}
	return a.Backup
}

func (a *Assurance) handleBackupOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, backupReaderRoles...); !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	o, err := s.Overview(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (a *Assurance) handleBackupRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, backupReaderRoles...); !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	runs, err := s.Runs(r.Context(), r.URL.Query().Get("kind"), queryInt(r, "limit", 50))
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	markLocal(s.Config(r.Context()), runs)
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (a *Assurance) handleBackupConfigGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, backupReaderRoles...); !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	cfg := s.Config(r.Context())
	v := BackupConfigView{BackupConfig: cfg, SecretKeySet: cfg.S3.SecretKeyEnc != "", SFTPPasswordSet: cfg.SFTP.PasswordEnc != "", SFTPPrivateKeySet: cfg.SFTP.PrivateKeyEnc != ""}
	v.S3.SecretKey, v.S3.SecretKeyEnc = "", ""
	v.SFTP.Password, v.SFTP.PasswordEnc, v.SFTP.PrivateKey, v.SFTP.PrivateKeyEnc = "", "", "", ""
	// effective_timezone: the time zone the schedule uses (the server's if the setting is empty); the UI shows this in an empty field.
	writeJSON(w, http.StatusOK, map[string]any{"config": v, "configured": s.Configured(r.Context()), "defaults": DefaultBackupConfig(),
		"effective_timezone": cfg.effectiveTimezone(), "system_timezone": systemTimeZoneName()})
}

func (a *Assurance) handleBackupConfigPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	var in BackupConfig
	if !decodeJSON(w, r, &in) {
		return
	}
	// Encrypted secret fields are produced only on the server: the encrypted text the client sends is not saved as it is (if empty the saved value is kept).
	in.S3.SecretKeyEnc, in.SFTP.PasswordEnc, in.SFTP.PrivateKeyEnc = "", "", ""
	// Even if skipped at install the setting cannot be saved without a backup password (backups could not be opened if the server were lost).
	if in.Enabled {
		if st, err := s.KeyStatus(r.Context()); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		} else if !st.Set {
			writeJSONErrorFrom(w, http.StatusBadRequest, ErrNoBackupPassphrase)
			return
		}
	}
	before := s.Config(r.Context())
	pwChanged := in.S3.SecretKey != ""
	sftpSecretChanged := in.SFTP.Password != "" || in.SFTP.PrivateKey != ""
	err := s.SaveConfig(r.Context(), in)
	a.invalidateDR()
	if err != nil {
		a.auditReq(r, AuditCatBackup, "backup_config_change_failed", "failure", "backup_config", "", map[string]any{"error": err.Error()})
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	a.auditReq(r, AuditCatBackup, "backup_config_changed", "success", "backup_config", "", map[string]any{
		"enabled_before": before.Enabled, "enabled": in.Enabled, "schedule": in.ScheduleMode, "daily_at": in.DailyAt, "interval_hours": in.IntervalHours,
		"retention_count": in.RetentionCount, "retention_days": in.RetentionDays, "s3_enabled": in.S3.Enabled, "s3_endpoint": in.S3.Endpoint, "s3_bucket": in.S3.Bucket,
		"s3_secret_changed": pwChanged, "clickhouse_enabled": in.ClickHouse.Enabled, "clickhouse_scope": in.ClickHouse.Scope, "rpo_hours": in.RPOHours, "rto_minutes": in.RTOMinutes,
		"method": in.Method, "pg_lock_days": in.PGLockDays, "sftp_host": in.SFTP.Host, "sftp_user": in.SFTP.User, "sftp_path": in.SFTP.Path, "sftp_host_key": in.SFTP.HostKey,
		"sftp_secret_changed": sftpSecretChanged})
	a.handleBackupConfigGet(w, r)
}

func (a *Assurance) handleBackupRun(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	var body struct {
		Kind string `json:"kind"`
	}
	_ = decodeJSONOptional(r, &body)
	if a.refuseWhileBackupNow(w, r, s) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	var run BackupRun
	var err error
	switch body.Kind {
	case "", "postgres":
		run, err = s.RunPostgres(ctx, "manual", u.Username)
	case "clickhouse":
		run, err = s.RunClickHouse(ctx, "manual", u.Username)
	default:
		writeJSONErrorLoc(w, http.StatusBadRequest, L("kind postgres ya da clickhouse olmalı", "kind must be postgres or clickhouse"))
		return
	}
	a.invalidateDR()
	if err != nil && run.ID == 0 {
		writeJSONErrorFrom(w, http.StatusConflict, err)
		return
	}
	a.auditReq(r, AuditCatBackup, "backup_requested", map[bool]string{true: "success", false: "failure"}[err == nil], "backup", strconv.FormatInt(run.ID, 10), map[string]any{"kind": run.Kind, "status": run.Status})
	status := http.StatusOK
	if err != nil {
		status = http.StatusBadGateway // the run was recorded but failed
	}
	writeJSON(w, status, run)
}

func (a *Assurance) handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	run, err := s.GetRun(r.Context(), id)
	if err == nil && run.Kind == "clickhouse" {
		// Log data backup: the full restore verification in the background (can take minutes); the result is written to the run record and to the rehearsals.
		res, err := s.StartFullVerifyCH(r.Context(), id, u.Username)
		if err != nil {
			code := http.StatusConflict
			if errors.Is(err, ErrVerifyDisk) {
				code = http.StatusInsufficientStorage
			}
			a.auditReq(r, AuditCatBackup, "backup_verify_started", "failure", "backup", strconv.FormatInt(id, 10), map[string]any{"error": err.Error()})
			writeJSONErrorFrom(w, code, err)
			return
		}
		a.auditReq(r, AuditCatBackup, "backup_verify_started", "success", "backup", strconv.FormatInt(id, 10), res)
		writeJSON(w, http.StatusAccepted, res)
		return
	}
	if err != nil || run.Kind != "postgres" || run.FileName == "" {
		writeJSONErrorLoc(w, http.StatusNotFound, L("doğrulanabilir bir PostgreSQL yedeği bulunamadı", "no verifiable PostgreSQL backup found"))
		return
	}
	cfg := s.Config(r.Context())
	rep, verr := s.VerifyFile(r.Context(), joinPath(cfg.LocalDir, run.FileName))
	vok := verr == nil && rep.OK
	s.setVerification(r.Context(), id, vok, rep.Summary())
	a.invalidateDR()
	a.auditReq(r, AuditCatBackup, "backup_verified", map[bool]string{true: "success", false: "failure"}[vok], "backup", strconv.FormatInt(id, 10), map[string]any{"ok": vok, "problems": rep.Problems})
	writeJSON(w, http.StatusOK, map[string]any{"ok": vok, "report": rep.Summary(), "error": errString(verr)})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (a *Assurance) handleBackupDrill(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	var body struct {
		RunID int64 `json:"run_id"`
	}
	_ = decodeJSONOptional(r, &body)
	// the drill must not die with the browser tab: a closed page would cancel it and leave a failed drill in the audit trail
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Minute)
	defer cancel()
	res, err := s.RunRestoreDrill(ctx, body.RunID, u.Username)
	a.invalidateDR()
	if err != nil {
		writeJSONErrorFrom(w, http.StatusConflict, err)
		return
	}
	a.auditReq(r, AuditCatBackup, "restore_drill_requested", map[bool]string{true: "success", false: "failure"}[res.OK], "backup", strconv.FormatInt(res.BackupRunID, 10), map[string]any{"ok": res.OK, "drill_id": res.DrillID})
	writeJSON(w, http.StatusOK, res)
}

// ---- DR ----

// ---- Guardium-side evidence ----

func (a *Assurance) handleGuardiumBackup(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, backupReaderRoles...); !ok {
		return
	}
	ev, err := a.guardiumBackup(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, ev)
}

func (a *Assurance) handleGuardiumIdentity(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, identityReaderRoles...); !ok {
		return
	}
	ev, err := a.guardiumIdentity(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, ev)
}

func joinPath(dir, name string) string { return filepath.Join(dir, name) }

// ---- summary and evidence bundle ----

func (a *Assurance) handleOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	writeJSON(w, http.StatusOK, a.CachedScorecard(r.Context(), r.URL.Query().Get("refresh") == "1"))
}

func (a *Assurance) handleBackupKeyGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, backupReaderRoles...); !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	st, err := s.KeyStatus(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleBackupKeyPut sets or changes the backup password (administrator only). The password is never written to the log or the audit record in any form.
func (a *Assurance) handleBackupKeyPut(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	var in struct {
		Passphrase string `json:"passphrase"`
		Confirm    string `json:"confirm"`
		Hint       string `json:"hint"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Passphrase != in.Confirm {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("parolalar aynı değil", "the passwords do not match"))
		return
	}
	hint := strings.TrimSpace(in.Hint)
	if len([]rune(hint)) > 120 || (len([]rune(hint)) >= 4 && strings.Contains(strings.ToLower(in.Passphrase), strings.ToLower(hint))) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("hatırlatma notu en çok 120 karakter olmalı ve parolanın kendisini içermemeli", "the reminder note must be at most 120 characters and must not contain the password itself"))
		return
	}
	before, _ := s.KeyStatus(r.Context())
	d, err := s.SetPassphrase(r.Context(), in.Passphrase, in.Hint, u.Username)
	if err != nil {
		a.auditReq(r, AuditCatBackup, "backup_passphrase_change_failed", "failure", "backup_key", "", map[string]any{"error": err.Error()})
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	a.invalidateDR()
	a.auditReq(r, AuditCatBackup, "backup_passphrase_set", "success", "backup_key", d.KeyID, map[string]any{"key_id": d.KeyID, "replaced_key_id": before.KeyID, "hint_set": d.Hint != ""})
	a.handleBackupKeyGet(w, r)
}

// handleBackupSFTPTest connects to the SFTP target, writes a small test file and deletes it. If the server key is not approved (or has changed)
// it returns the fingerprint presented; when the administrator approves it is written to the setting as host_key.
func (a *Assurance) handleBackupSFTPTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	var in SFTPTarget
	if !decodeJSON(w, r, &in) {
		return
	}
	cur := s.Config(r.Context()).SFTP
	if in.Password == "" && in.PrivateKey == "" && in.Host == cur.Host && in.User == cur.User {
		in.PasswordEnc, in.PrivateKeyEnc = cur.PasswordEnc, cur.PrivateKeyEnc
	} else {
		in.PasswordEnc, in.PrivateKeyEnc = "", ""
		if in.Password != "" {
			in.PasswordEnc, _ = secrets.Encrypt(in.Password)
		}
		if in.PrivateKey != "" {
			in.PrivateKeyEnc, _ = secrets.Encrypt(in.PrivateKey)
		}
	}
	if in.Port == 0 {
		in.Port = 22
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.ProbeSFTP(ctx, in))
}

// ProbeSFTP connects to the SFTP target, writes a small test file and deletes it; saves nothing. If the server key is not approved (or
// has changed) it returns the fingerprint presented. Secrets are read from the encrypted fields (PasswordEnc, PrivateKeyEnc).
func (s *BackupService) ProbeSFTP(ctx context.Context, in SFTPTarget) map[string]any {
	out := map[string]any{"ok": false}
	dest, err := s.backupDestination(ctx, BackupConfig{Method: BackupMethodSFTP, SFTP: in})
	var hk *backupdest.HostKeyError
	switch {
	case errors.As(err, &hk):
		out["fingerprint"] = hk.Fingerprint
		out["host_key_unknown"] = hk.Expected == ""
		out["host_key_changed"] = hk.Expected != ""
		out["error"] = hk.Error()
	case err != nil:
		out["error"] = err.Error()
	default:
		defer dest.Close()
		probe := fmt.Sprintf("probe/qubesight-%d.txt", time.Now().UnixNano())
		body := "QubeSight yedek yeri denemesi\n"
		if err := dest.Put(ctx, probe, strings.NewReader(body), int64(len(body)), time.Time{}); err != nil {
			out["error"] = "yazma sınaması başarısız: " + err.Error()
		} else {
			_ = dest.Delete(ctx, probe)
			out["ok"], out["describe"] = true, dest.Describe()
		}
	}
	return out
}

// handleBackupOffsiteLogsRun: POST /api/v1/assurance/backup/offsite-logs/run. When the backup location is SFTP it writes the missing log copies at once (at most a
// five-minute round; the background continues the rest) and returns the state. Administrator only; written to the audit.
func (a *Assurance) handleBackupOffsiteLogsRun(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	if a.refuseWhileBackupNow(w, r, s) {
		return
	}
	// The UI's request times out at 120 s: the round is fitted into 100 s, the background continues the rest (pending).
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	st, err := s.OffsiteLogsTick(ctx, true)
	var skipped *ErrOffsiteSkipped
	if errors.As(err, &skipped) {
		writeJSONErrorFrom(w, http.StatusConflict, skipped)
		return
	}
	a.invalidateDR()
	a.auditReq(r, AuditCatBackup, "backup_offsite_logs_run", map[bool]string{true: "success", false: "failure"}[err == nil], "backup", "offsite_logs",
		map[string]any{"days": st.Days, "files": st.Files, "pending": st.Pending, "by": u.Username})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, st)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
