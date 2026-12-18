// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/backupdest/sftptest"
	"github.com/qubesight/control-plane/internal/backupkey"
)

// Backup password + SFTP backup location: before a password is set the backup is taken with the default password (qubesight) and the panel shows this as a warning;
// when a password is set the backup is encrypted with the password's key, and the file and key definition (salt + server keys sealed with the password) are written to SFTP.
// With only the files on the target and the password (without the server) the backup is opened and the escrow gives the server keys. When the password changes the old backup is opened with the old
// password.
func TestBackupPassphraseAndSFTPDestination(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	srv := sftptest.Start(t, "yedekci", "sftp-parolasi")
	remote := filepath.Join(t.TempDir(), "qs-yedek")

	// No password: the backup is taken with the default password's key; the panel shows this as a warning.
	run, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err != nil || run.Detail["passphrase"] != true || run.Detail["default_passphrase"] != true {
		t.Fatalf("parolasız yedek varsayılan parolayla alınmalı: %+v %v", run.Detail, err)
	}
	defKey, _, ok, _ := e.s.writeKey(ctx)
	if !ok || backup.KeyID(defKey) != run.Detail["key_id"] {
		t.Fatalf("varsayılan anahtar etkin olmalı: %v %v", ok, run.Detail["key_id"])
	}
	o, _ := e.s.Overview(ctx)
	if c := findCheck(o.Checks, "encryption"); c == nil || c.Status != "warn" || !o.Passphrase.Default {
		t.Fatalf("varsayılan parola uyarı olmalı: %+v %+v", c, o.Passphrase)
	}
	if c := findCheck(o.Checks, "offsite"); c == nil || c.Status != "fail" {
		t.Fatalf("yedek yeri yokken kritik olmalı: %+v", c)
	}
	if err := e.s.ensureDefaultKey(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.s.KeyStatus(ctx); st.Retired != 0 {
		t.Fatalf("varsayılan anahtar ikinci kez üretilmemeli: %+v", st)
	}

	cfg := e.s.Config(ctx)
	cfg.Method = BackupMethodSFTP
	cfg.SFTP = SFTPTarget{Host: srv.Host, Port: srv.Port, User: srv.User, Password: srv.Password, Path: remote}
	// Password: rejected if short or if the repeat differs.
	if rec := backupAdminReq(e, http.MethodPut, "/api/v1/assurance/backup/key", map[string]string{"passphrase": "kisa", "confirm": "kisa"}, e.a.handleBackupKeyPut); rec.Code != http.StatusBadRequest {
		t.Fatalf("kısa parola: %d", rec.Code)
	}
	const pass1 = "ilk-yedek-parolasi-2026"
	if rec := backupAdminReq(e, http.MethodPut, "/api/v1/assurance/backup/key", map[string]string{"passphrase": pass1, "confirm": pass1 + "x"}, e.a.handleBackupKeyPut); rec.Code != http.StatusBadRequest {
		t.Fatalf("farklı tekrar: %d", rec.Code)
	}
	rec := backupAdminReq(e, http.MethodPut, "/api/v1/assurance/backup/key", map[string]string{"passphrase": pass1, "confirm": pass1, "hint": "kasa zarfı A"}, e.a.handleBackupKeyPut)
	var st BackupKeyStatus
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &st) != nil || !st.Set || st.Hint != "kasa zarfı A" || strings.Contains(rec.Body.String(), pass1) {
		t.Fatalf("parola kaydı: %d %s", rec.Code, rec.Body.String())
	}

	// SFTP: the save is rejected until the key is approved; the trial gives the fingerprint; saved once approved.
	if rec := backupAdminReq(e, http.MethodPut, "/api/v1/assurance/backup/config", cfg, e.a.handleBackupConfigPut); rec.Code != http.StatusBadRequest {
		t.Fatalf("onaysız sunucu anahtarı reddedilmeli: %d %s", rec.Code, rec.Body.String())
	}
	rec = backupAdminReq(e, http.MethodPost, "/api/v1/assurance/backup/sftp/test", cfg.SFTP, e.a.handleBackupSFTPTest)
	var tr map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &tr)
	if tr["ok"] != false || tr["fingerprint"] != srv.Fingerprint || tr["host_key_unknown"] != true {
		t.Fatalf("deneme parmak izini vermeli: %s", rec.Body.String())
	}
	cfg.SFTP.HostKey = srv.Fingerprint
	rec = backupAdminReq(e, http.MethodPost, "/api/v1/assurance/backup/sftp/test", cfg.SFTP, e.a.handleBackupSFTPTest)
	if _ = json.Unmarshal(rec.Body.Bytes(), &tr); tr["ok"] != true {
		t.Fatalf("onaylı anahtarla deneme başarılı olmalı: %s", rec.Body.String())
	}
	if rec := backupAdminReq(e, http.MethodPut, "/api/v1/assurance/backup/config", cfg, e.a.handleBackupConfigPut); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), srv.Password) {
		t.Fatalf("ayar kaydı: %d %s", rec.Code, rec.Body.String())
	}
	if saved := e.s.Config(ctx); saved.SFTP.PasswordEnc == "" || saved.SFTP.Password != "" {
		t.Fatalf("SFTP parolası şifreli saklanmalı: %+v", saved.SFTP)
	}

	// Backup with a password: the file and key definition on SFTP.
	e.advance(24 * 60 * 60 * 1e9)
	run, err = e.s.RunPostgres(ctx, "manual", "tester")
	if err != nil || run.Detail["passphrase"] != true || run.Detail["key_id"] != st.KeyID {
		t.Fatalf("parolalı yedek: %+v %v", run.Detail, err)
	}
	remoteFile := filepath.Join(remote, "postgres", run.FileName)
	descFile := filepath.Join(remote, "keys", st.KeyID+".json")
	if _, err := os.Stat(remoteFile); err != nil {
		t.Fatalf("SFTP'de yedek dosyası olmalı: %v", err)
	}
	raw, err := os.ReadFile(descFile)
	if err != nil {
		t.Fatalf("SFTP'de anahtar tanımı olmalı: %v", err)
	}
	if bytes.Contains(raw, []byte(pass1)) || bytes.Contains(raw, []byte("qubesight-dev-guardium-secret")) {
		t.Fatal("anahtar tanımı parolayı ya da sunucu anahtarını açık içermemeli")
	}

	// Disaster: no server. Only the files on the target + the password.
	openWith := func(pass string, file string) error {
		d, err := backupkey.Parse(raw)
		if err != nil {
			return err
		}
		key, err := backupkey.Unlock(d, pass)
		if err != nil {
			return err
		}
		var bundle struct {
			Env map[string]string `json:"env"`
		}
		if err := backupkey.Open(key, d.Escrow, &bundle); err != nil || bundle.Env["GUARDIUM_SECRET_KEY"] == "" {
			return errors.New("emanet sunucu anahtarı açılamadı")
		}
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		rep, err := backup.Verify(f, key, nil)
		if err != nil {
			return err
		}
		if !rep.OK() {
			return errors.New(strings.Join(rep.Problems, "; "))
		}
		return nil
	}
	if err := openWith(pass1, remoteFile); err != nil {
		t.Fatalf("yedek yalnız hedefteki dosyalar ve parolayla açılmalı: %v", err)
	}
	if err := openWith("baska-bir-parola-123", remoteFile); !errors.Is(err, backupkey.ErrWrongPassphrase) {
		t.Fatalf("yanlış parola açmamalı: %v", err)
	}

	// The password changes: the new backup uses the new key; the old backup can still be verified on this server and opened with the old password.
	const pass2 = "ikinci-yedek-parolasi-2026"
	if _, err := e.s.SetPassphrase(ctx, pass2, "", "tester"); err != nil {
		t.Fatal(err)
	}
	st2, _ := e.s.KeyStatus(ctx)
	if st2.KeyID == st.KeyID || st2.Retired != 2 { // default + first password
		t.Fatalf("yeni anahtar ve bir emekli anahtar olmalı: %+v", st2)
	}
	if vr, err := e.s.VerifyFile(ctx, filepath.Join(e.dir, run.FileName)); err != nil || !vr.OK {
		t.Fatalf("eski parolalı yedek sunucuda doğrulanmalı: %+v %v", vr.Problems, err)
	}
	e.advance(24 * 60 * 60 * 1e9)
	run2, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err != nil || run2.Detail["key_id"] != st2.KeyID {
		t.Fatalf("yeni yedek yeni anahtarla: %+v %v", run2.Detail, err)
	}
	if _, err := os.Stat(filepath.Join(remote, "keys", st2.KeyID+".json")); err != nil {
		t.Fatalf("yeni anahtar tanımı yazılmalı: %v", err)
	}
	if err := openWith(pass1, remoteFile); err != nil {
		t.Fatalf("eski yedek eski parolayla açılmaya devam etmeli: %v", err)
	}
	o, _ = e.s.Overview(ctx)
	if c := findCheck(o.Checks, "encryption"); c == nil || c.Status != "pass" {
		t.Fatalf("parolalı yedekten sonra şifreleme denetimi geçmeli: %+v", c)
	}
	if c := findCheck(o.Checks, "offsite"); c == nil || c.Status != "pass" {
		t.Fatalf("SFTP'ye yazılan yedek yedek yeri denetimini geçirmeli: %+v", c)
	}

	// If the server key changes (another server) the backup is not written.
	other := sftptest.Start(t, "yedekci", "sftp-parolasi")
	bad := e.s.Config(ctx)
	bad.SFTP.Port = other.Port
	if _, err := e.s.backupDestination(ctx, bad); !errors.As(err, new(*backupdest.HostKeyError)) {
		t.Fatalf("farklı sunucu anahtarı reddedilmeli: %v", err)
	}
}

func backupAdminReq(e *backupEnv, method, path string, body any, h http.HandlerFunc) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "admin", Role: auth.RoleAdmin}))
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func findCheck(cs []AssuranceCheck, key string) *AssuranceCheck {
	for i := range cs {
		if cs[i].Key == key {
			return &cs[i]
		}
	}
	return nil
}

// When there is no backup password the scheduled backup waits for defaultKeyGrace after startup (the installer gives the password last); it is taken when the time elapses or
// when a password is set.
func TestScheduledBackupWaitsForTheInstallPassphrase(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	e.s.startedAt = e.clock
	e.advance(3 * time.Minute)
	e.s.Tick(ctx)
	var n int
	_ = e.pg.QueryRow(`SELECT count(*) FROM backup_runs`).Scan(&n)
	if n != 0 {
		t.Fatalf("parola yokken ilk 10 dakikada zamanlanmış yedek alınmamalı: %d", n)
	}
	if st, _ := e.s.KeyStatus(ctx); st.Set {
		t.Fatal("varsayılan anahtar açılışta üretilmemeli")
	}
	if _, err := e.s.SetPassphrase(ctx, "kurulumun-parolasi-2026", "", "install"); err != nil {
		t.Fatal(err)
	}
	e.s.Tick(ctx)
	_ = e.pg.QueryRow(`SELECT count(*) FROM backup_runs WHERE kind = 'postgres'`).Scan(&n)
	var def int
	_ = e.pg.QueryRow(`SELECT count(*) FROM backup_keys WHERE descriptor->>'default' = 'true'`).Scan(&def)
	if n != 1 || def != 0 {
		t.Fatalf("parola gelince yedek kurulumun parolasıyla alınmalı (varsayılan anahtar hiç üretilmemeli): koşu %d, varsayılan %d", n, def)
	}
}
