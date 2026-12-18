// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/notify"
)

// Security detection alarm kind (security_detection): the pattern detections of the Security dashboard (SQL injection, data/schema tampering, malicious stored
// procedure, privilege escalation) as an alarm rule. The condition is the same definition as on the dashboard (analytics_security.go securityDetectors): the count on screen,
// the event list and the alarm see the same rows. 2.0.95 lab finding: SQL injection was visible on the dashboard but there was no alarm rule.
//
// Parameters: detector (the detection key; "sqli_any" = any of the five SQL injection detections), threshold (at least this many
// events in the window; 1 = every event), window_minutes (the threshold window), group_by (user_ip | user | ip), followed_by ("tampering": if the same user + client
// also did data/schema tampering within follow_minutes - a correlation rule), exclude_users_regex, max_event_age_hours, include_restored.

// alertDetectionKeys are the pattern detections selectable in an alarm rule (behaviour detections - brute force, DoS, data leak - are in their own
// kinds or only on the dashboard; the XSS decision is not here because it depends on the libinjection table).
var alertDetectionKeys = []string{"sqli_any", "sqli_probing", "sqli_exploitation", "sqli_data", "sqli_command", "sqli_side_channel",
	"data_tampering", "schema_tampering", "malicious_proc", "priv_esc"}

var sqliDetectorKeys = []string{"sqli_probing", "sqli_exploitation", "sqli_data", "sqli_command", "sqli_side_channel"}

// detectionPred is the row condition of a detection (the arguments are appended to q; in the order in the text).
func detectionPred(q *secQB, key string) (string, bool) {
	var keys []string
	switch key {
	case "sqli_any":
		keys = sqliDetectorKeys
	case "tampering":
		keys = []string{"data_tampering", "schema_tampering"}
	default:
		if !containsStr(alertDetectionKeys, key) {
			return "", false
		}
		keys = []string{key}
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		d := secDetectorByKey(k)
		if d == nil {
			return "", false
		}
		parts = append(parts, "("+d.pred(q, "1 = 1")+")")
	}
	return "(" + strings.Join(parts, " OR ") + ")", true
}

func detectionLabel(key string) (string, string) {
	if key == "sqli_any" {
		return "SQL enjeksiyonu", "SQL injection"
	}
	if key == "tampering" {
		return "veri/şema kurcalama", "data/schema tampering"
	}
	if d := secDetectorByKey(key); d != nil {
		return d.Label, d.Label
	}
	return key, key
}

func evalSecurityDetection(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	p := ec.Rule.Params
	if pInt(p, "threshold", 1) > 1 || pStr(p, "followed_by", "") != "" {
		minutes := pInt(p, "window_minutes", 10)
		if pStr(p, "followed_by", "") != "" {
			minutes = max(minutes, pInt(p, "follow_minutes", 10)+5)
		}
		return e.securityDetectionOver(ctx, ec.Rule, lookbackRel(minutes, maxAge(p), includeRestored(p)), ec.Hi, 0, fmt.Sprintf("sql_timestamp > now() - toIntervalHour(%d)", maxAge(p)+1))
	}
	return e.securityDetectionOver(ctx, ec.Rule, relFor(ec), ec.Hi, 0, "")
}

// securityDetectionOver evaluates the rule over rel. bucket > 0 (backtest): the threshold windows are split into time slices.
// sScope: the time condition in which earlier SQL injection events are searched for in the correlation.
func (e *AlertEngine) securityDetectionOver(ctx context.Context, rule AlertRule, rel evRel, wm int64, bucket int, sScope string) (evalResult, error) {
	p := rule.Params
	key := pStr(p, "detector", "")
	threshold := max(1, pInt(p, "threshold", 1))
	sysRE := pStr(p, "exclude_users_regex", secSystemRE)
	var q secQB
	pred, ok := detectionPred(&q, key)
	if !ok {
		return evalResult{}, fmt.Errorf("security_detection: bilinmeyen tespit %q", key)
	}
	groupCols := map[string]string{"user_ip": "db_user, client_ip", "user": "db_user", "ip": "client_ip"}[pStr(p, "group_by", "user_ip")]
	if groupCols == "" {
		groupCols = "db_user, client_ip"
	}
	bucketCol, bucketGroup := "", ""
	if bucket > 0 {
		bucketCol = fmt.Sprintf(", toStartOfInterval(sql_timestamp, INTERVAL %d MINUTE) AS bkt", bucket)
		bucketGroup = ", bkt"
	}
	follow := pStr(p, "followed_by", "")
	var sqlText string
	if follow == "" {
		sqlText = `SELECT ` + groupCols + `, count(), toString(min(sql_timestamp)), toString(max(sql_timestamp)), any(substring(sql_query, 1, ` + strconv.Itoa(alertSQLMaxChars) + `)),
			groupUniqArray(3)(db_user), groupUniqArray(3)(client_ip), groupUniqArray(3)(asset), '' FROM (SELECT db_user, client_ip, sql_timestamp, sql_query, ` + assetExpr + ` AS asset` + bucketCol + `
			FROM ` + rel.from + ` AND ` + pred + ` AND ` + notSystemUser(sysRE) + `) GROUP BY ` + groupCols + bucketGroup + ` HAVING count() >= ` + strconv.Itoa(threshold) + ` ORDER BY count() DESC LIMIT 2000`
	} else {
		if follow != "tampering" {
			return evalResult{}, fmt.Errorf("security_detection: bilinmeyen followed_by %q", follow)
		}
		// First the tampering (t), then the same user + client's detection events within the previous follow_minutes (s). The argument order is the text order.
		var q2 secQB
		tPred, _ := detectionPred(&q2, "tampering")
		sPred, _ := detectionPred(&q2, key)
		q = q2
		fm := max(1, pInt(p, "follow_minutes", 10))
		if sScope == "" {
			sScope = fmt.Sprintf("sql_timestamp > now() - toIntervalHour(%d)", maxAge(p)+1)
		}
		sqlText = `SELECT t.db_user, t.client_ip, count(), toString(min(t.sql_timestamp)), toString(max(t.sql_timestamp)), any(t.sq), [any(t.db_user)], [any(t.client_ip)], groupUniqArray(3)(t.asset), any(s.ssq)
			FROM (SELECT db_user, client_ip, sql_timestamp, substring(sql_query, 1, ` + strconv.Itoa(alertSQLMaxChars) + `) AS sq, ` + assetExpr + ` AS asset FROM ` + rel.from + ` AND ` + tPred + ` AND ` + notSystemUser(sysRE) + `) AS t
			INNER JOIN (SELECT db_user, client_ip, sql_timestamp AS sts, substring(sql_query, 1, ` + strconv.Itoa(alertSQLMaxChars) + `) AS ssq FROM global_db_activity_logs WHERE ` + sScope + ` AND ` + sPred + `) AS s
			ON t.db_user = s.db_user AND t.client_ip = s.client_ip
			WHERE s.sts <= t.sql_timestamp AND s.sts >= t.sql_timestamp - toIntervalMinute(` + strconv.Itoa(fm) + `)
			GROUP BY t.db_user, t.client_ip ORDER BY count() DESC LIMIT 2000`
		groupCols = "db_user, client_ip"
	}
	rows, err := e.gm.Repo.Conn.Query(ctx, sqlText, q.args...)
	if err != nil {
		return evalResult{}, fmt.Errorf("security_detection: %w", err)
	}
	defer rows.Close()
	labTR, labEN := detectionLabel(key)
	nCols := len(strings.Split(groupCols, ","))
	var res evalResult
	for rows.Next() {
		var g1, g2, first, last, sample, prior string
		var n uint64
		var users, ips, assets []string
		dest := []any{&g1}
		if nCols == 2 {
			dest = append(dest, &g2)
		}
		dest = append(dest, &n, &first, &last, &sample, &users, &ips, &assets, &prior)
		if err := rows.Scan(dest...); err != nil {
			return evalResult{}, err
		}
		user, ip := strings.Join(users, ", "), strings.Join(ips, ", ")
		switch groupCols {
		case "db_user, client_ip":
			user, ip = g1, g2
		case "db_user":
			user = g1
		case "client_ip":
			ip = g1
		}
		if user == "" {
			user = "(bilinmeyen)"
		}
		asset := strings.Join(assets, ", ")
		firstTR, lastTR := humantime.Stamp(first, "tr"), humantime.Stamp(last, "tr")
		firstEN, lastEN := humantime.Stamp(first, "en"), humantime.Stamp(last, "en")
		m := Match{
			Fingerprint: "security_detection|" + key + "|" + follow + "|" + g1 + "|" + g2,
			Title:       fmt.Sprintf("%s: %s ← %s", labTR, user, ip),
			Summary:     fmt.Sprintf("%s kullanıcısı %s adresinden %s üzerinde %d %s olayı (%s → %s).", user, ip, asset, n, labTR, firstTR, lastTR),
			TitleEN:     fmt.Sprintf("%s: %s ← %s", labEN, userEN(user), ip),
			SummaryEN:   fmt.Sprintf("%s by user %s from %s on %s (%s → %s).", enCount(n, labEN+" event", labEN+" events"), userEN(user), ip, asset, firstEN, lastEN),
			Count:       int64(n),
			Evidence:    map[string]any{"detector": key, "user": user, "client_ip": ip, "assets": assets, "events": n, "first_seen": first, "last_seen": last, "sample_sql": sample},
			Fields: []notify.Field{{Name: "Tespit", Value: labTR}, {Name: "Kullanıcı", Value: user}, {Name: "İstemci IP", Value: ip}, {Name: "Varlık", Value: asset},
				{Name: "Olay", Value: strconv.FormatUint(n, 10)}, {Name: "İlk/Son", NameEN: "First/last", Value: firstTR + " → " + lastTR, ValueEN: firstEN + " → " + lastEN}},
			RawSQL: sample,
		}
		if follow != "" {
			m.Title = fmt.Sprintf("SQL enjeksiyonu ardından kurcalama: %s ← %s", user, ip)
			m.TitleEN = fmt.Sprintf("SQL injection followed by tampering: %s ← %s", userEN(user), ip)
			m.Summary = fmt.Sprintf("%s kullanıcısı %s adresinden %s tespitinden sonra %d dakika içinde %d veri/şema kurcalama komutu çalıştırdı (%s → %s).", user, ip, labTR, pInt(p, "follow_minutes", 10), n, firstTR, lastTR)
			m.SummaryEN = fmt.Sprintf("User %s from %s ran %s within %d minutes after %s (%s → %s).", userEN(user), ip, enCount(n, "data/schema tampering statement", "data/schema tampering statements"), pInt(p, "follow_minutes", 10), labEN, firstEN, lastEN)
			m.Evidence["followed_by"] = "tampering"
			m.Evidence["prior_sql"] = prior
			m.Fields = append(m.Fields, notify.Field{Name: "Önceki SQL", NameEN: "Previous SQL", Value: prior})
		}
		res.Matches = append(res.Matches, m)
	}
	res.NewWatermark = wm
	return res, rows.Err()
}
