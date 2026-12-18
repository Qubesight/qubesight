// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"

	"fmt"

	"sort"
	"strings"
	"sync"
	"time"
)

// Disaster recovery (DR) and zone resilience. The topology is declared by the operator (component -> zone/role, replications);
// but the result does not blindly trust the declaration: the reported replications are really probed, the question "does the system continue if a zone is lost"
// is simulated for each zone one by one and the answer is produced honestly together with the backup/drill evidence. If there is no replication the
// answer is "no, only restoring from backup".

// TopologyZone is a zone (a data centre, an availability zone, a cloud region).
type TopologyZone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// NameLoc: the two languages of the name generated from the cluster definition (not in a manual declaration).
	NameLoc  *Loc   `json:"name_loc,omitempty"`
	Kind     string `json:"kind"` // primary | secondary | dr
	Location string `json:"location"`
}

// Placement is the placement of a primary component.
type Placement struct {
	Zone  string `json:"zone"`
	Role  string `json:"role"` // standalone | primary | cluster
	Notes string `json:"notes"`
	// NotesLoc: the two languages of the note generated from the cluster definition (not in a manual declaration).
	NotesLoc *Loc `json:"notes_loc,omitempty"`
}

// Replica is a component's replica in another zone (or in the same zone).
type Replica struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ReplicaOf   string `json:"replica_of"` // primary component id (clickhouse, postgres, redpanda, worker, minio...)
	Zone        string `json:"zone"`
	Endpoint    string `json:"endpoint"`    // host:port (for probing)
	Replication string `json:"replication"` // sync | async | active | standby (yedekten beslenen bekleme sunucusu)
	Notes       string `json:"notes"`
	// NotesLoc: the two languages of the note generated from the cluster definition (not in a manual declaration).
	NotesLoc *Loc `json:"notes_loc,omitempty"`
}

// DRTargets, kurtarma hedefleridir.
type DRTargets struct {
	RPOMinutes int    `json:"rpo_minutes"`
	RTOMinutes int    `json:"rto_minutes"`
	Site       string `json:"site"`
	Runbook    string `json:"runbook"`
	Contact    string `json:"contact"`
}

// TopologyConfig, beyan edilen topolojidir.
type TopologyConfig struct {
	Zones      []TopologyZone       `json:"zones"`
	Placements map[string]Placement `json:"placements"`
	Replicas   []Replica            `json:"replicas"`
	Targets    DRTargets            `json:"targets"`
	// Source: if TopologySourceCluster, the zones, placements and replications are generated automatically from the cluster definition (Enterprise:
	// ha_cluster; it stays current after join and removal), the administrator edits only the recovery targets. Empty: manual declaration.
	Source string `json:"source,omitempty"`
}

const TopologySourceCluster = "cluster"

const settingTopology = "dr_topology"

func defaultTopology() TopologyConfig {
	return TopologyConfig{Zones: []TopologyZone{{ID: "default", Kind: "primary"}}, Placements: map[string]Placement{}, Replicas: []Replica{},
		Targets: DRTargets{RPOMinutes: 24 * 60, RTOMinutes: 240}}
}

// DRService manages the topology, the readiness assessment and the drills.
type DRService struct {
	a       *Assurance
	mu      sync.Mutex
	cached  TopologyConfig
	cacheAt time.Time
	// replCheck verifies from the primary that the replication of a stateful component (ClickHouse, PostgreSQL) really works.
	// It can be replaced in tests.
	replCheck func(ctx context.Context, kind string, rp Replica) (bool, Loc)
}

// NewDRService creates the service and connects the zone assignment to the components.
func NewDRService(a *Assurance) *DRService {
	s := &DRService{a: a}
	s.replCheck = drReplicationCheck(s)
	a.zones = s.applyZones
	return s
}

func (s *DRService) db() *sql.DB { return s.a.pg() }

// Topology returns the saved (or default) topology (15 s cache).
func (s *DRService) Topology(ctx context.Context) TopologyConfig {
	s.mu.Lock()
	if time.Since(s.cacheAt) < 15*time.Second && s.cached.Zones != nil {
		c := s.cached
		s.mu.Unlock()
		return c
	}
	s.mu.Unlock()
	c := defaultTopology()
	stored := false
	if db := s.db(); db != nil {
		var raw []byte
		if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingTopology).Scan(&raw); err == nil {
			var st TopologyConfig
			if json.Unmarshal(raw, &st) == nil && len(st.Zones) > 0 {
				c, stored = st, true
				if c.Placements == nil {
					c.Placements = map[string]Placement{}
				}
				if c.Replicas == nil {
					c.Replicas = []Replica{}
				}
			}
		}
	}
	c = s.syncFromCluster(ctx, c, stored)
	s.mu.Lock()
	s.cached, s.cacheAt = c, time.Now()
	s.mu.Unlock()
	return c
}

// Configured says whether the topology was declared explicitly.
func (s *DRService) Configured(ctx context.Context) bool {
	if db := s.db(); db != nil {
		var n int
		_ = db.QueryRowContext(ctx, `SELECT count(*) FROM system_settings WHERE key = $1`, settingTopology).Scan(&n)
		return n > 0
	}
	return false
}

func (s *DRService) componentIDs() map[string]bool {
	ids := map[string]bool{}
	for _, c := range s.a.baseComponents() {
		ids[c.ID] = true
	}
	return ids
}

// applyZones applies the declared zone/role to the components (called by Assurance.Components).
func (s *DRService) applyZones(comps []Component) {
	t := s.Topology(context.Background())
	defZone := t.Zones[0].ID
	for i := range comps {
		comps[i].Zone = defZone
		if p, ok := t.Placements[comps[i].ID]; ok {
			comps[i].Zone = p.Zone
			if p.Role != "" {
				comps[i].Role = p.Role
			}
		}
	}
}

// ---- tatbikatlar ----

// Drill is a DR exercise/drill record.
type Drill struct {
	ID     int64     `json:"id"`
	Type   string    `json:"drill_type"`
	Source string    `json:"source"`
	At     time.Time `json:"performed_at"`
	By     string    `json:"performed_by"`
	Scope  string    `json:"scope"`
	// ScopeLoc: the two languages of the automatic drills' scope text (produced from the detail in the record; also for old records); absent in a manually entered exercise.
	ScopeLoc   *Loc           `json:"scope_loc,omitempty"`
	Result     string         `json:"result"`
	RTOMinutes *float64       `json:"measured_rto_minutes"`
	RPOMinutes *float64       `json:"measured_rpo_minutes"`
	BackupRun  *int64         `json:"backup_run_id"`
	Notes      string         `json:"notes"`
	Detail     map[string]any `json:"detail"`
}

// Drills returns the latest exercises.
func (s *DRService) Drills(ctx context.Context, limit int) ([]Drill, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := db.QueryContext(ctx, `SELECT id, drill_type, source, performed_at, performed_by, scope, result, measured_rto_minutes, measured_rpo_minutes, backup_run_id, notes, detail
		FROM dr_drills ORDER BY performed_at DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Drill{}
	for rows.Next() {
		var d Drill
		var rto, rpo sql.NullFloat64
		var run sql.NullInt64
		var det []byte
		if err := rows.Scan(&d.ID, &d.Type, &d.Source, &d.At, &d.By, &d.Scope, &d.Result, &rto, &rpo, &run, &d.Notes, &det); err != nil {
			return nil, err
		}
		d.At = d.At.UTC()
		if rto.Valid {
			d.RTOMinutes = &rto.Float64
		}
		if rpo.Valid {
			d.RPOMinutes = &rpo.Float64
		}
		if run.Valid {
			d.BackupRun = &run.Int64
		}
		_ = json.Unmarshal(det, &d.Detail)
		d.ScopeLoc = autoDrillScope(d)
		out = append(out, d)
	}
	return out, rows.Err()
}

// drillScopePG is the scope text of the automatic PostgreSQL restore drill (written by BackupService.drill; read by autoDrillScope).
func drillScopePG(file string, tables int, rows int64, ok bool) Loc {
	if !ok {
		return L(fmt.Sprintf("PostgreSQL üst verisi — %s: geri yükleme provası BAŞARISIZ (%d tablo, %s satır geri yüklenebildi)", file, tables, fmtThousands(rows)),
			fmt.Sprintf("PostgreSQL metadata — %s: restore drill FAILED (%d tables, %s rows could be restored)", file, tables, fmtThousandsEN(rows)))
	}
	return L(fmt.Sprintf("PostgreSQL üst verisi — %s (%d tablo, %s satır) geçici şemaya geri yüklendi, doğrulandı ve silindi", file, tables, fmtThousands(rows)),
		fmt.Sprintf("PostgreSQL metadata — %s (%d tables, %s rows) restored to a temporary schema, verified and dropped", file, tables, fmtThousandsEN(rows)))
}

// drillScopeCH is the scope text of the full verification of the ClickHouse backup (recorded as a drill).
func drillScopeCH(file string, tables int, rows int64, withLogs, ok bool, problem any) Loc {
	what := L("ClickHouse log verisi", "ClickHouse log data")
	if !withLogs {
		what = L("ClickHouse tabloları (aktivite logları hariç: onlar kilitli depodan döner)", "ClickHouse tables (activity logs excluded: they come back from the locked store)")
	}
	if !ok {
		return L(fmt.Sprintf("%s — %s: tam geri yükleme BAŞARISIZ: %v", what.TR, file, problem), fmt.Sprintf("%s — %s: full restore FAILED: %v", what.EN, file, problem))
	}
	return L(fmt.Sprintf("%s — %s (%d tablo, %s satır) geçici veritabanına tam geri yüklendi, sayıldı ve silindi", what.TR, file, tables, fmtThousands(rows)),
		fmt.Sprintf("%s — %s (%d tables, %s rows) fully restored to a temporary database, counted and dropped", what.EN, file, tables, fmtThousandsEN(rows)))
}

// fmtThousandsEN, a number with a comma as the thousands separator (English text).
func fmtThousandsEN(n int64) string { return strings.ReplaceAll(fmtThousands(n), ".", ",") }

// autoDrillScope reproduces the scope of the automatic drill in two languages from the detail in the record; old records (with the scope written in Turkish)
// thus also look English. nil for an unrecognised record (the UI shows Scope).
func autoDrillScope(d Drill) *Loc {
	if d.Source != "auto" || d.Detail == nil {
		return nil
	}
	num := func(m map[string]any, k string) int64 {
		f, _ := m[k].(float64)
		return int64(f)
	}
	// File name: in the detail (new records) or in the "... - dosya (" / "... - dosya:" part of the scope (old ClickHouse records).
	file, _ := d.Detail["file"].(string)
	if file == "" {
		if _, rest, ok := strings.Cut(d.Scope, " — "); ok {
			if i := strings.IndexAny(rest, " :"); i > 0 {
				file = rest[:i]
			}
		}
	}
	if file == "" {
		return nil
	}
	var l Loc
	if kind, _ := d.Detail["kind"].(string); kind == "clickhouse_full" {
		sum, _ := d.Detail["summary"].(map[string]any)
		if sum == nil {
			return nil
		}
		per, _ := sum["per_table"].(map[string]any)
		withLogs, has := d.Detail["activity_included"].(bool)
		if !has {
			withLogs = true
		}
		l = drillScopeCH(file, len(per), num(sum, "rows"), withLogs, d.Result == "pass", sum["problem"])
	} else if _, ok := d.Detail["tables"]; ok {
		l = drillScopePG(file, int(num(d.Detail, "tables")), num(d.Detail, "rows"), d.Result == "pass")
	} else {
		return nil
	}
	// The Turkish text in the record is authoritative (it may differ from the old form); only its English is produced.
	l.TR = d.Scope
	return &l
}

// ---- readiness assessment ----

// InstanceView is the state of a component instance (primary or replica).
type InstanceView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// NameLoc, DetailLoc, ReplicationDetailLoc: the two languages of the name and details (the UI shows these); the plain fields are Turkish text.
	NameLoc     Loc    `json:"name_loc"`
	DetailLoc   *Loc   `json:"detail_loc,omitempty"`
	Kind        string `json:"kind"`
	Zone        string `json:"zone"`
	Role        string `json:"role"` // primary | replica
	ReplicaOf   string `json:"replica_of,omitempty"`
	Endpoint    string `json:"endpoint"`
	Up          bool   `json:"up"`
	Verified    bool   `json:"verified"` // probed live
	Replication string `json:"replication,omitempty"`
	Detail      string `json:"detail"`
	Critical    bool   `json:"critical"`
	// ReplicationVerified: for the replication of a stateful component, whether it was verified from the primary that the data is really in sync (nil: not applicable).
	ReplicationVerified  *bool  `json:"replication_verified,omitempty"`
	ReplicationDetail    string `json:"replication_detail,omitempty"`
	ReplicationDetailLoc *Loc   `json:"replication_detail_loc,omitempty"`
}

// locDetail, the two languages of the detail: DetailLoc if it is text the product produced, otherwise (a raw error) the same in both languages.
func (in InstanceView) locDetail() Loc {
	if in.DetailLoc != nil {
		return *in.DetailLoc
	}
	return L(in.Detail, in.Detail)
}

// locReplDetail, the two languages of the replication verification detail.
func (in InstanceView) locReplDetail() Loc {
	if in.ReplicationDetailLoc != nil {
		return *in.ReplicationDetailLoc
	}
	return L(in.ReplicationDetail, in.ReplicationDetail)
}

// statefulKinds: components that hold data whose replication cannot be proven only by an open port.
var statefulKinds = map[string]bool{"clickhouse": true, "postgres": true}

// serves says whether an instance can really continue the service on a zone loss: if it is a primary and up; if it is a replica and up, not a standby
// server (standby), and, if it is a data-holding component, its replication is verified. The declaration alone is not enough.
func (in InstanceView) serves() bool {
	if !in.Up {
		return false
	}
	if in.Role != "replica" {
		return true
	}
	if in.Replication == "standby" {
		return false
	}
	if statefulKinds[in.Kind] {
		return in.ReplicationVerified != nil && *in.ReplicationVerified
	}
	return true
}

// FunctionImpact is the state of a function on a zone loss.
type FunctionImpact struct {
	Key      string `json:"key"`
	Title    Loc    `json:"title"`
	Critical bool   `json:"critical"`
	Survives bool   `json:"survives"`
	Via      string `json:"via,omitempty"` // surviving instance(s)
	ViaLoc   *Loc   `json:"via_loc,omitempty"`
	Missing  string `json:"missing,omitempty"` // component kind that does not survive
}

// ZoneFailure is the single-zone loss simulation.
type ZoneFailure struct {
	Zone     string `json:"zone"`
	ZoneName string `json:"zone_name"`
	// ZoneNameLoc: the two languages of the zone name generated from the cluster definition (not in a manual declaration).
	ZoneNameLoc *Loc             `json:"zone_name_loc,omitempty"`
	Lost        []string         `json:"lost"`
	LostLoc     []Loc            `json:"lost_loc"`
	Functions   []FunctionImpact `json:"functions"`
	Verdict     string           `json:"verdict"` // continues | degraded | outage
}

// DRReadiness is the disaster recovery readiness assessment.
type DRReadiness struct {
	GeneratedAt       time.Time        `json:"generated_at"`
	Configured        bool             `json:"topology_configured"`
	Topology          TopologyConfig   `json:"topology"`
	Instances         []InstanceView   `json:"instances"`
	ZoneFailures      []ZoneFailure    `json:"zone_failures"`
	ZoneTolerance     string           `json:"zone_tolerance"` // full | partial | none
	DRMode            string           `json:"dr_mode"`        // active | backup | none
	AnswerZone        Loc              `json:"answer_zone_failover"`
	AnswerDR          Loc              `json:"answer_dr"`
	Checks            []AssuranceCheck `json:"checks"`
	Drills            []Drill          `json:"drills"`
	LastRestoreDrill  *Drill           `json:"last_restore_drill"`
	LastFailoverDrill *Drill           `json:"last_failover_drill"`
	Backup            *BackupHeadline  `json:"backup"`
}

// BackupHeadline is the backup summary of the DR assessment.
type BackupHeadline struct {
	LastSuccessAt  *time.Time `json:"last_success_at"`
	AgeMinutes     int64      `json:"age_minutes"`
	Offsite        bool       `json:"offsite"`
	Verified       bool       `json:"verified"`
	ClickHouseLast *time.Time `json:"clickhouse_last_success_at"`
	RPOTargetMin   int        `json:"rpo_target_minutes"`
	RTOTargetMin   int        `json:"rto_target_minutes"`
	MeasuredRTOMin *float64   `json:"measured_rto_minutes"`
	// MeasuredRTOScope: full (a full recovery / failover exercise recorded manually) | log_restore (full verification of the log backup on the same
	// server) | metadata (the automatic PostgreSQL drill).
	MeasuredRTOScope string `json:"measured_rto_scope,omitempty"`
}

type drFunction struct {
	Key      string
	Title    Loc
	Kinds    []string
	Critical bool
}

var drFunctions = []drFunction{
	{"storage", L("Olay deposu (log verisi)", "Event store (log data)"), []string{"clickhouse"}, true},
	{"metadata", L("Hesaplar, politikalar, denetim izi", "Accounts, policies, self-audit trail"), []string{"postgres"}, true},
	{"ingest", L("Log toplama hattı (kuyruk + işleyici)", "Log collection pipeline (queue + worker)"), []string{"redpanda", "worker"}, true},
	{"immutable_archive", L("Değiştirilemez arşiv (aktivite loglarının kilitli kopyası)", "Immutable archive (locked copy of activity logs)"), []string{storeKindCold}, false},
	{"backup_store", L("Yedeklerin uzak kopyası (S3/MinIO)", "Remote copy of backups (S3/MinIO)"), []string{storeKindBackup}, false},
}

// Readiness assesses DR readiness by combining the topology, the live probes and the backup/drill evidence.
func (s *DRService) Readiness(ctx context.Context) (DRReadiness, error) {
	r := DRReadiness{GeneratedAt: time.Now().UTC(), Checks: []AssuranceCheck{}}
	r.Topology = s.Topology(ctx)
	r.Configured = s.Configured(ctx)
	statuses := s.a.ProbeAll(ctx)
	zoneName := map[string]string{}
	for _, z := range r.Topology.Zones {
		zoneName[z.ID] = z.Name
	}
	for _, st := range statuses {
		r.Instances = append(r.Instances, InstanceView{ID: st.ID, Name: st.Name, NameLoc: st.LocName(), Kind: st.Kind, Zone: st.Zone, Role: "primary", Endpoint: st.Endpoint, Up: st.Up,
			Verified: true, Detail: st.Detail, DetailLoc: st.DetailLoc, Critical: st.Critical})
	}
	// Replications: really probed (TCP).
	var wg sync.WaitGroup
	reps := make([]InstanceView, len(r.Topology.Replicas))
	for i, rp := range r.Topology.Replicas {
		wg.Add(1)
		go func(i int, rp Replica) {
			defer wg.Done()
			kind, critical := "", false
			for _, st := range statuses {
				if st.ID == rp.ReplicaOf {
					kind, critical = st.Kind, st.Critical
				}
			}
			ps := s.a.Probe(ctx, Component{ID: rp.ID, Name: rp.Name, Kind: "tcp", Endpoint: rp.Endpoint})
			name := firstNonEmpty(rp.Name, rp.ID)
			iv := InstanceView{ID: rp.ID, Name: name, NameLoc: L(name, name), Kind: kind, Zone: rp.Zone, Role: "replica", ReplicaOf: rp.ReplicaOf, Endpoint: rp.Endpoint, Up: ps.Up, Verified: true,
				Replication: rp.Replication, Detail: ps.Detail, DetailLoc: ps.DetailLoc, Critical: critical}
			if ps.Up && statefulKinds[kind] && rp.Replication != "standby" && s.replCheck != nil {
				ok, detail := s.replCheck(ctx, kind, rp)
				iv.ReplicationVerified, iv.ReplicationDetail, iv.ReplicationDetailLoc = &ok, detail.TR, &detail
			}
			reps[i] = iv
		}(i, rp)
	}
	wg.Wait()
	r.Instances = append(r.Instances, reps...)

	// Loss simulation for each zone.
	kindsPresent := map[string]bool{}
	for _, in := range r.Instances {
		if in.Role == "primary" {
			kindsPresent[in.Kind] = true
		}
	}
	allSurvive, anyOutage := true, false
	for _, z := range r.Topology.Zones {
		zf := ZoneFailure{Zone: z.ID, ZoneName: firstNonEmpty(z.Name, z.ID), Lost: []string{}, LostLoc: []Loc{}}
		if r.Topology.Source == TopologySourceCluster {
			zf.ZoneNameLoc = z.NameLoc
		}
		for _, in := range r.Instances {
			if in.Zone == z.ID {
				zf.Lost = append(zf.Lost, in.Name)
				zf.LostLoc = append(zf.LostLoc, in.NameLoc)
			}
		}
		if len(zf.Lost) == 0 {
			continue // no component in the zone: the loss has no effect
		}
		criticalLost, ingestLost := false, false
		for _, fn := range drFunctions {
			impact := FunctionImpact{Key: fn.Key, Title: fn.Title, Critical: fn.Critical, Survives: true}
			var via []Loc
			for _, kind := range fn.Kinds {
				if !kindsPresent[kind] {
					continue
				}
				found := false
				for _, in := range r.Instances {
					if in.Kind == kind && in.Zone != z.ID && in.serves() {
						found = true
						via = append(via, in.NameLoc)
						break
					}
				}
				if !found {
					impact.Survives, impact.Missing = false, kind
					break
				}
			}
			if impact.Survives {
				v := joinLocs(via, ", ")
				impact.Via, impact.ViaLoc = v.TR, &v
			}
			zf.Functions = append(zf.Functions, impact)
			if !impact.Survives && fn.Critical {
				if fn.Key == "ingest" {
					ingestLost = true
				} else {
					criticalLost = true
				}
			}
		}
		switch {
		case criticalLost:
			zf.Verdict = "outage"
			anyOutage = true
			allSurvive = false
		case ingestLost:
			zf.Verdict = "degraded"
			allSurvive = false
		default:
			zf.Verdict = "continues"
		}
		r.ZoneFailures = append(r.ZoneFailures, zf)
	}
	sort.Slice(r.ZoneFailures, func(i, j int) bool { return r.ZoneFailures[i].Zone < r.ZoneFailures[j].Zone })
	zonesWithComponents := len(r.ZoneFailures)
	switch {
	case zonesWithComponents <= 1:
		r.ZoneTolerance = "none"
	case allSurvive:
		r.ZoneTolerance = "full"
	case !anyOutage:
		r.ZoneTolerance = "partial"
	default:
		r.ZoneTolerance = "none"
	}
	if len(r.Topology.Zones) > 1 && zonesWithComponents <= 1 {
		r.ZoneTolerance = "none"
	}

	// Backup and drill evidence.
	h := s.backupHeadline(ctx)
	r.Backup = h
	drills, _ := s.Drills(ctx, 30)
	r.Drills = drills
	for i := range drills {
		d := drills[i]
		if d.Type == "restore" && r.LastRestoreDrill == nil {
			r.LastRestoreDrill = &drills[i]
		}
		if d.Type == "failover" && r.LastFailoverDrill == nil {
			r.LastFailoverDrill = &drills[i]
		}
	}
	// DR modu.
	hasActiveReplica, hasStandby := false, false
	for _, in := range r.Instances {
		if in.Role != "replica" || in.Zone == zoneOfPrimary(r.Instances, in.ReplicaOf) {
			continue
		}
		if in.serves() {
			hasActiveReplica = true
		}
		if in.Up && in.Replication == "standby" {
			hasStandby = true
		}
	}
	switch {
	case hasActiveReplica && r.ZoneTolerance != "none":
		r.DRMode = "active"
	case hasStandby && h != nil && h.Offsite && h.Verified:
		r.DRMode = "standby"
	case h != nil && h.Offsite && h.Verified:
		r.DRMode = "backup"
	default:
		r.DRMode = "none"
	}
	s.answers(&r)
	s.checks(&r)
	return r, nil
}

// joinLocs joins the bilingual texts separately in each language.
func joinLocs(ls []Loc, sep string) Loc {
	tr, en := make([]string, len(ls)), make([]string, len(ls))
	for i, l := range ls {
		tr[i], en[i] = l.TR, l.EN
	}
	return L(strings.Join(tr, sep), strings.Join(en, sep))
}

func zoneOfPrimary(ins []InstanceView, id string) string {
	for _, in := range ins {
		if in.ID == id {
			return in.Zone
		}
	}
	return ""
}

func (s *DRService) backupHeadline(ctx context.Context) *BackupHeadline {
	if s.a.Backup == nil || s.db() == nil {
		return nil
	}
	cfg := s.a.Backup.Config(ctx)
	// The single source of the RPO/RTO targets is the backup setting (Backup settings -> RPO/RTO target): the RPO check and
	// alarm on the backup page also use it. The old target fields in the topology (targets.rpo_minutes/rto_minutes) are no longer used in the calculation;
	// two separate values were evaluating the same measurement (the age of the last successful backup) with two different thresholds.
	h := &BackupHeadline{RPOTargetMin: cfg.RPOHours * 60, RTOTargetMin: cfg.RTOMinutes}
	runs, err := s.a.Backup.Runs(ctx, "", 100)
	if err != nil {
		return h
	}
	for _, r := range runs {
		if r.Status != "success" {
			continue
		}
		if r.Kind == "postgres" && h.LastSuccessAt == nil {
			t := r.StartedAt
			h.LastSuccessAt = &t
			h.AgeMinutes = int64(time.Since(t).Minutes())
			h.Verified = r.VerifyOK != nil && *r.VerifyOK
			for _, d := range r.Destinations {
				if (d["type"] == "s3" || d["type"] == BackupMethodMinIO || d["type"] == BackupMethodSFTP) && d["ok"] == true {
					h.Offsite = true
				}
			}
		}
		if r.Kind == "clickhouse" && h.ClickHouseLast == nil {
			t := r.StartedAt
			h.ClickHouseLast = &t
		}
	}
	// Priority (last 400 days): (1) a full recovery / failover exercise recorded manually (e.g. a restore to the DR server);
	// (2) the full verification of the ClickHouse backup: log data included but on the SAME server, without copying, so shorter than a return
	// to another server; (3) the automatic PostgreSQL drill: metadata only, it shows the RTO much smaller than it is.
	var rto sql.NullFloat64
	_ = s.db().QueryRowContext(ctx, `SELECT measured_rto_minutes FROM dr_drills WHERE source = 'manual' AND drill_type IN ('restore','failover') AND result = 'pass'
		AND measured_rto_minutes IS NOT NULL AND performed_at > NOW() - INTERVAL '400 days' ORDER BY performed_at DESC LIMIT 1`).Scan(&rto)
	if !rto.Valid {
		// The full verification of a ClickHouse backup without the activity table (the locked store is the backup location) does not count as the duration of the log data.
		_ = s.db().QueryRowContext(ctx, `SELECT measured_rto_minutes FROM dr_drills WHERE detail->>'kind' = 'clickhouse_full' AND result = 'pass'
			AND coalesce(detail->>'activity_included', 'true') = 'true'
			AND measured_rto_minutes IS NOT NULL AND performed_at > NOW() - INTERVAL '400 days' ORDER BY performed_at DESC LIMIT 1`).Scan(&rto)
		if rto.Valid {
			h.MeasuredRTOMin, h.MeasuredRTOScope = &rto.Float64, "log_restore"
		}
	} else {
		h.MeasuredRTOMin, h.MeasuredRTOScope = &rto.Float64, "full"
	}
	if h.MeasuredRTOMin == nil {
		_ = s.db().QueryRowContext(ctx, `SELECT measured_rto_minutes FROM dr_drills WHERE drill_type = 'restore' AND result = 'pass' AND measured_rto_minutes IS NOT NULL ORDER BY performed_at DESC LIMIT 1`).Scan(&rto)
		if rto.Valid {
			h.MeasuredRTOMin, h.MeasuredRTOScope = &rto.Float64, "metadata"
		}
	}
	return h
}

func ago(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return roundDur(time.Since(*t))
}

func agoEN(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return roundDurEN(time.Since(*t))
}

func (s *DRService) answers(r *DRReadiness) {
	h := r.Backup
	lastBackupTR, lastBackupEN := "yedek yok", "no backup"
	if h != nil && h.LastSuccessAt != nil {
		lastBackupTR = fmt.Sprintf("son doğrulanmış yedek %s önce, uzak kopya: %s", ago(h.LastSuccessAt), map[bool]string{true: "var", false: "yok"}[h.Offsite])
		lastBackupEN = fmt.Sprintf("last backup %s ago, off-site copy: %s", agoEN(h.LastSuccessAt), map[bool]string{true: "yes", false: "no"}[h.Offsite])
	}
	rtoTR, rtoEN := "", ""
	if h != nil && h.MeasuredRTOMin != nil {
		switch h.MeasuredRTOScope {
		case "full":
			rtoTR = fmt.Sprintf(" Ölçülen tam geri dönüş süresi (tatbikat): %s dk, hedef: %d dk.", decTR(*h.MeasuredRTOMin, 1), h.RTOTargetMin)
			rtoEN = fmt.Sprintf(" Measured full recovery time (drill): %s min, target: %d min.", decEN(*h.MeasuredRTOMin, 1), h.RTOTargetMin)
		case "log_restore":
			rtoTR = fmt.Sprintf(" Ölçülen log verisi geri yükleme süresi (bu sunucuda, tam doğrulama): %s dk, hedef: %d dk; başka sunucuya (DR) tam geri dönüş daha uzun sürer, tatbikatla ölçün.", decTR(*h.MeasuredRTOMin, 1), h.RTOTargetMin)
			rtoEN = fmt.Sprintf(" Measured log-data restore time (on this server, full verification): %s min, target: %d min; a full recovery onto another (DR) server takes longer, measure it with a drill.", decEN(*h.MeasuredRTOMin, 1), h.RTOTargetMin)
		default:
			rtoTR = fmt.Sprintf(" Ölçülen geri yükleme süresi yalnız üst veri (PostgreSQL) içindir: %s dk, hedef: %d dk; log verisiyle tam süre için tatbikat kaydedin.", decTR(*h.MeasuredRTOMin, 1), h.RTOTargetMin)
			rtoEN = fmt.Sprintf(" The measured restore time covers metadata (PostgreSQL) only: %s min, target: %d min; record a drill for the full time including log data.", decEN(*h.MeasuredRTOMin, 1), h.RTOTargetMin)
		}
	}
	// The zone answer is also the detail of the zone_tolerance check: short sentences, one fact each.
	switch r.ZoneTolerance {
	case "full":
		r.AnswerZone = L("Evet. Beyan edilen çoğaltmalar canlı yoklandı. Tek bölge kaybında kritik işlevler başka bölgede sürer.",
			"Yes. The declared replicas were probed live. Critical functions continue in another zone after a single-zone loss.")
	case "partial":
		r.AnswerZone = L("Kısmen. Veri ve üst veri başka bölgede korunuyor. Bazı işlevler bölge kaybında durur, örneğin log toplama. Ayrıntı bölge simülasyonundadır.",
			"Partially. Data and metadata survive in another zone. Some functions stop on a zone loss, such as log collection. See the per-zone simulation.")
	default:
		single := len(r.ZoneFailures) <= 1
		why := "Bileşenler birden fazla bölgede ama kritik bileşenlerin başka bölgede canlı çoğaltması yok."
		whyEN := "Components span several zones, but critical ones have no live replica elsewhere."
		if single {
			why = "Tüm bileşenler tek bölgede çalışıyor."
			whyEN = "All components run in a single zone."
		}
		backupTR, backupEN := "Yedek yok.", "There is no backup."
		if h != nil && h.LastSuccessAt != nil {
			backupTR = fmt.Sprintf("Son doğrulanmış yedek %s önce. Uzak kopya: %s.", ago(h.LastSuccessAt), map[bool]string{true: "var", false: "yok"}[h.Offsite])
			backupEN = fmt.Sprintf("Last backup %s ago. Off-site copy: %s.", agoEN(h.LastSuccessAt), map[bool]string{true: "yes", false: "no"}[h.Offsite])
		}
		shortTR, shortEN := drRTOShort(h)
		r.AnswerZone = L("Hayır. "+why+" O bölge kaybedilirse hizmet durur. Kurtarma yalnız yedekten geri yüklemeyledir. "+backupTR+shortTR,
			"No. "+whyEN+" Losing that zone stops the service. Recovery is only by restoring from backup. "+backupEN+shortEN)
	}
	switch r.DRMode {
	case "active":
		r.AnswerDR = L("Evet: başka bölgede canlı çoğaltmalar var ve bölge kaybı simülasyonu bunları kullanıyor.", "Yes: live replicas exist in another zone and the zone-loss simulation relies on them.")
	case "standby":
		r.AnswerDR = L("Kısmen (sıcak bekleme): başka bölgede bir bekleme sunucusu çalışıyor ve birincilin yedekleriyle beslenir; devralma elle yapılır, veri kaybı en fazla son yedeğin yaşı kadardır ("+lastBackupTR+")."+rtoTR,
			"Partially (warm standby): a standby server runs in another zone and is fed from the primary's backups; failover is manual and data loss is at most the age of the last backup ("+lastBackupEN+")."+rtoEN)
	case "backup":
		r.AnswerDR = L("Kısmen (soğuk DR): canlı ikinci site yok; şifreli yedekler ayrı bir konuma kopyalanıyor ve geri yükleme provasıyla doğrulanıyor ("+lastBackupTR+")."+rtoTR,
			"Partially (cold DR): there is no live second site; encrypted backups are copied to a separate location and validated by restore drills ("+lastBackupEN+")."+rtoEN)
	default:
		r.AnswerDR = L("Hayır: uzak kopyası olan, doğrulanmış bir yedek yok; sistem kaybında kurtarma garanti edilemez.", "No: there is no verified backup with an off-site copy; recovery cannot be guaranteed after losing the system.")
	}
}

// drRTOShort: the measured restore time as short sentences (leading space), or empty when nothing was measured.
func drRTOShort(h *BackupHeadline) (tr, en string) {
	if h == nil || h.MeasuredRTOMin == nil {
		return "", ""
	}
	m, target := *h.MeasuredRTOMin, h.RTOTargetMin
	switch h.MeasuredRTOScope {
	case "full":
		return fmt.Sprintf(" Ölçülen tam geri dönüş süresi %s dk. Hedef %d dk.", decTR(m, 1), target),
			fmt.Sprintf(" Measured full recovery time: %s min. Target: %d min.", decEN(m, 1), target)
	case "log_restore":
		return fmt.Sprintf(" Log verisi bu sunucuda %s dk'da geri yüklendi. Hedef %d dk. Başka sunucuya geri dönüş daha uzun sürer. Bunu tatbikatla ölçün.", decTR(m, 1), target),
			fmt.Sprintf(" Log data was restored on this server in %s min. Target: %d min. Recovery onto another server takes longer. Measure it with a drill.", decEN(m, 1), target)
	}
	return fmt.Sprintf(" Üst veri (PostgreSQL) %s dk'da geri yüklendi. Bu süre yalnız üst veri içindir. Hedef %d dk. Log verisiyle tam süre için tatbikat kaydedin.", decTR(m, 1), target),
		fmt.Sprintf(" Metadata (PostgreSQL) was restored in %s min. That time covers metadata only. Target: %d min. Record a drill for the full time with log data.", decEN(m, 1), target)
}

func (s *DRService) checks(r *DRReadiness) {
	add := func(c AssuranceCheck) { r.Checks = append(r.Checks, c) }
	h := r.Backup
	if r.Configured {
		add(AssuranceCheck{Key: "topology_declared", Status: "pass", Title: L("Topoloji (bölge/çoğaltma) beyan edilmiş", "Topology (zones/replicas) declared"),
			Detail: L(fmt.Sprintf("%d bölge, %d çoğaltma beyan edildi.", len(r.Topology.Zones), len(r.Topology.Replicas)), fmt.Sprintf("%s, %s declared.", enCount(len(r.Topology.Zones), "zone", "zones"), enCount(len(r.Topology.Replicas), "replica", "replicas")))})
	} else {
		add(AssuranceCheck{Key: "topology_declared", Status: "warn", Title: L("Topoloji (bölge/çoğaltma) beyan edilmiş", "Topology (zones/replicas) declared"),
			Detail: L("Topoloji beyan edilmemiş. Tüm bileşenler tek bölgede sayılıyor. Gerçek yerleşimi Topoloji sekmesinden girin.", "No topology is declared. All components count as one zone. Enter the real placement in the Topology tab.")})
	}
	switch r.ZoneTolerance {
	case "full":
		add(AssuranceCheck{Key: "zone_tolerance", Status: "pass", Title: L("Bölge kaybında hizmet devam ediyor", "Service continues on zone loss"), Detail: r.AnswerZone})
	case "partial":
		add(AssuranceCheck{Key: "zone_tolerance", Status: "warn", Title: L("Bölge kaybında hizmet devam ediyor", "Service continues on zone loss"), Detail: r.AnswerZone})
	default:
		st := "warn"
		if r.DRMode == "none" {
			st = "fail"
		}
		add(AssuranceCheck{Key: "zone_tolerance", Status: st, Title: L("Bölge kaybında hizmet devam ediyor", "Service continues on zone loss"), Detail: r.AnswerZone})
	}
	for _, in := range r.Instances {
		if in.Role == "replica" && in.Up && in.ReplicationVerified != nil && !*in.ReplicationVerified {
			add(AssuranceCheck{Key: "replica_unverified_" + in.ID, Status: "fail", Evidence: in, Title: L("Çoğaltma gerçekten çalışıyor: "+in.NameLoc.TR, "Replication actually works: "+in.NameLoc.EN),
				Detail: L(fmt.Sprintf("%s (%s) ulaşılabilir. Birincilde çalışan bir çoğaltma görülmedi. Bu kopya bölge kaybı hesabında sayılmaz. %s", in.NameLoc.TR, in.Endpoint, in.locReplDetail().TR),
					fmt.Sprintf("%s (%s) is reachable. No working replication was seen on the primary. It is left out of the zone-loss simulation. %s", in.NameLoc.EN, in.Endpoint, in.locReplDetail().EN))})
		}
		if in.Role == "replica" && !in.Up {
			add(AssuranceCheck{Key: "replica_down_" + in.ID, Status: "fail", Evidence: in, Title: L("Beyan edilen çoğaltma ulaşılabilir: "+in.NameLoc.TR, "Declared replica reachable: "+in.NameLoc.EN),
				Detail: L(fmt.Sprintf("%s (%s) yoklamaya yanıt vermedi. %s", in.NameLoc.TR, in.Endpoint, in.locDetail().TR), fmt.Sprintf("%s (%s) did not answer the probe. %s", in.NameLoc.EN, in.Endpoint, in.locDetail().EN))})
		}
	}
	if h != nil {
		switch {
		case h.LastSuccessAt == nil:
			add(AssuranceCheck{Key: "backup_recent", Status: "fail", Title: L("Başarılı yedek yok", "No successful backup"), Detail: L("Başarılı yedek yok.", "There is no successful backup.")})
		case h.AgeMinutes <= int64(h.RPOTargetMin):
			add(AssuranceCheck{Key: "backup_recent", Status: "pass", Title: L("Yedek RPO hedefi içinde", "Backup within RPO target"),
				Detail: L(fmt.Sprintf("Son yedek %s önce (hedef: %d dk).", ago(h.LastSuccessAt), h.RPOTargetMin), fmt.Sprintf("Last backup %s ago (target: %d min).", agoEN(h.LastSuccessAt), h.RPOTargetMin))})
		default:
			add(AssuranceCheck{Key: "backup_recent", Status: "fail", Title: L("Son yedek RPO hedefini aştı", "The last backup exceeds the RPO target"),
				Detail: L(fmt.Sprintf("Son yedek %s önce: RPO hedefi (%d dk) aşıldı.", ago(h.LastSuccessAt), h.RPOTargetMin), fmt.Sprintf("Last backup %s ago: RPO target (%d min) exceeded.", agoEN(h.LastSuccessAt), h.RPOTargetMin))})
		}
		if h.Offsite {
			add(AssuranceCheck{Key: "offsite", Status: "pass", Title: L("Yedek ayrı bir konuma (uzak kopya) yazılıyor", "Backups are copied to a separate location"), Detail: L("Son başarılı yedek yedek yerine yazıldı. Yedek yeri kilitli depo, SFTP ya da S3'tür.", "The last successful backup reached the backup location. That is the locked store, SFTP or S3.")})
		} else {
			add(AssuranceCheck{Key: "offsite", Status: "warn", Title: L("Yedek yalnız bu sunucunun diskinde", "Backups exist only on this server's disk"), Detail: L("Yedekler yalnız bu makinenin diskinde. Makine kaybolursa yedekler de kaybolur. Yedek yerini Yedek ayarlarından seçin.", "Backups exist only on this machine's disk. Losing the machine loses the backups. Choose a backup location in Backup settings.")})
		}
		if h.ClickHouseLast != nil {
			add(AssuranceCheck{Key: "clickhouse_backup", Status: "pass", Title: L("Log verisi (ClickHouse) yedekleniyor", "Log data (ClickHouse) is backed up"), Detail: L(fmt.Sprintf("Son ClickHouse yedeği %s önce.", ago(h.ClickHouseLast)), fmt.Sprintf("Last ClickHouse backup %s ago.", agoEN(h.ClickHouseLast)))})
		} else {
			add(AssuranceCheck{Key: "clickhouse_backup", Status: "warn", Title: L("Log verisi (ClickHouse) yedekleniyor", "Log data (ClickHouse) is backed up"), Detail: L("ClickHouse için başarılı yedek yok. Toplanan log verisi yedeklerin kapsamında değil.", "There is no successful ClickHouse backup. Collected log data is not in the backups.")})
		}
	}
	if d := r.LastRestoreDrill; d != nil {
		st := "pass"
		if d.Result != "pass" {
			st = "fail"
		} else if time.Since(d.At) > 45*24*time.Hour {
			st = "warn"
		}
		add(AssuranceCheck{Key: "restore_drill", Status: st, Title: L("Geri yükleme provası düzenli ve başarılı", "Restore drills are regular and successful"),
			Detail: L(fmt.Sprintf("Son prova %s önce, sonuç: %s.", roundDur(time.Since(d.At)), drillResultTR(d.Result)), fmt.Sprintf("Last drill %s ago, result: %s.", roundDurEN(time.Since(d.At)), drillResultEN(d.Result)))})
	} else {
		add(AssuranceCheck{Key: "restore_drill", Status: "warn", Title: L("Geri yükleme provası düzenli ve başarılı", "Restore drills are regular and successful"), Detail: L("Henüz geri yükleme provası yapılmadı.", "No restore drill has been performed yet.")})
	}
	if h != nil && h.MeasuredRTOMin != nil {
		st := "pass"
		if *h.MeasuredRTOMin > float64(h.RTOTargetMin) {
			st = "fail"
		}
		detail := L(fmt.Sprintf("Üst veri geri yüklemesi %s dk sürdü. Hedef %d dk. Bu süre yalnız PostgreSQL'i kapsar. Log verisiyle tam süre için Tatbikatlar sekmesinden tatbikat kaydedin.", decTR(*h.MeasuredRTOMin, 1), h.RTOTargetMin),
			fmt.Sprintf("Metadata restore took %s min. Target: %d min. This covers PostgreSQL only. Time it with log data: record a drill in the Drills tab.", decEN(*h.MeasuredRTOMin, 1), h.RTOTargetMin))
		switch h.MeasuredRTOScope {
		case "full":
			detail = L(fmt.Sprintf("Son tam geri dönüş tatbikatı %s dk sürdü. Hedef %d dk.", decTR(*h.MeasuredRTOMin, 1), h.RTOTargetMin),
				fmt.Sprintf("The last full recovery drill took %s min. Target: %d min.", decEN(*h.MeasuredRTOMin, 1), h.RTOTargetMin))
		case "log_restore":
			detail = L(fmt.Sprintf("Log yedeğinin doğrulaması bu sunucuda %s dk sürdü. Hedef %d dk. Başka sunucuya geri dönüş kopyalama ve servis başlatmayı da içerir. Tatbikatlar sekmesinden tam tatbikat kaydedin.", decTR(*h.MeasuredRTOMin, 1), h.RTOTargetMin),
				fmt.Sprintf("Verifying the log backup took %s min on this server. Target: %d min. Recovery onto another server also copies data and starts services. Record a full drill in the Drills tab.", decEN(*h.MeasuredRTOMin, 1), h.RTOTargetMin))
			if st == "pass" {
				st = "warn" // the duration on the same server does not replace a return to another server
			}
		default:
			if st == "pass" {
				st = "warn" // "RTO on target" cannot be said without the log data being measured
			}
		}
		add(AssuranceCheck{Key: "rto", Status: st, Title: L("Ölçülen geri yükleme süresi (RTO) hedefte", "Measured restore time (RTO) within target"), Detail: detail})
	}
	if len(r.Topology.Replicas) > 0 {
		if d := r.LastFailoverDrill; d != nil && time.Since(d.At) < 400*24*time.Hour {
			add(AssuranceCheck{Key: "failover_drill", Status: map[bool]string{true: "pass", false: "warn"}[d.Result == "pass"], Title: L("Yük devretme (failover) tatbikatı yapılmış", "Failover drill performed"),
				Detail: L(fmt.Sprintf("Son tatbikat %s önce, sonuç: %s.", roundDur(time.Since(d.At)), drillResultTR(d.Result)), fmt.Sprintf("Last drill %s ago, result: %s.", roundDurEN(time.Since(d.At)), drillResultEN(d.Result)))})
		} else {
			add(AssuranceCheck{Key: "failover_drill", Status: "warn", Title: L("Yük devretme (failover) tatbikatı yapılmış", "Failover drill performed"), Detail: L("Çoğaltma beyan edilmiş. Son bir yılda yük devretme tatbikatı kaydı yok.", "Replicas are declared. No failover drill is on record for the last year.")})
		}
	}
}
