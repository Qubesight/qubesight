// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/restoremode"
)

// "Update infrastructure" (2.0.141, docs/plans/INFRA_UPGRADE_MECHANISM.md): one HTTP surface for both installation shapes.
//
//	GET  /api/v1/admin/infra-update          state: every service with its running version, the target, the cost and the order, the last run
//	GET  /api/v1/admin/infra-update/summary  the standing notice: what is behind (cheap, cached; the banner every administrator page shows reads it)
//	POST /api/v1/admin/infra-update/preview  read-only plan of a selection: {services: [...], confirm: ["<service>:<code>", ...]}
//	POST /api/v1/admin/infra-update          start: {admin_password, plan_hash, services: [...], confirm: [...]}
//
// services is optional: empty means every service that is behind and can be moved, in the order the engine sets (infraupg.Order); naming services runs
// those alone (each step is runnable alone). Confirmations are per service: "vector:gap", "redpanda:downtime", "clickhouse:single_node",
// "clickhouse:no_rollback" (single server) or "clickhouse:downtime" (cluster).
//
// A cluster (the Enterprise cluster definition exists) is handled by the cluster job (infra_upgrade_ee.go, SSH to the nodes); every other installation
// (a single server, Community or Enterprise) is handled by the update service on this server, which is the only component with the Docker socket.
// The control plane adds what only it knows (running jobs, the disaster restore state, the embedded settings files) and the audit trail.

// infraAuditResource is the resource of the audit records of the screen; the resource id is the services of the request ("all" when none was named).
const infraAuditResource = "infra"

// infraSettingsFiles are the embedded settings files a ClickHouse update writes next to the new image.
var infraSettingsFiles = []string{"users.xml", "memory.xml"}

func infraAuditID(services []string) string {
	if len(services) == 0 {
		return "all"
	}
	return strings.Join(services, ",")
}

func (a *Assurance) registerInfraUpdateRoutes(mux *http.ServeMux, p *patchAdmin, admin func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/v1/admin/infra-update", admin(p.infraState))
	mux.Handle("GET /api/v1/admin/infra-update/summary", admin(p.infraSummary))
	mux.Handle("POST /api/v1/admin/infra-update/preview", admin(p.infraPreview))
	mux.Handle("POST /api/v1/admin/infra-update", admin(p.infraStart))
}

// busyKinds: the exclusive background jobs whose running blocks an infrastructure update, with the name the screens and the updater use for each.
var busyKinds = []struct {
	key  int64
	name string
}{{lockBackupTick, "backup"}, {lockBackupNow, "backup-now"}, {lockColdTier, "cold-tier"}, {lockOffsiteLogs, "offsite-logs"}, {lockLifecycle, "lifecycle"}, {lockCHHeal, "ch-heal"}}

// busyJob is one exclusive job found running: its kind, since when (the moment this process took the lock; for a holder in another control-plane
// instance the start of its database session, which can only be older than the job) and who holds it ("" this control plane, otherwise the client address).
type busyJob struct {
	Kind   string
	Since  time.Time
	Source string
}

// busyInfo lists the exclusive jobs running right now. It only READS who holds the advisory locks (pg_locks): it takes nothing. The earlier way (take every
// lock and put it back at once) made every reader a holder for a moment, so two readers at the same time (a preview and a step's own check, the screen's
// poll) found each other "running", and it also counted the locks the suite itself holds on its own session. The suite's own keys (suiteOwnLock) are
// skipped: they are not "another job".
func (a *Assurance) busyInfo(ctx context.Context) []busyJob {
	db := a.pg()
	if db == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT l.classid::bigint, l.objid::bigint, COALESCE(a.backend_start, to_timestamp(0)), COALESCE(host(a.client_addr), '')
		FROM pg_locks l LEFT JOIN pg_stat_activity a ON a.pid = l.pid
		WHERE l.locktype = 'advisory' AND l.granted AND l.objsubid = 1 AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type held struct {
		since  time.Time
		source string
	}
	got := map[[2]int64]held{}
	for rows.Next() {
		var hi, lo int64
		var h held
		if rows.Scan(&hi, &lo, &h.since, &h.source) == nil {
			got[[2]int64{hi, lo}] = h
		}
	}
	own := map[int64]bool{}
	if lk := suiteOwnLock.Load(); lk != nil {
		for _, k := range lk.keys() {
			own[k] = true
		}
	}
	var out []busyJob
	for _, k := range busyKinds {
		hi, lo := advisoryKeyParts(k.key)
		h, ok := got[[2]int64{hi, lo}]
		if !ok || own[k.key] {
			continue
		}
		j := busyJob{Kind: k.name, Since: h.since.UTC(), Source: h.source}
		if mine, ok := heldBy(k.key); ok {
			j.Since, j.Source = mine.since, ""
		}
		out = append(out, j)
	}
	return out
}

// clusterLockHeld reports whether any session holds the cluster job lock (a read of pg_locks: nothing is taken). Without PostgreSQL, or when the read fails,
// it answers false.
func (a *Assurance) clusterLockHeld(ctx context.Context) bool {
	db := a.pg()
	if db == nil {
		return false
	}
	hi, lo := advisoryKeyParts(lockClusterJob)
	var held bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1 AND classid::bigint = $1 AND objid::bigint = $2
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`, hi, lo).Scan(&held); err != nil {
		return false
	}
	return held
}

// busyJobs lists the kinds of exclusive jobs running right now on any node (see busyInfo).
func (a *Assurance) busyJobs(ctx context.Context) []string {
	var names []string
	for _, j := range a.busyInfo(ctx) {
		names = append(names, j.Kind)
	}
	return names
}

// busyWaitMax and busyWaitPoll: a step of a run waits this long for a short housekeeping job (the lifecycle round, a backup tick) before it refuses.
var (
	busyWaitMax  = 2 * time.Minute
	busyWaitPoll = 3 * time.Second
)

// busyJobsWait is busyJobs for the moment a step is about to start: the hourly housekeeping jobs hold their lock for the length of one round (seconds to a
// few minutes) and the step must not be refused by a job that ends a moment later. It polls until nothing is running or busyWaitMax has passed, then
// answers what is still running.
func (a *Assurance) busyJobsWait(ctx context.Context) []string {
	deadline := time.Now().Add(busyWaitMax)
	for {
		busy := a.busyJobs(ctx)
		if len(busy) == 0 || time.Now().After(deadline) {
			return busy
		}
		select {
		case <-ctx.Done():
			return busy
		case <-time.After(busyWaitPoll):
		}
	}
}

// busyDetail is the detail of the "busy" block: the jobs in busy, each with its start, as "kind|unix seconds|source" joined by ";"
// (infraupg.ClusterBlockText renders it in Turkish and English). Empty when nothing can be said.
func (a *Assurance) busyDetail(ctx context.Context, busy []string) string {
	if len(busy) == 0 {
		return ""
	}
	infos := a.busyInfo(ctx)
	var parts []string
	for _, name := range busy {
		j := busyJob{Kind: name}
		for _, i := range infos {
			if i.Kind == name {
				j = i
			}
		}
		var at int64
		if !j.Since.IsZero() && j.Since.Unix() > 0 {
			at = j.Since.Unix()
		}
		parts = append(parts, fmt.Sprintf("%s|%d|%s", j.Kind, at, j.Source))
	}
	return strings.Join(parts, ";")
}

// busyLabels is busyJobs with the start of each job, as one readable text per job (for screens that only join the names).
func (a *Assurance) busyLabels(ctx context.Context, busy []string) []string {
	var out []string
	for _, p := range strings.Split(a.busyDetail(ctx, busy), ";") {
		if p == "" {
			continue
		}
		f := strings.Split(p, "|")
		label := f[0]
		if len(f) > 1 && f[1] != "0" {
			if n, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				label += " (since " + time.Unix(n, 0).UTC().Format("15:04:05") + " UTC)"
			}
		}
		out = append(out, label)
	}
	return out
}

// busyRefusal is the error a step answers when jobs are still running: it names them.
func (a *Assurance) busyRefusal(ctx context.Context, busy []string, tr, en string) error {
	t := infraupg.ClusterBlockText("", "busy", a.busyDetail(ctx, busy))
	if tr == "" {
		return &locErr{tr: t.TR, en: t.EN}
	}
	return &locErr{tr: t.TR + ". " + tr, en: t.EN + ". " + en}
}

type infraUpdateBody struct {
	AdminPassword string   `json:"admin_password,omitempty"`
	PlanHash      string   `json:"plan_hash,omitempty"`
	Services      []string `json:"services"`
	Confirm       []string `json:"confirm"`
}

// infraSingleRequest builds the request for the update service: the facts of this installation that only the control plane can read, and the
// settings files of this release.
func (p *patchAdmin) infraSingleRequest(ctx context.Context, body infraUpdateBody, operator string) (map[string]any, error) {
	// the files of this release the services take over: the ClickHouse settings files, the release compose file (the assistant's start script is its
	// "assistant" block) and the Kafka authentication script (it carries the topic-shape support of the Redpanda replacement)
	files := map[string]string{}
	if StackAsset != nil {
		for _, n := range infraSettingsFiles {
			if b, err := StackAsset("pipeline/clickhouse/" + n); err == nil {
				files[n] = string(b)
			}
		}
		if b, err := StackAsset("docker-compose.yml"); err == nil {
			files["docker-compose.yml"] = string(b)
		}
		if b, err := StackAsset("pipeline/redpanda/kafka-auth.sh"); err == nil {
			files["kafka-auth.sh"] = string(b)
		}
	}
	restore := false
	if db := p.a.pg(); db != nil {
		if st, err := restoremode.ReadStatus(ctx, db); err == nil && restoremode.HoldsWrites(st) {
			restore = true
		}
	}
	jobs := p.a.busyJobs(ctx)
	if jobs == nil {
		jobs = []string{}
	}
	confirm := body.Confirm
	if confirm == nil {
		confirm = []string{}
	}
	services := body.Services
	if services == nil {
		services = []string{}
	}
	req := map[string]any{"services": services, "confirm": confirm, "plan_hash": body.PlanHash, "operator": operator,
		"facts": map[string]any{"running_jobs": jobs, "restore_running": restore, "minio_store": p.a.minioStoreFact(ctx)}, "config_files": files}
	// the own-built images the update channel offers as signed archives (own_images_channel.go): the update service plans with them
	if offered := p.a.offeredOwnImages(ctx); len(offered) > 0 {
		req["offered_images"] = offered
	}
	return req, nil
}

// wantsMinio: the selection names the local MinIO or names nothing (everything that is behind).
func wantsMinio(services []string) bool {
	if len(services) == 0 {
		return true
	}
	for _, s := range services {
		if strings.TrimSpace(s) == string(infraupg.SvcMinIO) {
			return true
		}
	}
	return false
}

func (p *patchAdmin) infraState(w http.ResponseWriter, r *http.Request) {
	if st, ok := p.a.infraClusterState(r.Context()); ok {
		writeJSON(w, http.StatusOK, st)
		return
	}
	// the list decides which rows are runnable: it must not show the previous release's Vector rendering as a refusal (D10); a failure here is only logged,
	// the preview and the start say it to the administrator
	if err := p.prepareVectorConfig(r.Context()); err != nil {
		log.Printf("[infra-update] Vector configuration not prepared: %v", err)
	}
	p.simpleGet("/v1/infra")(w, r)
}

func (p *patchAdmin) infraPreview(w http.ResponseWriter, r *http.Request) {
	var body infraUpdateBody
	if !decodeJSON(w, r, &body) {
		return
	}
	view, handled, err := p.a.infraClusterPreview(r.Context(), body.Services, body.Confirm)
	if handled {
		if err != nil {
			writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
			return
		}
		writeJSON(w, http.StatusOK, view)
		return
	}
	if err := p.prepareVectorConfig(r.Context()); err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, vectorPrepareRefusal(err))
		return
	}
	req, _ := p.infraSingleRequest(r.Context(), body, operatorOf(r))
	payload, _ := json.Marshal(req)
	status, data, err := p.do(r.Context(), http.MethodPost, "/v1/infra/preview", strings.NewReader(string(payload)), int64(len(payload)), nil)
	if err != nil {
		p.unavailable(w, err)
		return
	}
	if status == http.StatusOK {
		data = p.a.annotateOwnImageSkip(r.Context(), data)
	}
	p.relay(w, status, data)
}

func (p *patchAdmin) infraStart(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var body infraUpdateBody
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := p.a.verifyOwnPassword(r.Context(), u, body.AdminPassword); err != nil {
		p.a.auditReq(r, AuditCatBackup, "infra_update", "denied", "infra", infraAuditID(body.Services), map[string]any{"reason": "reauth"})
		writeJSONErrorFrom(w, http.StatusForbidden, err)
		return
	}
	if strings.TrimSpace(body.PlanHash) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("önce önizleme yapın (plan_hash gerekli)", "run the preview first (plan_hash is required)"))
		return
	}
	details := map[string]any{"plan_hash": body.PlanHash, "services": body.Services, "confirm": body.Confirm}
	started, handled, err := p.a.infraClusterStart(u.Username, string(u.Role), body.PlanHash, body.Services, body.Confirm)
	if handled {
		switch {
		case err != nil:
			writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		case !started:
			if l, ok := p.a.clusterContinuingRefusal(r.Context()); ok { // one continuation at a time, and a text that says whose job it is
				writeJSONErrorLoc(w, http.StatusConflict, L(l.TR, l.EN))
				break
			}
			writeJSONErrorLoc(w, http.StatusConflict, L("kümede başka bir küme işi sürüyor", "another cluster job is running"))
		default:
			details["mode"] = "cluster"
			p.a.auditReq(r, AuditCatBackup, "infra_update", "started", "infra", infraAuditID(body.Services), details)
			writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "kind": "cluster", "services": body.Services})
		}
		return
	}
	if err := p.prepareVectorConfig(r.Context()); err != nil {
		p.a.auditReq(r, AuditCatBackup, "infra_update", "failure", "infra", infraAuditID(body.Services), map[string]any{"reason": "vector_config_not_rendered"})
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, vectorPrepareRefusal(err))
		return
	}
	req, _ := p.infraSingleRequest(r.Context(), body, u.Username)
	// The signed archives of own-built images the plan needs and the channel offers are downloaded and verified first. A mismatch stops the update here (nothing was loaded).
	if _, offered := req["offered_images"]; offered {
		refuse, notes := p.stageChannelImages(r.Context(), req)
		if len(notes) > 0 {
			details["own_images"] = notes
		}
		if refuse != nil {
			details["reason"], details["mode"] = refuse.Code, "single"
			p.a.auditReq(r, AuditCatBackup, "infra_update", "failure", "infra", infraAuditID(body.Services), details)
			writeJSONErrorLoc(w, http.StatusUnprocessableEntity, L(refuse.TR, refuse.EN))
			return
		}
		if tr, en, hard, ok := skippedOwnImage(notes); ok {
			details["reason"], details["mode"] = "own_image_unavailable", "single"
			p.a.auditReq(r, AuditCatBackup, "infra_update", "failure", "infra", infraAuditID(body.Services), details)
			code := http.StatusConflict
			if hard {
				code = http.StatusUnprocessableEntity
			}
			writeJSONErrorLoc(w, code, L(tr, en))
			return
		}
	}
	payload, _ := json.Marshal(req)
	status, data, err := p.do(r.Context(), http.MethodPost, "/v1/infra/start", strings.NewReader(string(payload)), int64(len(payload)), nil)
	if err != nil {
		p.a.auditReq(r, AuditCatBackup, "infra_update", "failure", "infra", infraAuditID(body.Services), map[string]any{"reason": "updater_unavailable"})
		p.unavailable(w, err)
		return
	}
	outcome := "started"
	if status != http.StatusAccepted {
		outcome = "failure"
		var e updaterError
		_ = json.Unmarshal(data, &e)
		details["reason"] = e.Code
	}
	details["mode"] = "single"
	p.a.auditReq(r, AuditCatBackup, "infra_update", outcome, "infra", infraAuditID(body.Services), details)
	if status == http.StatusAccepted && wantsMinio(body.Services) { // the local MinIO step is a hand-off: this process takes its part (infra_minio_local.go)
		ctx := p.a.appCtx
		if ctx == nil {
			ctx = context.Background()
		}
		p.a.startMinioWatch(ctx)
	}
	p.relay(w, status, data)
}
