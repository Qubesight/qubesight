// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/humantime"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
)

// Platform components and health checks. The component list is derived from environment variables (from the install
// topology); every component is probed with a real connection/query. The same list is used in the DR/high
// availability assessment (Assurance Center > Backup and DR).

// Component is a component of the QubeSight platform.
type Component struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// NameLoc: the two languages of the name (the UI shows this); Name is the Turkish text (alarms, old clients). May be empty in a declared replication.
	NameLoc  *Loc   `json:"name_loc,omitempty"`
	Kind     string `json:"kind"` // clickhouse | postgres | redpanda | minio | worker | restore_mysql | vector | cold_store | backup_store
	Endpoint string `json:"endpoint"`
	Critical bool   `json:"critical"`
	Zone     string `json:"zone"`
	Role     string `json:"role"` // standalone | primary | replica
	// Optional: a component deliberately not deployed in this installation (TOPOLOGY_OPTIONAL_NODES); its not responding is not a failure (the UI says "not installed", does not count it "Down").
	Optional bool `json:"optional,omitempty"`
}

// ComponentStatus, bir yoklama sonucudur.
type ComponentStatus struct {
	Component
	Up        bool   `json:"up"`
	LatencyMS int64  `json:"latency_ms"`
	Detail    string `json:"detail"`
	// DetailLoc: the two languages of the detail the product produces; absent for raw error texts (the UI then shows Detail).
	DetailLoc *Loc      `json:"detail_loc,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// comp is a component with a bilingual name.
func comp(id string, name Loc, kind, endpoint string, critical bool) Component {
	return Component{ID: id, Name: name.TR, NameLoc: &name, Kind: kind, Endpoint: endpoint, Critical: critical}
}

// setDetail writes the detail the product produces in two languages (Detail stays Turkish).
func (st *ComponentStatus) setDetail(l Loc) {
	st.Detail, st.DetailLoc = l.TR, &l
}

// LocName is the component's bilingual name (if there is no NameLoc the name is the same in both languages).
func (c Component) LocName() Loc {
	if c.NameLoc != nil {
		return *c.NameLoc
	}
	return L(c.Name, c.Name)
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

// Components produces the component list from the environment variables; the zone and role come from the declared topology.
func (a *Assurance) Components() []Component {
	comps := a.baseComponents()
	if a.zones != nil {
		a.zones(comps)
	}
	return comps
}

// baseComponents is the component list without zone assignment (the topology itself uses it when validating component ids; since the zone assignment
// reads the topology Components would recurse).
func (a *Assurance) baseComponents() []Component {
	pgAddr := ""
	if h := os.Getenv("POSTGRES_HOST"); h != "" {
		// In cluster mode several servers ("pg-a,pg-b") and a port list ("5432,5433"): probing is done with the connection pool, here only
		// displayed. The port list is paired with the server list (previously the whole list was appended after each server and "h:5432,5432" came out).
		pgAddr = strings.Join(pgProbeAddrs(h, envOr("POSTGRES_PORT", "5432")), ",")
	} else if dsn := os.Getenv("POSTGRES_METADATA_DSN"); dsn != "" {
		if u, err := url.Parse(dsn); err == nil && u.Host != "" {
			pgAddr = u.Host
		}
	}
	if pgAddr == "" {
		pgAddr = "metadata-db:5432"
	}
	workerAddr := "worker:8088"
	if w := os.Getenv("WORKER_URL"); w != "" {
		if u, err := url.Parse(w); err == nil && u.Host != "" {
			workerAddr = u.Host
		}
	}
	comps := []Component{
		comp("clickhouse", L("ClickHouse (olay deposu)", "ClickHouse (event store)"), "clickhouse", envOr("CLICKHOUSE_ADDR", "clickhouse:9000"), true),
		comp("postgres", L("PostgreSQL (üst veri, denetim kaydı)", "PostgreSQL (metadata, self-audit)"), "postgres", pgAddr, true),
		comp("redpanda", L("Redpanda (olay kuyruğu)", "Redpanda (event queue)"), "redpanda", envOr("KAFKA_BROKERS", "redpanda:29092"), true),
		comp("worker", L("Worker (ingest / restore)", "Worker (ingest / restore)"), "worker", workerAddr, true),
		comp("restore_mysql", L("Restore MySQL (arşiv hazırlama)", "Restore MySQL (archive staging)"), "restore_mysql", restoreMySQLProbeAddress(), false),
		comp("vector", L("Vector (log toplayıcı)", "Vector (log collector)"), "vector", envOr("VECTOR_ADDR", "vector:5140"), false),
	}
	// MinIO is optional (compose profile "minio", off by default): listed only if its address is given or the profile is on.
	// Previously if no address was given it fell back to the worker's server; on an install without MinIO it gave a false "MinIO is down" alarm.
	if addr := minioProbeAddress(); addr != "" {
		comps = append(comps, comp("minio", L("MinIO (nesne deposu / yedek)", "MinIO (object store / backup)"), "minio", addr, false))
	}
	// The locked store (immutable archive) and the backup store: if configured (assurance_stores.go).
	comps = append(comps, a.storeComponents()...)
	if snmpURL := strings.TrimSpace(os.Getenv("SNMP_WORKER_URL")); snmpURL != "" && snmpURL != strings.TrimSpace(os.Getenv("WORKER_URL")) {
		if u, err := url.Parse(snmpURL); err == nil && u.Host != "" {
			comps = append(comps, comp("snmp_trap", L("SNMP trap alıcısı", "SNMP trap receiver"), "worker", u.Host, false))
		}
	}
	optional := topologyOptionalNodes()
	for i := range comps {
		comps[i].Zone, comps[i].Role = "default", "standalone"
		comps[i].Optional = optional[strings.ReplaceAll(comps[i].ID, "_", "-")]
	}
	return comps
}

// Probe probes a component.
func (a *Assurance) Probe(ctx context.Context, c Component) ComponentStatus {
	st := ComponentStatus{Component: c, CheckedAt: time.Now().UTC()}
	started := time.Now()
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	switch c.Kind {
	case "clickhouse":
		if a.GM.Repo == nil || a.GM.Repo.Conn == nil {
			st.setDetail(L("bağlantı yok", "no connection"))
		} else if err := a.GM.Repo.Conn.Ping(pctx); err != nil {
			st.Detail = err.Error()
		} else {
			st.Up = true
			var v string
			if a.GM.Repo.Conn.QueryRow(pctx, "SELECT version()").Scan(&v) == nil {
				st.Detail = "ClickHouse " + v
			}
		}
	case "postgres":
		db := a.GM.getDB()
		if db == nil {
			st.setDetail(L("bağlantı yok", "no connection"))
		} else if err := db.PingContext(pctx); err != nil {
			st.Detail = err.Error()
		} else {
			st.Up = true
			var v string
			if db.QueryRowContext(pctx, "SHOW server_version").Scan(&v) == nil {
				st.Detail = "PostgreSQL " + v
			}
		}
	case "worker":
		req, _ := http.NewRequestWithContext(pctx, http.MethodGet, "http://"+c.Endpoint+"/healthz", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			st.Detail = err.Error()
		} else {
			resp.Body.Close()
			st.Up = resp.StatusCode < 500
			st.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
	case storeKindCold:
		a.probeColdStore(pctx, &st)
	case "minio":
		req, _ := http.NewRequestWithContext(pctx, http.MethodGet, "http://"+c.Endpoint+"/minio/health/live", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			st.Detail = err.Error()
		} else {
			resp.Body.Close()
			st.Up = resp.StatusCode == 200
			st.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
	default:
		d := net.Dialer{Timeout: 3 * time.Second}
		first := strings.Split(c.Endpoint, ",")[0]
		conn, err := d.DialContext(pctx, "tcp", first)
		if err != nil {
			st.Detail = err.Error()
		} else {
			conn.Close()
			st.Up = true
			st.setDetail(L("TCP bağlantısı kuruldu", "TCP connection established"))
		}
	}
	st.LatencyMS = time.Since(started).Milliseconds()
	return st
}

// ProbeAll probes all components concurrently.
func (a *Assurance) ProbeAll(ctx context.Context) []ComponentStatus {
	comps := a.Components()
	out := make([]ComponentStatus, len(comps))
	var wg sync.WaitGroup
	for i, c := range comps {
		wg.Add(1)
		go func(i int, c Component) {
			defer wg.Done()
			out[i] = a.Probe(ctx, c)
		}(i, c)
	}
	wg.Wait()
	return out
}

// ---- health rules ----

type healthState struct {
	mu          sync.Mutex
	compFails   map[string]int
	auditFailed int64
}

var hs = &healthState{compFails: map[string]int{}}

func healthKinds() map[string]evaluator {
	return map[string]evaluator{
		"health_component":         evalHealthComponent,
		"health_disk":              evalHealthDisk,
		"health_rollup_lag":        evalHealthRollupLag,
		"health_restore_failed":    evalHealthRestoreFailed,
		"health_notification":      evalHealthNotification,
		"health_audit_write":       evalHealthAuditWrite,
		"health_no_channel":        evalHealthNoChannel,
		"health_forwarding":        evalHealthForwarding,
		"health_backup_overdue":    evalHealthBackupOverdue,
		"health_backup_failed":     evalHealthBackupFailed,
		"health_dr_drill":          evalHealthDRDrill,
		"health_scan_failed":       evalHealthScanFailed,
		"health_logmine_failed":    evalHealthLogMineFailed,
		"health_storage_lifecycle": evalHealthStorageLifecycle,
		"health_update":            evalHealthUpdate,
		"health_install_dir":       evalHealthInstallDir, // 2.0.140: install_health_state.go
		"health_license_end":       evalHealthLicenseEnd,
		"health_masking":           evalHealthMasking,
		"health_history_import":    evalHealthHistoryImport,
		// Server resources (2.0.139, health_host.go)
		"health_host_disk":       evalHealthHostDisk,
		"health_host_memory":     evalHealthHostMemory,
		"health_host_cpu":        evalHealthHostCPU,
		"health_disk_forecast":   evalHealthDiskForecast,
		"health_login_heartbeat": evalHealthLoginHeartbeat,
	}
}

func stateful(ms []Match) evalResult { return evalResult{Matches: ms, Stateful: true} }

// statefulKeep is stateful plus fingerprints that were not judged this round (their facts were unknown): open alerts with them stay open.
func statefulKeep(ms []Match, keep []string) evalResult {
	return evalResult{Matches: ms, Stateful: true, Keep: keep}
}

func evalHealthComponent(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	need := pInt(ec.Rule.Params, "consecutive_failures", 2)
	critOnly := pBool(ec.Rule.Params, "critical_only", true)
	var ms []Match
	for _, st := range e.asr().ProbeAll(ctx) {
		if critOnly && !st.Critical {
			continue
		}
		hs.mu.Lock()
		if st.Up {
			hs.compFails[st.ID] = 0
		} else {
			hs.compFails[st.ID]++
		}
		fails := hs.compFails[st.ID]
		hs.mu.Unlock()
		if st.Up || fails < need {
			continue
		}
		ms = append(ms, Match{
			Fingerprint: "component|" + st.ID, Title: "Bileşen erişilemiyor: " + st.Name,
			Summary:   fmt.Sprintf("%s (%s) art arda %d yoklamada yanıt vermedi: %s", st.Name, st.Endpoint, fails, st.Detail),
			TitleEN:   "Component unreachable: " + st.LocName().EN,
			SummaryEN: fmt.Sprintf("%s (%s) did not respond to %d consecutive probes: %s", st.LocName().EN, st.Endpoint, fails, componentDetailEN(st)),
			Count:     1,
			Evidence:  map[string]any{"component": st.ID, "endpoint": st.Endpoint, "detail": st.Detail, "consecutive_failures": fails, "zone": st.Zone},
			Fields:    []notify.Field{{Name: "Bileşen", Value: st.Name, ValueEN: st.LocName().EN}, {Name: "Adres", Value: st.Endpoint}, {Name: "Hata", Value: st.Detail, ValueEN: componentDetailEN(st)}},
		})
	}
	// A full node in the cluster whose worker is not running (no heartbeat for 3 min): the local "worker:8088" probe sees only this node's worker.
	now := time.Now().UTC()
	// Unreachable node (health_node_down.go): all cluster ports are closed; a single "Cluster node unreachable" alarm, that node's worker alarm is under it.
	grouped := map[string][]string{}
	downNodes, nodeSpec := clusterNodesDown(ctx, e.asr().pg(), pInt(ec.Rule.Params, "node_consecutive_failures", 2), now)
	for _, sw := range e.asr().clusterStaleWorkers(ctx) {
		if _, gone := downNodes[sw.Node]; gone {
			grouped[sw.Node] = append(grouped[sw.Node], "worker")
			continue
		}
		p := staleWorkerProblem(sw, now)
		ms = append(ms, Match{
			Fingerprint: "component|worker@" + sw.Node, Title: "Bileşen çalışmıyor: worker (" + sw.Node + ")",
			Summary: p.TR, TitleEN: "Component not running: worker (" + sw.Node + ")", SummaryEN: p.EN, Count: 1,
			Evidence: map[string]any{"component": "worker", "node": sw.Node, "last_beat": sw.Last},
			Fields: []notify.Field{{Name: "Bileşen", Value: "worker", ValueEN: "worker"}, {Name: "Düğüm", Value: sw.Node, ValueEN: sw.Node},
				{Name: "Son sinyal", Value: humantime.DateTimeSec(sw.Last.UTC(), "tr") + " UTC", ValueEN: humantime.DateTimeSec(sw.Last.UTC(), "en") + " UTC"}},
		})
	}
	if len(downNodes) > 0 {
		ms = append(ms, nodeDownMatches(downNodes, nodeSpec, grouped)...)
	}
	// Log loss: events Vector could not write to Kafka and dropped (workers write kind=vector_loss to pipeline_drop_counts; all nodes in a cluster).
	// It must never happen in a lossless configuration; if there is any in the last 24 hours a critical alarm stays open.
	if m, ok := vectorLossMatch(ctx, e.asr().pg()); ok {
		ms = append(ms, m)
	}
	// Vector did not load the written configuration: each control-plane probes its own node and writes to system_settings (vector_config_state.go);
	// wherever the engine runs it reads the state of all nodes, a separate alarm per node (no open/close flapping).
	if states, err := readVectorCfgStates(ctx, e.asr().pg()); err == nil {
		ms = append(ms, vectorConfigMatches(states, time.Now().UTC())...)
	}
	// A QubeSight container running with an image different from the configuration (e.g. an assistant left behind in a patch): image_drift_state.go.
	if states, err := readImageDriftStates(ctx, e.asr().pg()); err == nil {
		ms = append(ms, imageDriftMatches(states, time.Now().UTC())...)
	}
	// Single-replica log topic in a cluster (log loss on a broker loss): a permanent state, consecutive probes are not awaited. Not checked while membership is changing (node
	// work in progress / join pending): a new broker is visible before topics are upgraded and would produce a false critical alarm (cluster_change.go).
	if m, ok := clusterReplicationMatch(ctx, e.asr().pg()); ok {
		ms = append(ms, m)
	}
	// ClickHouse replication that does not progress (2.0.141): delay above the limit, a queue entry that keeps failing (NO_REPLICA_HAS_PART), a repair that needs attention.
	// Before this, the delay was only a line on the cluster page; in a real incident it reached 10 hours and nothing alarmed. Enterprise only (ch_stuck_ee.go).
	ms = append(ms, e.asr().clickhouseReplicationMatches(ctx, pInt(ec.Rule.Params, "replication_delay_seconds", 300))...)
	return stateful(ms), nil
}

func evalHealthDisk(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	// 2.0.139: when the per-node health_host_disk is enabled the old kind (only the attached ClickHouse) produces no result: one disk does not produce two alarms.
	if hostDiskRuleActive(ctx, e) {
		return stateful(nil), nil
	}
	threshold := float64(pInt(ec.Rule.Params, "used_percent", 85))
	rows, err := e.gm.Repo.Conn.Query(ctx, `SELECT name, path, total_space, free_space FROM system.disks WHERE total_space > 0 AND type = 'Local'`)
	if err != nil {
		return evalResult{}, err
	}
	defer rows.Close()
	var ms []Match
	for rows.Next() {
		var name, path string
		var total, free uint64
		if err := rows.Scan(&name, &path, &total, &free); err != nil {
			return evalResult{}, err
		}
		used := 100 * float64(total-free) / float64(total)
		if used < threshold {
			continue
		}
		ms = append(ms, Match{
			Fingerprint: "disk|" + name, Title: fmt.Sprintf("Disk dolu: ClickHouse diski %q %%%.0f", name, used),
			Summary: fmt.Sprintf("%s (%s) %%%.1f dolu; boş alan %.1f GB.", name, path, used, float64(free)/1e9), Count: 1,
			TitleEN:   fmt.Sprintf("Disk full: ClickHouse disk %q at %.0f%%", name, used),
			SummaryEN: fmt.Sprintf("%s (%s) is %.1f%% full; %.1f GB free.", name, path, used, float64(free)/1e9),
			Evidence:  map[string]any{"disk": name, "path": path, "used_percent": used, "free_bytes": free, "total_bytes": total},
			Fields:    []notify.Field{{Name: "Disk", Value: name}, {Name: "Kullanım", Value: fmt.Sprintf("%%%.1f", used), ValueEN: fmt.Sprintf("%.1f%%", used)}, {Name: "Boş", Value: fmt.Sprintf("%.1f GB", float64(free)/1e9)}},
		})
	}
	return stateful(ms), rows.Err()
}

func evalHealthRollupLag(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	maxLag := time.Duration(pInt(ec.Rule.Params, "max_lag_minutes", 15)) * time.Minute
	st := currentDashStatus()
	var ms []Match
	if st.Err != "" || (!st.Ready && time.Duration(st.Lag)*time.Millisecond > maxLag) {
		detail, detailEN := st.Err, st.Err
		if detail == "" {
			lag := (time.Duration(st.Lag) * time.Millisecond).Round(time.Second)
			detail, detailEN = fmt.Sprintf("işlenmemiş aralık %s", lag), fmt.Sprintf("unprocessed range %s", lag)
		}
		ms = append(ms, Match{Fingerprint: "rollup|lag", Title: "Dashboard ön-hesap katmanı geride", Summary: detail, Count: 1,
			TitleEN: "Dashboard pre-aggregation layer lagging", SummaryEN: detailEN,
			Evidence: map[string]any{"lag_ms": st.Lag, "error": st.Err}, Fields: []notify.Field{{Name: "Ayrıntı", Value: detail, ValueEN: detailEN}}})
	}
	return stateful(ms), nil
}

func evalHealthRestoreFailed(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	hours := pInt(ec.Rule.Params, "window_hours", 24)
	if pStr(ec.Rule.Params, "check", "") == "mismatch" {
		return evalRestoreMismatch(ctx, e, hours)
	}
	var exists uint64
	if err := e.gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'guardium_restore_files'`).Scan(&exists); err != nil || exists == 0 {
		return stateful(nil), nil
	}
	rows, err := e.gm.Repo.Conn.Query(ctx, fmt.Sprintf(`SELECT file_name, substring(last_error, 1, 200), toString(updated_at) FROM guardium_restore_files FINAL
		WHERE status = 'error' AND updated_at > now() - toIntervalHour(%d) ORDER BY updated_at DESC LIMIT 20`, hours))
	if err != nil {
		return evalResult{}, err
	}
	defer rows.Close()
	var files []map[string]string
	for rows.Next() {
		var f, errMsg, at string
		if rows.Scan(&f, &errMsg, &at) == nil {
			files = append(files, map[string]string{"file": f, "error": errMsg, "at": at})
		}
	}
	if err := rows.Err(); err != nil {
		return evalResult{}, err
	}
	var ms []Match
	if len(files) > 0 {
		// Examples are limited to 20; the title shows the real count (previously it said "at least 20 files").
		total := uint64(len(files))
		_ = e.gm.Repo.Conn.QueryRow(ctx, fmt.Sprintf(`SELECT count() FROM guardium_restore_files FINAL
			WHERE status = 'error' AND updated_at > now() - toIntervalHour(%d)`, hours)).Scan(&total)
		ms = append(ms, Match{Fingerprint: "restore|errors", Title: fmt.Sprintf("Restore hataları: son %d saatte %d dosya", hours, total), Count: 1,
			Summary:   fmt.Sprintf("Restore edilemeyen arşivler var; örnek: %s — %s", files[0]["file"], files[0]["error"]),
			TitleEN:   fmt.Sprintf("Restore errors: %s in the last %s", enCount(total, "file", "files"), enCount(hours, "hour", "hours")),
			SummaryEN: fmt.Sprintf("Some archives could not be restored; example: %s — %s", files[0]["file"], files[0]["error"]),
			Evidence:  map[string]any{"files": files, "window_hours": hours},
			Fields:    []notify.Field{{Name: "Dosya sayısı", Value: strconv.FormatUint(total, 10)}, {Name: "Örnek", Value: files[0]["file"]}, {Name: "Hata", Value: files[0]["error"]}}})
	}
	return stateful(ms), nil
}

func evalHealthNotification(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	stats, err := e.notify.Stats(ctx)
	if err != nil {
		return evalResult{}, err
	}
	var ms []Match
	for _, s := range stats {
		if !s.Enabled {
			continue
		}
		bad, badEN := "", ""
		if s.Dead24h > 0 {
			bad = fmt.Sprintf("son 24 saatte %d bildirim teslim edilemedi (ölü mektup): %s", s.Dead24h, trunc(s.LastError, 160))
			badEN = fmt.Sprintf("%s not be delivered in the last 24 hours (dead letter): %s", enCount(s.Dead24h, "notification could", "notifications could"), trunc(s.LastError, 160))
		} else if s.LastTestOK != nil && !*s.LastTestOK {
			bad, badEN = "son kanal sınaması başarısız", "the last channel test failed"
		}
		if bad == "" {
			continue
		}
		ms = append(ms, Match{Fingerprint: "notify|" + s.ChannelID, Title: "Bildirim kanalı sorunlu: " + s.Name, Summary: bad, Count: 1,
			TitleEN: "Notification channel failing: " + s.Name, SummaryEN: badEN,
			Evidence: map[string]any{"channel": s.Name, "type": s.Type, "dead_24h": s.Dead24h, "pending": s.Pending, "last_error": s.LastError},
			Fields:   []notify.Field{{Name: "Kanal", Value: s.Name + " (" + s.Type + ")"}, {Name: "Sorun", Value: bad, ValueEN: badEN}}})
	}
	// 2.0.139 assurance chain: person ticket mails (they do not go through the Notification channel queue, they have their own retry path). If a send whose attempts
	// are exhausted remains a single alarm; the alarm resolves by itself when the message goes or the ticket closes (stateful).
	if n, last, maxAttempts, err := ticketMailFailures(ctx, e.pg()); err == nil && n > 0 {
		bad := fmt.Sprintf("%d açık ticket'ın postası %d denemeden sonra gönderilemedi: %s", n, maxAttempts, trunc(last, 160))
		badEN := fmt.Sprintf("Mail for %s could not be sent after %d attempts: %s", enCount(n, "open ticket", "open tickets"), maxAttempts, trunc(last, 160))
		ms = append(ms, Match{Fingerprint: "notify|person-tickets", Title: "Kişi ticket postaları gönderilemiyor", Summary: bad, Count: int64(n),
			TitleEN: "Person ticket mails cannot be sent", SummaryEN: badEN,
			Evidence: map[string]any{"channel": "person-tickets", "tickets": n, "last_error": trunc(last, 300), "link": "/assurance/tickets"},
			Fields:   []notify.Field{{Name: "Kanal", NameEN: "Channel", Value: "Kişi ticket postaları", ValueEN: "Person ticket mails"}, {Name: "Sorun", NameEN: "Problem", Value: bad, ValueEN: badEN}}})
	}
	return stateful(ms), nil
}

func evalHealthAuditWrite(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	n, last := e.audit.FailureCount() // records dropped permanently
	hs.mu.Lock()
	prev := hs.auditFailed
	hs.auditFailed = n
	hs.mu.Unlock()
	var ms []Match
	// Real loss: if records were dropped in the last 10 minutes there is a gap in the audit trail.
	if n > 0 && (n > prev || time.Since(last) < 10*time.Minute) {
		ms = append(ms, Match{Fingerprint: "audit|write", Title: "Denetim kayıtları yazılamıyor", Count: int64(n),
			Summary:   fmt.Sprintf("Başlangıçtan beri %d denetim kaydı yazılamadı (son: %s). Denetim izi eksik kalıyor.", n, humantime.DateTime(last.UTC(), "tr")+" UTC"),
			TitleEN:   "Self-audit records cannot be written",
			SummaryEN: fmt.Sprintf("%s not be written since startup (latest: %s). The audit trail has gaps.", enCount(n, "audit record could", "audit records could"), humantime.DateTime(last.UTC(), "en")+" UTC"),
			Evidence:  map[string]any{"failures": n, "last_failure": last.UTC().Format(time.RFC3339)}})
	}
	// An ongoing write problem: records were not lost but cannot be written for more than a minute (a PostgreSQL failover is shorter than this; a brief disconnection raises no alarm).
	if q, since := e.audit.AuditBacklog(); q > 0 && !since.IsZero() && time.Since(since) > e.audit.BacklogAlertAfter() && len(ms) == 0 {
		ms = append(ms, Match{Fingerprint: "audit|write", Title: "Denetim kayıtları yazılamıyor", Count: int64(q),
			Summary:   fmt.Sprintf("%d denetim kaydı %s tarihinden beri yazılamıyor (veritabanı yazılabilir değil); kayıtlar %s bekliyor ve yazılabilir olunca eklenecek.", q, humantime.DateTime(since.UTC(), "tr")+" UTC", auditWhereTR(e.audit.SpoolOnDisk())),
			TitleEN:   "Self-audit records cannot be written",
			SummaryEN: fmt.Sprintf("%s been waiting since %s because the database is not writable; %s kept %s and will be written when it is.", enCount(q, "audit record has", "audit records have"), pluralWord(q, "it is", "they are"), humantime.DateTime(since.UTC(), "en")+" UTC", auditWhereEN(e.audit.SpoolOnDisk())),
			Evidence:  map[string]any{"waiting": q, "waiting_since": since.UTC().Format(time.RFC3339)}})
	}
	return stateful(ms), nil
}

func evalHealthNoChannel(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	chans, err := e.notify.ListChannels(ctx)
	if err != nil {
		return evalResult{}, err
	}
	for _, c := range chans {
		if c.Enabled {
			return stateful(nil), nil
		}
	}
	// The e-mail sent to rule recipients with the server in Settings > General is also a delivery path.
	if e.notify.ruleMailInUse(ctx) {
		return stateful(nil), nil
	}
	return stateful([]Match{{Fingerprint: "notify|no_channel", Title: "Etkin bildirim kanalı yok", Count: 1,
		Summary:   "Alarmlar üretiliyor ancak e-posta/syslog/webhook kanalı tanımlı değil; sorunlar kimseye iletilmez.",
		TitleEN:   "No enabled notification channel",
		SummaryEN: "Alerts are being raised, but no e-mail/syslog/webhook channel is configured; problems are not delivered to anyone.",
		Evidence:  map[string]any{"channels": len(chans)}}}), nil
}

func evalHealthForwarding(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	maxBacklog := int64(pInt(ec.Rule.Params, "max_backlog", 500))
	stats, err := e.notify.Stats(ctx)
	if err != nil {
		return evalResult{}, err
	}
	var ms []Match
	for _, s := range stats {
		if s.Forward == nil || !s.Enabled {
			continue
		}
		f := s.Forward
		if f.Backlog > maxBacklog || (f.Backlog > 0 && f.LastError != "" && f.LastSentAt != nil && time.Since(*f.LastSentAt) > 15*time.Minute) {
			ms = append(ms, Match{Fingerprint: "forward|" + s.ChannelID, Title: "Denetim kaydı syslog/SIEM akışı geride: " + s.Name, Count: f.Backlog,
				Summary:   fmt.Sprintf("%d denetim kaydı iletilmeyi bekliyor; son hata: %s", f.Backlog, trunc(f.LastError, 200)),
				TitleEN:   "Self-audit syslog/SIEM forwarding lagging: " + s.Name,
				SummaryEN: fmt.Sprintf("%s waiting to be forwarded; last error: %s", enCount(f.Backlog, "audit record", "audit records"), trunc(f.LastError, 200)),
				Evidence:  map[string]any{"backlog": f.Backlog, "failed": f.Failed, "last_error": f.LastError, "last_seq": f.LastSeq, "head_seq": f.HeadSeq},
				Fields:    []notify.Field{{Name: "Kanal", Value: s.Name}, {Name: "Bekleyen", Value: strconv.FormatInt(f.Backlog, 10)}}})
		}
	}
	return stateful(ms), nil
}

// evalHealthBackupOverdue: produces an alarm if backup is off or the last successful backup is older than the RPO period.
func evalHealthBackupOverdue(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	b := e.asr().Backup
	if b == nil || b.db() == nil {
		return stateful(nil), nil
	}
	cfg := b.Config(ctx)
	var ms []Match
	if !cfg.Enabled {
		ms = append(ms, Match{Fingerprint: "backup|disabled", Title: "Otomatik yedekleme devre dışı", Count: 1,
			Summary: "Otomatik yedekleme devre dışı: üst veri ve denetim izi yedeklenmiyor.", Evidence: map[string]any{"enabled": false},
			TitleEN: "Automatic backup disabled", SummaryEN: "Automatic backup is disabled: metadata and the self-audit trail are not being backed up."})
		return stateful(ms), nil
	}
	runs, err := b.Runs(ctx, "", 200)
	if err != nil {
		return evalResult{}, err
	}
	kinds := []string{"postgres"}
	if cfg.ClickHouse.Enabled {
		kinds = append(kinds, "clickhouse")
	}
	limit := time.Duration(pInt(ec.Rule.Params, "rpo_hours", cfg.RPOHours)) * time.Hour
	for _, kind := range kinds {
		var last *BackupRun
		for i := range runs {
			if runs[i].Kind == kind && runs[i].Status == "success" {
				last = &runs[i]
				break
			}
		}
		// If there is no backup yet give the first scheduled run time (the first RPO window after install).
		if last == nil {
			var first time.Time
			_ = b.db().QueryRowContext(ctx, `SELECT coalesce(min(started_at), NOW()) FROM backup_runs WHERE kind = $1`, kind).Scan(&first)
			if time.Since(first) < limit {
				continue
			}
		} else if time.Since(last.StartedAt) <= limit {
			continue
		}
		age, ageEN := "hiç", "never"
		ev := map[string]any{"kind": kind, "rpo_hours": int(limit.Hours())}
		if last != nil {
			age, ageEN = roundDur(time.Since(last.StartedAt))+" önce", roundDurEN(time.Since(last.StartedAt))+" ago"
			ev["last_success"] = last.StartedAt.Format(time.RFC3339)
		}
		ms = append(ms, Match{Fingerprint: "backup|overdue|" + kind, Title: "Yedek gecikmiş: " + kind, Count: 1,
			Summary:   fmt.Sprintf("%s için son başarılı yedek: %s; RPO hedefi %d saat aşıldı.", kind, age, int(limit.Hours())),
			TitleEN:   "Backup overdue: " + kind,
			SummaryEN: fmt.Sprintf("Last successful %s backup: %s; the RPO target of %d hours has been exceeded.", kind, ageEN, int(limit.Hours())),
			Evidence:  ev, Fields: []notify.Field{{Name: "Tür", Value: kind}, {Name: "Son başarılı", Value: age, ValueEN: ageEN}}})
	}
	return stateful(ms), nil
}

// evalHealthBackupFailed: produces an alarm if the latest backup run of a kind failed (the next successful run resolves the alarm).
func evalHealthBackupFailed(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	b := e.asr().Backup
	if b == nil || b.db() == nil {
		return stateful(nil), nil
	}
	runs, err := b.Runs(ctx, "", 100)
	if err != nil {
		return evalResult{}, err
	}
	seen := map[string]bool{}
	var ms []Match
	for _, r := range runs {
		if seen[r.Kind] || r.Status == "running" {
			continue
		}
		seen[r.Kind] = true
		if r.Status == "failed" {
			ms = append(ms, Match{Fingerprint: "backup|failed|" + r.Kind, Title: "Yedek koşusu başarısız: " + r.Kind, Count: 1,
				Summary:   fmt.Sprintf("%s yedeği başarısız oldu: %s", r.Kind, trunc(r.Error, 300)),
				TitleEN:   "Backup run failed: " + r.Kind,
				SummaryEN: fmt.Sprintf("The %s backup failed: %s", r.Kind, trunc(r.Error, 300)),
				Evidence:  map[string]any{"run_id": r.ID, "kind": r.Kind, "error": trunc(r.Error, 500), "started_at": r.StartedAt.Format(time.RFC3339), "destinations": r.Destinations},
				Fields:    []notify.Field{{Name: "Tür", Value: r.Kind}, {Name: "Hata", Value: trunc(r.Error, 200)}}})
		}
	}
	return stateful(ms), nil
}

// evalHealthDRDrill: produces an alarm if the last restore rehearsal failed or is older than twice the rehearsal interval.
func evalHealthDRDrill(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	a := e.asr()
	if a.DR == nil || a.Backup == nil || a.DR.db() == nil {
		return stateful(nil), nil
	}
	drills, err := a.DR.Drills(ctx, 20)
	if err != nil {
		return evalResult{}, err
	}
	var ms []Match
	var last *Drill
	for i := range drills {
		if drills[i].Type == "restore" {
			last = &drills[i]
			break
		}
	}
	if last != nil && last.Result == "fail" {
		ms = append(ms, Match{Fingerprint: "drill|failed", Title: "Geri yükleme provası başarısız", Count: 1,
			Summary: fmt.Sprintf("Son geri yükleme provası başarısız (%s): %s", humantime.DateTime(last.At, "tr"), trunc(last.Notes, 300)), Evidence: map[string]any{"drill_id": last.ID, "notes": trunc(last.Notes, 500)},
			TitleEN: "Restore drill failed", SummaryEN: fmt.Sprintf("The last restore drill failed (%s): %s", humantime.DateTime(last.At, "en"), trunc(last.Notes, 300))})
	}
	cfg := a.Backup.Config(ctx)
	if cfg.DrillIntervalDays > 0 && last != nil && time.Since(last.At) > time.Duration(cfg.DrillIntervalDays*2)*24*time.Hour {
		ms = append(ms, Match{Fingerprint: "drill|overdue", Title: "Geri yükleme provası gecikmiş", Count: 1,
			Summary: fmt.Sprintf("Son geri yükleme provası %s önce yapıldı (aralık: %d gün).", roundDur(time.Since(last.At)), cfg.DrillIntervalDays), Evidence: map[string]any{"last": last.At.Format(time.RFC3339)},
			TitleEN: "Restore drill overdue", SummaryEN: fmt.Sprintf("The last restore drill was %s ago (interval: %d days).", roundDurEN(time.Since(last.At)), cfg.DrillIntervalDays)})
	}
	return stateful(ms), nil
}

// evalHealthLogMineFailed: produces an alarm if sensitive data discovery from the logs fails repeatedly; the next successful (or "no change") analysis resolves the alarm.
func evalHealthLogMineFailed(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	a := e.asr()
	if a == nil || a.LogMine == nil || a.LogMine.db() == nil {
		return stateful(nil), nil
	}
	n := pInt(ec.Rule.Params, "consecutive_failures", 3)
	fails, last, err := a.LogMine.ConsecutiveFailures(ctx)
	if err != nil {
		return evalResult{}, err
	}
	if fails < n || last == nil {
		return stateful(nil), nil
	}
	return stateful([]Match{{Fingerprint: "logmine|failed", Title: "Loglardan hassas veri keşfi başarısız", Count: 1,
		Summary:   fmt.Sprintf("Loglardan hassas veri keşfi art arda %d kez başarısız oldu: %s", fails, trunc(last.Error, 300)),
		TitleEN:   "Sensitive data discovery from logs failed",
		SummaryEN: fmt.Sprintf("Sensitive data discovery from logs failed %d times in a row: %s", fails, trunc(last.Error, 300)),
		Evidence:  map[string]any{"run_id": last.ID, "consecutive_failures": fails, "error": trunc(last.Error, 500)},
		Fields:    []notify.Field{{Name: "Art arda başarısız", Value: strconv.Itoa(fails)}, {Name: "Hata", Value: trunc(last.Error, 200)}}}}), nil
}

// asr reaches the Assurance instance the engine is bound to (for component probes).
func (e *AlertEngine) asr() *Assurance { return e.assurance }

// ---- source silence (dead man's switch) ----

// AssetHealth is the log stream health of a monitored database server.
type AssetHealth struct {
	Asset  string `json:"asset"`
	Engine string `json:"engine"`
	// Engines: all the products the asset (server address) carries; Engine is only an example (MySQL and PostgreSQL can be at the same address).
	Engines       []string   `json:"engines,omitempty"`
	Status        string     `json:"status"` // ok | silent | sparse_ok | inactive | historical
	LastEvent     *time.Time `json:"last_event"`
	LastReceived  *time.Time `json:"last_received"`
	SilentMinutes int64      `json:"silent_minutes"`
	ExpectedMax   int64      `json:"expected_max_silence_minutes"`
	ActiveHours   int        `json:"active_hours"`
	Events        int64      `json:"events"`
	Events24h     int64      `json:"events_24h"`
	P95GapMinutes int64      `json:"p95_gap_minutes"`
	Sparse        bool       `json:"sparse"`
	// AuditOffSuspect: a source with a regular stream (not sparse) has been silent longer than the expected time; this is how auditing being turned off at the source or
	// the collector disconnecting looks. The silence of sparse sources counts only as "silent" (the server may be calm).
	AuditOffSuspect bool `json:"audit_off_suspect"`
	// Origins: the sources the record came from (source: guardium:<collector>, restore:<collector> = restore from archive, kafka:..., syslog ...), read from its last
	// active hour. This is how the screen writes where an asset shown with a server address came from.
	Origins []string `json:"origins,omitempty"`
	// ArchiveOnly: in the period examined this asset has no record at all from the live stream, all its records were restored from the archive (counts as historical).
	ArchiveOnly bool `json:"archive_only,omitempty"`
	// StreamAlive: an asset shown by stream name (kafka:/eventhub:/kinesis:, with no server identity in its records) went silent but the same stream continues to bring the records of other
	// servers: the collector has not disconnected, only the records without identity have ended. It does not count as silent and produces no alarm.
	StreamAlive bool `json:"stream_alive,omitempty"`
	// Heartbeat (2.0.115): the audit source on its own server; "last audit record" counts not only events but also the server's unwritten records
	// (Percona 8.0 Ping, startup/shutdown...) and the expected silence derives from the source's own rhythm in the last 24 hours (audit_heartbeat.go).
	Heartbeat         bool       `json:"heartbeat,omitempty"`
	LastRecord        *time.Time `json:"last_record,omitempty"`
	TypicalGapSeconds int64      `json:"typical_gap_seconds,omitempty"`
	// Cluster / MemberState (2.0.139, source_clusters.go): if the source is a member of a cluster, the cluster summary and the member state (active | passive | silent |
	// inactive | historical). A passive member's Status is "passive" and it produces no alarm through source_silence.
	Cluster     *AssetCluster `json:"cluster,omitempty"`
	MemberState string        `json:"member_state,omitempty"`
	// PassiveProof: the proof that the passive member is alive (A3): heartbeat (the login heartbeat record arrived within its time) | guardium (the Guardium
	// agent on that server is active) | "" (not verified: no heartbeat).
	PassiveProof string `json:"passive_proof,omitempty"`
	// LoginHeartbeat: the state of the source's login heartbeat target, if it has one (login_heartbeat.go).
	LoginHeartbeat *AssetLoginHeartbeat `json:"login_heartbeat,omitempty"`
	// QuietProven: the source is silent but the login heartbeat proves the path is alive; the silence is not an alarm (B4).
	QuietProven bool `json:"quiet_proven,omitempty"`
}

// assetProduct is the kind of the source shown as the "product" on screen. For a database server the engine in the events (ORACLE, SQLSERVER...);
// for prefixed sources the source itself: restore:/guardium: is the Guardium collector (the engine in the events belongs to the databases behind it and
// is mixed), kafka:/eventhub:/kinesis: is a stream. For filebeat: sources if the engine is known it stays. UNKNOWN if unknown.
func assetProduct(asset, engine string) string {
	engine = strings.ToUpper(strings.TrimSpace(engine))
	switch {
	case strings.HasPrefix(asset, "restore:"), strings.HasPrefix(asset, "guardium:"):
		return "GUARDIUM"
	case strings.HasPrefix(asset, "kafka:"):
		return "KAFKA"
	case strings.HasPrefix(asset, "eventhub:"):
		return "EVENTHUB"
	case strings.HasPrefix(asset, "kinesis:"):
		return "KINESIS"
	case engine != "" && engine != "UNKNOWN":
		return engine
	case strings.HasPrefix(asset, "filebeat:"):
		return "FILEBEAT"
	}
	return "UNKNOWN"
}

// AssetHealthReport is the health of all assets and the evaluation reference.
type AssetHealthReport struct {
	Mode      string        `json:"mode"` // live | archive
	Reference time.Time     `json:"reference"`
	Assets    []AssetHealth `json:"assets"`
	// IngestAllowlist is the source IP allow-list state of the log ingest endpoints (only the Source Health endpoint fills it; a warning on screen when "off").
	IngestAllowlist *IngestAllowlistBrief `json:"ingest_allowlist,omitempty"`
	// RemovedCount: the number of sources removed from monitoring (Source Health > Remove) and that have sent no records since, therefore not in the list.
	RemovedCount int `json:"removed_count"`
	// Clusters: the state of the source clusters (2.0.139; source_clusters.go).
	Clusters []ClusterHealth `json:"clusters,omitempty"`
}

// ComputeAssetHealth computes the silence/stream health from the asset's hourly summary.
// The longest expected silence is derived from the asset's own history (low-traffic assets do not produce false alarms).
func (e *AlertEngine) ComputeAssetHealth(ctx context.Context, p map[string]any) (AssetHealthReport, error) {
	rep := AssetHealthReport{}
	minSilence := pInt(p, "min_silence_minutes", 60)
	sparseHours := pInt(p, "sparse_silence_hours", 24)
	mult := pInt(p, "multiplier", 3)
	lookback := pInt(p, "lookback_days", 14)
	forgetDays := pInt(p, "forget_days", 30)
	minActive := pInt(p, "min_active_hours", 6)
	mode := pStr(p, "mode", "auto")
	// Restore (restore:) sources are a one-time history import; no continuous stream is expected. The same criterion as the alarm rule.
	var historical interface{ MatchString(string) bool }
	if excl := pStr(p, "exclude_assets_regex", "^restore:"); excl != "" {
		if r, err := compileGoRegexp(excl); err == nil {
			historical = r
		}
	}
	conn := e.gm.Repo.Conn
	sp := silenceParams{MinSilence: minSilence, SparseHours: sparseHours, Mult: mult, MinActive: minActive}
	// Source clusters (2.0.139): the members' hourly series are kept for the cluster rhythm (no new query). If it cannot be read the cluster evaluation is skipped
	// (each member is evaluated alone as before: monitoring does not narrow).
	var clusters []SourceCluster
	memberOf := map[string]bool{}
	if db := e.gm.getDB(); db != nil {
		if cl, err := loadSourceClusters(ctx, db); err == nil {
			clusters = cl
			for _, c := range cl {
				for _, m := range c.Members {
					memberOf[m] = true
				}
			}
		}
	}
	memberHours := map[string][]uint32{}

	var liveRecv, horizon time.Time
	_ = conn.QueryRow(ctx, `SELECT max(live_received), max(last_ts) FROM dash_asset_hourly`).Scan(&liveRecv, &horizon)
	now := time.Now().UTC()
	switch mode {
	case "live":
		rep.Mode, rep.Reference = "live", now
	case "archive":
		rep.Mode, rep.Reference = "archive", horizon.UTC()
	default:
		if !liveRecv.IsZero() && now.Sub(liveRecv.UTC()) < 24*time.Hour {
			rep.Mode, rep.Reference = "live", now
		} else {
			rep.Mode, rep.Reference = "archive", horizon.UTC()
		}
	}
	if rep.Reference.IsZero() {
		rep.Reference = now
	}
	since := rep.Reference.AddDate(0, 0, -lookback)
	rows, err := conn.Query(ctx, `SELECT asset, anyIf(engine, engine != 'UNKNOWN'), groupArray(toUInt32(toUnixTimestamp(hour))), max(last_ts), max(last_received), sum(events),
		sumIf(events, hour > toDateTime(?) - toIntervalHour(24)), toUInt8(max(live_received) > toDateTime64('1971-01-01 00:00:00', 3, 'UTC')),
		groupUniqArrayIf(8)(engine, engine != 'UNKNOWN')
		FROM (SELECT asset, engine, hour, sum(events) AS events, max(last_ts) AS last_ts, max(last_received) AS last_received, max(live_received) AS live_received
			FROM dash_asset_hourly GROUP BY asset, engine, hour ORDER BY hour)
		WHERE hour >= toDateTime(?) GROUP BY asset`, rep.Reference.Unix(), since.Unix())
	if err != nil {
		return rep, err
	}
	defer rows.Close()
	for rows.Next() {
		var h AssetHealth
		var hours []uint32
		var last, recv time.Time
		var ev, ev24 uint64
		var live uint8
		var engs []string
		if err := rows.Scan(&h.Asset, &h.Engine, &hours, &last, &recv, &ev, &ev24, &live, &engs); err != nil {
			return rep, err
		}
		h.Engine = assetProduct(h.Asset, h.Engine)
		seenEng := map[string]bool{}
		for _, en := range engs {
			if p := assetProduct(h.Asset, en); p != "" && !seenEng[p] {
				seenEng[p] = true
				h.Engines = append(h.Engines, p)
			}
		}
		sort.Strings(h.Engines)
		h.Events, h.Events24h = int64(ev), int64(ev24)
		lt, rt := last.UTC(), recv.UTC()
		h.LastEvent, h.LastReceived = &lt, &rt
		sort.Slice(hours, func(i, j int) bool { return hours[i] < hours[j] })
		uniq := hours[:0]
		for i, v := range hours {
			if i == 0 || v != hours[i-1] {
				uniq = append(uniq, v)
			}
		}
		hours = uniq
		h.ActiveHours = len(hours)
		if memberOf[h.Asset] {
			memberHours[h.Asset] = append([]uint32(nil), hours...)
		}
		h.ExpectedMax, h.P95GapMinutes, h.Sparse = expectedSilence(hours, sp)
		h.SilentMinutes = int64(rep.Reference.Sub(lt).Minutes())
		if h.SilentMinutes < 0 {
			h.SilentMinutes = 0
		}
		// An asset shown with a server address but all of whose records were restored from the archive (2.0.74 lab: 192.0.2.243, restore:collector1.corp.example)
		// is not a live source: its silence is expected, it does not count as "auditing may have been turned off" and produces no alarm. If the exclusion criterion is emptied (so that restore:
		// sources are monitored too) these assets are monitored as well.
		h.ArchiveOnly = historical != nil && live == 0 && !strings.HasPrefix(h.Asset, "restore:")
		switch {
		case historical != nil && historical.MatchString(h.Asset), h.ArchiveOnly:
			h.Status = "historical"
		case h.SilentMinutes > int64(forgetDays)*24*60:
			h.Status = "inactive"
		case h.SilentMinutes > h.ExpectedMax:
			h.Status = "silent"
		case h.Sparse:
			h.Status = "sparse_ok"
		default:
			h.Status = "ok"
		}
		h.AuditOffSuspect = h.Status == "silent" && !h.Sparse
		rep.Assets = append(rep.Assets, h)
	}
	if err := rows.Err(); err != nil {
		return rep, err
	}
	rows.Close()
	// Sources removed from monitoring by the administrator (their connection dropped) do not appear in the list and in the silence alarm; if a record
	// arrives after removal they appear again (source_health_remove.go). If the record cannot be read no source is hidden (monitoring does not narrow).
	if db := e.gm.getDB(); db != nil {
		if removed, err := loadRemovedSources(ctx, db); err == nil {
			rep.Assets, rep.RemovedCount = hideRemovedSources(rep.Assets, removed)
		}
	}
	e.applyAuditHeartbeats(ctx, &rep, p)
	e.fillAssetOrigins(ctx, rep.Assets)
	markLiveStreams(rep.Assets)
	// Clusters: AFTER the "audit record stopped" (heartbeat) evaluation; a passive member's stopped audit record is not an alarm while another member's record is alive
	// (A2). The login heartbeat is applied last: it proves the passive member, and makes the silence of a silent source that is not part of a cluster "calm" (B4).
	rep.Clusters = applySourceClusters(rep.Assets, clusters, memberHours, rep.Reference, sp)
	e.applyLoginHeartbeatState(ctx, &rep)
	sort.SliceStable(rep.Assets, func(i, j int) bool {
		order := map[string]int{"silent": 0, "ok": 1, "passive": 2, "sparse_ok": 3, "inactive": 4, "historical": 5}
		if order[rep.Assets[i].Status] != order[rep.Assets[j].Status] {
			return order[rep.Assets[i].Status] < order[rep.Assets[j].Status]
		}
		return rep.Assets[i].SilentMinutes > rep.Assets[j].SilentMinutes
	})
	return rep, nil
}

// fillAssetOrigins: which source the records of unprefixed (server address/name) assets came from. The raw table is read only in each asset's last active
// hour (sql_timestamp is the primary key; a narrow range even over billions of rows). For an hour not in the hot segment the source stays empty.
func (e *AlertEngine) fillAssetOrigins(ctx context.Context, assets []AssetHealth) {
	const maxLookups = 200
	var conds []string
	var args []any
	index := map[string]int{}
	for i, a := range assets {
		if a.LastEvent == nil || len(index) >= maxLookups {
			continue
		}
		if strings.HasPrefix(a.Asset, "restore:") || strings.HasPrefix(a.Asset, db.CWLHistorySourcePrefix) || strings.HasPrefix(a.Asset, "guardium:") || strings.HasPrefix(a.Asset, "kafka:") ||
			strings.HasPrefix(a.Asset, "eventhub:") || strings.HasPrefix(a.Asset, "kinesis:") || strings.HasPrefix(a.Asset, "filebeat:") {
			continue
		}
		hour := a.LastEvent.UTC().Truncate(time.Hour)
		conds = append(conds, "(sql_timestamp >= ? AND sql_timestamp < ? AND asset = ?)")
		args = append(args, hour, hour.Add(time.Hour), a.Asset)
		index[a.Asset] = i
	}
	if len(conds) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := e.gm.Repo.Conn.Query(cctx, `SELECT asset, groupUniqArray(5)(source) FROM (SELECT sql_timestamp, source, `+assetExpr+` AS asset
		FROM global_db_activity_logs WHERE `+volumeTypesCond+`) WHERE `+strings.Join(conds, " OR ")+` GROUP BY asset`, args...)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var asset string
		var sources []string
		if rows.Scan(&asset, &sources) != nil {
			continue
		}
		if i, ok := index[asset]; ok {
			sort.Strings(sources)
			assets[i].Origins = sources
		}
	}
}

func evalSourceSilence(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	rep, err := e.ComputeAssetHealth(ctx, ec.Rule.Params)
	if err != nil {
		return evalResult{}, err
	}
	var ms []Match
	for _, c := range rep.Clusters {
		if c.State == "silent" && !c.QuietProven {
			ms = append(ms, clusterSilenceMatch(c, rep.Mode))
		}
	}
	for _, a := range rep.Assets {
		if a.Status != "silent" || a.QuietProven { // restore: sources are separated as "historical" (exclude_assets_regex)
			continue
		}
		if a.Cluster != nil {
			continue // a cluster member produces no alarm by itself: if the cluster has gone silent a single alarm silence|cluster:<id> (the open member alarm resolves by itself)
		}
		last, lastTR, lastEN := "", "-", "-"
		if a.LastEvent != nil {
			last = a.LastEvent.Format("2006-01-02 15:04:05")
			lastTR, lastEN = humantime.DateTime(a.LastEvent.UTC(), "tr")+" UTC", humantime.DateTime(a.LastEvent.UTC(), "en")+" UTC"
		}
		// For a source with an unknown product the title does not write "UNKNOWN"; only the address is shown.
		who, whoLong := a.Engine+" "+a.Asset, a.Asset+" ("+a.Engine+")"
		if a.Engine == "" || a.Engine == "UNKNOWN" {
			who, whoLong = a.Asset, a.Asset
		}
		// Readable span ("2 gün 6 saattir" rather than minutes); the last event in the house date shape.
		silent, expected := humanSpan(a.SilentMinutes), humanSpan(a.ExpectedMax)
		if a.Heartbeat {
			ms = append(ms, auditStoppedMatch(a, who, whoLong, silent, expected, rep.Mode))
			continue
		}
		ms = append(ms, Match{
			Fingerprint: "silence|" + a.Asset,
			Title:       "Log kaynağı sessiz: " + who,
			Summary: fmt.Sprintf("%s %s log göndermiyor. Son olay: %s (beklenen en uzun sessizlik %s; referans: %s).",
				whoLong, silent.trSince(), lastTR, expected.TR, map[string]string{"live": "canlı akış", "archive": "arşiv"}[rep.Mode]),
			TitleEN: "Log source silent: " + who,
			SummaryEN: fmt.Sprintf("%s has sent no logs for %s. Last event: %s (longest expected silence %s; reference: %s).",
				whoLong, silent.EN, lastEN, expected.EN, map[string]string{"live": "live stream", "archive": "archive"}[rep.Mode]),
			Count: 1,
			Evidence: map[string]any{"asset": a.Asset, "engine": a.Engine, "last_event": last, "silent_minutes": a.SilentMinutes, "expected_max_minutes": a.ExpectedMax,
				"p95_gap_minutes": a.P95GapMinutes, "active_hours": a.ActiveHours, "mode": rep.Mode, "reference": rep.Reference.Format(time.RFC3339), "sparse": a.Sparse},
			Fields: []notify.Field{{Name: "Varlık", Value: whoLong}, {Name: "Sessizlik", Value: fmt.Sprintf("%s (beklenen ≤ %s)", silent.TR, expected.TR), ValueEN: fmt.Sprintf("%s (expected ≤ %s)", silent.EN, expected.EN)},
				{Name: "Son olay", Value: lastTR, ValueEN: lastEN}},
		})
	}
	return stateful(ms), nil
}

var _ = sql.ErrNoRows

// spanText is the readable Turkish/English writing of a duration ("2 gün 6 saat" / "2 days 6 hours").
type spanText struct{ TR, EN string }

// humanSpan: writes minutes with the largest two units (day+hour, hour+minute or minute).
func humanSpan(min int64) spanText {
	if min < 0 {
		min = 0
	}
	plural := func(n int64, one, many string) string {
		if n == 1 {
			return fmt.Sprintf("%d %s", n, one)
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	d, h, m := min/1440, (min%1440)/60, min%60
	switch {
	case d > 0 && h > 0:
		return spanText{fmt.Sprintf("%d gün %d saat", d, h), plural(d, "day", "days") + " " + plural(h, "hour", "hours")}
	case d > 0:
		return spanText{fmt.Sprintf("%d gün", d), plural(d, "day", "days")}
	case h > 0 && m > 0:
		return spanText{fmt.Sprintf("%d saat %d dakika", h, m), plural(h, "hour", "hours") + " " + plural(m, "minute", "minutes")}
	case h > 0:
		return spanText{fmt.Sprintf("%d saat", h), plural(h, "hour", "hours")}
	}
	return spanText{fmt.Sprintf("%d dakika", m), plural(m, "minute", "minutes")}
}

// trSince: with the "... -dir/-tir/-dur" suffix ("45 dakikadır", "6 saattir", "3 gündür", "2 gün 6 saattir").
func (s spanText) trSince() string {
	switch {
	case strings.HasSuffix(s.TR, "dakika"):
		return s.TR + "dır"
	case strings.HasSuffix(s.TR, "saat"):
		return s.TR + "tir"
	case strings.HasSuffix(s.TR, "gün"):
		return s.TR + "dür"
	}
	return s.TR
}

// minioProbeAddress: MINIO_ADDR, or if the minio profile is on (QUBESIGHT_PROFILES = COMPOSE_PROFILES in .env) the service name; otherwise empty.
func minioProbeAddress() string {
	if v := strings.TrimSpace(os.Getenv("MINIO_ADDR")); v != "" {
		return v
	}
	for _, p := range strings.Split(os.Getenv("QUBESIGHT_PROFILES"), ",") {
		if strings.TrimSpace(p) == "minio" {
			return "minio:9000"
		}
	}
	return ""
}

// isStreamAsset: whether the asset name is a stream itself (its records have no server identity; the name comes from the source).
func isStreamAsset(asset string) bool {
	for _, p := range []string{"kafka:", "eventhub:", "kinesis:"} {
		if strings.HasPrefix(asset, p) {
			return true
		}
	}
	return false
}

// markLiveStreams: a stream asset that looks silent is made "inactive" if the same stream still brings the records of another server (that server is ok/sparse_ok and
// this stream is among its sources). If the stream had died that server would have gone silent too; what went silent is only the records that carry no server identity
// (e.g. messages sent by hand during testing) and their silence does not mean auditing was turned off.
func markLiveStreams(assets []AssetHealth) {
	alive := map[string]bool{}
	for _, a := range assets {
		if a.Status != "ok" && a.Status != "sparse_ok" {
			continue
		}
		for _, o := range a.Origins {
			alive[o] = true
		}
	}
	for i := range assets {
		a := &assets[i]
		if a.Status == "silent" && isStreamAsset(a.Asset) && alive[a.Asset] {
			a.Status, a.StreamAlive, a.AuditOffSuspect = "inactive", true, false
		}
	}
}

// evalRestoreMismatch: files with a mismatch found in the file verification after restore (guardium_restore_checks.go).
func evalRestoreMismatch(ctx context.Context, e *AlertEngine, hours int) (evalResult, error) {
	files, total, err := e.gm.restoreMismatchFiles(ctx, hours)
	if err != nil {
		return evalResult{}, err
	}
	var ms []Match
	if len(files) > 0 {
		ms = append(ms, Match{Fingerprint: "restore|mismatch", Title: fmt.Sprintf("Guardium arşivi doğrulaması uyuşmuyor: son %d saatte %d dosya", hours, total), Count: 1,
			Summary:   fmt.Sprintf("Arşivdeki satırların bir kısmı rapora eksik ya da alanları boş aktarıldı; örnek: %s — %s", files[0]["file"], files[0]["checks"]),
			TitleEN:   fmt.Sprintf("Guardium archive verification mismatch: %s in the last %s", enCount(total, "file", "files"), enCount(hours, "hour", "hours")),
			SummaryEN: fmt.Sprintf("Some archive rows reached the report incompletely or with empty fields; example: %s — %s", files[0]["file"], files[0]["checks"]),
			Evidence:  map[string]any{"files": files, "window_hours": hours},
			Fields:    []notify.Field{{Name: "Dosya sayısı", Value: strconv.FormatUint(total, 10)}, {Name: "Örnek", Value: files[0]["file"]}, {Name: "Uyuşmazlık", Value: files[0]["checks"]}}})
	}
	return stateful(ms), nil
}

func auditWhereTR(disk bool) string {
	if disk {
		return "diskte (süreç yeniden başlasa da korunur)"
	}
	return "yalnız bellekte (disk kuyruğu yok: süreç yeniden başlarsa kaybolur)"
}

func auditWhereEN(disk bool) string {
	if disk {
		return "on disk (they survive a restart)"
	}
	return "in memory only (no disk spool: a restart would lose them)"
}
