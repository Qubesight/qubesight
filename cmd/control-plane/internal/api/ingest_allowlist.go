// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/ingestallow"
)

// Source IP allow list of the log ingest endpoints (Data Sources -> Access permission (Syslog/SNMP)). The Vector syslog socket (TCP 5140) and the SNMP trap receiver (UDP 162)
// do no authentication; while the list is "enforce", only events from the addresses in the list are accepted.
//
//   - Vector: the control plane writes the list into the source_gate transform of the Vector configuration (vector.yaml.tmpl). Every control-plane (every node in a cluster)
//     compares the marker in the configuration file with the list in PostgreSQL and regenerates it if they differ (StartIngestAllowlistReconciler); Vector
//     loads the new file with --watch-config.
//   - SNMP: the listener on the worker reads the list from PostgreSQL (every 15 s and immediately with snmp-reload).

// ingestGate is the ingest source gate written into the Vector configuration.
type ingestGate struct {
	Enforce bool
	CIDRs   []string // in CIDR form, sorted (ingestallow.VectorCIDRs)
	Token   string   // internal transport token (64 hex) or empty
	Marker  string   // the marker on the first line of the configuration (ingestallow.Fingerprint)
}

// vectorConfigPath is the Vector configuration file the control plane writes (mounted to ./pipeline/vector in docker-compose).
func vectorConfigPath() string {
	return envOr("VECTOR_CONFIG_PATH", "/etc/qubesight/vector/vector.yaml")
}

// loadIngestGate builds the gate from the setting in PostgreSQL; generates the internal transport token if there is none. If the token cannot be generated, "enforce" is not applied (internal transport
// would be rejected and SNMP events lost): an error is returned and the existing configuration stays in place.
func loadIngestGate(ctx context.Context, dbx *sql.DB) (ingestGate, error) {
	// New installation: if the list was never saved, it starts open to the network the installation wrote (SEC-03).
	if seeded, err := ingestallow.SeedFromEnv(ctx, dbx, os.Getenv); err != nil {
		log.Printf("[ingest-allowlist] could not apply the installation's allow list: %v", err)
	} else if seeded {
		log.Printf("[ingest-allowlist] new installation: the ingest source allow list was started in the open state with %s", os.Getenv(ingestallow.EnvKey))
	}
	s, err := ingestallow.Load(ctx, dbx)
	if err != nil {
		return ingestGate{}, err
	}
	tok, err := ingestallow.EnsureInternalToken(ctx, dbx)
	if err != nil || tok == "" {
		if s.Enforcing() {
			if err == nil {
				err = errors.New("iç iletim belirteci okunamadı")
			}
			return ingestGate{}, fmt.Errorf("izin listesi uygulanamadı: %w", err)
		}
		tok = ""
	}
	g := ingestGate{Enforce: s.Enforcing(), Token: tok, Marker: ingestallow.Fingerprint(s, tok)}
	if g.Enforce {
		g.CIDRs = ingestallow.VectorCIDRs(s.Entries)
	}
	return g, nil
}

// vectorMarkerPrefix is the prefix of the marker on the first line of the configuration (vector.yaml.tmpl).
const vectorMarkerPrefix = "# qs-ingest-allowlist: "

// readVectorMarker reads the marker in the configuration file. exists=false: no file (Vector does not run on this node or the directory is not mounted).
func readVectorMarker(path string) (marker string, exists bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for i := 0; i < 5 && sc.Scan(); i++ {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), vectorMarkerPrefix); ok {
			return strings.TrimSpace(v), true, nil
		}
	}
	return "", true, sc.Err()
}

// vectorMarker is the marker written on the first line of the configuration: a digest of the ingest allow list and a digest of the system policies (parsing, ignore,
// system alert/info rules). In a cluster each node's control-plane syncs its own Vector to these two in PostgreSQL: previously the
// marker carried only the allow list; when a policy changed on one node, the other node's Vector stayed with the old rules, and when the virtual IP failed over
// events were filtered with the old rules. The trailing t= is the digest of the template (vector.yaml.tmpl): the new version's template (e.g. the Kafka TLS setting) enters every
// node's configuration at the first sync after installation; previously it was written only when a policy changed.
// If external ingest TLS is on, " i=<stage>" is appended (every node regenerates when the stage in the cluster definition changes).
func vectorMarker(gateMarker string, policies []db.SystemPolicy, ingest string) string {
	if gateMarker == "" {
		gateMarker = ingestallow.ModeOff
	}
	m := gateMarker + " p=" + policiesDigest(policies) + " t=" + vectorTemplateDigest
	if ingest != "" {
		m += " i=" + ingest
	}
	return m
}

// ingestTLSOnlyStage: the "TLS only" stage of external ingest (= clusternode.IngestTLSOnly, pinned by TestIngestTLSOnlyStageMatchesCluster).
const ingestTLSOnlyStage = "only"

// ingestTLSMode is the external ingest TLS stage in the cluster definition ("" if there is no definition or it cannot be read: single server).
func ingestTLSMode(ctx context.Context, d *sql.DB) string {
	if d == nil {
		return ""
	}
	spec, ok, err := loadClusterSpec(ctx, d)
	if err != nil || !ok {
		return ""
	}
	return clusterIngestTLS(spec)
}

// vectorTemplateDigest is the digest of the embedded Vector template (8 hexadecimal characters).
var vectorTemplateDigest = func() string {
	h := sha256.Sum256([]byte(vectorConfigTpl))
	return hex.EncodeToString(h[:])[:8]
}()

// policiesDigest is the order-independent digest of the policy fields written into the configuration (16 hexadecimal characters).
func policiesDigest(policies []db.SystemPolicy) string {
	ps := append([]db.SystemPolicy(nil), policies...)
	sort.Slice(ps, func(i, j int) bool { return ps[i].ID < ps[j].ID })
	h := sha256.New()
	for _, p := range ps {
		for _, f := range []string{p.ID, p.Name, p.PolicyType, p.RegexPattern, p.Severity, p.FieldMappings} {
			h.Write([]byte(f))
			h.Write([]byte{0})
		}
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// reconcileIngestGate regenerates the configuration if the marker in the configuration file does not match the gate and policies in PostgreSQL.
func (pm *PolicyManager) reconcileIngestGate(ctx context.Context) (changed bool, err error) {
	return pm.reconcileIngestGateWith(ctx, false)
}

// PrepareVectorConfig is the explicit "prepare" of the Vector step of "Update infrastructure" (2.0.141, D10). The background loop does not write a new
// TEMPLATE for vectorTemplateGrace after the control plane started (the previous release's control plane may still be running during the side-by-side switch
// and would write its own rendering back, which locks Vector's disk buffer), so for minutes after a patch the file on disk is the previous release's
// rendering, which the new Vector rejects with a raw VRL error. The administrator pressing "Update infrastructure" comes after the patch run has ended (the
// caller checks that no run is active: the previous copy is retired), so the grace does not apply: the current rendering is written now. changed=false: the
// file already carries the current marker (or no file exists: Vector does not run on this node).
func (pm *PolicyManager) PrepareVectorConfig(ctx context.Context) (changed bool, err error) {
	return pm.reconcileIngestGateWith(ctx, true)
}

func (pm *PolicyManager) reconcileIngestGateWith(ctx context.Context, skipGrace bool) (changed bool, err error) {
	dbx, err := pm.db()
	if err != nil {
		return false, err
	}
	gate, err := loadIngestGate(ctx, dbx)
	if err != nil {
		return false, err
	}
	policies, err := pm.listSystemPolicies(ctx)
	if err != nil {
		return false, err
	}
	cur, exists, err := readVectorMarker(vectorConfigPath())
	if err != nil || !exists {
		return false, err
	}
	want := vectorMarker(gate.Marker, policies, ingestTLSMode(ctx, dbx))
	if cur == want {
		return false, nil
	}
	if !skipGrace && templateOnlyChange(cur, want) && time.Since(cpStartedAt) < vectorTemplateGrace {
		// Only the template changed (upgrade): during a side-by-side switch the old version's control-plane may still be running and writes its own template
		// back. If two templates go back and forth, Vector's disk buffer stays locked on reload ("failed to lock buffer.lock"), and Vector rejects the new
		// configuration and continues with the old one (2.0.102 lab installation). It waits until the old copy is retired; policy and allow
		// list changes do not wait.
		return false, nil
	}
	return true, pm.UpdateVectorConfig(ctx)
}

// cpStartedAt: the start of this control-plane process (for the template change wait time).
var cpStartedAt = time.Now()

// vectorTemplateGrace: the time to wait after an upgrade before writing the new Vector template (retiring the old copy during a side-by-side
// switch takes about 1 min).
var vectorTemplateGrace = 4 * time.Minute

// templateOnlyChange says that the two markers differ only in the template digest (t=).
func templateOnlyChange(cur, want string) bool {
	strip := func(m string) (string, bool) {
		i := strings.Index(m, " t=")
		if i < 0 {
			return m, false
		}
		rest := m[i+3:]
		if j := strings.IndexByte(rest, ' '); j >= 0 {
			return m[:i] + rest[j:], true
		}
		return m[:i], true
	}
	c, ok1 := strip(cur)
	w, ok2 := strip(want)
	return ok1 && ok2 && c == w
}

// StartIngestAllowlistReconciler runs on every control-plane: at start and at every interval it syncs the Vector configuration with the allow list in PostgreSQL.
// When the list is changed from one node in a cluster, the other nodes' Vector is also updated by this loop (each node's control-plane writes its own Vector directory).
func (pm *PolicyManager) StartIngestAllowlistReconciler(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 30 * time.Second
	}
	go func() {
		var lastErr string
		run := func() {
			rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			changed, err := pm.reconcileIngestGate(rctx)
			switch {
			case err != nil:
				if err.Error() != lastErr {
					lastErr = err.Error()
					log.Printf("[ingest-allowlist] could not sync the Vector configuration with the allow list: %v", err)
				}
			case changed:
				lastErr = ""
				log.Printf("[ingest-allowlist] the Vector configuration was regenerated with the ingest source allow list (%s)", vectorConfigPath())
			default:
				lastErr = ""
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		run()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				run()
			}
		}
	}()
}

// ---- HTTP ----

// IngestAllowlistHandler holds the allow list endpoints (administrator only).
type IngestAllowlistHandler struct {
	a   *Assurance
	pol *PolicyManager
	mu  sync.Mutex // so two concurrent PUTs do not overwrite each other's list
	// notifySNMP makes the local SNMP listener re-read the list immediately after saving (replaced in tests).
	notifySNMP func()
	// snmpStats fetches the SNMP listener's counters (replaced in tests).
	snmpStats func(ctx context.Context) map[string]interface{}
}

// NewIngestAllowlistHandler builds the endpoints.
func NewIngestAllowlistHandler(a *Assurance, pol *PolicyManager) *IngestAllowlistHandler {
	if a != nil && pol != nil {
		a.vectorPrep = pol
	}
	return &IngestAllowlistHandler{a: a, pol: pol, notifySNMP: notifyWorkerSNMPReload, snmpStats: func(ctx context.Context) map[string]interface{} {
		return fetchWorkerStats(ctx, "snmp-stats")
	}}
}

// RegisterRoutes registers the endpoints.
func (h *IngestAllowlistHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/system/ingest-allowlist", h.handleGet)
	mux.HandleFunc("PUT /api/v1/system/ingest-allowlist", h.handlePut)
	mux.HandleFunc("GET /api/v1/system/ingest-allowlist/suggest", h.handleSuggest)
	mux.HandleFunc("GET /api/v1/system/ingest-allowlist/rejected", h.handleRejected)
}

func (h *IngestAllowlistHandler) pg() *sql.DB {
	if h.a != nil && h.a.GM != nil {
		return h.a.GM.getDB()
	}
	return nil
}

// guardiumDevice is a Guardium device defined in PostgreSQL (a Central Manager or a managed unit with an SNMP identity defined).
type guardiumDevice struct {
	IP        string `json:"ip"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // cm | device
	CoveredBy string `json:"covered_by"`
}

// guardiumDevices returns the addresses of the defined Guardium devices (CM settings + per-device SNMP identities).
func guardiumDevices(ctx context.Context, dbx *sql.DB) ([]guardiumDevice, error) {
	if dbx == nil {
		return []guardiumDevice{}, nil
	}
	rows, err := dbx.QueryContext(ctx, `SELECT cm_ip, name, 'cm' FROM guardium_cm_settings
		UNION ALL SELECT ip, '', 'device' FROM guardium_snmp_device_communities
		UNION ALL SELECT cm_ip, '', 'cm' FROM guardium_snmp_device_communities
		UNION ALL SELECT ip, '', 'device' FROM guardium_snmp_device_v3_credentials
		UNION ALL SELECT cm_ip, '', 'cm' FROM guardium_snmp_device_v3_credentials`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byIP := map[string]*guardiumDevice{}
	var order []string
	for rows.Next() {
		var ip, name, kind string
		if err := rows.Scan(&ip, &name, &kind); err != nil {
			return nil, err
		}
		ip = strings.TrimSpace(ip)
		if net.ParseIP(ip) == nil {
			continue
		}
		d := byIP[ip]
		if d == nil {
			d = &guardiumDevice{IP: ip, Kind: kind}
			byIP[ip] = d
			order = append(order, ip)
		}
		if kind == "cm" {
			d.Kind = "cm"
		}
		if d.Name == "" && name != "" {
			d.Name = name
		}
	}
	out := make([]guardiumDevice, 0, len(order))
	for _, ip := range order {
		out = append(out, *byIP[ip])
	}
	sort.Slice(out, func(i, j int) bool { return ipLess(out[i].IP, out[j].IP) })
	return out, rows.Err()
}

// ipLess puts addresses in numeric order (text order would put 192.0.2.10 before 192.0.2.7).
func ipLess(a, b string) bool {
	ia, ib := net.ParseIP(a), net.ParseIP(b)
	if ia == nil || ib == nil {
		return a < b
	}
	if a4, b4 := ia.To4(), ib.To4(); a4 != nil && b4 != nil {
		ia, ib = a4, b4
	} else if len(ia) != len(ib) {
		return len(ia) < len(ib)
	}
	for i := range ia {
		if ia[i] != ib[i] {
			return ia[i] < ib[i]
		}
	}
	return false
}

// lockoutCheck prevents locking oneself out when "enforce" is turned on: returns an error if the list is empty or none of the defined Guardium devices is in the list
// (the message is shown to the user). If some devices are not in the list it returns a warning. It judges the list as a fresh start from "off"
// (see lockoutCheckEdit for an edit of the stored list).
func lockoutCheck(s ingestallow.Setting, devices []guardiumDevice) (warnings []string, err error) {
	w, err := lockoutCheckEdit(ingestallow.Setting{Mode: ingestallow.ModeOff}, s, devices)
	if err != nil {
		return nil, err
	}
	for _, l := range w {
		warnings = append(warnings, l.TR)
	}
	return warnings, nil
}

// lockoutCheckEdit judges an edit of the stored list (before) to the new list (next) and prevents the edit from locking Guardium out.
//
//   - an empty list under "enforce" is always refused (every log would be rejected);
//   - when none of the defined Guardium devices is in the new list the edit is refused only if it makes things worse: the stored setting did not enforce yet, or
//     its list contained at least one defined device. If the stored list already contained none of them (the devices were defined after the list was made, or
//     the list was saved that way before), the edit changes nothing for them and is accepted with a warning, so the list stays editable (a new sender can be added);
//   - devices missing from a list that holds some other devices are only a warning.
func lockoutCheckEdit(before, next ingestallow.Setting, devices []guardiumDevice) (warnings []Loc, err error) {
	if !next.Enforcing() {
		return nil, nil
	}
	if len(next.Entries) == 0 {
		return nil, &locErr{
			tr: "izin listesi boşken uygulama açılamaz: bütün loglar reddedilirdi. Önce log gönderen kaynakları (ör. Guardium cihazları) listeye ekleyin; \"Önerileri getir\" son 30 günde log gönderen adresleri listeler",
			en: "enforcement cannot be turned on while the allow list is empty: every log would be rejected. First add the sources that send logs (for example the Guardium devices) to the list; \"Get suggestions\" lists the addresses that sent logs in the last 30 days",
		}
	}
	if len(devices) == 0 {
		return nil, nil
	}
	m := ingestallow.NewMatcher(next.Entries)
	var missing []string
	for _, d := range devices {
		if !m.ContainsString(d.IP) {
			missing = append(missing, d.IP)
		}
	}
	if len(missing) == len(devices) {
		list := strings.Join(missing, ", ")
		if !before.Enforcing() || listCoversAnyDevice(before.Entries, devices) {
			return nil, &locErr{
				tr: fmt.Sprintf("tanımlı Guardium cihazlarının hiçbiri (%s) izin listesinde değil: uygulama açılırsa bu cihazların logları reddedilirdi. Cihaz adreslerini listeye ekleyin ya da \"Önerileri getir\" ile seçin", list),
				en: fmt.Sprintf("none of the defined Guardium devices (%s) is in the allow list: if enforcement were on, the logs of these devices would be rejected. Add the device addresses to the list or pick them with \"Get suggestions\"", list),
			}
		}
		// The stored list already excluded every defined device: this edit does not make it worse, so it is allowed (and the state is reported).
		return []Loc{Lf("tanımlı Guardium cihazlarının hiçbiri (%s) izin listesinde değil: bu cihazlardan gelen loglar (ve SNMP trap'leri) reddediliyor. Bu düzenleme durumu değiştirmedi; cihaz adreslerini listeye eklemeniz önerilir",
			"none of the defined Guardium devices (%s) is in the allow list: the logs (and SNMP traps) of these devices are being rejected. This edit did not change that; adding the device addresses to the list is recommended", list)}, nil
	}
	for _, ip := range missing {
		warnings = append(warnings, Lf("%s (tanımlı Guardium cihazı) listede değil: bu cihazdan gelen loglar reddedilecek", "%s (a defined Guardium device) is not in the list: logs from this device will be rejected", ip))
	}
	return warnings, nil
}

// listCoversAnyDevice reports whether at least one defined Guardium device is inside the entries.
func listCoversAnyDevice(entries []ingestallow.Entry, devices []guardiumDevice) bool {
	m := ingestallow.NewMatcher(entries)
	for _, d := range devices {
		if m.ContainsString(d.IP) {
			return true
		}
	}
	return false
}

type ingestAllowlistView struct {
	Setting  ingestallow.Setting `json:"setting"`
	Devices  []guardiumDevice    `json:"devices"`
	Vector   vectorGateStatus    `json:"vector"`
	Warnings []string            `json:"warnings"`
	// WarningsEN are the English texts of Warnings, same order (omitted when there is no warning).
	WarningsEN []string `json:"warnings_en,omitempty"`
}

// vectorGateStatus is whether the Vector configuration on this node equals the list.
type vectorGateStatus struct {
	Expected string `json:"expected_marker"`
	Current  string `json:"current_marker"`
	InSync   bool   `json:"in_sync"`
	Present  bool   `json:"config_present"`
	Error    string `json:"error,omitempty"`
}

func (h *IngestAllowlistHandler) view(ctx context.Context, dbx *sql.DB) (ingestAllowlistView, error) {
	s, err := ingestallow.Load(ctx, dbx)
	if err != nil {
		return ingestAllowlistView{}, err
	}
	devs, err := guardiumDevices(ctx, dbx)
	if err != nil {
		devs = []guardiumDevice{}
	}
	for i := range devs {
		devs[i].CoveredBy = ingestallow.CoveredBy(s.Entries, devs[i].IP)
	}
	v := ingestAllowlistView{Setting: s, Devices: devs, Warnings: []string{}}
	tok, _ := ingestallow.InternalToken(ctx, dbx)
	v.Vector.Expected = ingestallow.Fingerprint(s, tok)
	if h.pol != nil {
		if ps, err := h.pol.listSystemPolicies(ctx); err == nil {
			v.Vector.Expected = vectorMarker(v.Vector.Expected, ps, ingestTLSMode(ctx, dbx))
		}
	}
	cur, exists, rerr := readVectorMarker(vectorConfigPath())
	v.Vector.Current, v.Vector.Present = cur, exists
	if rerr != nil {
		v.Vector.Error = rerr.Error()
	}
	v.Vector.InSync = exists && cur == v.Vector.Expected
	if s.Enforcing() {
		// The stored list is judged against itself: a list that excludes every defined device is reported as a warning, not an error.
		if w, _ := lockoutCheckEdit(s, s, devs); len(w) > 0 {
			v.Warnings, v.WarningsEN = splitLocs(w)
		}
	}
	return v, nil
}

func (h *IngestAllowlistHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	dbx := h.pg()
	if dbx == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	v, err := h.view(r.Context(), dbx)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (h *IngestAllowlistHandler) handlePut(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	dbx := h.pg()
	if dbx == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	var in struct {
		Mode    string `json:"mode"`
		Entries []struct {
			CIDR string `json:"cidr"`
			Note string `json:"note"`
		} `json:"entries"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ctx := r.Context()
	before, err := ingestallow.Load(ctx, dbx)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	// The adder and the added time of existing records are preserved (matching by the normalized address).
	prev := map[string]ingestallow.Entry{}
	for _, e := range before.Entries {
		prev[e.CIDR] = e
	}
	now := time.Now().UTC()
	next := ingestallow.Setting{Mode: strings.TrimSpace(in.Mode), Entries: make([]ingestallow.Entry, 0, len(in.Entries)), UpdatedBy: u.Username, UpdatedAt: &now}
	for _, e := range in.Entries {
		next.Entries = append(next.Entries, ingestallow.Entry{CIDR: e.CIDR, Note: e.Note})
	}
	if err := next.Normalize(); err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	for i, e := range next.Entries {
		if p, ok := prev[e.CIDR]; ok {
			next.Entries[i].AddedBy, next.Entries[i].AddedAt = p.AddedBy, p.AddedAt
		} else {
			next.Entries[i].AddedBy, next.Entries[i].AddedAt = u.Username, now
		}
	}
	devs, err := guardiumDevices(ctx, dbx)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Guardium cihazları okunamadı: ", "Guardium devices could not be read: ", err))
		return
	}
	warnLocs, err := lockoutCheckEdit(before, next, devs)
	if err != nil {
		h.a.auditReq(r, AuditCatConfig, "ingest_allowlist_rejected", "failure", "ingest_allowlist", ingestallow.SettingKey, map[string]any{"mode": next.Mode, "entries": len(next.Entries), "reason": err.Error()})
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	warnings, warningsEN := splitLocs(warnLocs)
	if err := ingestallow.Save(ctx, dbx, next); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	var added, removed, renoted []string
	for _, e := range next.Entries {
		if p, ok := prev[e.CIDR]; !ok {
			added = append(added, e.CIDR)
		} else if p.Note != e.Note {
			renoted = append(renoted, e.CIDR)
		}
		delete(prev, e.CIDR)
	}
	for c := range prev {
		removed = append(removed, c)
	}
	sort.Strings(removed)
	details := map[string]any{
		"mode_before": before.Mode, "mode_after": next.Mode, "entries_before": len(before.Entries), "entries_after": len(next.Entries),
		"added": orEmpty(added), "removed": orEmpty(removed), "note_changed": orEmpty(renoted), "warnings": orEmpty(warnings),
	}
	// The Vector configuration is written immediately on this node (other nodes via the sync loop); the SNMP listener re-reads the list immediately.
	vecErr := ""
	if h.pol != nil {
		if err := h.pol.UpdateVectorConfig(ctx); err != nil {
			vecErr = err.Error()
			details["vector_error"] = vecErr
			log.Printf("[ingest-allowlist] could not write the Vector configuration (the sync loop will retry): %v", err)
		}
	}
	if h.notifySNMP != nil {
		h.notifySNMP()
	}
	action := "ingest_allowlist_updated"
	if before.Mode != next.Mode {
		action = "ingest_allowlist_" + next.Mode // ingest_allowlist_enforce | ingest_allowlist_off
	}
	h.a.auditReq(r, AuditCatConfig, action, "success", "ingest_allowlist", ingestallow.SettingKey, details)
	v, err := h.view(ctx, dbx)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	v.Warnings, v.WarningsEN = mergeLocWarnings(warnings, warningsEN, v.Warnings, v.WarningsEN)
	if vecErr != "" {
		v.Vector.Error = vecErr
	}
	writeJSON(w, http.StatusOK, v)
}

// mergeLocWarnings puts the warnings of the edit in front of the warnings of the stored state and drops repeated Turkish texts together with their English
// counterpart (both lists are index-aligned; a missing English list is tolerated).
func mergeLocWarnings(aTR, aEN, bTR, bEN []string) (tr, en []string) {
	seen := map[string]bool{}
	add := func(t, e []string) {
		for i, w := range t {
			if seen[w] {
				continue
			}
			seen[w] = true
			tr = append(tr, w)
			if i < len(e) {
				en = append(en, e[i])
			} else {
				en = append(en, w)
			}
		}
	}
	add(aTR, aEN)
	add(bTR, bEN)
	if tr == nil {
		tr = []string{}
	}
	return tr, en
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ingestSuggestion is an address suggested for addition to the allow list.
type ingestSuggestion struct {
	IP        string     `json:"ip"`
	Label     string     `json:"label"`   // Guardium device name (if any)
	Sources   []string   `json:"sources"` // syslog | snmp | events | guardium_cm | guardium_device
	Events    int64      `json:"events"`  // events accepted in the last 30 days (ingest counters; if none, the sender_ip count in the event records)
	Rejected  int64      `json:"rejected"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
	CoveredBy string     `json:"covered_by"` // the covering record in the list ("" = not in the list)
	Hint      string     `json:"hint,omitempty"`
	HintEN    string     `json:"hint_en,omitempty"`
}

// containerGateways returns the gateway addresses of the networks this process is attached to when it runs in a container ("" otherwise); a variable for tests.
var containerGateways = func() []net.IP {
	if !auth.InContainer() {
		return nil
	}
	_, gws := auth.ContainerNetworks()
	return gws
}

// localGatewayHint explains an address that is the gateway of the container's own network. `nc 127.0.0.1 5140` on the server itself reaches the ingest container
// through the container network and arrives from that gateway address, which is not in the allow list. Nothing is accepted silently (anything NATed through the host would
// share the address); the hint only tells the operator what the address is and how to accept local tests.
func localGatewayHint(ip string) (tr, en string) {
	p := net.ParseIP(strings.TrimSpace(ip))
	if p == nil {
		return "", ""
	}
	for _, g := range containerGateways() {
		if g.Equal(p) {
			return "Bu adres, sunucunun kendisinden konteyner ağı üzerinden gönderilen trafiktir (konteyner ağının geçidi). Yerel testleri (ör. 127.0.0.1'e nc) kabul etmek istiyorsanız bu adresi izinli kaynaklara ekleyin.",
				"This is traffic sent from the server itself through the container network (the gateway of the container network). Add this address to the allowed sources if you want to accept local tests (for example nc to 127.0.0.1)."
		}
	}
	return "", ""
}

// rejectedRow is a rejected-source row with an optional explanation of the address.
type rejectedRow struct {
	ingestallow.SeenRow
	Hint   string `json:"hint,omitempty"`
	HintEN string `json:"hint_en,omitempty"`
}

// suggestDays is the suggestion window.
const suggestDays = 30

// eventSenderRows: the sender addresses of events that arrived via Vector (kafka:raw-db-logs) in the last 30 days (sender_ip: on the SNMP path the Guardium
// unit that sent the trap). Archive restores (restore:...) are not counted because they do not come through the ingest endpoint.
func (h *IngestAllowlistHandler) eventSenderRows(ctx context.Context) (map[string]ingestallow.SeenRow, error) {
	out := map[string]ingestallow.SeenRow{}
	if h.a == nil || !h.a.chReady() {
		return out, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rows, err := h.a.GM.Repo.Conn.Query(cctx, `SELECT sender_ip, count() AS c, toUnixTimestamp(max(received_at)) AS last
		FROM global_db_activity_logs
		WHERE sql_timestamp >= now() - INTERVAL 30 DAY AND source = 'kafka:raw-db-logs' AND sender_ip != ''
		GROUP BY sender_ip ORDER BY c DESC LIMIT 500`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var ip string
		var c uint64
		var last uint32
		if err := rows.Scan(&ip, &c, &last); err != nil {
			return out, err
		}
		out[ip] = ingestallow.SeenRow{SourceIP: ip, Accepted: int64(c), LastSeen: time.Unix(int64(last), 0).UTC()}
	}
	return out, rows.Err()
}

func (h *IngestAllowlistHandler) handleSuggest(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	dbx := h.pg()
	if dbx == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	ctx := r.Context()
	s, err := ingestallow.Load(ctx, dbx)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	byIP := map[string]*ingestSuggestion{}
	get := func(ip string) *ingestSuggestion {
		sg := byIP[ip]
		if sg == nil {
			sg = &ingestSuggestion{IP: ip, Sources: []string{}}
			byIP[ip] = sg
		}
		return sg
	}
	addSource := func(sg *ingestSuggestion, src string) {
		for _, x := range sg.Sources {
			if x == src {
				return
			}
		}
		sg.Sources = append(sg.Sources, src)
	}
	seenLater := func(sg *ingestSuggestion, t time.Time) {
		if t.IsZero() {
			return
		}
		if sg.LastSeen == nil || t.After(*sg.LastSeen) {
			tt := t.UTC()
			sg.LastSeen = &tt
		}
	}
	var partial []string
	since := time.Now().UTC().AddDate(0, 0, -suggestDays)
	if rows, err := ingestallow.SeenSince(ctx, dbx, since, false, 1000); err != nil {
		partial = append(partial, "alım sayaçları: "+err.Error())
	} else {
		for _, row := range rows {
			ip := net.ParseIP(row.SourceIP)
			if ip == nil || ip.IsLoopback() {
				continue
			}
			sg := get(row.SourceIP)
			addSource(sg, row.Transport)
			sg.Events += row.Accepted
			sg.Rejected += row.Rejected
			seenLater(sg, row.LastSeen)
		}
	}
	if senders, err := h.eventSenderRows(ctx); err != nil {
		partial = append(partial, "olay kayıtları: "+err.Error())
	} else {
		for ip, row := range senders {
			if net.ParseIP(ip) == nil {
				continue
			}
			sg := get(ip)
			addSource(sg, "events")
			// When the ingest counters (039) are new, past events complete the count; the two sources count the same events, they are not summed.
			if row.Accepted > sg.Events {
				sg.Events = row.Accepted
			}
			seenLater(sg, row.LastSeen)
		}
	}
	if devs, err := guardiumDevices(ctx, dbx); err != nil {
		partial = append(partial, "Guardium cihazları: "+err.Error())
	} else {
		for _, d := range devs {
			sg := get(d.IP)
			if d.Kind == "cm" {
				addSource(sg, "guardium_cm")
			} else {
				addSource(sg, "guardium_device")
			}
			if sg.Label == "" {
				sg.Label = d.Name
			}
		}
	}
	out := make([]ingestSuggestion, 0, len(byIP))
	for _, sg := range byIP {
		sg.CoveredBy = ingestallow.CoveredBy(s.Entries, sg.IP)
		sg.Hint, sg.HintEN = localGatewayHint(sg.IP)
		sort.Strings(sg.Sources)
		out = append(out, *sg)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].CoveredBy == "") != (out[j].CoveredBy == "") {
			return out[i].CoveredBy == ""
		}
		if out[i].Events != out[j].Events {
			return out[i].Events > out[j].Events
		}
		return ipLess(out[i].IP, out[j].IP)
	})
	writeJSON(w, http.StatusOK, map[string]any{"days": suggestDays, "suggestions": out, "partial_errors": orEmpty(partial)})
}

func (h *IngestAllowlistHandler) handleRejected(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	dbx := h.pg()
	if dbx == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	days := queryInt(r, "days", 7)
	if days < 1 || days > 40 {
		days = 7
	}
	limit := queryInt(r, "limit", 100)
	ctx := r.Context()
	rows, err := ingestallow.SeenSince(ctx, dbx, time.Now().UTC().AddDate(0, 0, -days), true, limit)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	var total int64
	hinted := make([]rejectedRow, 0, len(rows))
	for _, row := range rows {
		total += row.Rejected
		hr := rejectedRow{SeenRow: row}
		hr.Hint, hr.HintEN = localGatewayHint(row.SourceIP)
		hinted = append(hinted, hr)
	}
	out := map[string]any{"days": days, "rows": hinted, "total_rejected": total}
	// The SNMP listener's instantaneous counters (since the last restart; without waiting for the table write).
	if h.snmpStats != nil {
		sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if st := h.snmpStats(sctx); st != nil {
			snmp := map[string]any{}
			for _, k := range []string{"source_rejected", "last_rejected_source", "last_rejected_at", "allowlist_mode", "allowlist_entries"} {
				if v, ok := st[k]; ok {
					snmp[k] = v
				}
			}
			out["snmp"] = snmp
		}
		cancel()
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- Assurance screens ----

// IngestAllowlistBrief is the short state for Source Health and the Assurance Summary (not the list contents).
type IngestAllowlistBrief struct {
	Mode            string   `json:"mode"`
	Entries         int      `json:"entries"`
	UncoveredDevice []string `json:"uncovered_devices"`
	RejectedRecent  int64    `json:"rejected_recent"` // events/packets dropped yesterday and today (UTC)
}

// ingestAllowlistBrief, durumu PostgreSQL'den okur; okunamazsa nil.
func (a *Assurance) ingestAllowlistBrief(ctx context.Context) (*IngestAllowlistBrief, error) {
	if a.GM == nil {
		return nil, nil
	}
	dbx := a.GM.getDB()
	if dbx == nil {
		return nil, nil
	}
	s, err := ingestallow.Load(ctx, dbx)
	if err != nil {
		return nil, err
	}
	b := &IngestAllowlistBrief{Mode: s.Mode, Entries: len(s.Entries), UncoveredDevice: []string{}}
	if s.Enforcing() {
		if devs, err := guardiumDevices(ctx, dbx); err == nil {
			m := ingestallow.NewMatcher(s.Entries)
			for _, d := range devs {
				if !m.ContainsString(d.IP) {
					b.UncoveredDevice = append(b.UncoveredDevice, d.IP)
				}
			}
		}
		if rows, err := ingestallow.SeenSince(ctx, dbx, time.Now().UTC().AddDate(0, 0, -1), true, 1000); err == nil {
			for _, r := range rows {
				b.RejectedRecent += r.Rejected
			}
		}
	}
	return b, nil
}

// ingestAllowlistScoreItem is the answer to the question "Who can write events to the log ingest endpoints?".
func ingestAllowlistScoreItem(b *IngestAllowlistBrief, it ScoreItem) ScoreItem {
	if b == nil {
		return it
	}
	it.Facts = []ScoreFact{factL("Mod", "Mode", map[bool]string{true: "uygulanıyor", false: "devre dışı"}[b.Mode == ingestallow.ModeEnforce], map[bool]string{true: "enforced", false: "off"}[b.Mode == ingestallow.ModeEnforce]),
		fact("İzinli kayıt", "Allowed entries", fmt.Sprint(b.Entries))}
	if b.Mode != ingestallow.ModeEnforce {
		it.Status = "fail"
		it.Answer = L("Log alım uçları her kaynağa açık: syslog (TCP 5140) ve SNMP trap (UDP 162) uçları kimlik doğrulaması yapmaz ve kaynak IP izin listesi uygulanmıyor. Ağdaki herhangi bir makine sahte denetim olayı yazabilir.",
			"The log intake endpoints are open to every source: the syslog (TCP 5140) and SNMP trap (UDP 162) endpoints do not authenticate and the source IP allowlist is not enforced. Any machine on the network can write forged audit events.")
		it.Gaps = append(it.Gaps, L("Kaynak IP izin listesi devre dışı (Akış Kaynakları → Erişim izni (Syslog/SNMP))", "Source IP allowlist is off (Stream Sources → Access allowlist (Syslog/SNMP))"))
		return it
	}
	it.Status = "pass"
	it.Answer = L(fmt.Sprintf("Yalnız izin listesindeki %d adres/ağdan gelen loglar kabul edilir; diğer kaynaklardan gelen syslog satırları ve SNMP trap'leri düşürülür ve kaynak adresiyle sayılır.", b.Entries),
		fmt.Sprintf("Only logs from the %d allowed addresses/networks are accepted; syslog lines and SNMP traps from any other source are dropped and counted by source address.", b.Entries))
	it.Facts = append(it.Facts, fact("Düşürülen (dün ve bugün)", "Dropped (yesterday and today)", fmt.Sprint(b.RejectedRecent)))
	if len(b.UncoveredDevice) > 0 {
		it.Status = "warn"
		it.Gaps = append(it.Gaps, L("Listede olmayan Guardium cihazları: "+strings.Join(b.UncoveredDevice, ", "), "Guardium devices missing from the allowlist: "+strings.Join(b.UncoveredDevice, ", ")))
	}
	return it
}
