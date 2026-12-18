// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Archive reachability gate (2.0.140, WP2).
//
// Problem (2.0.139 lab, jobs 11/12/30): node 2 cannot resolve the name "minio"; ClickHouse 24.3 holds such an s3() statement in its own retry loop for hours
// and no setting shortens it (docs/testing/2.0.140/witness-archive-wp0.md). Solution: every process on every node probes the store itself, without touching ClickHouse
// (coldtier.Store.Health: 2 s, with TLS verification) and keeps the result in memory:
//   - two consecutive failures = closed (confirmed), one success = open. On the first failure the state is "suspect": requests do not send statements (quick response), the closing actions
//     (KILL, record, alarm) are done on the second failure.
//   - while closed SourceSQL does not build the archive arm (the response carries source.partial + archive_unreachable), background jobs do not start ("waiting: archive unreachable"),
//     the gate on the chmem connection sends no archive statement.
//   - as soon as the gate closes all running qs-arch-* statements are ended with ASYNC KILL (timeout settings do not work on a dead store).
//   - the result is persistent per node (cold_tier_store_probe:<node>): the screen knows which node cannot see the store.

const (
	reachRefreshUse  = 10 * time.Second // while in use (a request/job in the last 60 s) or while closed
	reachRefreshIdle = 60 * time.Second // while idle
	reachUseWindow   = 60 * time.Second
	reachConfirmIn   = 250 * time.Millisecond // the second probe that confirms after the first failure
	reachPersistEvr  = 30 * time.Second
	reachStaleAfter  = 3 * time.Minute // if the gate's cache is this old the hook does not decide (counts as unknown)
	reachKillWait    = 30 * time.Second
	reachSweepEvery  = time.Minute
	// settingColdReachPrefix: the per-node probe result (read by the screen and the alarm).
	settingColdReachPrefix = "cold_tier_store_probe:"
	// coldWaitingArchive: a process's "waiting" reason (not joining the rounds).
	coldWaitingArchive = "archive_unreachable"
)

// coldReach is a node's store reachability (the cold_tier_store_probe:<node> record and the API).
type coldReach struct {
	Node         string    `json:"node"`
	Host         string    `json:"host,omitempty"`
	Endpoint     string    `json:"endpoint"`
	Reachable    bool      `json:"reachable"`
	Confirmed    bool      `json:"confirmed"`        // if closed: two consecutive failures
	Since        time.Time `json:"since,omitzero"`   // the start of this state (the first failure if closed)
	CheckedAt    time.Time `json:"checked_at"`       // son yoklama
	Reason       string    `json:"reason,omitempty"` // coldtier.Reason*
	Detail       string    `json:"detail,omitempty"`
	TookMS       int64     `json:"took_ms"`
	CertSHA256   string    `json:"cert_sha256,omitempty"`
	CertNotAfter time.Time `json:"cert_not_after,omitzero"`
	CertDaysLeft int       `json:"cert_days_left"`
	CertExpiring bool      `json:"cert_expiring,omitempty"` // less than 60 days left
	CertChanged  bool      `json:"cert_changed,omitempty"`  // the certificate differs from the one in the previous probe
	ClockSkewSec int       `json:"clock_skew_sec,omitempty"`
}

// reachDecision is the decision a request/job gets from the gate.
type reachDecision struct {
	Up        bool
	Confirmed bool
	Since     time.Time
	Reason    string
	Detail    string
	Endpoint  string
}

// reachGate is ColdTierService's per-process gate state.
type reachGate struct {
	mu        sync.Mutex
	key       string
	known     bool
	fails     int
	down      bool
	since     time.Time
	last      coldtier.Health
	lastAt    time.Time
	lastUse   time.Time
	lastWrite time.Time
	lastCert  string
	endpoint  string
	flight    *reachFlight
	cfg       coldtier.Config
	// want: key of the config most recently asked about (reachCheck / reachRun). A probe result whose key differs is stale (the endpoint changed while it was
	// pending) and is dropped. Empty: nothing asked yet, no constraint.
	want string
	// confirm: the pending confirming probe (stopped and replaced when the key changes).
	confirm *time.Timer
	// moving: the archive is being moved (cold_tier_moving; coldtier_move_flag.go). It counts as the gate being closed, reason "moving".
	moving   *coldMoving
	movingAt time.Time
	// Test points.
	probe       func(ctx context.Context, cfg coldtier.Config) coldtier.Health
	kill        func(ctx context.Context)
	persist     func(cfg coldtier.Config, h coldtier.Health, dec reachDecision, certChanged bool)
	transitions int // closing count (tests)
}

type reachFlight struct{ done chan struct{} }

func reachKey(cfg coldtier.Config) string {
	return fmt.Sprintf("%s|%v|%s|%d", cfg.Endpoint, cfg.Secure, cfg.Bucket, len(cfg.CAPEM))
}

func (g *reachGate) decisionLocked() reachDecision {
	if g.moving != nil {
		return reachDecision{Up: false, Confirmed: true, Since: g.moving.Since, Reason: reachReasonMoving, Detail: g.moving.Target, Endpoint: g.endpoint}
	}
	return reachDecision{Up: g.fails == 0, Confirmed: g.down, Since: g.since, Reason: g.last.Reason, Detail: g.last.Detail, Endpoint: g.endpoint}
}

// reachRun runs a probe and processes the state (single flight: at most one probe at a time; the others wait for the result).
func (s *ColdTierService) reachRun(ctx context.Context, cfg coldtier.Config) {
	g := &s.reach
	g.mu.Lock()
	g.want = reachKey(cfg)
	if g.flight != nil {
		f := g.flight
		g.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
		}
		return
	}
	f := &reachFlight{done: make(chan struct{})}
	g.flight = f
	probe := g.probe
	g.mu.Unlock()
	var h coldtier.Health
	func() {
		defer func() {
			if r := recover(); r != nil {
				h = coldtier.Health{Reason: coldtier.ReasonOther, Detail: fmt.Sprint(r)}
			}
		}()
		pctx, cancel := coldtier.ProbeCtx(context.WithoutCancel(ctx))
		defer cancel()
		if probe != nil {
			h = probe(pctx, cfg)
			return
		}
		st, err := coldtier.Open(cfg)
		if err != nil {
			h = coldtier.Health{Reason: coldtier.ReasonOther, Detail: err.Error()}
			return
		}
		h = st.Health(pctx)
	}()
	s.reachApply(ctx, cfg, h)
	g.mu.Lock()
	g.flight = nil
	g.mu.Unlock()
	close(f.done)
}

// reachApply processes the probe result into the state machine.
func (s *ColdTierService) reachApply(ctx context.Context, cfg coldtier.Config, h coldtier.Health) {
	g := &s.reach
	now := time.Now()
	g.mu.Lock()
	key := reachKey(cfg)
	if g.want != "" && g.want != key {
		// The config changed after this probe started: its result describes an endpoint that is no longer current. No re-key, no state change, no record.
		g.mu.Unlock()
		return
	}
	if g.key != key {
		g.key, g.known, g.fails, g.down, g.since, g.lastCert = key, false, 0, false, time.Time{}, ""
		// The first result for a new endpoint is always written (the throttle belongs to the previous endpoint) and a confirm probe of the old one is cancelled.
		g.lastWrite = time.Time{}
		if g.confirm != nil {
			g.confirm.Stop()
			g.confirm = nil
		}
	}
	g.cfg, g.endpoint = cfg, cfg.Endpoint
	wasDown := g.down
	wasUp := g.known && g.fails == 0
	g.last, g.lastAt = h, now
	confirmNeeded, becameDown, becameUp := false, false, false
	if h.OK {
		g.fails = 0
		if wasDown || !wasUp {
			g.since = now
		}
		g.down = false
		becameUp = wasDown
	} else {
		g.fails++
		if g.fails == 1 {
			g.since = now
			confirmNeeded = true
		}
		if g.fails >= 2 && !g.down {
			g.down = true
			becameDown = true
		}
	}
	g.known = true
	certChanged := false
	if h.CertSHA256 != "" {
		certChanged = g.lastCert != "" && g.lastCert != h.CertSHA256
		g.lastCert = h.CertSHA256
	}
	dec := g.decisionLocked()
	persist := becameDown || becameUp || certChanged || now.Sub(g.lastWrite) >= reachPersistEvr
	if persist {
		g.lastWrite = now
	}
	g.mu.Unlock()
	if confirmNeeded {
		g.mu.Lock()
		if g.confirm != nil {
			g.confirm.Stop()
		}
		g.confirm = time.AfterFunc(reachConfirmIn, func() {
			g.mu.Lock()
			stale := g.want != key
			g.mu.Unlock()
			if !stale {
				s.reachRun(context.Background(), cfg)
			}
		})
		g.mu.Unlock()
	}
	if becameDown {
		log.Printf("[coldtier] the archive is unreachable (%s): %s %s; archive statements are not sent, running ones are being terminated", cfg.Endpoint, h.Reason, trunc(h.Detail, 200))
		s.reachOnDown()
	}
	if becameUp {
		log.Printf("[coldtier] the archive is reachable again (%s)", cfg.Endpoint)
	}
	if certChanged {
		log.Printf("[coldtier] the archive server's certificate changed (%s): SHA-256 %s", cfg.Endpoint, trunc(h.CertSHA256, 16))
	}
	if persist {
		g.mu.Lock()
		hook := g.persist
		g.mu.Unlock()
		if hook != nil {
			hook(cfg, h, dec, certChanged)
		} else {
			s.reachPersist(ctx, cfg, h, dec, certChanged)
		}
	}
}

// reachOnDown: ends the running archive statements at the moment the gate closes (event-driven; asynchronous, polls until they disappear).
func (s *ColdTierService) reachOnDown() {
	g := &s.reach
	g.mu.Lock()
	g.transitions++
	k := g.kill
	g.mu.Unlock()
	go func() {
		ctx := context.Background()
		if k != nil {
			k(ctx)
			return
		}
		if !s.chReady() {
			return
		}
		cluster := ""
		if s.clusterDefined(ctx) {
			cluster = coldClusterName()
		}
		res := chmem.KillArchive(ctx, s.a.GM.Repo.Conn, cluster, reachKillWait)
		if res.Err != nil {
			log.Printf("[coldtier] error while terminating the archive statements: %v", res.Err)
		}
		if res.Remaining > 0 {
			log.Printf("[coldtier] %d archive statements are still running after %s (the sweeper will retry)", res.Remaining, res.Took.Round(time.Second))
		}
	}()
}

// clusterDefined: is there a cluster definition (system.clusters) in ClickHouse.
func (s *ColdTierService) clusterDefined(ctx context.Context) bool {
	if !s.chReady() {
		return false
	}
	var n uint64
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return s.a.GM.Repo.Conn.QueryRow(cctx, `SELECT count() FROM system.clusters WHERE cluster = ?`, coldClusterName()).Scan(&n) == nil && n >= 1
}

func (s *ColdTierService) reachNodeKey() (node, host string) {
	id := s.identity()
	node, host = strings.TrimSpace(s.node), id.Host
	if node == "" {
		node = id.Node
	}
	return node, host
}

// reachPersist: writes this node's result persistently (cold_tier_store_probe:<node>).
func (s *ColdTierService) reachPersist(ctx context.Context, cfg coldtier.Config, h coldtier.Health, dec reachDecision, certChanged bool) {
	db := s.db()
	if db == nil || dropPlanReadOnly(ctx) { // the plan (-cold-drop-plan) writes no state
		return
	}
	node, host := s.reachNodeKey()
	r := coldReach{Node: node, Host: host, Endpoint: cfg.Endpoint, Reachable: dec.Up, Confirmed: dec.Confirmed, Since: dec.Since, CheckedAt: time.Now().UTC(),
		Reason: h.Reason, Detail: trunc(h.Detail, 300), TookMS: h.Took.Milliseconds(), CertSHA256: h.CertSHA256, CertNotAfter: h.CertNotAfter, CertDaysLeft: h.CertDaysLeft(time.Now())}
	r.CertChanged = certChanged
	if r.CertDaysLeft >= 0 && r.CertDaysLeft < coldtier.CertWarnDays {
		r.CertExpiring = true
	}
	if !h.ServerDate.IsZero() {
		d := time.Since(h.ServerDate)
		if d < 0 {
			d = -d
		}
		if d >= time.Second {
			r.ClockSkewSec = int(d.Seconds())
		}
	}
	raw, _ := json.Marshal(r)
	key := settingColdReachPrefix + firstNonEmpty(node, host)
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := db.ExecContext(pctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, key, string(raw)); err != nil && ctx.Err() == nil {
		log.Printf("[coldtier] could not write the store probe: %v", err)
	}
	if certChanged && s.a != nil && s.a.Audit != nil {
		s.a.Audit.RecordBestEffort(pctx, AuditEvent{Category: AuditCatIntegrity, Action: "cold_store_certificate_changed", Outcome: "success", Severity: "notice", Actor: "system", ActorRole: "system",
			AuthMethod: "system", TargetType: "cold_tier", TargetID: cfg.Bucket, Details: map[string]any{"node": node, "endpoint": cfg.Endpoint, "cert_sha256": h.CertSHA256}})
	}
}

// reachNodes are the last store probes of all the nodes (the last 15 minutes; older ones count as the node no longer existing).
func (s *ColdTierService) reachNodes(ctx context.Context) []coldReach {
	db := s.db()
	if db == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT value FROM system_settings WHERE key LIKE $1 AND updated_at > NOW() - interval '15 minutes' ORDER BY key`, settingColdReachPrefix+"%")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []coldReach
	for rows.Next() {
		var raw []byte
		var r coldReach
		if rows.Scan(&raw) == nil && json.Unmarshal(raw, &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

// reachCheck is the gate's decision. use: a request/job is about to use the store (pulls the refresh frequency to 10 s). If the decision is in memory and fresh no probe is made.
// If there is no store setting/it is off it is always open.
func (s *ColdTierService) reachCheck(ctx context.Context, cfg coldtier.Config, use bool) reachDecision {
	if !cfg.Enabled() {
		return reachDecision{Up: true}
	}
	s.refreshMoving(ctx)
	g := &s.reach
	now := time.Now()
	g.mu.Lock()
	g.want = reachKey(cfg)
	if g.key != g.want {
		g.known = false
		if g.confirm != nil { // a pending confirm probe belongs to the previous endpoint
			g.confirm.Stop()
			g.confirm = nil
		}
	}
	if g.moving != nil {
		d := g.decisionLocked()
		g.mu.Unlock()
		return d
	}
	if use {
		g.lastUse = now
	}
	interval := reachRefreshIdle
	if now.Sub(g.lastUse) < reachUseWindow || g.fails > 0 {
		interval = reachRefreshUse
	}
	due := !g.known || now.Sub(g.lastAt) >= interval
	// In the suspect state (first failure) the confirming probe is already on its way: requests do not wait to decide.
	if g.known && g.fails == 1 && now.Sub(g.lastAt) < 3*reachConfirmIn+coldtier.HealthTimeout {
		due = false
	}
	if !due {
		d := g.decisionLocked()
		g.mu.Unlock()
		return d
	}
	g.mu.Unlock()
	s.reachRun(ctx, cfg)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.known {
		return reachDecision{Up: true} // the probe could not be made because of the context: do not block
	}
	return g.decisionLocked()
}

// reachCached is the gate's last in-memory decision (does not go to the network; the chmem gate uses this). ok=false: unknown or the cache is too old (do not block).
func (s *ColdTierService) reachCached() (reachDecision, bool) {
	g := &s.reach
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.moving != nil && time.Since(g.movingAt) < reachStaleAfter {
		return g.decisionLocked(), true
	}
	if !g.known || time.Since(g.lastAt) > reachStaleAfter || !g.cfg.Enabled() {
		return reachDecision{Up: true}, false
	}
	return g.decisionLocked(), true
}

// archiveDownError: the error of an archive statement or job while the gate is closed (errors.Is(err, chmem.ErrArchiveUnreachable)).
func archiveDownError(d reachDecision) error {
	if d.Reason == reachReasonMoving {
		return errLf("arşiv taşınıyor: birkaç dakika okunamaz; arşiv ifadesi gönderilmedi (%w)", "the archive is being moved: unreadable for a few minutes; the archive statement was not sent (%w)", chmem.ErrArchiveUnreachable)
	}
	why := d.Reason
	if why == "" {
		why = "?"
	}
	return errLf("arşive ulaşılamıyor (%s): %s; arşiv ifadesi gönderilmedi (%w)", "the archive is unreachable (%s): %s; the archive statement was not sent (%w)", d.Endpoint, why, chmem.ErrArchiveUnreachable)
}

// archiveGateFn is the chmem connection's gate: if the store is closed the statement does not go to ClickHouse.
func (s *ColdTierService) archiveGateFn() chmem.Gate {
	return func(ctx context.Context) error {
		if d, ok := s.reachCached(); ok && !d.Up {
			return archiveDownError(d)
		}
		return nil
	}
}

// installArchiveGate attaches the gate to the ClickHouse connection (if it is the wrapped connection).
func (s *ColdTierService) installArchiveGate() {
	if !s.chReady() {
		return
	}
	if c, ok := s.a.GM.Repo.Conn.(*chmem.Conn); ok {
		c.SetArchiveGate(s.archiveGateFn())
		if n := strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME")); n != "" {
			chmem.SetNodeTag(n)
		}
	}
}

// startReachLoop runs the gate's background refresh and the sweeper: it probes every 10 s while closed and in use, every 60 s while idle; once a minute it sweeps the archive statements that exceeded
// their budget.
func (s *ColdTierService) startReachLoop(ctx context.Context) {
	s.installArchiveGate()
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		lastSweep := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if cfg, _, err := s.Config(ctx); err == nil && cfg.Enabled() {
				s.reachCheck(ctx, cfg, false)
			}
			if s.chReady() && time.Since(lastSweep) >= reachSweepEvery {
				lastSweep = time.Now()
				if n, err := chmem.SweepArchive(ctx, s.a.GM.Repo.Conn); err != nil && ctx.Err() == nil {
					log.Printf("[coldtier] archive statement sweeper: %v", err)
				} else if n > 0 {
					log.Printf("[coldtier] the sweeper terminated %d archive statements", n)
				}
			}
		}
	}()
}

// archiveDownErr returns the gate's error if the archive store is not visible from this process (called before a background job starts: the job sends no statement and records a "waiting" error);
// nil if the store is visible or the archive is off.
func (a *Assurance) archiveDownErr(ctx context.Context) error {
	if a == nil || a.ColdTier == nil {
		return nil
	}
	cfg, _, err := a.ColdTier.Config(ctx)
	if err != nil || !cfg.Enabled() {
		return nil
	}
	if d := a.ColdTier.reachCheck(ctx, cfg, true); !d.Up {
		return archiveDownError(d)
	}
	return nil
}

// ---- the note returned to the user ----

// archivePlace: the place of the archive, "{place}" in the user sentence (TR, EN).
func archivePlace(cfg coldtier.Config) (string, string) {
	if cfg.Placement == coldtier.PlacementWitness {
		return "tanık düğüm " + cfg.Endpoint, "witness node " + cfg.Endpoint
	}
	return cfg.Endpoint, cfg.Endpoint
}

// archiveUnreachable, source.archive_unreachable nesnesidir.
type archiveUnreachable struct {
	Since      time.Time `json:"since"`
	Reason     string    `json:"reason"`
	Detail     string    `json:"detail,omitempty"`
	Node       string    `json:"node"`
	Endpoint   string    `json:"endpoint"`
	Place      string    `json:"place"`
	PlaceEN    string    `json:"place_en"`
	DaysUnread int       `json:"days_unread"`
	Text       string    `json:"text"`
	TextEN     string    `json:"text_en"`
}

// archiveUnreachableText is the sentence built on the server side (export, e-mail, PDF); the UI builds the same meaning from its own dictionary.
func archiveUnreachableText(place, placeEN string, days int) (string, string) {
	return fmt.Sprintf("Arşive ulaşılamıyor (%s): %d gün okunamadı. Canlı veriden gelen sonuçlar gösteriliyor.", place, days),
		fmt.Sprintf("The archive is unreachable (%s): %s could not be read. Results from live data are shown.", placeEN, enCount(int64(days), "day", "days"))
}

func (s *ColdTierService) newArchiveUnreachable(cfg coldtier.Config, d reachDecision, days int) *archiveUnreachable {
	node, host := s.reachNodeKey()
	place, placeEN := archivePlace(cfg)
	u := &archiveUnreachable{Since: d.Since.UTC(), Reason: d.Reason, Detail: trunc(d.Detail, 300), Node: firstNonEmpty(node, host), Endpoint: cfg.Endpoint, Place: place, PlaceEN: placeEN, DaysUnread: days}
	u.Text, u.TextEN = archiveUnreachableText(place, placeEN, days)
	if d.Reason == reachReasonMoving {
		u.Text, u.TextEN = archiveMovingText(days)
	}
	return u
}

// reconcileStoreWithGate: reconciles the cached store information with the gate's decision. While the gate is closed (except the moving window: it is closed deliberately, the store is not broken) the store is
// not shown "reachable" and the reason is written; while the gate is open the cache stays as it is (the lock detail comes from Inspect).
func reconcileStoreWithGate(info *ColdStoreInfo, d reachDecision) {
	if d.Up || d.Reason == reachReasonMoving || !d.Confirmed && d.Reason == "" {
		return
	}
	info.Reachable = false
	if info.Error == "" {
		tr, _ := reachReasonText(d.Reason)
		info.Error = "depoya bu düğümden ulaşılamıyor: " + tr
	}
}

// reconcileStoreWithRows: if this node's probe row (cold_tier_store_probe) is failing the store is not shown "reachable" (including the suspect first failure).
func reconcileStoreWithRows(info *ColdStoreInfo, rows []coldReach, node, host string) {
	for _, r := range rows {
		if (node != "" && r.Node == node) || (host != "" && r.Host == host) {
			if !r.Reachable && info.Reachable && time.Since(r.CheckedAt) < 5*time.Minute {
				info.Reachable = false
				if info.Error == "" {
					tr, _ := reachReasonText(r.Reason)
					info.Error = "depoya bu düğümden ulaşılamıyor: " + tr
				}
			}
			return
		}
	}
}

// reachReasonText: a short explanation of the reason code (alarm and status).
func reachReasonText(code string) (string, string) {
	switch code {
	case reachReasonMoving:
		return "arşiv taşınıyor", "the archive is being moved"
	case coldtier.ReasonTimeout:
		return "yanıt gelmedi (zaman aşımı)", "no answer (timeout)"
	case coldtier.ReasonRefused:
		return "bağlantı reddedildi (port kapalı)", "connection refused (port closed)"
	case coldtier.ReasonDNS:
		return "ad çözülemedi", "name does not resolve"
	case coldtier.ReasonTLS:
		return "sertifika doğrulanamadı", "certificate could not be verified"
	case coldtier.ReasonHTTP:
		return "depo hata döndürdü", "the store returned an error"
	}
	return "bilinmeyen hata", "unknown error"
}
