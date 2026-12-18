// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/auth"
)

const fakeTempPassword = "Tmp-Pa55w0rd!XyZ-123"

// fakeResetBackend: a fake without PostgreSQL; it keeps which calls were made and the audit records written.
type fakeResetBackend struct {
	targetErr  error
	target     *auth.RecoveryTarget
	readyErr   error
	resetRes   *auth.RecoveryResult
	resetErr   error
	auditErr   error
	resetCalls int
	resetMFA   bool
	audits     []api.AuditEvent
}

func (f *fakeResetBackend) Target(string) (*auth.RecoveryTarget, error) { return f.target, f.targetErr }
func (f *fakeResetBackend) AuditReady(context.Context) error            { return f.readyErr }
func (f *fakeResetBackend) Reset(_ string, mfa bool) (*auth.RecoveryResult, error) {
	f.resetCalls++
	f.resetMFA = mfa
	return f.resetRes, f.resetErr
}
func (f *fakeResetBackend) Audit(_ context.Context, ev api.AuditEvent) error {
	f.audits = append(f.audits, ev)
	return f.auditErr
}

func newFake() *fakeResetBackend {
	return &fakeResetBackend{
		target:   &auth.RecoveryTarget{ID: "u-1", Username: "accessmgr", Role: auth.RoleAccessManager},
		resetRes: &auth.RecoveryResult{TemporaryPassword: fakeTempPassword, SessionsRevoked: 2, APIKeysRevoked: 1, WasLocked: true},
	}
}

func runFlow(t *testing.T, be *fakeResetBackend, openErr error, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	// Everything written to the log (the log package) is captured too: the password must not appear there either.
	var logb bytes.Buffer
	log.SetOutput(&logb)
	t.Cleanup(func() { log.SetOutput(nil) })
	code = resetPasswordFlow(args, &out, &errb, func(context.Context) (resetBackend, func(), error) {
		if openErr != nil {
			return nil, nil, openErr
		}
		return be, func() {}, nil
	}, resetHost{hostname: "cp-container", osUser: "root", operator: "ops1"})
	if strings.Contains(logb.String(), fakeTempPassword) {
		t.Fatal("geçici parola günlüğe yazıldı")
	}
	return code, out.String(), errb.String()
}

func TestResetPasswordPrintsPasswordOnceToStdoutOnly(t *testing.T) {
	be := newFake()
	code, out, errS := runFlow(t, be, nil, "--user", "accessmgr")
	if code != 0 {
		t.Fatalf("çıkış %d: %s", code, errS)
	}
	if out != fakeTempPassword+"\n" {
		t.Fatalf("standart çıktı yalnız parola olmalı: %q", out)
	}
	if strings.Contains(errS, fakeTempPassword) {
		t.Fatalf("parola standart hataya (günlük akışı) yazıldı: %s", errS)
	}
	if be.resetCalls != 1 || be.resetMFA {
		t.Fatalf("tek sıfırlama, MFA'sız bekleniyordu: %d %v", be.resetCalls, be.resetMFA)
	}
	if !strings.Contains(errS, "kilidi açıldı") || !strings.Contains(errS, "ilk girişte") {
		t.Fatalf("özet eksik: %s", errS)
	}
}

func TestResetPasswordAuditRecordIsDistinguishableAndHasNoSecret(t *testing.T) {
	be := newFake()
	if code, _, e := runFlow(t, be, nil, "--user", "accessmgr"); code != 0 {
		t.Fatal(e)
	}
	if len(be.audits) != 1 {
		t.Fatalf("1 denetim kaydı bekleniyordu: %d", len(be.audits))
	}
	ev := be.audits[0]
	if ev.Category != api.AuditCatAccount || ev.Action != "password_reset" || ev.Outcome != "success" || ev.Severity != "high" {
		t.Fatalf("kayıt alanları: %+v", ev)
	}
	if ev.Actor != "server-console" || ev.ActorRole != "server_console" || ev.AuthMethod != "console" || ev.HTTPMethod != "CLI" {
		t.Fatalf("konsol kaydı arayüzden ayrışmıyor: %+v", ev)
	}
	if ev.TargetType != "user" || ev.TargetID != "u-1" {
		t.Fatalf("hedef: %+v", ev)
	}
	if ev.Details["via"] != "server_console" || ev.Details["lockout_cleared"] != true || ev.Details["host_operator_claimed"] != "ops1" {
		t.Fatalf("ayrıntılar: %+v", ev.Details)
	}
	if strings.Contains(fmt.Sprint(ev.Details), fakeTempPassword) {
		t.Fatal("parola denetim kaydında")
	}
}

func TestResetPasswordWithMFAWritesSecondAuditRecord(t *testing.T) {
	be := newFake()
	be.resetRes.MFAReset, be.resetRes.MFAWasEnrolled = true, true
	code, _, errS := runFlow(t, be, nil, "--user", "accessmgr", "--reset-mfa")
	if code != 0 || !be.resetMFA {
		t.Fatalf("çıkış %d mfa=%v: %s", code, be.resetMFA, errS)
	}
	if len(be.audits) != 2 || be.audits[1].Action != "mfa_reset" || be.audits[1].Details["was_enrolled"] != true {
		t.Fatalf("mfa_reset kaydı: %+v", be.audits)
	}
}

func TestResetPasswordRefusals(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code int
	}{
		{"hesap yok", auth.ErrNotFound, resetExitNotFound},
		{"dizin hesabı", fmt.Errorf("%w (ldap)", auth.ErrRecoveryNotLocal), resetExitNotLocal},
		{"devre dışı", auth.ErrAccountDisabled, resetExitDisabled},
		{"okunamadı", errors.New("boom"), resetExitFailed},
	}
	for _, c := range cases {
		be := newFake()
		be.target, be.targetErr = nil, c.err
		code, out, errS := runFlow(t, be, nil, "--user", "x-user")
		if code != c.code || out != "" || be.resetCalls != 0 || len(be.audits) != 0 {
			t.Errorf("%s: çıkış %d (beklenen %d) çıktı %q reset=%d audit=%d", c.name, code, c.code, out, be.resetCalls, len(be.audits))
		}
		if c.err == auth.ErrNotFound && strings.Contains(errS, "accessmgr") {
			t.Errorf("hesap yokken başka ad sızdı: %s", errS)
		}
	}
}

func TestResetPasswordUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--user", ""}, {"--user", "a b"}, {"--user", "x", "fazla"}, {"--nope"},
		{"--user", "x", "--password", "Abc12345!x"}, {"--user", "x", "--password=Abc12345!x"}, {"-password", "x"},
	} {
		be := newFake()
		code, out, errS := runFlow(t, be, nil, args...)
		if code != resetExitUsage || out != "" || be.resetCalls != 0 {
			t.Errorf("%v: çıkış %d çıktı %q", args, code, out)
		}
		if strings.Contains(errS, "Abc12345") {
			t.Errorf("%v: verilen parola yankılandı: %s", args, errS)
		}
	}
}

func TestResetPasswordDatabaseDownChangesNothing(t *testing.T) {
	be := newFake()
	code, out, errS := runFlow(t, be, errors.New("dial tcp: connection refused"), "--user", "accessmgr")
	if code != resetExitFailed || out != "" || !strings.Contains(errS, "PostgreSQL") || !strings.Contains(errS, "nothing was changed") {
		t.Fatalf("çıkış %d çıktı %q: %s", code, out, errS)
	}
}

func TestResetPasswordStopsBeforeAnyChangeWhenAuditCannotBeWritten(t *testing.T) {
	be := newFake()
	be.readyErr = errors.New("imza anahtarı çözülemedi")
	code, out, errS := runFlow(t, be, nil, "--user", "accessmgr")
	if code != resetExitFailed || out != "" || be.resetCalls != 0 {
		t.Fatalf("denetim yazılamazken değişiklik yapıldı: çıkış %d reset=%d", code, be.resetCalls)
	}
	if !strings.Contains(errS, "nothing was changed") {
		t.Fatal(errS)
	}
}

func TestResetPasswordAuditFailureAfterResetStillPrintsPasswordAndExits4(t *testing.T) {
	be := newFake()
	be.auditErr = errors.New("insert failed")
	code, out, errS := runFlow(t, be, nil, "--user", "accessmgr")
	if code != resetExitAuditLost || out != fakeTempPassword+"\n" {
		t.Fatalf("çıkış %d çıktı %q", code, out)
	}
	if !strings.Contains(errS, "DENETİM KAYDI YAZILAMADI") || !strings.Contains(errS, "AUDIT RECORD COULD NOT BE WRITTEN") {
		t.Fatalf("yüksek sesli uyarı yok: %s", errS)
	}
}

func TestResetPasswordMFAFailureAfterResetStillPrintsPassword(t *testing.T) {
	be := newFake()
	be.resetErr = errors.New("mfa tablosu yazılamadı")
	code, out, errS := runFlow(t, be, nil, "--user", "accessmgr", "--reset-mfa")
	if code != resetExitMFAFailed || out != fakeTempPassword+"\n" || !strings.Contains(errS, "WARNING") {
		t.Fatalf("çıkış %d çıktı %q: %s", code, out, errS)
	}
}

func TestResetPasswordResetFailureWritesFailureRecordAndNoPassword(t *testing.T) {
	be := newFake()
	be.resetRes, be.resetErr = nil, errors.New("parola kaydedilemedi")
	code, out, _ := runFlow(t, be, nil, "--user", "accessmgr")
	if code != resetExitFailed || out != "" {
		t.Fatalf("çıkış %d çıktı %q", code, out)
	}
	if len(be.audits) != 1 || be.audits[0].Action != "password_reset_failed" || be.audits[0].Outcome != "failure" {
		t.Fatalf("başarısızlık kaydı: %+v", be.audits)
	}
}

// The command runs from the real main: the subcommand is registered ("unknown subcommand", does not give exit 2) and when PostgreSQL is unreachable it ends with exit 1 without doing anything
// (needs no service: 127.0.0.1:1 refuses immediately).
func TestMainResetPasswordSubprocessWithPostgresDown(t *testing.T) {
	if args := os.Getenv("QS_TEST_RESET_ARGS"); args != "" {
		os.Args = append([]string{"control-plane"}, strings.Fields(args)...)
		main()
		os.Exit(99) // if main returned the subcommand did not give an exit code
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainResetPasswordSubprocessWithPostgresDown$")
	cmd.Env = append(os.Environ(), "QS_TEST_RESET_ARGS=-reset-password --user accessmgr", "POSTGRES_ADMIN_DSN=postgres://u:p@127.0.0.1:1/x?sslmode=disable")
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != resetExitFailed {
		t.Fatalf("çıkış 1 bekleniyordu: %v\n%s", err, se.String())
	}
	if so.Len() != 0 || !strings.Contains(se.String(), "Cannot reach PostgreSQL") || strings.Contains(se.String(), "unknown subcommand") {
		t.Fatalf("stdout %q stderr %q", so.String(), se.String())
	}
}
