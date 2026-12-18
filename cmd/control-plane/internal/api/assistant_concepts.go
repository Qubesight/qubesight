// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// "Create with AI" / Q&A: the concepts the demo promised (2.0.119, WP-E2): outside business hours / weekend, sensitive objects, row count threshold,
// service account distinction, dormant accounts, the "successful login following a failed login" sequence. Each concept:
//
//	question rule (detectConcepts, with or without a model; the model's field remains only if the question confirms it)  ->  plan field  ->  askFilter (cond/args)
//	-> report parameter (qs_*; the hook in assistant_concepts_load.go turns this into the SAME condition in the report) -> filter label TR/EN.
//
// The condition builders (askOffHoursCond, askSensitiveCond, ...) are pure and are used by both Q&A and the report hook: "Open the report"
// shows the same rows. User text is never added to SQL anywhere: values go as parameters (?); only the validated time
// format and constant numbers are embedded as text (sequence).

// Values of the plan fields.
const (
	conceptOffHours = "off_hours"
	conceptWeekend  = "weekend"
	conceptBusiness = "business_hours"

	conceptAcctService    = "service"
	conceptAcctNonService = "non_service"

	conceptSeqFailedOK = "failed_then_success"

	rowKindReturned = "returned"
	rowKindAffected = "affected"
	rowKindAny      = "any"

	// askDormantMaxDays: the definition of "dormant": an account active on at most this many different days in the window (calendar day in the display time zone).
	askDormantMaxDays = 3
	// askSeqWindowSec: the time within which a successful login is searched for after a failed login (10 min).
	askSeqWindowSec = 600
	// Limits: filter lists are limited because they go as parameters; if the limit is exceeded a hint says so.
	askServiceNamesCap = 5000
	askDormantNamesCap = 1000
	askSensKeysCap     = 20000
)

// assistantSensitiveClasses: the plan's "sensitive" values -> the ready sensitive group key (assurance_groups.go builtinGroups).
var assistantSensitiveClasses = map[string]string{
	"all": "sens.all", "pii": "class.pii", "pci": "class.pci", "phi": "class.phi", "fin": "class.fin", "cred": "class.cred",
	"kvkk": "reg.kvkk", "gdpr": "reg.gdpr", "pcidss": "reg.pcidss", "hipaa": "reg.hipaa", "bddk": "reg.bddk", "sox": "reg.sox",
}
var assistantSensitiveNames = []string{"all", "pii", "pci", "phi", "fin", "cred", "kvkk", "gdpr", "pcidss", "hipaa", "bddk", "sox"}
var assistantTimeOfDay = []string{conceptOffHours, conceptWeekend, conceptBusiness}
var assistantAccountKinds = []string{conceptAcctService, conceptAcctNonService}
var assistantSequences = []string{conceptSeqFailedOK}

// ---- question rules ----

var (
	reOffHours = regexp.MustCompile(`mesai(\s+saat\w*)?\s+disi\w*|mesai\s+(bitim\w*|sonras\w*)|calisma\s+saat\w*\s+disi\w*|after[ -]?hours|off[ -]?hours|out of hours|non[ -]?business hours|outside\s+(of\s+)?(the\s+)?(normal\s+|regular\s+)?(business|office|working|work)\b`)
	reBusiness = regexp.MustCompile(`mesai\s+(ici\w*|saat\w*\s+icin\w*)|(during|within|in)\s+(the\s+)?(business|office|working)\s+hours`)
	reWeekend  = regexp.MustCompile(`hafta\s?sonu\w*|\bweekends?\b|cumartesi\s+(ve|veya)\s+pazar|saturday\s+(and|or)\s+sunday`)

	reSensGeneric = regexp.MustCompile(`hassas|\bsensitive\b`)
	rePCIDSS      = regexp.MustCompile(`pci[ -]?dss`)
	sensClassRes  = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"pcidss", rePCIDSS},
		{"pci", regexp.MustCompile(`kart numar\w*|kart veri\w*|card (numbers?|data)|credit card\w*|kredi kart\w*|payment card\w*|debit card\w*|\bpci\b`)},
		{"pii", regexp.MustCompile(`kisisel veri\w*|personal (data|information)|\bpii\b`)},
		{"phi", regexp.MustCompile(`saglik veri\w*|health (data|records?|information)|medical (data|records?)|\bphi\b`)},
		{"fin", regexp.MustCompile(`finansal veri\w*|financial (data|records?|information)`)},
		{"cred", regexp.MustCompile(`kimlik bilgi\w*|\bcredentials?\b`)},
		{"kvkk", regexp.MustCompile(`\bkvkk\b`)},
		{"gdpr", regexp.MustCompile(`\bgdpr\b`)},
		{"hipaa", regexp.MustCompile(`\bhipaa\b`)},
		{"bddk", regexp.MustCompile(`\bbddk\b`)},
		{"sox", regexp.MustCompile(`\bsox\b`)},
	}

	reNonService = regexp.MustCompile(`non[ -]?service|not (a )?service|without service|exclud\w* service|except(ing)? service|servis\s+(hesa[pb]\w*\s+)?(disi\w*|olmayan\w*|haric\w*)|servis hesa[pb]\w*\s+(disinda|haric|olmayan)|(human|people|person|personal)\s+accounts?|kisi hesa[pb]\w*|insan hesa[pb]\w*`)
	reService    = regexp.MustCompile(`service[ -]accounts?|servis hesa[pb]\w*|application accounts?|uygulama hesa[pb]\w*`)

	reDormant = regexp.MustCompile(`dormant|inactive (accounts?|users?)|unused (accounts?|users?)|rarely (used|active)|seldom|little (recent )?activity|uyku\w*|pasif (hesap|kullanici)\w*|kullanilmayan\w*|az kullanilan\w*|nadiren`)

	reSeqFailed   = regexp.MustCompile(`(fail\w*|basarisiz\w*|hatali|yanlis)\W+(\w+\W+){0,3}(login|logon|giris\w*|oturum\w*|connect\w*|baglan\w*)|(login|logon|giris\w*|oturum\w*)\W+(\w+\W+){0,3}(fail\w*|basarisiz\w*|hatali)`)
	reSeqFollowed = regexp.MustCompile(`followed by|\bthen\b|afterwards|ardindan|ardisik|izleyen|takip eden|sonrasinda|sonra\b`)
	reSeqSuccess  = regexp.MustCompile(`succe\w+|basarili`)

	reRowWord = `(?:rows?|satir\w*|kayit\w*|records?|tuples?)`
	reRowsNum = `(\d{1,3}(?:[.,']\d{3})+|\d+(?:[.,]\d+)?)\s*(k\b|mn\b|m\b|bin\w*|milyon\w*|thousand|million)?(?:'\w*)?`
	reRowsA   = regexp.MustCompile(reRowsNum + `((?:\s+[a-z]+){0,4}?)\s+` + reRowWord + `\b`)
	reRowsB   = regexp.MustCompile(reRowWord + `\s+(?:count\s+|sayisi\s+)?(?:over|above|exceeding|more than|greater than|>=?|at least|en az|fazla)\s*` + reRowsNum)
	// reRowCmp: the threshold requires a comparison word ("last 10 records" is not a threshold, it is a limit).
	reRowCmp  = regexp.MustCompile(`\bover\b|\babove\b|exceed\w*|more than|greater than|at least|minimum|\bmin\b|>=?|fazla|asan|asarak|uzeri|ustu|en az|or more|veya fazla|ve uzeri`)
	reRowLess = regexp.MustCompile(`less than|fewer than|\bunder\s+\d|\bbelow\b|at most|\bden az\b|\bdan az\b|altinda|\ben cok \d`)
	reRowIncl = regexp.MustCompile(`at least|minimum|\bmin\b|en az|ve uzeri|or more|or above|veya fazla|>=`)
	reRowAff  = regexp.MustCompile(`affected|modified|changed|updated|deleted|inserted|written|etkilen\w*|degistir\w*|\bsil\w*|guncelle\w*|\bekle\w*`)
	reRowRet  = regexp.MustCompile(`returned|\bread\w*|fetch\w*|selected|retriev\w*|oku\w*|donen|dondur\w*|export\w*|disa aktar\w*|dumps?\b|extract\w*`)
	reTimeGap = regexp.MustCompile(`\b(days?|weeks?|months?|years?|hours?|minutes?|gun\w*|hafta\w*|ay\w*|yil\w*|saat\w*|dakika\w*)\b`)
)

// detectConcepts: the concepts from the question (zero values if none). The model plan does not override this; a model field the question does not confirm is dropped (applyConceptHints).
type detectedConcepts struct {
	TimeOfDay string
	Sensitive []string
	MinRows   int64
	RowsKind  string
	Accounts  string
	Dormant   bool
	Sequence  string
	// LoginFailed: failed login attempts (not a sequence; fix120-c).
	LoginFailed bool
}

func detectConcepts(question string) detectedConcepts {
	f := askFold(question)
	var d detectedConcepts
	switch {
	case reOffHours.MatchString(f):
		d.TimeOfDay = conceptOffHours
	case reWeekend.MatchString(f):
		d.TimeOfDay = conceptWeekend
	case reBusiness.MatchString(f):
		d.TimeOfDay = conceptBusiness
	}
	// Sensitive: specific class names come before the general "sensitive" word; if both are written the specific class stays.
	stripped := rePCIDSS.ReplaceAllString(f, " ")
	for _, c := range sensClassRes {
		src := f
		if c.name == "pci" {
			src = stripped
		}
		if c.re.MatchString(src) {
			d.Sensitive = append(d.Sensitive, c.name)
		}
	}
	if len(d.Sensitive) == 0 && reSensGeneric.MatchString(f) {
		d.Sensitive = []string{"all"}
	}
	switch {
	case reNonService.MatchString(f):
		d.Accounts = conceptAcctNonService
	case reService.MatchString(f):
		d.Accounts = conceptAcctService
	}
	d.Dormant = reDormant.MatchString(f)
	if reSeqFailed.MatchString(f) && reSeqFollowed.MatchString(f) && reSeqSuccess.MatchString(f) {
		d.Sequence = conceptSeqFailedOK
	}
	d.LoginFailed = d.Sequence == "" && reSeqFailed.MatchString(f)
	d.MinRows, d.RowsKind = parseRowThreshold(f)
	return d
}

// parseRowThreshold: "more than 100.000 rows", "over 100,000 rows", "100k rows" -> the smallest matching row count (inclusive: "more/over" N+1).
// An upper bound ("at most N rows", "fewer than") is not supported (returns 0: a note remains). Numbers in time expressions ("30 days") are not counted as a row count.
func parseRowThreshold(folded string) (int64, string) {
	if reRowLess.MatchString(folded) || !reRowCmp.MatchString(folded) {
		return 0, ""
	}
	var numStr, mult, gap string
	if m := reRowsA.FindStringSubmatch(folded); m != nil {
		numStr, mult, gap = m[1], m[2], m[3]
	} else if m := reRowsB.FindStringSubmatch(folded); m != nil {
		numStr, mult = m[1], m[2]
	} else {
		return 0, ""
	}
	if reTimeGap.MatchString(gap) || reTimeGap.MatchString(mult) && !strings.HasPrefix(mult, "bin") && !strings.HasPrefix(mult, "milyon") {
		return 0, ""
	}
	n, ok := parseLooseNumber(numStr)
	if !ok {
		return 0, ""
	}
	switch {
	case mult == "k" || strings.HasPrefix(mult, "bin") || mult == "thousand":
		n *= 1e3
	case mult == "m" || mult == "mn" || strings.HasPrefix(mult, "milyon") || mult == "million":
		n *= 1e6
	}
	if n < 1 || n > 1e12 || math.IsNaN(n) {
		return 0, ""
	}
	min := int64(math.Round(n))
	if !reRowIncl.MatchString(folded) {
		min++ // "more than N" / "over N": N excluded
	}
	aff, ret := reRowAff.MatchString(folded), reRowRet.MatchString(folded)
	switch {
	case aff && !ret:
		return min, rowKindAffected
	case ret && !aff:
		return min, rowKindReturned
	}
	return min, rowKindAny
}

var thousandsRe = regexp.MustCompile(`^\d{1,3}([.,']\d{3})+$`)

func parseLooseNumber(s string) (float64, bool) {
	if thousandsRe.MatchString(s) {
		s = strings.NewReplacer(".", "", ",", "", "'", "").Replace(s)
	} else {
		s = strings.ReplaceAll(s, ",", ".")
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

// applyConceptHints: reconciles the model's concept fields with the question rules. A model value the question does not confirm is dropped (a small model makes up
// empty fields: the lesson of 2.0.31/2.0.54); the question rule is always valid. It touches no field of the existing plan.
func applyConceptHints(p *assistantPlan, question string) {
	d := detectConcepts(question)
	p.TimeOfDay = d.TimeOfDay
	p.Sensitive = d.Sensitive
	p.AccountKind = d.Accounts
	p.Dormant = d.Dormant
	p.Sequence = d.Sequence
	p.LoginFailed = d.LoginFailed
	p.MinRows, p.RowsKind = d.MinRows, d.RowsKind
	if p.MinRows == 0 {
		p.RowsKind = ""
	}
	// The "failed" in a login sequence question is not an SQL state, it is part of the sequence: a "failed SQL" filter would exclude the login rows.
	if p.Sequence != "" || p.LoginFailed {
		p.FailedOnly = false
	}
}

// ---- condition builders (pure) ----

type askOffHoursCfg struct {
	Start, End   int
	WeekdaysOnly bool
	TZ           string
	// FromRule: read from the settings "Off-hours sensitive access" alarm rule (otherwise the default 08-19, weekdays).
	FromRule bool
}

func defaultOffHoursCfg(tz string) askOffHoursCfg {
	return askOffHoursCfg{Start: 8, End: 19, WeekdaysOnly: true, TZ: validZoneOrUTC(tz)}
}

func validZoneOrUTC(tz string) string {
	if tz == "" {
		return "UTC"
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return "UTC"
	}
	return tz
}

// encode/decode: the value of the report parameter ("mode|start|end|weekdays|time zone").
func (c askOffHoursCfg) encode(mode string) string {
	wk := "0"
	if c.WeekdaysOnly {
		wk = "1"
	}
	return fmt.Sprintf("%s|%d|%d|%s|%s", mode, c.Start, c.End, wk, c.TZ)
}

func decodeOffHours(v string) (mode string, c askOffHoursCfg, ok bool) {
	parts := strings.Split(v, "|")
	if len(parts) != 5 {
		return "", c, false
	}
	mode = parts[0]
	if !slices.Contains(assistantTimeOfDay, mode) {
		return "", c, false
	}
	s, e1 := strconv.Atoi(parts[1])
	e, e2 := strconv.Atoi(parts[2])
	if e1 != nil || e2 != nil || s < 0 || s > 23 || e < 1 || e > 24 || e <= s {
		return "", c, false
	}
	if _, err := time.LoadLocation(parts[4]); err != nil || parts[4] == "" {
		return "", c, false
	}
	return mode, askOffHoursCfg{Start: s, End: e, WeekdaysOnly: parts[3] == "1", TZ: parts[4]}, true
}

// askOffHoursCond: the same definition as the Off-hours sensitive access alarm rule (assurance_alert_kinds.go offHoursOver): local time < start or
// >= end; if "weekdays" is set, the weekend is also off-hours. The time zone is a parameter (bound to toTimeZone as a constant string).
func askOffHoursCond(mode string, c askOffHoursCfg) (string, []any) {
	local := "toTimeZone(sql_timestamp, ?)"
	switch mode {
	case conceptWeekend:
		return chDowLocal("sql_timestamp", "?") + " > 5", []any{c.TZ}
	case conceptBusiness:
		cond := "(toHour(" + local + ") >= ? AND toHour(" + local + ") < ?"
		args := []any{c.TZ, c.Start, c.TZ, c.End}
		if c.WeekdaysOnly {
			cond += " AND " + chDowLocal("sql_timestamp", "?") + " <= 5"
			args = append(args, c.TZ)
		}
		return cond + ")", args
	}
	cond := "(toHour(" + local + ") < ? OR toHour(" + local + ") >= ?"
	args := []any{c.TZ, c.Start, c.TZ, c.End}
	if c.WeekdaysOnly {
		cond += " OR " + chDowLocal("sql_timestamp", "?") + " > 5"
		args = append(args, c.TZ)
	}
	return cond + ")", args
}

// askSensitiveCond: one of the row's objects (in the same database) is a resolved member of the selected sensitive groups. The same structure as the report's sensitive group filter
// (guardium_reports.go: has(?, db \x1f object), PostgreSQL "public.x" -> "x"). If there are no members no row matches.
func askSensitiveCond(keys []string) (string, []any) {
	if len(keys) == 0 {
		return "0", nil
	}
	cond := "arrayExists(o -> has(?, concat(toString(db_name), char(31), o)), arrayFilter(x -> x != '', arrayMap(x -> " +
		canonObjSQLWhen("("+engineExpr+") = 'POSTGRESQL'", "trimBoth(x)") + ", splitByChar(',', toString(objects)))))"
	return cond, []any{keys}
}

// askRowsCond: returned / affected row count >= min. The columns are text (empty if the source does not fill them): a non-number counts as 0. length() is a cheap pre-
// filter (an N-digit number is at least that many characters).
func askRowsCond(kind string, min int64) (string, []any, bool) {
	if min < 1 {
		return "", nil, false
	}
	digits := len(strconv.FormatInt(min, 10))
	one := func(col string) string {
		return "(length(toString(" + col + ")) >= " + strconv.Itoa(digits) + " AND toInt64OrZero(toString(" + col + ")) >= ?)"
	}
	switch kind {
	case rowKindReturned:
		return one("returned_data_count"), []any{min}, true
	case rowKindAffected:
		return one("records_affected"), []any{min}, true
	case rowKindAny:
		return "(" + one("returned_data_count") + " OR " + one("records_affected") + ")", []any{min, min}, true
	}
	return "", nil, false
}

func decodeRows(v string) (kind string, min int64, ok bool) {
	k, n, found := strings.Cut(v, "|")
	if !found || !slices.Contains([]string{rowKindReturned, rowKindAffected, rowKindAny}, k) {
		return "", 0, false
	}
	min, err := strconv.ParseInt(n, 10, 64)
	return k, min, err == nil && min >= 1
}

// askAccountsCond: service accounts (names marked "service" in the directory). The name list is limited (askServiceNamesCap).
func askAccountsCond(kind string, names []string) (string, []any) {
	low := lowerAll(names)
	if kind == conceptAcctService {
		if len(low) == 0 {
			return "0", nil
		}
		return "lower(db_user) IN ?", []any{low}
	}
	if len(low) == 0 {
		return "1", nil
	}
	return "lower(db_user) NOT IN ?", []any{low}
}

// askDormantCond: the events of the accounts counted as dormant (askDormantNames).
func askDormantCond(names []string) (string, []any) {
	if len(names) == 0 {
		return "0", nil
	}
	return "lower(db_user) IN ?", []any{lowerAll(names)}
}

// askSequenceCond: "clients whose failed login is followed (within the window) by a successful login" and their login attempts.
//
//	client_ip IN (SELECT client_ip FROM (login rows: f = failed, o = successful) GROUP BY client_ip
//	              HAVING windowFunnel(600)(toDateTime(sql_timestamp), f, o) >= 2)
//
// Limited: the successful login is searched for only among clients that made failed attempts (a small set); for sources that do not write a login row
// (the live Guardium stream) the successful login is the FIRST SQL record of that client's session (the report's "successful session" definition, report_login_attempt.go).
// The failed login definition is the same as the reports' (loginFailedRaw). The window ends are validated times (embedded as text).
func askSequenceCond(from, to time.Time, windowSec int) string {
	fs, ts := from.UTC().Format("2006-01-02 15:04:05"), to.UTC().Format("2006-01-02 15:04:05")
	w := "sql_timestamp >= toDateTime64('" + fs + "', 3) AND sql_timestamp <= toDateTime64('" + ts + "', 3)"
	failed := loginFailedRaw(w)
	clients := "(SELECT client_ip FROM global_db_activity_logs WHERE " + w + " AND client_ip != '' AND " + failed + " GROUP BY client_ip LIMIT 20000)"
	firstSQL := `log_id IN (SELECT argMin(log_id, sql_timestamp) FROM global_db_activity_logs WHERE ` + w + ` AND session_id NOT IN ('', '0')
		AND request_type IN ('DB_SQL', 'DB_ACCESS') AND client_ip IN ` + clients + `
		AND session_id NOT IN (SELECT session_id FROM global_db_activity_logs WHERE ` + w + ` AND session_id != '' AND client_ip IN ` + clients + `
			AND (request_type = 'SESSION_CONNECT' OR ` + loginFailedExc + `))
		GROUP BY session_id)`
	ok := "((request_type = 'SESSION_CONNECT' AND succeeded IN ('1','TRUE','true')) OR " + firstSQL + ")"
	seq := `(SELECT client_ip FROM (SELECT client_ip, toDateTime(sql_timestamp) AS ts, ` + failed + ` AS f, ` + ok + ` AS o
		FROM global_db_activity_logs WHERE ` + w + ` AND client_ip IN ` + clients + ` AND (` + failed + ` OR ` + ok + `))
		GROUP BY client_ip HAVING windowFunnel(` + strconv.Itoa(windowSec) + `)(ts, f, o) >= 2)`
	return "(client_ip IN " + seq + " AND (" + failed + " OR " + ok + "))"
}

// ---- filter building (pure; the loaded data is in askConcepts) ----

// askSensGroupName: the display name of the ready sensitive group (assurance_groups.go builtinGroups; does not touch the group table).
func askSensGroupName(groupKey string) Loc {
	for _, b := range builtinGroups() {
		if b.key == groupKey {
			return L(b.name, b.nameEN)
		}
	}
	return L(groupKey, groupKey)
}

// askConcepts: the data the concepts need, loaded from the DB (loadConcepts fills it; tests give it by hand).
type askConcepts struct {
	OffHours askOffHoursCfg
	// SensKeys: group key -> "database\x1fobject" members; SensErr: the groups could not be read.
	SensKeys   map[string][]string
	SensCapped bool
	SensErr    error
	// Service: the service accounts; if ServiceWired is false the directory is not connected.
	Service       []string
	ServiceWired  bool
	ServiceErr    error
	ServiceCapped bool
	Dormant       []string
	DormantErr    error
	DormantCapped bool
	From, To      time.Time
}

func askFmtInt(n int64, en bool) string {
	s := strconv.FormatInt(n, 10)
	sep := "."
	if en {
		sep = ","
	}
	var out []string
	for len(s) > 3 {
		out = append([]string{s[len(s)-3:]}, out...)
		s = s[:len(s)-3]
	}
	return strings.Join(append([]string{s}, out...), sep)
}

// resolveConcepts: from the plan's concept fields, the filters (cond/args), hints (applied but worth knowing) and those that could not be applied (note).
func resolveConcepts(raw assistantPlan, c askConcepts) (filters []askFilter, hints, notes []askNote) {
	hint := func(key string, l Loc) { hints = append(hints, askNote{Key: key, Text: l}) }
	note := func(key string, l Loc) { notes = append(notes, askNote{Key: key, Text: l}) }
	add := func(f askFilter) { filters = append(filters, f) }

	if raw.TimeOfDay != "" {
		cfg := c.OffHours
		if cfg.End == 0 {
			cfg = defaultOffHoursCfg("UTC")
		}
		cond, args := askOffHoursCond(raw.TimeOfDay, cfg)
		hours := fmt.Sprintf("%02d:00–%02d:00", cfg.Start, cfg.End)
		wkTR, wkEN := "", ""
		if cfg.WeekdaysOnly {
			wkTR, wkEN = " ve hafta sonu", " and weekends"
		}
		var label Loc
		switch raw.TimeOfDay {
		case conceptWeekend:
			label = Lf("Hafta sonu (Cumartesi–Pazar; %s)", "Weekend (Saturday–Sunday; %s)", cfg.TZ)
		case conceptBusiness:
			dayTR, dayEN := "", ""
			if cfg.WeekdaysOnly {
				dayTR, dayEN = ", hafta içi", ", weekdays"
			}
			label = L(fmt.Sprintf("Mesai saatleri içinde (%s%s; %s)", hours, dayTR, cfg.TZ), fmt.Sprintf("Inside business hours (%s%s; %s)", hours, dayEN, cfg.TZ))
		default:
			label = L(fmt.Sprintf("Mesai dışı (%s dışı%s; %s)", hours, wkTR, cfg.TZ), fmt.Sprintf("Outside business hours (outside %s%s; %s)", hours, wkEN, cfg.TZ))
		}
		add(askFilter{Key: "offhours", Kind: "time", Label: label, Value: cfg.encode(raw.TimeOfDay), cond: cond, args: args})
		src := L("varsayılan ayar", "default setting")
		if cfg.FromRule {
			src = L("“Mesai dışı hassas erişim” alarm kuralının ayarı", "the “Off-hours sensitive access” alert rule setting")
		}
		hint("business_hours", L(fmt.Sprintf("Mesai: %s%s, saat dilimi %s (%s). Saatler olayın bu saat dilimindeki yerel saatidir.", hours, wkTR, cfg.TZ, src.TR),
			fmt.Sprintf("Business hours: %s%s, time zone %s (%s). Times are the event's local time in that zone.", hours, wkEN, cfg.TZ, src.EN)))
	}

	if len(raw.Sensitive) > 0 {
		switch {
		case c.SensErr != nil:
			note("sensitive", L("Uygulanmadı: hassas veri grupları okunamadı ("+c.SensErr.Error()+").", "Not applied: the sensitive-data groups could not be read ("+c.SensErr.Error()+")."))
		default:
			var groupKeys, names, namesEN, seen []string
			var keys []string
			for _, s := range raw.Sensitive {
				gk := assistantSensitiveClasses[s]
				if gk == "" || slices.Contains(groupKeys, gk) {
					continue
				}
				groupKeys = append(groupKeys, gk)
				n := askSensGroupName(gk)
				names, namesEN = append(names, n.TR), append(namesEN, n.EN)
				for _, k := range c.SensKeys[gk] {
					if !slices.Contains(seen, k) {
						seen = append(seen, k)
						keys = append(keys, k)
					}
				}
			}
			if len(groupKeys) == 0 {
				break
			}
			cond, args := askSensitiveCond(keys)
			add(askFilter{Key: "sensitive", Kind: "object", Label: L("Hassas nesneler: "+strings.Join(names, "; "), "Sensitive objects: "+strings.Join(namesEN, "; ")),
				Value: strings.Join(groupKeys, ","), cond: cond, args: args})
			if len(keys) == 0 {
				hint("sensitive", L("Seçilen hassas gruplarda henüz nesne yok; hassas veri keşfi (Güvence Merkezi → Hassas veri) çalışınca dolar. Şimdilik eşleşen olay çıkmaz.",
					"The selected sensitive groups have no objects yet; they fill after sensitive-data discovery (Assurance → Sensitive data). No event can match for now."))
			} else if c.SensCapped {
				hint("sensitive", Lf("Grup çok büyük: ilk %d nesne kullanıldı.", "The group is very large: the first %d objects were used.", askSensKeysCap))
			}
			hint("sensitive_scope", L("Eşleşme: satırın nesne listesindeki bir nesne, grubun (aynı veritabanındaki) üyesi. Nesne adı kaydedilmeyen satırlar eşleşmez.",
				"A row matches when one of its objects is a member of the group (same database). Rows with no recorded object never match."))
		}
	}

	if raw.MinRows > 0 {
		if cond, args, ok := askRowsCond(raw.RowsKind, raw.MinRows); ok {
			kindTR, kindEN := "dönen ya da etkilenen", "returned or affected"
			switch raw.RowsKind {
			case rowKindReturned:
				kindTR, kindEN = "dönen", "returned"
			case rowKindAffected:
				kindTR, kindEN = "etkilenen", "affected"
			}
			add(askFilter{Key: "rows", Kind: "status", Label: L(fmt.Sprintf("Satır sayısı ≥ %s (%s satır)", askFmtInt(raw.MinRows, false), kindTR),
				fmt.Sprintf("Row count ≥ %s (%s rows)", askFmtInt(raw.MinRows, true), kindEN)), Value: raw.RowsKind + "|" + strconv.FormatInt(raw.MinRows, 10), cond: cond, args: args})
			hint("row_count", L("Satır sayısı yalnız bunu bildiren kaynaklarda dolu (Guardium, Couchbase, bulut denetimi, yavaş sorgu günlüğü); bildirmeyen kaynaklarda 0 sayılır ve eşleşmez.",
				"Row counts exist only for sources that report them (Guardium, Couchbase, cloud audit, slow-query log); other sources count as 0 and never match."))
		}
	}

	if raw.AccountKind != "" {
		switch {
		case !c.ServiceWired:
			note("service_accounts", L("Uygulanmadı: servis / kişi hesabı ayrımı. Hesap dizini bağlı değil; Kimlik ve Erişim → Hesap dizini'nde servis hesaplarını işaretleyin.",
				"Not applied: service-vs-person accounts. The account directory is not connected; mark service accounts under Identity and Access → Account directory."))
		case c.ServiceErr != nil:
			note("service_accounts", L("Uygulanmadı: hesap dizini okunamadı ("+c.ServiceErr.Error()+").", "Not applied: the account directory could not be read ("+c.ServiceErr.Error()+")."))
		default:
			cond, args := askAccountsCond(raw.AccountKind, c.Service)
			n := len(c.Service)
			label := Lf("Servis hesabı olmayanlar (%d servis hesabı hariç)", "Non-service accounts (%d service accounts excluded)", n)
			if raw.AccountKind == conceptAcctService {
				label = Lf("Servis hesapları (%d)", "Service accounts (%d)", n)
			}
			add(askFilter{Key: "accounts", Kind: "user", Label: label, Value: raw.AccountKind, cond: cond, args: args})
			if n == 0 {
				hint("service_accounts", L("Hesap dizininde servis hesabı işaretli değil; süzgeç hiçbir hesabı ayırmadı. Servis hesaplarını Kimlik ve Erişim → Hesap dizini'nde işaretleyin.",
					"No account is marked as a service account in the directory, so the filter separates nothing. Mark service accounts under Identity and Access → Account directory."))
			} else if c.ServiceCapped {
				hint("service_accounts", Lf("Dizinde çok sayıda servis hesabı var: ilk %d kullanıldı.", "The directory has very many service accounts: the first %d were used.", askServiceNamesCap))
			}
		}
	}

	if raw.Dormant {
		if c.DormantErr != nil {
			note("dormant", L("Uygulanmadı: uykudaki hesaplar hesaplanamadı ("+c.DormantErr.Error()+").", "Not applied: dormant accounts could not be computed ("+c.DormantErr.Error()+")."))
		} else {
			cond, args := askDormantCond(c.Dormant)
			n := len(c.Dormant)
			add(askFilter{Key: "dormant", Kind: "user", Label: Lf("Uykudaki hesaplar: pencerede en çok %d günde etkin (%d hesap)", "Dormant accounts: active on at most %d days in the window (%d accounts)", askDormantMaxDays, n),
				Value: strconv.Itoa(askDormantMaxDays), cond: cond, args: args})
			hint("dormant", Lf("Uyku tanımı: hesap pencerede en çok %d farklı günde (görüntüleme saat diliminde) etkin. Süre penceresini sorunuzda değiştirebilirsiniz; günlük özet tablosundan hesaplanır.",
				"Dormant means: the account was active on at most %d distinct days (display time zone) in the window. Change the period in your question; computed from the daily summary tables.", askDormantMaxDays))
			if n == 0 {
				hint("dormant_none", L("Bu pencerede bu tanıma uyan hesap yok.", "No account matches this definition in the window."))
			} else if c.DormantCapped {
				hint("dormant_cap", Lf("Çok sayıda hesap uyuyor: en çok olay üreten ilk %d hesap kullanıldı.", "Very many accounts qualify: the %d with the most events were used.", askDormantNamesCap))
			}
		}
	}

	if raw.Sequence != "" && !c.From.IsZero() && c.To.After(c.From) {
		cond := askSequenceCond(c.From, c.To, askSeqWindowSec)
		add(askFilter{Key: "sequence", Kind: "status", Label: L("Başarısız girişi 10 dk içinde izleyen başarılı giriş (aynı istemci)", "Failed login followed by a successful login within 10 min (same client)"),
			Value: strconv.Itoa(askSeqWindowSec), cond: cond})
		hint("sequence", L("Dizi, aynı istemci adresinden başarısız bir girişin ardından 10 dakika içinde başarılı giriş olan istemcilerin giriş denemeleridir; yalnız sıcak katmandaki kayıtlara bakar.",
			"The sequence is every login attempt from client addresses that had a failed login followed by a successful one within 10 minutes; it reads the hot tier only."))
	}

	if raw.LoginFailed && !c.From.IsZero() && c.To.After(c.From) {
		cond := askLoginFailedCond(c.From, c.To)
		add(askFilter{Key: "loginfailed", Kind: "status", Label: L("Başarısız giriş denemeleri", "Failed login attempts"), Value: "failed", cond: cond})
		hint("login_failed", L("Giriş denemeleri SQL komutu değildir: başarısız oturum açma satırları ve eşi olmayan Guardium giriş hataları sayılır (panolarla aynı tanım). “N'den fazla” gibi sayı eşiği uygulanmaz.",
			"Login attempts are not SQL statements: failed sign-in rows and unpaired Guardium login failures are counted (same definition as the dashboards). Count thresholds such as “more than N” are not applied."))
	}
	return filters, hints, notes
}

// askLoginFailedCond: failed login attempts in the window (the report's login_attempt=failed definition: loginFailedRaw). The window ends are validated
// times (embedded as text).
func askLoginFailedCond(from, to time.Time) string {
	fs, ts := from.UTC().Format("2006-01-02 15:04:05"), to.UTC().Format("2006-01-02 15:04:05")
	return loginFailedRaw("sql_timestamp >= toDateTime64('" + fs + "', 3) AND sql_timestamp <= toDateTime64('" + ts + "', 3)")
}
