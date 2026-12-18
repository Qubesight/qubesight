// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Sensitive data read alarm (2.0.139, assurance chain; docs/REMAINING_IDEAS_GAP_2.0.139.md): produces an alarm when a mapped REAL person (not an application/service account)
// reads an object marked sensitive at medium level or above, above a small threshold within the window. Mass read (mass_read)
// catches thousands of reads; this catches such individual personal reads and the person can be asked through the intent e-mail (alert_intent).
//
// Noise protections:
//   - fingerprint person + server + object + UTC day: at most one alarm per day for the same person and the same object (the open alarm counter is updated);
//   - a daily alarm cap per rule (max_alerts_per_day); once exceeded no new fingerprint is opened, open ones are updated;
//   - accounts marked as service/application accounts in the account directory never produce alarms; while persons_only is on (default) only accounts
//     mapped to a person in the directory produce alarms;
//   - the DB user (+ client IP) of a bucket approved and applied (or active) in the Guardium ignore flow does not produce an alarm;
//   - the built-in system account list (exclude_users_regex) and the event age / archive row rules are the same as for the other sensitive types.

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/directory"
	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/sensitive"
)

const (
	sensitiveReadKind            = "sensitive_read"
	sensitiveReadDefThreshold    = 3
	sensitiveReadDefWindow       = 60
	sensitiveReadDefDayCap       = 50
	sensitiveReadMaxDayCap       = 10000
	sensitiveReadDefaultMinLevel = sensitive.LevelMedium
)

// sensitiveReadInner: the form of objectOpInner that also carries the ingest time (for the question "is there a new read in this round" within the window).
func sensitiveReadInner(rel evRel) string {
	return `SELECT db_name, db_user, client_ip, sql_query, sql_timestamp, received_at, event_count, ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine,
		` + opClassExpr("v") + ` AS op, ` + canonObjsJoin("engine", "objs") + ` AS obj
		FROM (SELECT *, ` + opVerbExprNow() + ` AS v, ` + objectsListExpr + ` AS objs FROM ` + rel.from + ` AND request_type IN ('DB_SQL','DB_ACCESS') AND objects != '')`
}

// evalSensitiveRead is the live evaluation: the person + object that exceeded the threshold within the last window_minutes and has a new read in this round (after the cursor).
func evalSensitiveRead(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	p := ec.Rule.Params
	minutes := pInt(p, "window_minutes", sensitiveReadDefWindow)
	fresh := fmt.Sprintf("toUnixTimestamp64Milli(received_at) > %d AND toUnixTimestamp64Milli(received_at) <= %d", ec.Lo, ec.Hi)
	return e.sensitiveReadOver(ctx, ec.Rule, lookbackRel(minutes, maxAge(p), includeRestored(p)), fresh, ec.Hi, true)
}

// sensitiveReadOver: the reads over rel. fresh: the "new read" condition ("1 = 1" in the retrospective trial and in the synthetic event). live: the rule
// is saved and the daily cap / same-day repeat check is done from the alarm table (not done in the preview).
func (e *AlertEngine) sensitiveReadOver(ctx context.Context, rule AlertRule, rel evRel, fresh string, wm int64, live bool) (evalResult, error) {
	p := rule.Params
	threshold := pInt(p, "threshold", sensitiveReadDefThreshold)
	minutes := pInt(p, "window_minutes", sensitiveReadDefWindow)
	sysRE := pStr(p, "exclude_users_regex", secSystemRE)
	scope := sensitiveScope(withDefaultMinLevel(p, sensitiveReadDefaultMinLevel))
	q := `SELECT db_user, db_name, obj, asset, any(engine), sum(event_count) AS execs, sumIf(event_count, ` + fresh + `) AS fresh_n,
		toString(min(sql_timestamp)), toString(max(sql_timestamp)), any(substring(sql_query, 1, ` + strconv.Itoa(alertSQLMaxChars) + `)), groupUniqArray(3)(client_ip)
		FROM (` + sensitiveReadInner(rel) + `) WHERE op = 'SELECT' AND ` + scope + ` AND ` + notSystemUser(sysRE) + `
		GROUP BY db_user, db_name, obj, asset HAVING execs >= ` + strconv.Itoa(threshold) + ` AND fresh_n > 0 ORDER BY execs DESC LIMIT 2000`
	rows, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return evalResult{}, fmt.Errorf("sensitive_read: %w", err)
	}
	type cand struct {
		user, dbn, obj, asset, engine, first, last, sqlText string
		execs                                               uint64
		ips                                                 []string
	}
	var cands []cand
	for rows.Next() {
		var c cand
		var freshN uint64
		if err := rows.Scan(&c.user, &c.dbn, &c.obj, &c.asset, &c.engine, &c.execs, &freshN, &c.first, &c.last, &c.sqlText, &c.ips); err != nil {
			rows.Close()
			return evalResult{}, err
		}
		if strings.TrimSpace(c.user) == "" {
			continue // a read without a person: nobody to ask
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return evalResult{}, err
	}
	res := evalResult{NewWatermark: wm}
	if len(cands) == 0 {
		return res, nil
	}
	// Person or application account? The account directory (single read) - the same resolver as the intent e-mail and the person ticket.
	qs := make([]directory.Query, len(cands))
	for i, c := range cands {
		qs[i] = directory.Query{DBUser: c.user, Server: c.asset, DBType: strings.ToLower(c.engine)}
	}
	var dir []directory.Result
	if e.assurance != nil && e.assurance.Directory != nil {
		if rs, derr := e.assurance.DirectoryResolver().ResolveMany(ctx, qs); derr == nil {
			dir = rs
		}
	}
	personsOnly := pBool(p, "persons_only", true)
	ignored := e.ignoredReadTuples(ctx)
	day := time.Now().UTC().Format("2006-01-02")
	today, capLeft := map[string]string{}, -1
	if live {
		today = e.alertsToday(ctx, rule.ID)
		capLeft = pInt(p, "max_alerts_per_day", sensitiveReadDefDayCap) - len(today)
	}
	for i, c := range cands {
		var r directory.Result
		if i < len(dir) {
			r = dir[i]
		}
		if r.Reason == directory.ReasonService || r.Kind == directory.KindService {
			continue // application/service account (account directory; "mark as application account" also writes here)
		}
		isPerson := r.Found || r.Reason == directory.ReasonNoMail
		if personsOnly && !isPerson {
			continue
		}
		if ignoredRead(ignored, c.user, c.ips) {
			continue
		}
		display := c.obj
		if c.dbn != "" {
			display = c.dbn + "." + c.obj
		}
		fp := trunc("sensitive_read|"+c.user+"|"+c.asset+"|"+c.dbn+"|"+c.obj+"|"+day, 240)
		if live {
			st, seen := today[fp]
			switch {
			case seen && st != "open" && st != "acknowledged":
				continue // an alarm for this person + object was already opened and closed today: not reopened the same day
			case !seen && capLeft <= 0:
				continue // the rule's daily cap is full; open alarms continue to be updated
			case !seen:
				capLeft--
			}
		}
		grpNames, scopeNames := e.objectGroups(ctx, p, c.dbn, c.obj)
		sort.Strings(c.ips)
		person := ""
		if isPerson {
			person = r.Name
		}
		fields := []notify.Field{{Name: "Kullanıcı", NameEN: "User", Value: c.user}, {Name: "Nesne", NameEN: "Object", Value: display},
			{Name: "Okuma", NameEN: "Reads", Value: strconv.FormatUint(c.execs, 10)}, {Name: "Varlık", NameEN: "Asset", Value: c.asset + " (" + c.engine + ")"}}
		if person != "" {
			fields = append(fields, notify.Field{Name: "Kişi", NameEN: "Person", Value: person})
		}
		if len(grpNames) > 0 {
			fields = append(fields, notify.Field{Name: "Grup", NameEN: "Group", Value: strings.Join(grpNames, ", ")})
		}
		res.Matches = append(res.Matches, Match{
			Fingerprint: fp,
			Title:       fmt.Sprintf("Hassas veri okundu: %s → %s", c.user, display),
			Summary:     fmt.Sprintf("%s son %d dakikada hassas %s nesnesini %d kez okudu (eşik %d).", c.user, minutes, display, c.execs, threshold),
			TitleEN:     fmt.Sprintf("Sensitive data read: %s → %s", userEN(c.user), display),
			SummaryEN:   fmt.Sprintf("%s read the sensitive object %s %s in the last %d minutes (threshold %d).", userEN(c.user), display, enCount(c.execs, "time", "times"), minutes, threshold),
			Count:       int64(c.execs),
			Evidence: map[string]any{"user": c.user, "asset": c.asset, "engine": c.engine, "db_name": c.dbn, "object": display, "operation": "SELECT", "reads": c.execs,
				"threshold": threshold, "window_minutes": minutes, "client_ips": nonNilStrings(c.ips), "sample_sql": c.sqlText, "first_seen": c.first, "last_seen": c.last,
				"person": person, "groups": nonNilStrings(grpNames), "scope_groups": nonNilStrings(scopeNames), "day": day},
			Fields: fields,
		})
	}
	return res, nil
}

// withDefaultMinLevel: if the rule gives neither group nor level, the type's own default level (sensitiveScope's general default is high).
func withDefaultMinLevel(p map[string]any, lvl string) map[string]any {
	if len(parseGroupIDs(p)) > 0 || strings.TrimSpace(pStr(p, "min_level", "")) != "" {
		return p
	}
	out := make(map[string]any, len(p)+1)
	for k, v := range p {
		out[k] = v
	}
	out["min_level"] = lvl
	return out
}

// alertsToday: the fingerprint -> state of the real alarms the rule opened today (UTC).
func (e *AlertEngine) alertsToday(ctx context.Context, ruleID string) map[string]string {
	out := map[string]string{}
	db := e.pg()
	if db == nil || ruleID == "" {
		return out
	}
	rows, err := db.QueryContext(ctx, `SELECT fingerprint, status FROM alerts WHERE rule_id = $1 AND test = FALSE
		AND first_seen >= (date_trunc('day', NOW() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')`, ruleID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var fp, st string
		if rows.Scan(&fp, &st) == nil {
			if prev, ok := out[fp]; ok && (prev == "open" || prev == "acknowledged") {
				continue
			}
			out[fp] = st
		}
	}
	return out
}

// ignoredReadTuples: the buckets that have an active entry or an applied proposal in the Guardium ignore flow (lower-case DB user ->
// client IPs; empty IP = all of the user's clients).
func (e *AlertEngine) ignoredReadTuples(ctx context.Context) map[string][]string {
	out := map[string][]string{}
	db := e.pg()
	if db == nil {
		return out
	}
	rows, err := db.QueryContext(ctx, `SELECT lower(COALESCE(tuple->>'db_user','')), COALESCE(tuple->>'client_ip','') FROM guardium_ignore_rules WHERE status = 'active'
		UNION SELECT lower(COALESCE(tuple->>'db_user','')), COALESCE(tuple->>'client_ip','') FROM guardium_ignore_proposals WHERE status = 'applied'`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var u, ip string
		if rows.Scan(&u, &ip) == nil && u != "" {
			out[u] = append(out[u], strings.TrimSpace(ip))
		}
	}
	return out
}

// ignoredRead: whether the user's read belongs to an ignored bucket (if the bucket IP is empty any client; if set, one of the read's clients).
func ignoredRead(ign map[string][]string, user string, ips []string) bool {
	list, ok := ign[strings.ToLower(strings.TrimSpace(user))]
	if !ok {
		return false
	}
	for _, tip := range list {
		if tip == "" || ignorePlaceholders[strings.ToLower(tip)] {
			return true
		}
		for _, ip := range ips {
			if strings.EqualFold(strings.TrimSpace(ip), tip) {
				return true
			}
		}
	}
	return false
}
