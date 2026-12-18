// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Archive environments and device SNMP identities are in PostgreSQL: the ClickHouse table of the old installation (including the first form without the new columns) is transferred once
// at startup; the screen API saves, updates (secrets are kept), deletes; SNMP identities go back and forth encrypted.
func TestRestoreEnvsAndSNMPLiveInPostgres(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	oldPass, _ := encryptPassword("eski-ssh")
	community, _ := encryptPassword("gizli-topluluk")
	for _, q := range []string{
		// The first form of init.sql: no source_type, linked_cm, shared_secrets_enc ...
		`CREATE TABLE guardium_restore_envs (env_id String, name String, archive_host String, archive_port UInt16 DEFAULT 22, ssh_user String DEFAULT 'root',
			ssh_password_enc String, archive_path String, shared_secret_enc String, created_at DateTime DEFAULT now(), updated_at DateTime DEFAULT now())
			ENGINE = ReplacingMergeTree(updated_at) ORDER BY env_id`,
		`CREATE TABLE guardium_snmp_device_communities (cm_ip String, ip String, community_enc String, updated_at DateTime64(3)) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (cm_ip, ip)`,
	} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Exec(ctx, `INSERT INTO guardium_restore_envs (env_id, name, archive_host, ssh_password_enc, archive_path, shared_secret_enc) VALUES ('env-1', 'Arşiv', '10.1.1.1', ?, '/arsiv', '')`, oldPass); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO guardium_snmp_device_communities VALUES ('10.0.0.1', '10.0.0.5', ?, now64(3))`, community); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)

	env, err := gm.getRestoreEnvByID(ctx, "env-1")
	if err != nil || env.ArchiveHost != "10.1.1.1" || env.ArchivePort != 22 || env.SourceType != "ssh" || !env.SSHPasswordSet || env.ArchivePath != "/arsiv" {
		t.Fatalf("eski biçimdeki ortam aktarılmalı: %+v %v", env, err)
	}
	if p, _ := decryptPassword(env.SSHPasswordEnc); p != "eski-ssh" {
		t.Fatalf("şifreli parola aynen aktarılmalı: %q", p)
	}
	if c, err := gm.getGuardiumSNMPCommunity(ctx, "10.0.0.1", "10.0.0.5"); err != nil || c != "gizli-topluluk" {
		t.Fatalf("SNMP community aktarılmalı: %q %v", c, err)
	}

	// SNMP: save -> read; the second save updates.
	if err := gm.saveGuardiumSNMPCommunity(ctx, "10.0.0.1", "10.0.0.5", "yeni-topluluk"); err != nil {
		t.Fatal(err)
	}
	if c, _ := gm.getGuardiumSNMPCommunity(ctx, "10.0.0.1", "10.0.0.5"); c != "yeni-topluluk" {
		t.Fatalf("community güncellenmeli: %q", c)
	}
	if v3, err := gm.getGuardiumSNMPv3Config(ctx, "10.0.0.1", "10.0.0.5"); err != nil || v3 != nil {
		t.Fatalf("kayıt yokken v3 boş dönmeli: %+v %v", v3, err)
	}
	if err := gm.saveGuardiumSNMPv3Config(ctx, "10.0.0.1", "10.0.0.5", &guardiumSNMPv3Config{Username: "qs", AuthProto: "SHA", AuthPass: "auth-12345", PrivProto: "AES", PrivPass: "priv-12345", State: "applied"}); err != nil {
		t.Fatal(err)
	}
	if v3, err := gm.getGuardiumSNMPv3Config(ctx, "10.0.0.1", "10.0.0.5"); err != nil || v3 == nil || v3.Username != "qs" || v3.AuthPass != "auth-12345" || v3.PrivPass != "priv-12345" {
		t.Fatalf("v3 kimliği gidip gelmeli: %+v %v", v3, err)
	}
	var raw string
	_ = pg.QueryRow(`SELECT auth_pass_enc FROM guardium_snmp_device_v3_credentials`).Scan(&raw)
	if raw == "" || raw == "auth-12345" {
		t.Fatal("v3 parolası şifreli saklanmalı")
	}

	// Screen API: new environment (local folder), update (secret kept), active secret, delete.
	post := func(body map[string]any) map[string]any {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		gm.RestoreEnvsHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/envs", bytes.NewReader(b)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	out := post(map[string]any{"name": "Yerel", "source_type": "local", "archive_paths": []string{"/data/a", "/data/b"}, "shared_secrets": []string{"s1", "s2"}})
	id, _ := out["env_id"].(string)
	created, err := gm.getRestoreEnvByID(ctx, id)
	if err != nil || created.SharedSecretCount != 2 || len(created.ArchivePaths) != 2 || created.SourceType != "local" {
		t.Fatalf("yeni ortam: %+v %v", created, err)
	}
	post(map[string]any{"env_id": id, "name": "Yerel-2", "source_type": "local", "archive_paths": []string{"/data/a"}})
	updated, _ := gm.getRestoreEnvByID(ctx, id)
	if updated.Name != "Yerel-2" || updated.SharedSecretCount != 2 || !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("güncelleme adı değiştirmeli, sırları ve oluşturma zamanını korumalı: %+v", updated)
	}
	gm.setRestoreActiveSecret(ctx, id, updated.secretList()[1])
	if e, _ := gm.getRestoreEnvByID(ctx, id); e.ActiveSecretEnc != updated.secretList()[1] {
		t.Fatal("etkin sır kaydedilmeli")
	}
	rec := httptest.NewRecorder()
	gm.RestoreEnvsHandler(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/guardium/restore/envs?env_id="+id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE %d: %s", rec.Code, rec.Body.String())
	}
	envs, _ := gm.getRestoreEnvs(ctx)
	if len(envs) != 1 || envs[0].EnvID != "env-1" {
		t.Fatalf("silinen ortam listede kalmamalı: %+v", envs)
	}
}

// Report parameters are in PostgreSQL: the latest values in ClickHouse are transferred; save updates, and when the report is deleted its parameters go too.
func TestReportSavedParamsLiveInPostgres(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	for _, q := range []string{
		`CREATE TABLE guardium_report_saved_params (report_name String, param_key String, param_value String DEFAULT '%', updated_at DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (report_name, param_key)`,
		`INSERT INTO guardium_report_saved_params VALUES ('Rapor A', 'QUERY_FROM_DATE', 'NOW -1 DAY', now() - 60), ('Rapor A', 'QUERY_FROM_DATE', 'NOW -7 DAY', now()), ('Rapor A', 'DBUser', 'app', now())`,
	} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	gm.MigrateConfigFromClickHouse(ctx)
	params, err := gm.getReportParams(ctx, "Rapor A")
	if err != nil || len(params) != 2 || params[0].Key != "DBUser" || params[1].Value != "NOW -7 DAY" {
		t.Fatalf("son değerler aktarılmalı: %+v %v", params, err)
	}
	if err := gm.saveReportParam(ctx, "Rapor A", "DBUser", "batch"); err != nil {
		t.Fatal(err)
	}
	all, _ := gm.getAllReportsSavedParams(ctx)
	if len(all["Rapor A"]) != 2 || all["Rapor A"][0].Value != "batch" {
		t.Fatalf("kayıt güncellemeli: %+v", all)
	}
	if err := deleteReportParams(ctx, pg, "rapor a"); err != nil {
		t.Fatal(err)
	}
	if params, _ := gm.getReportParams(ctx, "Rapor A"); len(params) != 0 {
		t.Fatalf("rapor silinince parametreleri de silinmeli: %+v", params)
	}
}
