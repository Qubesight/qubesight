// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

var coldReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAuditor}

func (a *Assurance) registerColdTierRoutes(mux *http.ServeMux, cap func(capabilities.CapabilityID, http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/v1/assurance/coldtier/config", cap(capabilities.CapAuditLogs, a.handleColdConfigGet))
	mux.HandleFunc("PUT /api/v1/assurance/coldtier/config", cap(capabilities.CapAuditLogs, a.handleColdConfigPut))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/test", cap(capabilities.CapAuditLogs, a.handleColdTest))
	mux.HandleFunc("GET /api/v1/assurance/coldtier/status", cap(capabilities.CapAuditLogs, a.handleColdStatus))
	mux.HandleFunc("GET /api/v1/assurance/coldtier/blocks", cap(capabilities.CapAuditLogs, a.handleColdBlocks))
	mux.HandleFunc("GET /api/v1/assurance/coldtier/violations", cap(capabilities.CapAuditLogs, a.handleColdViolations))
	mux.HandleFunc("GET /api/v1/assurance/coldtier/late", cap(capabilities.CapAuditLogs, a.handleColdLateList))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/late/complete", cap(capabilities.CapAuditLogs, a.handleColdLateComplete))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/late/accept", cap(capabilities.CapAuditLogs, a.handleColdLateAccept))
	mux.HandleFunc("GET /api/v1/assurance/coldtier/late/exceptions/{id}/rows", cap(capabilities.CapAuditLogs, a.handleColdQuarantineDownload))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/late/exceptions/{id}/withdraw", cap(capabilities.CapAuditLogs, a.handleColdExceptionWithdraw))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/verify", cap(capabilities.CapAuditLogs, a.handleColdVerify))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/revert-enrichment", cap(capabilities.CapAuditLogs, a.handleColdRevertEnrichment))
	mux.HandleFunc("GET /api/v1/assurance/coldtier/store-events", cap(capabilities.CapAuditLogs, a.handleColdStoreEvents))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/store-events/{id}/ack", cap(capabilities.CapAuditLogs, a.handleColdStoreEventAck))
	a.registerColdVaultRoutes(mux, cap) // external WORM vault server (Enterprise, immutable_vault): coldtier_vault_ee.go
	mux.HandleFunc("POST /api/v1/assurance/coldtier/rehydrate", cap(capabilities.CapAuditLogs, a.handleColdRehydrateStart))
	mux.HandleFunc("GET /api/v1/assurance/coldtier/rehydrate", cap(capabilities.CapAuditLogs, a.handleColdRehydrateGet))
	a.registerColdMissingRoutes(mux, cap)
	a.registerColdSummaryRoute(mux, cap)
}

// externalAllowed: is the locked store on a separate server (Enterprise immutable_vault) licensed.
func (a *Assurance) externalAllowed() bool {
	return a.capReg != nil && a.capReg.IsEnabled(capabilities.CapImmutableVault)
}

// haClusterAllowed: is the cluster (Enterprise ha_cluster) licensed. The archive on the witness depends only on this.
func (a *Assurance) haClusterAllowed() bool {
	return a.capReg != nil && a.capReg.IsEnabled(capabilities.CapHACluster)
}

func coldView(c coldtier.Config, fromInstall, external bool) ColdTierConfigView {
	return ColdTierConfigView{Mode: c.Mode, HotDays: c.HotDays, HotMode: c.HotMode, HotDiskPercent: c.HotDiskPercent, ColdYears: c.ColdYears, Endpoint: c.Endpoint, Secure: c.Secure, Bucket: c.Bucket, AccessKey: c.AccessKey,
		SecretSet: c.SecretKey != "" || c.SecretEnc != "", Auth: c.Auth, LockMode: c.ObjectLockMode(), LiveFinalizeHours: c.LiveFinalizeHours, Placement: c.Placement, CAPEM: c.CAPEM, ConfiguredAt: c.ConfiguredAt, ConfiguredBy: c.ConfiguredBy,
		ExternalAllowed: external, FromInstall: fromInstall}
}

func (a *Assurance) handleColdConfigGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	c, fromInstall, err := a.ColdTier.Config(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, coldView(c, fromInstall, a.externalAllowed()))
}

func (a *Assurance) handleColdConfigPut(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in ColdTierConfigInput
	if !decodeJSONSettings(w, r, &in, "mode") {
		return
	}
	c, err := a.ColdTier.SaveConfig(r.Context(), in, u.Username, a.externalAllowed())
	a.invalidateCold()
	if err != nil {
		a.auditReq(r, AuditCatIntegrity, "cold_tier_config_failed", "failure", "cold_tier", in.Bucket, map[string]any{"error": err.Error(), "mode": in.Mode})
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, coldView(c, false, a.externalAllowed()))
}

func (a *Assurance) handleColdTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	var in ColdTierConfigInput
	if !decodeJSON(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, a.ColdTier.Test(ctx, in))
}

func (a *Assurance) handleColdStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	st, err := a.coldStatus(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *Assurance) handleColdBlocks(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	q := r.URL.Query()
	from, _ := time.Parse(time.RFC3339, q.Get("from"))
	to, _ := time.Parse(time.RFC3339, q.Get("to"))
	bl, err := a.ColdTier.Blocks(r.Context(), from, to, q.Get("status"), queryInt(r, "limit", 200))
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"blocks": bl})
}

func (a *Assurance) handleColdViolations(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	v, err := a.ColdTier.Violations(r.Context(), queryInt(r, "limit", 100))
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"violations": v})
}

func (a *Assurance) handleColdVerify(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in struct {
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	}
	_ = decodeJSONOptional(r, &in)
	cfg, _, err := a.ColdTier.Config(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if !cfg.Enabled() {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("kilitli depo devre dışı", "the locked store is disabled"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	run, err := a.ColdTier.Verify(ctx, cfg, "manual", u.Username, in.From, in.To)
	a.invalidateCold()
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatIntegrity, "cold_verify_requested", "success", "cold_tier", cfg.Bucket, map[string]any{"blocks": run.Blocks, "violations": run.Violations})
	writeJSON(w, http.StatusOK, run)
}

// The test tries the setting without saving it: access to the store, the locked bucket (creates it if absent), that deletion is refused, and that ClickHouse can write to and read from the store.
func (s *ColdTierService) Test(ctx context.Context, in ColdTierConfigInput) ColdTierTestResult {
	var res ColdTierTestResult
	cur, _, _ := s.Config(ctx)
	c := coldtier.Config{Mode: in.Mode, HotDays: in.HotDays, ColdYears: in.ColdYears, Endpoint: in.Endpoint, Secure: in.Secure, Bucket: in.Bucket, AccessKey: in.AccessKey,
		SecretKey: in.SecretKey, LiveFinalizeHours: in.LiveFinalizeHours, Auth: in.Auth, LockMode: in.LockMode}.Normalize()
	c = keepCloudAuth(c, cur)
	c = applyTransportInput(c, cur, in)
	if c.SecretKey == "" && c.Endpoint == cur.Endpoint && c.AccessKey == cur.AccessKey {
		c.SecretKey = cur.SecretKey
	}
	if c.Mode == coldtier.ModeOff {
		c.Mode = coldtier.ModeLocal // for testing only
	}
	defer func() {
		if res.Error != "" && res.ErrorEN == "" {
			res.ErrorEN = coldTextEN(res.Error)
		}
	}()
	if err := c.Validate(); err != nil {
		res.Error = err.Error()
		return res
	}
	st, err := coldtier.Open(c)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	// First a short health probe (2 s, with TLS verification): if it is unreachable/the certificate does not match the reason is said immediately and clearly; the certificate expiry is read from here.
	hctx, hcancel := coldtier.ProbeCtx(ctx)
	h := st.Health(hctx)
	hcancel()
	res.CertSHA256 = h.CertSHA256
	if dl := h.CertDaysLeft(s.now()); dl >= 0 {
		res.CertDaysLeft, res.CertExpiring = dl, dl < coldtier.CertWarnDays
	}
	if !h.ServerDate.IsZero() {
		if d := time.Since(h.ServerDate); d >= time.Second || d <= -time.Second {
			if d < 0 {
				d = -d
			}
			res.ClockSkewSec = int(d.Seconds())
		}
	}
	if !h.OK {
		why, whyEN := reachReasonText(h.Reason)
		res.Error = "depoya ulaşılamıyor (" + c.Endpoint + "): " + why + " " + trunc(h.Detail, 200)
		res.ErrorEN = "the store is unreachable (" + c.Endpoint + "): " + whyEN + " " + trunc(h.Detail, 200)
		return res
	}
	li, err := st.Ensure(ctx)
	if err != nil {
		res.Reachable = li.Exists || !isUnreachable(err)
		res.Error = err.Error()
		return res
	}
	s.noteBucketEnsured(ctx, c.Endpoint, c.Bucket)
	res.Reachable, res.BucketReady, res.LockMode, res.LockYears, res.LockDays = true, li.LockEnabled, li.Mode, c.ColdYears, li.TotalDays()
	if _, err := st.ProbeImmutable(ctx, s.now()); err != nil {
		res.Error = err.Error()
		return res
	}
	res.DeleteDenied = true
	if s.chReady() {
		if err := s.clickHouseProbe(ctx, st); err != nil {
			res.Error = "ClickHouse depoya erişemedi: " + err.Error()
			return res
		}
		res.ClickHouse = true
	}
	res.OK = res.Reachable && res.BucketReady && res.DeleteDenied && res.ClickHouse
	return res
}

func isUnreachable(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	for _, k := range []string{"connection refused", "no such host", "timeout", "erişilemedi"} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

// clickHouseProbe tests that ClickHouse can write Parquet to the store and read it (the test file stays for the duration of the lock).
func (s *ColdTierService) clickHouseProbe(ctx context.Context, st *coldtier.Store) error {
	// The probed store is often DIFFERENT from the configured one (migration: a candidate target): the configured store's gate must not block it.
	ctx = chmem.WithoutArchiveGate(ctx)
	key := "probes/v1/clickhouse-" + s.now().UTC().Format("20060102T150405") + ".parquet"
	conn := s.a.GM.Repo.Conn
	if err := conn.Exec(ctx, "INSERT INTO FUNCTION "+s3FuncFor(st, key, "x UInt8")+" SELECT 1 SETTINGS s3_truncate_on_insert = 1"); err != nil {
		return err
	}
	var n uint64
	return conn.QueryRow(ctx, "SELECT count() FROM "+s3FuncFor(st, key, "x UInt8")).Scan(&n)
}

// ColdStoreEvent is an intervention seen in the locked store (hiding, overwriting, a changed block).
type ColdStoreEvent struct {
	ID             int64      `json:"id"`
	At             time.Time  `json:"at"`
	Key            string     `json:"key"`
	Kind           string     `json:"kind"`
	Detail         string     `json:"detail"`
	DetailEN       string     `json:"detail_en,omitempty"` // the English of the detail (derived when reading; empty if unknown)
	Healed         bool       `json:"healed"`
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
	AcknowledgedBy string     `json:"acknowledged_by,omitempty"`
	AckNote        string     `json:"ack_note,omitempty"`
}

// handleColdStoreEvents returns the intervention events of the last 30 days (reviewed ones included).
func (a *Assurance) handleColdStoreEvents(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	db := a.pg()
	if db == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	rows, err := db.QueryContext(r.Context(), `SELECT id, at, object_key, kind, detail, healed, acknowledged_at, acknowledged_by, ack_note
		FROM cold_store_events WHERE at > NOW() - interval '30 days' ORDER BY at DESC LIMIT 200`)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	out := []ColdStoreEvent{}
	for rows.Next() {
		var e ColdStoreEvent
		if err := rows.Scan(&e.ID, &e.At, &e.Key, &e.Kind, &e.Detail, &e.Healed, &e.AcknowledgedAt, &e.AcknowledgedBy, &e.AckNote); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		e.DetailEN = coldTextEN(e.Detail)
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// handleColdStoreEventAck marks the event as "reviewed" (administrator only; a note is mandatory). The alarm closes, the record and audit trail stay.
func (a *Assurance) handleColdStoreEventAck(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz olay", "invalid event"))
		return
	}
	var in struct {
		Note string `json:"note"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	note := strings.TrimSpace(in.Note)
	if note == "" || len([]rune(note)) > 500 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("inceleme notu gerekli (en çok 500 karakter): ne bulundu, kim yaptı", "a review note is required (at most 500 characters): what was found, who did it"))
		return
	}
	db := a.pg()
	if db == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	var key, kind string
	err = db.QueryRowContext(r.Context(), `UPDATE cold_store_events SET acknowledged_at = NOW(), acknowledged_by = $2, ack_note = $3
		WHERE id = $1 AND acknowledged_at IS NULL RETURNING object_key, kind`, id, u.Username, note).Scan(&key, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSONErrorLoc(w, http.StatusNotFound, L("olay yok ya da zaten incelenmiş", "no such event or it has already been reviewed"))
		return
	}
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatIntegrity, "cold_store_event_acknowledged", "success", "cold_store_event", strconv.FormatInt(id, 10),
		map[string]any{"key": key, "kind": kind, "note": note})
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "acknowledged_by": u.Username})
}

// handleColdRevertEnrichment reverts the rows rewritten by a faulty client enrichment (administrator only). apply=false (default)
// only counts what would be done, day by day; apply=true restores the originals from the locked copy, writes the copies to the recorded revert list and removes them.
func (a *Assurance) handleColdRevertEnrichment(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in struct {
		Apply bool `json:"apply"`
	}
	_ = decodeJSONOptional(r, &in)
	cfg, _, err := a.ColdTier.Config(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if !cfg.Enabled() {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("kilitli depo devre dışı", "the locked store is disabled"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	rep, err := a.ColdTier.RevertRekeyedEnrichment(ctx, cfg, in.Apply, u.Username)
	a.invalidateCold()
	if err != nil {
		a.auditReq(r, AuditCatIntegrity, "cold_revert_enrichment", "failure", "cold_tier", cfg.Bucket, map[string]any{"apply": in.Apply, "error": err.Error()})
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatIntegrity, "cold_revert_enrichment", "success", "cold_tier", cfg.Bucket, map[string]any{"apply": in.Apply, "days": len(rep.Days), "restored_rows": rep.Rows, "withdrawn_rows": rep.Removed})
	writeJSON(w, http.StatusOK, rep)
}
