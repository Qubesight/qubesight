// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/qubesight/control-plane/internal/identnorm"
	"github.com/qubesight/control-plane/internal/ldaplookup"
	"time"
)

// newLDAPLooker builds the bounded lookup with the current LDAP setting (ok=false if LDAP is off).
func (a *Assurance) newLDAPLooker(rule identnorm.Rule) (*ldaplookup.Looker, bool) {
	cfg, on := a.ldapForDirectory()
	if !on {
		return nil, false
	}
	if cfg.TimeoutSeconds <= 0 || cfg.TimeoutSeconds > planLDAPTimeoutSeconds {
		cfg.TimeoutSeconds = planLDAPTimeoutSeconds
	}
	rj, _ := json.Marshal(rule)
	sum := sha256.Sum256([]byte(cfg.URL + "\x00" + cfg.BaseDN + "\x00" + cfg.UserFilter + "\x00" + cfg.BindDN + "\x00" + cfg.EmailAttr + "\x00" + cfg.DisplayNameAttr + "\x00" + string(rj)))
	return &ldaplookup.Looker{L: cfg, Cache: ldapLookupCache, Fingerprint: hex.EncodeToString(sum[:8]), Rule: rule, Limits: ldaplookup.Limits{
		PerLookup: time.Duration(planLDAPTimeoutSeconds+1) * time.Second, Budget: ldaplookup.DefaultBudget, Cap: ldaplookup.DefaultCap}}, true
}

// ldapLookupCache: a small process-wide cache (per node).
var ldapLookupCache = ldaplookup.NewCache()

// planLDAPTimeout: the upper bound of a single search (connection + operation) in a plan/bulk action; if the time in the configuration is shorter, that applies.
const planLDAPTimeoutSeconds = 4
