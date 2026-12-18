// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The cold tier's background jobs (10-minute transfer, daily merge, verification, store maintenance) run in the worker: in the same process as the Guardium restore,
// aware of when the restore runs. The worker writes a heartbeat once a minute; while the heartbeat is fresh the control-plane does not run the loop,
// if the worker has stopped or is an old version it runs it itself as a backup. Only one copy at a time: the cluster lock (lockColdTier). The screens,
// settings and manual verification stay in the control-plane.
//
// There are several workers in the cluster and each writes a heartbeat once a minute. Each process writes its own node record
// (cold_tier_runner:<type>@<host>#<pid>): the heartbeat, the last moment it took the cluster lock and ran the round, the last round without error, the last transfer and the last error.
// A process writes only to its own record; an idle worker that is not running cannot delete another's transfer time or error. The shared records
// (cold_tier_runner, cold_tier_runtime) continue for readers of 2.0.3 and earlier: the worker running the round takes the first, and only the process running the
// round adds the changed fields to the second.

const (
	settingColdRunner       = "cold_tier_runner"  // shared heartbeat (old readers: the control-plane's backoff and the screen)
	settingColdRunnerPrefix = "cold_tier_runner:" // per-node record
	settingColdRuntime      = "cold_tier_runtime" // shared last state (last transfer, last error)
	coldRunnerFresh         = 3 * time.Minute
	coldRunnerKeep          = 24 * time.Hour   // a node record not written for this long is deleted (a removed node, a renewed container)
	coldRunnerClaimAge      = 90 * time.Second // if the shared heartbeat is this old an idle worker refreshes it too
	runnerWorker            = "worker"
	runnerControlPlane      = "control-plane"
)

// StartColdTierWorker starts the cold tier loop in the worker process.
func StartColdTierWorker(ctx context.Context, gm *GuardiumManager) {
	a := &Assurance{GM: gm}
	a.Audit = NewAuditService(a.pg)
	a.Audit.Start(ctx)
	gm.SetAuditSink(a.Audit.Enqueue) // the Guardium events in the worker (SSH host key pinning) are written to the audit too
	s := NewColdTierService(a)
	a.ColdTier = s
	s.runner = runnerWorker
	s.Start(ctx)
	log.Println("[coldtier] the cold tier jobs run in this worker (transfer, daily merge, verification, store maintenance)")
}

// runningVersion is this binary's version: the one given at build (BuildVersion; main sets it), if not given at build QUBESIGHT_VERSION in the image's environment.
// The version in .env is not used: when a patch changes only some services it is not the version of the running image.
func runningVersion() string {
	if v := strings.TrimSpace(BuildVersion); v != "" && v != "dev" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("QUBESIGHT_VERSION")); v != "" {
		return v
	}
	return strings.TrimSpace(BuildVersion)
}

// coldRunnerBeat is a process's heartbeat and round result. In the shared record (cold_tier_runner) there were only the first four fields; the per-node record
// carries the rest too. If the time fields are empty they are not written: they are added merged into the node record, a restarted process does not delete the old value.
type coldRunnerBeat struct {
	Node    string    `json:"node"` // cluster node name (QUBESIGHT_NODE_NAME); empty if not given
	Host    string    `json:"host"` // the process's host name (in a container, the container id)
	At      time.Time `json:"at"`
	Version string    `json:"version"`

	ID       string    `json:"id,omitempty"`   // the key of the node record (in the shared record: the process that wrote it)
	Kind     string    `json:"kind,omitempty"` // worker | control-plane
	RunAt    time.Time `json:"run_at,omitzero"`
	OKAt     time.Time `json:"ok_at,omitzero"`
	ExportAt time.Time `json:"export_at,omitzero"`
	Error    string    `json:"error,omitempty"`
	ErrorAt  time.Time `json:"error_at,omitzero"`
	// Waiting: this process is not joining the rounds and the reason (coldWaitingArchive: the store is not visible from this process; the detail is in the node's store probe). Deleted from the record when it clears.
	Waiting       string    `json:"waiting,omitempty"`
	WaitingReason string    `json:"waiting_reason,omitempty"`
	WaitingSince  time.Time `json:"waiting_since,omitzero"`
}

// coldRunnerIdent is this process's identity (can be given in tests because two processes are on the same host).
type coldRunnerIdent struct {
	ID, Kind, Node, Host, Version string
}

// identity: the key of the node record is type + host (container id) + process number. When the same container restarts it continues the same record;
// a new container opens a new record (the old one is not refreshed; on the screen the new one takes its place, deleted in 24 hours). The node name comes only from
// QUBESIGHT_NODE_NAME (given at cluster setup); the host name is in a separate field: in a container it is only the container id and
// must not take the place of the node name on the screen.
func (s *ColdTierService) identity() coldRunnerIdent {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ident == nil {
		kind := runnerControlPlane
		if s.runner == runnerWorker {
			kind = runnerWorker
		}
		host, _ := os.Hostname()
		s.ident = &coldRunnerIdent{ID: fmt.Sprintf("%s@%s#%d", kind, host, os.Getpid()), Kind: kind,
			Node: strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME")), Host: host, Version: runningVersion()}
	}
	return *s.ident
}

// putRunner adds fields to this process's node record (the other fields in the record are preserved).
func (s *ColdTierService) putRunner(ctx context.Context, b coldRunnerBeat) {
	db := s.db()
	if db == nil {
		return
	}
	id := s.identity()
	b.ID, b.Kind, b.Node, b.Host, b.Version, b.At = id.ID, id.Kind, id.Node, id.Host, id.Version, s.now().UTC()
	raw, _ := json.Marshal(b)
	if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = system_settings.value || EXCLUDED.value, updated_at = NOW()`, settingColdRunnerPrefix+id.ID, string(raw)); err != nil && ctx.Err() == nil {
		log.Printf("[coldtier] could not write the heartbeat: %v", err)
	}
}

// putLegacyBeat writes the shared heartbeat (cold_tier_runner): the control-plane of 2.0.3 and earlier leaves jobs to the worker only while this record is fresh
// and shows this record on its screen. The worker running the round takes the record (claim); an idle worker refreshes it only if the record is about to go stale.
// So the record shows the running worker and never goes stale while workers are running.
func (s *ColdTierService) putLegacyBeat(ctx context.Context, claim bool) {
	db := s.db()
	if db == nil || s.runner != runnerWorker {
		return
	}
	id := s.identity()
	raw, _ := json.Marshal(coldRunnerBeat{Node: id.Node, Host: id.Host, At: s.now().UTC(), Version: id.Version, ID: id.ID, Kind: id.Kind})
	_, _ = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()
		WHERE $3 OR system_settings.value->>'id' = $4 OR system_settings.updated_at < NOW() - make_interval(secs => $5)`,
		settingColdRunner, string(raw), claim, id.ID, coldRunnerClaimAge.Seconds())
}

// beat records that the worker is ready for the cold tier jobs (at the start of every round, whether or not it takes the cluster lock).
func (s *ColdTierService) beat(ctx context.Context) {
	s.putRunner(ctx, coldRunnerBeat{})
	s.putLegacyBeat(ctx, false)
	s.pruneRunners(ctx)
}

// claimRun: this process took the cluster lock and is running the round.
func (s *ColdTierService) claimRun(ctx context.Context) {
	s.putRunner(ctx, coldRunnerBeat{RunAt: s.now().UTC()})
	s.putLegacyBeat(ctx, true)
	if s.runner != runnerWorker {
		s.pruneRunners(ctx)
	}
}

// putWaiting writes this process's "I am not joining the rounds because ..." record; deletes it if why is empty.
func (s *ColdTierService) putWaiting(ctx context.Context, why, reason string, since time.Time) {
	db := s.db()
	if db == nil {
		return
	}
	id := s.identity()
	if why == "" {
		_, _ = db.ExecContext(ctx, `UPDATE system_settings SET value = value - 'waiting' - 'waiting_reason' - 'waiting_since', updated_at = NOW() WHERE key = $1`, settingColdRunnerPrefix+id.ID)
		return
	}
	s.putRunner(ctx, coldRunnerBeat{Waiting: why, WaitingReason: reason, WaitingSince: since.UTC()})
}

// keepBeating refreshes the heartbeat once a minute while the round runs: transfer + merge + verification + maintenance can exceed 3 minutes, and during that time
// the running process must not look "unresponsive" (and old control-planes must not try to take over needlessly).
func (s *ColdTierService) keepBeating(ctx context.Context) (stop func()) {
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-cctx.Done():
				return
			case <-t.C:
				s.putRunner(cctx, coldRunnerBeat{})
				s.putLegacyBeat(cctx, true)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// recordRun writes the round result of the process running the round (holding the cluster lock): its own result into the node record, only the changed fields into the shared cold_tier_runtime record.
// A round without error clears the shared error and does not touch the last error moment and the last transfer moment.
func (s *ColdTierService) recordRun(ctx context.Context, err error) {
	now := s.now().UTC()
	row := coldRunnerBeat{}
	rt := map[string]any{}
	s.mu.Lock()
	if err == nil {
		s.lastErr = ""
		row.OKAt = now
		rt["last_error"] = ""
	} else {
		s.lastErr, s.lastErrT = err.Error(), now
		row.Error, row.ErrorAt = trunc(err.Error(), 2000), now
		rt["last_error"], rt["last_error_at"] = trunc(err.Error(), 4000), now
	}
	s.mu.Unlock()
	s.putRunner(ctx, row)
	s.mergeRuntime(ctx, rt)
}

// noteExport: this process transferred a block with rows to the locked store (only the process that transfers writes the last transfer moment).
func (s *ColdTierService) noteExport(ctx context.Context) {
	now := s.now().UTC()
	s.mu.Lock()
	s.lastExp = now
	s.mu.Unlock()
	s.putRunner(ctx, coldRunnerBeat{ExportAt: now})
	s.mergeRuntime(ctx, map[string]any{"last_export_at": now})
}

// mergeRuntime adds the given fields to the shared last state record (cold_tier_runtime); the others are preserved.
func (s *ColdTierService) mergeRuntime(ctx context.Context, fields map[string]any) {
	db := s.db()
	if db == nil || len(fields) == 0 {
		return
	}
	b, _ := json.Marshal(fields)
	_, _ = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = system_settings.value || EXCLUDED.value, updated_at = NOW()`, settingColdRuntime, string(b))
}

// pruneRunners deletes node records not written for a long time.
func (s *ColdTierService) pruneRunners(ctx context.Context) {
	if db := s.db(); db != nil {
		_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key LIKE $1 AND updated_at < NOW() - make_interval(secs => $2)`,
			coldRunnerKeyPattern, coldRunnerKeep.Seconds())
	}
}

// coldRunnerKeyPattern: in a LIKE pattern "_" matches any character; the prefix is searched literally.
var coldRunnerKeyPattern = strings.ReplaceAll(settingColdRunnerPrefix, "_", `\_`) + "%"

// runnerRows are the node records.
func (s *ColdTierService) runnerRows(ctx context.Context) ([]coldRunnerBeat, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM system_settings WHERE key LIKE $1`, coldRunnerKeyPattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []coldRunnerBeat
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var b coldRunnerBeat
		if json.Unmarshal(raw, &b) != nil {
			continue
		}
		if b.ID == "" {
			b.ID = strings.TrimPrefix(key, settingColdRunnerPrefix)
		}
		if b.Kind == "" {
			b.Kind = runnerWorker
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// runnerBeat is the shared heartbeat record (ok=false if it does not exist).
func (s *ColdTierService) runnerBeat(ctx context.Context) (coldRunnerBeat, bool) {
	var b coldRunnerBeat
	db := s.db()
	if db == nil {
		return b, false
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdRunner).Scan(&raw); err != nil {
		return b, false
	}
	if json.Unmarshal(raw, &b) != nil {
		return b, false
	}
	return b, true
}

// containerIDRe is the host name Docker/Podman gives a container (the short container id).
var containerIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// resolveRunnerNode resolves the name of the node that wrote the heartbeat. Old-version workers wrote the host name (container id) into the node field when there was no node name:
// that value does not count as a node name. If there is no node name the source node in the cluster is assumed (sourceNode, from the cluster definition): all the containers of nodes added
// from the cluster screen are set up with QUBESIGHT_NODE_NAME, and a worker without a name can only be the container of the first installation (the source node). On a single server the node name returns empty (the screen says "this server").
// inferred: the name was derived from the cluster definition, not from the heartbeat.
func resolveRunnerNode(b coldRunnerBeat, sourceNode func() string) (node, host string, inferred bool) {
	node, host = strings.TrimSpace(b.Node), strings.TrimSpace(b.Host)
	if node != "" && containerIDRe.MatchString(node) && (host == "" || host == node) {
		host, node = node, ""
	}
	if node != "" {
		return node, host, false
	}
	if src := sourceNode(); src != "" {
		return src, host, true
	}
	return "", host, false
}

// workerActive says that a worker is currently running the jobs: among the node records the freshest worker heartbeat (old-version workers write only the shared record)
// is within the last 3 minutes.
func (s *ColdTierService) workerActive(ctx context.Context) bool {
	at := time.Time{}
	if rows, err := s.runnerRows(ctx); err == nil {
		for _, r := range rows {
			if r.Kind == runnerWorker && r.At.After(at) {
				at = r.At
			}
		}
	}
	if b, ok := s.runnerBeat(ctx); ok && b.At.After(at) {
		at = b.At
	}
	return !at.IsZero() && s.now().Sub(at) < coldRunnerFresh
}

// runnersView is the per-node view: each worker (and the control-plane running as backup), which one ran the round most recently (Active),
// the last transfer and the last error. Old records that another has replaced (a renewed container, a control-plane that stepped back) are not shown. Since old-version
// workers write only the shared record, that record becomes a separate row if it does not belong to a node record (Legacy).
func (s *ColdTierService) runnersView(ctx context.Context) (view []ColdRunnerNode, all []coldRunnerBeat) {
	all, _ = s.runnerRows(ctx)
	if b, ok := s.runnerBeat(ctx); ok {
		owned := false
		for _, r := range all {
			if b.ID != "" && r.ID == b.ID {
				owned = true
				break
			}
		}
		if !owned {
			b.Kind = runnerWorker
			all = append(all, b)
		}
	}
	var src *string
	sourceNode := func() string {
		if src == nil {
			v := ""
			if spec, ok, err := loadClusterSpec(ctx, s.db()); err == nil && ok {
				v = clusterSourceNode(spec)
			}
			src = &v
		}
		return *src
	}
	now := s.now()
	list := make([]ColdRunnerNode, 0, len(all))
	for _, r := range all {
		node, host, inferred := resolveRunnerNode(r, sourceNode)
		n := ColdRunnerNode{Kind: r.Kind, Node: node, Host: host, NodeInferred: inferred, Version: r.Version, At: r.At.UTC(),
			Fresh: now.Sub(r.At) < coldRunnerFresh, LastRunAt: r.RunAt.UTC(), LastOKAt: r.OKAt.UTC(), LastExportAt: r.ExportAt.UTC(),
			LastError: r.Error, LastErrorAt: r.ErrorAt.UTC(), Failing: r.Error != "" && r.ErrorAt.After(r.OKAt), Legacy: r.ID == "",
			Waiting: r.Waiting, WaitingReason: r.WaitingReason, WaitingSince: r.WaitingSince.UTC()}
		list = append(list, n)
	}
	// The one that ran the round most recently (among the fresh records); if none ran it the freshest worker.
	act := -1
	for i, n := range list {
		if n.Fresh && !n.LastRunAt.IsZero() && (act < 0 || n.LastRunAt.After(list[act].LastRunAt)) {
			act = i
		}
	}
	if act < 0 {
		for i, n := range list {
			if n.Fresh && n.Kind == runnerWorker && (act < 0 || n.At.After(list[act].At)) {
				act = i
			}
		}
	}
	if act >= 0 {
		list[act].Active = true
	}
	anyFresh := false
	freshWorkerOn := map[string]bool{}
	for _, n := range list {
		if n.Fresh {
			anyFresh = true
			if n.Kind == runnerWorker {
				freshWorkerOn[n.Node] = true
			}
		}
	}
	view = make([]ColdRunnerNode, 0, len(list))
	for _, n := range list {
		if !n.Fresh && (n.Kind == runnerWorker && freshWorkerOn[n.Node] || n.Kind != runnerWorker && anyFresh) {
			continue
		}
		view = append(view, n)
	}
	sort.SliceStable(view, func(i, j int) bool {
		a, b := view[i], view[j]
		if a.Active != b.Active {
			return a.Active
		}
		if a.Fresh != b.Fresh {
			return a.Fresh
		}
		if a.Node != b.Node {
			return a.Node < b.Node
		}
		if a.Kind != b.Kind {
			return a.Kind == runnerWorker
		}
		return a.Host < b.Host
	})
	return view, all
}

// coldRuntime is the shared last state record (cold_tier_runtime).
type coldRuntime struct {
	LastError   string    `json:"last_error"`
	LastErrorAt time.Time `json:"last_error_at"`
	LastExport  time.Time `json:"last_export_at"`
}

// runtimeState is the last transfer and the ongoing error. Last transfer: the newest among the node records and the shared record (even if an old-version reader
// resets the shared record the node records keep it). Ongoing error: the newest error of the processes whose heartbeat is fresh and whose last round ended with an error; the error in the
// shared record only if no process has run a round since then (an old-version worker may have written it).
func (s *ColdTierService) runtimeState(ctx context.Context, rows []coldRunnerBeat) (lastErr string, lastErrAt, lastExp time.Time) {
	var rt coldRuntime
	var raw []byte
	ok := false
	if db := s.db(); db != nil && db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdRuntime).Scan(&raw) == nil {
		ok = json.Unmarshal(raw, &rt) == nil
	}
	if !ok && len(rows) == 0 {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.lastErr, s.lastErrT, s.lastExp
	}
	lastExp = rt.LastExport
	latestRun := time.Time{}
	now := s.now()
	for _, r := range rows {
		if r.ExportAt.After(lastExp) {
			lastExp = r.ExportAt
		}
		if r.RunAt.After(latestRun) {
			latestRun = r.RunAt
		}
		if r.Error != "" && r.ErrorAt.After(r.OKAt) && now.Sub(r.At) < coldRunnerFresh && r.ErrorAt.After(lastErrAt) {
			lastErr, lastErrAt = r.Error, r.ErrorAt
		}
	}
	if rt.LastError != "" && !rt.LastErrorAt.Before(latestRun) && rt.LastErrorAt.After(lastErrAt) {
		lastErr, lastErrAt = rt.LastError, rt.LastErrorAt
	}
	if lastErr == "" {
		lastErrAt = rt.LastErrorAt
	}
	return lastErr, lastErrAt.UTC(), lastExp.UTC()
}

// restoreRunning says that a Guardium restore job is running in the cluster: the daily merge waits meanwhile (the restore may be adding rows to that day;
// and ClickHouse should not do two heavy jobs at the same time).
func (s *ColdTierService) restoreRunning(ctx context.Context) bool {
	db := s.db()
	if db == nil {
		return false
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM background_jobs WHERE type = 'restore' AND status = 'running' AND lease_expires_at > NOW()`).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// auditEnqueue adds the audit record to the queue (if there is one).
func (a *Assurance) auditEnqueue(ev AuditEvent) {
	if a != nil && a.Audit != nil {
		a.Audit.Enqueue(ev)
	}
}
