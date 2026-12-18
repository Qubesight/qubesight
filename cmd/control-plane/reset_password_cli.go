// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/metadata"
)

// Password recovery from the server console (2.0.141): for a forgotten LOCAL account password (accessmgr / admin) on an installation nobody can sign in to.
//
//	docker compose exec -T control-plane ./control-plane -reset-password --user accessmgr [--reset-mfa]
//	./install.sh --reset-password accessmgr            (does the same by finding the container)
//
// Only someone with root access to the server can run it (running a command in the container or reaching PostgreSQL is root authority anyway); the web UI,
// an API token or the control-plane's HTTP API are not needed, only PostgreSQL must be reachable. The reset is done with the SAME store code as the UI
// (auth.SessionStore.ResetPassword): generated temporary password, mandatory change at first sign-in, closing of all sessions, revoking of API keys,
// unlocking. In addition a signed record that stands out as "from the server console" is written to the self-audit chain.
//
// The password is NOT taken on the command line (it would leak into the process list); it is only generated and written ONCE to standard OUTPUT, not to the log.
// Status messages go to standard error. Exit codes:
//
//	0 ok               1 error (no PostgreSQL, audit cannot be written, ...; nothing changed)    2 usage
//	3 no such account  5 account is not local (LDAP/SSO)                                         6 account is disabled
//	4 password RESET but the audit record could not be written (the password was printed anyway; review the record by hand)
//	7 password RESET but --reset-mfa failed (the password was printed anyway)
const (
	resetExitOK         = 0
	resetExitFailed     = 1
	resetExitUsage      = 2
	resetExitNotFound   = 3
	resetExitAuditLost  = 4
	resetExitNotLocal   = 5
	resetExitDisabled   = 6
	resetExitMFAFailed  = 7
	resetOperatorEnvVar = "QS_RECOVERY_OPERATOR" // install.sh --reset-password: the host user running the command (NO authentication; written as "reported" in the audit record)
)

// resetBackend is the command's outside world (PostgreSQL + audit chain); a fake is used in tests.
type resetBackend interface {
	Target(username string) (*auth.RecoveryTarget, error)
	AuditReady(ctx context.Context) error
	Reset(userID string, resetMFA bool) (*auth.RecoveryResult, error)
	Audit(ctx context.Context, ev api.AuditEvent) error
}

type resetHost struct {
	hostname string
	osUser   string
	operator string
}

func currentResetHost() resetHost {
	h := resetHost{operator: strings.TrimSpace(os.Getenv(resetOperatorEnvVar))}
	h.hostname, _ = os.Hostname()
	if u, err := user.Current(); err == nil {
		h.osUser = u.Username
	}
	return h
}

func runResetPassword(args []string) int {
	log.SetOutput(os.Stderr)
	return resetPasswordFlow(args, os.Stdout, os.Stderr, openRecoveryBackend, currentResetHost())
}

func resetPasswordFlow(args []string, stdout, stderr io.Writer, open func(ctx context.Context) (resetBackend, func(), error), host resetHost) int {
	say := func(tr, en string) { fmt.Fprintf(stderr, "%s / %s\n", tr, en) }
	for _, a := range args {
		// There is no password flag at all: this is said explicitly so that a password typed by mistake does not end up in the process list and the shell history.
		if l := strings.ToLower(a); strings.HasPrefix(l, "--password") || strings.HasPrefix(l, "-password") || strings.HasPrefix(l, "--pass") {
			say("parola komut satırından verilmez; geçici parola üretilir ve bir kez yazdırılır", "a password is never accepted on the command line; a temporary password is generated and printed once")
			return resetExitUsage
		}
	}
	fs := flag.NewFlagSet("reset-password", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	username := fs.String("user", "", "yerel hesabın kullanıcı adı")
	resetMFA := fs.Bool("reset-mfa", false, "iki adımlı doğrulamayı da sıfırla (cihaz/kurtarma kodları kayıp)")
	usage := func() int {
		say("kullanım: control-plane -reset-password --user KULLANICI [--reset-mfa]", "usage: control-plane -reset-password --user USERNAME [--reset-mfa]")
		return resetExitUsage
	}
	if err := fs.Parse(args); err != nil {
		return usage()
	}
	name := strings.TrimSpace(*username)
	if fs.NArg() != 0 || name == "" || len(name) > 128 || strings.ContainsAny(name, " \t\r\n\x00") {
		return usage()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	be, closeFn, err := open(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "PostgreSQL'e bağlanılamadı; hiçbir şey değişmedi / Cannot reach PostgreSQL; nothing was changed: %v\n", err)
		say("PostgreSQL konteynerinin (metadata-db; kümede Patroni) çalıştığını denetleyin: docker compose ps", "check that the PostgreSQL container (metadata-db; Patroni in a cluster) is running: docker compose ps")
		return resetExitFailed
	}
	defer closeFn()

	target, err := be.Target(name)
	switch {
	case errors.Is(err, auth.ErrNotFound):
		fmt.Fprintf(stderr, "hesap bulunamadı: %s / account not found: %s\n", name, name)
		return resetExitNotFound
	case errors.Is(err, auth.ErrRecoveryNotLocal):
		fmt.Fprintf(stderr, "%s yerel bir hesap değil (LDAP/SSO): parolası dizinde ya da kimlik sağlayıcıda yönetilir, burada sıfırlanmaz / %s is not a local account (LDAP/SSO): its password is managed in the directory or identity provider and is not reset here\n", name, name)
		return resetExitNotLocal
	case errors.Is(err, auth.ErrAccountDisabled):
		fmt.Fprintf(stderr, "%s devre dışı: bu komut hesabı açmaz. Önce başka bir yönetici arayüzden hesabı etkinleştirsin / %s is disabled: this command does not enable accounts. Have another administrator enable it in the web UI first\n", name, name)
		return resetExitDisabled
	case err != nil:
		fmt.Fprintf(stderr, "hesap okunamadı; hiçbir şey değişmedi / could not read the account; nothing was changed: %v\n", err)
		return resetExitFailed
	}

	// If the audit record cannot be written stop WITHOUT CHANGING ANYTHING: an action that bypasses separation of duties is not allowed to go untraced. If the actual write fails after this
	// (rare; same database) the password is still printed and the exit code is 4: better than leaving a locked account whose password is unknown.
	if err := be.AuditReady(ctx); err != nil {
		fmt.Fprintf(stderr, "denetim kaydı yazılamıyor; hiçbir şey değişmedi / the audit record cannot be written; nothing was changed: %v\n", err)
		say("denetim imza anahtarı GUARDIUM_SECRET_KEY ile çözülür: komutu control-plane konteynerinde çalıştırın", "the audit signing key is decrypted with GUARDIUM_SECRET_KEY: run the command inside the control-plane container")
		return resetExitFailed
	}

	res, rerr := be.Reset(target.ID, *resetMFA)
	if res == nil {
		_ = be.Audit(ctx, resetAuditEvent(target, nil, host, "password_reset_failed", "failure", map[string]any{"reason": rerr.Error()}))
		fmt.Fprintf(stderr, "parola sıfırlanamadı / the password was not reset: %v\n", rerr)
		return resetExitFailed
	}

	code := resetExitOK
	auditErr := be.Audit(ctx, resetAuditEvent(target, res, host, "password_reset", "success", nil))
	if rerr == nil && res.MFAReset {
		if e := be.Audit(ctx, resetAuditEvent(target, res, host, "mfa_reset", "success", nil)); e != nil && auditErr == nil {
			auditErr = e
		}
	}
	if rerr != nil {
		code = resetExitMFAFailed
	}
	if auditErr != nil {
		code = resetExitAuditLost
	}

	fmt.Fprintf(stderr, "%s: parola sıfırlandı; ilk girişte değiştirilmeli, açık oturumlar kapatıldı (%d), API anahtarları geri alındı (%d)%s / password reset; it must be changed at the next sign-in, open sessions ended (%d), API keys revoked (%d)%s\n",
		target.Username, res.SessionsRevoked, res.APIKeysRevoked, trLockNote(res.WasLocked), res.SessionsRevoked, res.APIKeysRevoked, enLockNote(res.WasLocked))
	switch {
	case res.MFAReset:
		say("iki adımlı doğrulama sıfırlandı (kullanıcı bir sonraki girişte yeniden kaydolur)", "two-step verification was reset (the user enrolls again at the next sign-in)")
	case *resetMFA:
		say("iki adımlı doğrulama kayıtlı değildi; dokunulmadı", "two-step verification was not enrolled; nothing to reset")
	case target.MFA:
		say("uyarı: hesapta iki adımlı doğrulama kayıtlı; cihaz kayıpsa --reset-mfa ile yeniden çalıştırın", "note: the account has two-step verification enrolled; if the device is lost, run again with --reset-mfa")
	}
	if rerr != nil {
		fmt.Fprintf(stderr, "UYARI: iki adımlı doğrulama sıfırlanamadı (parola sıfırlandı): %v / WARNING: two-step verification could not be reset (the password WAS reset): %v\n", rerr, rerr)
	}
	if auditErr != nil {
		fmt.Fprintf(stderr, "UYARI: parola sıfırlandı ama DENETİM KAYDI YAZILAMADI: %v. Bu işlemi kendiniz not edin ve denetim kaydını gözden geçirin. / WARNING: the password WAS reset but the AUDIT RECORD COULD NOT BE WRITTEN: %v. Note this action yourself and review the audit trail.\n", auditErr, auditErr)
	} else {
		say("denetim kaydı yazıldı (Güvence Merkezi → Denetim, eylem password_reset, aktör server-console)", "audit record written (Assurance Center → Audit, action password_reset, actor server-console)")
	}
	say("geçici parola aşağıdaki satırdadır (bir kez gösterilir; günlüğe yazılmaz; işiniz bitince ekranı temizleyin)", "the temporary password is the line below (shown once; not logged; clear the screen when done)")
	fmt.Fprintln(stdout, res.TemporaryPassword)
	return code
}

func trLockNote(was bool) string {
	if was {
		return "; hesabın kilidi açıldı"
	}
	return ""
}

func enLockNote(was bool) string {
	if was {
		return "; the account lock was cleared"
	}
	return ""
}

// resetAuditEvent is the self-audit record of a server-console reset. The action name is the same as the UI's (password_reset / mfa_reset): reports and alerts that
// look at these actions (including the separation-of-duties evidence) see it too; it is TOLD APART from the UI by the actor (server-console / server_console / console)
// and the details (via=server_console). The password never enters the record in any form.
func resetAuditEvent(t *auth.RecoveryTarget, res *auth.RecoveryResult, host resetHost, action, outcome string, extra map[string]any) api.AuditEvent {
	d := map[string]any{
		"via":      "server_console",
		"username": t.Username,
		"command":  "control-plane -reset-password",
		"host":     host.hostname,
		"os_user":  host.osUser,
	}
	if host.operator != "" {
		d["host_operator_claimed"] = host.operator
	}
	if action == "password_reset" {
		d["temporary_password_generated"] = true
		d["must_change_password"] = true
		d["sessions_revoked"] = true
	}
	if res != nil {
		d["sessions_ended"] = res.SessionsRevoked
		d["api_keys_revoked"] = res.APIKeysRevoked
		d["lockout_cleared"] = res.WasLocked
		d["mfa_reset"] = res.MFAReset
		d["mfa_was_enrolled"] = res.MFAWasEnrolled
	}
	if action == "mfa_reset" {
		d["was_enrolled"] = res != nil && res.MFAWasEnrolled
	}
	for k, v := range extra {
		d[k] = v
	}
	sev := "high"
	if outcome != "success" {
		sev = "warning"
	}
	return api.AuditEvent{
		Category: api.AuditCatAccount, Action: action, Outcome: outcome, Severity: sev,
		Actor: "server-console", ActorRole: "server_console", AuthMethod: "console",
		TargetType: "user", TargetID: t.ID,
		HTTPMethod: "CLI", HTTPPath: "-reset-password",
		Details: d,
	}
}

// ---- real connection ----

type pgResetBackend struct {
	store *auth.SessionStore
	audit *api.AuditService
}

func (b pgResetBackend) Target(u string) (*auth.RecoveryTarget, error) {
	return b.store.RecoveryTargetFor(u)
}

func (b pgResetBackend) AuditReady(ctx context.Context) error {
	_, err := b.audit.Signer(ctx)
	return err
}

func (b pgResetBackend) Reset(id string, mfa bool) (*auth.RecoveryResult, error) {
	return b.store.RecoveryResetPassword(id, mfa)
}

func (b pgResetBackend) Audit(ctx context.Context, ev api.AuditEvent) error {
	_, err := b.audit.Record(ctx, ev)
	return err
}

func openRecoveryBackend(ctx context.Context) (resetBackend, func(), error) {
	dsn, err := metadataAdminDSN()
	if err != nil {
		return nil, nil, err
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		return nil, nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := repo.DB().PingContext(pctx); err != nil {
		repo.Close()
		return nil, nil, err
	}
	store, err := auth.NewRecoveryStore(repo.DB())
	if err != nil {
		repo.Close()
		return nil, nil, err
	}
	audit := api.NewAuditService(func() *sql.DB { return repo.DB() })
	return pgResetBackend{store: store, audit: audit}, func() { repo.Close() }, nil
}
