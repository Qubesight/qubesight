// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"

	"database/sql"
	"encoding/json"

	"fmt"

	"net"

	"strconv"
	"strings"

	"time"

	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/notify"
)

// Login heartbeat (2.0.139, docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md Section B, AM1/AM4/AM6/AM7). For databases whose audit record arrives through an agent chain (Filebeat,
// Guardium Universal Connector, S-TAP, collectors), QubeSight deliberately "knocks on the door" with a failed login about every 20 minutes:
// user qubesightheartbeat, a new random password on every attempt (not stored anywhere, not written to the log). The database writes a failed
// login record; when the record reaches QubeSight (worker/login_heartbeat.go) the whole path is proven. If the record does not arrive, the alarm says the path is broken.
//
// The attempt runs as a cluster singleton on the control plane (lockLoginHeartbeat), one round per minute, targets whose interval has elapsed at most 4 in parallel, 10 s timeout.
// Login mode only (dbscan.Params.LoginOnly): there is no ping and no statement after login. If the login SUCCEEDS (unexpected_success) the connection is closed
// immediately, nothing is run, the target is turned off and a high-severity alarm is raised; it is not tried again.

const (
	lockLoginHeartbeat int64 = 0x5153484254121212 // "QSHBT": login heartbeat attempts are a singleton in the cluster

	hbResultAuthFailed = "auth_failed"
	hbResultUnreach    = "unreachable"
	hbResultSuccess    = "unexpected_success"
	hbResultOther      = "other"

	hbParallel        = 4
	hbAttemptTimeout  = 10 * time.Second
	hbUnreachableRuns = 3
	settingHeartbeat  = "heartbeat_settings"
)

// HeartbeatTarget is a login heartbeat target (heartbeat_targets).
type HeartbeatTarget struct {
	ID                     int64      `json:"id"`
	Asset                  string     `json:"asset"`
	Engine                 string     `json:"engine"`
	Host                   string     `json:"host"`
	Port                   int        `json:"port"`
	Service                string     `json:"service"`
	TLS                    string     `json:"tls"`
	Enabled                bool       `json:"enabled"`
	IntervalMinutes        int        `json:"interval_minutes"`
	ClusterID              *int64     `json:"cluster_id,omitempty"`
	LastAttemptAt          *time.Time `json:"last_attempt_at"`
	LastAttemptResult      string     `json:"last_attempt_result"`
	LastSeenAt             *time.Time `json:"last_seen_at"`
	LastError              string     `json:"last_error"`
	HeartbeatSeen          int64      `json:"heartbeat_seen"`
	ConsecutiveUnreachable int        `json:"consecutive_unreachable"`
	EnabledAt              *time.Time `json:"enabled_at"`
	LastAnsweredAt         *time.Time `json:"last_answered_at"`
	CreatedBy              string     `json:"created_by"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
	// State: hesaplanan durum (heartbeatState): off | pending | ok | missing | unreachable | account.
	State string `json:"state"`
}

// AssetLoginHeartbeat is the heartbeat summary in the source health row.
type AssetLoginHeartbeat struct {
	TargetID int64      `json:"target_id"`
	State    string     `json:"state"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
}

const hbColumns = `id, asset, engine, host, port, service, tls, enabled, interval_minutes, cluster_id, last_attempt_at, last_attempt_result, last_seen_at,
	last_error, heartbeat_seen, consecutive_unreachable, enabled_at, last_answered_at, created_by, created_at, updated_at`

func scanHeartbeatTarget(sc interface{ Scan(...any) error }) (HeartbeatTarget, error) {
	var t HeartbeatTarget
	var cid sql.NullInt64
	var att, seen, en, ans sql.NullTime
	if err := sc.Scan(&t.ID, &t.Asset, &t.Engine, &t.Host, &t.Port, &t.Service, &t.TLS, &t.Enabled, &t.IntervalMinutes, &cid, &att, &t.LastAttemptResult, &seen,
		&t.LastError, &t.HeartbeatSeen, &t.ConsecutiveUnreachable, &en, &ans, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return t, err
	}
	if cid.Valid {
		v := cid.Int64
		t.ClusterID = &v
	}
	tp := func(n sql.NullTime) *time.Time {
		if !n.Valid {
			return nil
		}
		v := n.Time.UTC()
		return &v
	}
	t.LastAttemptAt, t.LastSeenAt, t.EnabledAt, t.LastAnsweredAt = tp(att), tp(seen), tp(en), tp(ans)
	t.CreatedAt, t.UpdatedAt = t.CreatedAt.UTC(), t.UpdatedAt.UTC()
	return t, nil
}

func loadHeartbeatTargets(ctx context.Context, db *sql.DB, now time.Time) ([]HeartbeatTarget, error) {
	out := []HeartbeatTarget{}
	if db == nil {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT `+hbColumns+` FROM heartbeat_targets ORDER BY asset, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		t, err := scanHeartbeatTarget(rows)
		if err != nil {
			return nil, err
		}
		t.State = heartbeatState(t, now)
		out = append(out, t)
	}
	return out, rows.Err()
}

// heartbeatWindow: the longest time the record is expected to take to arrive (2 intervals + 10 min; B4).
func heartbeatWindow(t HeartbeatTarget) time.Duration {
	iv := t.IntervalMinutes
	if iv <= 0 {
		iv = 20
	}
	return time.Duration(2*iv+10) * time.Minute
}

// heartbeatState gives the state of the target (pure function):
//
//	account      the last attempt succeeded (the qubesightheartbeat account accepts any password or exists); the target has been turned off
//	off          off
//	unreachable  3 attempts in a row could not reach it (network / TLS / timeout)
//	missing      the database answered (auth_failed) but no heartbeat record arrived within 2 intervals + 10 min
//	ok           the last record is within the window
//	pending      turned on, waiting for the first record
func heartbeatState(t HeartbeatTarget, now time.Time) string {
	if t.LastAttemptResult == hbResultSuccess {
		return "account"
	}
	if !t.Enabled {
		return "off"
	}
	if t.ConsecutiveUnreachable >= hbUnreachableRuns {
		return "unreachable"
	}
	win := heartbeatWindow(t)
	if t.LastSeenAt != nil && (t.EnabledAt == nil || !t.LastSeenAt.Before(*t.EnabledAt)) && now.Sub(*t.LastSeenAt) <= win {
		return "ok"
	}
	// Start of the record wait time: the last record or the time it was turned on (whichever is newer).
	var ref time.Time
	if t.EnabledAt != nil {
		ref = *t.EnabledAt
	}
	if t.LastSeenAt != nil && t.LastSeenAt.After(ref) {
		ref = *t.LastSeenAt
	}
	if t.LastAnsweredAt != nil && t.LastAnsweredAt.After(ref) && !ref.IsZero() && now.Sub(ref) > win {
		return "missing"
	}
	return "pending"
}

// ---- deneme ----

// heartbeatOpen: dbscan.Open (replaced in tests).
var heartbeatOpen = dbscan.Open

const hbPasswordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// ---- kendi adreslerimiz (AM6) ----

type heartbeatSettings struct {
	ExtraClientIPs []string `json:"extra_client_ips"`
}

func loadHeartbeatSettings(ctx context.Context, db *sql.DB) heartbeatSettings {
	var s heartbeatSettings
	if db == nil {
		return s
	}
	var raw []byte
	if db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingHeartbeat).Scan(&raw) == nil {
		_ = json.Unmarshal(raw, &s)
	}
	if s.ExtraClientIPs == nil {
		s.ExtraClientIPs = []string{}
	}
	return s
}

// outboundIP: the local address of the route to the target (a UDP "connect" sends no packet).
var outboundIP = func(host string, port int) string {
	c, err := net.DialTimeout("udp", net.JoinHostPort(host, strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		return ""
	}
	defer c.Close()
	if ua, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return ua.IP.String()
	}
	return ""
}

// ---- applying to source health (A3, B4) ----

func (e *AlertEngine) applyLoginHeartbeatState(ctx context.Context, rep *AssetHealthReport) {
	if e.gm == nil {
		return
	}
	db := e.gm.getDB()
	if db == nil {
		return
	}
	ts, err := loadHeartbeatTargets(ctx, db, time.Now().UTC())
	if err != nil {
		return
	}
	var guardium map[string]bool
	if needsGuardiumProof(rep.Assets, ts) {
		guardium = e.guardiumActiveHosts(ctx)
	}
	applyLoginHeartbeats(rep, ts, guardium)
}

// needsGuardiumProof: whether there is a passive member without heartbeat proof (if not, no Guardium query is made).
func needsGuardiumProof(assets []AssetHealth, ts []HeartbeatTarget) bool {
	ok := map[string]bool{}
	for _, t := range ts {
		if t.State == "ok" {
			ok[t.Asset] = true
		}
	}
	for _, a := range assets {
		if a.Status == "passive" && !ok[a.Asset] {
			return true
		}
	}
	return false
}

// applyLoginHeartbeats (pure): writes the heartbeat state to the rows; proves the passive member (heartbeat or Guardium agent); for a silent source outside a cluster the
// silence is "calm" (no alarm) while the heartbeat is healthy; a silent cluster all of whose counted members have a healthy heartbeat is also calm.
func applyLoginHeartbeats(rep *AssetHealthReport, ts []HeartbeatTarget, guardium map[string]bool) {
	byAsset := map[string]HeartbeatTarget{}
	aliases := map[string][]string{}
	for _, t := range ts {
		if t.Asset == "" {
			continue
		}
		prev, seen := byAsset[t.Asset]
		// Several targets of the same asset: the worst state is visible (ok only if all are ok).
		if !seen || hbStateRank(t.State) > hbStateRank(prev.State) {
			byAsset[t.Asset] = t
		}
		aliases[t.Asset] = append(aliases[t.Asset], t.Host)
	}
	healthy := func(asset string) bool { t, ok := byAsset[asset]; return ok && t.State == "ok" }
	for i := range rep.Assets {
		a := &rep.Assets[i]
		if t, ok := byAsset[a.Asset]; ok {
			a.LoginHeartbeat = &AssetLoginHeartbeat{TargetID: t.ID, State: t.State, LastSeen: t.LastSeenAt}
		}
		if a.Status == "passive" {
			switch {
			case healthy(a.Asset):
				a.PassiveProof = "heartbeat"
			case guardiumHostActive(guardium, append([]string{a.Asset}, aliases[a.Asset]...)):
				a.PassiveProof = "guardium"
			}
			continue
		}
		if a.Cluster == nil && a.Status == "silent" && healthy(a.Asset) {
			a.Status, a.AuditOffSuspect, a.QuietProven = "ok", false, true
		}
	}
	for ci := range rep.Clusters {
		c := &rep.Clusters[ci]
		if c.State != "silent" {
			continue
		}
		all := len(c.Members) > 0
		counted := 0
		for _, m := range c.Members {
			if m.MemberState != memberSilent {
				continue
			}
			counted++
			all = all && healthy(m.Asset)
		}
		if !all || counted == 0 {
			continue
		}
		// Silent but the path of every member is proven: the cluster is calm. The member with the newest events is active, the others passive (heartbeat proven).
		c.State, c.QuietProven = "ok", true
		newest := ""
		var newestT time.Time
		for _, m := range c.Members {
			if m.MemberState == memberSilent && m.LastEvent != nil && (newest == "" || m.LastEvent.After(newestT)) {
				newest, newestT = m.Asset, *m.LastEvent
			}
		}
		c.ActiveAsset = newest
		for mi := range c.Members {
			m := &c.Members[mi]
			if m.MemberState != memberSilent {
				continue
			}
			if m.Asset == newest {
				m.MemberState = memberActive
			} else {
				m.MemberState = memberPassive
			}
		}
		for i := range rep.Assets {
			a := &rep.Assets[i]
			if a.Cluster == nil || a.Cluster.ID != c.ID {
				continue
			}
			a.Cluster.State, a.Cluster.ActiveAsset = c.State, c.ActiveAsset
			if a.MemberState != memberSilent {
				continue
			}
			a.QuietProven, a.AuditOffSuspect = true, false
			if a.Asset == newest {
				a.Status, a.MemberState = "ok", memberActive
			} else {
				a.Status, a.MemberState, a.PassiveProof = "passive", memberPassive, "heartbeat"
			}
		}
	}
}

func hbStateRank(s string) int {
	switch s {
	case "account":
		return 5
	case "unreachable":
		return 4
	case "missing":
		return 3
	case "pending":
		return 2
	case "ok":
		return 1
	}
	return 0
}

// guardiumHostActive: whether one of the given names (full name or short name) is the host of an active Guardium agent.
func guardiumHostActive(active map[string]bool, names []string) bool {
	if len(active) == 0 {
		return false
	}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if active[strings.ToLower(n)] {
			return true
		}
		if net.ParseIP(n) == nil && active[shortHost(n)] {
			return true
		}
	}
	return false
}

// guardiumActiveHosts: the S-TAP / UC hosts that appear active (up) in the Guardium health round (lowercase full name and short name). A single query.
func (e *AlertEngine) guardiumActiveHosts(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	gm := e.gm
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return out
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		return out
	}
	cms := map[string]bool{}
	for _, s := range settings {
		if s.CmIP != "" && s.APITokenEnc != "" && s.Status == GuardiumStatusConnected {
			cms[s.CmIP] = true
		}
	}
	if len(cms) == 0 {
		return out
	}
	if gm.ensureHealthReportTables(ctx) != nil {
		return out
	}
	states, err := gm.latestHealthStates(ctx, cms)
	if err != nil {
		return out
	}
	for _, v := range states {
		if v.Kind == healthKindStap && v.State == healthStateUp {
			out[strings.ToLower(strings.TrimSpace(v.Name))] = true
			if net.ParseIP(v.Name) == nil {
				out[shortHost(v.Name)] = true
			}
		}
	}
	return out
}

// ---- alarm type health_login_heartbeat (B4) ----

func hopHintFor(origins []string, engine string) Loc {
	for _, o := range origins {
		switch {
		case strings.HasPrefix(o, "guardium:"), strings.HasPrefix(o, "restore:"):
			return L("Guardium Universal Connector / S-TAP ve toplayıcıdan QubeSight'a giden akış", "the Guardium Universal Connector / S-TAP and the collector's feed to QubeSight")
		case strings.HasPrefix(o, "filebeat:"):
			return L("Filebeat (sunucudaki günlük gönderici) ve QubeSight Kafka girişi", "Filebeat (the shipper on the server) and QubeSight's Kafka input")
		case strings.HasPrefix(o, "kafka:"), strings.HasPrefix(o, "eventhub:"), strings.HasPrefix(o, "kinesis:"):
			return L("akış kaynağı ("+o+")", "the stream source ("+o+")")
		}
	}
	_ = engine
	return L("toplayıcı (syslog / Filebeat) ve veritabanının denetim ayarı (başarısız girişler denetleniyor mu)", "the collector (syslog / Filebeat) and the database's audit settings (are failed logins audited?)")
}

func fmtTimeTR(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return humantime.DateTime(t.UTC(), "tr") + " UTC"
}

func fmtTimeEN(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return humantime.DateTime(t.UTC(), "en") + " UTC"
}

// loginHeartbeatMatches (saf): hedeflerin durumundan alarmlar.
func loginHeartbeatMatches(ts []HeartbeatTarget, origins map[string][]string) []Match {
	var ms []Match
	for _, t := range ts {
		id := strconv.FormatInt(t.ID, 10)
		addr := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
		ev := map[string]any{"target_id": t.ID, "asset": t.Asset, "engine": t.Engine, "address": addr, "interval_minutes": t.IntervalMinutes,
			"last_attempt_result": t.LastAttemptResult, "consecutive_unreachable": t.ConsecutiveUnreachable, "heartbeat_seen": t.HeartbeatSeen}
		if t.LastSeenAt != nil {
			ev["last_seen_at"] = t.LastSeenAt.Format(time.RFC3339)
		}
		if t.LastAnsweredAt != nil {
			ev["last_answered_at"] = t.LastAnsweredAt.Format(time.RFC3339)
		}
		fields := []notify.Field{{Name: "Kaynak", Value: t.Asset, ValueEN: t.Asset}, {Name: "Adres", Value: addr + " (" + t.Engine + ")"}}
		switch t.State {
		case "missing":
			hop := hopHintFor(origins[t.Asset], t.Engine)
			ev["hop"] = hop.EN
			ms = append(ms, Match{Fingerprint: "login_heartbeat|missing|" + id, Count: 1, Evidence: ev,
				Title: "Denetim kaydı yolu kesik: " + t.Asset + " (kalp atışı kaydı gelmedi)",
				Summary: fmt.Sprintf("Veritabanı QubeSight'ın kalp atışı girişine %s yanıt verdi (başarısız giriş), ama son kalp atışı kaydı %s geldi (beklenen en geç %d dakikada bir). Bakılacak yer: %s.",
					fmtTimeTR(t.LastAnsweredAt), fmtTimeTR(t.LastSeenAt), 2*t.IntervalMinutes+10, hop.TR),
				TitleEN: "Audit path broken: " + t.Asset + " (heartbeat record did not arrive)",
				SummaryEN: fmt.Sprintf("The database answered QubeSight's heartbeat login at %s (failed login), but the last heartbeat record arrived at %s (expected at least every %d minutes). Where to look: %s.",
					fmtTimeEN(t.LastAnsweredAt), fmtTimeEN(t.LastSeenAt), 2*t.IntervalMinutes+10, hop.EN),
				Fields: append(fields, notify.Field{Name: "Bakılacak yer", Value: hop.TR, ValueEN: hop.EN, NameEN: "Where to look"})})
		case "unreachable":
			ms = append(ms, Match{Fingerprint: "login_heartbeat|unreachable|" + id, Count: 1, Evidence: ev, Severity: "medium",
				Title:     "Veritabanına ulaşılamıyor (kalp atışı): " + t.Asset,
				Summary:   fmt.Sprintf("QubeSight %s adresine art arda %d kalp atışı denemesinde ulaşamadı: %s. Kümenin üyesiyse bu üye pasif değil, erişilemez durumdadır.", addr, t.ConsecutiveUnreachable, trunc(t.LastError, 200)),
				TitleEN:   "Database unreachable (heartbeat): " + t.Asset,
				SummaryEN: fmt.Sprintf("QubeSight could not reach %s in %d heartbeat attempts in a row: %s. If it is a cluster member, this member is unreachable, not passive.", addr, t.ConsecutiveUnreachable, trunc(t.LastError, 200)),
				Fields:    append(fields, notify.Field{Name: "Hata", Value: trunc(t.LastError, 200), NameEN: "Error"})})
		case "account":
			ms = append(ms, Match{Fingerprint: "login_heartbeat|account|" + id, Count: 1, Evidence: ev, Severity: "high",
				Title:     "qubesightheartbeat hesabı girişi kabul etti: " + t.Asset,
				Summary:   fmt.Sprintf("%s üzerindeki veritabanı qubesightheartbeat kullanıcısıyla rastgele bir parolayı kabul etti: bu adla bir hesap var ya da her parolayı kabul ediyor. Bağlantı hemen kapatıldı, hiçbir şey çalıştırılmadı ve kalp atışı bu hedef için kapatıldı. Hesabı inceleyin.", addr),
				TitleEN:   "The qubesightheartbeat account accepted a login: " + t.Asset,
				SummaryEN: fmt.Sprintf("The database at %s accepted a random password for the user qubesightheartbeat: an account with that name exists or accepts any password. The connection was closed at once, nothing was run and the heartbeat was switched off for this target. Review the account.", addr),
				Fields:    fields})
		}
	}
	return ms
}

func evalHealthLoginHeartbeat(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	db := e.pg()
	if db == nil {
		return stateful(nil), nil
	}
	ts, err := loadHeartbeatTargets(ctx, db, time.Now().UTC())
	if err != nil {
		return evalResult{}, err
	}
	origins := map[string][]string{}
	needOrigins := false
	for _, t := range ts {
		needOrigins = needOrigins || t.State == "missing"
	}
	if needOrigins && e.gm != nil && e.gm.Repo != nil && e.gm.Repo.Conn != nil {
		params := map[string]any{}
		if r, err := e.GetRule(ctx, "source-silence"); err == nil {
			params = r.Params
		}
		if rep, err := e.ComputeAssetHealth(ctx, params); err == nil {
			for _, a := range rep.Assets {
				origins[a.Asset] = a.Origins
			}
		}
	}
	return stateful(loginHeartbeatMatches(ts, origins)), nil
}

// loginHeartbeatHealthyAssets: assets with a healthy heartbeat and target host names (for Guardium agent_down suppression; B4).
func loginHeartbeatHealthyAssets(ctx context.Context, db *sql.DB) map[string]bool {
	out := map[string]bool{}
	ts, err := loadHeartbeatTargets(ctx, db, time.Now().UTC())
	if err != nil {
		return out
	}
	for _, t := range ts {
		if t.State == "ok" {
			for _, n := range []string{t.Asset, t.Host} {
				n = strings.ToLower(strings.TrimSpace(n))
				out[n] = true
				if net.ParseIP(n) == nil {
					out[shortHost(n)] = true
				}
			}
		}
	}
	return out
}

// ---- HTTP (B5, AM6) ----

var errHeartbeatNotFound = errL("kalp atışı hedefi bulunamadı", "heartbeat target not found")
