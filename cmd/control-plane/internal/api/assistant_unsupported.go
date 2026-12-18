// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// "Create with AI" (2.0.119): the Q&A engine builds filters (user, database, table, operation type, failed, violation, time, "most") and
// since WP-E2 concepts (assistant_concepts.go: off-hours / weekend, sensitive objects, row count, service account, dormant, login
// sequence). If there is a concept in the question that still cannot be built (no applied filter), if silently ignored the user would take the wrong report for the right one: the answer carries
// a "not applied" note, the UI shows a warning label. No model is used (defined, testable rules).

// askNote: the short note added to the answer (a request not applied to the report, or a hint).
type askNote struct {
	Key  string `json:"key"`
	Text Loc    `json:"text"`
}

var askUnsupportedRules = []struct {
	key string
	// filter: the filter key that applies this concept (if present no note); if "" the concept is not supported at all.
	filter string
	re     *regexp.Regexp
	tr     string
	en     string
}{
	{"business_hours", "offhours", regexp.MustCompile(`mesai|calisma saat|business hours|after.?hours|off.?hours|outside (of )?(the )?(business|office|working)|gece |at night|hafta sonu|weekend`),
		"mesai saati / saat aralığı (yalnız “mesai dışı”, “hafta sonu”, “mesai içi” desteklenir)", "business-hours / time-of-day condition (only “outside business hours”, “weekend”, “inside business hours” are supported)"},
	{"sensitive", "sensitive", regexp.MustCompile(`hassas|sensitive|kisisel veri|personal data|\bpii\b`),
		"hassas veri sınıfı (hassas tablo/sütun)", "sensitive-data class (sensitive tables/columns)"},
	{"row_count", "rows", regexp.MustCompile(`\d[\d.,]*\s*(rows?|satir|kayit)|\bbulk\b|toplu|large result|buyuk sonuc|dumps?\b|disa aktar|export`),
		"satır sayısı / toplu okuma eşiği (bir sayı verin, örn. “100.000'den fazla satır”; “en az / az” gibi üst sınırlar desteklenmez)", "row-count / bulk-read threshold (give a number such as “over 100,000 rows”; upper bounds are not supported)"},
	{"dormant", "dormant", regexp.MustCompile(`dormant|inactive|unused|rarely|little (recent )?activity|az (etkinlik|aktivite)|uyku|pasif hesap|kullanilmayan`),
		"uykudaki / az etkin hesap", "dormant / low-activity account"},
	// Change record matching is in PostgreSQL (change_matches: the Go matcher, ticket sources); it cannot be cheaply joined with ClickHouse rows
	// and a limited log_id list would give an incomplete result: deliberately not supported.
	{"change_record", "", regexp.MustCompile(`change record|change ticket|change request|without (an? )?(approved|change)|not approved|degisiklik (kayd|talep)|onaysiz|kayitsiz`),
		"değişiklik kaydı eşleşmesi (Değişiklik uyumu sayfasında)", "change-record matching (see the Change reconciliation page)"},
	{"sequence", "sequence", regexp.MustCompile(`followed by|ardindan|ardisik|sonrasinda ba[sş]ari|then (a )?success|same client|ayni istemci`),
		"ardışık olay deseni (yalnız “başarısız girişin ardından başarılı giriş” desteklenir)", "event-sequence pattern (only “failed logins followed by a successful login” is supported)"},
	{"service_accounts", "accounts", regexp.MustCompile(`service account|non.?service|servis (disi|hesa[pb])|human account|kisi hesa[pb]|people not applications`),
		"servis / kişi hesabı ayrımı", "service-vs-person account distinction"},
}

// askUnsupportedNotes: the concepts in the question that the engine does not apply (in order, without repetition). If the plan has a filter that applies the concept (even if the user
// removed it) no note; if it could not be applied while building the concept (extra: e.g. the directory is not connected) its own text is used.
func askUnsupportedNotes(question string, plan askPlan, extra []askNote) []askNote {
	f := askFold(question)
	applied := map[string]bool{}
	for _, fl := range plan.Filters {
		applied[fl.Key] = true
	}
	var out []askNote
	for _, r := range askUnsupportedRules {
		if r.filter != "" && applied[r.filter] {
			continue
		}
		custom := false
		for _, n := range extra {
			if n.Key == r.key {
				out = append(out, n)
				custom = true
			}
		}
		if custom {
			continue
		}
		if r.re.MatchString(f) {
			out = append(out, askNote{Key: r.key, Text: Loc{
				TR: fmt.Sprintf("Uygulanmadı: %s. Asistan bu kavramı süzgeç olarak kuramıyor; rapor onsuz hazırlandı.", r.tr),
				EN: fmt.Sprintf("Not applied: %s. The assistant cannot turn this into a filter; the report was built without it.", r.en)}})
		}
	}
	return append(out, askUncoveredConstraints(f, plan, out)...)
}

// ---- general safety net (fix120-c) ----
//
// Every meaningful constraint in the sentence must be either an applied filter label or a visible "Not applied" label; it cannot be silently dropped, nor replaced with a neighbouring
// concept (2.0.119 lab: "more than 5 failed logins" -> "failed SQL commands", the threshold and the login concept had vanished). The rule is
// per form, not per concept: the login word, number + comparison, "single / same + client/user/server". If the plan has no filter (or grouping) that explains these
// a note is produced.

var (
	reNetLogin = regexp.MustCompile(`\b(log ?-?in|logins?|logon|sign ?-?in|signin|authenticat\w*|giris\w*|oturum\w*|kimlik dogrula\w*)\b`)
	// Number + comparison: "more than 5", "more than 5", "at least 3", ">= 10", "5+".
	reNetCmpA = regexp.MustCompile(`(\d[\d.,]*)\s*(?:'\s*\w{0,3}\s*)?(?:(?:den|dan|ten|tan)\s+)?(fazla|az|uzeri|ustu|altinda|asan|asarak|yuksek|dusuk|or more|or fewer|or less|and above|and over|veya fazla|veya az|ve uzeri|ve alti)\b`)
	reNetCmpB = regexp.MustCompile(`\b(more than|fewer than|less than|greater than|higher than|lower than|over|above|below|under|exceed\w*|at least|at most|minimum|maximum|en az|min|max)\s+(\d[\d.,]*)`)
	reNetCmpC = regexp.MustCompile(`(>=|<=|>|<)\s*(\d[\d.,]*)|(\d[\d.,]*)\s*\+`)
	reNetUnit = regexp.MustCompile(`^\W{0,3}(?:'?\w{0,3}\s+)?(?:days?|weeks?|months?|years?|hours?|minutes?|gun\w*|hafta\w*|ay\b|aylar\w*|yil\w*|saat\w*|dakika\w*|rows?|satir\w*|kayit\w*|records?)`)
	// "single / same" + a client-user-server word (at most one word between: "a single client", "a single client IP").
	reNetSingle = regexp.MustCompile(`\b(?:single|same|tek|ayni)\s+(?:(?:one|bir|distinct|unique)\s+)?(client|clients|ip|host|machine|address|istemci\w*|kaynak|adres\w*|makine\w*|user|users|account|kullanici\w*|hesap\w*|server|servers|sunucu\w*|source)\b`)
)

func askSingleDimOf(word string) string {
	switch {
	case strings.HasPrefix(word, "user"), strings.HasPrefix(word, "kullanici"), strings.HasPrefix(word, "account"), strings.HasPrefix(word, "hesap"):
		return "user"
	case strings.HasPrefix(word, "server"), strings.HasPrefix(word, "sunucu"):
		return "server"
	}
	return "client"
}

// questionSingleDim: the dimension of an expression like "a single client IP", "a single user" (client | user | server); "" if none.
func questionSingleDim(question string) string {
	if m := reNetSingle.FindStringSubmatch(askFold(question)); m != nil {
		return askSingleDimOf(m[1])
	}
	return ""
}

func askPlanHasFilter(plan askPlan, keys ...string) bool {
	for _, f := range plan.Filters {
		for _, k := range keys {
			if f.Key == k {
				return true
			}
		}
	}
	return false
}

// askUncoveredConstraints: f is the folded question; have: the rule-based notes (the same concept is not said twice).
func askUncoveredConstraints(f string, plan askPlan, have []askNote) []askNote {
	has := func(key string) bool {
		for _, n := range have {
			if n.Key == key {
				return true
			}
		}
		return false
	}
	var out []askNote
	add := func(key, tr, en string) {
		out = append(out, askNote{Key: key, Text: Loc{
			TR: fmt.Sprintf("Uygulanmadı: %s. Asistan bunu süzgeç olarak kuramıyor; rapor onsuz hazırlandı.", tr),
			EN: fmt.Sprintf("Not applied: %s. The assistant cannot turn this into a filter; the report was built without it.", en)}})
	}
	// Login events: covers only login filters (failed login, login sequence).
	if reNetLogin.MatchString(f) && !askPlanHasFilter(plan, "loginfailed", "sequence") && !has("sequence") {
		add("login", "giriş (oturum açma) olayları", "login events")
	}
	// Number threshold: only a row count filter covers a threshold; numbers followed by a time/row unit are not thresholds.
	if !askPlanHasFilter(plan, "rows") && !has("row_count") {
		if phrase := askFindThreshold(f); phrase != "" {
			add("threshold", fmt.Sprintf("sayı eşiği (“%s”); gruplu eşik desteklenmiyor", phrase), fmt.Sprintf("count threshold (“%s”); grouped thresholds are not supported", phrase))
		}
	}
	// Single / same client-user-server: a grouping, the relevant filter or a login sequence covers it.
	if m := reNetSingle.FindStringSubmatch(f); m != nil {
		dim := askSingleDimOf(m[1])
		covered := plan.GroupBy == dim || askPlanHasFilter(plan, dim) || (dim == "client" && (askPlanHasFilter(plan, "sequence") || has("sequence")))
		if !covered {
			add("single", fmt.Sprintf("“%s” kısıtı (tek bir istemci / kullanıcı / sunucu)", strings.TrimSpace(m[0])), fmt.Sprintf("the “%s” constraint (a single client / user / server)", strings.TrimSpace(m[0])))
		}
	}
	return out
}

// askFindThreshold: the first number threshold expression in the question (folded text); "" if none.
func askFindThreshold(f string) string {
	check := func(loc []int, numEnd int) string {
		if reNetUnit.MatchString(f[numEnd:]) {
			return ""
		}
		return strings.TrimSpace(f[loc[0]:min(loc[1], loc[0]+40)])
	}
	for _, re := range []*regexp.Regexp{reNetCmpA, reNetCmpB} {
		for _, loc := range re.FindAllStringSubmatchIndex(f, -1) {
			// A: number group 1, then a comparison; B: a comparison, then number group 2.
			end := loc[3]
			if re == reNetCmpB {
				end = loc[5]
			}
			if re == reNetCmpA {
				// "more than 5": look for the unit after the comparison word ("more than 7 days" the unit comes right after the number).
				if reNetUnit.MatchString(f[loc[3]:]) {
					continue
				}
				if p := check(loc, loc[1]); p != "" {
					return p
				}
				continue
			}
			if p := check(loc, end); p != "" {
				return p
			}
		}
	}
	for _, loc := range reNetCmpC.FindAllStringSubmatchIndex(f, -1) {
		end := loc[1]
		if p := check(loc, end); p != "" {
			return p
		}
	}
	return ""
}

// askRuleBasedPlan: when no model answers at all (there is no local model either), a deterministic plan from the question: operation type, failed/violation, time, SQL
// command, engine, the "most" dimension come from the question rules; user/server names are matched from the dictionary in askInner.
//
// 2.0.140 R11-1: the plan runs through the same guards as a model plan (guardAssistantPlan: operation, time range, user, engine, first/last/top), and the answer
// shape the question names ("kac ...", "how many ...") is kept: a count question takes the fast facts path instead of a one-year list. A question whose
// shape cannot be read stays a list.
func askRuleBasedPlan(question string, now time.Time) (assistantPlan, error) {
	p, err := parseAssistantPlan(`{"answer":"list"}`, question, now)
	if err != nil {
		return p, err
	}
	if p.Answer == "list" {
		if shape := questionAnswerShape(question); shape != "" {
			p.Answer = shape
		}
	}
	return p, nil
}

// askWhereText: the conditions the plan applies to the activity record, as readable text with the values substituted
// ("Show the query", 2.0.119). For display only; the running query is parameterised (the cond/args values of the filters).
func askWhereText(plan askPlan, ignore map[string]bool) string {
	lit := func(v any) string {
		switch x := v.(type) {
		case string:
			return "'" + strings.ReplaceAll(strings.ReplaceAll(x, `\`, `\\`), "'", `\'`) + "'"
		case []string:
			// Long lists (sensitive group members, service accounts) are shortened on screen; the running query is parameterised.
			n := len(x)
			if n > 6 {
				x = x[:5]
			}
			parts := make([]string, 0, len(x)+1)
			for _, s := range x {
				s = strings.ReplaceAll(s, "\x1f", " · ")
				parts = append(parts, "'"+strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "'", `\'`)+"'")
			}
			if n > len(x) {
				parts = append(parts, fmt.Sprintf("… (+%d)", n-len(x)))
			}
			return "(" + strings.Join(parts, ", ") + ")"
		case time.Time:
			return "'" + x.UTC().Format("2006-01-02 15:04:05") + "'"
		default:
			return fmt.Sprint(x)
		}
	}
	var conds []string
	if bc := askBaseCond(plan, ignore); bc != "" {
		conds = append(conds, bc)
	}
	for _, f := range plan.Filters {
		if ignore[f.Key] || f.cond == "" {
			continue
		}
		c, i := f.cond, 0
		var b strings.Builder
		inQ, esc := false, false
		for _, r := range c {
			// A "?" inside quotes ("(?i)" in regular expressions) is not a placeholder.
			switch {
			case esc:
				esc = false
			case r == '\\' && inQ:
				esc = true
			case r == '\'':
				inQ = !inQ
			}
			if r == '?' && !inQ && i < len(f.args) {
				b.WriteString(lit(f.args[i]))
				i++
				continue
			}
			b.WriteRune(r)
		}
		conds = append(conds, b.String())
	}
	if len(conds) == 0 {
		return ""
	}
	return "SELECT … FROM global_db_activity_logs\nWHERE " + strings.Join(conds, "\n  AND ")
}
