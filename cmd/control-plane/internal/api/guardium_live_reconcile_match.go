// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"sort"
	"strings"
	"time"
)

// Matching the live (SNMP/LEEF) rows with the rows returning from the archive (restore). The two sources write the same event with different identities: the log_id of the live row is random,
// that of the archive row is produced from the archive key (CONSTRUCT_TEXT_ID, TIMESTAMP, COLLECTOR_ID); so they cannot be merged by identity. Matching is by content.
// This file contains only pure logic (does not touch the database): two records coming from the clock of the same Guardium unit, on the same connection (IPs + ports), the same DB user and
// the same second, with SQL texts where one is a prefix of the other, are the same event.

// reconcileTolerance is the margin within which two records count as "the same second" (devTime has second resolution; +-1 at the boundary).
const reconcileTolerance = time.Second

// reconcileEvent holds the compared fields of a record entering the matching.
type reconcileEvent struct {
	ID         string    // log_id
	TS         time.Time // true UTC time of the event (for live rows see liveTrueTime)
	StoredTS   time.Time // sql_timestamp stored in the table (for the delete condition)
	ClientIP   string
	ServerIP   string
	ClientPort string
	ServerPort string
	User       string
	SQL        string
	Violation  string // violation_id ("" ya da "0": ihlal bilgisi yok)
	// Guardium's session and construct (SQL skeleton) ids: in the full template the live row carries them too and they are the same values as in the archive (lab 2026-10-22). If both are known, two
	// records that differ cannot be the same event; if both are equal, a text difference (truncation, escaping) does not prevent a match.
	SessionID   string
	ConstructID string
	Kind        string // request_type of the archive row: DB_SQL or EXCEPTION (empty on a live row)
	Succeeded   string // Guardium's %%succeeded on the live row (a delayed template variable; empty if absent)
}

// knownSuccess: the live row says the statement succeeded (in that case an EXCEPTION in the archive cannot be its counterpart).
func knownSuccess(e reconcileEvent) bool {
	switch strings.ToUpper(strings.TrimSpace(e.Succeeded)) {
	case "1", "TRUE", "YES":
		return true
	}
	return false
}

// reconcilePair is a matched live/archive pair (index of the live row, index of the archive row).
type reconcilePair struct {
	Live, Arch int
	Tier       int // 1: SQL text compatible; 2: SQL not fully compatible but mostly shared (or same session + construct id) and a single mutual candidate; 3: failed statement (EXCEPTION in the archive)
}

// reconcileExceptionLag: the EXCEPTION row of a failed statement in the archive is written a little after the statement (lab 2026-10-19: SET search_path, 3 s).
const reconcileExceptionLag = 10 * time.Second

func knownID(s string) string {
	s = strings.TrimSpace(s)
	if strings.Trim(s, "0") == "" {
		return ""
	}
	return s
}

// idsConflict: if the session or construct id known on both sides differs, they are not the same event.
func idsConflict(a, b reconcileEvent) bool {
	if x, y := knownID(a.SessionID), knownID(b.SessionID); x != "" && y != "" && x != y {
		return true
	}
	x, y := knownID(a.ConstructID), knownID(b.ConstructID)
	return x != "" && y != "" && x != y
}

// idsEqual: the session and construct ids exist on both sides and are the same.
func idsEqual(a, b reconcileEvent) bool {
	return knownID(a.SessionID) != "" && knownID(a.SessionID) == knownID(b.SessionID) && knownID(a.ConstructID) != "" && knownID(a.ConstructID) == knownID(b.ConstructID)
}

func isException(e reconcileEvent) bool { return e.Kind == "EXCEPTION" }

func normIP(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func normPort(s string) string {
	s = strings.TrimSpace(s)
	if s == "0" {
		return ""
	}
	return s
}

func normUser(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

func normSQL(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// portsCompatible: if both sides know the port they must be equal; if one lacks it (or it is 0) it is a wildcard.
func portsCompatible(a, b string) bool {
	a, b = normPort(a), normPort(b)
	return a == "" || b == "" || a == b
}

// alnum reduces the SQL text to letters/digits only (lowercase): the quote/escape/delimiter conversions of LEEF disappear in this plain form.
func alnum(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r > 127 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func prefixCompatible(a, b string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	short, long := a, b
	if len(short) > len(long) {
		short, long = long, short
	}
	return len(short) >= 8 && strings.HasPrefix(long, short)
}

// sqlCompatible: after whitespace/case normalization (or reduced to letters/digits only) one must be a prefix of the other (the LEEF template may truncate the SQL,
// and may convert quotes/delimiters). Very short texts match only by equality.
func sqlCompatible(a, b string) bool {
	return prefixCompatible(normSQL(a), normSQL(b)) || prefixCompatible(alnum(a), alnum(b))
}

// sqlLooselyCompatible: the guard of the second tier. Even if the texts are not exactly compatible (e.g. one character differs in a value) most of them must be shared: the common prefix must be at least 60% of the shorter text
// and at least 8 letters/digits. Two events whose SQL is not similar at all are not matched even if they come from the same connection in the same second.
func sqlLooselyCompatible(a, b string) bool {
	x, y := alnum(a), alnum(b)
	short := len(x)
	if len(y) < short {
		short = len(y)
	}
	if short < 8 {
		return false
	}
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return n >= 8 && float64(n) >= 0.6*float64(short)
}

func hasViolation(e reconcileEvent) bool {
	v := strings.TrimLeft(strings.TrimSpace(e.Violation), "0")
	return v != ""
}

// groupKey: the same connection owner (server + client + user); ports are compared separately because of the wildcard rule.
func groupKey(e reconcileEvent) string {
	return normIP(e.ServerIP) + "|" + normIP(e.ClientIP) + "|" + normUser(e.User)
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// matchLiveToArchive matches live rows one-to-one with archive rows. If one key has several records, they are matched in order with the time-nearest compatible one; extras
// do not match (neither deleted nor inserted: both may be real records). The first tier matches those with compatible SQL text, the second tier (for events whose SQL is not fully compatible but mostly shared) matches those that remain as a
// MUTUAL single candidate on the same connection + the same second.
func matchLiveToArchive(live, arch []reconcileEvent, tol time.Duration) []reconcilePair {
	type group struct{ l, a []int }
	groups := map[string]*group{}
	for i, e := range live {
		k := groupKey(e)
		g := groups[k]
		if g == nil {
			g = &group{}
			groups[k] = g
		}
		g.l = append(g.l, i)
	}
	for i, e := range arch {
		if g := groups[groupKey(e)]; g != nil {
			g.a = append(g.a, i)
		}
	}
	var pairs []reconcilePair
	for _, g := range groups {
		if len(g.l) == 0 || len(g.a) == 0 {
			continue
		}
		sort.SliceStable(g.l, func(x, y int) bool { return live[g.l[x]].TS.Before(live[g.l[y]].TS) })
		sort.SliceStable(g.a, func(x, y int) bool { return arch[g.a[x]].TS.Before(arch[g.a[y]].TS) })
		usedA := make([]bool, len(g.a))
		matchedL := make([]bool, len(g.l))

		// kademe 1
		for li, l := range g.l {
			le := live[l]
			start := sort.Search(len(g.a), func(i int) bool { return !arch[g.a[i]].TS.Before(le.TS.Add(-tol)) })
			best, bestD := -1, tol+1
			for ai := start; ai < len(g.a); ai++ {
				ae := arch[g.a[ai]]
				if ae.TS.After(le.TS.Add(tol)) {
					break
				}
				if usedA[ai] || isException(ae) || idsConflict(le, ae) || !portsCompatible(le.ClientPort, ae.ClientPort) || !portsCompatible(le.ServerPort, ae.ServerPort) || !sqlCompatible(le.SQL, ae.SQL) {
					continue
				}
				if d := absDur(ae.TS.Sub(le.TS)); d < bestD {
					best, bestD = ai, d
				}
			}
			if best >= 0 {
				usedA[best], matchedL[li] = true, true
				pairs = append(pairs, reconcilePair{Live: l, Arch: g.a[best], Tier: 1})
			}
		}

		// tier 2: mutual single candidate
		candL := map[int][]int{} // live group index -> candidate archive group indexes
		candA := map[int][]int{}
		for li, l := range g.l {
			if matchedL[li] {
				continue
			}
			le := live[l]
			start := sort.Search(len(g.a), func(i int) bool { return !arch[g.a[i]].TS.Before(le.TS.Add(-tol)) })
			for ai := start; ai < len(g.a); ai++ {
				ae := arch[g.a[ai]]
				if ae.TS.After(le.TS.Add(tol)) {
					break
				}
				if usedA[ai] || isException(ae) || idsConflict(le, ae) || !portsCompatible(le.ClientPort, ae.ClientPort) || !portsCompatible(le.ServerPort, ae.ServerPort) ||
					!(sqlLooselyCompatible(le.SQL, ae.SQL) || idsEqual(le, ae)) {
					continue
				}
				candL[li] = append(candL[li], ai)
				candA[ai] = append(candA[ai], li)
			}
		}
		for li, as := range candL {
			if len(as) != 1 {
				continue
			}
			ai := as[0]
			if len(candA[ai]) != 1 {
				continue
			}
			usedA[ai], matchedL[li] = true, true
			pairs = append(pairs, reconcilePair{Live: g.l[li], Arch: g.a[ai], Tier: 2})
		}

		// tier 3: failed statement. In the archive it is not DB_SQL but the EXCEPTION row a few seconds later. It requires the same connection, a non-conflicting identity, compatible SQL (if the EXCEPTION has no SQL,
		// the same session id) and a mutual single candidate.
		candL, candA = map[int][]int{}, map[int][]int{}
		for li, l := range g.l {
			if matchedL[li] {
				continue
			}
			le := live[l]
			if knownSuccess(le) {
				continue
			}
			start := sort.Search(len(g.a), func(i int) bool { return !arch[g.a[i]].TS.Before(le.TS.Add(-tol)) })
			for ai := start; ai < len(g.a); ai++ {
				ae := arch[g.a[ai]]
				if ae.TS.After(le.TS.Add(reconcileExceptionLag)) {
					break
				}
				if usedA[ai] || !isException(ae) || idsConflict(le, ae) || !portsCompatible(le.ClientPort, ae.ClientPort) || !portsCompatible(le.ServerPort, ae.ServerPort) {
					continue
				}
				if strings.TrimSpace(ae.SQL) != "" {
					if !sqlCompatible(le.SQL, ae.SQL) {
						continue
					}
				} else if knownID(le.SessionID) == "" || knownID(le.SessionID) != knownID(ae.SessionID) {
					continue
				}
				candL[li] = append(candL[li], ai)
				candA[ai] = append(candA[ai], li)
			}
		}
		for li, as := range candL {
			if len(as) == 1 && len(candA[as[0]]) == 1 {
				usedA[as[0]], matchedL[li] = true, true
				pairs = append(pairs, reconcilePair{Live: g.l[li], Arch: g.a[as[0]], Tier: 3})
			}
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].Live < pairs[j].Live })
	return pairs
}

// liveTrueTime finds the true UTC time of the live row. In pre-fix rows sql_timestamp is Guardium's LOCAL time stored as if it were UTC
// (ahead of the ingest time by the time zone offset); in post-fix rows it is already UTC (close to the ingest time). If the difference from the ingest time rounded to a multiple of 30 minutes
// deviates by less than 6 minutes, that difference is taken as the offset and subtracted; if the difference is small (less than 15 minutes) the stored time is trusted; if no inference can be made the stored time is used
// (it does not match and the row is kept: the safe direction).
func liveTrueTime(stored, received time.Time) time.Time {
	diff := stored.Sub(received)
	if absDur(diff) < 15*time.Minute {
		return stored
	}
	const gap = 30 * time.Minute
	off := (diff / gap) * gap
	if rem := diff - off; rem >= gap/2 {
		off += gap
	} else if rem <= -gap/2 {
		off -= gap
	}
	if absDur(off) > 14*time.Hour || absDur(diff-off) > 6*time.Minute {
		return stored
	}
	return stored.Add(-off)
}
