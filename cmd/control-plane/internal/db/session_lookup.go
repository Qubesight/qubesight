// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

// Session matching (S2): finds the session start/end of an event row from db_session_events_v1 at query time. The event row is not rewritten;
// the caller (reports, row inspector, Mindmap) fills only the empty fields and marks field_origin = "session_table".
//
// Matching rules:
//   - Key: source + server (name and IP) + session ID. Since PID/SPID can be reused the session ID alone is not enough:
//     the latest open BEFORE the event time is taken (clock difference margin sessionClockSkew).
//   - Close: the first close after that open, if it came before the next open.
//   - A session that has only a close (e.g. PostgreSQL log_connections off, log_disconnections on): if session_start <= event <=
//     session_end in the close row, it is that session.
//   - A session whose close has not arrived: if SessionIdleClose has passed since the open and the session's last activity is also that old, it counts as closed at the last activity
//     time (close_reason = inferred_idle; on screen "estimated close"). The last activity is searched in the event table in the time range between the open and
//     the next open (sql_timestamp is at the start of the primary key: the range query is cheap).

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// SessionIdleClose: the idle time for the "estimated close" of a session whose close has not arrived (design decision 3: it does not close connection pools of business-day length
// early).
const SessionIdleClose = 8 * time.Hour

// sessionClockSkew: tolerance for the open row having been written slightly after the event (source clocks, the same second).
const sessionClockSkew = 2 * time.Second

// SessionKey is the session key and time of an event row.
type SessionKey struct {
	Source         string
	ServerHostname string
	ServerIP       string
	SessionID      string
	At             time.Time
}

func (k SessionKey) group() string {
	return strings.Join([]string{k.Source, strings.ToLower(k.ServerHostname), k.ServerIP, k.SessionID}, "\x00")
}

// SessionInfo is the matched session.
type SessionInfo struct {
	Start, End     time.Time // if End is zero the session is open
	CloseReason    string    // disconnect - inferred_idle - open
	DbUser         string
	DbName         string
	ClientHostname string
	SourceProgram  string
	OsUser         string
	LoginSucceeded string // result of the open event (TRUE/FALSE)
	DurationMs     float64
}

// SessionEvent is a row of db_session_events_v1.
type SessionEvent struct {
	Kind                                                  string
	Source, ServerHostname, ServerIP, SessionID           string
	DbUser, DbName, ClientHostname, SourceProgram, OsUser string
	EventTime                                             time.Time
	SessionStart, SessionEnd                              time.Time // only in the close row (if known)
	Succeeded                                             string
}

func (e SessionEvent) group() string {
	return SessionKey{Source: e.Source, ServerHostname: e.ServerHostname, ServerIP: e.ServerIP, SessionID: e.SessionID}.group()
}

// PairSessions derives the sessions of the keys from the events (a pure function; tested without ClickHouse). lastActivity returns the last activity time in the
// [open, next open) range of a session without a close (if nil no estimated close is made). now: the current time.
func PairSessions(keys []SessionKey, events []SessionEvent, now time.Time, lastActivity func(SessionKey, time.Time, time.Time) (time.Time, bool)) map[int]SessionInfo {
	byGroup := map[string][]SessionEvent{}
	for _, e := range events {
		byGroup[e.group()] = append(byGroup[e.group()], e)
	}
	for g := range byGroup {
		evs := byGroup[g]
		sort.SliceStable(evs, func(i, j int) bool { return evs[i].EventTime.Before(evs[j].EventTime) })
	}
	out := map[int]SessionInfo{}
	for i, k := range keys {
		if k.SessionID == "" || k.At.IsZero() {
			continue
		}
		evs := byGroup[k.group()]
		if len(evs) == 0 {
			continue
		}
		// 1) The latest open before the event.
		openIdx := -1
		for j := range evs {
			if evs[j].Kind != "open" {
				continue
			}
			if !evs[j].EventTime.After(k.At.Add(sessionClockSkew)) {
				openIdx = j
			} else {
				break
			}
		}
		if openIdx >= 0 {
			o := evs[openIdx]
			info := SessionInfo{Start: o.EventTime, CloseReason: "open", DbUser: o.DbUser, DbName: o.DbName, ClientHostname: o.ClientHostname,
				SourceProgram: o.SourceProgram, OsUser: o.OsUser, LoginSucceeded: o.Succeeded, DurationMs: -1}
			nextOpen := time.Time{}
			for j := openIdx + 1; j < len(evs); j++ {
				e := evs[j]
				if e.Kind == "open" {
					nextOpen = e.EventTime
					break
				}
				if e.Kind == "close" {
					info.End, info.CloseReason = e.EventTime, "disconnect"
					if !e.SessionEnd.IsZero() {
						info.End = e.SessionEnd
					}
					fillEmpty(&info, e)
					break
				}
			}
			if info.End.IsZero() && lastActivity != nil && now.Sub(info.Start) > SessionIdleClose {
				upper := nextOpen
				if upper.IsZero() {
					upper = now
				}
				if last, ok := lastActivity(k, info.Start, upper); ok && now.Sub(last) > SessionIdleClose && !last.Before(info.Start) {
					info.End, info.CloseReason = last, "inferred_idle"
				}
			}
			if !info.End.IsZero() {
				info.DurationMs = float64(info.End.Sub(info.Start).Milliseconds())
			}
			// If the event is after the close it is not this session (the PID was reused but there is no open log): only the close-only rule applies.
			if info.End.IsZero() || !k.At.After(info.End.Add(sessionClockSkew)) {
				out[i] = info
				continue
			}
		}
		// 2) A session with only a close: session_start <= event <= session_end.
		for _, e := range evs {
			if e.Kind != "close" || e.SessionStart.IsZero() {
				continue
			}
			end := e.SessionEnd
			if end.IsZero() {
				end = e.EventTime
			}
			if !k.At.Before(e.SessionStart.Add(-sessionClockSkew)) && !k.At.After(end.Add(sessionClockSkew)) {
				info := SessionInfo{Start: e.SessionStart, End: end, CloseReason: "disconnect", DbUser: e.DbUser, DbName: e.DbName,
					ClientHostname: e.ClientHostname, SourceProgram: e.SourceProgram, OsUser: e.OsUser,
					DurationMs: float64(end.Sub(e.SessionStart).Milliseconds())}
				out[i] = info
				break
			}
		}
	}
	return out
}

func fillEmpty(info *SessionInfo, e SessionEvent) {
	if info.DbUser == "" {
		info.DbUser = e.DbUser
	}
	if info.DbName == "" {
		info.DbName = e.DbName
	}
	if info.ClientHostname == "" {
		info.ClientHostname = e.ClientHostname
	}
	if info.SourceProgram == "" {
		info.SourceProgram = e.SourceProgram
	}
	if info.OsUser == "" {
		info.OsUser = e.OsUser
	}
}

// maxSessionLookupIDs: the limit of session IDs searched in a single query (enough for page enrichment; IDs beyond it are not filled).
const maxSessionLookupIDs = 2000

// SessionsForKeys finds the sessions of the keys from db_session_events_v1. If the table does not exist or there is an error it returns empty (enrichment
// is optional; the report is not broken).
func SessionsForKeys(ctx context.Context, conn driver.Conn, keys []SessionKey, now time.Time) map[int]SessionInfo {
	ids := map[string]bool{}
	var minAt, maxAt time.Time
	for _, k := range keys {
		if k.SessionID == "" || k.At.IsZero() {
			continue
		}
		if len(ids) >= maxSessionLookupIDs && !ids[k.SessionID] {
			continue
		}
		ids[k.SessionID] = true
		if minAt.IsZero() || k.At.Before(minAt) {
			minAt = k.At
		}
		if k.At.After(maxAt) {
			maxAt = k.At
		}
	}
	if len(ids) == 0 || conn == nil {
		return map[int]SessionInfo{}
	}
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	// The open can be at most 30 days before the event; the close (or next open) comes after the event - the upper limit is the current time.
	rows, err := conn.Query(ctx, `SELECT kind, source, server_hostname, server_ip, session_id, db_user, db_name, client_hostname, source_program, os_user,
		toString(event_time), session_start, session_end, succeeded
		FROM `+SessionEventsTable+` FINAL
		WHERE session_id IN (?) AND event_time >= toDateTime64(?, 3) AND kind IN ('open', 'close')`, list, FormatWall(minAt.Add(-30*24*time.Hour)))
	if err != nil {
		return map[int]SessionInfo{}
	}
	var events []SessionEvent
	for rows.Next() {
		var e SessionEvent
		var start, end string
		var at string
		if err := rows.Scan(&e.Kind, &e.Source, &e.ServerHostname, &e.ServerIP, &e.SessionID, &e.DbUser, &e.DbName, &e.ClientHostname,
			&e.SourceProgram, &e.OsUser, &at, &start, &end, &e.Succeeded); err != nil {
			rows.Close()
			return map[int]SessionInfo{}
		}
		e.EventTime, _ = parseLooseTime(at)
		e.SessionStart, _ = parseLooseTime(start)
		e.SessionEnd, _ = parseLooseTime(end)
		events = append(events, e)
	}
	rows.Close()
	last := func(k SessionKey, from, to time.Time) (time.Time, bool) {
		var n uint64
		var last string
		err := conn.QueryRow(ctx, `SELECT count(), toString(max(sql_timestamp)) FROM global_db_activity_logs
			WHERE sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp < toDateTime64(?, 3) AND session_id = ? AND source = ?`,
			FormatWall(from), FormatWall(to), k.SessionID, k.Source).Scan(&n, &last)
		if err != nil || n == 0 {
			return time.Time{}, false
		}
		return parseLooseTime(last)
	}
	return PairSessions(keys, events, now, last)
}

// Time rule: the times in the event table (sql_timestamp, session_start/end texts) are kept as "wall
// clock" in the time zone of the ClickHouse server. Comparisons are made with these wall clocks (carried in Go as UTC without location); the query parameters are also given
// as text in the same way (toDateTime64(?, 3)). This way there is no drift even if the server time zone is not UTC.

// FormatWall converts a wall clock to the text format of the event table.
func FormatWall(t time.Time) string { return t.Format("2006-01-02 15:04:05.000") }

// ParseWall converts the event table time text to a wall clock.
func ParseWall(s string) (time.Time, bool) { return parseLooseTime(s) }

// parseLooseTime: the session time formats of the sources ("2006-01-02 15:04:05.000", RFC3339, seconds/milliseconds).
func parseLooseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05.000", "2006-01-02 15:04:05.000000", "2006-01-02 15:04:05", time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
