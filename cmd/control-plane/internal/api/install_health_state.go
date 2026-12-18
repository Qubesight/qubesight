// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
)

// The "installation directory missing" alert (2.0.140 nodefix item 8, rule health-install-dir; the same in Community and Enterprise builds).
// Lab incident 2026-12-09: the installation directory of a running node was deleted by hand; since the containers kept running nothing was visible, but
// the next restart, update or container recreation would have been unable to bring the node up.
//
// The update service (only on the install.sh node; it mounts the installation directory into itself at the same path) returns install_dir and
// install_missing (required files and bind-mount paths not found in the installation directory) in the /v1/state response (updater/install_health.go). That node's
// control-plane reads it every 2 min and writes "install_health:<node>" to system_settings; whichever node the alert engine runs on, it reads the last 10 minutes of state of
// all nodes (the same method as image_drift_state.go): the rule is evaluated per node, the node name is in the alert.

const (
	settingInstallHealthPrefix = "install_health:"
	installHealthEvery         = 2 * time.Minute
	installHealthFresh         = 10 * time.Minute
	// A record is kept 30 days: a node that reported before and then goes silent must stay known as "reported before" (2.0.140 lab5, B1) for the
	// "report stopped" alarm; a node that left the cluster is not in the expected list, so its old record never alarms.
	installHealthKeep   = 30 * 24 * time.Hour
	installHealthRuleID = "health-install-dir"
)

var installHealthKeyPattern = strings.ReplaceAll(settingInstallHealthPrefix, "_", `\_`) + "%"

type installHealthState struct {
	Node    string    `json:"node"`
	At      time.Time `json:"at"`
	Dir     string    `json:"dir"`
	Missing []string  `json:"missing,omitempty"`
	// Via: who looked. Empty: the node's own updater service; "cluster": the source node's control plane over the cluster SSH connection
	// (2.0.140 lab5, B1: wizard-installed nodes run no updater, so nobody on the node itself can see the install directory).
	Via string `json:"via,omitempty"`
}

// installHealthExpected returns the nodes that must report (cluster members running the full stack). Empty on a single server and in the
// Community build: there the rule only judges what was reported, as before. A variable so tests can set it in both builds.
var installHealthExpected = func(ctx context.Context, db *sql.DB) []string {
	spec, ok, err := loadClusterSpec(ctx, db)
	if err != nil || !ok || spec == nil {
		return nil
	}
	return clusterFullMemberNames(spec)
}

// fetchUpdaterInstallHealth reads it; if there is no update service or it does not respond ok=false (no decision in this round).
func fetchUpdaterInstallHealth(ctx context.Context) (dir string, missing []string, ok bool) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("UPDATER_URL")), "/")
	token := strings.TrimSpace(os.Getenv("UPDATER_API_TOKEN"))
	if base == "" || token == "" {
		return "", nil, false
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, base+"/v1/state", nil)
	if err != nil {
		return "", nil, false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, false
	}
	var st struct {
		InstallDir     string   `json:"install_dir"`
		InstallMissing []string `json:"install_missing"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return "", nil, false
	}
	return st.InstallDir, st.InstallMissing, true
}

// startInstallHealthBeat writes the installation directory state if this node has an update service.
func (a *Assurance) startInstallHealthBeat(ctx context.Context) {
	db := a.pg()
	if db == nil || strings.TrimSpace(os.Getenv("UPDATER_URL")) == "" {
		return
	}
	node := vectorCfgNode()
	beat := func() {
		dir, miss, ok := fetchUpdaterInstallHealth(ctx)
		if !ok || dir == "" {
			return // could not be read: the old record loses its freshness, the alert does not decide
		}
		writeInstallHealthState(ctx, db, installHealthState{Node: node, At: time.Now().UTC(), Dir: dir, Missing: miss})
	}
	go func() {
		beat()
		t := time.NewTicker(installHealthEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				beat()
			}
		}
	}()
}

func writeInstallHealthState(ctx context.Context, db *sql.DB, st installHealthState) {
	raw, _ := json.Marshal(st)
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := db.ExecContext(wctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingInstallHealthPrefix+st.Node, string(raw)); err != nil && ctx.Err() == nil {
		log.Printf("[install-health] could not write the state: %v", err)
		return
	}
	_, _ = db.ExecContext(wctx, `DELETE FROM system_settings WHERE key LIKE $1 AND updated_at < NOW() - make_interval(secs => $2)`,
		installHealthKeyPattern, installHealthKeep.Seconds())
}

func readInstallHealthStates(ctx context.Context, db *sql.DB) ([]installHealthState, error) {
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT value FROM system_settings WHERE key LIKE $1`, installHealthKeyPattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []installHealthState
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var s installHealthState
		if json.Unmarshal(raw, &s) == nil && !s.At.IsZero() {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

// installHealthMatches: a single alert (high severity) for every node that reported a missing required path in the last 10 min. When the node returns (the paths come
// back) the missing list is emptied by the next write and the alert resolves on its own.
//
// expected (cluster members): a member with no fresh report gets its own state instead of silence: never reported = information only (silent
// "info" alert: visible in the list, nothing sent); reported before and stopped = a medium alarm.
func installHealthMatches(states []installHealthState, expected []string, now time.Time) []Match {
	sort.Slice(states, func(i, j int) bool { return states[i].Node < states[j].Node })
	var ms []Match
	byNode := map[string]installHealthState{}
	for _, s := range states {
		byNode[s.Node] = s
	}
	exp := append([]string(nil), expected...)
	sort.Strings(exp)
	for _, n := range exp {
		s, seen := byNode[n]
		switch {
		case !seen:
			ms = append(ms, Match{
				Fingerprint: "install_dir_noreport|" + n, Severity: "info", Count: 1, Silent: true,
				Title: "Kurulum dizini raporu yok: " + n, TitleEN: "No install directory report: " + n,
				Summary:   n + " düğümünden henüz kurulum dizini raporu gelmedi (yeni katılmış ya da bu sürümle ilk açılış olabilir; birkaç dakika içinde gelir). Bu bir arıza değildir, yalnız o düğümün kurulum dizininin izlenmediğini gösterir. Gelmezse: küme SSH bağlantısını ve düğümün erişilebilirliğini denetleyin (Sistem ve Küme → Küme).",
				SummaryEN: "No install directory report has arrived from " + n + " yet (it may have just joined or just started with this version; it arrives within a few minutes). This is not a fault, it only means that node's install directory is not being watched. If it stays: check the cluster SSH connection and the node's reachability (System and Cluster, Cluster).",
				Evidence:  map[string]any{"node": n, "state": "no_report"},
				Fields:    []notify.Field{{Name: "Düğüm", Value: n, ValueEN: n}},
			})
		case now.Sub(s.At) > installHealthFresh:
			ago := now.Sub(s.At).Round(time.Minute)
			ms = append(ms, Match{
				Fingerprint: "install_dir_silent|" + n, Severity: "medium", Count: 1,
				Title: "Kurulum dizini raporu kesildi: " + n, TitleEN: "Install directory report stopped: " + n,
				Summary:   fmt.Sprintf("%s düğümü daha önce kurulum dizini raporu veriyordu, son rapor %s önce geldi. Düğümün kurulum dizini şu an izlenmiyor. Yapılacak: düğümün açık ve ulaşılabilir olduğunu, küme SSH bağlantısının (Küme → düğüm) ve düğümde güncelleme servisinin (varsa) çalıştığını denetleyin; düğüm kalıcı olarak gittiyse kümeden çıkarın.", n, ago),
				SummaryEN: fmt.Sprintf("%s used to report its install directory; the last report arrived %s ago. The node's install directory is not being watched now. What to do: check that the node is up and reachable, that the cluster SSH connection (Cluster, node) and the node's update service (if any) work; if the node is gone for good, remove it from the cluster.", n, ago),
				Evidence:  map[string]any{"node": n, "state": "stopped", "last_report": s.At, "dir": s.Dir},
				Fields:    []notify.Field{{Name: "Düğüm", Value: n, ValueEN: n}, {Name: "Son rapor", Value: s.At.Format(time.RFC3339), ValueEN: s.At.Format(time.RFC3339)}},
			})
		}
	}
	for _, s := range states {
		if len(s.Missing) == 0 || now.Sub(s.At) > installHealthFresh {
			continue
		}
		node := s.Node
		if node == "" {
			node = "bu sunucu"
		}
		nodeEN := s.Node
		if nodeEN == "" {
			nodeEN = "this server"
		}
		shown := s.Missing
		more := ""
		if len(shown) > 6 {
			more = fmt.Sprintf(" (+%d)", len(shown)-6)
			shown = shown[:6]
		}
		list := strings.Join(shown, ", ") + more
		if len(s.Missing) == 1 && s.Missing[0] == "." {
			list = "(dizinin kendisi)"
		}
		listEN := list
		if list == "(dizinin kendisi)" {
			listEN = "(the directory itself)"
		}
		sumTR := fmt.Sprintf("%s düğümünün kurulum dizini (%s) eksik: %s bulunamıyor. Konteynerler şu an çalışıyor olabilir, ama bir sonraki yeniden başlatma, güncelleme ya da konteyner yeniden oluşturma düğümü AÇAMAZ. "+
			"Yapılacak: dizini silmeyin; yedeğinden ya da aynı sürümün kurulum paketinden geri getirin (./install.sh aynı dizinde mevcut .env ve secrets/ ile çalışır, verilere dokunmaz). Dizin yoksa düğümü kümenin canlı üyelerinden yeniden kurun (Küme → düğüm → Yerine dönme takımı, docs/CLUSTER.md).", node, s.Dir, list)
		sumEN := fmt.Sprintf("The install directory of %s (%s) is incomplete: %s cannot be found. The containers may still be running, but the next restart, update or container re-creation will NOT be able to start the node. "+
			"What to do: do not delete the directory; restore it from a backup or from the install package of the same version (./install.sh in the same directory reuses the existing .env and secrets/ and does not touch the data). If the directory is gone, rebuild the node from the live members of the cluster (Cluster, node, Rejoin kit, docs/CLUSTER.md).", nodeEN, s.Dir, listEN)
		ms = append(ms, Match{
			Fingerprint: "install_dir|" + s.Node, Severity: "high", Count: int64(len(s.Missing)),
			Title: "Kurulum dizini eksik: " + node, TitleEN: "Install directory incomplete: " + nodeEN,
			Summary: sumTR, SummaryEN: sumEN,
			Evidence: map[string]any{"node": s.Node, "dir": s.Dir, "missing": s.Missing, "observed_at": s.At},
			Fields: []notify.Field{{Name: "Düğüm", Value: node, ValueEN: nodeEN}, {Name: "Dizin", Value: s.Dir, ValueEN: s.Dir},
				{Name: "Eksik", Value: list, ValueEN: listEN}},
		})
	}
	return ms
}

// evalHealthInstallDir is the health_install_dir rule: one alert per node from the latest state of all nodes.
func evalHealthInstallDir(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	states, err := readInstallHealthStates(ctx, e.asr().pg())
	if err != nil {
		return evalResult{}, err
	}
	return stateful(installHealthMatches(states, installHealthExpected(ctx, e.asr().pg()), ec.Now.UTC())), nil
}
