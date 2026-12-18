// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net"
	"regexp"
	"strings"
	"sync/atomic"
)

// objectLookupTableReady: guardium_object_lookup was created/verified in this process (ensureObjectLookup). Only then does the text search filter
// object names from this table; otherwise the old joinGet expression is used.
var objectLookupTableReady atomic.Bool

// Free search on the report screen (2.0.105; term rules 2.0.140). If a term looks like an identity (session id, log_id, IP, user:) it is searched with an EXACT
// match in the relevant column; everything else is text: a substring insensitive to case and Turkish i in SQL, user, object, client IP and database name
// (report_fold.go: İ, I, ı -> i; Ş/ş, Ç/ç, Ğ/ğ, Ö/ö, Ü/ü). Text rule (2.0.140): ALL the unquoted words must appear (order and column irrelevant); text inside double
// quotes is an exact phrase ("drop table"; still case-insensitive). In the old search the whole text was a single expression; someone who typed several words could not find anything.
//
// Identity forms (automatically if no prefix is written):
//   - UUID                          -> log_id
//   - IPv4 / IPv6                   -> client_ip, server_ip, analyzed_client_ip
//   - digits only, at least 6 digits -> session_id (Guardium session ids are 18 digits; short numbers can appear in SQL so they stay text)
// Prefixes (case does not matter): session: / sid:, id: / log: / log_id:, ip:, user: / db_user:, text: / sql:.
// A search containing quotes is always text: to search for an identity-like value in SQL write "...".

type reportSearchKind string

const (
	reportSearchNone    reportSearchKind = ""
	reportSearchText    reportSearchKind = "text"
	reportSearchSession reportSearchKind = "session"
	reportSearchLogID   reportSearchKind = "log_id"
	reportSearchIP      reportSearchKind = "ip"
	reportSearchUser    reportSearchKind = "user"
)

type reportSearch struct {
	Kind reportSearchKind
	Term string
	// Terms: the terms in a text search (all must match; order irrelevant). A term inside quotes is an exact phrase ("login failed"), unquoted
	// words are separate terms. Term is the value for identity types; for text it is the single-line display of the terms (quotes are kept).
	Terms []string
}

// reportSearchMaxTerms: the most terms in a search (SQL size limit).
const reportSearchMaxTerms = 8

// splitSearchTerms: "login "guardium cas" foo" -> [login, guardium cas, foo]. Inside quotes an exact phrase (inner spaces kept), unquoted text
// is split on whitespace. An unclosed quote is ignored (the remaining text becomes a word).
func splitSearchTerms(q string) []string {
	var out []string
	rs := []rune(q)
	var word strings.Builder
	flush := func() {
		if w := strings.TrimSpace(word.String()); w != "" {
			out = append(out, strings.Fields(w)...)
		}
		word.Reset()
	}
	for i := 0; i < len(rs); i++ {
		if rs[i] != '"' {
			word.WriteRune(rs[i])
			continue
		}
		end := -1
		for j := i + 1; j < len(rs); j++ {
			if rs[j] == '"' {
				end = j
				break
			}
		}
		if end < 0 {
			continue // unclosed quote: drop the character
		}
		flush()
		if ph := strings.TrimSpace(string(rs[i+1 : end])); ph != "" {
			out = append(out, ph)
		}
		i = end
	}
	flush()
	if len(out) > reportSearchMaxTerms {
		out = out[:reportSearchMaxTerms]
	}
	return out
}

func textSearch(q string) reportSearch {
	terms := splitSearchTerms(q)
	if len(terms) == 0 {
		return reportSearch{}
	}
	return reportSearch{Kind: reportSearchText, Term: strings.Join(terms, " "), Terms: terms}
}

var (
	reportSearchUUIDRe    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reportSearchSessionRe = regexp.MustCompile(`^[0-9]{6,}$`)
)

var reportSearchPrefixes = map[string]reportSearchKind{
	"text": reportSearchText, "sql": reportSearchText,
	"session": reportSearchSession, "sid": reportSearchSession,
	"id": reportSearchLogID, "log": reportSearchLogID, "log_id": reportSearchLogID,
	"ip":   reportSearchIP,
	"user": reportSearchUser, "db_user": reportSearchUser,
}

// parseReportSearch converts the text in the search box to the column and term to search.
func parseReportSearch(raw string) reportSearch {
	q := strings.TrimSpace(raw)
	if q == "" {
		return reportSearch{}
	}
	if q[0] == '"' {
		return textSearch(q) // a search that starts with a quote is always text (to search for an identity-like value in SQL)
	}
	if i := strings.IndexByte(q, ':'); i > 0 {
		if kind, ok := reportSearchPrefixes[strings.ToLower(q[:i])]; ok {
			rest := strings.TrimSpace(q[i+1:])
			if rest == "" {
				return reportSearch{}
			}
			if kind == reportSearchLogID {
				rest = strings.ToLower(rest)
			}
			if kind == reportSearchText {
				return textSearch(rest)
			}
			return reportSearch{Kind: kind, Term: rest}
		}
	}
	if strings.Contains(q, `"`) {
		return textSearch(q) // a search with a quote in the middle is text too
	}
	switch {
	case reportSearchUUIDRe.MatchString(q):
		return reportSearch{Kind: reportSearchLogID, Term: strings.ToLower(q)}
	case !strings.ContainsAny(q, " \t") && net.ParseIP(q) != nil:
		return reportSearch{Kind: reportSearchIP, Term: q}
	case reportSearchSessionRe.MatchString(q):
		return reportSearch{Kind: reportSearchSession, Term: q}
	}
	return textSearch(q)
}

// reportSearchTermPredicate: the text condition of a single term: a substring insensitive to case and Turkish i in SQL, user, object, client IP and database name
// (containsCond, report_fold.go). Object names: in rows restored from Guardium the displayed object comes from the joinGet mapping cache; computing this on every row was the
// most expensive part of the "All" search. If the mapping table is ready, first the (device, construct_id) pairs that match the term are found in the small mapping table, the rows are filtered by this set
// (same result, no joinGet per row). If there is no table the old expression is used.
func reportSearchTermPredicate(term string, objectLookupReady bool) (string, []any) {
	var parts []string
	var args []any
	add := func(col string) {
		c, a := containsCond(col, term)
		parts, args = append(parts, c), append(args, a...)
	}
	add("sql_query")
	add("db_user")
	if objectLookupReady {
		add("objects")
	} else {
		add(guardiumEffectiveObjectsExpr)
	}
	add("client_ip")
	add("db_name")
	if objectLookupReady {
		c, a := containsCond("x", term)
		parts = append(parts, "(startsWith(source, 'restore:') AND notEmpty(construct_id) AND (substring(source, 9), construct_id) IN"+
			" (SELECT device, construct_id FROM guardium_object_lookup WHERE arrayExists(x -> "+c+", object_names)))")
		args = append(args, a...)
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// predicate is the WHERE part of the search and its bound values ("" for an empty search). In a text search ALL terms must match (AND; order and
// column irrelevant: each term appears in one of the searched columns of the row).
func (s reportSearch) predicate(objectLookupReady bool) (string, []interface{}) {
	switch s.Kind {
	case reportSearchNone:
		return "", nil
	case reportSearchSession:
		return "session_id = ?", []interface{}{s.Term}
	case reportSearchLogID:
		return "log_id = toUUIDOrZero(?)", []interface{}{s.Term}
	case reportSearchIP:
		return "(client_ip = ? OR server_ip = ? OR analyzed_client_ip = ?)", []interface{}{s.Term, s.Term, s.Term}
	case reportSearchUser:
		c, a := eqCond("db_user", s.Term)
		return c, a
	}
	terms := s.Terms
	if len(terms) == 0 && s.Term != "" {
		terms = []string{s.Term}
	}
	var parts []string
	var args []any
	for _, t := range terms {
		c, a := reportSearchTermPredicate(t, objectLookupReady)
		parts, args = append(parts, c), append(args, a...)
	}
	if len(parts) == 0 {
		return "", nil
	}
	if len(parts) == 1 {
		return parts[0], args
	}
	return "(" + strings.Join(parts, " AND ") + ")", args
}
