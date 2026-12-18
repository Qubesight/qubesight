// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// The standing notice of "Update infrastructure" (2.0.141, docs/plans/INFRA_UPGRADE_MECHANISM.md): while any infrastructure service of this installation is
// behind the release (the vendor image it runs is older than the one this release ships, or its start script is), every administrator sees a notice that
// cannot be dismissed (ui InfraBehindBanner), the Assurance Center gets an item (infraBehindItem) and the screen is one click away. A security update that
// reaches the application but not the components under it is the gap this closes: an administrator who updated from 2.0.140 learns that ClickHouse, Redpanda
// and Vector still run their old versions, and what bringing them up costs.
//
// The notice is the Notice of the overview the engine builds (infraupg.BehindNotice): the same words on the screen, the banner and the scorecard. A Community
// build shows it for the single-server services too (the update service answers for them); a cluster (Enterprise) answers from the cluster overview.

const infraNoticeTTL = 3 * time.Minute

type infraNoticeCache struct {
	mu    sync.Mutex
	n     infraupg.Notice
	known bool
	at    time.Time
}

// InfraNotice returns the current notice; known is false when it could not be read (no update service, not reachable): the banner then says nothing and the
// scorecard item stays out, because "unknown" is not "behind". The answer is cached for a few minutes (a read costs a few container commands).
func (a *Assurance) InfraNotice(ctx context.Context) (infraupg.Notice, bool) {
	c := &a.infraNote
	c.mu.Lock()
	n, known, at := c.n, c.known, c.at
	c.mu.Unlock()
	if !at.IsZero() && time.Since(at) < infraNoticeTTL {
		return n, known
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	fresh, ok := a.infraClusterNotice(ctx)
	if !ok {
		fresh, ok = a.infraSingleNotice(ctx)
	}
	if !ok && known && !at.IsZero() {
		fresh, ok = n, true // the last answer stands until a read succeeds (the update service restarts during its own update)
	}
	c.mu.Lock()
	c.n, c.known, c.at = fresh, ok, time.Now()
	c.mu.Unlock()
	return fresh, ok
}

// infraNoticeInvalidate drops the cache (a run finished, a start was accepted).
func (a *Assurance) infraNoticeInvalidate() {
	a.infraNote.mu.Lock()
	a.infraNote.at = time.Time{}
	a.infraNote.mu.Unlock()
}

// infraSingleNotice reads the overview of the update service of this server.
func (a *Assurance) infraSingleNotice(ctx context.Context) (infraupg.Notice, bool) {
	p := a.patchProxy
	if p == nil || p.base == "" {
		return infraupg.Notice{}, false
	}
	status, data, err := p.do(ctx, http.MethodGet, "/v1/infra", nil, -1, nil)
	if err != nil || status != http.StatusOK {
		return infraupg.Notice{}, false
	}
	var st struct {
		Overview *struct {
			Notice infraupg.Notice `json:"notice"`
		} `json:"overview"`
	}
	if json.Unmarshal(data, &st) != nil || st.Overview == nil {
		return infraupg.Notice{}, false
	}
	return st.Overview.Notice, true
}

type infraSummaryBody struct {
	infraupg.Notice
	Known     bool   `json:"known"`
	CheckedAt string `json:"checked_at,omitempty"`
}

// infraSummary: GET /api/v1/admin/infra-update/summary, what the banner of every administrator page reads.
func (p *patchAdmin) infraSummary(w http.ResponseWriter, r *http.Request) {
	n, known := p.a.InfraNotice(r.Context())
	body := infraSummaryBody{Notice: n, Known: known}
	if body.Names == nil {
		body.Names = []infraupg.ServiceID{}
	}
	if known {
		body.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, body)
}

// infraBehindItem is the Assurance Center item while a service of the infrastructure is behind the release (added only then, like the licence item).
func infraBehindItem(n infraupg.Notice) ScoreItem {
	it := ScoreItem{ID: "infra_current", Group: "continuity", Status: "warn",
		Question:    L("Altyapı bileşenleri (ClickHouse, Redpanda, Vector…) bu sürümün güvenlik güncellemelerini alıyor mu?", "Do the infrastructure components (ClickHouse, Redpanda, Vector…) receive this release's security updates?"),
		Regulations: []string{"ISO 27001 A.8.8", "PCI DSS 6.3.3"},
		Links:       []ScoreLink{link("Altyapıyı güncelle", "Update infrastructure", "/system?tab=patch")}}
	it.Answer = L(n.TR, n.EN)
	it.Facts = []ScoreFact{fact("Geride kalan bileşen", "Components behind", fmt.Sprint(len(n.Names))), factYN("Ekrandan güncellenebilir", "Can be updated from the screen", n.Actionable)}
	for _, id := range n.Names {
		if d, ok := infraupg.DefOf(id); ok {
			it.Gaps = append(it.Gaps, L(d.Title.TR, d.Title.EN))
		}
	}
	return it
}
