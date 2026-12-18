// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/metadata"
)

// One-time transfer of the settings from ClickHouse to PostgreSQL. All the settings live in PostgreSQL; ClickHouse holds only incoming data and what derives from it.
// The settings that earlier versions wrote to ClickHouse are moved to PostgreSQL table by table at control-plane startup:
//   - once in the cluster (PostgreSQL advisory lock; the transferred tables are in the system_settings 'ch_config_copied' record),
//   - if PostgreSQL already has a record of that setting it is not overwritten (the transfer is counted as done),
//   - on an error no record is written, it is retried at the next startup.
// The old tables in ClickHouse are not deleted in this version (for rollback); they are removed in a later version.

const (
	settingCHConfigCopied = "ch_config_copied"
	chConfigCopyLock      = 0x5153434643460001
)

type chConfigCopier struct {
	name string
	run  func(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error)
}

var chConfigCopiers = []chConfigCopier{
	{"ingest_policies", copyIngestPoliciesFromCH},
	{"eventhub_integrations", copyEventHubFromCH},
	{"kinesis_integrations", copyKinesisFromCH},
	{"system_policies", copySystemPoliciesFromCH},
	{"filebeat_settings", copyFilebeatSettingFromCH},
	{"display_settings", copyDisplaySettingsFromCH},
	{"guardium_restore_envs", copyRestoreEnvsFromCH},
	{"guardium_snmp_device_communities", copySNMPCommunitiesFromCH},
	{"guardium_snmp_device_v3_credentials", copySNMPv3FromCH},
	{"guardium_report_saved_params", copyReportParamsFromCH},
	{"guardium_settings", copyCMSettingsFromCH},
	{"guardium_smtp_settings", copySMTPSettingsFromCH},
	{"kinesis_shard_checkpoints", copyKinesisCheckpointsFromCH},
}

type chCopyMark struct {
	At   time.Time `json:"at"`
	Rows int       `json:"rows"`
}

// MigrateConfigFromClickHouse moves the settings left over from earlier versions to PostgreSQL (control-plane startup).
func (gm *GuardiumManager) MigrateConfigFromClickHouse(ctx context.Context) {
	pg := gm.getDB()
	if pg == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return
	}
	for _, c := range chConfigCopiers {
		if err := migrateOneConfig(ctx, gm.Repo.Conn, pg, c); err != nil {
			log.Printf("[config-migrate] could not migrate %s (will retry at the next start): %v", c.name, err)
		}
	}
}

func migrateOneConfig(ctx context.Context, ch driver.Conn, pg *sql.DB, c chConfigCopier) error {
	tx, err := pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(chConfigCopyLock)); err != nil {
		return err
	}
	marks := map[string]chCopyMark{}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingCHConfigCopied).Scan(&raw); err == nil {
		_ = json.Unmarshal(raw, &marks)
	} else if err != sql.ErrNoRows {
		return err
	}
	if _, done := marks[c.name]; done {
		return nil
	}
	n, err := c.run(ctx, ch, tx)
	if err != nil {
		return err
	}
	marks[c.name] = chCopyMark{At: time.Now().UTC(), Rows: n}
	b, _ := json.Marshal(marks)
	if _, err := tx.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingCHConfigCopied, string(b)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if n > 0 {
		log.Printf("[config-migrate] %s: %d records migrated from ClickHouse to PostgreSQL", c.name, n)
	}
	return nil
}

// chTableExists says whether a table exists in ClickHouse (in the current database).
func chTableExists(ctx context.Context, ch driver.Conn, name string) (bool, error) {
	var n uint64
	if err := ch.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?`, name).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// pgHasRows says whether a PostgreSQL table has records (the table name is a constant, not user input).
func pgHasRows(ctx context.Context, tx *sql.Tx, table string) (bool, error) {
	var any bool
	err := tx.QueryRowContext(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s)`, table)).Scan(&any)
	return any, err
}

// copyIngestPoliciesFromCH: ingest policies and rules. If more than one active record remains, only the most recently updated one is transferred as active.
func copyIngestPoliciesFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "ingest_policies"); err != nil || !ok {
		return 0, err
	}
	if has, err := pgHasRows(ctx, tx, "ingest_policies"); err != nil || has {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT id, name, source, guardium_policy_name, description, enabled, rule_count, created_at, updated_at
		FROM ingest_policies FINAL ORDER BY updated_at DESC`)
	if err != nil {
		return 0, err
	}
	type pol struct {
		id, name, source, gp, desc string
		enabled                    uint8
		rc                         uint32
		created, updated           time.Time
	}
	var list []pol
	for rows.Next() {
		var p pol
		if err := rows.Scan(&p.id, &p.name, &p.source, &p.gp, &p.desc, &p.enabled, &p.rc, &p.created, &p.updated); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, p)
	}
	rows.Close()
	activeSet, seenName := false, map[string]bool{}
	n := 0
	for _, p := range list {
		if seenName[p.name] {
			continue // the old record with the same name (the name is now unique)
		}
		seenName[p.name] = true
		enabled := p.enabled == 1 && !activeSet
		if enabled {
			activeSet = true
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ingest_policies (id, name, source, guardium_policy_name, description, enabled, rule_count, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (id) DO NOTHING`,
			p.id, p.name, orStr(p.source, "qubesight"), p.gp, p.desc, enabled, int(p.rc), p.created, p.updated); err != nil {
			return n, err
		}
		n++
		rr, err := ch.Query(ctx, `SELECT rule_order, description, action, criteria_json FROM ingest_policy_rules FINAL WHERE policy_id = ? ORDER BY rule_order`, p.id)
		if err != nil {
			return n, err
		}
		for rr.Next() {
			var order uint32
			var desc, action, cj string
			if err := rr.Scan(&order, &desc, &action, &cj); err != nil {
				rr.Close()
				return n, err
			}
			if !json.Valid([]byte(cj)) || cj == "" || cj == "null" {
				cj = "[]"
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO ingest_policy_rules (policy_id, rule_order, description, action, criteria) VALUES ($1, $2, $3, $4, $5::jsonb)
				ON CONFLICT (policy_id, rule_order) DO NOTHING`, p.id, int(order), desc, normalizeIngestAction(action), cj); err != nil {
				rr.Close()
				return n, err
			}
		}
		rr.Close()
	}
	return n, nil
}

// nullTime turns ClickHouse's "never" (epoch) time into NULL.
func nullTime(t time.Time) any {
	if t.IsZero() || t.Unix() <= 0 {
		return nil
	}
	return t
}

// copyEventHubFromCH: Event Hub integrations (the connection string is moved as it is, encrypted). Of old records with the same name the newest stays.
func copyEventHubFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "eventhub_integrations"); err != nil || !ok {
		return 0, err
	}
	if has, err := pgHasRows(ctx, tx, "eventhub_integrations"); err != nil || has {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT id, name, bootstrap, topic, consumer_group, conn_string_enc, sasl_mechanism, sasl_user, use_tls, enabled,
		status, status_detail, last_test_at, created_at, updated_at FROM eventhub_integrations FINAL ORDER BY updated_at DESC`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n, seen := 0, map[string]bool{}
	for rows.Next() {
		var id, name, bootstrap, topic, group, cs, mech, user, status, detail string
		var tlsU, enU uint8
		var lastTest, created, updated time.Time
		if err := rows.Scan(&id, &name, &bootstrap, &topic, &group, &cs, &mech, &user, &tlsU, &enU, &status, &detail, &lastTest, &created, &updated); err != nil {
			return n, fmt.Errorf("eventhub satırı okunamadı")
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO eventhub_integrations (id, name, bootstrap, topic, consumer_group, conn_string_enc, sasl_mechanism, sasl_user,
			use_tls, enabled, status, status_detail, last_test_at, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) ON CONFLICT DO NOTHING`,
			id, name, bootstrap, topic, orStr(group, "$Default"), cs, orStr(mech, "plain"), user, tlsU == 1, enU == 1, orStr(status, "unknown"), detail, nullTime(lastTest), created, updated); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// copyKinesisFromCH: Kinesis integrations (the AWS keys are moved as they are, encrypted).
func copyKinesisFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "kinesis_integrations"); err != nil || !ok {
		return 0, err
	}
	if has, err := pgHasRows(ctx, tx, "kinesis_integrations"); err != nil || has {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT id, name, region, stream, access_key_enc, secret_key_enc, enabled, status, status_detail, last_test_at, created_at, updated_at
		FROM kinesis_integrations FINAL ORDER BY updated_at DESC`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n, seen := 0, map[string]bool{}
	for rows.Next() {
		var id, name, region, stream, ak, sk, status, detail string
		var enU uint8
		var lastTest, created, updated time.Time
		if err := rows.Scan(&id, &name, &region, &stream, &ak, &sk, &enU, &status, &detail, &lastTest, &created, &updated); err != nil {
			return n, fmt.Errorf("kinesis satırı okunamadı")
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO kinesis_integrations (id, name, region, stream, access_key_enc, secret_key_enc, enabled, status, status_detail,
			last_test_at, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT DO NOTHING`,
			id, name, region, stream, ak, sk, enU == 1, orStr(status, "unknown"), detail, nullTime(lastTest), created, updated); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// copySystemPoliciesFromCH: system policies (ids are kept; of old duplicate records under the same condition the first stays).
func copySystemPoliciesFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "system_policies"); err != nil || !ok {
		return 0, err
	}
	if has, err := pgHasRows(ctx, tx, "system_policies"); err != nil || has {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT toString(id), name, regex_pattern, policy_type, severity, field_mappings, created_at, updated_at
		FROM system_policies FINAL ORDER BY created_at`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, name, pattern, typ, sev, fm string
		var created, updated time.Time
		if err := rows.Scan(&id, &name, &pattern, &typ, &sev, &fm, &created, &updated); err != nil {
			return n, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO system_policies (id, name, regex_pattern, policy_type, severity, field_mappings, created_at, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`, id, name, pattern, typ, sev, orStr(fm, "{}"), created, updated)
		if err != nil {
			return n, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
	}
	return n, rows.Err()
}

// pgSettingAbsent says the key is not yet in system_settings (if it exists the transfer does not overwrite).
func pgSettingAbsent(ctx context.Context, tx *sql.Tx, key string) (bool, error) {
	var has bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM system_settings WHERE key = $1)`, key).Scan(&has)
	return !has, err
}

func putSetting(ctx context.Context, tx *sql.Tx, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO NOTHING`, key, string(b))
	return err
}

// copyFilebeatSettingFromCH: the last value of the Filebeat on/off switch.
func copyFilebeatSettingFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "filebeat_settings"); err != nil || !ok {
		return 0, err
	}
	if absent, err := pgSettingAbsent(ctx, tx, metadata.SettingFilebeatEnabled); err != nil || !absent {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT enabled FROM filebeat_settings ORDER BY updated_at DESC LIMIT 1`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, rows.Err()
	}
	var on uint8
	if err := rows.Scan(&on); err != nil {
		return 0, err
	}
	return 1, putSetting(ctx, tx, metadata.SettingFilebeatEnabled, on != 0)
}

// copyDisplaySettingsFromCH: the display time zone and benchmark target settings (qubesight_display_settings, the last value per key).
func copyDisplaySettingsFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "qubesight_display_settings"); err != nil || !ok {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT key, argMax(value, updated_at) FROM qubesight_display_settings GROUP BY key`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	bench := map[string]string{}
	zone := ""
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return 0, err
		}
		switch {
		case k == "time_zone":
			zone = v
		case strings.HasPrefix(k, "benchmark_"):
			bench[k] = v
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	if zone != "" {
		if absent, err := pgSettingAbsent(ctx, tx, settingDisplayTimeZone); err != nil {
			return 0, err
		} else if absent {
			if err := putSetting(ctx, tx, settingDisplayTimeZone, zone); err != nil {
				return 0, err
			}
			n++
		}
	}
	if len(bench) > 0 {
		if absent, err := pgSettingAbsent(ctx, tx, settingBenchmark); err != nil {
			return 0, err
		} else if absent {
			if err := putSetting(ctx, tx, settingBenchmark, bench); err != nil {
				return 0, err
			}
			n += len(bench)
		}
	}
	return n, nil
}

// chSelectList selects the requested columns; for a column that does not exist in an old install, the given default expression is used (column names are constants).
func chSelectList(ctx context.Context, ch driver.Conn, table string, cols [][2]string) (string, error) {
	rows, err := ch.Query(ctx, `SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ?`, table)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return "", err
		}
		have[n] = true
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	parts := make([]string, len(cols))
	for i, c := range cols {
		if have[c[0]] {
			parts[i] = c[0]
		} else {
			parts[i] = c[1] + " AS " + c[0]
		}
	}
	return strings.Join(parts, ", "), nil
}

// copyRestoreEnvsFromCH: Guardium archive environments (encrypted fields as they are).
func copyRestoreEnvsFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "guardium_restore_envs"); err != nil || !ok {
		return 0, err
	}
	if has, err := pgHasRows(ctx, tx, "guardium_restore_envs"); err != nil || has {
		return 0, err
	}
	cols, err := chSelectList(ctx, ch, "guardium_restore_envs", [][2]string{
		{"env_id", "''"}, {"name", "''"}, {"source_type", "'ssh'"}, {"archive_host", "''"}, {"archive_port", "toUInt16(22)"}, {"ssh_user", "''"},
		{"ssh_password_enc", "''"}, {"archive_path", "''"}, {"shared_secret_enc", "''"}, {"smb_share", "''"}, {"smb_domain", "''"},
		{"auto_restore_enabled", "toUInt8(0)"}, {"auto_restore_hour", "toUInt8(3)"}, {"last_auto_restore_date", "toDate(0)"}, {"linked_cm", "''"},
		{"shared_secrets_enc", "''"}, {"active_secret_enc", "''"}, {"archive_paths", "''"}, {"created_at", "now()"}, {"updated_at", "now()"},
	})
	if err != nil {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT `+cols+` FROM guardium_restore_envs FINAL`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, name, typ, host, user, pass, path, secret, share, domain, cm, secrets, active, paths string
		var port uint16
		var autoEn, hour uint8
		var last, created, updated time.Time
		if err := rows.Scan(&id, &name, &typ, &host, &port, &user, &pass, &path, &secret, &share, &domain, &autoEn, &hour, &last, &cm,
			&secrets, &active, &paths, &created, &updated); err != nil {
			return n, err
		}
		if id == "" {
			continue
		}
		if last.Year() < 1970 {
			last = time.Unix(0, 0).UTC()
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO guardium_restore_envs (env_id, name, source_type, archive_host, archive_port, ssh_user, ssh_password_enc,
			archive_path, shared_secret_enc, smb_share, smb_domain, auto_restore_enabled, auto_restore_hour, last_auto_restore_date, linked_cm,
			shared_secrets_enc, active_secret_enc, archive_paths, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20) ON CONFLICT (env_id) DO NOTHING`,
			id, name, typ, host, int(port), user, pass, path, secret, share, domain, autoEn != 0, int(hour), last.Format("2006-01-02"), cm,
			secrets, active, paths, created, updated); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// copySNMPCommunitiesFromCH: the per-device SNMP community (encrypted).
func copySNMPCommunitiesFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "guardium_snmp_device_communities"); err != nil || !ok {
		return 0, err
	}
	if has, err := pgHasRows(ctx, tx, "guardium_snmp_device_communities"); err != nil || has {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT cm_ip, ip, community_enc FROM guardium_snmp_device_communities FINAL`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var cm, ip, enc string
		if err := rows.Scan(&cm, &ip, &enc); err != nil {
			return n, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO guardium_snmp_device_communities (cm_ip, ip, community_enc) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, cm, ip, enc); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// copySNMPv3FromCH: the per-device SNMPv3 credentials (encrypted).
func copySNMPv3FromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "guardium_snmp_device_v3_credentials"); err != nil || !ok {
		return 0, err
	}
	if has, err := pgHasRows(ctx, tx, "guardium_snmp_device_v3_credentials"); err != nil || has {
		return 0, err
	}
	cols, err := chSelectList(ctx, ch, "guardium_snmp_device_v3_credentials", [][2]string{
		{"cm_ip", "''"}, {"ip", "''"}, {"user_name", "''"}, {"auth_proto", "'SHA'"}, {"auth_pass_enc", "''"}, {"priv_proto", "'AES'"}, {"priv_pass_enc", "''"}, {"state", "''"},
	})
	if err != nil {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT `+cols+` FROM guardium_snmp_device_v3_credentials FINAL`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var cm, ip, user, authProto, authEnc, privProto, privEnc, state string
		if err := rows.Scan(&cm, &ip, &user, &authProto, &authEnc, &privProto, &privEnc, &state); err != nil {
			return n, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO guardium_snmp_device_v3_credentials (cm_ip, ip, user_name, auth_proto, auth_pass_enc, priv_proto, priv_pass_enc, state)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`, cm, ip, user, authProto, authEnc, privProto, privEnc, state); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// copyReportParamsFromCH: the parameter values saved in reports (the last value per key).
func copyReportParamsFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "guardium_report_saved_params"); err != nil || !ok {
		return 0, err
	}
	if has, err := pgHasRows(ctx, tx, "guardium_report_saved_params"); err != nil || has {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT report_name, param_key, argMax(param_value, updated_at) FROM guardium_report_saved_params GROUP BY report_name, param_key`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var rep, k, v string
		if err := rows.Scan(&rep, &k, &v); err != nil {
			return n, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO guardium_report_saved_params (report_name, param_key, param_value) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, rep, k, v); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// copyCMSettingsFromCH: the old ClickHouse copy of the Central Manager settings. A CM not in PostgreSQL is added; for an existing one only the missing API fields
// (OAuth client secret, token type, API state, last check) are filled - the values in PostgreSQL are not overwritten.
func copyCMSettingsFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "guardium_settings"); err != nil || !ok {
		return 0, err
	}
	cols, err := chSelectList(ctx, ch, "guardium_settings", [][2]string{
		{"cm_ip", "''"}, {"name", "''"}, {"cli_username", "''"}, {"cli_password_enc", "''"}, {"status", "'not_configured'"}, {"status_detail", "''"},
		{"client_id", "'qubesight'"}, {"client_secret_enc", "''"}, {"api_token_enc", "''"}, {"api_token_type", "'Bearer'"}, {"api_status", "'not_configured'"},
		{"api_status_detail", "''"}, {"last_checked_at", "toDateTime(0)"},
	})
	if err != nil {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT `+cols+` FROM guardium_settings FINAL WHERE cm_ip != ''`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var ip, name, user, cliPass, status, detail, clientID, clientSecret, token, tokenType, apiStatus, apiDetail string
		var checked time.Time
		if err := rows.Scan(&ip, &name, &user, &cliPass, &status, &detail, &clientID, &clientSecret, &token, &tokenType, &apiStatus, &apiDetail, &checked); err != nil {
			return n, err
		}
		if name == "" {
			name = "CM-" + ip
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO guardium_cm_settings (cm_ip, name, cli_username, cli_password_enc, api_token_enc, status, status_detail, client_id,
			client_secret_enc, api_token_type, api_status, api_status_detail, last_checked_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (cm_ip) DO UPDATE SET
				client_secret_enc = CASE WHEN guardium_cm_settings.client_secret_enc = '' THEN EXCLUDED.client_secret_enc ELSE guardium_cm_settings.client_secret_enc END,
				api_token_type = CASE WHEN guardium_cm_settings.last_checked_at IS NULL THEN EXCLUDED.api_token_type ELSE guardium_cm_settings.api_token_type END,
				api_status = CASE WHEN guardium_cm_settings.last_checked_at IS NULL THEN EXCLUDED.api_status ELSE guardium_cm_settings.api_status END,
				api_status_detail = CASE WHEN guardium_cm_settings.last_checked_at IS NULL THEN EXCLUDED.api_status_detail ELSE guardium_cm_settings.api_status_detail END,
				last_checked_at = COALESCE(guardium_cm_settings.last_checked_at, EXCLUDED.last_checked_at)`,
			ip, name, user, cliPass, token, status, detail, clientID, clientSecret, tokenType, apiStatus, apiDetail, nullTime(checked))
		if err != nil {
			return n, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
	}
	return n, rows.Err()
}

// copySMTPSettingsFromCH: the old ClickHouse copy of the SMTP/SNMP alarm settings. If there is no record in PostgreSQL it is added as it is; if there is, only the
// 'applied' time (applied_at) written to ClickHouse is moved.
func copySMTPSettingsFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "guardium_smtp_settings"); err != nil || !ok {
		return 0, err
	}
	cols, err := chSelectList(ctx, ch, "guardium_smtp_settings", [][2]string{
		{"listen_host", "'0.0.0.0'"}, {"listen_port", "toUInt16(2525)"}, {"public_host", "''"}, {"alert_user", "''"}, {"alert_user_email", "''"},
		{"return_path", "''"}, {"message_template", "'LEEF'"}, {"starttls", "'NONE'"}, {"vector_addr", "''"}, {"applied_at", "toDateTime(0)"},
		{"snmp_community", "'qubesight'"}, {"snmp_port", "toUInt16(162)"}, {"mail_host", "''"}, {"mail_port", "toUInt16(0)"}, {"mail_username", "''"},
		{"mail_password_enc", "''"}, {"mail_from", "''"}, {"mail_starttls", "'NONE'"}, {"snmp_version", "'v3'"}, {"snmp_v3_user", "''"},
		{"snmp_v3_auth_proto", "'SHA'"}, {"snmp_v3_auth_password_enc", "''"}, {"snmp_v3_priv_proto", "'AES'"}, {"snmp_v3_priv_password_enc", "''"},
	})
	if err != nil {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT `+cols+` FROM guardium_smtp_settings FINAL WHERE id = 0`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, rows.Err()
	}
	var (
		listenHost, publicHost, alertUser, alertEmail, returnPath, tmpl, starttls, vectorAddr string
		community, mailHost, mailUser, mailPass, mailFrom, mailTLS                            string
		snmpVer, v3User, v3AuthProto, v3Auth, v3PrivProto, v3Priv                             string
		listenPort, snmpPort, mailPort                                                        uint16
		applied                                                                               time.Time
	)
	if err := rows.Scan(&listenHost, &listenPort, &publicHost, &alertUser, &alertEmail, &returnPath, &tmpl, &starttls, &vectorAddr, &applied,
		&community, &snmpPort, &mailHost, &mailPort, &mailUser, &mailPass, &mailFrom, &mailTLS,
		&snmpVer, &v3User, &v3AuthProto, &v3Auth, &v3PrivProto, &v3Priv); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO smtp_settings
		(id, listen_host, listen_port, public_host, alert_user, alert_user_email, return_path, message_template, starttls, vector_addr, applied_at, updated_at,
		 snmp_community, snmp_port, mail_host, mail_port, mail_username, mail_password_enc, mail_from, mail_starttls,
		 snmp_version, snmp_v3_user, snmp_v3_auth_proto, snmp_v3_auth_password_enc, snmp_v3_priv_proto, snmp_v3_priv_password_enc)
		VALUES (0, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NOW(), $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)
		ON CONFLICT (id) DO UPDATE SET applied_at = COALESCE(smtp_settings.applied_at, EXCLUDED.applied_at)`,
		listenHost, int(listenPort), publicHost, alertUser, alertEmail, returnPath, tmpl, starttls, vectorAddr, nullTime(applied),
		community, int(snmpPort), mailHost, int(mailPort), mailUser, mailPass, mailFrom, mailTLS,
		snmpVer, v3User, v3AuthProto, v3Auth, v3PrivProto, v3Priv)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// copyKinesisCheckpointsFromCH: Kinesis shard read positions (those with no record in PostgreSQL metadata_checkpoints). The stream name is taken from the integration record
// that was transferred to PostgreSQL earlier; a position with no integration is skipped.
func copyKinesisCheckpointsFromCH(ctx context.Context, ch driver.Conn, tx *sql.Tx) (int, error) {
	if ok, err := chTableExists(ctx, ch, "kinesis_shard_checkpoints"); err != nil || !ok {
		return 0, err
	}
	rows, err := ch.Query(ctx, `SELECT integration_id, shard_id, sequence_number FROM kinesis_shard_checkpoints FINAL WHERE sequence_number != ''`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var integ, shard, seq string
		if err := rows.Scan(&integ, &shard, &seq); err != nil {
			return n, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO metadata_checkpoints (source_id, stream_or_topic, partition_or_shard, sequence_number, consumer_id, updated_at)
			SELECT $1, k.stream, $2, $3, 'qubesight-kinesis-consumer', NOW() FROM kinesis_integrations k WHERE k.id = $1
			ON CONFLICT DO NOTHING`, integ, shard, seq)
		if err != nil {
			return n, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
	}
	return n, rows.Err()
}
