// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
)

// The "health_masking" alert kind is evaluated in every build (an unlicensed official build runs it; so does the source build): it reads the drift
// findings of masking rules and the unmasked-access events of an earlier Enterprise period, and - the part that needs no masking rule at all - the
// activity log for statements that remove or change a mask (OSS phase B round 4, row 10).

// ---- alarm type health_masking ----
//
// check=drift      : rules in drift (removed / target_missing) - state-based: stays open until the rule is fixed or reverted.
// check=exemption  : a new unmasked-view permission within the last window_hours (masking_events action=exemption).
// check=live       : a command that changes masking in the activity logs within the last window_minutes (DROP MASKED, GRANT UNMASK, DBMS_REDACT.DROP/ALTER_POLICY,
//                    EXEMPT REDACTION POLICY, SECURITY LABEL FOR anon ... IS NULL, DROP VIEW ..._masked) - without waiting for the periodic read.

// maskLivePatterns, live change patterns (lowercase, positionCaseInsensitive on sql_query).
var maskLivePatterns = []string{"drop masked", "grant unmask", "dbms_redact.drop_policy", "dbms_redact.alter_policy", "exempt redaction policy",
	"security label for anon", "_masked"}

func evalHealthMasking(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	switch pStr(ec.Rule.Params, "check", "drift") {
	case "exemption":
		return evalMaskingExemption(ctx, e, pInt(ec.Rule.Params, "window_hours", 24))
	case "live":
		return evalMaskingLive(ctx, e, pInt(ec.Rule.Params, "window_minutes", 10))
	}
	return evalMaskingDrift(ctx, e)
}

func evalMaskingDrift(ctx context.Context, e *AlertEngine) (evalResult, error) {
	db := e.pg()
	if db == nil {
		return stateful(nil), nil
	}
	rows, err := db.QueryContext(ctx, `SELECT r.id, COALESCE(NULLIF(t.display_name,''), t.host), r.engine, r.db_name, r.schema_name, r.table_name, r.column_name, r.last_error
		FROM masking_rules r JOIN scan_targets t ON t.id = r.target_id WHERE r.status = 'drift' ORDER BY r.updated_at DESC LIMIT 200`)
	if err != nil {
		return stateful(nil), nil // no table (before migration) or a temporary error: do not raise an alarm
	}
	defer rows.Close()
	var ms []Match
	for rows.Next() {
		var id int64
		var target, engine, dbn, schema, table, col, why string
		if rows.Scan(&id, &target, &engine, &dbn, &schema, &table, &col, &why) != nil {
			continue
		}
		obj := strings.Trim(dbn+"."+schema+"."+table+"."+col, ".")
		ms = append(ms, Match{Fingerprint: "masking|drift|" + strconv.FormatInt(id, 10),
			Title:     fmt.Sprintf("Maske kaldırılmış ya da değiştirilmiş: %s (%s)", obj, target),
			TitleEN:   fmt.Sprintf("Mask removed or changed: %s (%s)", obj, target),
			Summary:   fmt.Sprintf("QubeSight'ın uyguladığı maske veritabanı kataloğunda bulunamadı (%s). Biri maskeyi kaldırmış ya da sütun değişmiş olabilir.", why),
			SummaryEN: "A mask applied by QubeSight is no longer in the database catalog. Someone may have removed it or the column changed.",
			Count:     1,
			Evidence:  map[string]any{"rule_id": id, "engine": engine, "object": obj, "reason": why},
			Fields:    []notify.Field{{Name: "Hedef", NameEN: "Target", Value: target}, {Name: "Sütun", NameEN: "Column", Value: obj}, {Name: "Neden", NameEN: "Reason", Value: why}}})
	}
	return stateful(ms), nil
}

func evalMaskingExemption(ctx context.Context, e *AlertEngine, hours int) (evalResult, error) {
	db := e.pg()
	if db == nil {
		return stateful(nil), nil
	}
	rows, err := db.QueryContext(ctx, `SELECT ev.id, ev.target_id, COALESCE(NULLIF(t.display_name,''), t.host, ev.target_id), ev.details->>'principal', ev.details->>'kind', ev.details->>'scope', ev.details->>'object', ev.created_at
		FROM masking_events ev LEFT JOIN scan_targets t ON t.id = ev.target_id
		WHERE ev.action = 'exemption' AND ev.created_at > NOW() - make_interval(hours => $1) ORDER BY ev.created_at DESC LIMIT 100`, hours)
	if err != nil {
		return stateful(nil), nil
	}
	defer rows.Close()
	var ms []Match
	for rows.Next() {
		var id int64
		var tid, target string
		var principal, kind, scope, obj *string
		var at time.Time
		if rows.Scan(&id, &tid, &target, &principal, &kind, &scope, &obj, &at) != nil {
			continue
		}
		p, k, s, o := deref(principal), deref(kind), deref(scope), deref(obj)
		ms = append(ms, Match{Fingerprint: "masking|exemption|" + tid + "|" + p + "|" + k + "|" + o,
			Title:     fmt.Sprintf("Yeni maskesiz görme yetkisi: %s (%s)", p, target),
			TitleEN:   fmt.Sprintf("New unmasked-access grant: %s (%s)", p, target),
			Summary:   fmt.Sprintf("%s artık maskeli sütunları maskesiz görebilir (%s, kapsam %s %s).", p, k, s, o),
			SummaryEN: fmt.Sprintf("%s can now see masked columns unmasked (%s, scope %s %s).", p, k, s, o),
			Count:     1,
			Evidence:  map[string]any{"principal": p, "kind": k, "scope": s, "object": o, "at": at},
			Fields:    []notify.Field{{Name: "Hedef", NameEN: "Target", Value: target}, {Name: "Kullanıcı/rol", NameEN: "User/role", Value: p}, {Name: "Yetki", NameEN: "Privilege", Value: k}, {Name: "Kapsam", NameEN: "Scope", Value: strings.TrimSpace(s + " " + o)}}})
	}
	return stateful(ms), nil
}

func evalMaskingLive(ctx context.Context, e *AlertEngine, minutes int) (evalResult, error) {
	if e.gm == nil || e.gm.Repo == nil || e.gm.Repo.Conn == nil {
		return stateful(nil), nil
	}
	var conds []string
	for _, p := range maskLivePatterns {
		conds = append(conds, fmt.Sprintf("positionCaseInsensitive(sql_query, '%s') > 0", strings.ReplaceAll(p, "'", "")))
	}
	q := fmt.Sprintf(`SELECT log_id, toString(sql_timestamp), db_user, server_ip, db_name, substring(sql_query, 1, 300)
		FROM global_db_activity_logs WHERE received_at > now() - toIntervalMinute(%d) AND (%s)
		AND (positionCaseInsensitive(sql_query, 'masked') > 0 OR positionCaseInsensitive(sql_query, 'redact') > 0 OR positionCaseInsensitive(sql_query, 'anon') > 0)
		ORDER BY sql_timestamp DESC LIMIT 50`, minutes, strings.Join(conds, " OR "))
	rows, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return stateful(nil), nil
	}
	defer rows.Close()
	var ms []Match
	for rows.Next() {
		var id, at, user, server, dbn, sqlText string
		if rows.Scan(&id, &at, &user, &server, &dbn, &sqlText) != nil {
			continue
		}
		ms = append(ms, Match{Fingerprint: "masking|live|" + id,
			Title:     fmt.Sprintf("Maskeleme değiştiren komut: %s @ %s", user, server),
			TitleEN:   fmt.Sprintf("Masking-changing statement: %s @ %s", user, server),
			Summary:   "Veritabanında maskeyi kaldıran, değiştiren ya da maskesiz görme yetkisi veren bir komut çalıştı.",
			SummaryEN: "A statement that removes or changes a mask, or grants unmasked access, ran on the database.",
			Count:     1,
			Evidence:  map[string]any{"log_id": id, "at": at, "db_user": user, "db": dbn, "sql": sqlText},
			Fields:    []notify.Field{{Name: "Kullanıcı", NameEN: "User", Value: user}, {Name: "Sunucu", NameEN: "Server", Value: server}, {Name: "Veritabanı", NameEN: "Database", Value: dbn}, {Name: "SQL", NameEN: "SQL", Value: sqlText}}})
	}
	return stateful(ms), nil
}
