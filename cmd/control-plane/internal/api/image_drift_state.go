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

// Per-node "image drift" (2.0.104): a QubeSight container running with an image other than the one written in the configuration (.env) for a service.
// Lab (2026-11-18): the source node's assistant had stayed on control-plane:2.0.80 while the rest of the system was on 2.0.103; the patch
// never recreated the assistant (update service fix: companions.go). This check makes every drift of the same kind visible.
//
// The update service (only on the install.sh node, where the docker socket is) returns the image_drift list in the /v1/state response. That node's
// control-plane reads it every 2 min and writes "image_drift:<node>" to system_settings; whichever node the alert engine runs on, it reads
// the last 10 minutes of state of all nodes (the same method as vector_config_state.go). While a patch is in progress, drift is not written.

const (
	settingImageDriftPrefix = "image_drift:"
	imageDriftEvery         = 2 * time.Minute
	imageDriftFresh         = 10 * time.Minute
	imageDriftKeep          = 24 * time.Hour
)

var imageDriftKeyPattern = strings.ReplaceAll(settingImageDriftPrefix, "_", `\_`) + "%"

type imageDriftItem struct {
	Service    string `json:"service"`
	Container  string `json:"container"`
	Running    string `json:"running"`
	Configured string `json:"configured"`
}

type imageDriftState struct {
	Node  string           `json:"node"`
	At    time.Time        `json:"at"`
	Drift []imageDriftItem `json:"drift,omitempty"`
}

// fetchUpdaterDrift reads it; if there is no update service ok=false (no check on this node), if a patch is in progress an empty list.
func fetchUpdaterDrift(ctx context.Context) ([]imageDriftItem, bool) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("UPDATER_URL")), "/")
	token := strings.TrimSpace(os.Getenv("UPDATER_API_TOKEN"))
	if base == "" || token == "" {
		return nil, false
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, base+"/v1/state", nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var st struct {
		CurrentRun *json.RawMessage `json:"current_run"`
		ImageDrift []imageDriftItem `json:"image_drift"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return nil, false
	}
	if st.CurrentRun != nil && string(*st.CurrentRun) != "null" {
		return nil, true
	}
	return st.ImageDrift, true
}

// startImageDriftBeat writes the image drift if this node has an update service.
func (a *Assurance) startImageDriftBeat(ctx context.Context) {
	db := a.pg()
	if db == nil || strings.TrimSpace(os.Getenv("UPDATER_URL")) == "" {
		return
	}
	node := vectorCfgNode()
	beat := func() {
		drift, ok := fetchUpdaterDrift(ctx)
		if !ok {
			return // could not be read: the old record loses its freshness, the alert does not decide
		}
		writeImageDriftState(ctx, db, imageDriftState{Node: node, At: time.Now().UTC(), Drift: drift})
	}
	go func() {
		beat()
		t := time.NewTicker(imageDriftEvery)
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

func writeImageDriftState(ctx context.Context, db *sql.DB, st imageDriftState) {
	raw, _ := json.Marshal(st)
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := db.ExecContext(wctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingImageDriftPrefix+st.Node, string(raw)); err != nil && ctx.Err() == nil {
		log.Printf("[image-drift] could not write the state: %v", err)
		return
	}
	_, _ = db.ExecContext(wctx, `DELETE FROM system_settings WHERE key LIKE $1 AND updated_at < NOW() - make_interval(secs => $2)`,
		imageDriftKeyPattern, imageDriftKeep.Seconds())
}

func readImageDriftStates(ctx context.Context, db *sql.DB) ([]imageDriftState, error) {
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT value FROM system_settings WHERE key LIKE $1`, imageDriftKeyPattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []imageDriftState
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var s imageDriftState
		if json.Unmarshal(raw, &s) == nil && !s.At.IsZero() {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

// imageDriftMatches produces a single alert (medium severity) for every node that reported drift in the last 10 min.
func imageDriftMatches(states []imageDriftState, now time.Time) []Match {
	sort.Slice(states, func(i, j int) bool { return states[i].Node < states[j].Node })
	var ms []Match
	for _, s := range states {
		if len(s.Drift) == 0 || now.Sub(s.At) > imageDriftFresh {
			continue
		}
		var tr, en []string
		for _, d := range s.Drift {
			tr = append(tr, fmt.Sprintf("%s (%s) %s imajında çalışıyor, yapılandırmada %s yazılı", d.Service, d.Container, d.Running, d.Configured))
			en = append(en, fmt.Sprintf("%s (%s) runs %s, the configuration says %s", d.Service, d.Container, d.Running, d.Configured))
		}
		sumTR := strings.Join(tr, "; ") + ". Servis bir sonraki güncellemede yeni imaja taşınır; hemen düzeltmek için o düğümde servisi yeniden oluşturun."
		sumEN := strings.Join(en, "; ") + ". The service moves to the configured image on the next update; recreate it on that node to fix it now."
		fp, title, titleEN := "component|image-drift", "Bileşen eski imajda: yapılandırmayla uyuşmuyor", "Component on a stale image: does not match the configuration"
		if s.Node != "" {
			fp += "@" + s.Node
			title += " (" + s.Node + ")"
			titleEN += " (" + s.Node + ")"
		}
		ms = append(ms, Match{
			Fingerprint: fp, Severity: "medium", Title: title, Summary: sumTR, TitleEN: titleEN, SummaryEN: sumEN, Count: int64(len(s.Drift)),
			Evidence: map[string]any{"check": "image_drift", "node": s.Node, "drift": s.Drift, "observed_at": s.At},
			Fields:   []notify.Field{{Name: "Düğüm", Value: s.Node, ValueEN: s.Node}, {Name: "Sorun", Value: sumTR, ValueEN: sumEN}},
		})
	}
	return ms
}
