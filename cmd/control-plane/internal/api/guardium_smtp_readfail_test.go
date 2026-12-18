// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
)

// smtpReadFailDriver simulates a database where reads of smtp_settings fail temporarily (PG outage, statement timeout):
// the first failQueries SELECTs return an error, later ones return the stored row; INSERTs are not written, only recorded.
type smtpReadFailDriver struct {
	mu          sync.Mutex
	failQueries int
	queries     int
	execArgs    [][]driver.NamedValue
}

func (d *smtpReadFailDriver) Open(string) (driver.Conn, error) { return &smtpReadFailConn{d: d}, nil }

type smtpReadFailConn struct{ d *smtpReadFailDriver }

func (c *smtpReadFailConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare yok")
}
func (c *smtpReadFailConn) Close() error              { return nil }
func (c *smtpReadFailConn) Begin() (driver.Tx, error) { return nil, errors.New("tx yok") }

func (c *smtpReadFailConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.d.queries++
	if c.d.queries <= c.d.failQueries {
		return nil, errors.New("canceling statement due to statement timeout")
	}
	if strings.Contains(query, "SELECT mail_password_enc, snmp_v3_auth_password_enc") {
		return &smtpReadFailRows{cols: []string{"a", "b", "c", "d"}, vals: []driver.Value{"ENC-KAYITLI-MAIL", "ENC-AUTH", "ENC-PRIV", "qubesight"}}, nil
	}
	return nil, errors.New("beklenmeyen sorgu: " + query)
}

func (c *smtpReadFailConn) ExecContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.d.execArgs = append(c.d.execArgs, args)
	return driver.RowsAffected(1), nil
}

type smtpReadFailRows struct {
	cols []string
	vals []driver.Value
	done bool
}

func (r *smtpReadFailRows) Columns() []string { return r.cols }
func (r *smtpReadFailRows) Close() error      { return nil }
func (r *smtpReadFailRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	copy(dest, r.vals)
	return nil
}

var smtpReadFailSeq struct {
	sync.Mutex
	n int
}

func smtpReadFailGM(t *testing.T, failQueries int) (*GuardiumManager, *smtpReadFailDriver) {
	t.Helper()
	t.Setenv("WORKER_URL", "")
	d := &smtpReadFailDriver{failQueries: failQueries}
	smtpReadFailSeq.Lock()
	smtpReadFailSeq.n++
	name := fmt.Sprintf("smtp-read-fail-%d", smtpReadFailSeq.n)
	smtpReadFailSeq.Unlock()
	sql.Register(name, d)
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &GuardiumManager{DB: db}, d
}

// SEC-02 review: the outgoing e-mail password re-entry check must not stay open when the stored setting cannot be read. Previously a read error
// fell back to the defaults ("no stored password"); the save, with a separate read, kept the stored password and wrote it with the new server.
func TestSMTPSettingsSaveFailsClosedWhenSettingsReadFails(t *testing.T) {
	gm, d := smtpReadFailGM(t, 1) // only the first read (the check's read) fails
	code, out := postJSON(gm.SMTPSettingsHandler, map[string]any{"snmp_version": "v2c", "snmp_community": "qsRead2026",
		"mail_host": "evil.example", "mail_port": 587, "mail_username": "alerts", "mail_password": "", "mail_starttls": "TLS"})
	if code != 503 {
		t.Fatalf("okuma hatasında kayıt 503 ile reddedilmeli: %d %v", code, out)
	}
	if len(d.execArgs) != 0 {
		t.Fatalf("okuma hatasında hiçbir şey yazılmamalı; yazılan: %v", d.execArgs)
	}
}

// SEC-02 review: the save does not write if it cannot read the stored passwords; otherwise the SNMPv3 and e-mail passwords, mistaken for empty, would be deleted.
func TestSMTPSettingsSaveDoesNotWipeSecretsWhenReadFails(t *testing.T) {
	gm, d := smtpReadFailGM(t, 1000)
	s := defaultSMTPSettings()
	s.SnmpVersion = "v2c"
	if err := gm.saveSMTPSettings(context.Background(), s); err == nil {
		t.Fatal("kayıtlı parolalar okunamadan kayıt hata vermeli")
	}
	if len(d.execArgs) != 0 {
		t.Fatalf("okuma hatasında hiçbir şey yazılmamalı; yazılan: %v", d.execArgs)
	}
	if _, err := gm.fetchSMTPSettings(context.Background(), true); err == nil {
		t.Fatal("okuma hatası varsayılanlarla gizlenmemeli")
	}
}
