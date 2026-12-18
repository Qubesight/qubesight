// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/buildinfo"
	"log"
	"math/rand/v2"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/updateauth"
	"github.com/qubesight/control-plane/internal/updatechannel"
)

// Automatic update (auto_update: Community and Enterprise since 2.0.140; docs/UPDATES.md). The control-plane on the node that has the update service (updater) downloads the signed channel manifest at regular
// intervals (default 6 hours, +/-10%) from a SINGLE HTTPS address (default https://updates.qubesight.io).
// The update service verifies the signature with ITS OWN trust store (the same embedded keys as the patch packages + trust directory + revocation records);
// freshness, sequence number and selection are done here. If the policy is "download"/"auto" the package is downloaded from the same
// server with a short-lived authorisation obtained with the licence proof and streamed into the update service's chunked upload path (resumable, with a free-space check, at the end the signature + the SHA-256 of every
// file + the package SHA-256 in the manifest are verified). With the "auto" policy the package is applied in the maintenance window through the existing blue/green patch run
// (on failure the existing automatic rollback); in a cluster the other nodes are followed in turn by the existing cluster automatic update. The same version
// is tried automatically at most twice (one retry).

const (
	channelPolicyOff      = "off"
	channelPolicyNotify   = "notify"
	channelPolicyDownload = "download"
	channelPolicyAuto     = "auto"

	channelOperator    = "auto-update"
	channelMaxAttempts = 2
	channelTick        = 30 * time.Second
	channelChunk       = 8 << 20

	lockUpdateChannel int64 = 0x5153555044541111 // "QSUPDT": channel check/download/apply is single in a cluster and across a blue/green switch
)

var channelPolicies = map[string]bool{channelPolicyOff: true, channelPolicyNotify: true, channelPolicyDownload: true, channelPolicyAuto: true}

// ChannelSettings are the administrator's settings (update_channel_settings). The proxy password is stored encrypted and is never returned in any response.
type ChannelSettings struct {
	Policy               string     `json:"policy"`
	BaseURL              string     `json:"base_url"`
	Channel              string     `json:"channel"`
	CheckIntervalMinutes int        `json:"check_interval_minutes"`
	WindowDays           string     `json:"window_days"`
	WindowStart          string     `json:"window_start"`
	WindowMinutes        int        `json:"window_minutes"`
	PinnedVersion        string     `json:"pinned_version"`
	SkippedVersions      []string   `json:"skipped_versions"`
	ProxyURL             string     `json:"proxy_url"`
	ProxyUsername        string     `json:"proxy_username"`
	HasProxyPassword     bool       `json:"has_proxy_password"`
	CAPEM                string     `json:"ca_pem"`
	UpdatedAt            *time.Time `json:"updated_at,omitempty"`
	UpdatedBy            string     `json:"updated_by,omitempty"`

	proxyPasswordEnc string
}

func defaultChannelSettings() ChannelSettings {
	w := updatechannel.DefaultWindow()
	return ChannelSettings{Policy: channelPolicyNotify, BaseURL: updatechannel.DefaultBaseURL, Channel: updatechannel.DefaultChannel, CheckIntervalMinutes: 360,
		WindowDays: w.DaysString(), WindowStart: w.StartString(), WindowMinutes: w.Minutes, SkippedVersions: []string{}}
}

func (s ChannelSettings) window() updatechannel.Window {
	w, err := updatechannel.ParseWindow(s.WindowDays, s.WindowStart, s.WindowMinutes)
	if err != nil {
		return updatechannel.DefaultWindow()
	}
	return w
}

// channelAvailable is the selected version (suitable for the installation).
type channelAvailable struct {
	Version    string    `json:"version"`
	Title      string    `json:"title,omitempty"`
	Notes      string    `json:"notes,omitempty"`
	ReleasedAt time.Time `json:"released_at"`
	Path       string    `json:"path"`
	SHA256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	Kind       string    `json:"kind"`
	Arch       string    `json:"arch"`
}

type channelDownload struct {
	Version   string     `json:"version,omitempty"`
	State     string     `json:"state,omitempty"` // downloading | staged | failed
	Received  int64      `json:"received,omitempty"`
	Size      int64      `json:"size,omitempty"`
	PatchID   string     `json:"patch_id,omitempty"`
	ErrorCode string     `json:"error_code,omitempty"`
	Error     string     `json:"error,omitempty"`
	At        *time.Time `json:"at,omitempty"`
	RetryAt   *time.Time `json:"retry_at,omitempty"`
}

type channelApply struct {
	Version string `json:"version,omitempty"`
	// Kind: the type of the applied package (full | delta); to move to the full package if the delta package is rejected in the pre-check.
	Kind       string     `json:"kind,omitempty"`
	PatchID    string     `json:"patch_id,omitempty"`
	RunID      string     `json:"run_id,omitempty"`
	State      string     `json:"state,omitempty"` // starting | running | succeeded | rolled_back | failed
	Error      string     `json:"error,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Reason: why this run is on this package (empty: normal; "delta_fallback_full": the full package because the delta package could not be applied on this server).
	Reason string `json:"reason,omitempty"`
}

// channelState, denetleyicinin makine durumudur (update_channel_state.state, JSON).
type channelState struct {
	Channel        string            `json:"channel,omitempty"`
	Sequence       int64             `json:"sequence,omitempty"`
	ManifestSHA256 string            `json:"manifest_sha256,omitempty"`
	IssuedAt       *time.Time        `json:"issued_at,omitempty"`
	ExpiresAt      *time.Time        `json:"expires_at,omitempty"`
	SignerKeyID    string            `json:"signer_key_id,omitempty"`
	DownloadAuth   string            `json:"download_auth,omitempty"`
	LastCheckAt    *time.Time        `json:"last_check_at,omitempty"`
	LastCheckOK    bool              `json:"last_check_ok"`
	LastErrorCode  string            `json:"last_error_code,omitempty"`
	LastError      string            `json:"last_error,omitempty"`
	LastSuccessAt  *time.Time        `json:"last_success_at,omitempty"`
	FirstFailureAt *time.Time        `json:"first_failure_at,omitempty"`
	NextCheckAt    *time.Time        `json:"next_check_at,omitempty"`
	CheckRequested bool              `json:"check_requested,omitempty"`
	Installed      string            `json:"installed,omitempty"`
	Newest         string            `json:"newest,omitempty"`
	NewestBlocked  string            `json:"newest_blocked,omitempty"`
	Available      *channelAvailable `json:"available,omitempty"`
	Download       channelDownload   `json:"download"`
	Apply          channelApply      `json:"apply"`
	Attempts       map[string]int    `json:"attempts,omitempty"`
	Failures       map[string]string `json:"failures,omitempty"`
	// DeltaRefused: the versions whose delta package was rejected in the pre-check on this server; the full package is chosen for these versions.
	DeltaRefused []string `json:"delta_refused,omitempty"`
	// ForceApply: when the delta package was rejected the administrator had pressed "Apply now" (manual start); as soon as the full package of this version is ready it is applied without looking at the policy and
	// maintenance window (the administrator wanted to apply it anyway).
	ForceApply string `json:"force_apply,omitempty"`
	// Switch: "Switch to the official build" (2.0.140): replacing an installation built from source with the same or a newer official version.
	Switch *channelSwitch `json:"switch,omitempty"`
}

// channelSwitch is the state of an admin-confirmed switch from a source build to the official build.
type channelSwitch struct {
	RequestedAt time.Time `json:"requested_at"`
	State       string    `json:"state"` // checking | downloading | staged | applying | failed | done
	Version     string    `json:"version,omitempty"`
	ErrorCode   string    `json:"error_code,omitempty"`
	Error       string    `json:"error,omitempty"`
	ErrorEN     string    `json:"error_en,omitempty"`
}

func switchActive(st *channelState) bool {
	if st == nil || st.Switch == nil {
		return false
	}
	switch st.Switch.State {
	case "checking", "downloading", "staged", "applying":
		return true
	}
	return false
}

func (u *updateChannel) failSwitch(ctx context.Context, st *channelState, code, tr, en string) {
	if !switchActive(st) {
		return
	}
	st.Switch.State, st.Switch.ErrorCode, st.Switch.Error, st.Switch.ErrorEN = "failed", code, tr, en
	u.event(ctx, "apply", st.Switch.Version, "failure", "Resmi derlemeye geçiş durdu: "+tr, "Switch to the official build stopped: "+en, "")
	u.auditSystem("update_channel_switch", "failure", st.Switch.Version, map[string]any{"reason": code})
}

// syncSwitch derives the switch state from the download and apply state of the normal state machine.
func (u *updateChannel) syncSwitch(st *channelState) {
	sw := st.Switch
	if !switchActive(st) {
		return
	}
	if st.Available != nil {
		sw.Version = st.Available.Version
	}
	mine := st.Apply.Version == sw.Version && st.Apply.StartedAt != nil && !st.Apply.StartedAt.Before(sw.RequestedAt)
	switch {
	case mine && (st.Apply.State == "starting" || st.Apply.State == "running"):
		sw.State = "applying"
	case mine && st.Apply.State == "succeeded":
		sw.State = "done"
	case mine && (st.Apply.State == "failed" || st.Apply.State == "rolled_back"):
		sw.State, sw.ErrorCode = "failed", "apply_"+st.Apply.State
		sw.Error = "güncelleme " + st.Apply.State + ": " + st.Apply.Error
		sw.ErrorEN = "the update ended as " + st.Apply.State + " (the previous release is running): " + st.Apply.Error
	case st.Available != nil && st.Download.Version == sw.Version && st.Download.State == "staged":
		sw.State = "staged"
	case st.Available != nil && st.Download.Version == sw.Version && st.Download.State == "downloading":
		sw.State = "downloading"
	case st.Available != nil && st.Download.Version == sw.Version && st.Download.State == "failed":
		sw.State, sw.ErrorCode, sw.Error = "failed", st.Download.ErrorCode, st.Download.Error
		sw.ErrorEN = "the download failed"
	}
}

// markAndCheckSchema flags a staged package for the switch and checks the schema; a non-empty code means refused (the package is removed when the
// schema is unknown, so a refused package never stays marked).
func (u *updateChannel) markAndCheckSchema(ctx context.Context, patchID string) (code, tr, en string) {
	target, err := u.upd.MarkSourceSwitch(ctx, patchID)
	if err != nil {
		return "switch_mark_failed", "paket resmi geçiş için işaretlenemedi: " + trunc(err.Error(), 200), "the package could not be marked for the switch: " + trunc(err.Error(), 200)
	}
	if u.schema == nil {
		return "schema_check_failed", "veri şeması sürümü okunamadı", "the database schema version could not be read"
	}
	have, err := u.schema(ctx)
	if err != nil {
		return "schema_check_failed", "veri şeması sürümü okunamadı: " + trunc(err.Error(), 200), "the database schema version could not be read: " + trunc(err.Error(), 200)
	}
	if target == 0 || have > target {
		_ = u.upd.DeletePatch(ctx, patchID)
		return "schema_unknown",
			fmt.Sprintf("kurulu veri şeması (%d) resmi derlemenin bildiği şemadan (%d) yeni ya da bilinmiyor; geçiş yapılmadı, verileriniz değişmedi", have, target),
			fmt.Sprintf("the installed database schema (%d) is newer than the one the official build knows (%d) or unknown; nothing was switched and your data is unchanged", have, target)
	}
	return "", "", ""
}

// prepareSwitch marks the staged package for the source-to-official switch and checks the schema; false = stop (switch failed).
func (u *updateChannel) prepareSwitch(ctx context.Context, st *channelState) bool {
	code, tr, en := u.markAndCheckSchema(ctx, st.Download.PatchID)
	if code == "" {
		return true
	}
	if code == "schema_unknown" {
		st.Download = channelDownload{}
	}
	u.failSwitch(ctx, st, code, tr, en)
	return false
}

// ChannelEvent is a row of the channel history.
type ChannelEvent struct {
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"` // check | available | download | apply | settings
	Version   string    `json:"version,omitempty"`
	Outcome   string    `json:"outcome"` // success | failure | info
	Message   string    `json:"message"`
	MessageEN string    `json:"message_en"`
	Actor     string    `json:"actor"`
}

// channelStore is the settings/state/history store (PostgreSQL; memory in tests).
type channelStore interface {
	Load(ctx context.Context) (ChannelSettings, channelState, error)
	SaveSettings(ctx context.Context, s ChannelSettings, proxyPasswordEnc *string) error
	SaveState(ctx context.Context, st channelState) error
	AddEvent(ctx context.Context, ev ChannelEvent) error
	Events(ctx context.Context, limit int) ([]ChannelEvent, error)
}

// communityDefaultPolicy: migration 060 writes "auto" for a fresh database. Since 2.0.140 the channel also runs without a licence, and an
// unlicensed install must not start applying patches at 03:00 on nobody's decision: while no administrator has saved the settings
// (updated_by empty) and no Enterprise licence is active, the effective policy is "notify" (check and show, download nothing). Saving
// the settings (any policy) writes updated_by and ends this rule; a licensed install keeps the migration default exactly as before.
func communityDefaultPolicy(policy, updatedBy string, licensed bool) string {
	if policy == channelPolicyAuto && updatedBy == "" && !licensed {
		return channelPolicyNotify
	}
	return policy
}

// ---- PostgreSQL deposu ----

type pgChannelStore struct{ db func() *sql.DB }

func (p pgChannelStore) Load(ctx context.Context) (ChannelSettings, channelState, error) {
	s, st := defaultChannelSettings(), channelState{}
	db := p.db()
	if db == nil {
		return s, st, errNoDB
	}
	var skipped []byte
	var updAt sql.NullTime
	err := db.QueryRowContext(ctx, `SELECT policy, base_url, channel, check_interval_minutes, window_days, window_start, window_minutes, pinned_version,
		skipped_versions, proxy_url, proxy_username, proxy_password_enc, ca_pem, updated_at, updated_by FROM update_channel_settings WHERE id = 1`).Scan(
		&s.Policy, &s.BaseURL, &s.Channel, &s.CheckIntervalMinutes, &s.WindowDays, &s.WindowStart, &s.WindowMinutes, &s.PinnedVersion, &skipped,
		&s.ProxyURL, &s.ProxyUsername, &s.proxyPasswordEnc, &s.CAPEM, &updAt, &s.UpdatedBy)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, st, err
	}
	_ = json.Unmarshal(skipped, &s.SkippedVersions)
	if s.SkippedVersions == nil {
		s.SkippedVersions = []string{}
	}
	s.HasProxyPassword = s.proxyPasswordEnc != ""
	s.Policy = communityDefaultPolicy(s.Policy, s.UpdatedBy, capabilities.Licensed())
	if updAt.Valid {
		t := updAt.Time
		s.UpdatedAt = &t
	}
	var raw []byte
	err = db.QueryRowContext(ctx, `SELECT state FROM update_channel_state WHERE id = 1`).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, st, err
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	return s, st, nil
}

func (p pgChannelStore) SaveSettings(ctx context.Context, s ChannelSettings, pw *string) error {
	db := p.db()
	if db == nil {
		return errNoDB
	}
	skipped, _ := json.Marshal(s.SkippedVersions)
	_, err := db.ExecContext(ctx, `INSERT INTO update_channel_settings (id, policy, base_url, channel, check_interval_minutes, window_days, window_start,
		window_minutes, pinned_version, skipped_versions, proxy_url, proxy_username, proxy_password_enc, ca_pem, updated_at, updated_by)
		VALUES (1,$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,COALESCE($12,''),$13,NOW(),$14)
		ON CONFLICT (id) DO UPDATE SET policy=$1, base_url=$2, channel=$3, check_interval_minutes=$4, window_days=$5, window_start=$6, window_minutes=$7,
		pinned_version=$8, skipped_versions=$9, proxy_url=$10, proxy_username=$11,
		proxy_password_enc=COALESCE($12, update_channel_settings.proxy_password_enc), ca_pem=$13, updated_at=NOW(), updated_by=$14`,
		s.Policy, s.BaseURL, s.Channel, s.CheckIntervalMinutes, s.WindowDays, s.WindowStart, s.WindowMinutes, s.PinnedVersion, string(skipped),
		s.ProxyURL, s.ProxyUsername, pw, s.CAPEM, s.UpdatedBy)
	return err
}

func (p pgChannelStore) SaveState(ctx context.Context, st channelState) error {
	db := p.db()
	if db == nil {
		return errNoDB
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO update_channel_state (id, state, updated_at) VALUES (1, $1, NOW())
		ON CONFLICT (id) DO UPDATE SET state = EXCLUDED.state, updated_at = NOW()`, string(b))
	return err
}

func (p pgChannelStore) AddEvent(ctx context.Context, ev ChannelEvent) error {
	db := p.db()
	if db == nil {
		return errNoDB
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO update_channel_events (at, kind, version, outcome, message, message_en, actor) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		ev.At, ev.Kind, ev.Version, ev.Outcome, trunc(ev.Message, 1000), trunc(ev.MessageEN, 1000), ev.Actor); err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, `DELETE FROM update_channel_events WHERE id < (SELECT MIN(id) FROM (SELECT id FROM update_channel_events ORDER BY id DESC LIMIT 500) t)`)
	return nil
}

func (p pgChannelStore) Events(ctx context.Context, limit int) ([]ChannelEvent, error) {
	db := p.db()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT at, kind, version, outcome, message, message_en, actor FROM update_channel_events ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChannelEvent{}
	for rows.Next() {
		var e ChannelEvent
		if err := rows.Scan(&e.At, &e.Kind, &e.Version, &e.Outcome, &e.Message, &e.MessageEN, &e.Actor); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- update service client ----

// channelUpdater is everything the channel job asks of the update service (the real one: updaterHTTP; a real updater server in tests).
type channelUpdater interface {
	Installed(ctx context.Context) (version string, runActive bool, err error)
	VerifyChannel(ctx context.Context, raw, sig []byte) (keyID string, err error)
	StagedBySHA(ctx context.Context, sha string) (patchID, version string, ok bool, err error)
	UploadLimits(ctx context.Context) (headBytes, chunkMax int64, err error)
	CreateUpload(ctx context.Context, filename string, size int64, head, expected string) (id string, received int64, err error)
	UploadReceived(ctx context.Context, id string) (int64, error)
	PutChunk(ctx context.Context, id string, offset int64, data []byte) (received int64, err error)
	Complete(ctx context.Context, id string) (patchID, version, sha string, compatible bool, compatErr string, err error)
	DeletePatch(ctx context.Context, id string) error
	// MarkSourceSwitch flags a staged package for the source-to-official switch; returns its schema target.
	MarkSourceSwitch(ctx context.Context, id string) (schemaTarget int, err error)
	StartRun(ctx context.Context, patchID string) (runID string, err error)
	Run(ctx context.Context, runID string) (state, errMsg string, err error)
	FindRun(ctx context.Context, patchID string) (runID string, err error)
}

// ---- servis ----

type updateChannel struct {
	a     *Assurance
	store channelStore
	upd   channelUpdater
	// proof is the download proof (main.go): in Enterprise the offline licence JWS or the marketplace identity document; in an unlicensed (Community) installation an anonymous "community" proof
	// with the distribution id (the channel server answers it with a rate limit).
	proof func(ctx context.Context) (updateauth.Proof, error)
	// entitled: whether the auto_update capability is on (also in Community since 2.0.140; false only if the capability was turned off).
	entitled func() bool
	// official: whether this binary is an official build (internal/buildinfo; tests change it); schema: the highest installed migration number.
	official func() bool
	schema   func(ctx context.Context) (int, error)
	now      func() time.Time
	rnd      func() float64
	// transport: tests only (the channel server's TLS).
	clientHook func(*updatechannel.ClientConfig)
	poke       chan struct{}
	mu         sync.Mutex // tick is sequential within a single process
	grant      updatechannel.Grant
	ownMan     *ownManifestEntry // own_images_channel.go: the channel manifest of the last image lookup (two minutes)
}

func (a *Assurance) newUpdateChannel(upd channelUpdater) *updateChannel {
	u := &updateChannel{a: a, upd: upd, now: time.Now, rnd: rand.Float64, poke: make(chan struct{}, 1)}
	if a != nil && a.GM != nil {
		u.store = pgChannelStore{db: a.pg}
	}
	u.official = buildinfo.Official
	u.schema = func(ctx context.Context) (int, error) {
		db := a.pg()
		if db == nil {
			return 0, errNoDB
		}
		var n int
		err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&n)
		return n, err
	}
	u.entitled = func() bool {
		if a != nil && a.capReg != nil {
			return a.capReg.IsEnabled(capabilities.CapAutoUpdate)
		}
		return capabilities.Licensed()
	}
	return u
}

func (u *updateChannel) event(ctx context.Context, kind, version, outcome, tr, en, actor string) {
	if actor == "" {
		actor = "system"
	}
	_ = u.store.AddEvent(ctx, ChannelEvent{At: u.now().UTC(), Kind: kind, Version: version, Outcome: outcome, Message: tr, MessageEN: en, Actor: actor})
}

func (u *updateChannel) auditSystem(action, outcome, target string, details map[string]any) {
	if u.a == nil || u.a.Audit == nil {
		return
	}
	sev := "info"
	if outcome != "success" {
		sev = "warning"
	}
	u.a.Audit.Enqueue(AuditEvent{Category: AuditCatSystem, Action: action, Outcome: outcome, Severity: sev, Actor: "system", ActorRole: "system",
		AuthMethod: "system", TargetType: "update_channel", TargetID: target, Details: details})
}

// Start starts the controller loop (called only if the update service is on this node).
func (u *updateChannel) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(channelTick)
		defer t.Stop()
		for {
			u.tick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-u.poke:
			}
		}
	}()
}

func (u *updateChannel) wake() {
	select {
	case u.poke <- struct{}{}:
	default:
	}
}

func terminalRunState(s string) bool {
	return s == "succeeded" || s == "rolled_back" || s == "failed"
}

// tick is one round: it follows an application in progress, checks the channel if it is time, downloads if needed and applies in the window.
func (u *updateChannel) tick(ctx context.Context) {
	if u.store == nil || u.upd == nil || !u.entitled() {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	var db *sql.DB
	if u.a != nil && u.a.GM != nil {
		db = u.a.pg()
	}
	release, ok, err := clusterTryLock(ctx, db, lockUpdateChannel)
	if err != nil || !ok {
		return
	}
	defer release()
	s, st, err := u.store.Load(ctx)
	if err != nil {
		return
	}
	if s.Policy == channelPolicyOff && !switchActive(&st) {
		if st.CheckRequested {
			st.CheckRequested = false
			_ = u.store.SaveState(ctx, st)
		}
		return
	}
	now := u.now()
	if st.Apply.State == "starting" || st.Apply.State == "running" {
		u.pollRun(ctx, &st)
		u.syncSwitch(&st)
		_ = u.store.SaveState(ctx, st)
		// The clock is read again: after a rejected delta package fallbackToFull pulls NextCheckAt to "now"; compared with the (older) time at the start of the round the check would
		// be left to the next round (~30 s) (2.0.110 AWS evidence). The full package is chosen in the same round.
		now = u.now()
	}
	// If the administrator pressed "Apply now" the run starts directly through the patch API and the channel state (Apply) does not know about it; if the prepared delta package
	// was rejected on this server (2.0.112 AWS test, H1) the move to the full package on the automatic path works here too.
	if u.adoptManualDeltaRun(ctx, &st) {
		_ = u.store.SaveState(ctx, st)
		now = u.now()
	}
	// If a pending candidate was installed outside the channel (manual upload / qs-apply-patch) it is dropped immediately: otherwise the screen would say "will be applied in the maintenance window"
	// until the next check, and when the window opened an attempt would be made to apply the same version again (2.0.101 lab installation).
	if st.Available != nil && st.Apply.State != "starting" && st.Apply.State != "running" && !switchActive(&st) {
		if installed, active, err := u.upd.Installed(ctx); err == nil && !active && dropSupersededAvailable(&st, installed) {
			u.event(ctx, "check", installed, "info", "Kurulu sürüm "+installed+" kanal dışında kuruldu; bekleyen güncelleme kaldırıldı.",
				"Version "+installed+" was installed outside the channel; the pending update was cleared.", "")
			_ = u.store.SaveState(ctx, st)
		}
	}
	if st.CheckRequested || st.NextCheckAt == nil || !now.Before(*st.NextCheckAt) {
		if st.CheckRequested {
			// The administrator's "Check now" also removes the wait time of a failed download (if they fixed the source, retry immediately).
			st.Download.RetryAt = nil
		}
		u.check(ctx, s, &st)
		_ = u.store.SaveState(ctx, st)
	}
	u.syncSwitch(&st)
	sw := switchActive(&st)
	av := st.Available
	if av == nil || (s.Policy != channelPolicyDownload && s.Policy != channelPolicyAuto && !sw) {
		_ = u.store.SaveState(ctx, st)
		return
	}
	// Download/apply according to a previously accepted manifest is done only if (1) that manifest has not expired (freeze attack: so that an old candidate is not applied forever
	// with the channel blocked) and (2) the last check succeeded or failed only with a reachability error:
	// when a security error such as signature/rollback/conflict is seen, nothing is downloaded or applied until a new valid manifest arrives.
	if st.ExpiresAt != nil && now.After(*st.ExpiresAt) {
		return
	}
	if !st.LastCheckOK && !channelTransientError(st.LastErrorCode) {
		return
	}
	// While an update is running (the administrator pressed "Apply now"; the channel state does not know about it) the package is not prepared again: because the application consumed the package
	// it would be counted as "not the same as in the manifest" and downloaded again, leaving a false "download failed" row and a paused upload row (2.0.129).
	if _, active, err := u.upd.Installed(ctx); err == nil && active {
		return
	}
	staged := st.Download.Version == av.Version && st.Download.State == "staged"
	if staged && !u.stagedMatchesManifest(ctx, &st, av) {
		staged = false
		_ = u.store.SaveState(ctx, st)
	}
	if !staged {
		if st.Download.Version == av.Version && st.Download.State == "failed" && st.Download.RetryAt != nil && now.Before(*st.Download.RetryAt) {
			return
		}
		u.download(ctx, s, &st)
		_ = u.store.SaveState(ctx, st)
		staged = st.Download.Version == av.Version && st.Download.State == "staged"
	}
	forced := (st.ForceApply != "" && st.ForceApply == av.Version) || sw
	u.syncSwitch(&st)
	if sw && staged && st.Apply.State != "starting" && st.Apply.State != "running" && !u.prepareSwitch(ctx, &st) {
		_ = u.store.SaveState(ctx, st)
		return
	}
	if !staged || (s.Policy != channelPolicyAuto && !forced) || st.Apply.State == "starting" || st.Apply.State == "running" {
		return
	}
	if st.Attempts[av.Version] >= channelMaxAttempts || st.Apply.Version == av.Version && st.Apply.State == "succeeded" {
		return
	}
	if !forced && !s.window().Contains(now.In(time.Local)) {
		return
	}
	// It is not retried in the same window after a failure: the next window is awaited.
	if !forced && st.Apply.Version == av.Version && st.Apply.FinishedAt != nil && s.window().Next(now.In(time.Local)).Before(st.Apply.FinishedAt.In(time.Local).Add(time.Second)) {
		return
	}
	u.apply(ctx, &st, forced)
	u.syncSwitch(&st)
	if forced {
		st.ForceApply = ""
	}
	_ = u.store.SaveState(ctx, st)
}

// dropSupersededAvailable clears the candidate if the installed version is equal to or newer than the pending candidate, the download record kept for that version (or an older one),
// and the remaining "newest" information; it returns true if it cleared. If the version cannot be read it touches nothing.
func dropSupersededAvailable(st *channelState, installed string) bool {
	if st.Available == nil || installed == "" {
		return false
	}
	if _, err := patch.ParseVersion(installed); err != nil {
		return false
	}
	if patch.CompareVersions(st.Available.Version, installed) > 0 {
		return false
	}
	st.Installed = installed
	st.Available = nil
	if st.Download.Version != "" && st.Download.State != "downloading" && patch.CompareVersions(st.Download.Version, installed) <= 0 {
		st.Download = channelDownload{}
	}
	if st.Newest != "" && patch.CompareVersions(st.Newest, installed) <= 0 {
		st.Newest, st.NewestBlocked = "", ""
	}
	return true
}

// channelTransientError says that the check error was only a reachability problem (network, server response, update service).
func channelTransientError(code string) bool {
	switch code {
	case updatechannel.ErrCodeUnreachable, updatechannel.ErrCodeHTTP, "updater_unavailable":
		return true
	}
	return false
}

// clientFor, ayarlardan kanal istemcisini kurar.
func (u *updateChannel) clientFor(s ChannelSettings) (*updatechannel.Client, error) {
	cfg := updatechannel.ClientConfig{BaseURL: s.BaseURL, ProxyURL: s.ProxyURL, ProxyUser: s.ProxyUsername, CAPEM: s.CAPEM,
		UserAgent: "QubeSight-Updater/" + BuildVersion}
	if s.proxyPasswordEnc != "" {
		pw, err := secrets.Decrypt(s.proxyPasswordEnc)
		if err != nil {
			return nil, &updatechannel.Error{Code: updatechannel.ErrCodeConfig, Msg: "vekil parolası çözülemedi (sunucu anahtarı değişmiş olabilir): parolayı yeniden girin"}
		}
		cfg.ProxyPassword = pw
	}
	if u.clientHook != nil {
		u.clientHook(&cfg)
	}
	return updatechannel.NewClient(cfg)
}

// deployment is the type of this installation.
func (u *updateChannel) deployment(ctx context.Context) string {
	cluster := false
	if u.a != nil && u.a.GM != nil {
		if db := u.a.pg(); db != nil {
			_, cluster, _ = loadClusterSpec(ctx, db)
		}
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("QUBESIGHT_MARKETPLACE")), "aws") {
		if cluster {
			return updatechannel.DeployAWSHA
		}
		return updatechannel.DeployAWSAMI
	}
	if cluster {
		return updatechannel.DeployCluster
	}
	return updatechannel.DeployCompose
}

func (u *updateChannel) env(ctx context.Context, installed string) updatechannel.Env {
	// The edition in package selection depends on the LICENCE (the capability is now on in Community too): packages with "editions: [enterprise]" in the manifest are not shown to an unlicensed
	// installation, an empty list is for everyone.
	ed := updatechannel.EditionCommunity
	if capabilities.Licensed() {
		ed = updatechannel.EditionEnterprise
	}
	return updatechannel.Env{Installed: installed, Arch: runtime.GOARCH, Edition: ed, Deployment: u.deployment(ctx)}
}

func channelErrText(err error) (code, msg string) {
	return updatechannel.Code(err), trunc(err.Error(), 500)
}

// channelErrEN: the English text of the channel error codes (the same meaning as patch.channel.err.* in the UI). Error messages are Turkish; no Turkish message is added to the English
// event text (message_en) (2.0.107 cloud test: "Download of 2.0.107 failed: kanal sunucusu indirme yetkisi vermedi ...").
var channelErrEN = map[string]string{
	updatechannel.ErrCodeUnreachable:  "the update channel could not be reached (network, DNS, firewall or proxy)",
	updatechannel.ErrCodeHTTP:         "the channel server returned an unexpected response",
	updatechannel.ErrCodeTooLarge:     "the channel response is larger than expected",
	updatechannel.ErrCodeSignature:    "the manifest signature is invalid (rejected)",
	updatechannel.ErrCodeUntrusted:    "the manifest is not signed by a trusted key or the key is revoked (rejected)",
	updatechannel.ErrCodeInvalid:      "the manifest or the channel answer is invalid (rejected)",
	updatechannel.ErrCodeExpired:      "the manifest has expired (not re-signed by the publisher, or the server clock is wrong)",
	updatechannel.ErrCodeFuture:       "the manifest appears to be issued in the future (the server clock may be behind)",
	updatechannel.ErrCodeRollback:     "an older manifest is being served (sequence went back; rejected)",
	updatechannel.ErrCodeEquivocation: "a different manifest is served with the same sequence number (rejected)",
	updatechannel.ErrCodeWrongChannel: "the manifest belongs to another channel",
	updatechannel.ErrCodeRedirect:     "the channel server redirected to another address (not allowed)",
	updatechannel.ErrCodeDownload:     "the download was interrupted; it will resume where it stopped",
	updatechannel.ErrCodeSize:         "the package size does not match the manifest",
	updatechannel.ErrCodeConfig:       "invalid channel setting",
	updatechannel.ErrCodeForbidden:    "the channel server refused the package (download authorization)",
	updatechannel.ErrCodeNotEntitled:  "the channel server did not authorize the download (licence proof or community request refused)",
}

// channelErrTextEN is the English text of the error: a fixed sentence by code + the server's rejection reason if any (e.g. "(not_marketplace)").
func channelErrTextEN(err error) string {
	s, ok := channelErrEN[updatechannel.Code(err)]
	if !ok {
		s = "unexpected error"
	}
	if r := updatechannel.Reason(err); r != "" {
		s += " (" + r + ")"
	}
	return s
}

// check downloads the manifest, verifies it and selects the candidate.
func (u *updateChannel) check(ctx context.Context, s ChannelSettings, st *channelState) {
	now := u.now().UTC()
	manual := st.CheckRequested
	st.CheckRequested = false
	st.LastCheckAt = &now
	next := updatechannel.NextCheck(now, time.Duration(s.CheckIntervalMinutes)*time.Minute, u.rnd())
	st.NextCheckAt = &next
	fail := func(err error) {
		code, msg := channelErrText(err)
		u.failSwitch(ctx, st, code, msg, channelErrTextEN(err))
		changed := !st.LastCheckOK && st.LastErrorCode == code
		st.LastCheckOK, st.LastErrorCode, st.LastError = false, code, msg
		if st.FirstFailureAt == nil {
			st.FirstFailureAt = &now
		}
		// A channel error is not written again and again: only when the code changes or when the administrator asks.
		if !changed || manual {
			u.event(ctx, "check", "", "failure", "Kanal denetimi başarısız: "+msg, "Channel check failed: "+channelErrTextEN(err), "")
		}
		// On a transient error the next attempt is made earlier (at most 30 min).
		if retry := now.Add(30 * time.Minute); retry.Before(next) {
			st.NextCheckAt = &retry
		}
	}
	installed, _, err := u.upd.Installed(ctx)
	if err != nil {
		fail(&updatechannel.Error{Code: "updater_unavailable", Msg: "güncelleme servisine ulaşılamıyor: " + err.Error()})
		return
	}
	st.Installed = installed
	st.DeltaRefused = pruneDeltaRefused(st.DeltaRefused, installed)
	if st.ForceApply != "" && patch.CompareVersions(st.ForceApply, installed) <= 0 {
		st.ForceApply = ""
	}
	c, err := u.clientFor(s)
	if err != nil {
		fail(err)
		return
	}
	raw, sig, err := c.FetchManifest(ctx, s.Channel)
	if err != nil {
		fail(err)
		return
	}
	keyID, err := u.upd.VerifyChannel(ctx, raw, sig)
	if err != nil {
		fail(err)
		return
	}
	m, err := updatechannel.Parse(raw)
	if err != nil {
		fail(err)
		return
	}
	prev := updatechannel.Prev{Channel: st.Channel, Sequence: st.Sequence, Digest: st.ManifestSHA256}
	if err := updatechannel.Accept(m, raw, s.Channel, prev, now); err != nil {
		fail(err)
		return
	}
	st.Channel, st.Sequence, st.ManifestSHA256, st.SignerKeyID, st.DownloadAuth = m.Channel, m.Sequence, updatechannel.Digest(raw), keyID, m.DownloadAuth
	iss, exp := m.IssuedAt, m.ExpiresAt
	st.IssuedAt, st.ExpiresAt = &iss, &exp
	st.LastCheckOK, st.LastErrorCode, st.LastError, st.LastSuccessAt, st.FirstFailureAt = true, "", "", &now, nil
	var ch updatechannel.Choice
	if switchActive(st) {
		ch = updatechannel.SelectOfficial(m, u.env(ctx, installed))
		if ch.Candidate == nil {
			st.Available = nil
			u.failSwitch(ctx, st, "no_official_package", "kanalda bu kurulum için resmi tam paket yok", "the channel has no official full package for this installation")
			return
		}
	} else {
		ch = updatechannel.Select(m, u.env(ctx, installed), updatechannel.Prefs{Pinned: s.PinnedVersion, Skipped: s.SkippedVersions, NoDelta: st.DeltaRefused})
	}
	st.Newest, st.NewestBlocked = ch.Newest, ch.NewestBlocked
	prevVersion := ""
	if st.Available != nil {
		prevVersion = st.Available.Version
	}
	if ch.Candidate == nil {
		st.Available = nil
		if ch.NewestBlocked == "no_artifact" && slices.Contains(st.DeltaRefused, ch.Newest) {
			// The delta package cannot be applied on this server and the manifest has NO full package of the same version: the administrator must upload the full package manually.
			st.ForceApply = ""
			if st.Failures[ch.Newest] == "" {
				if st.Failures == nil {
					st.Failures = map[string]string{}
				}
				st.Failures[ch.Newest] = "fark paketi bu sunucuda uygulanamıyor ve kanalda tam paket yok: tam yamayı Yama Yönetimi'nden yükleyin"
				u.event(ctx, "apply", ch.Newest, "failure",
					ch.Newest+" fark (delta) paketi bu sunucuda uygulanamıyor (değişmeyen imaj katmanları yerel imajlarda yok) ve kanal bildirgesinde bu sürümün tam paketi yok. Tam yamayı Sistem ve Küme → Güncelleme ekranından yükleyin.",
					"The delta package of "+ch.Newest+" cannot be applied on this server (the unchanged image layers are not in the local images) and the channel manifest has no full package for this version. Upload the full patch in Settings -> Patch Management.",
					channelOperator)
				u.auditSystem("update_channel_result", "failure", ch.Newest, map[string]any{"version": ch.Newest, "kind": "delta", "fallback": "none", "reason": "no_full_artifact"})
			}
		}
		if manual {
			u.event(ctx, "check", "", "success", "Kanal denetlendi: kurulu sürüm ("+installed+") güncel.", "Channel checked: the installed version ("+installed+") is up to date.", "")
		}
		return
	}
	r, a := ch.Candidate.Release, ch.Candidate.Artifact
	st.Available = &channelAvailable{Version: r.Version, Title: r.Title, Notes: r.Notes, ReleasedAt: r.ReleasedAt, Path: a.Path, SHA256: a.SHA256, Size: a.Size, Kind: a.Kind, Arch: a.Arch}
	if prevVersion != r.Version || manual {
		u.event(ctx, "available", r.Version, "info", fmt.Sprintf("Yeni sürüm var: %s (%s paket, %s).", r.Version, a.Kind, humanBytes(a.Size)),
			fmt.Sprintf("New version available: %s (%s package, %s).", r.Version, a.Kind, humanBytes(a.Size)), "")
	}
}

var errHeadDone = errors.New("head complete")

// authorize obtains the download authorisation with the licence proof if needed (if the manifest announces download_auth); a valid authorisation is reused.
func (u *updateChannel) authorize(ctx context.Context, c *updatechannel.Client, s ChannelSettings, st *channelState, av *channelAvailable, force bool) (string, error) {
	if st.DownloadAuth == "" {
		return "", nil
	}
	if !force && u.grant.Valid(u.now(), 5*time.Minute) {
		return u.grant.Query, nil
	}
	if u.proof == nil {
		return "", &updatechannel.Error{Code: updatechannel.ErrCodeNotEntitled, Msg: "indirme kanıtı üretilemiyor (bu kurulumda kanıt kaynağı yok)"}
	}
	p, err := u.proof(ctx)
	if err != nil {
		return "", &updatechannel.Error{Code: updatechannel.ErrCodeNotEntitled, Msg: "indirme kanıtı hazırlanamadı: " + err.Error()}
	}
	body, _ := json.Marshal(updateauth.Request{Proof: p, Channel: s.Channel, Path: av.Path, Installed: st.Installed})
	g, err := c.Authorize(ctx, st.DownloadAuth, body)
	if err != nil {
		return "", err
	}
	u.grant = g
	return g.Query, nil
}

// download streams the selected package to the update service and has it verified.
func (u *updateChannel) download(ctx context.Context, s ChannelSettings, st *channelState) {
	av := st.Available
	now := u.now().UTC()
	if st.Download.Version != av.Version {
		st.Download = channelDownload{Version: av.Version, Size: av.Size}
	}
	st.Download.State, st.Download.ErrorCode, st.Download.Error, st.Download.At, st.Download.RetryAt = "downloading", "", "", &now, nil
	fail := func(err error) {
		code, msg := channelErrText(err)
		t := u.now().UTC()
		retry := t.Add(30 * time.Minute)
		if code == updatechannel.ErrCodeNotEntitled {
			retry = t.Add(6 * time.Hour)
		}
		st.Download.State, st.Download.ErrorCode, st.Download.Error, st.Download.At, st.Download.RetryAt = "failed", code, msg, &t, &retry
		u.event(ctx, "download", av.Version, "failure", av.Version+" indirilemedi: "+msg, "Download of "+av.Version+" failed: "+channelErrTextEN(err), "")
		u.auditSystem("update_channel_download", "failure", av.Version, map[string]any{"version": av.Version, "reason": code})
	}
	// The same package that was prepared earlier (manually or in an earlier round) is not downloaded again.
	if id, ver, ok, err := u.upd.StagedBySHA(ctx, av.SHA256); err == nil && ok && ver == av.Version {
		u.staged(ctx, st, id)
		return
	}
	c, err := u.clientFor(s)
	if err != nil {
		fail(err)
		return
	}
	headN, chunkMax, err := u.upd.UploadLimits(ctx)
	if err != nil {
		fail(&updatechannel.Error{Code: "updater_unavailable", Msg: "güncelleme servisi: " + err.Error()})
		return
	}
	chunk := int64(channelChunk)
	if chunkMax > 0 && chunkMax < chunk {
		chunk = chunkMax
	}
	query, err := u.authorize(ctx, c, s, st, av, false)
	if err != nil {
		fail(err)
		return
	}
	// The start of the file (resume id: name + size + SHA-256 of the first bytes).
	headLen := min(headN, av.Size)
	if headLen <= 0 {
		headLen = min(int64(1<<20), av.Size)
	}
	head := make([]byte, 0, headLen)
	err = c.Download(ctx, av.Path, query, 0, av.Size, func(p []byte) error {
		need := headLen - int64(len(head))
		if int64(len(p)) >= need {
			head = append(head, p[:need]...)
			return errHeadDone
		}
		head = append(head, p...)
		return nil
	})
	if updatechannel.Code(err) == updatechannel.ErrCodeForbidden {
		if query, err = u.authorize(ctx, c, s, st, av, true); err == nil {
			head = head[:0]
			err = c.Download(ctx, av.Path, query, 0, av.Size, func(p []byte) error {
				need := headLen - int64(len(head))
				if int64(len(p)) >= need {
					head = append(head, p[:need]...)
					return errHeadDone
				}
				head = append(head, p...)
				return nil
			})
		}
	}
	if err != nil && !errors.Is(err, errHeadDone) {
		fail(err)
		return
	}
	upID, received, err := u.upd.CreateUpload(ctx, path.Base(av.Path), av.Size, sha256Hex(head), av.SHA256)
	if err != nil {
		fail(&updatechannel.Error{Code: "updater_upload", Msg: err.Error()})
		return
	}
	st.Download.Received = received
	lastSave := time.Now()
	for attempt := 0; attempt < 3 && received < av.Size; attempt++ {
		if attempt > 0 {
			// A short wait: if the channel server or the connection went away for a moment, carry on in the same round.
			select {
			case <-ctx.Done():
				fail(ctx.Err())
				return
			case <-time.After(time.Duration(attempt) * channelRetryPause):
			}
			if r, err := u.upd.UploadReceived(ctx, upID); err == nil && r >= 0 {
				received = r
			}
		}
		buf := make([]byte, 0, chunk)
		off := received
		flush := func() error {
			if len(buf) == 0 {
				return nil
			}
			r, err := u.upd.PutChunk(ctx, upID, off, buf)
			if err != nil {
				return &updatechannel.Error{Code: "updater_upload", Msg: err.Error()}
			}
			off, received, buf = r, r, buf[:0]
			st.Download.Received = received
			if time.Since(lastSave) > 5*time.Second {
				lastSave = time.Now()
				_ = u.store.SaveState(ctx, *st)
			}
			return nil
		}
		err = c.Download(ctx, av.Path, query, received, av.Size, func(p []byte) error {
			for len(p) > 0 {
				n := min(int64(len(p)), chunk-int64(len(buf)))
				buf = append(buf, p[:n]...)
				p = p[n:]
				if int64(len(buf)) == chunk {
					if err := flush(); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if ferr := flush(); err == nil {
			err = ferr
		}
		if err == nil {
			break
		}
		if updatechannel.Code(err) == updatechannel.ErrCodeForbidden {
			if query, err = u.authorize(ctx, c, s, st, av, true); err != nil {
				break
			}
			continue
		}
		if code := updatechannel.Code(err); code != updatechannel.ErrCodeDownload && code != updatechannel.ErrCodeUnreachable {
			break
		}
	}
	if err != nil {
		fail(err)
		return
	}
	patchID, ver, sum, _, _, err := u.upd.Complete(ctx, upID)
	if err != nil {
		fail(&updatechannel.Error{Code: "package_rejected", Msg: err.Error()})
		return
	}
	// Extra check: the package must be the same as the version and digest in the manifest (the two signed documents must agree).
	if ver != av.Version || !strings.EqualFold(sum, av.SHA256) {
		_ = u.upd.DeletePatch(ctx, patchID)
		fail(&updatechannel.Error{Code: "package_mismatch", Msg: fmt.Sprintf("paket bildirgeyle uyuşmuyor (sürüm %s/%s)", ver, av.Version)})
		return
	}
	u.staged(ctx, st, patchID)
}

func (u *updateChannel) staged(ctx context.Context, st *channelState, patchID string) {
	t := u.now().UTC()
	av := st.Available
	st.Download.State, st.Download.PatchID, st.Download.Received, st.Download.At, st.Download.ErrorCode, st.Download.Error = "staged", patchID, av.Size, &t, "", ""
	u.event(ctx, "download", av.Version, "success", av.Version+" indirildi ve doğrulandı (imza + SHA-256); uygulanmaya hazır.",
		av.Version+" downloaded and verified (signature + SHA-256); ready to apply.", "")
	u.auditSystem("update_channel_download", "success", av.Version, map[string]any{"version": av.Version, "patch_id": patchID, "sha256": av.SHA256, "size": av.Size})
}

// stagedMatchesManifest: whether a package that looks "ready" is the same as the package the current manifest selects (SHA-256 + version) and still exists in the update service (2.0.115 D1).
// When the channel is changed or the publisher changes the package of the same version (full <-> delta) the old package would be reused; a deleted package would give not_found at apply
// and consume an attempt. If they do not match the state is reset and the package is downloaded again. If the update service cannot be reached nothing is changed (transient error).
func (u *updateChannel) stagedMatchesManifest(ctx context.Context, st *channelState, av *channelAvailable) bool {
	id, ver, ok, err := u.upd.StagedBySHA(ctx, av.SHA256)
	if err != nil {
		return true
	}
	if ok && ver == av.Version {
		if id != st.Download.PatchID {
			st.Download.PatchID = id // the same package was prepared under another id (manual upload): use it
		}
		return true
	}
	u.event(ctx, "download", av.Version, "info", "Hazırlanan paket bildirgedeki paketle aynı değil ya da silinmiş; "+av.Version+" yeniden indiriliyor.",
		"The staged package does not match the package in the current manifest or was removed; "+av.Version+" is downloaded again.", "")
	st.Download = channelDownload{}
	return false
}

// apply starts the prepared package through the existing patch run.
func (u *updateChannel) apply(ctx context.Context, st *channelState, fullAfterDelta bool) {
	av := st.Available
	t := u.now().UTC()
	if st.Attempts == nil {
		st.Attempts = map[string]int{}
	}
	// The attempt is counted and saved BEFORE the call: if the process dies during the call the same version is not tried without limit.
	st.Attempts[av.Version]++
	st.Apply = channelApply{Version: av.Version, Kind: av.Kind, PatchID: st.Download.PatchID, State: "starting", StartedAt: &t}
	if fullAfterDelta {
		st.Apply.Reason = "delta_fallback_full"
	}
	_ = u.store.SaveState(ctx, *st)
	runID, err := u.upd.StartRun(ctx, st.Download.PatchID)
	if err != nil {
		var ue *updatechannel.Error
		if errors.As(err, &ue) && ue.Code == "not_found" {
			// The prepared package is not in the update service (deleted): this is not an apply attempt; the state is reset and the package is downloaded again in the next round.
			st.Attempts[av.Version]--
			st.Apply, st.Download = channelApply{}, channelDownload{}
			u.event(ctx, "download", av.Version, "info", "Hazırlanan paket güncelleme servisinde bulunamadı; "+av.Version+" yeniden indirilecek (uygulama denemesi sayılmadı).",
				"The staged package is no longer in the update service; "+av.Version+" will be downloaded again (not counted as an apply attempt).", channelOperator)
			return
		}
		if errors.Is(err, errChannelBusy) {
			// Another job is running: it is not counted as an attempt, it is looked at again in the next round.
			st.Attempts[av.Version]--
			st.Apply = channelApply{}
			return
		}
		f := u.now().UTC()
		st.Apply.State, st.Apply.Error, st.Apply.FinishedAt = "failed", trunc(err.Error(), 500), &f
		u.recordFailure(ctx, st)
		return
	}
	st.Apply.RunID, st.Apply.State = runID, "running"
	if fullAfterDelta {
		u.event(ctx, "apply", av.Version, "info", fmt.Sprintf("Tam paket uygulanıyor: %s → %s (fark paketi bu sunucuda uygulanamadığı için tam pakete geçildi).", st.Installed, av.Version),
			fmt.Sprintf("Applying the full package: %s → %s (the delta package could not be applied on this server, so the full package is used).", st.Installed, av.Version), channelOperator)
	} else {
		u.event(ctx, "apply", av.Version, "info", fmt.Sprintf("Otomatik güncelleme başladı: %s → %s (bakım penceresi).", st.Installed, av.Version),
			fmt.Sprintf("Automatic update started: %s → %s (maintenance window).", st.Installed, av.Version), channelOperator)
	}
	u.auditSystem("update_channel_apply", "success", av.Version, map[string]any{"version": av.Version, "from": st.Installed, "run_id": runID, "attempt": st.Attempts[av.Version], "kind": av.Kind, "reason": st.Apply.Reason})
}

var errChannelBusy = errors.New("another run is active")

// channelRetryPause is the wait unit between retries of a broken download in the same round (tests shorten it).
var channelRetryPause = 3 * time.Second

// pollRun follows the result of the application in progress.
func (u *updateChannel) pollRun(ctx context.Context, st *channelState) {
	if st.Apply.RunID == "" {
		// The process stopped before the start response could be saved: find the job from the package id.
		id, err := u.upd.FindRun(ctx, st.Apply.PatchID)
		if err != nil || id == "" {
			if st.Apply.StartedAt != nil && u.now().Sub(*st.Apply.StartedAt) > 10*time.Minute {
				f := u.now().UTC()
				st.Apply.State, st.Apply.Error, st.Apply.FinishedAt = "failed", "çalıştırma başlatılamadı ya da bulunamadı", &f
				u.recordFailure(ctx, st)
			}
			return
		}
		st.Apply.RunID, st.Apply.State = id, "running"
	}
	state, msg, err := u.upd.Run(ctx, st.Apply.RunID)
	if err != nil || !terminalRunState(state) {
		return
	}
	f := u.now().UTC()
	st.Apply.State, st.Apply.Error, st.Apply.FinishedAt = state, trunc(msg, 500), &f
	if state == "succeeded" {
		v := st.Apply.Version
		delete(st.Failures, v)
		st.Installed = v
		st.Available = nil
		st.Download = channelDownload{}
		// The channel is checked again immediately for the next step (multi-step upgrade).
		soon := f.Add(time.Minute)
		st.NextCheckAt = &soon
		u.event(ctx, "apply", v, "success", "Otomatik güncelleme tamamlandı: "+v+" kurulu.", "Automatic update completed: "+v+" is installed.", channelOperator)
		u.auditSystem("update_channel_result", "success", v, map[string]any{"version": v, "run_id": st.Apply.RunID})
		return
	}
	if st.Apply.Kind == "delta" && deltaRefusedError(msg) {
		u.fallbackToFull(ctx, st)
		return
	}
	u.recordFailure(ctx, st)
}

// adoptManualDeltaRun: if the prepared delta package was started directly by the administrator (Patch Management / "Apply now") and the run stopped because the delta package
// could not be applied on this server (pre-check, nothing was touched), it moves to the full package as on the automatic path and the full package is applied
// as soon as it is ready (ForceApply). Runs started by the channel itself (same Apply.PatchID) are handled in pollRun.
func (u *updateChannel) adoptManualDeltaRun(ctx context.Context, st *channelState) bool {
	av := st.Available
	if av == nil || av.Kind != "delta" || st.Download.State != "staged" || st.Download.PatchID == "" ||
		st.Apply.State == "starting" || st.Apply.State == "running" || st.Apply.PatchID == st.Download.PatchID {
		return false
	}
	id, err := u.upd.FindRun(ctx, st.Download.PatchID)
	if err != nil || id == "" {
		return false
	}
	state, msg, err := u.upd.Run(ctx, id)
	if err != nil || !terminalRunState(state) || state == "succeeded" || !deltaRefusedError(msg) {
		return false
	}
	f := u.now().UTC()
	st.Apply = channelApply{Version: av.Version, Kind: "delta", PatchID: st.Download.PatchID, RunID: id, State: state, Error: trunc(msg, 500), FinishedAt: &f}
	st.ForceApply = av.Version
	u.fallbackToFull(ctx, st)
	return true
}

// deltaRefusedError says that the run error is that the delta package cannot be applied on this server: the unchanged image layers the package leaves out
// are not in the local images (patch.ErrBaseLayerMissing; the update service stops without touching anything at the pre-check or at image load).
// It happens on servers installed from a cloud image (AMI/Azure) or with an offline package because the images are built separately from those in the patch.
func deltaRefusedError(msg string) bool {
	return strings.Contains(msg, patch.ErrBaseLayerMissing.Error()) || strings.Contains(msg, "install the full patch instead of the delta patch")
}

// fallbackToFull moves to the full package of the same version in place of the rejected delta package: the version is added to DeltaRefused (selection now
// returns the full package), it is not counted as an attempt (nothing in the system changed), the prepared delta package is deleted and the channel is checked again in the same round;
// the full package is downloaded and (with the automatic policy, if inside the window) applied immediately.
func (u *updateChannel) fallbackToFull(ctx context.Context, st *channelState) {
	v := st.Apply.Version
	if st.Attempts != nil && st.Attempts[v] > 0 {
		st.Attempts[v]--
	}
	if !slices.Contains(st.DeltaRefused, v) {
		st.DeltaRefused = append(st.DeltaRefused, v)
	}
	if id := st.Apply.PatchID; id != "" {
		_ = u.upd.DeletePatch(ctx, id)
	}
	if id := st.Download.PatchID; id != "" && id != st.Apply.PatchID {
		_ = u.upd.DeletePatch(ctx, id)
	}
	runID := st.Apply.RunID
	st.Apply, st.Download, st.Available = channelApply{}, channelDownload{}, nil
	now := u.now().UTC()
	st.NextCheckAt = &now
	u.event(ctx, "apply", v, "info",
		v+" fark (delta) paketi bu sunucuda uygulanamıyor: dışarıda bıraktığı değişmeyen imaj katmanları yerel imajlarda yok (ör. bulut imajından ya da çevrimdışı paketle kurulmuş sunucu). Sistemde hiçbir şey değişmedi; yerine tam paket indirilip uygulanacak.",
		"The delta package of "+v+" cannot be applied on this server: the unchanged image layers it leaves out are not in the local images (e.g. a server installed from a cloud image or the offline bundle). Nothing was changed; the full package will be downloaded and applied instead.",
		channelOperator)
	u.auditSystem("update_channel_result", "failure", v, map[string]any{"version": v, "run_id": runID, "kind": "delta", "fallback": "full"})
}

// pruneDeltaRefused removes versions equal to or older than the installed version from the list (they are no longer selected).
func pruneDeltaRefused(list []string, installed string) []string {
	if len(list) == 0 {
		return nil
	}
	if _, err := patch.ParseVersion(installed); err != nil {
		return list
	}
	out := list[:0]
	for _, v := range list {
		if patch.CompareVersions(v, installed) > 0 {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (u *updateChannel) recordFailure(ctx context.Context, st *channelState) {
	v := st.Apply.Version
	if st.Failures == nil {
		st.Failures = map[string]string{}
	}
	st.Failures[v] = st.Apply.Error
	tr := fmt.Sprintf("Otomatik güncelleme %s başarısız (%s); sistem önceki sürümde.", v, st.Apply.State)
	en := fmt.Sprintf("Automatic update to %s failed (%s); the system is on the previous version.", v, st.Apply.State)
	if st.Attempts[v] >= channelMaxAttempts {
		tr += " Bu sürüm otomatik olarak bir daha denenmeyecek; yönetici elle uygulayabilir ya da atlayabilir."
		en += " This version will not be retried automatically; an administrator can apply or skip it."
	} else {
		tr += " Bir sonraki bakım penceresinde bir kez daha denenecek."
		en += " It will be retried once in the next maintenance window."
	}
	if st.Apply.Error != "" {
		tr += " Hata: " + st.Apply.Error
		en += " Error: " + st.Apply.Error
	}
	u.event(ctx, "apply", v, "failure", tr, en, channelOperator)
	u.auditSystem("update_channel_result", "failure", v, map[string]any{"version": v, "run_id": st.Apply.RunID, "state": st.Apply.State, "attempts": st.Attempts[v]})
}

// ---- settings validation ----

// validateChannelSettings checks and normalises the incoming settings.
func validateChannelSettings(s *ChannelSettings) error {
	s.Policy = strings.TrimSpace(s.Policy)
	if !channelPolicies[s.Policy] {
		return fmt.Errorf("policy off|notify|download|auto olmalı")
	}
	u, err := updatechannel.ValidateBaseURL(s.BaseURL)
	if err != nil {
		return err
	}
	s.BaseURL = u.String()
	if s.Channel = strings.TrimSpace(s.Channel); !updatechannel.ValidChannel(s.Channel) {
		return fmt.Errorf("kanal adı geçersiz")
	}
	if s.CheckIntervalMinutes < 60 || s.CheckIntervalMinutes > 10080 {
		return fmt.Errorf("denetim aralığı 60–10080 dakika olmalı")
	}
	w, err := updatechannel.ParseWindow(s.WindowDays, s.WindowStart, s.WindowMinutes)
	if err != nil {
		return err
	}
	s.WindowDays, s.WindowStart = w.DaysString(), w.StartString()
	if s.PinnedVersion = strings.TrimSpace(s.PinnedVersion); s.PinnedVersion != "" {
		if _, err := patch.ParseVersion(s.PinnedVersion); err != nil {
			return fmt.Errorf("sabitlenen sürüm: %v", err)
		}
	}
	if len(s.SkippedVersions) > 50 {
		return fmt.Errorf("en çok 50 sürüm atlanabilir")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, v := range s.SkippedVersions {
		v = strings.TrimSpace(v)
		if _, err := patch.ParseVersion(v); err != nil {
			return fmt.Errorf("atlanan sürüm: %v", err)
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	s.SkippedVersions = out
	if s.ProxyURL = strings.TrimSpace(s.ProxyURL); s.ProxyURL != "" {
		pu, err := updatechannel.ValidateProxyURL(s.ProxyURL)
		if err != nil {
			return err
		}
		s.ProxyURL = pu.String()
	}
	if len(s.ProxyUsername) > 128 || strings.ContainsAny(s.ProxyUsername, ":\r\n") {
		return fmt.Errorf("vekil kullanıcı adı geçersiz")
	}
	if len(s.CAPEM) > 64<<10 {
		return fmt.Errorf("kök sertifika metni 64 KiB'tan büyük olamaz")
	}
	if _, err := updatechannel.ParseCAPEM(s.CAPEM); err != nil {
		return err
	}
	s.CAPEM = strings.TrimSpace(s.CAPEM)
	return nil
}

// ---- update service HTTP client ----

func logChannel(format string, a ...any) { log.Printf("[update-channel] "+format, a...) }

// evalHealthUpdate holds the alarm conditions of the automatic update (health_update): a failed automatic apply (high), a channel check that has been failing for a long time (medium)
// and a pending version while the policy is notify/download (low). If the capability is off or there is no controller on this node (the channel state is still in the shared PostgreSQL) it produces
// nothing.
func evalHealthUpdate(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	a := e.asr()
	if a == nil || a.channel == nil || a.channel.store == nil || !a.channel.entitled() {
		return stateful(nil), nil
	}
	s, st, err := a.channel.store.Load(ctx)
	if err != nil {
		return evalResult{}, err
	}
	if s.Policy == channelPolicyOff {
		return stateful(nil), nil
	}
	var ms []Match
	for v, msg := range st.Failures {
		if patch.CompareVersions(v, st.Installed) <= 0 || containsStr(s.SkippedVersions, v) {
			continue
		}
		left := channelMaxAttempts - st.Attempts[v]
		ms = append(ms, Match{Fingerprint: "update|failed|" + v, Severity: "high", Count: 1,
			Title: "Otomatik güncelleme başarısız: " + v, TitleEN: "Automatic update failed: " + v,
			Summary:   fmt.Sprintf("%s sürümüne otomatik güncelleme başarısız oldu ve sistem önceki sürüme (%s) döndü. Kalan otomatik deneme: %d. Hata: %s", v, st.Installed, max(left, 0), trunc(msg, 300)),
			SummaryEN: fmt.Sprintf("The automatic update to %s failed and the system returned to the previous version (%s). Automatic attempts left: %d. Error: %s", v, st.Installed, max(left, 0), trunc(msg, 300)),
			Evidence:  map[string]any{"version": v, "installed": st.Installed, "attempts": st.Attempts[v], "error": trunc(msg, 500)}})
	}
	staleDays := pInt(ec.Rule.Params, "stale_days", 3)
	if !st.LastCheckOK && st.FirstFailureAt != nil && time.Since(*st.FirstFailureAt) >= time.Duration(staleDays)*24*time.Hour {
		ms = append(ms, Match{Fingerprint: "update|channel", Severity: "medium", Count: 1,
			Title: "Güncelleme kanalı denetlenemiyor", TitleEN: "Update channel cannot be checked",
			Summary:   fmt.Sprintf("Güncelleme kanalı (%s) %d gündür başarıyla denetlenemedi: %s", s.BaseURL, staleDays, trunc(st.LastError, 300)),
			SummaryEN: fmt.Sprintf("The update channel (%s) has not been checked successfully for %d days: %s", s.BaseURL, staleDays, trunc(st.LastError, 300)),
			Evidence:  map[string]any{"base_url": s.BaseURL, "error_code": st.LastErrorCode, "error": trunc(st.LastError, 500)}})
	}
	if pBool(ec.Rule.Params, "notify_available", true) && st.Available != nil && (s.Policy == channelPolicyNotify || s.Policy == channelPolicyDownload) {
		v := st.Available.Version
		ms = append(ms, Match{Fingerprint: "update|available|" + v, Severity: "low", Count: 1,
			Title: "Yeni QubeSight sürümü: " + v, TitleEN: "New QubeSight version: " + v,
			Summary:   fmt.Sprintf("%s sürümü kurulabilir (kurulu: %s). Sistem ve Küme → Güncelleme ekranından uygulayın.", v, st.Installed),
			SummaryEN: fmt.Sprintf("Version %s can be installed (installed: %s). Apply it from System & Cluster → Update.", v, st.Installed),
			Evidence:  map[string]any{"version": v, "installed": st.Installed, "policy": s.Policy}})
	}
	return stateful(ms), nil
}
