// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/db"
)

// The part that loads the data of the concepts (assistant_concepts.go) and provides the report hook: the business hours setting (alarm rule), sensitive group members
// (PostgreSQL), service accounts (the account directory UI), dormant accounts (the daily summary table).

// ServiceAccountLister: the database account names marked as "service account" in the account directory (independent of scope, at name level).
// If the directory (WP-A, internal/directory) is not connected, Q&A reports this concept as "not applied".
type ServiceAccountLister interface {
	ServiceAccountNames(ctx context.Context) ([]string, error)
}

// ServiceAccountFunc turns a function into a ServiceAccountLister (the connection is one line: see assistant_service_accounts_adapter.go).
type ServiceAccountFunc func(ctx context.Context) ([]string, error)

func (f ServiceAccountFunc) ServiceAccountNames(ctx context.Context) ([]string, error) { return f(ctx) }

type serviceAccountHolder struct{ l ServiceAccountLister }

var serviceAccounts atomic.Pointer[serviceAccountHolder]

// SetServiceAccountLister: connects the account directory to Q&A (nil: removes the connection). Called once at process startup.
func SetServiceAccountLister(l ServiceAccountLister) {
	if l == nil {
		serviceAccounts.Store(nil)
		return
	}
	serviceAccounts.Store(&serviceAccountHolder{l: l})
}

// serviceAccountNames: (names, connected, error). The names are limited; capped if the limit was exceeded.
func serviceAccountNames(ctx context.Context) (names []string, wired, capped bool, err error) {
	h := serviceAccounts.Load()
	if h == nil || h.l == nil {
		return nil, false, false, nil
	}
	all, err := h.l.ServiceAccountNames(ctx)
	if err != nil {
		return nil, true, false, err
	}
	seen := map[string]bool{}
	for _, n := range all {
		k := strings.ToLower(strings.TrimSpace(n))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		if len(names) >= askServiceNamesCap {
			capped = true
			break
		}
		names = append(names, strings.TrimSpace(n))
	}
	return names, true, capped, nil
}

func (p assistantPlan) hasConcepts() bool {
	return p.TimeOfDay != "" || len(p.Sensitive) > 0 || p.MinRows > 0 || p.AccountKind != "" || p.Dormant || p.Sequence != "" || p.LoginFailed
}

// offHoursConfig: the setting of the "Off-hours sensitive access" alarm rule (the enabled built-in rule, otherwise any enabled off_hours rule, otherwise
// any); otherwise the default 08:00-19:00, weekdays. Time zone: the rule's "timezone" parameter, if empty the display time zone (the same as the alarm rule:
// assurance_alert_kinds.go offHoursOver).
func (s *AssistantService) offHoursConfig(ctx context.Context) askOffHoursCfg {
	def := defaultOffHoursCfg(db.DisplayZone())
	if s.a == nil || s.a.Alerts == nil {
		return def
	}
	rules, err := s.a.Alerts.ListRules(ctx)
	if err != nil {
		return def
	}
	best, bestScore := -1, -1
	for i, r := range rules {
		if r.Kind != "off_hours" {
			continue
		}
		score := 0
		if r.Enabled {
			score += 2
		}
		if r.ID == "sensitive-off-hours" {
			score++
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return def
	}
	return offHoursFromParams(rules[best].Params, def)
}

// offHoursFromParams: the setting from the rule parameters (the default if invalid).
func offHoursFromParams(p map[string]any, def askOffHoursCfg) askOffHoursCfg {
	start, end := pInt(p, "start_hour", 8), pInt(p, "end_hour", 19)
	if start < 0 || start > 23 || end < 1 || end > 24 || end <= start {
		return def
	}
	tz := def.TZ
	if z := pStr(p, "timezone", ""); z != "" {
		tz = validZoneOrUTC(z)
	}
	return askOffHoursCfg{Start: start, End: end, WeekdaysOnly: pBool(p, "weekdays_only", true), TZ: tz, FromRule: true}
}

// sensitiveKeysForGroups: the resolved members of the ready sensitive groups ("database\x1fobject"; the same source as Assurance Center > Groups:
// qs_group_objects, pinned - including false positives). At most askSensKeysCap members per group.
func (gm *GuardiumManager) sensitiveKeysForGroups(ctx context.Context, groupKeys []string) (map[string][]string, bool, error) {
	out := map[string][]string{}
	pg := gm.getDB()
	if pg == nil {
		return out, false, errNoConfigDB
	}
	capped := false
	for _, gk := range groupKeys {
		rows, err := pg.QueryContext(ctx, `SELECT o.db_name, o.obj FROM qs_group_objects o JOIN qubesight_groups g ON g.group_id = o.group_id
			WHERE g.group_key = $1 AND g.category = 'sensitive' ORDER BY o.db_name, o.obj LIMIT $2`, gk, askSensKeysCap+1)
		if err != nil {
			return out, capped, err
		}
		var keys []string
		for rows.Next() {
			var d, o string
			if err := rows.Scan(&d, &o); err != nil {
				rows.Close()
				return out, capped, err
			}
			keys = append(keys, d+"\x1f"+o)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, capped, err
		}
		if len(keys) > askSensKeysCap {
			keys, capped = keys[:askSensKeysCap], true
		}
		out[gk] = keys
	}
	return out, capped, nil
}

// askDormantNames: accounts active on at most maxDays different days (calendar day in tz) in the window (from-to); those producing the most executions first, at most
// askDormantNamesCap. Read from the daily/hourly summary table (dash_facts_hourly): the raw table is not scanned.
func askDormantNames(ctx context.Context, conn driver.Conn, from, to time.Time, tz string, maxDays int) (names []string, capped bool, err error) {
	rows, err := conn.Query(ctx, `SELECT lower(toString(db_user)) AS u FROM dash_facts_hourly
		WHERE hour >= ? AND hour <= ? AND request_type IN ('DB_SQL','DB_ACCESS') AND db_user != ''
		GROUP BY u HAVING uniqExact(toDate(hour, ?)) <= ? ORDER BY sum(execs) DESC, u LIMIT ?
		SETTINGS max_execution_time = 60`, from.UTC(), to.UTC(), tz, uint64(maxDays), uint64(askDormantNamesCap+1))
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, false, err
		}
		names = append(names, u)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(names) > askDormantNamesCap {
		names, capped = names[:askDormantNamesCap], true
	}
	return names, capped, nil
}

// loadConcepts: loads the data the plan's concepts need (only the requested ones).
func (s *AssistantService) loadConcepts(ctx context.Context, raw assistantPlan, from, to time.Time, loc *time.Location) askConcepts {
	c := askConcepts{From: from, To: to}
	if raw.TimeOfDay != "" {
		c.OffHours = s.offHoursConfig(ctx)
	}
	if len(raw.Sensitive) > 0 {
		var gks []string
		for _, n := range raw.Sensitive {
			if gk := assistantSensitiveClasses[n]; gk != "" {
				gks = append(gks, gk)
			}
		}
		c.SensKeys, c.SensCapped, c.SensErr = s.a.GM.sensitiveKeysForGroups(ctx, gks)
	}
	if raw.AccountKind != "" {
		c.Service, c.ServiceWired, c.ServiceCapped, c.ServiceErr = serviceAccountNames(ctx)
	}
	if raw.Dormant && !from.IsZero() && to.After(from) {
		c.Dormant, c.DormantCapped, c.DormantErr = askDormantNames(ctx, s.a.GM.Repo.Conn, from, to, loc.String(), askDormantMaxDays)
	}
	return c
}

// applyConcepts: the plan's concept filters (called after the time window is known; the time filter in ignore is not counted).
func (s *AssistantService) applyConcepts(ctx context.Context, raw assistantPlan, plan askPlan, ignore map[string]bool, loc *time.Location) ([]askFilter, []askNote, []askNote) {
	if !raw.hasConcepts() {
		return nil, nil, nil
	}
	var from, to time.Time
	for _, f := range plan.Filters {
		if f.Key == "time" && !ignore["time"] {
			from, to = f.from, f.to
		}
	}
	return resolveConcepts(raw, s.loadConcepts(ctx, raw, from, to, loc))
}

// askConceptReportCond: the report's qs_* parameters (Q&A's "Open the report"). The condition comes from the same builders as Q&A. handled=false:
// the key is not ours. The window is the report's from/to value ("2006-01-02 15:04:05", UTC).
func (gm *GuardiumManager) askConceptReportCond(ctx context.Context, cleanK, op, operand, fromStr, toStr string) (string, []any, bool, error) {
	switch cleanK {
	case "qsoffhours", "qssensitive", "qsrows", "qsaccounts", "qsdormant", "qsloginseq":
	default:
		return "", nil, false, nil
	}
	bad := errL("geçersiz rapor süzgeci değeri: "+cleanK, "invalid report filter value: "+cleanK)
	if op != "eq" {
		return "", nil, true, bad
	}
	switch cleanK {
	case "qsoffhours":
		mode, cfg, ok := decodeOffHours(operand)
		if !ok {
			return "", nil, true, bad
		}
		cond, args := askOffHoursCond(mode, cfg)
		return cond, args, true, nil
	case "qssensitive":
		var gks []string
		for _, gk := range splitVals(operand) {
			found := false
			for _, v := range assistantSensitiveClasses {
				if v == gk {
					found = true
				}
			}
			if !found {
				return "", nil, true, bad
			}
			gks = append(gks, gk)
		}
		byGroup, _, err := gm.sensitiveKeysForGroups(ctx, gks)
		if err != nil {
			return "", nil, true, errLf("hassas grup üyeleri okunamadı: %w", "sensitive group members could not be read: %w", err)
		}
		var keys []string
		seen := map[string]bool{}
		for _, gk := range gks {
			for _, k := range byGroup[gk] {
				if !seen[k] {
					seen[k] = true
					keys = append(keys, k)
				}
			}
		}
		cond, args := askSensitiveCond(keys)
		return cond, args, true, nil
	case "qsrows":
		kind, min, ok := decodeRows(operand)
		if !ok {
			return "", nil, true, bad
		}
		cond, args, ok := askRowsCond(kind, min)
		if !ok {
			return "", nil, true, bad
		}
		return cond, args, true, nil
	case "qsaccounts":
		if operand != conceptAcctService && operand != conceptAcctNonService {
			return "", nil, true, bad
		}
		names, wired, _, err := serviceAccountNames(ctx)
		if !wired {
			return "", nil, true, errL("hesap dizini bağlı değil; servis hesabı süzgeci uygulanamaz", "the account directory is not connected; the service-account filter cannot be applied")
		}
		if err != nil {
			return "", nil, true, errLf("hesap dizini okunamadı: %w", "the account directory could not be read: %w", err)
		}
		cond, args := askAccountsCond(operand, names)
		return cond, args, true, nil
	}
	from, e1 := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(fromStr), time.UTC)
	to, e2 := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(toStr), time.UTC)
	if e1 != nil || e2 != nil || !to.After(from) {
		return "", nil, true, errL("bu süzgeç için geçerli bir zaman aralığı gerekir", "this filter needs a valid time range")
	}
	n, err := strconv.Atoi(operand)
	if err != nil || n < 1 || n > 3650 {
		return "", nil, true, bad
	}
	switch cleanK {
	case "qsdormant":
		names, _, err := askDormantNames(ctx, gm.Repo.Conn, from, to, reportDisplayZone(), n)
		if err != nil {
			return "", nil, true, errLf("uykudaki hesaplar hesaplanamadı: %w", "dormant accounts could not be computed: %w", err)
		}
		cond, args := askDormantCond(names)
		return cond, args, true, nil
	default: // qsloginseq: n = pencere (sn)
		if n > 86400 {
			return "", nil, true, bad
		}
		return askSequenceCond(from, to, n), nil, true, nil
	}
}
