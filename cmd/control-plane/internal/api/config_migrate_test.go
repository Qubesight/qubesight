// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/testutil"
)

// The ingest policies that the previous version wrote to ClickHouse are moved to PostgreSQL once at startup: rules and criteria as they are, of several
// active records only the newest is active; they are not transferred again at the second startup (a change in PostgreSQL is not overwritten).
func TestMigrateIngestPoliciesFromClickHouse(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	if err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS ingest_policies (id String, name String, source LowCardinality(String) DEFAULT 'qubesight', guardium_policy_name String DEFAULT '',
		description String DEFAULT '', enabled UInt8 DEFAULT 0, rule_count UInt32 DEFAULT 0, created_at DateTime DEFAULT now(), updated_at DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated_at) ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS ingest_policy_rules (policy_id String, rule_order UInt32, description String DEFAULT '', action LowCardinality(String) DEFAULT 'LOG',
		criteria_json String DEFAULT '[]', updated_at DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (policy_id, rule_order)`); err != nil {
		t.Fatal(err)
	}
	old, newer := uuid.NewString(), uuid.NewString()
	sfx := old[:8]
	now := time.Now().UTC().Truncate(time.Second)
	for _, q := range []struct {
		id, name string
		en       uint8
		at       time.Time
	}{{old, "eski-" + sfx, 1, now.Add(-time.Hour)}, {newer, "yeni-" + sfx, 1, now}} {
		if err := conn.Exec(ctx, `INSERT INTO ingest_policies (id, name, source, description, enabled, rule_count, updated_at) VALUES (?, ?, 'qubesight', 'd', ?, 1, ?)`, q.id, q.name, int(q.en), q.at); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Exec(ctx, `INSERT INTO ingest_policy_rules (policy_id, rule_order, description, action, criteria_json) VALUES
		(?, 1, 'yoksay', 'IGNORE', ?), (?, 2, 'bozuk', 'weird', 'not json')`, newer, `[{"field":"db_user","operator":"in_group","group":"Yetkililer"}]`, newer); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)
	var active string
	if err := pg.QueryRow(`SELECT id FROM ingest_policies WHERE enabled`).Scan(&active); err != nil || active != newer {
		t.Fatalf("yalnız en yeni etkin politika etkin aktarılmalı: %q %v", active, err)
	}
	var n int
	_ = pg.QueryRow(`SELECT count(*) FROM ingest_policies WHERE id IN ($1, $2)`, old, newer).Scan(&n)
	if n != 2 {
		t.Fatalf("iki politika aktarılmalı: %d", n)
	}
	var crit, action2 string
	if err := pg.QueryRow(`SELECT criteria::text FROM ingest_policy_rules WHERE policy_id = $1 AND rule_order = 1`, newer).Scan(&crit); err != nil || crit != `[{"field": "db_user", "group": "Yetkililer", "operator": "in_group"}]` {
		t.Fatalf("kriter aynen aktarılmalı: %s %v", crit, err)
	}
	if err := pg.QueryRow(`SELECT action || ':' || criteria::text FROM ingest_policy_rules WHERE policy_id = $1 AND rule_order = 2`, newer).Scan(&action2); err != nil || action2 != "LOG:[]" {
		t.Fatalf("bozuk kural güvenli değerlerle aktarılmalı: %s %v", action2, err)
	}
	// Second startup: a change in PostgreSQL is not overwritten.
	if _, err := pg.Exec(`UPDATE ingest_policies SET description = 'pg' WHERE id = $1`, newer); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)
	var desc string
	_ = pg.QueryRow(`SELECT description FROM ingest_policies WHERE id = $1`, newer).Scan(&desc)
	if desc != "pg" {
		t.Fatalf("aktarım bir kez yapılmalı: %q", desc)
	}
	_ = conn.Exec(ctx, `ALTER TABLE ingest_policies DELETE WHERE id IN (?, ?) SETTINGS mutations_sync = 1`, old, newer)
	_ = conn.Exec(ctx, `ALTER TABLE ingest_policy_rules DELETE WHERE policy_id = ? SETTINGS mutations_sync = 1`, newer)
}

// The Event Hub and Kinesis integrations are transferred as they are with their encrypted fields; of old records with the same name the newest stays.
func TestMigrateCloudIntegrationsFromClickHouse(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS eventhub_integrations (id String, name String, bootstrap String, topic String, consumer_group String DEFAULT '$Default',
			conn_string_enc String DEFAULT '', sasl_mechanism LowCardinality(String) DEFAULT 'plain', sasl_user String DEFAULT '', use_tls UInt8 DEFAULT 1,
			enabled UInt8 DEFAULT 1, status LowCardinality(String) DEFAULT 'unknown', status_detail String DEFAULT '', last_test_at DateTime DEFAULT toDateTime(0),
			created_at DateTime DEFAULT now(), updated_at DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated_at) ORDER BY id`,
		`CREATE TABLE IF NOT EXISTS kinesis_integrations (id String, name String, region String, stream String, access_key_enc String DEFAULT '', secret_key_enc String DEFAULT '',
			enabled UInt8 DEFAULT 1, status LowCardinality(String) DEFAULT 'unknown', status_detail String DEFAULT '', last_test_at DateTime DEFAULT toDateTime(0),
			created_at DateTime DEFAULT now(), updated_at DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated_at) ORDER BY id`,
	} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	sfx := uuid.NewString()[:8]
	now := time.Now().UTC().Truncate(time.Second)
	ehOld, ehNew, kin := "eh-old-"+sfx, "eh-new-"+sfx, "kin-"+sfx
	if err := conn.Exec(ctx, `INSERT INTO eventhub_integrations (id, name, bootstrap, topic, conn_string_enc, sasl_mechanism, use_tls, enabled, updated_at) VALUES
		(?, ?, 'old:9093', 't', 'ENC-OLD', 'plain', 1, 1, ?), (?, ?, 'new:9093', 't', 'ENC-NEW', 'scram512', 0, 0, ?)`,
		ehOld, "hub-"+sfx, now.Add(-time.Hour), ehNew, "hub-"+sfx, now); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO kinesis_integrations (id, name, region, stream, access_key_enc, secret_key_enc, enabled) VALUES (?, ?, 'eu-west-1', 's', 'AK-ENC', 'SK-ENC', 1)`,
		kin, "stream-"+sfx); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)
	var id, bootstrap, cs, mech string
	var useTLS, enabled bool
	var lastTest *time.Time
	if err := pg.QueryRow(`SELECT id, bootstrap, conn_string_enc, sasl_mechanism, use_tls, enabled, last_test_at FROM eventhub_integrations WHERE name = $1`, "hub-"+sfx).
		Scan(&id, &bootstrap, &cs, &mech, &useTLS, &enabled, &lastTest); err != nil {
		t.Fatal(err)
	}
	if id != ehNew || bootstrap != "new:9093" || cs != "ENC-NEW" || mech != "scram512" || useTLS || enabled || lastTest != nil {
		t.Fatalf("Event Hub: en yeni kayıt aynen aktarılmalı: %s %s %s %s %v %v %v", id, bootstrap, cs, mech, useTLS, enabled, lastTest)
	}
	var ak, sk string
	if err := pg.QueryRow(`SELECT access_key_enc, secret_key_enc FROM kinesis_integrations WHERE id = $1`, kin).Scan(&ak, &sk); err != nil || ak != "AK-ENC" || sk != "SK-ENC" {
		t.Fatalf("Kinesis anahtarları aynen aktarılmalı: %s %s %v", ak, sk, err)
	}
	_ = conn.Exec(ctx, `ALTER TABLE eventhub_integrations DELETE WHERE id IN (?, ?) SETTINGS mutations_sync = 1`, ehOld, ehNew)
	_ = conn.Exec(ctx, `ALTER TABLE kinesis_integrations DELETE WHERE id = ? SETTINGS mutations_sync = 1`, kin)
}

// The Filebeat switch, the display time zone and the benchmark targets are moved to system_settings; if PostgreSQL already has a record it is not overwritten.
func TestMigrateSmallSettingsFromClickHouse(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS filebeat_settings (enabled UInt8, updated_at DateTime DEFAULT now()) ENGINE = MergeTree ORDER BY updated_at`,
		`CREATE TABLE IF NOT EXISTS qubesight_display_settings (key String, value String, updated_at DateTime64(3, 'UTC')) ENGINE = ReplacingMergeTree(updated_at) ORDER BY key`,
		`TRUNCATE TABLE filebeat_settings`,
		`TRUNCATE TABLE qubesight_display_settings`,
		`INSERT INTO filebeat_settings (enabled, updated_at) VALUES (1, now() - 60), (0, now())`,
		`INSERT INTO qubesight_display_settings (key, value, updated_at) VALUES ('time_zone', 'UTC', now64(3) - 60), ('time_zone', 'Europe/Istanbul', now64(3)),
			('benchmark_expected_tps', '9000', now64(3)), ('benchmark_ingest_path', 'kafka', now64(3))`,
	} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{metadata.SettingFilebeatEnabled, settingDisplayTimeZone, settingBenchmark} {
		if _, err := pg.Exec(`DELETE FROM system_settings WHERE key = $1`, k); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pg.Exec(`UPDATE system_settings SET value = value - 'filebeat_settings' - 'display_settings' WHERE key = $1`, settingCHConfigCopied); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)
	if on, err := metadata.FilebeatEnabled(ctx, pg); err != nil || on {
		t.Fatalf("son Filebeat değeri (kapalı) aktarılmalı: %v %v", on, err)
	}
	if tz, err := gm.displayTimeZone(ctx); err != nil || tz != "Europe/Istanbul" {
		t.Fatalf("son saat dilimi aktarılmalı: %q %v", tz, err)
	}
	b := &chBenchStore{conn: conn, pg: gm.getDB}
	if kv, err := b.LoadSettings(ctx); err != nil || kv[benchKeyTPS] != "9000" || kv[benchKeyPath] != "kafka" {
		t.Fatalf("benchmark ayarları aktarılmalı: %v %v", kv, err)
	}
	// The second startup does not overwrite a change in PostgreSQL.
	if err := metadata.SetFilebeatEnabled(ctx, pg, true); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)
	if on, _ := metadata.FilebeatEnabled(ctx, pg); !on {
		t.Fatal("aktarım bir kez yapılmalı")
	}
}

// The ClickHouse copy of the Central Manager settings: a CM not in PostgreSQL is added, for an existing one only the missing API fields are filled.
func TestMigrateCMSettingsFromClickHouse(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	if err := conn.Exec(ctx, `CREATE TABLE guardium_settings (id UInt8 DEFAULT 0, cm_ip String, name String DEFAULT '', cli_username String, cli_password_enc String,
		status String DEFAULT 'not_configured', status_detail String DEFAULT '', client_id String DEFAULT 'qubesight', client_secret_enc String DEFAULT '', api_token_enc String DEFAULT '',
		api_token_type String DEFAULT 'Bearer', api_status String DEFAULT 'not_configured', api_status_detail String DEFAULT '', last_checked_at DateTime DEFAULT now(), updated_at DateTime DEFAULT now())
		ENGINE = ReplacingMergeTree(updated_at) ORDER BY cm_ip`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO guardium_settings (cm_ip, name, cli_username, cli_password_enc, client_secret_enc, api_token_enc, api_status, api_status_detail) VALUES
		('10.0.0.1', 'Var', 'ch-user', 'CH-CLI', 'CH-SECRET-1', 'CH-TOKEN-1', 'connected', 'ok'),
		('10.0.0.2', '', 'cli', 'CH-CLI-2', 'CH-SECRET-2', 'CH-TOKEN-2', 'failed', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO guardium_cm_settings (cm_ip, name, cli_username, api_token_enc) VALUES ('10.0.0.1', 'PG adı', 'pg-user', 'PG-TOKEN')`); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)
	list, err := gm.getAllSettingsRows(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("iki CM olmalı: %+v %v", list, err)
	}
	one, _ := gm.getFullSettingsRowByIP(ctx, "10.0.0.1")
	if one.Name != "PG adı" || one.CliUsername != "pg-user" || one.APITokenEnc != "PG-TOKEN" || one.ClientSecretEnc != "CH-SECRET-1" || one.APIStatus != "connected" || one.LastCheckedAt.IsZero() {
		t.Fatalf("PostgreSQL değerleri korunmalı, eksik API alanları dolmalı: %+v", one)
	}
	two, _ := gm.getFullSettingsRowByIP(ctx, "10.0.0.2")
	if two.Name != "CM-10.0.0.2" || two.APITokenEnc != "CH-TOKEN-2" || two.ClientSecretEnc != "CH-SECRET-2" || two.APIStatus != "failed" {
		t.Fatalf("PostgreSQL'de olmayan CM eklenmeli: %+v", two)
	}
	// Saving writes all the fields to PostgreSQL.
	two.APIStatus, two.APIStatusDetail = "connected", "yeniden denendi"
	if err := gm.saveFullSettings(ctx, *two); err != nil {
		t.Fatal(err)
	}
	if again, _ := gm.getFullSettingsRowByIP(ctx, "10.0.0.2"); again.APIStatus != "connected" || again.APIStatusDetail != "yeniden denendi" {
		t.Fatalf("kayıt API durumunu yazmalı: %+v", again)
	}
	if ips, err := gm.configuredCMIPs(ctx); err != nil || len(ips) != 2 {
		t.Fatalf("bağlı CM listesi: %v %v", ips, err)
	}
}

// The SMTP/SNMP alarm settings are only in PostgreSQL: the ClickHouse copy (including applied_at) is transferred; a masked/empty password keeps the saved password;
// the 'applied' marker is written to PostgreSQL.
func TestSMTPSettingsLiveInPostgres(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	oldPass, _ := encryptPassword("eski-mail")
	if err := conn.Exec(ctx, `CREATE TABLE guardium_smtp_settings (id UInt8 DEFAULT 0, listen_host String DEFAULT '0.0.0.0', listen_port UInt16 DEFAULT 2525, public_host String DEFAULT '',
		alert_user String DEFAULT 'qubesight', alert_user_email String DEFAULT '', return_path String DEFAULT '', message_template String DEFAULT 'LEEF', starttls String DEFAULT 'NONE',
		vector_addr String DEFAULT '', applied_at DateTime DEFAULT toDateTime(0), updated_at DateTime DEFAULT now(), mail_host String DEFAULT '', mail_password_enc String DEFAULT '')
		ENGINE = ReplacingMergeTree(updated_at) ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO guardium_smtp_settings (id, public_host, mail_host, mail_password_enc, applied_at) VALUES (0, '10.9.9.9', 'smtp.local', ?, now() - 3600)`, oldPass); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)
	s, err := gm.GetSMTPSettingsWithDecryptedPasswords(ctx)
	if err != nil || s.PublicHost != "10.9.9.9" || s.MailHost != "smtp.local" || s.MailPassword != "eski-mail" || s.AppliedAt == "" {
		t.Fatalf("ClickHouse kopyası aktarılmalı (eksik kolonlar varsayılanla): %+v %v", s, err)
	}
	// On read the password is never returned, only the fact that one is saved is stated; saving with an empty password keeps the saved password.
	shown, _ := gm.getSMTPSettings(ctx)
	if shown.MailPassword != "" || !shown.MailPasswordSet {
		t.Fatalf("parola dönmemeli, yalnız kayıtlı olduğu söylenmeli: %q set=%v", shown.MailPassword, shown.MailPasswordSet)
	}
	shown.MailHost = "smtp2.local"
	if err := gm.saveSMTPSettings(ctx, shown); err != nil {
		t.Fatal(err)
	}
	if s, _ := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); s.MailHost != "smtp2.local" || s.MailPassword != "eski-mail" {
		t.Fatalf("maskeli kayıt şifreyi korumalı: %+v", s)
	}
	if _, err := pg.Exec(`UPDATE smtp_settings SET applied_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if s, _ := gm.getSMTPSettings(ctx); s.AppliedAt != "" {
		t.Fatalf("uygulanmamış ayar zamanı boş olmalı: %q", s.AppliedAt)
	}
	if err := gm.markSMTPApplied(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := gm.getSMTPSettings(ctx); s.AppliedAt == "" {
		t.Fatal("uygulandı işareti PostgreSQL'e yazılmalı")
	}
	// Applying when there is no record: the application defaults are saved (not the PostgreSQL column defaults).
	if _, err := pg.Exec(`DELETE FROM smtp_settings`); err != nil {
		t.Fatal(err)
	}
	if err := gm.markSMTPApplied(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := gm.getSMTPSettings(ctx); s.AppliedAt == "" || s.SnmpCommunity != "qubesight" || s.SnmpVersion != "v3" {
		t.Fatalf("varsayılanlarla uygulanan ayar kaydedilmeli: %+v", s)
	}
}
