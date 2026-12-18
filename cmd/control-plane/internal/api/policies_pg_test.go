// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// System policies in PostgreSQL: creation, rejection of a second rule with the same condition (409), update and delete by id; the old rules in
// ClickHouse are migrated once with their ids.
func TestSystemPoliciesInPostgres(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	pm := NewPolicyManager(&db.ClickHouseRepo{Conn: conn})
	pm.SetMetadataDB(gm.MetadataDB)
	do := func(method, url, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		pm.PoliciesHandler(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rec
	}
	alert := `{"name":"büyük silme","regex_pattern":"{\"verb\":\"DELETE\"}","policy_type":"DB_ALERT","severity":"High"}`
	if rec := do(http.MethodPost, "/api/v1/system/policies", alert); rec.Code != http.StatusCreated {
		t.Fatalf("oluşturma: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/v1/system/policies", alert); rec.Code != http.StatusConflict {
		t.Fatalf("aynı koşul reddedilmeli: %d %s", rec.Code, rec.Body.String())
	}
	var list []db.SystemPolicy
	_ = json.Unmarshal(do(http.MethodGet, "/api/v1/system/policies", "").Body.Bytes(), &list)
	if len(list) != 1 || list[0].ID == "" || list[0].PolicyType != "DB_ALERT" {
		t.Fatalf("liste: %+v", list)
	}
	upd := `{"id":"` + list[0].ID + `","name":"yeni ad","regex_pattern":"{\"verb\":\"DROP\"}","policy_type":"DB_ALERT","severity":"Critical"}`
	if rec := do(http.MethodPut, "/api/v1/system/policies", upd); rec.Code != http.StatusOK {
		t.Fatalf("güncelleme: %d %s", rec.Code, rec.Body.String())
	}
	var name, sev string
	_ = pg.QueryRow(`SELECT name, severity FROM system_policies`).Scan(&name, &sev)
	if name != "yeni ad" || sev != "Critical" {
		t.Fatalf("güncellenen değerler: %s %s", name, sev)
	}
	if rec := do(http.MethodDelete, "/api/v1/system/policies?id="+list[0].ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("silme: %d", rec.Code)
	}
	var n int
	_ = pg.QueryRow(`SELECT count(*) FROM system_policies`).Scan(&n)
	if n != 0 {
		t.Fatalf("silinmeli: %d", n)
	}

	// Migration: comes with the rule id in ClickHouse.
	ctx := context.Background()
	if err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS system_policies (id UUID DEFAULT generateUUIDv4(), name String, regex_pattern String, policy_type String,
		severity String, field_mappings String DEFAULT '{}', created_at DateTime DEFAULT now(), updated_at DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated_at) ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if err := conn.Exec(ctx, `INSERT INTO system_policies (id, name, regex_pattern, policy_type, severity) VALUES (?, 'eski', ?, 'IGNORE', 'Info')`, id, "EXACT:"+id); err != nil {
		t.Fatal(err)
	}
	gm.MigrateConfigFromClickHouse(ctx)
	var got string
	if err := pg.QueryRow(`SELECT name FROM system_policies WHERE id::text = $1`, id).Scan(&got); err != nil || got != "eski" {
		t.Fatalf("kural kimliğiyle aktarılmalı: %q %v", got, err)
	}
	_ = conn.Exec(ctx, `ALTER TABLE system_policies DELETE WHERE id = ? SETTINGS mutations_sync = 1`, id)
}
