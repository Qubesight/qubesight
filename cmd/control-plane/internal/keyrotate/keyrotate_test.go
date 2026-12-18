// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package keyrotate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/testutil"
)

const newSecret = "yeni-ozel-anahtar-0123456789abcdef-XYZ"

func enc(t *testing.T, secret, plain string) string {
	t.Helper()
	v, err := secrets.EncryptWith(Key(secret), plain)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func dec(t *testing.T, secret, v string) string {
	t.Helper()
	p, err := secrets.DecryptWith(Key(secret), v)
	if err != nil {
		t.Fatalf("çözülemedi: %v", err)
	}
	return p
}

// Laboratory state: everything is sealed with the development key in the code (GUARDIUM_SECRET_KEY undefined). The tool scans first, does not write in a dry run,
// does not write anything on a single unknown value; in a real run all the secrets in PostgreSQL (JSON paths and line lists included) move to the new
// key (all the settings are in PostgreSQL; no encrypted setting is left in ClickHouse); a second run changes nothing.
func TestRotateMovesEverySecretToTheNewKey(t *testing.T) {
	ctx := context.Background()
	pg := testutil.Postgres(t)
	ch := testutil.ClickHouse(t)
	old := "" // development key
	for _, q := range []string{
		`INSERT INTO guardium_cm_settings (cm_ip, api_token_enc, cli_password_enc) VALUES ('10.0.0.1', '` + enc(t, old, "token-1") + `', '` + enc(t, old, "cli-1") + `')`,
		`INSERT INTO smtp_settings (id, mail_password_enc) VALUES (0, '` + enc(t, old, "smtp-pass") + `') ON CONFLICT (id) DO UPDATE SET mail_password_enc = EXCLUDED.mail_password_enc`,
		`INSERT INTO notification_channels (id, name, type, secret_enc) VALUES ('c1', 'kanal', 'webhook', '` + enc(t, old, `{"secret":"wh"}`) + `')`,
		`INSERT INTO assurance_keys (key_id, public_pem, private_enc) VALUES ('k1', 'pub', '` + enc(t, old, "PRIVATE PEM") + `')`,
		`INSERT INTO scan_targets (id, engine, password_enc) VALUES ('s1', 'mysql', '` + enc(t, old, "db-pass") + `')`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('ldap_config', '{"url":"ldap://x","bind_password_enc":"` + enc(t, old, "ldap-pass") + `"}'::jsonb, NOW())`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('backup_config', '{"enabled":true,"s3":{"bucket":"b","secret_key_enc":"` + enc(t, old, "s3-secret") + `"}}'::jsonb, NOW())`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('cluster_ssh', '{"public_key":"ssh-ed25519 AAAA qubesight-cluster","private_key_enc":"` + enc(t, old, "CLUSTER SSH PEM") + `"}'::jsonb, NOW())`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('cold_tier', '{"mode":"external","bucket":"b","secret_enc":"` + enc(t, old, "worm-secret") + `"}'::jsonb, NOW())`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('gui_cluster_cert', '{"fingerprint_sha256":"AA","key_enc":"` + enc(t, old, "GUI KEY") + `","previous":{"fingerprint_sha256":"BB","key_enc":"` + enc(t, old, "GUI PREV KEY") + `"}}'::jsonb, NOW())`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('gui_cluster_csr', '{"csr":{"csr_pem":"X"},"key_enc":"` + enc(t, old, "GUI CSR KEY") + `"}'::jsonb, NOW())`,
		`INSERT INTO kinesis_integrations (id, name, region, stream, access_key_enc, secret_key_enc) VALUES ('k1', 'k', 'eu-west-1', 's', '` + enc(t, old, "AK") + `', '` + enc(t, old, "SK") + `')`,
		`INSERT INTO eventhub_integrations (id, name, bootstrap, topic, conn_string_enc) VALUES ('e1', 'e', 'h:9093', 't', '` + enc(t, old, "Endpoint=sb://x") + `')`,
		`INSERT INTO cloudwatch_logs_integrations (id, name, region, log_groups, access_key_enc, secret_key_enc) VALUES ('c1', 'c', 'eu-west-1', '{/aws/rds/instance/a/audit}', '` + enc(t, old, "CWAK") + `', '` + enc(t, old, "CWSK") + `')`,
	} {
		if _, err := pg.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	s1, s2 := enc(t, old, "arsiv-1"), enc(t, old, "arsiv-2")
	if _, err := pg.Exec(`INSERT INTO guardium_restore_envs (env_id, ssh_password_enc, shared_secret_enc, shared_secrets_enc, active_secret_enc) VALUES ('e1', $1, $2, $3, $4)`,
		enc(t, old, "ssh-pass"), s1, s1+"\n"+s2, s2); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO guardium_snmp_device_v3_credentials (cm_ip, ip, auth_pass_enc, priv_pass_enc) VALUES ('10.0.0.1', '10.0.0.2', $1, $2)`,
		enc(t, old, "v3-auth"), enc(t, old, "v3-priv")); err != nil {
		t.Fatal(err)
	}

	opt := Options{OldSecret: old, NewSecret: newSecret}
	// Dry run: there is a report, no write.
	opt.DryRun = true
	rep, err := Run(ctx, pg, ch, opt)
	if err != nil || rep.Rotated < 15 || rep.Unknown != 0 {
		t.Fatalf("kuru çalıştırma: %+v %v", rep, err)
	}
	var tok string
	_ = pg.QueryRow(`SELECT api_token_enc FROM guardium_cm_settings`).Scan(&tok)
	if dec(t, old, tok) != "token-1" {
		t.Fatal("kuru çalıştırma yazmamalı")
	}

	// A single value sealed with an unknown key: nothing is written.
	if _, err := pg.Exec(`INSERT INTO scan_targets (id, engine, host, port, password_enc) VALUES ('s2', 'mysql', 'h2', 3306, $1)`, enc(t, "baska-bir-anahtar-xxxxxxxxxxxxxxxxxx", "x")); err != nil {
		t.Fatal(err)
	}
	opt.DryRun = false
	if rep, err := Run(ctx, pg, ch, opt); !errors.Is(err, ErrUnknown) || rep.Unknown != 1 {
		t.Fatalf("bilinmeyen değerde durmalı: %+v %v", rep, err)
	}
	_ = pg.QueryRow(`SELECT api_token_enc FROM guardium_cm_settings`).Scan(&tok)
	if dec(t, old, tok) != "token-1" {
		t.Fatal("bilinmeyen değer varken hiçbir şey yazılmamalı")
	}
	if _, err := pg.Exec(`DELETE FROM scan_targets WHERE id = 's2'`); err != nil {
		t.Fatal(err)
	}

	// Real run.
	if rep, err := Run(ctx, pg, ch, opt); err != nil || rep.Rotated < 15 {
		t.Fatalf("döndürme: %+v %v", rep, err)
	}
	checkPG := map[string]string{
		`SELECT api_token_enc FROM guardium_cm_settings`:                                        "token-1",
		`SELECT cli_password_enc FROM guardium_cm_settings`:                                     "cli-1",
		`SELECT mail_password_enc FROM smtp_settings`:                                           "smtp-pass",
		`SELECT secret_enc FROM notification_channels`:                                          `{"secret":"wh"}`,
		`SELECT private_enc FROM assurance_keys`:                                                "PRIVATE PEM",
		`SELECT password_enc FROM scan_targets`:                                                 "db-pass",
		`SELECT value->>'bind_password_enc' FROM system_settings WHERE key='ldap_config'`:       "ldap-pass",
		`SELECT value#>>'{s3,secret_key_enc}' FROM system_settings WHERE key='backup_config'`:   "s3-secret",
		`SELECT value->>'private_key_enc' FROM system_settings WHERE key='cluster_ssh'`:         "CLUSTER SSH PEM",
		`SELECT value->>'secret_enc' FROM system_settings WHERE key='cold_tier'`:                "worm-secret",
		`SELECT value->>'key_enc' FROM system_settings WHERE key='gui_cluster_cert'`:            "GUI KEY",
		`SELECT value#>>'{previous,key_enc}' FROM system_settings WHERE key='gui_cluster_cert'`: "GUI PREV KEY",
		`SELECT value->>'key_enc' FROM system_settings WHERE key='gui_cluster_csr'`:             "GUI CSR KEY",
		`SELECT access_key_enc FROM kinesis_integrations`:                                       "AK",
		`SELECT secret_key_enc FROM kinesis_integrations`:                                       "SK",
		`SELECT conn_string_enc FROM eventhub_integrations`:                                     "Endpoint=sb://x",
		`SELECT access_key_enc FROM cloudwatch_logs_integrations`:                               "CWAK",
		`SELECT secret_key_enc FROM cloudwatch_logs_integrations`:                               "CWSK",
		`SELECT ssh_password_enc FROM guardium_restore_envs`:                                    "ssh-pass",
		`SELECT shared_secret_enc FROM guardium_restore_envs`:                                   "arsiv-1",
		`SELECT active_secret_enc FROM guardium_restore_envs`:                                   "arsiv-2",
		`SELECT auth_pass_enc FROM guardium_snmp_device_v3_credentials`:                         "v3-auth",
		`SELECT priv_pass_enc FROM guardium_snmp_device_v3_credentials`:                         "v3-priv",
	}
	for q, want := range checkPG {
		var v string
		if err := pg.QueryRow(q).Scan(&v); err != nil || dec(t, newSecret, v) != want {
			t.Fatalf("%s: %q %v", q, v, err)
		}
	}
	var url string
	_ = pg.QueryRow(`SELECT value->>'url' FROM system_settings WHERE key='ldap_config'`).Scan(&url)
	if url != "ldap://x" {
		t.Fatal("JSON'un diğer alanları korunmalı")
	}
	var list string
	if err := pg.QueryRow(`SELECT shared_secrets_enc FROM guardium_restore_envs`).Scan(&list); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(list, "\n")
	if len(lines) != 2 || dec(t, newSecret, lines[0]) != "arsiv-1" || dec(t, newSecret, lines[1]) != "arsiv-2" {
		t.Fatal("arşiv sır listesi satır satır yeni anahtara geçmeli")
	}
	// Second run: nothing to change.
	if rep, err := Run(ctx, pg, ch, opt); err != nil || rep.Rotated != 0 || rep.Unknown != 0 {
		t.Fatalf("ikinci çalıştırma boş olmalı: %+v %v", rep, err)
	}
}

func TestValidateSecrets(t *testing.T) {
	for _, c := range []struct{ old, nw string }{{"", "kisa"}, {"", DevSecret}, {"x-same-0123456789012345678901234567", "x-same-0123456789012345678901234567"}, {"", " bosluk-0123456789012345678901234567"}} {
		if ValidateSecrets(c.old, c.nw) == nil {
			t.Errorf("reddedilmeli: %q", c.nw)
		}
	}
	if err := ValidateSecrets("", newSecret); err != nil {
		t.Fatal(err)
	}
}
