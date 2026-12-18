// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sort"

	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/sensitive"
)

// Alarm coverage matrix: the evidence for the question "if there is an INSERT / DELETE on a sensitive table do we get an alarm?".
// For every (sensitivity level x operation) cell the enabled rules that catch this event and the notification channels
// the alarm can reach are listed.

// CoverageCell is the coverage of a cell. Covered: there is a rule that ALWAYS produces an alarm for this event;
// Conditional: there are only rules that depend on a condition (off-hours, bulk read threshold).
type CoverageCell struct {
	Covered          bool     `json:"covered"`
	Conditional      bool     `json:"conditional"`
	Rules            []string `json:"rules"` // rule ids (unconditional)
	RuleNames        []string `json:"rule_names"`
	RuleNamesEN      []string `json:"rule_names_en"` // English names in the same order as RuleNames (Turkish name if none)
	ConditionalRules []string `json:"conditional_rules"`
	// ConditionalRuleNames / ConditionalRuleNamesEN are the names of the condition-dependent rules (in the same order as ConditionalRules).
	ConditionalRuleNames   []string `json:"conditional_rule_names"`
	ConditionalRuleNamesEN []string `json:"conditional_rule_names_en"`
	Delivering             bool     `json:"delivering"` // at least one enabled channel delivers this alarm
	Alerts30d              int64    `json:"alerts_30d"`
}

// Coverage, kapsama matrisidir.
type Coverage struct {
	Levels      []string                           `json:"levels"`
	Ops         []string                           `json:"ops"`
	Matrix      map[string]map[string]CoverageCell `json:"matrix"` // level -> op -> cell
	Specials    []CoverageSpecial                  `json:"specials"`
	ChannelsOn  int                                `json:"enabled_channels"`
	SensitiveBy map[string]int64                   `json:"sensitive_by_level"`
}

// CoverageSpecial are the coverage rows outside the matrix (audit disable, source silence, login density...).
type CoverageSpecial struct {
	Key       string   `json:"key"`
	Covered   bool     `json:"covered"`
	Rules     []string `json:"rules"`
	RuleNames []string `json:"rule_names"`
	// RuleNamesEN are the English names in the same order as RuleNames (Turkish name if none).
	RuleNamesEN []string `json:"rule_names_en"`
	Delivering  bool     `json:"delivering"`
	Alerts30d   int64    `json:"alerts_30d"`
}

// Coverage produces the coverage matrix from the enabled rules.
func (e *AlertEngine) Coverage(ctx context.Context) (Coverage, error) {
	cov := Coverage{Levels: []string{sensitive.LevelCritical, sensitive.LevelHigh, sensitive.LevelMedium},
		Ops: []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "DDL", "DCL"}, Matrix: map[string]map[string]CoverageCell{}, SensitiveBy: map[string]int64{}}
	rules, err := e.ListRules(ctx)
	if err != nil {
		return cov, err
	}
	chans, err := e.notify.ListChannels(ctx)
	if err != nil {
		return cov, err
	}
	for _, c := range chans {
		if c.Enabled {
			cov.ChannelsOn++
		}
	}
	// The number of (non-test) alarms produced per rule in the last 30 days.
	counts := map[string]int64{}
	if rows, err := e.pg().QueryContext(ctx, `SELECT rule_id, count(*) FROM alerts WHERE test = FALSE AND first_seen > NOW() - interval '30 days' GROUP BY rule_id`); err == nil {
		for rows.Next() {
			var id string
			var n int64
			if rows.Scan(&id, &n) == nil {
				counts[id] = n
			}
		}
		rows.Close()
	}
	if rows, err := e.pg().QueryContext(ctx, `SELECT level, count(*) FROM sensitive_catalog WHERE level <> 'none' GROUP BY level`); err == nil {
		for rows.Next() {
			var l string
			var n int64
			if rows.Scan(&l, &n) == nil {
				cov.SensitiveBy[l] = n
			}
		}
		rows.Close()
	}
	_, mailErr := e.notify.generalSMTP(ctx)
	delivering := func(r AlertRule) bool {
		if len(r.MailRecipients) > 0 && mailErr == nil {
			return true // mail goes to the rule recipients with the server in the Notification tab
		}
		for _, c := range chans {
			if !c.Enabled || notify.SeverityRank(r.Severity) < notify.SeverityRank(c.MinSeverity) {
				continue
			}
			if len(r.ChannelIDs) > 0 && !containsStr(r.ChannelIDs, c.ID) {
				continue
			}
			if len(c.Categories) > 0 && !containsStr(c.Categories, r.Category) {
				continue
			}
			return true
		}
		return false
	}
	for _, level := range cov.Levels {
		cov.Matrix[level] = map[string]CoverageCell{}
		for _, op := range cov.Ops {
			cell := CoverageCell{Rules: []string{}, RuleNames: []string{}, RuleNamesEN: []string{}, ConditionalRules: []string{}, ConditionalRuleNames: []string{}, ConditionalRuleNamesEN: []string{}}
			for _, r := range rules {
				if !r.Enabled {
					continue
				}
				covers, conditional := ruleCoversOp(r, level, op)
				if !covers {
					continue
				}
				if conditional {
					cell.Conditional = true
					cell.ConditionalRules = append(cell.ConditionalRules, r.ID)
					cell.ConditionalRuleNames = append(cell.ConditionalRuleNames, r.Name)
					cell.ConditionalRuleNamesEN = append(cell.ConditionalRuleNamesEN, ruleNameEN(r))
				} else {
					cell.Covered = true
					cell.Rules = append(cell.Rules, r.ID)
					cell.RuleNames = append(cell.RuleNames, r.Name)
					cell.RuleNamesEN = append(cell.RuleNamesEN, ruleNameEN(r))
				}
				cell.Alerts30d += counts[r.ID]
				if delivering(r) {
					cell.Delivering = true
				}
			}
			cov.Matrix[level][op] = cell
		}
	}
	special := func(key string, kinds ...string) CoverageSpecial {
		sp := CoverageSpecial{Key: key, Rules: []string{}, RuleNames: []string{}, RuleNamesEN: []string{}}
		for _, r := range rules {
			if !r.Enabled || !containsStr(kinds, r.Kind) {
				continue
			}
			sp.Covered = true
			sp.Rules = append(sp.Rules, r.ID)
			sp.RuleNames = append(sp.RuleNames, r.Name)
			sp.RuleNamesEN = append(sp.RuleNamesEN, ruleNameEN(r))
			sp.Alerts30d += counts[r.ID]
			if delivering(r) {
				sp.Delivering = true
			}
		}
		return sp
	}
	cov.Specials = []CoverageSpecial{
		special("audit_disable", "audit_disable"), special("source_silence", "source_silence"), special("login_burst", "login_burst"),
		special("priv_change", "priv_change"), special("guardium_alert", "guardium_alert"), special("platform_health", "health_component", "health_disk", "health_rollup_lag", "health_host_disk", "health_host_memory", "health_host_cpu", "health_disk_forecast"),
		special("delivery_health", "health_notification", "health_no_channel", "health_forwarding"), special("audit_integrity", "health_audit_write", "cold_tier"),
	}
	sort.Strings(cov.Ops)
	cov.Ops = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "DDL", "DCL"}
	return cov, nil
}

// ruleCoversOp says whether the rule catches the events of (level, operation); the second value
// says the coverage depends on a condition (off-hours, threshold).
func ruleCoversOp(r AlertRule, level, op string) (covers, conditional bool) {
	atLeast := func(def string) bool {
		return sensitive.LevelRank(level) >= sensitive.LevelRank(pStr(r.Params, "min_level", def))
	}
	switch r.Kind {
	case "object_op":
		for _, o := range pStrs(r.Params, "ops", nil) {
			if o == op {
				return atLeast(sensitive.LevelHigh), false
			}
		}
	case "mass_read":
		return op == "SELECT" && atLeast(sensitive.LevelHigh), true
	case sensitiveReadKind:
		return op == "SELECT" && atLeast(sensitiveReadDefaultMinLevel), true
	case "off_hours":
		for _, o := range pStrs(r.Params, "ops", []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "DDL", "DCL"}) {
			if o == op {
				return atLeast(sensitive.LevelHigh), true
			}
		}
	case "priv_change":
		return op == "DCL", false
	}
	return false, false
}
