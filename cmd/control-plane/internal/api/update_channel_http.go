// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/buildinfo"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/updateauth"
	"github.com/qubesight/control-plane/internal/updatechannel"
)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// updaterHTTP is the real implementation of channelUpdater over the update service (UPDATER_URL, UPDATER_API_TOKEN).
type updaterHTTP struct{ p *patchAdmin }

func (h updaterHTTP) call(ctx context.Context, method, path string, body []byte, hdr map[string]string, out any) (int, error) {
	var rd *bytes.Reader
	n := int64(-1)
	if body != nil {
		rd, n = bytes.NewReader(body), int64(len(body))
	}
	var status int
	var data []byte
	var err error
	if rd != nil {
		status, data, err = h.p.do(ctx, method, path, rd, n, hdr)
	} else {
		status, data, err = h.p.do(ctx, method, path, nil, -1, hdr)
	}
	if err != nil {
		return 0, err
	}
	if status >= 300 {
		var e updaterError
		_ = json.Unmarshal(data, &e)
		if e.Code == "" {
			e.Code = "http_" + strconv.Itoa(status)
		}
		return status, &updatechannel.Error{Code: e.Code, Msg: strings.TrimSpace(e.Code + ": " + e.Message)}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return status, fmt.Errorf("güncelleme servisi yanıtı okunamadı: %w", err)
		}
	}
	return status, nil
}

func (h updaterHTTP) Installed(ctx context.Context) (string, bool, error) {
	var st struct {
		InstalledVersion string `json:"installed_version"`
		CurrentRun       *struct {
			State string `json:"state"`
		} `json:"current_run"`
	}
	if _, err := h.call(ctx, http.MethodGet, "/v1/state", nil, nil, &st); err != nil {
		return "", false, err
	}
	return st.InstalledVersion, st.CurrentRun != nil, nil
}

func (h updaterHTTP) VerifyChannel(ctx context.Context, raw, sig []byte) (string, error) {
	body, _ := json.Marshal(map[string][]byte{"manifest": raw, "signature": sig})
	var out struct {
		KeyID string `json:"key_id"`
	}
	status, err := h.call(ctx, http.MethodPost, "/v1/channel/verify", body, nil, &out)
	if status == http.StatusNotFound {
		return "", &updatechannel.Error{Code: "updater_outdated", Msg: "güncelleme servisi kanal doğrulamasını bilmiyor: güncelleme servisini de içeren bir yamayı bir kez elle uygulayın"}
	}
	return out.KeyID, err
}

type updaterPatchRecord struct {
	ID           string `json:"id"`
	Compatible   bool   `json:"compatible"`
	CompatError  string `json:"compat_error"`
	Applied      bool   `json:"applied"`
	Verification struct {
		PackageSHA256 string `json:"package_sha256"`
		Manifest      struct {
			Version string `json:"version"`
		} `json:"manifest"`
	} `json:"verification"`
}

func (h updaterHTTP) StagedBySHA(ctx context.Context, sum string) (string, string, bool, error) {
	var recs []updaterPatchRecord
	if _, err := h.call(ctx, http.MethodGet, "/v1/patches", nil, nil, &recs); err != nil {
		return "", "", false, err
	}
	for _, r := range recs {
		if strings.EqualFold(r.Verification.PackageSHA256, sum) && r.Compatible {
			return r.ID, r.Verification.Manifest.Version, true, nil
		}
	}
	return "", "", false, nil
}

func (h updaterHTTP) UploadLimits(ctx context.Context) (int64, int64, error) {
	var out struct {
		Limits struct {
			HeadBytes     int64 `json:"head_bytes"`
			ChunkMaxBytes int64 `json:"chunk_max_bytes"`
		} `json:"limits"`
	}
	status, err := h.call(ctx, http.MethodGet, "/v1/uploads", nil, nil, &out)
	if status == http.StatusNotFound {
		return 0, 0, &updatechannel.Error{Code: "updater_outdated", Msg: "güncelleme servisinde parçalı yükleme yok (2.0.4 öncesi)"}
	}
	return out.Limits.HeadBytes, out.Limits.ChunkMaxBytes, err
}

type updaterUploadView struct {
	ID       string `json:"id"`
	Received int64  `json:"received"`
}

func (h updaterHTTP) CreateUpload(ctx context.Context, filename string, size int64, head, expected string) (string, int64, error) {
	body, _ := json.Marshal(map[string]any{"filename": filename, "size": size, "head_sha256": head, "expected_sha256": expected, "operator": channelOperator})
	var out struct {
		Upload updaterUploadView `json:"upload"`
	}
	if _, err := h.call(ctx, http.MethodPost, "/v1/uploads", body, nil, &out); err != nil {
		return "", 0, err
	}
	return out.Upload.ID, out.Upload.Received, nil
}

func (h updaterHTTP) UploadReceived(ctx context.Context, id string) (int64, error) {
	var out struct {
		Upload updaterUploadView `json:"upload"`
	}
	_, err := h.call(ctx, http.MethodGet, "/v1/uploads/"+url.PathEscape(id), nil, nil, &out)
	return out.Upload.Received, err
}

func (h updaterHTTP) PutChunk(ctx context.Context, id string, offset int64, data []byte) (int64, error) {
	var out struct {
		Upload updaterUploadView `json:"upload"`
	}
	_, err := h.call(ctx, http.MethodPut, "/v1/uploads/"+url.PathEscape(id)+"?offset="+strconv.FormatInt(offset, 10), data,
		map[string]string{"Content-Type": "application/octet-stream", "X-Chunk-SHA256": sha256Hex(data)}, &out)
	return out.Upload.Received, err
}

func (h updaterHTTP) Complete(ctx context.Context, id string) (string, string, string, bool, string, error) {
	body, _ := json.Marshal(map[string]string{"operator": channelOperator})
	var out struct {
		Patch updaterPatchRecord `json:"patch"`
	}
	if _, err := h.call(ctx, http.MethodPost, "/v1/uploads/"+url.PathEscape(id)+"/complete", body, nil, &out); err != nil {
		return "", "", "", false, "", err
	}
	p := out.Patch
	return p.ID, p.Verification.Manifest.Version, p.Verification.PackageSHA256, p.Compatible, p.CompatError, nil
}

func (h updaterHTTP) MarkSourceSwitch(ctx context.Context, id string) (int, error) {
	var out struct {
		Verification struct {
			Manifest struct {
				Schema struct {
					Target int `json:"target"`
				} `json:"schema"`
			} `json:"manifest"`
		} `json:"verification"`
	}
	if _, err := h.call(ctx, http.MethodPost, "/v1/patches/"+url.PathEscape(id)+"/source-switch", []byte("{}"), nil, &out); err != nil {
		return 0, err
	}
	return out.Verification.Manifest.Schema.Target, nil
}

func (h updaterHTTP) DeletePatch(ctx context.Context, id string) error {
	_, err := h.call(ctx, http.MethodDelete, "/v1/patches/"+url.PathEscape(id), nil, nil, nil)
	return err
}

func (h updaterHTTP) StartRun(ctx context.Context, patchID string) (string, error) {
	body, _ := json.Marshal(map[string]string{"patch_id": patchID, "operator": channelOperator})
	var out struct {
		ID string `json:"id"`
	}
	_, err := h.call(ctx, http.MethodPost, "/v1/runs", body, nil, &out)
	var ue *updatechannel.Error
	if errors.As(err, &ue) && ue.Code == "busy" {
		return "", errChannelBusy
	}
	return out.ID, err
}

func (h updaterHTTP) Run(ctx context.Context, runID string) (string, string, error) {
	var out struct {
		Run struct {
			State string `json:"state"`
			Error string `json:"error"`
		} `json:"run"`
	}
	_, err := h.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(runID), nil, nil, &out)
	return out.Run.State, out.Run.Error, err
}

func (h updaterHTTP) FindRun(ctx context.Context, patchID string) (string, error) {
	var hist []struct {
		RunID   string `json:"run_id"`
		PatchID string `json:"patch_id"`
	}
	var st struct {
		CurrentRun *struct {
			ID      string `json:"id"`
			PatchID string `json:"patch_id"`
		} `json:"current_run"`
	}
	if _, err := h.call(ctx, http.MethodGet, "/v1/state", nil, nil, &st); err == nil && st.CurrentRun != nil && st.CurrentRun.PatchID == patchID {
		return st.CurrentRun.ID, nil
	}
	if _, err := h.call(ctx, http.MethodGet, "/v1/history", nil, nil, &hist); err != nil {
		return "", err
	}
	for _, e := range hist {
		if e.PatchID == patchID {
			return e.RunID, nil
		}
	}
	return "", nil
}

// ---- administrator API ----

// SetUpdateLicenseProof supplies the licence proof for the download authorisation of the automatic update (main.go, once the licence manager is set up) and
// starts the controller if the update service is on this node.
func (a *Assurance) StartUpdateChannel(ctx context.Context, proof func(context.Context) (updateauth.Proof, error)) {
	if a.channel == nil {
		return
	}
	a.channel.proof = proof
	if a.channelRun {
		a.channel.Start(ctx)
	}
}

func (a *Assurance) registerChannelRoutes(mux *http.ServeMux, p *patchAdmin, admin func(http.HandlerFunc) http.Handler) {
	var upd channelUpdater
	if p.base != "" {
		upd = updaterHTTP{p: p}
	}
	a.channel = a.newUpdateChannel(upd)
	a.channelRun = p.base != ""
	mux.Handle("GET /api/v1/admin/patches/channel", admin(a.handleChannelGet))
	mux.Handle("PUT /api/v1/admin/patches/channel", admin(a.handleChannelPut))
	mux.Handle("POST /api/v1/admin/patches/channel/check", admin(a.handleChannelCheck))
	mux.Handle("POST /api/v1/admin/patches/channel/official", admin(a.handleChannelOfficial))
	mux.Handle("POST /api/v1/admin/patches/{id}/source-switch", admin(a.handleStagedSourceSwitch))
	mux.Handle("GET /api/v1/system/build", http.HandlerFunc(a.handleSystemBuild))
}

func (a *Assurance) handleChannelGet(w http.ResponseWriter, r *http.Request) {
	u := a.channel
	if u.store == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("PostgreSQL bağlantısı yok", "no PostgreSQL connection"))
		return
	}
	s, st, err := u.store.Load(r.Context())
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kanal ayarları okunamadı: ", "channel settings could not be read: ", err))
		return
	}
	// So that right after a manual installation the screen does not show the old candidate and the installed version does not stay stale: the controller round (<=30 s) fixes the state permanently,
	// and the response is corrected right now. The installed version is read from the running version (update service), independent of whether there is a candidate (2.0.130: after a manual patch
	// "Installed version 2.0.128" stayed until the next check).
	if u.upd != nil && st.Apply.State != "starting" && st.Apply.State != "running" {
		ictx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		if installed, active, err := u.upd.Installed(ictx); err == nil && !active {
			if !dropSupersededAvailable(&st, installed) {
				if _, perr := patch.ParseVersion(installed); perr == nil && installed != "" {
					st.Installed = installed
				}
			}
		}
		cancel()
	}
	evs, _ := u.store.Events(r.Context(), 30)
	if evs == nil {
		evs = []ChannelEvent{}
	}
	now := u.now()
	var nextWindow *time.Time
	if s.Policy == channelPolicyAuto {
		n := s.window().Next(now.In(time.Local))
		nextWindow = &n
	}
	zone, _ := now.In(time.Local).Zone()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"enterprise":      u.entitled(), // old name (2.0.139 UI): whether the capability is on; true in Community too since 2.0.140
		"enabled":         u.entitled(),
		"licensed":        capabilities.Licensed(),
		"active":          u.upd != nil,
		"settings":        s,
		"state":           st,
		"events":          evs,
		"now":             now.UTC(),
		"timezone":        systemTimeZoneName(), // time.Local.String() says only "Local" when TZ is unset
		"timezone_abbrev": zone,
		"next_window_at":  nextWindow,
		"max_attempts":    channelMaxAttempts,
		"environment": map[string]string{"arch": u.env(r.Context(), st.Installed).Arch, "deployment": u.deployment(r.Context()),
			"edition": u.env(r.Context(), st.Installed).Edition},
		"defaults": map[string]any{"base_url": updatechannel.DefaultBaseURL, "channel": updatechannel.DefaultChannel},
	})
}

type channelSettingsInput struct {
	ChannelSettings
	ProxyPassword      *string `json:"proxy_password"`
	ClearProxyPassword bool    `json:"clear_proxy_password"`
}

func (a *Assurance) handleChannelPut(w http.ResponseWriter, r *http.Request) {
	u := a.channel
	if !u.entitled() {
		a.auditReq(r, AuditCatSystem, "update_channel_settings", "denied", "update_channel", "", map[string]any{"reason": "capability_disabled"})
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "capability_disabled", "message": "Otomatik güncelleme bu kurulumda kapalı", "message_en": "Automatic updates are switched off on this installation"})
		return
	}
	if u.store == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("PostgreSQL bağlantısı yok", "no PostgreSQL connection"))
		return
	}
	var in channelSettingsInput
	if !decodeJSON(w, r, &in) {
		return
	}
	prev, _, err := u.store.Load(r.Context())
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kanal ayarları okunamadı: ", "channel settings could not be read: ", err))
		return
	}
	s := in.ChannelSettings
	if s.SkippedVersions == nil {
		s.SkippedVersions = []string{}
	}
	if err := validateChannelSettings(&s); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid", "message": err.Error()})
		return
	}
	var pw *string
	switch {
	case in.ClearProxyPassword:
		empty := ""
		pw = &empty
	case in.ProxyPassword != nil && *in.ProxyPassword != "":
		if len(*in.ProxyPassword) > 256 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid", "message": "vekil parolası çok uzun", "message_en": "the proxy password is too long"})
			return
		}
		enc, err := secrets.Encrypt(*in.ProxyPassword)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("parola şifrelenemedi: ", "password could not be encrypted: ", err))
			return
		}
		pw = &enc
	}
	s.UpdatedBy = operatorOf(r)
	if err := u.store.SaveSettings(r.Context(), s, pw); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kanal ayarları kaydedilemedi: ", "channel settings could not be saved: ", err))
		return
	}
	changes := channelSettingsDiff(prev, s, pw != nil)
	a.auditReq(r, AuditCatSystem, "update_channel_settings", "success", "update_channel", "", map[string]any{"changes": changes, "policy": s.Policy})
	if len(changes) > 0 {
		u.event(r.Context(), "settings", "", "info", "Ayarlar değişti: "+strings.Join(changes, ", "), "Settings changed: "+strings.Join(changes, ", "), operatorOf(r))
	}
	// If the channel or address changed it is checked immediately.
	if prev.BaseURL != s.BaseURL || prev.Channel != s.Channel || prev.Policy != s.Policy || prev.PinnedVersion != s.PinnedVersion ||
		strings.Join(prev.SkippedVersions, ",") != strings.Join(s.SkippedVersions, ",") || prev.ProxyURL != s.ProxyURL || prev.CAPEM != s.CAPEM {
		a.requestChannelCheck(r.Context())
	}
	a.handleChannelGet(w, r)
}

func channelSettingsDiff(a, b ChannelSettings, pw bool) []string {
	var out []string
	add := func(name string, x, y any) {
		if fmt.Sprint(x) != fmt.Sprint(y) {
			out = append(out, fmt.Sprintf("%s: %v → %v", name, x, y))
		}
	}
	add("policy", a.Policy, b.Policy)
	add("base_url", a.BaseURL, b.BaseURL)
	add("channel", a.Channel, b.Channel)
	add("check_interval_minutes", a.CheckIntervalMinutes, b.CheckIntervalMinutes)
	add("window_days", a.WindowDays, b.WindowDays)
	add("window_start", a.WindowStart, b.WindowStart)
	add("window_minutes", a.WindowMinutes, b.WindowMinutes)
	add("pinned_version", a.PinnedVersion, b.PinnedVersion)
	add("skipped_versions", a.SkippedVersions, b.SkippedVersions)
	add("proxy_url", a.ProxyURL, b.ProxyURL)
	add("proxy_username", a.ProxyUsername, b.ProxyUsername)
	if a.CAPEM != b.CAPEM {
		out = append(out, "ca_pem")
	}
	if pw {
		out = append(out, "proxy_password")
	}
	return out
}

func (a *Assurance) requestChannelCheck(ctx context.Context) {
	u := a.channel
	if u == nil || u.store == nil {
		return
	}
	_, st, err := u.store.Load(ctx)
	if err == nil {
		st.CheckRequested = true
		_ = u.store.SaveState(ctx, st)
	}
	u.wake()
}

func (a *Assurance) handleChannelCheck(w http.ResponseWriter, r *http.Request) {
	u := a.channel
	if !u.entitled() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "capability_disabled", "message": "Otomatik güncelleme bu kurulumda kapalı", "message_en": "Automatic updates are switched off on this installation"})
		return
	}
	if u.upd == nil {
		writeJSON(w, http.StatusServiceUnavailable, updaterError{Code: "updater_not_configured", Message: "bu kurulumda güncelleme servisi yok / this installation has no update service"})
		return
	}
	a.requestChannelCheck(r.Context())
	a.auditReq(r, AuditCatSystem, "update_channel_check", "success", "update_channel", "", nil)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "check_requested"})
}

// handleSystemBuild: GET /api/v1/system/build, which build this is (internal/buildinfo) and whether the switch to the official build is offered.
func (a *Assurance) handleSystemBuild(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin, auth.RoleAccessManager, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor, auth.RoleOperator, auth.RoleViewer); !ok {
		return
	}
	official, avail, reason := buildinfo.Official(), false, ""
	if u := a.channel; u != nil && u.official != nil {
		official = u.official()
		switch {
		case official:
			reason = "official_build"
		case u.upd == nil:
			reason = "no_updater"
		default:
			avail = true
		}
	}
	typ := "source"
	if official {
		typ = "official"
	}
	writeJSON(w, http.StatusOK, map[string]any{"type": typ, "version": BuildVersion, "official": official, "switch": map[string]any{"available": avail, "reason": reason}})
}

// handleChannelOfficial: POST /api/v1/admin/patches/channel/official {"confirm":true}: replaces a SOURCE build by the official package of the same or a
// newer version through the normal update path (signature, backup, schema step, rollback). Progress: state.switch of GET .../channel.
func (a *Assurance) handleChannelOfficial(w http.ResponseWriter, r *http.Request) {
	u := a.channel
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in)
	if !in.Confirm {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("onay gerekli: yerel kod değişiklikleri resmi derlemeyle değiştirilir", "confirmation required: local code changes are replaced by the official build"))
		return
	}
	if u == nil || u.official == nil || u.store == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "updater_not_configured", "message": "güncelleme servisi yok", "message_en": "this installation has no update service"})
		return
	}
	if u.official() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "already_official", "message": "bu kurulum zaten resmi derleme", "message_en": "this installation already runs the official build"})
		return
	}
	if u.upd == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "updater_not_configured", "message": "bu kurulumda güncelleme servisi yok", "message_en": "this installation has no update service"})
		return
	}
	u.mu.Lock()
	_, st, err := u.store.Load(r.Context())
	if err != nil {
		u.mu.Unlock()
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		return
	}
	if switchActive(&st) || st.Apply.State == "starting" || st.Apply.State == "running" {
		u.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "busy", "message": "bir güncelleme ya da geçiş sürüyor", "message_en": "an update or a switch is already running"})
		return
	}
	st.Switch = &channelSwitch{RequestedAt: u.now().UTC(), State: "checking"}
	st.CheckRequested = true
	st.Download.RetryAt = nil
	err = u.store.SaveState(r.Context(), st)
	u.mu.Unlock()
	if err != nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		return
	}
	u.event(r.Context(), "check", "", "info", "Resmi derlemeye geçiş istendi.", "Switch to the official build requested.", "")
	a.auditReq(r, AuditCatSystem, "update_channel_switch", "success", "update_channel", "", map[string]any{"step": "requested"})
	u.wake()
	writeJSON(w, http.StatusAccepted, map[string]any{"state": "checking"})
}

// handleStagedSourceSwitch: POST /api/v1/admin/patches/{id}/source-switch, the offline alternative: the admin uploaded the official package on the
// licence screen (normal upload; it shows as incompatible because it is the installed version) and marks it for the switch. Source builds only; the
// same schema pre-check as the channel path. Afterwards the normal "apply" starts it.
func (a *Assurance) handleStagedSourceSwitch(w http.ResponseWriter, r *http.Request) {
	u := a.channel
	if u == nil || u.official == nil || u.upd == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "updater_not_configured", "message": "bu kurulumda güncelleme servisi yok", "message_en": "this installation has no update service"})
		return
	}
	if u.official() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "already_official", "message": "bu kurulum zaten resmi derleme", "message_en": "this installation already runs the official build"})
		return
	}
	code, tr, en := u.markAndCheckSchema(r.Context(), r.PathValue("id"))
	if code != "" {
		a.auditReq(r, AuditCatSystem, "update_channel_switch", "denied", "update_channel", "", map[string]any{"reason": code, "offline": true})
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": code, "message": tr, "message_en": en})
		return
	}
	a.auditReq(r, AuditCatSystem, "update_channel_switch", "success", "update_channel", r.PathValue("id"), map[string]any{"step": "marked", "offline": true})
	writeJSON(w, http.StatusOK, map[string]string{"status": "marked"})
}
