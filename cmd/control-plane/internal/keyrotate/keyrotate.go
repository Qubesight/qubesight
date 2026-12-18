// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package keyrotate changes the server key (GUARDIUM_SECRET_KEY): it opens every stored value sealed with this key using the old key and reseals it with the new
// key. Old installations (laboratory) ran with the publicly known development key in the code; production now rejects this key
// (secrets.ValidateProductionKey). Merely changing the key would make the stored passwords (LDAP, SMTP, Guardium, integrations...)
// undecryptable; this tool migrates them.
//
// Security principles:
//   - Scan first: every value must be decryptable with either the old or the new key. If even a single value cannot be decrypted nothing is written (an unknown key
//     or corrupt data: migrating may lose data).
//   - PostgreSQL in a single transaction; in ClickHouse every distinct encrypted value with ALTER ... UPDATE, waiting until it completes on all replicas.
//   - Re-runnable: a value that already opens with the new key stays as it is (an interrupted run continues where it left off).
//   - Must be run while the services (control-plane, worker) are stopped: some readers can swallow a decryption error and write an empty value.
//
// Out of scope: backup archives (.qsb) are encrypted with a key derived from this key if BACKUP_ENCRYPTION_KEY is absent; old archives do not open with the new key
// (they open with Legacy, see the backup key note). MFA recovery code digests cannot be rekeyed (there are no plain codes); if QUBESIGHT_MFA_KEY is defined
// MFA is independent of this key.
package keyrotate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/secrets"
)

// DevSecret is the development key in the code (the same as the secrets package).
const DevSecret = "qubesight-dev-guardium-secret"

// Key is exactly the same derivation as the product: sha256(value), no trimming.
func Key(secret string) []byte {
	if secret == "" {
		secret = DevSecret
	}
	s := sha256.Sum256([]byte(secret))
	return s[:]
}

// Location is where encrypted values live.
type Location struct {
	Store  string // pg | ch
	Table  string
	Column string
	JSON   []string // PG system_settings JSONB yolu (Key ile birlikte)
	Key    string   // system_settings.key
	Lines  bool     // the value is a line-by-line encrypted list (guardium_restore_envs.shared_secrets_enc)
	MFA    bool     // sealed with this key only if QUBESIGHT_MFA_KEY is absent
}

func (l Location) String() string {
	if l.Key != "" {
		return fmt.Sprintf("%s:%s[%s].%s", l.Store, l.Table, l.Key, strings.Join(l.JSON, "."))
	}
	return fmt.Sprintf("%s:%s.%s", l.Store, l.Table, l.Column)
}

// Locations, inventory (2026-10-20): all persistent values sealed with GUARDIUM_SECRET_KEY.
var Locations = []Location{
	{Store: "pg", Table: "guardium_cm_settings", Column: "cli_password_enc"},
	{Store: "pg", Table: "guardium_cm_settings", Column: "api_token_enc"},
	{Store: "pg", Table: "guardium_cm_settings", Column: "client_secret_enc"},
	{Store: "pg", Table: "smtp_settings", Column: "mail_password_enc"},
	{Store: "pg", Table: "smtp_settings", Column: "snmp_v3_auth_password_enc"},
	{Store: "pg", Table: "smtp_settings", Column: "snmp_v3_priv_password_enc"},
	{Store: "pg", Table: "notification_channels", Column: "secret_enc"},
	{Store: "pg", Table: "assurance_keys", Column: "private_enc"},
	{Store: "pg", Table: "scan_targets", Column: "password_enc"},
	{Store: "pg", Table: "auth_users", Column: "mfa_secret_enc", MFA: true},
	{Store: "pg", Table: "system_settings", Key: "ldap_config", JSON: []string{"bind_password_enc"}},
	{Store: "pg", Table: "system_settings", Key: "sso_config", JSON: []string{"client_secret_enc"}},
	{Store: "pg", Table: "system_settings", Key: "backup_config", JSON: []string{"s3", "secret_key_enc"}},
	{Store: "pg", Table: "system_settings", Key: "backup_config", JSON: []string{"sftp", "password_enc"}},
	{Store: "pg", Table: "system_settings", Key: "backup_config", JSON: []string{"sftp", "private_key_enc"}},
	{Store: "pg", Table: "backup_keys", Column: "key_enc"},
	{Store: "pg", Table: "system_settings", Key: "cluster_ssh", JSON: []string{"private_key_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "interserver_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "pg_superuser_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "pg_repl_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "pg_app_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"vip", "pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "etcd_root_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "etcd_patroni_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "patroni_rest_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"tls", "ca_key_enc"}},
	// Kafka SASL/SCRAM passwords (docs/KAFKA_AUTH.md; in a cluster without SASL the fields do not exist).
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "kafka_admin_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "kafka_worker_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "kafka_ingest_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cluster_spec", JSON: []string{"secrets", "kafka_filebeat_pass_enc"}},
	{Store: "pg", Table: "system_settings", Key: "cold_tier", JSON: []string{"secret_enc"}},
	// the private key of the cluster-wide GUI certificate (active + the previous one; api/tls_cluster.go)
	{Store: "pg", Table: "system_settings", Key: "gui_cluster_cert", JSON: []string{"key_enc"}},
	{Store: "pg", Table: "system_settings", Key: "gui_cluster_cert", JSON: []string{"previous", "key_enc"}},
	// the private key of the certificate request (CSR) pending in the cluster
	{Store: "pg", Table: "system_settings", Key: "gui_cluster_csr", JSON: []string{"key_enc"}},
	{Store: "pg", Table: "kinesis_integrations", Column: "access_key_enc"},
	{Store: "pg", Table: "kinesis_integrations", Column: "secret_key_enc"},
	{Store: "pg", Table: "cloudwatch_logs_integrations", Column: "access_key_enc"},
	{Store: "pg", Table: "cloudwatch_logs_integrations", Column: "secret_key_enc"},
	{Store: "pg", Table: "eventhub_integrations", Column: "conn_string_enc"},
	{Store: "pg", Table: "guardium_snmp_device_communities", Column: "community_enc"},
	{Store: "pg", Table: "guardium_snmp_device_v3_credentials", Column: "auth_pass_enc"},
	{Store: "pg", Table: "guardium_snmp_device_v3_credentials", Column: "priv_pass_enc"},
	{Store: "pg", Table: "guardium_restore_envs", Column: "ssh_password_enc"},
	{Store: "pg", Table: "guardium_restore_envs", Column: "shared_secret_enc"},
	{Store: "pg", Table: "guardium_restore_envs", Column: "shared_secrets_enc", Lines: true},
	{Store: "pg", Table: "guardium_restore_envs", Column: "active_secret_enc"},
}

// Options are the run options.
type Options struct {
	OldSecret string // if empty the development key
	NewSecret string
	DryRun    bool
	// IncludeMFA: the MFA secrets are sealed with this key (QUBESIGHT_MFA_KEY is undefined). The caller gives it according to the MFA key state.
	IncludeMFA bool
}

// Item, bir konumun sonucu.
type Item struct {
	Location  string `json:"location"`
	Values    int    `json:"values"`     // non-empty values
	Rotated   int    `json:"rotated"`    // opened with the old key and resealed with the new one (or to be resealed in a dry run)
	AlreadyOK int    `json:"already_ok"` // already opening with the new key
	Unknown   int    `json:"unknown"`    // opening with neither key
	Skipped   string `json:"skipped,omitempty"`
}

// Report is the run summary.
type Report struct {
	DryRun  bool   `json:"dry_run"`
	Items   []Item `json:"items"`
	Rotated int    `json:"rotated"`
	Unknown int    `json:"unknown"`
}

// ErrUnknown: some values open with neither key; nothing was written.
var ErrUnknown = errors.New("bazı şifreli değerler ne eski ne yeni anahtarla açılıyor; hiçbir şey değiştirilmedi")

// ValidateSecrets checks the key selection.
func ValidateSecrets(oldSecret, newSecret string) error {
	n := newSecret
	switch {
	case strings.TrimSpace(n) != n:
		return errors.New("yeni anahtarın başında/sonunda boşluk olmamalı (ürün kırpmadan türetir)")
	case len(n) < 32:
		return errors.New("yeni anahtar en az 32 karakter olmalı")
	case n == DevSecret:
		return errors.New("yeni anahtar geliştirme anahtarı olamaz")
	case n == oldSecret || (oldSecret == "" && n == DevSecret):
		return errors.New("yeni anahtar eskisiyle aynı")
	}
	return nil
}

type recrypter struct{ oldK, newK []byte }

// one processes a single encrypted value: ("", state) - state: "" empty, ok already new, rot rotated, bad does not open.
func (r recrypter) one(v string) (string, string) {
	if v == "" {
		return v, ""
	}
	if _, err := secrets.DecryptWith(r.newK, v); err == nil {
		return v, "ok"
	}
	plain, err := secrets.DecryptWith(r.oldK, v)
	if err != nil {
		return v, "bad"
	}
	out, err := secrets.EncryptWith(r.newK, plain)
	if err != nil {
		return v, "bad"
	}
	return out, "rot"
}

// value processes a cell, including a line list.
func (r recrypter) value(v string, lines bool) (string, string) {
	if !lines {
		return r.one(v)
	}
	parts := strings.Split(v, "\n")
	worst := ""
	for i, p := range parts {
		np, st := r.one(strings.TrimSpace(p))
		if strings.TrimSpace(p) == "" {
			continue
		}
		parts[i] = np
		switch {
		case st == "bad":
			worst = "bad"
		case st == "rot" && worst != "bad":
			worst = "rot"
		case st == "ok" && worst == "":
			worst = "ok"
		}
	}
	return strings.Join(parts, "\n"), worst
}

func tally(it *Item, st string) {
	switch st {
	case "ok":
		it.Values++
		it.AlreadyOK++
	case "rot":
		it.Values++
		it.Rotated++
	case "bad":
		it.Values++
		it.Unknown++
	}
}

// Run first scans all locations; if there is no unknown value and it is not a dry run it writes.
func Run(ctx context.Context, pg *sql.DB, ch driver.Conn, opt Options) (Report, error) {
	rep := Report{DryRun: opt.DryRun}
	if err := ValidateSecrets(opt.OldSecret, opt.NewSecret); err != nil {
		return rep, err
	}
	r := recrypter{oldK: Key(opt.OldSecret), newK: Key(opt.NewSecret)}
	locs := make([]Location, 0, len(Locations))
	for _, l := range Locations {
		if l.MFA && !opt.IncludeMFA {
			rep.Items = append(rep.Items, Item{Location: l.String(), Skipped: "QUBESIGHT_MFA_KEY tanımlı: MFA bu anahtardan bağımsız"})
			continue
		}
		locs = append(locs, l)
	}
	// 1) Tarama (yazmadan).
	idx := map[string]int{}
	for _, l := range locs {
		it := Item{Location: l.String()}
		var err error
		switch {
		case l.Store == "pg" && pg == nil, l.Store == "ch" && ch == nil:
			it.Skipped = "bağlantı yok"
		case l.Store == "pg":
			err = scanPG(ctx, pg, l, r, &it)
		default:
			err = scanCH(ctx, ch, l, r, &it)
		}
		if err != nil {
			return rep, fmt.Errorf("%s: %w", l, err)
		}
		idx[l.String()] = len(rep.Items)
		rep.Items = append(rep.Items, it)
		rep.Rotated += it.Rotated
		rep.Unknown += it.Unknown
	}
	if rep.Unknown > 0 {
		return rep, ErrUnknown
	}
	if opt.DryRun || rep.Rotated == 0 {
		return rep, nil
	}
	// 2) PostgreSQL: tek transaction.
	if pg != nil {
		tx, err := pg.BeginTx(ctx, nil)
		if err != nil {
			return rep, err
		}
		for _, l := range locs {
			if l.Store != "pg" || rep.Items[idx[l.String()]].Skipped != "" || rep.Items[idx[l.String()]].Rotated == 0 {
				continue
			}
			if err := writePG(ctx, tx, l, r); err != nil {
				_ = tx.Rollback()
				return rep, fmt.Errorf("%s: %w (PostgreSQL değişiklikleri geri alındı)", l, err)
			}
		}
		if err := tx.Commit(); err != nil {
			return rep, err
		}
	}
	// 3) ClickHouse: update per value (re-runnable).
	for _, l := range locs {
		if l.Store != "ch" || rep.Items[idx[l.String()]].Skipped != "" || rep.Items[idx[l.String()]].Rotated == 0 {
			continue
		}
		if err := writeCH(ctx, ch, l, r); err != nil {
			return rep, fmt.Errorf("%s: %w (PostgreSQL tamamlandı; aracı yeniden çalıştırın, kaldığı yerden sürer)", l, err)
		}
	}
	return rep, nil
}

func pgTableExists(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, table, column string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1 AND ($2 = '' OR column_name = $2)`, table, column).Scan(&n)
	return n > 0, err
}

func scanPG(ctx context.Context, db *sql.DB, l Location, r recrypter, it *Item) error {
	col := l.Column
	if l.Key != "" {
		col = "value"
	}
	ok, err := pgTableExists(ctx, db, l.Table, col)
	if err != nil {
		return err
	}
	if !ok {
		it.Skipped = "tablo/sütun yok"
		return nil
	}
	vals, err := pgValues(ctx, db, l)
	if err != nil {
		return err
	}
	for _, v := range vals {
		_, st := r.value(v, l.Lines)
		tally(it, st)
	}
	return nil
}

func pgValues(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, l Location) ([]string, error) {
	var q string
	var args []any
	if l.Key != "" {
		q, args = `SELECT COALESCE(value #>> $2::text[], '') FROM system_settings WHERE key = $1`, []any{l.Key, "{" + strings.Join(l.JSON, ",") + "}"}
	} else {
		q = fmt.Sprintf(`SELECT COALESCE(%s, '') FROM public.%s`, pqIdent(l.Column), pqIdent(l.Table))
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func writePG(ctx context.Context, tx *sql.Tx, l Location, r recrypter) error {
	if l.Key != "" {
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1 FOR UPDATE`, l.Key).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return err
		}
		m := doc
		for _, k := range l.JSON[:len(l.JSON)-1] {
			next, ok := m[k].(map[string]any)
			if !ok {
				return nil
			}
			m = next
		}
		last := l.JSON[len(l.JSON)-1]
		v, _ := m[last].(string)
		nv, st := r.value(v, l.Lines)
		if st != "rot" {
			return nil
		}
		m[last] = nv
		out, _ := json.Marshal(doc)
		_, err := tx.ExecContext(ctx, `UPDATE system_settings SET value = $2::jsonb, updated_at = NOW() WHERE key = $1`, l.Key, string(out))
		return err
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT ctid::text, %s FROM public.%s WHERE COALESCE(%s, '') <> '' FOR UPDATE`, pqIdent(l.Column), pqIdent(l.Table), pqIdent(l.Column)))
	if err != nil {
		return err
	}
	type upd struct{ ctid, v string }
	var ups []upd
	for rows.Next() {
		var ctid, v string
		if err := rows.Scan(&ctid, &v); err != nil {
			rows.Close()
			return err
		}
		if nv, st := r.value(v, l.Lines); st == "rot" {
			ups = append(ups, upd{ctid, nv})
		}
	}
	rows.Close()
	for _, u := range ups {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE public.%s SET %s = $1 WHERE ctid = $2::tid`, pqIdent(l.Table), pqIdent(l.Column)), u.v, u.ctid); err != nil {
			return err
		}
	}
	return nil
}

func pqIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func chIdent(s string) string {
	return "`" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "`", "``") + "`"
}

func chColumnExists(ctx context.Context, ch driver.Conn, table, column string) (bool, error) {
	var n uint64
	err := ch.QueryRow(ctx, `SELECT count() FROM system.columns WHERE database = currentDatabase() AND table = ? AND name = ?`, table, column).Scan(&n)
	return n > 0, err
}

// chDistinct returns the distinct non-empty values in the column (across all parts, without FINAL): old unmerged rows must also be migrated.
func chDistinct(ctx context.Context, ch driver.Conn, l Location) ([]string, error) {
	rows, err := ch.Query(ctx, fmt.Sprintf("SELECT DISTINCT toString(%s) FROM %s WHERE %s != ''", chIdent(l.Column), chIdent(l.Table), chIdent(l.Column)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	sort.Strings(out)
	return out, rows.Err()
}

func scanCH(ctx context.Context, ch driver.Conn, l Location, r recrypter, it *Item) error {
	ok, err := chColumnExists(ctx, ch, l.Table, l.Column)
	if err != nil {
		return err
	}
	if !ok {
		it.Skipped = "tablo/sütun yok"
		return nil
	}
	vals, err := chDistinct(ctx, ch, l)
	if err != nil {
		return err
	}
	for _, v := range vals {
		_, st := r.value(v, l.Lines)
		tally(it, st)
	}
	return nil
}

func writeCH(ctx context.Context, ch driver.Conn, l Location, r recrypter) error {
	vals, err := chDistinct(ctx, ch, l)
	if err != nil {
		return err
	}
	for _, v := range vals {
		nv, st := r.value(v, l.Lines)
		if st != "rot" {
			continue
		}
		// mutations_sync=2: wait until it completes on all replicas (cluster).
		if err := ch.Exec(ctx, fmt.Sprintf("ALTER TABLE %s UPDATE %s = ? WHERE %s = ? SETTINGS mutations_sync = 2", chIdent(l.Table), chIdent(l.Column), chIdent(l.Column)), nv, v); err != nil {
			return err
		}
	}
	return nil
}
