// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// A service whose run stopped AFTER the point of no return is on the target while its last check has not passed (ClickHouse: the health gate failed on the new
// version). Its version and image say "current", so the probe alone would call it not behind and the screen would refuse a new start. This small record is what says
// "update done, final check did not pass": the probe marks the row unfinished and the next start runs only the check and the cleanup (infraupg.Plan.Verify).
// Redpanda needs no record: its runner keeps its own saved state. The record is written when a run ends that way and removed when the check passes or the step is
// rolled back; it is never the reason to touch a service that is behind (the probe looks at it only when the service is not).

type infraMark struct {
	RunID   string `json:"run_id"`
	At      string `json:"at"`
	Step    string `json:"step,omitempty"`
	TR      string `json:"tr,omitempty"`
	EN      string `json:"en,omitempty"`
	Service string `json:"service"`
}

var unfinishedMu sync.Mutex

func (e *Engine) unfinishedFile() string { return filepath.Join(e.Store.Dir, "infra-unfinished.json") }

func (e *Engine) loadUnfinished() map[string]infraMark {
	unfinishedMu.Lock()
	defer unfinishedMu.Unlock()
	return e.readUnfinished()
}

func (e *Engine) readUnfinished() map[string]infraMark {
	out := map[string]infraMark{}
	if e.Store == nil {
		return out
	}
	if b, err := os.ReadFile(e.unfinishedFile()); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// hasUnfinished says whether the service's last run stopped after the point of no return and has not been closed.
func (e *Engine) hasUnfinished(id infraupg.ServiceID) bool {
	_, ok := e.loadUnfinished()[string(id)]
	return ok
}

// setUnfinished writes (m != nil) or removes (m == nil) the record of a service. A write error is returned so the caller can log it; the run itself is never failed by it.
func (e *Engine) setUnfinished(id infraupg.ServiceID, m *infraMark) error {
	if e.Store == nil {
		return nil
	}
	unfinishedMu.Lock()
	defer unfinishedMu.Unlock()
	all := e.readUnfinished()
	if m == nil {
		if _, ok := all[string(id)]; !ok {
			return nil
		}
		delete(all, string(id))
	} else {
		m.Service = string(id)
		if m.At == "" {
			m.At = time.Now().UTC().Format(time.RFC3339)
		}
		all[string(id)] = *m
	}
	return writeJSON(e.unfinishedFile(), all, 0o600)
}
