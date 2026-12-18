// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The small model sometimes skips the time expression (no from/to in the plan of "DDL in March 2026 ..."). The explicit time expression in the question is resolved here
// by rule and replaces the model's value; if there is no expression the model's stays. Ends are given as an inclusive day
// (resolvePlan adds a day).

var askMonths = map[string]time.Month{
	"ocak": 1, "subat": 2, "mart": 3, "nisan": 4, "mayis": 5, "haziran": 6, "temmuz": 7, "agustos": 8, "eylul": 9, "ekim": 10, "kasim": 11, "aralik": 12,
	"january": 1, "february": 2, "march": 3, "april": 4, "may": 5, "june": 6, "july": 7, "august": 8, "september": 9, "october": 10, "november": 11, "december": 12,
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "sept": 9, "oct": 10, "nov": 11, "dec": 12,
}

var (
	// Year: digits inside an IP/version are not counted (there must be no dot or digit before/after).
	askYearRe = regexp.MustCompile(`(?:^|[^0-9.])((?:19|20)[0-9]{2})(?:$|[^0-9.]|\.(?:$|\s))`)
	askWordRe = regexp.MustCompile(`[a-z]+`)
	// Relative range: "in the last 24 hours", "in the last 7 days", "the last one week", "last 24 hours", "past 2h", "within the last 30 minutes", "in the last 3 months",
	// "within 24 hours". 2.0.95 lab (MCP ask_activity): "Which user ran the most queries in the last 24 hours?" stayed without time because it did not recognise the hour unit,
	// the answer and "Open in report" counted the whole history (23.6 million events).
	askRelLeadRe = regexp.MustCompile(`(?:^|[^a-z0-9])(son|gecen|last|past|within(?:\s+the)?(?:\s+(?:last|past))?|in\s+the\s+(?:last|past)|over\s+the\s+(?:last|past)|during\s+the\s+(?:last|past))\s+(?:([0-9]{1,4}|` + askNumWordAlt + `)\s*)?(` + askRelUnitAlt + `)(?:$|[^a-z0-9])`)
	askRelTailRe = regexp.MustCompile(`(?:^|[^a-z0-9.])([0-9]{1,4}|` + askNumWordAlt + `)\s*(` + askRelUnitAlt + `)\s+(?:icinde|icerisinde|boyunca)(?:$|[^a-z0-9])`)
	askISODayRe  = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)[0-9]{2}-[0-9]{2}-[0-9]{2})(?:$|[^0-9])`)
	askTRDayRe   = regexp.MustCompile(`(?:^|[^0-9.])([0-9]{1,2})[./]([0-9]{1,2})[./]((?:19|20)[0-9]{2})(?:$|[^0-9])`)
)

// Relative range units (including forms with Turkish suffixes) and numbers written in words.
const (
	askRelUnitAlt = `saat(?:te|tir|lik|in)?|dakika(?:da|dir|nin|lik)?|gun(?:de|dur|un|luk|lerde|ler)?|hafta(?:da|dir|nin|lik|larda|lar)?|` +
		`ay(?:da|dir|in|lik|larda|lar)?|yil(?:da|dir|in|lik|larda|lar)?|sene(?:de|dir|nin|lik)?|` +
		`hours?|hrs?|h|minutes?|mins?|days?|d|weeks?|wks?|months?|years?|yrs?`
	askNumWordAlt = `yirmi\s*dort|kirk\s*sekiz|on\s*bes|bir|iki|uc|dort|bes|alti|yedi|sekiz|dokuz|onbes|on|yirmi|otuz|kirk|elli|altmis|doksan|` +
		`twenty[\s-]?four|forty[\s-]?eight|an|a|one|two|three|four|five|six|seven|eight|nine|ten|twelve|fifteen|twenty|thirty|forty|fifty|sixty|ninety`
)

var askNumWords = map[string]int{
	"bir": 1, "iki": 2, "uc": 3, "dort": 4, "bes": 5, "alti": 6, "yedi": 7, "sekiz": 8, "dokuz": 9, "on": 10, "onbes": 15, "yirmi": 20,
	"yirmidort": 24, "kirksekiz": 48, "otuz": 30, "kirk": 40, "elli": 50, "altmis": 60, "doksan": 90,
	"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10,
	"twelve": 12, "fifteen": 15, "twentyfour": 24, "fortyeight": 48, "twenty": 20, "thirty": 30, "forty": 40, "fifty": 50, "sixty": 60, "ninety": 90,
}

// askRelUnit: the root of the unit expression (minute, hour, day, week, month, year).
func askRelUnit(u string) string {
	switch {
	case strings.HasPrefix(u, "saat"), strings.HasPrefix(u, "hour"), strings.HasPrefix(u, "hr"), u == "h":
		return "hour"
	case strings.HasPrefix(u, "dakika"), strings.HasPrefix(u, "min"):
		return "minute"
	case strings.HasPrefix(u, "gun"), strings.HasPrefix(u, "day"), u == "d":
		return "day"
	case strings.HasPrefix(u, "hafta"), strings.HasPrefix(u, "week"), strings.HasPrefix(u, "wk"):
		return "week"
	case strings.HasPrefix(u, "ay"), strings.HasPrefix(u, "month"):
		return "month"
	case strings.HasPrefix(u, "yil"), strings.HasPrefix(u, "sene"), strings.HasPrefix(u, "year"), strings.HasPrefix(u, "yr"):
		return "year"
	}
	return ""
}

// questionRelativeRange: the "last N <unit>" expression. Hours and minutes are counted back from the moment itself (ends with seconds, end = now);
// days, weeks, months and years by calendar day (today included). Forms without a number count as a unit only for hours/minutes ("last hour") and, with "last"/"past", for
// day/week/month/year; "last week", "last month", "geçen ay" mean the previous calendar period (questionTimeRange).
func questionRelativeRange(f string, now time.Time) (from, to string, ok bool) {
	pick := func(lead, num, unitRaw string) (int, string, bool) {
		unit := askRelUnit(unitRaw)
		if unit == "" {
			return 0, "", false
		}
		// Single-letter units (24h, 7d) only with a digit.
		if (unitRaw == "h" || unitRaw == "d") && (num == "" || askNumWords[num] != 0) {
			return 0, "", false
		}
		num = strings.NewReplacer(" ", "", "\t", "", "-", "").Replace(num)
		n := 1
		if num != "" {
			if v, err := strconv.Atoi(num); err == nil {
				n = v
			} else {
				n = askNumWords[num]
			}
		} else {
			// The plural form without a number means "recently" ("in recent days", "in recent months"): it is not a range.
			if strings.Contains(unitRaw, "ler") || strings.Contains(unitRaw, "lar") || strings.HasSuffix(unitRaw, "s") {
				return 0, "", false
			}
			short := unit == "hour" || unit == "minute"
			if !short && lead != "son" && lead != "past" {
				return 0, "", false
			}
			// "last" on its own can also be "the latest" (newest): "last <unit>" without a number only if the question does not say "the latest".
			if lead == "son" && strings.Contains(f, "en son "+unitRaw) {
				return 0, "", false
			}
		}
		if n <= 0 {
			return 0, "", false
		}
		if lead == "gecen" && num == "" {
			return 0, "", false
		}
		return n, unit, true
	}
	n, unit := 0, ""
	if m := askRelLeadRe.FindStringSubmatch(f); m != nil {
		lead := strings.Fields(m[1])[0]
		if strings.HasPrefix(m[1], "within") || strings.HasPrefix(m[1], "in ") || strings.HasPrefix(m[1], "over") || strings.HasPrefix(m[1], "during") {
			lead = "past"
		}
		if v, u, good := pick(lead, m[2], m[3]); good {
			n, unit = v, u
		}
	}
	if unit == "" {
		if m := askRelTailRe.FindStringSubmatch(f); m != nil {
			if v, u, good := pick("past", m[1], m[2]); good {
				n, unit = v, u
			}
		}
	}
	if unit == "" {
		return "", "", false
	}
	today := startOfDayIn(now)
	d := func(t time.Time) string { return t.Format("2006-01-02") }
	ts := func(t time.Time) string { return t.Format("2006-01-02 15:04:05") }
	switch unit {
	case "minute":
		return ts(now.Add(-time.Duration(n) * time.Minute)), ts(now), true
	case "hour":
		return ts(now.Add(-time.Duration(n) * time.Hour)), ts(now), true
	case "week":
		return d(today.AddDate(0, 0, -7*n+1)), d(today), true
	case "month":
		return d(today.AddDate(0, -n, 1)), d(today), true
	case "year":
		return d(today.AddDate(-n, 0, 1)), d(today), true
	default:
		return d(today.AddDate(0, 0, -n+1)), d(today), true
	}
}

var (
	askTRWordDayRe = regexp.MustCompile(`(?:^|[^0-9])([0-9]{1,2})\s+([a-z]+)\s+((?:19|20)[0-9]{2})(?:$|[^0-9])`)
	askENWordDayRe = regexp.MustCompile(`(?:^|[^a-z])([a-z]+)\s+([0-9]{1,2})(?:st|nd|rd|th)?,?\s+((?:19|20)[0-9]{2})(?:$|[^0-9])`)
)

// askExplicitDays: the days written in the question (in order).
func askExplicitDays(f string, loc *time.Location) []time.Time {
	type hit struct {
		at int
		t  time.Time
	}
	var hits []hit
	day := func(at, yy, mm, dd int) {
		if t := time.Date(yy, time.Month(mm), dd, 0, 0, 0, 0, loc); mm >= 1 && mm <= 12 && t.Day() == dd {
			hits = append(hits, hit{at, t})
		}
	}
	month := func(w string) int {
		for name, mo := range askMonths {
			if w == name || (len(name) >= 4 && strings.HasPrefix(w, name) && len(w)-len(name) <= 4) {
				return int(mo)
			}
		}
		return 0
	}
	for _, m := range askISODayRe.FindAllStringSubmatchIndex(f, -1) {
		if t, err := time.ParseInLocation("2006-01-02", f[m[2]:m[3]], loc); err == nil {
			hits = append(hits, hit{m[2], t})
		}
	}
	for _, m := range askTRDayRe.FindAllStringSubmatchIndex(f, -1) { // 10.02.2026 = day.month.year
		dd, _ := strconv.Atoi(f[m[2]:m[3]])
		mm, _ := strconv.Atoi(f[m[4]:m[5]])
		yy, _ := strconv.Atoi(f[m[6]:m[7]])
		day(m[2], yy, mm, dd)
	}
	for _, m := range askTRWordDayRe.FindAllStringSubmatchIndex(f, -1) { // 1 ocak 2026
		if mo := month(f[m[4]:m[5]]); mo != 0 {
			dd, _ := strconv.Atoi(f[m[2]:m[3]])
			yy, _ := strconv.Atoi(f[m[6]:m[7]])
			day(m[2], yy, mo, dd)
		}
	}
	for _, m := range askENWordDayRe.FindAllStringSubmatchIndex(f, -1) { // January 1, 2026
		if mo := month(f[m[2]:m[3]]); mo != 0 {
			dd, _ := strconv.Atoi(f[m[4]:m[5]])
			yy, _ := strconv.Atoi(f[m[6]:m[7]])
			day(m[2], yy, mo, dd)
		}
	}
	slices.SortFunc(hits, func(a, b hit) int { return a.at - b.at })
	out := make([]time.Time, len(hits))
	for i, h := range hits {
		out[i] = h.t
	}
	return out
}

var (
	// ISO date + time (folded text: "t"/"z" lower case): 2026-11-11t21:00z, 2026-11-11 21:00:05.123+03:00, 2026-11-11 21:00 utc.
	askISOInstantRe = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)[0-9]{2})-([0-9]{2})-([0-9]{2})[t ]\s*([0-9]{1,2}):([0-9]{2})(?::([0-9]{2})(?:[.,][0-9]+)?)?(\s*(?:z|utc|gmt)(?:[^a-z]|$)|\s*[+-][0-9]{2}:?[0-9]{2})?`)
	// day.month.year + time: 11.11.2026 21:00, 11/11/2026 21:00:05.
	askTRInstantRe = regexp.MustCompile(`(?:^|[^0-9.])([0-9]{1,2})[./]([0-9]{1,2})[./]((?:19|20)[0-9]{2})\s+([0-9]{1,2}):([0-9]{2})(?::([0-9]{2}))?(\s*(?:z|utc|gmt)(?:[^a-z]|$)|\s*[+-][0-9]{2}:?[0-9]{2})?`)
	askZoneOffRe   = regexp.MustCompile(`([+-])([0-9]{2}):?([0-9]{2})`)
)

// questionExplicitInstants: instants written with their time in the question. Two instants (or an instant + a date) are a range; a date
// joins as the start/end of that day. A single instant, from that instant to now ("since 2026-11-11 21:00"). If no zone is written it is the display time zone (the position of now); if Z/UTC/
// +03:00 is written it is that instant. The ends have seconds: resolvePlan adds no day, the report counts both ends as included.
func questionExplicitInstants(f string, now time.Time) (from, to string, ok bool) {
	loc := now.Location()
	type inst struct {
		lo, hi time.Time
	}
	var hits []inst
	blank := []byte(f)
	zone := func(z string) *time.Location {
		z = strings.TrimSpace(z)
		switch {
		case z == "":
			return loc
		case strings.HasPrefix(z, "z"), strings.HasPrefix(z, "utc"), strings.HasPrefix(z, "gmt"):
			return time.UTC
		}
		m := askZoneOffRe.FindStringSubmatch(z)
		if m == nil {
			return loc
		}
		h, _ := strconv.Atoi(m[2])
		mi, _ := strconv.Atoi(m[3])
		off := h*3600 + mi*60
		if m[1] == "-" {
			off = -off
		}
		return time.FixedZone("", off)
	}
	add := func(span []int, yy, mm, dd, hh, mi, ss int, z string) {
		zl := zone(z)
		t := time.Date(yy, time.Month(mm), dd, hh, mi, ss, 0, zl)
		if mm < 1 || mm > 12 || t.Day() != dd || hh > 23 || mi > 59 || ss > 59 {
			return
		}
		hits = append(hits, inst{t, t})
		for i := span[0]; i < span[1] && i < len(blank); i++ {
			blank[i] = ' '
		}
	}
	atoi := func(v string) int { n, _ := strconv.Atoi(v); return n }
	for _, m := range askISOInstantRe.FindAllStringSubmatchIndex(f, -1) {
		g := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return f[m[2*i]:m[2*i+1]]
		}
		add([]int{m[2], m[1]}, atoi(g(1)), atoi(g(2)), atoi(g(3)), atoi(g(4)), atoi(g(5)), atoi(g(6)), g(7))
	}
	for _, m := range askTRInstantRe.FindAllStringSubmatchIndex(string(blank), -1) {
		b := string(blank)
		g := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return b[m[2*i]:m[2*i+1]]
		}
		add([]int{m[2], m[1]}, atoi(g(3)), atoi(g(2)), atoi(g(1)), atoi(g(4)), atoi(g(5)), atoi(g(6)), g(7))
	}
	if len(hits) == 0 {
		return "", "", false
	}
	// Dates without time also join the range (day start ... day end).
	for _, d := range askExplicitDays(string(blank), loc) {
		hits = append(hits, inst{d, d.AddDate(0, 0, 1).Add(-time.Second)})
	}
	lo, hi := hits[0].lo, hits[0].hi
	for _, h := range hits[1:] {
		if h.lo.Before(lo) {
			lo = h.lo
		}
		if h.hi.After(hi) {
			hi = h.hi
		}
	}
	if len(hits) == 1 { // tek an: o andan bu yana
		hi = now
		if !hi.After(lo) {
			return "", "", false
		}
	}
	ts := func(t time.Time) string { return t.In(loc).Format("2006-01-02 15:04:05") }
	return ts(lo), ts(hi), true
}

// Month names that can also be a name or an ordinary word ("Kasım" is a person, "may" a verb) count as a month only if a year is next to them.
var askAmbiguousMonths = map[string]bool{"may": true, "kasim": true, "ekim": true, "ocak": true, "aralik": true, "mar": true, "jan": true}

func questionTimeRange(q string, now time.Time) (from, to string, ok bool) {
	f := askFold(q)
	d := func(t time.Time) string { return t.Format("2006-01-02") }
	today := startOfDayIn(now)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())

	// Explicit times with hours ("2026-11-11T21:00Z - 2026-11-12T21:00Z", "from 2026-11-11 21:00 to 2026-11-12 09:30", "+03:00") are the instant itself: not rounded to the day.
	// 2.0.96 lab (MCP ask_activity): only the date part of the ISO range was read, when pulled to the day start in the display time zone the report started a day
	// earlier (2026-11-10 21:00Z).
	if from, to, ok := questionExplicitInstants(f, now); ok {
		return from, to, true
	}
	// Explicit dates (2026-01-01, 01.01.2026, "1 ocak 2026", "January 1, 2026"): two dates are a range ("between 1 January 2026 and 15 February 2026";
	// on the 2.0.53 lab only January was read), a single date is that day.
	if days := askExplicitDays(f, now.Location()); len(days) > 0 {
		lo, hi := days[0], days[0]
		for _, t := range days[1:] {
			if t.Before(lo) {
				lo = t
			}
			if t.After(hi) {
				hi = t
			}
		}
		return d(lo), d(hi), true
	}
	year := 0
	if m := askYearRe.FindStringSubmatch(f); m != nil {
		year, _ = strconv.Atoi(m[1])
	}
	var month time.Month
	for _, w := range askWordRe.FindAllString(f, -1) {
		// Turkish suffixed forms: "martta", "nisanda", "subatta"; short English names only if a whole word (like "mar", "may").
		for name, mo := range askMonths {
			if w == name || (len(name) >= 4 && strings.HasPrefix(w, name) && len(w)-len(name) <= 4) {
				if year == 0 && askAmbiguousMonths[name] {
					continue
				}
				month = mo
				break
			}
		}
		if month != 0 {
			break
		}
	}
	switch {
	case month != 0:
		y := year
		if y == 0 { // a month without a year: the current year, the previous year if the month has not come yet
			y = now.Year()
			if month > now.Month() {
				y--
			}
		}
		s := time.Date(y, month, 1, 0, 0, 0, 0, now.Location())
		return d(s), d(s.AddDate(0, 1, -1)), true
	case year != 0:
		return strconv.Itoa(year) + "-01-01", strconv.Itoa(year) + "-12-31", true
	}
	if from, to, ok := questionRelativeRange(f, now); ok {
		return from, to, true
	}
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(f, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("gecen ay", "last month", "previous month"):
		pe := monthStart.AddDate(0, 0, -1)
		return d(time.Date(pe.Year(), pe.Month(), 1, 0, 0, 0, 0, now.Location())), d(pe), true
	case has("bu ay", "this month"):
		return d(monthStart), d(today), true
	case has("gecen yil", "gecen sene", "last year", "previous year"):
		y := strconv.Itoa(now.Year() - 1)
		return y + "-01-01", y + "-12-31", true
	case has("bu yil", "bu sene", "this year"):
		return strconv.Itoa(now.Year()) + "-01-01", d(today), true
	case has("gecen hafta", "last week"):
		// The previous CALENDAR week (Monday to Sunday), the pair of "this week" below (a follow-up "last week?" after "this week" must not overlap it). "Last 7 days" stays a rolling range.
		wd := (int(now.Weekday()) + 6) % 7 // Monday start
		thisMonday := today.AddDate(0, 0, -wd)
		return d(thisMonday.AddDate(0, 0, -7)), d(thisMonday.AddDate(0, 0, -1)), true
	case has("bu hafta", "this week"):
		wd := (int(now.Weekday()) + 6) % 7 // Monday start
		return d(today.AddDate(0, 0, -wd)), d(today), true
	case has("dunden beri", "dunden bu yana", "dunden itibaren", "since yesterday"):
		return d(today.AddDate(0, 0, -1)), d(today), true
	case has("day before yesterday", "evvelsi gun", "evvelki gun"): // absolute: the day before yesterday (a follow-up "the day before" is relative: assistant_followup_relative.go)
		y := today.AddDate(0, 0, -2)
		return d(y), d(y), true
	case has("dunku", "yesterday") || askDunWordRe.MatchString(f):
		y := today.AddDate(0, 0, -1)
		return d(y), d(y), true
	case has("bugun", "today"):
		return d(today), d(today), true
	}
	return "", "", false
}

// askDunWordRe: the Turkish "yesterday" (dun, with a diaeresis on the u) as a word, with punctuation after it too ("peki dun?"): the earlier forms needed a space or the end of the text.
var askDunWordRe = regexp.MustCompile(`(^|[^a-z0-9])dun([^a-z0-9]|$)`)

// questionGroupBy: the grouping dimension of a question with "most / top" (if the model skips it or chooses a wrong answer form).
// First the words after "most" are looked at: what is counted is there; at the end of the noun phrase in Turkish ("the user who accessed the most tables"),
// at the start in English ("top users on server X"). 2.0.52 lab: "the users who work the most on server 192.0.2.171" was grouped by server because the word server
// came first. strong=true: the dimension is written after "most", replaces the dimension the model chose. If there is no dimension
// word, "user" (most ... who).
func questionGroupBy(q string) (dim string, strong bool) {
	// Words in an SQL command are not dimensions ("the user who does the most drop table" is by user, not by table).
	q = askSQLWordRe.ReplaceAllString(askSQLPhraseRe.ReplaceAllString(q, " "), " ")
	f := " " + strings.Join(askWordRe.FindAllString(askFold(q), -1), " ") + " "
	at, turkish := -1, false
	for _, m := range []string{" en cok ", " en fazla ", " most ", " top "} {
		if i := strings.Index(f, m); i >= 0 && (at < 0 || i < at) {
			at, turkish = i+len(m)-1, strings.HasPrefix(m, " en ")
		}
	}
	if at < 0 {
		return "", false
	}
	if d := askDimWord(f[at:], turkish); d != "" {
		return d, true
	}
	if d := askDimWord(f, false); d != "" {
		return d, false
	}
	return "user", false
}

// askDimWords: dimension words (word start; starts with a space).
var askDimWords = []struct {
	dim   string
	words []string
}{
	{"object", []string{" tablo", " table", " nesne", " object", " koleksiyon", " collection"}},
	{"database", []string{" veritaban", " database", " sema ", " schema"}},
	{"server", []string{" sunucu", " server", " instance"}},
	{"client", []string{" istemci", " client", " ip ", " adres", " kaynak ip"}},
	{"program", []string{" program", " uygulama", " application", " app "}},
	{"operation", []string{" komut", " islem tur", " operation", " command", " sql tur", " verb"}},
	{"user", []string{" kullanici", " kim ", " kimler", " user", " who ", " hesap", " account"}},
}

// askDimWord: the dimension of the first (last=true: last) dimension word in the text; "" if none.
func askDimWord(f string, last bool) string {
	best, pos := "", -1
	for _, d := range askDimWords {
		for _, w := range d.words {
			i := strings.Index(f, w)
			if last {
				i = strings.LastIndex(f, w)
			}
			if i >= 0 && (pos < 0 || !last && i < pos || last && i > pos) {
				best, pos = d.dim, i
			}
		}
	}
	return best
}

var (
	askSQLPhraseRe = regexp.MustCompile(`(?i)\b(drop|create|alter|truncate)\s+(table|database|user|login|role|server\s+role|view|procedure|proc|index|schema|trigger|function|tablespace)\b`)
	askSQLWordRe   = regexp.MustCompile(`(?i)\b(grant|revoke|xp_cmdshell|shutdown|backup\s+database|restore\s+database|bulk\s+insert|openrowset|load\s+data)\b`)
)

// questionSQLPhrases: SQL commands written explicitly in the question ("drop table", "GRANT", "xp_cmdshell"). If the model does not write them in its plan they are added to
// sql_contains (2.0.31 lab: the plan of "when did ROOT drop table?" had no command).
func questionSQLPhrases(q string) []string {
	var out []string
	for _, m := range askSQLPhraseRe.FindAllStringSubmatch(q, -1) {
		out = append(out, strings.ToUpper(m[1]+" "+strings.Join(strings.Fields(m[2]), " ")))
	}
	for _, m := range askSQLWordRe.FindAllStringSubmatch(q, -1) {
		out = append(out, strings.ToUpper(strings.Join(strings.Fields(m[1]), " ")))
	}
	return uniqStrings(out)
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

var (
	askFailedRe    = regexp.MustCompile(`\b(basarisiz\w*|hata\w*|failed|failing|fail|failures?|errors?|erroneous|unsuccessful|reddedil\w*|denied)\b`)
	askViolationRe = regexp.MustCompile(`\b(ihlal\w*|violation\w*|alarm\w*|politika\w*|polic(y|ies))\b`)
	askLoneDDLRe   = regexp.MustCompile(`\b(drop|create|alter|truncate)\b`)
	askLastRe      = regexp.MustCompile(`\b(en son|son kez|son defa|most recent\w*|last time|latest)\b`)
	askFirstRe     = regexp.MustCompile(`\b(ilk kez|ilk defa|ilk olarak|ilk ne zaman|en ilk|first time|first)\b`)
	// askCountRe / askWhenRe: the answer shape the question itself asks for ("kac", "how many"; "ne zaman", "when"), read on the folded text.
	askCountRe = regexp.MustCompile(`\b(kac|how many|how often|number of|count of|sayisi\w*|adedi\w*)\b`)
	askWhenRe  = regexp.MustCompile(`\b(ne zaman|when)\b`)
)

// questionAnswerShape: the answer shape the question names by its own words: "count" (how many), "when" (when did) or "" (not readable). The
// first / last / top shapes are decided by guardAssistantPlan (askFirstRe, askLastRe, group by); this is the rule-based path's read of the rest, so a
// model-less plan keeps the count intent instead of falling back to a list (2.0.140 R11-1).
func questionAnswerShape(q string) string {
	f := askFold(q)
	switch {
	case askCountRe.MatchString(f):
		return "count"
	case askWhenRe.MatchString(f):
		return "when"
	}
	return ""
}

// askOpHintRe: an operation class or a read verb explicitly in the question (2.0.39 golden questions: the plans of "last month's DMLs" and "reading the maas table"
// had no operation type).
var askOpHintRe = []struct {
	re *regexp.Regexp
	op string
}{
	{regexp.MustCompile(`\bdml\w*`), "dml"},
	{regexp.MustCompile(`\bddl\w*`), "ddl"},
	{regexp.MustCompile(`\bdcl\w*`), "dcl"},
	{regexp.MustCompile(`\b(okuyan\w*|okumus\w*|okudu\w*|okunan\w*|okuma\w*|reads?|reading)\b`), "select"},
	// An explicitly written verb (2.0.53 lab: the plan of "UPDATEs made to the salary table" had no operation type; INSERT and DESC were also counted).
	{regexp.MustCompile(`\b(update\w*|guncelle\w*|guncellen\w*)`), "update"},
	{regexp.MustCompile(`\b(insert\w*|ekleme\w*|eklenen\w*|ekleyen\w*|ekledi\w*|eklenmis\w*)`), "insert"},
	{regexp.MustCompile(`\b(delete\w*|silme\w*|silinen\w*|silen\w*|sildi\w*|silmis\w*|silin\w*)`), "delete"},
	// Running xp_cmdshell is a procedure call (EXEC class); other commands named (configuration lists) are not counted.
	{regexp.MustCompile(`\bxp_cmdshell\b`), "exec"},
	// 2.0.140 lab round 7 (F5): the local model dropped the operation of "kac SELECT" and "kac EXECUTE". The explicit verb is the operation
	// (SELECT/SECME, EXEC/EXECUTE/CALL); a bare "calistir" is NOT (it is "ran a query"): only next to a procedure word.
	{regexp.MustCompile(`\b(select\w*|secme\w*)`), "select"},
	{regexp.MustCompile(`\b(exec|execs|execute\w*|executing|execution\w*)\b`), "exec"},
	{regexp.MustCompile(`\b(prosedur\w*|yordam\w*|procedure\w*|stored\s+proc\w*)\b[^.?!]{0,40}\b(calistir\w*|cagir\w*|cagri\w*|run\w*|call\w*|invok\w*)`), "exec"},
	{regexp.MustCompile(`\b(calistir\w*|cagir\w*|cagri\w*|run\w*|call\w*|invok\w*)\b[^.?!]{0,40}\b(prosedur\w*|yordam\w*|procedure\w*|stored\s+proc\w*)`), "exec"},
}

// applyQuestionHints: explicit expressions the small model skipped (2.0.32 lab): "failed/error" -> failed_only; "last" -> last; "first time" -> first;
// "DML/DDL/DCL", "reading", explicitly written UPDATE/INSERT/DELETE ("updating", "deleted") -> operation type.
func applyQuestionHints(p *assistantPlan, q string) {
	f := askFold(q)
	for _, op := range namedOpsOf(f) {
		if !slices.Contains(p.Operations, op) {
			p.Operations = append(p.Operations, op)
		}
	}
	// If the question writes only a specific DML verb, the "dml" class filter the model added must not widen it.
	if !askOpHintRe[0].re.MatchString(f) && (slices.Contains(p.Operations, "update") || slices.Contains(p.Operations, "insert") || slices.Contains(p.Operations, "delete")) {
		p.Operations = slices.DeleteFunc(p.Operations, func(o string) bool { return o == "dml" })
	}
	// "Failed" and "policy violation" only if the question says so (2.0.53 lab: the plan of "... DROP commands" had both, the answer was 0).
	// Violation rows have no success state: when both are asked only violation stays (the report opens that way too).
	p.FailedOnly = askFailedRe.MatchString(f)
	p.ViolationsOnly = askViolationRe.MatchString(f)
	if p.ViolationsOnly {
		p.FailedOnly = false
	}
	// A DDL verb written on its own ("DROP commands"); expressions like "drop table" are searched separately as an SQL command.
	rest := askSQLPhraseRe.ReplaceAllString(f, " ")
	for _, m := range askLoneDDLRe.FindAllStringSubmatch(rest, -1) {
		if !slices.Contains(p.Operations, m[1]) {
			p.Operations = append(p.Operations, m[1])
		}
	}
	switch {
	case askLastRe.MatchString(f):
		p.Answer = "last"
	case askFirstRe.MatchString(f):
		p.Answer = "first"
	}
}

// narrowOpClasses: a question that names one command ("kac GRANT", "DROP komutlari") and not the class must not be widened by the class the model
// chose: "dcl" would also count REVOKE and DENY, a different number. Runs after sqlToOps, which turns the command the question names into an operation.
// 2.0.140 small9.
func narrowOpClasses(p *assistantPlan, q string) {
	named := namedOpsOf(askFold(q))
	for class, verbs := range map[string][]string{"dcl": {"grant", "revoke"}, "ddl": {"create", "alter", "drop", "truncate"}} {
		if slices.Contains(p.Operations, class) && !slices.Contains(named, class) && slices.ContainsFunc(verbs, func(v string) bool { return slices.Contains(p.Operations, v) }) {
			p.Operations = slices.DeleteFunc(p.Operations, func(o string) bool { return o == class })
		}
	}
}

// sqlToOps: if a one-word command ("GRANT", "INSERT") is searched in the SQL text it also matches inside other statements (2.0.33 lab: a SELECT that
// had the word GRANT became the "last GRANT"). Such an entry is turned into an operation type filter (verb or first keyword).
func sqlToOps(p *assistantPlan) {
	keep := p.SQLContains[:0:0]
	for _, x := range p.SQLContains {
		w := strings.ToLower(strings.TrimSpace(x))
		if !strings.ContainsAny(w, " \t") && slices.Contains(assistantOps, w) {
			if !slices.Contains(p.Operations, w) {
				p.Operations = append(p.Operations, w)
			}
			continue
		}
		keep = append(keep, x)
	}
	p.SQLContains = keep
}
