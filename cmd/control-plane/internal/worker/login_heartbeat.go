// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/auditheartbeat"
)

// Login heartbeat (2.0.139, docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md B3, AM5-AM7). Roughly every 20 minutes the control plane deliberately makes a failed login to the monitored database
// (user qubesightheartbeat, random password). When the failed-login record the database writes reaches here, the whole
// audit path (database -> agent/collector -> QubeSight) is proven.
//
// A record is a heartbeat ONLY if all three of these are true:
//   - a failed login (the product's single definition: SESSION_CONNECT + succeeded FALSE, or the Guardium LOGIN_FAILED exception; api/login_failed.go),
//   - the database user is qubesightheartbeat (case-insensitive),
//   - the client address is one of QubeSight's own addresses (system_settings heartbeat_client_ips; written by the control plane: node addresses, virtual IP,
//     public name, extra addresses for NAT). An attempt with this name from another address is an ordinary failed login and is written as such.
//
// A recognised record is NOT written as an event (built-in rule login_heartbeat, ON by default): it is counted, noted in the Login field of the asset's audit-heartbeat record
// (never in Last/Gaps: the "audit record stopped" rule looks only at Last) and the heartbeat_seen counter of the target row is incremented. If the rule is turned off the
// record is written as an ordinary failed login; Login is still noted (the record arrived, the path works).

// BuiltinRuleLoginHeartbeat: QubeSight's own login heartbeat record.
const BuiltinRuleLoginHeartbeat = "login_heartbeat"

// LoginHeartbeatUser is the user name of the attempt (same as in the control plane).
const LoginHeartbeatUser = "qubesightheartbeat"

// LoginHeartbeatClientIPsKey: the control plane's own address list (JSON array).
const LoginHeartbeatClientIPsKey = "heartbeat_client_ips"

var (
	lhbIPs     atomic.Pointer[map[string]bool]
	lhbIPsAt   atomic.Int64 // son okuma (unix sn)
	lhbMu      sync.Mutex
	lhbPending = map[string]time.Time{} // asset -> time of the newest recognised record (worker clock)
	lhbCounts  = map[string]int64{}     // asset -> unwritten counter
)

// SetLoginHeartbeatClientIPs sets the address list directly (for tests and for the control plane's own process).
func SetLoginHeartbeatClientIPs(ips []string) {
	m := map[string]bool{}
	for _, s := range ips {
		if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil {
			m[ip.String()] = true
		}
	}
	lhbIPs.Store(&m)
	lhbIPsAt.Store(time.Now().Unix())
}

// refreshLoginHeartbeatIPs: reads the list at most every 60 s (if it cannot be read the previous list stays).
func refreshLoginHeartbeatIPs(ctx context.Context, dbx *sql.DB) {
	if dbx == nil || time.Now().Unix()-lhbIPsAt.Load() < 60 {
		return
	}
	var raw []byte
	err := dbx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, LoginHeartbeatClientIPsKey).Scan(&raw)
	if err == sql.ErrNoRows {
		SetLoginHeartbeatClientIPs(nil)
		return
	}
	if err != nil {
		return
	}
	var ips []string
	if json.Unmarshal(raw, &ips) == nil {
		SetLoginHeartbeatClientIPs(ips)
	}
}

func lhbOwnIP(s string) bool {
	m := lhbIPs.Load()
	if m == nil {
		return false
	}
	s = strings.TrimSpace(s)
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	ip := net.ParseIP(strings.Trim(s, "[]"))
	return ip != nil && (*m)[ip.String()]
}

// isLoginFailedRecord: the product's failed-login definition (raw line; same as loginFailedRow in api/login_failed.go).
func isLoginFailedRecord(r *RawLog) bool {
	rt := strings.ToUpper(strings.TrimSpace(r.RequestType))
	if rt == "SESSION_CONNECT" {
		switch normalizeSucceeded(r.Succeeded) {
		case "FALSE", "0", "false":
			return true
		}
		return false
	}
	return rt == "EXCEPTION" && strings.HasPrefix(strings.TrimSpace(r.Error), "LOGIN_FAILED")
}

// isLoginHeartbeat: is the record QubeSight's own heartbeat attempt (all three conditions).
func isLoginHeartbeat(r *RawLog) bool {
	if r == nil || !strings.EqualFold(strings.TrimSpace(r.DbUser), LoginHeartbeatUser) || !isLoginFailedRecord(r) {
		return false
	}
	return lhbOwnIP(r.ClientIp) || (strings.TrimSpace(r.ClientIp) == "" && lhbOwnIP(r.AnalyzedClientIp))
}

// markLoginHeartbeats: marks the heartbeat records in the live batch and notes them on their assets (whether the rule is on or off). Marked
// rows do not enter the "last audit record" (Last) observation (AM7).
func markLoginHeartbeats(batch []RawLog) {
	now := hbNow()
	for i := range batch {
		r := &batch[i]
		if r.Ignored || r.loginHB || !isLoginHeartbeat(r) {
			continue
		}
		r.loginHB = true
		a := hbAssetOf(*r)
		if a == "" {
			continue
		}
		lhbMu.Lock()
		if now.After(lhbPending[a]) {
			lhbPending[a] = now
		}
		lhbCounts[a]++
		lhbMu.Unlock()
	}
}

func isLoginHeartbeatRow(r *RawLog) bool { return r != nil && r.loginHB }

// flushLoginHeartbeats: writes pending notes to the asset's audit-heartbeat record (Login only) and to the target rows (heartbeat_seen, last_seen_at).
// A note that cannot be written is retried in the next round.
func flushLoginHeartbeats(ctx context.Context, dbx *sql.DB) {
	if dbx == nil {
		return
	}
	lhbMu.Lock()
	work := lhbPending
	counts := lhbCounts
	lhbPending, lhbCounts = map[string]time.Time{}, map[string]int64{}
	lhbMu.Unlock()
	requeue := func(a string) {
		lhbMu.Lock()
		if work[a].After(lhbPending[a]) {
			lhbPending[a] = work[a]
		}
		lhbCounts[a] += counts[a]
		lhbMu.Unlock()
	}
	for a, at := range work {
		key := auditheartbeat.Key(a)
		var old auditheartbeat.Record
		var raw []byte
		if err := dbx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, key).Scan(&raw); err == nil {
			_ = json.Unmarshal(raw, &old)
		} else if err != sql.ErrNoRows {
			requeue(a)
			continue
		}
		merged := auditheartbeat.Merge(old, auditheartbeat.Record{Asset: a, Login: at}, at)
		b, err := json.Marshal(merged)
		if err != nil {
			continue
		}
		if _, err := dbx.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, key, string(b)); err != nil {
			requeue(a)
			continue
		}
		if _, err := dbx.ExecContext(ctx, `UPDATE heartbeat_targets SET heartbeat_seen = heartbeat_seen + $2,
			last_seen_at = GREATEST(COALESCE(last_seen_at, $3), $3) WHERE asset = $1`, a, counts[a], at); err != nil {
			log.Printf("[login-heartbeat] could not write the target counter (%s): %v", a, err)
		}
	}
}
