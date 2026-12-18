// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

type PolicyRuleDiffModel struct {
	RuleID          int64       `json:"rule_id"`
	RuleDescription string      `json:"rule_description"`
	RuleOrder       uint32      `json:"rule_order"`
	RuleType        string      `json:"rule_type"`
	Severity        string      `json:"severity"`
	ContinueNext    bool        `json:"continue_next"`
	Parameters      interface{} `json:"parameters,omitempty"`
	Actions         interface{} `json:"actions,omitempty"`
}

// ComputeGroupMembersDiff compares two member lists (case-insensitive string match).
func ComputeGroupMembersDiff(oldMembers, newMembers []string) DiffResult {
	oldMap := make(map[string]string)
	for _, m := range oldMembers {
		oldMap[strings.ToLower(strings.TrimSpace(m))] = m
	}

	newMap := make(map[string]string)
	for _, m := range newMembers {
		newMap[strings.ToLower(strings.TrimSpace(m))] = m
	}

	var items []DiffItem
	var added, removed int

	for lower, orig := range newMap {
		if _, exists := oldMap[lower]; !exists {
			items = append(items, DiffItem{
				Type:     "added",
				Key:      orig,
				NewValue: orig,
				Details:  fmt.Sprintf("Member '%s' added", orig),
			})
			added++
		}
	}

	for lower, orig := range oldMap {
		if _, exists := newMap[lower]; !exists {
			items = append(items, DiffItem{
				Type:     "removed",
				Key:      orig,
				OldValue: orig,
				Details:  fmt.Sprintf("Member '%s' removed", orig),
			})
			removed++
		}
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].Key < items[j].Key
	})

	hasChanges := added > 0 || removed > 0
	summary := "No changes"
	if hasChanges {
		summary = fmt.Sprintf("%d added, %d removed", added, removed)
	}

	return DiffResult{
		TargetType:   TargetTypeGroup,
		HasChanges:   hasChanges,
		AddedCount:   added,
		RemovedCount: removed,
		Items:        items,
		Summary:      summary,
	}
}

// ComputePolicyRulesDiff compares two sets of policy rules.
func ComputePolicyRulesDiff(oldRules, newRules []PolicyRuleDiffModel) DiffResult {
	oldMap := make(map[string]PolicyRuleDiffModel)
	for _, r := range oldRules {
		oldMap[strings.ToLower(strings.TrimSpace(r.RuleDescription))] = r
	}

	newMap := make(map[string]PolicyRuleDiffModel)
	for _, r := range newRules {
		newMap[strings.ToLower(strings.TrimSpace(r.RuleDescription))] = r
	}

	var items []DiffItem
	var added, removed, modified int

	for lower, newRule := range newMap {
		if oldRule, exists := oldMap[lower]; !exists {
			items = append(items, DiffItem{
				Type:     "added",
				Key:      newRule.RuleDescription,
				NewValue: newRule,
				Details:  fmt.Sprintf("Rule '%s' added (Order #%d)", newRule.RuleDescription, newRule.RuleOrder),
			})
			added++
		} else {
			// Compare properties
			modDetails := []string{}
			if oldRule.RuleOrder != newRule.RuleOrder {
				modDetails = append(modDetails, fmt.Sprintf("order changed from %d to %d", oldRule.RuleOrder, newRule.RuleOrder))
			}
			if oldRule.Severity != newRule.Severity {
				modDetails = append(modDetails, fmt.Sprintf("severity changed from '%s' to '%s'", oldRule.Severity, newRule.Severity))
			}
			if oldRule.ContinueNext != newRule.ContinueNext {
				modDetails = append(modDetails, fmt.Sprintf("continue_next changed from %v to %v", oldRule.ContinueNext, newRule.ContinueNext))
			}
			if !reflect.DeepEqual(oldRule.Parameters, newRule.Parameters) && oldRule.Parameters != nil && newRule.Parameters != nil {
				modDetails = append(modDetails, "parameters modified")
			}
			if !reflect.DeepEqual(oldRule.Actions, newRule.Actions) && oldRule.Actions != nil && newRule.Actions != nil {
				modDetails = append(modDetails, "actions modified")
			}

			if len(modDetails) > 0 {
				items = append(items, DiffItem{
					Type:     "modified",
					Key:      newRule.RuleDescription,
					OldValue: oldRule,
					NewValue: newRule,
					Details:  strings.Join(modDetails, "; "),
				})
				modified++
			}
		}
	}

	for lower, oldRule := range oldMap {
		if _, exists := newMap[lower]; !exists {
			items = append(items, DiffItem{
				Type:     "removed",
				Key:      oldRule.RuleDescription,
				OldValue: oldRule,
				Details:  fmt.Sprintf("Rule '%s' removed", oldRule.RuleDescription),
			})
			removed++
		}
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].Key < items[j].Key
	})

	hasChanges := added > 0 || removed > 0 || modified > 0
	summary := "No changes"
	if hasChanges {
		summary = fmt.Sprintf("%d added, %d removed, %d modified", added, removed, modified)
	}

	return DiffResult{
		TargetType:    TargetTypePolicy,
		HasChanges:    hasChanges,
		AddedCount:    added,
		RemovedCount:  removed,
		ModifiedCount: modified,
		Items:         items,
		Summary:       summary,
	}
}

// DiffSnapshots computes a diff between two arbitrary snapshots.
func DiffSnapshots(base, target *Snapshot) (*DiffResult, error) {
	if base == nil || target == nil {
		return nil, fmt.Errorf("snapshots cannot be nil")
	}
	if base.TargetType != target.TargetType {
		return nil, fmt.Errorf("target type mismatch: %s vs %s", base.TargetType, target.TargetType)
	}

	var res DiffResult
	if base.TargetType == TargetTypeGroup {
		var oldMembers, newMembers []string
		_ = json.Unmarshal([]byte(base.ContentJSON), &oldMembers)
		_ = json.Unmarshal([]byte(target.ContentJSON), &newMembers)
		res = ComputeGroupMembersDiff(oldMembers, newMembers)
	} else {
		var oldRules, newRules []PolicyRuleDiffModel
		_ = json.Unmarshal([]byte(base.ContentJSON), &oldRules)
		_ = json.Unmarshal([]byte(target.ContentJSON), &newRules)
		res = ComputePolicyRulesDiff(oldRules, newRules)
	}

	res.TargetID = target.TargetID
	res.BaseRevision = base.Revision
	res.TargetRevision = target.Revision
	return &res, nil
}
