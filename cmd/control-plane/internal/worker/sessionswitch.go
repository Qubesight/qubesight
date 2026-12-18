// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/sqlmask"
)

// In-session identity switch (SET ROLE / SET SESSION AUTHORIZATION / EXECUTE AS ...) and two ingest policy features that depend on it:
//
//   - Active user: if a session switched role, the current_db_user field of later events is filled with the new role (if the source left it empty).
//     Guardium and most audit sources give the DB user as the account at the session's OPENING; this field shows "on whose behalf it ran".
//   - Session-conditional recording (rule action SESSION_GATE): events of a session that matches the rule are NOT WRITTEN until an identity switch occurs in the session;
//     the switch command and what follows are written with a label (e.g. those who connect with a service account and move to an individual role with SET ROLE).
//
// State is kept only for sessions that switch identity (memory stays small). The key is server IP + session ID; Vector writes to Kafka with this
// key, so the events of a session go in order to the same partition (and the same worker). If the worker restarts or the partition
// moves to another worker the state is read back from PostgreSQL (ingest_session_switches).

const sessionSwitchTTL = 24 * time.Hour

type switchKind int

const (
	switchNone  switchKind = iota
	switchSet              // yeni kimlik/rol
	switchReset            // return to the session's own identity (RESET ROLE, SET ROLE NONE, REVERT ...)
)

var (
	// The role name is a single token (quoted, or up to a semicolon/space): pools reset the connection with multiple commands on one line
	// ("SET SESSION AUTHORIZATION DEFAULT;RESET ALL;..."); the rest of the line must not count as the role name.
	reSetRole       = regexp.MustCompile(`(?is)^set\s+(?:session\s+|local\s+)?role\s+("[^"]+"|'[^']+'|[^;\s]+)`)
	reSetSessAuth   = regexp.MustCompile(`(?is)^set\s+(?:session\s+|local\s+)?session\s+authorization\s+("[^"]+"|'[^']+'|[^;\s]+)`)
	reResetRole     = regexp.MustCompile(`(?is)^reset\s+(?:role|session\s+authorization)\b`)
	reSetConfigRole = regexp.MustCompile(`(?is)\bset_config\s*\(\s*'role'\s*,\s*'([^']*)'`)
	reExecuteAs     = regexp.MustCompile(`(?is)^exec(?:ute)?\s+as\s+(?:user|login)\s*=\s*N?'([^']+)'`)
	reRevert        = regexp.MustCompile(`(?is)^revert\b`)
)

// parseIdentitySwitch gives the kind and (if any) the new role if the SQL is an identity switch command.
func parseIdentitySwitch(sql string) (switchKind, string) {
	s := strings.TrimSpace(stripLeadingComments(sql))
	if s == "" {
		return switchNone, ""
	}
	if m := reSetRole.FindStringSubmatch(s); m != nil {
		return roleOrReset(m[1])
	}
	if m := reSetSessAuth.FindStringSubmatch(s); m != nil {
		return roleOrReset(m[1])
	}
	if reResetRole.MatchString(s) || reRevert.MatchString(s) {
		return switchReset, ""
	}
	if m := reExecuteAs.FindStringSubmatch(s); m != nil {
		return switchSet, m[1]
	}
	if m := reSetConfigRole.FindStringSubmatch(s); m != nil {
		return roleOrReset(m[1])
	}
	return switchNone, ""
}

func roleOrReset(v string) (switchKind, string) {
	v = strings.TrimSpace(v)
	v = strings.Trim(v, `"'`)
	switch strings.ToLower(v) {
	case "", "none", "default":
		return switchReset, ""
	}
	return switchSet, v
}

// stripLeadingComments strips leading /* ... */ and -- comments (applications add trace comments to the query).
func stripLeadingComments(s string) string {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		switch {
		case strings.HasPrefix(s, "/*"):
			end := strings.Index(s, "*/")
			if end < 0 {
				return ""
			}
			s = s[end+2:]
		case strings.HasPrefix(s, "--"):
			end := strings.IndexByte(s, '\n')
			if end < 0 {
				return ""
			}
			s = s[end+1:]
		default:
			return s
		}
	}
}

// sessionKey is the session's key; empty if there is no session identity (state cannot be kept).
func sessionKey(raw *RawLog) string {
	sid := strings.TrimSpace(raw.SessionId)
	if sid == "" || sid == "0" {
		return ""
	}
	return strings.TrimSpace(raw.ServerIp) + "|" + sid
}

// sessionView is the session state at the moment the event is processed (read by the flushBatch policy loop).
type sessionView struct {
	key      string
	switched bool   // has an identity switch occurred in the session (including this event)
	role     string // active role (empty if reset)
	isSwitch bool   // this event itself is an identity switch command
	// tracker is the state store that processes the event: if the rule's trigger pattern opens the session (openGate) the record falls into the SAME store; even if the package-wide
	// sessTrack changes in between (tests set up a new one for each) the state the event sees and the opening do not come apart.
	tracker *sessionTracker
}

// openGate opens the session for an event that matches the session-conditional rule's own trigger pattern: this event and the later events of the session (in this batch
// and later ones) are written.
func (v *sessionView) openGate(now time.Time) {
	v.switched = true
	if v.tracker != nil {
		v.tracker.markSwitched(v.key, now)
	}
}

type sessionState struct {
	role       string
	switchedAt time.Time
	lastSeen   time.Time
	dirty      bool // to be written to PostgreSQL
}

type sessionTracker struct {
	mu sync.Mutex
	m  map[string]*sessionState
}

var sessTrack = &sessionTracker{m: map[string]*sessionState{}}

// observe applies the event to the session state and returns the view. If the same batch is retried the same result comes out.
func (t *sessionTracker) observe(raw *RawLog, now time.Time) sessionView {
	v := sessionView{key: sessionKey(raw), tracker: t}
	kind, role := parseIdentitySwitch(raw.SqlQuery)
	v.isSwitch = kind != switchNone
	if v.key == "" {
		if kind == switchSet {
			v.role = role
		}
		v.switched = v.isSwitch
		return v
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.m[v.key]
	if kind != switchNone {
		if st == nil {
			st = &sessionState{switchedAt: now}
			t.m[v.key] = st
		}
		if kind == switchSet {
			st.role = role
		} else {
			st.role = ""
		}
		st.dirty = true
	}
	if st == nil {
		return v
	}
	if now.Sub(st.lastSeen) > time.Minute {
		st.dirty = true // last-seen is refreshed in PostgreSQL once a minute (24-hour retention follows from this)
	}
	st.lastSeen = now
	v.switched = true
	v.role = st.role
	return v
}

// markSwitched is called when an event matching the rule's own trigger pattern opens the session (the role is unknown).
func (t *sessionTracker) markSwitched(key string, now time.Time) {
	if key == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m[key] == nil {
		t.m[key] = &sessionState{switchedAt: now, lastSeen: now, dirty: true}
	}
}

type sessionSwitchRow struct {
	key, role            string
	switchedAt, lastSeen time.Time
}

func (t *sessionTracker) takeDirty() []sessionSwitchRow {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []sessionSwitchRow
	for k, st := range t.m {
		if st.dirty {
			out = append(out, sessionSwitchRow{key: k, role: st.role, switchedAt: st.switchedAt, lastSeen: st.lastSeen})
			st.dirty = false
		}
	}
	return out
}

func (t *sessionTracker) markDirty(rows []sessionSwitchRow) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range rows {
		if st := t.m[r.key]; st != nil {
			st.dirty = true
		}
	}
}

// sweep drops sessions not seen for 24 hours from memory.
func (t *sessionTracker) sweep(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, st := range t.m {
		if now.Sub(st.lastSeen) > sessionSwitchTTL && !st.dirty {
			delete(t.m, k)
		}
	}
}

// merge adds sessions read from PostgreSQL (written by another worker or an earlier run) to those not in memory.
func (t *sessionTracker) merge(rows []sessionSwitchRow) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range rows {
		if t.m[r.key] == nil {
			t.m[r.key] = &sessionState{role: r.role, switchedAt: r.switchedAt, lastSeen: r.lastSeen}
		}
	}
}

// persistSessionSwitches writes new/changed session states. An error does not stop the event (the in-memory state continues, it is written at the next attempt).
func persistSessionSwitches(ctx context.Context, dbx *sql.DB) {
	if dbx == nil {
		return
	}
	rows := sessTrack.takeDirty()
	if len(rows) == 0 {
		return
	}
	tx, err := dbx.BeginTx(ctx, nil)
	if err != nil {
		sessTrack.markDirty(rows)
		log.Printf("[session-switch] could not write the state: %v", err)
		return
	}
	defer tx.Rollback() //nolint:errcheck
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ingest_session_switches (session_key, effective_role, switched_at, last_seen)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (session_key) DO UPDATE SET effective_role = EXCLUDED.effective_role, last_seen = GREATEST(ingest_session_switches.last_seen, EXCLUDED.last_seen)`,
			r.key, r.role, r.switchedAt, r.lastSeen); err != nil {
			sessTrack.markDirty(rows)
			log.Printf("[session-switch] could not write the state: %v", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		sessTrack.markDirty(rows)
		log.Printf("[session-switch] could not write the state: %v", err)
	}
}

// refreshSessionSwitches is called at the policy refresh (30 s): writes the pending ones, deletes old ones, reads what other workers wrote.
func refreshSessionSwitches(ctx context.Context, dbx *sql.DB) {
	now := time.Now().UTC()
	sessTrack.sweep(now)
	if dbx == nil {
		return
	}
	persistSessionSwitches(ctx, dbx)
	if _, err := dbx.ExecContext(ctx, `DELETE FROM ingest_session_switches WHERE last_seen < $1`, now.Add(-sessionSwitchTTL)); err != nil {
		log.Printf("[session-switch] could not delete the old states: %v", err)
	}
	rows, err := dbx.QueryContext(ctx, `SELECT session_key, effective_role, switched_at, last_seen FROM ingest_session_switches WHERE last_seen >= $1`, now.Add(-sessionSwitchTTL))
	if err != nil {
		log.Printf("[session-switch] could not read the states: %v", err)
		return
	}
	defer rows.Close()
	var got []sessionSwitchRow
	for rows.Next() {
		var r sessionSwitchRow
		if err := rows.Scan(&r.key, &r.role, &r.switchedAt, &r.lastSeen); err != nil {
			log.Printf("[session-switch] could not read a state row: %v", err)
			return
		}
		got = append(got, r)
	}
	if rows.Err() == nil {
		sessTrack.merge(got)
	}
}

// observeSessions applies the events to be written in the batch to the session state in order (when there is no policy; the policy loop calls observeSession row
// by row, right before the rule: a session opening triggered by the rule is reflected in later events in the same batch).
func observeSessions(batch []RawLog, now time.Time) {
	for i := range batch {
		observeSession(&batch[i], now)
	}
}

// observeSession applies the event to the session state and fills the active user. If the batch is retried it is not applied a second time.
func observeSession(raw *RawLog, now time.Time) {
	if raw.Ignored || raw.sessSeen {
		return
	}
	raw.sessSeen = true
	raw.sess = sessTrack.observe(raw, now)
	if raw.sess.role != "" && strings.TrimSpace(raw.CurrentDbUser) == "" {
		raw.CurrentDbUser = raw.sess.role
	}
	if raw.sess.isSwitch {
		raw.AdditionalInfo = mergeAdditionalInfo(raw.AdditionalInfo, map[string]string{"qs_identity_switch": orDefault(raw.sess.role, "reset")}, "")
	}
}

// maskRawLog masks the event's SQL values (ingest policy "masked recording"). If the SQL appears verbatim in the raw line it is masked there too;
// if it does not, the raw line is not stored (so the value does not leak in another form). The signature salt prevents two different queries in the same format in the same session at the same moment
// from folding into a single event after masking (the event identity stays tied to the original SQL, but its value is not stored).
func maskRawLog(raw *RawLog) {
	orig := raw.SqlQuery
	// By dialect from the server type: in MySQL "..." and in Mongo/Couchbase JSON the values are also masked (SEC-05 #13).
	masked, changed := sqlmask.MaskDialect(orig, sqlmask.DialectFor(raw.ServerType))
	if raw.BindVarVal != "" {
		raw.BindVarVal = "?"
		changed = true
	}
	// The error text carries values (Duplicate entry 'ali@x.com', Key (email)=(...)); it does not take part in the event identity and can be masked as is.
	origErr := raw.Error
	errMasked := false
	if e, ok := sqlmask.ErrorText(raw.Error); ok {
		raw.Error = e
		errMasked = true
	}
	if changed {
		h := sha256.Sum256([]byte(orig))
		raw.maskSalt = hex.EncodeToString(h[:8])
		raw.SqlQuery = masked
	}
	// Raw line: if every masked part (SQL, error text) appears verbatim in the line it is masked in place; if some part does not appear the raw line
	// is not stored. When both SQL and error were masked, changing only the SQL left the original error (with its value) in the raw line (2.0.107 lab finding).
	if raw.RawPayload != "" && (changed || errMasked) {
		p, keep := raw.RawPayload, true
		if changed {
			if orig != "" && strings.Contains(p, orig) {
				p = strings.ReplaceAll(p, orig, masked)
			} else {
				keep = false
			}
		}
		if keep && errMasked {
			if origErr != "" && strings.Contains(p, origErr) {
				p = strings.ReplaceAll(p, origErr, raw.Error)
			} else {
				keep = false
			}
		}
		switch {
		case keep:
			raw.RawPayload = p
		case changed:
			raw.RawPayload = "qs-masked: ham satır saklanmadı (SQL değerleri maskeli kayıt kuralıyla gizlendi)"
		default:
			raw.RawPayload = "qs-masked: ham satır saklanmadı (hata metnindeki değerler maskeli kayıt kuralıyla gizlendi)"
		}
	}
	if errMasked && origErr != "" && strings.Contains(raw.AdditionalInfo, origErr) {
		raw.AdditionalInfo = mergeAdditionalInfo(raw.AdditionalInfo, nil, origErr)
	}
	if !changed {
		return
	}
	raw.AdditionalInfo = mergeAdditionalInfo(raw.AdditionalInfo, map[string]string{"qs_masked": "1"}, orig)
}

// mergeAdditionalInfo adds a key to the additional_info JSON object; if scrub is not empty, text values containing it are also masked.
func mergeAdditionalInfo(s string, kv map[string]string, scrub string) string {
	m := map[string]any{}
	if t := strings.TrimSpace(s); t != "" && t != "null" {
		if err := json.Unmarshal([]byte(t), &m); err != nil {
			m = map[string]any{"qs_original_extra": t}
		}
	}
	if scrub != "" {
		for k, v := range m {
			if str, ok := v.(string); ok && strings.Contains(str, scrub) {
				m[k], _ = sqlmask.Mask(str)
			}
		}
	}
	for k, v := range kv {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return s
	}
	return string(b)
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
