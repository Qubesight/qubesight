// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/identnorm"
)

// wireDirectoryNorm connects the name normalisation rule to the directory resolver (kept in memory for a short time). The rule is an install setting
// (person_ticket_settings.name_rule); the account directory (Community) reads it independently of tickets: unlicensed an official build and the source build
// resolve database account names the same way (OSS phase B round 4, row 9).
func (a *Assurance) wireDirectoryNorm() {
	if a.Directory == nil {
		return
	}
	var mu sync.Mutex
	var at time.Time
	var cached identnorm.Rule
	a.Directory.Norm = func(ctx context.Context) identnorm.Rule {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(at) < 30*time.Second {
			return cached
		}
		at = time.Now()
		cached = identnorm.Rule{}
		if db := a.pg(); db != nil {
			var raw string
			if err := db.QueryRowContext(ctx, `SELECT name_rule FROM person_ticket_settings WHERE id = 0`).Scan(&raw); err == nil && raw != "" {
				_ = json.Unmarshal([]byte(raw), &cached) // corrupt record: the rule is ignored
			}
		}
		return cached
	}
}
