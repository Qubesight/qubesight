// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import "strings"

// Rule is the fields of a rule in the table that serve resolution.
type Rule struct {
	ID       int64
	DBUser   string
	Server   string
	DBType   string
	ClientIP string
	Person
}

// specificity: the specificity of the rule scope. IP > server > database type; so "server+user+IP > server+user > user".
func (r Rule) specificity() int {
	n := 0
	if r.ClientIP != "" {
		n += 4
	}
	if r.Server != "" {
		n += 2
	}
	if r.DBType != "" {
		n++
	}
	return n
}

// matches: every filled scope field of the rule must match the query (user, server, type case-insensitive; IP exact).
func (r Rule) matches(q Query) bool {
	if !strings.EqualFold(strings.TrimSpace(r.DBUser), strings.TrimSpace(q.DBUser)) || strings.TrimSpace(q.DBUser) == "" {
		return false
	}
	if r.Server != "" && !strings.EqualFold(r.Server, strings.TrimSpace(q.Server)) {
		return false
	}
	if r.DBType != "" && !strings.EqualFold(r.DBType, strings.TrimSpace(q.DBType)) {
		return false
	}
	if r.ClientIP != "" && r.ClientIP != strings.TrimSpace(q.ClientIP) {
		return false
	}
	return true
}

// Pick chooses the most specific one among the rules for the query; on a tie the lower ID (older) wins. ok=false if there is no match.
func Pick(rules []Rule, q Query) (Rule, bool) {
	var best Rule
	found := false
	for _, r := range rules {
		if !r.matches(q) {
			continue
		}
		if !found || r.specificity() > best.specificity() || (r.specificity() == best.specificity() && r.ID < best.ID) {
			best, found = r, true
		}
	}
	return best, found
}

// ResolveFrom resolves a single query from the rule list (a pure function; the store and the tests use the same path).
func ResolveFrom(rules []Rule, q Query) Result {
	res := Result{Query: q}
	r, ok := Pick(rules, q)
	if !ok {
		res.Reason = ReasonUnmapped
		return res
	}
	res.Person = r.Person
	if res.Person.Kind == "" {
		res.Person.Kind = KindPerson
	}
	switch {
	case res.Person.Kind == KindService:
		res.Reason = ReasonService
	case res.Person.Kind == KindShared && r.ClientIP == "":
		// A shared account, no person rule bound to the IP: the person is unknown (the rule's own fields describe the account owner, not a person).
		res.Reason = ReasonSharedNeedsIP
	case strings.TrimSpace(res.Person.Mail) == "":
		res.Reason = ReasonNoMail
	default:
		res.Found = true
	}
	return res
}
