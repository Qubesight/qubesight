// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Shared by the Community live ingest (SNMP apply writes Guardium policy actions, guardium_smtp.go), the Community noise/ignore flow and the
// Enterprise policy/group management handlers (guardium_policies_ee.go, guardium_groups*_ee.go, guardium_sync_handlers_ee.go).

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/qubesight/control-plane/internal/auth"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"sync"
)

func invalidatePoliciesListCache() {
	policiesListCacheMu.Lock()
	policiesListCache = make(map[string]cachedPolicyListEntry)
	policiesListCacheMu.Unlock()
}

// Guardium policy rows have no Central Manager key. Keep them while at least
// one live integration exists, and remove them when the last one is deleted.
// QubeSight's ingest_policies are separate and deliberately remain intact.
func (gm *GuardiumManager) purgeGuardiumPoliciesIfNoIntegration(ctx context.Context) error {
	cms, err := gm.configuredCMIPs(ctx)
	if err != nil {
		return fmt.Errorf("Guardium entegrasyonları sayılamadı: %w", err)
	}
	if len(cms) > 0 {
		return nil
	}
	for _, table := range []string{"guardium_policy_rules", "guardium_policies"} {
		var exists uint64
		if err := gm.Repo.Conn.QueryRow(ctx,
			"SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?", table,
		).Scan(&exists); err != nil {
			return fmt.Errorf("%s tablosu denetlenemedi: %w", table, err)
		}
		if exists == 0 {
			continue
		}
		if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE "+table+" DELETE WHERE 1 SETTINGS mutations_sync = 1"); err != nil {
			return fmt.Errorf("%s temizlenemedi: %w", table, err)
		}
		var rows uint64
		if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM "+table+" FINAL").Scan(&rows); err != nil || rows != 0 {
			return fmt.Errorf("%s temizliği doğrulanamadı: rows=%d, err=%v", table, rows, err)
		}
	}
	invalidatePoliciesListCache()
	return nil
}

// parseInstalledPoliciesResponse parses the message returned from Guardium list_installed_policies API.
// It maps appliance -> []policy_names and policy_name -> []appliances.
func parseInstalledPoliciesResponse(raw []byte) (map[string][]string, map[string][]string) {
	applianceToPolicies := make(map[string][]string)
	policyToAppliances := make(map[string][]string)

	var wrapper struct {
		ID      string `json:"ID"`
		Message string `json:"Message"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return applianceToPolicies, policyToAppliances
	}

	msg := strings.TrimSpace(wrapper.Message)
	if msg == "" {
		return applianceToPolicies, policyToAppliances
	}

	// Try unquoting once if quoted
	var unquoted string
	if err := json.Unmarshal([]byte(msg), &unquoted); err == nil {
		msg = strings.TrimSpace(unquoted)
	}

	// Guardium often returns:
	// {"Installed_policies":["collector5.corp.example":["- Log full details"],"centralalex.yourcompany.com":["..."]]}
	// Fix outer brackets around map if present:
	fixed := strings.Replace(msg, `"Installed_policies":[`, `"Installed_policies":{`, 1)
	if idx := strings.LastIndex(fixed, "]}"); idx != -1 {
		fixed = fixed[:idx] + "}}" + fixed[idx+2:]
	}

	var parsed struct {
		InstalledPolicies map[string][]string `json:"Installed_policies"`
	}
	if err := json.Unmarshal([]byte(fixed), &parsed); err == nil && parsed.InstalledPolicies != nil {
		for app, pols := range parsed.InstalledPolicies {
			cleanApp := strings.TrimSpace(app)
			for _, p := range pols {
				cleanP := strings.TrimSpace(p)
				if cleanP != "" {
					applianceToPolicies[cleanApp] = append(applianceToPolicies[cleanApp], cleanP)
					policyToAppliances[cleanP] = append(policyToAppliances[cleanP], cleanApp)
				}
			}
		}
	} else {
		// Fallback regex / substring extraction if JSON parsing fails
		log.Printf("[guardium-policies] Malformed installed_policies string, attempting manual scan: %s", msg)
	}

	return applianceToPolicies, policyToAppliances
}

// syncPoliciesFromGuardium fetches all policies and installed status from Guardium and stores in ClickHouse.
func (gm *GuardiumManager) syncPoliciesFromGuardium(ctx context.Context) (int, int, error) {
	defer invalidatePoliciesListCache()
	s, err := gm.getFullSettingsRow(ctx)
	if err != nil || s == nil || s.CmIP == "" || s.APITokenEnc == "" {
		return 0, 0, errGuardiumCMNotConfigured
	}

	token, err := decryptPassword(s.APITokenEnc)
	if err != nil || token == "" {
		return 0, 0, errL("Guardium API token çözülemedi", "Guardium API token could not be decrypted")
	}

	// 1. Fetch policy list
	data, statusCode, restErr := CallGuardiumRESTWithContext(ctx, s.CmIP, token, "/restAPI/policy?detail=1", http.MethodGet)
	if restErr != nil {
		return 0, 0, errLf("Guardium REST /restAPI/policy çağrısı başarısız: %w", "Guardium REST /restAPI/policy call failed: %w", restErr)
	}
	if statusCode >= 400 {
		return 0, 0, fmt.Errorf("Guardium HTTP %d: %s", statusCode, string(data))
	}

	type rawPolicyItem struct {
		ID                  int64  `json:"id"`
		PolicyDescription   string `json:"policy_description"`
		PolicyLevel         string `json:"policy_level"`
		PolicyCategory      string `json:"policy_category"`
		SelectiveAuditTrail string `json:"selective_audit_trail"`
		RulesOnFlat         string `json:"rules_on_flat"`
		LogFlat             string `json:"log_flat"`
	}

	var rawPolicies []rawPolicyItem
	if err := json.Unmarshal(data, &rawPolicies); err != nil {
		return 0, 0, errLf("politika listesi ayrıştırılamadı: %w", "the policy list could not be parsed: %w", err)
	}

	// 2. Fetch installed policies
	instData, instCode, instErr := CallGuardiumRESTWithContext(ctx, s.CmIP, token, "/restAPI/list_installed_policies", http.MethodGet)
	policyToAppliances := make(map[string][]string)
	if instErr == nil && instCode == 200 {
		_, policyToAppliances = parseInstalledPoliciesResponse(instData)
	} else {
		log.Printf("[guardium-policies] list_installed_policies warning: %v (code %d)", instErr, instCode)
	}

	// 3. Check existing rule counts from ClickHouse to preserve them
	existingRuleCounts := make(map[string]uint32)
	ruleCountRows, err := gm.Repo.Conn.Query(ctx, "SELECT policy_name, count() FROM guardium_policy_rules FINAL GROUP BY policy_name")
	if err == nil {
		defer ruleCountRows.Close()
		for ruleCountRows.Next() {
			var pName string
			var cnt uint64
			if err := ruleCountRows.Scan(&pName, &cnt); err == nil {
				existingRuleCounts[pName] = uint32(cnt)
			}
		}
	}

	// 4. Batch insert into ClickHouse
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `
		INSERT INTO guardium_policies (
			id, policy_name, policy_level, policy_category,
			selective_audit_trail, rules_on_flat, log_flat,
			is_installed, installed_appliances, rules_count,
			sync_status, last_sync_at, created_at, updated_at
		)`)
	if err != nil {
		return 0, 0, fmt.Errorf("ClickHouse batch hazırlanamadı: %w", err)
	}

	now := time.Now()
	installedTotal := 0

	for _, rp := range rawPolicies {
		pName := strings.TrimSpace(rp.PolicyDescription)
		if pName == "" {
			continue
		}

		appliances := policyToAppliances[pName]
		isInstalled := uint8(0)
		if len(appliances) > 0 {
			isInstalled = 1
			installedTotal++
		}

		rCount := existingRuleCounts[pName]

		// For installed policies, if rule count is 0, fetch live rules to enrich metadata
		if isInstalled == 1 && rCount == 0 {
			rules, err := gm.fetchPolicyRulesFromGuardium(ctx, s.CmIP, token, pName, rp.ID)
			if err == nil {
				rCount = uint32(len(rules))
			}
		}

		if err := batch.Append(
			rp.ID,
			pName,
			strings.TrimSpace(rp.PolicyLevel),
			strings.TrimSpace(rp.PolicyCategory),
			strings.TrimSpace(rp.SelectiveAuditTrail),
			strings.TrimSpace(rp.RulesOnFlat),
			strings.TrimSpace(rp.LogFlat),
			isInstalled,
			appliances,
			rCount,
			"synced",
			now,
			now,
			now,
		); err != nil {
			log.Printf("[guardium-policies] batch append error for %s: %v", pName, err)
		}
	}

	if err := batch.Send(); err != nil {
		return 0, 0, fmt.Errorf("ClickHouse batch kaydedilemedi: %w", err)
	}

	log.Printf("[guardium-policies] Successfully synced %d policies (%d installed) from Guardium CM %s", len(rawPolicies), installedTotal, s.CmIP)
	return len(rawPolicies), installedTotal, nil
}

// getLivePolicyRulesFromGuardium calls /restAPI/ruleInfoFromPolicy and /restAPI/rule and returns rules without DB persistence.
func (gm *GuardiumManager) getLivePolicyRulesFromGuardium(ctx context.Context, cmIP, token, policyName string, policyID int64) ([]GuardiumPolicyRule, error) {
	// 1. Fetch raw rules from /restAPI/rule to get rule_id mapping and fallback
	ruleIdByDesc := make(map[string]int64)
	var rawRuleItems []struct {
		PolicyID        int64  `json:"policy_id"`
		RuleID          int64  `json:"rule_id"`
		RuleDescription string `json:"rule_description"`
	}

	rawEndpoint := fmt.Sprintf("/restAPI/rule?policy=%s", url.QueryEscape(policyName))
	rawData, rawCode, rawErr := CallGuardiumRESTWithContext(ctx, cmIP, token, rawEndpoint, http.MethodGet)
	if rawErr == nil && rawCode == 200 {
		if err := json.Unmarshal(rawData, &rawRuleItems); err == nil {
			for _, rr := range rawRuleItems {
				cleanDesc := strings.TrimSpace(rr.RuleDescription)
				if cleanDesc != "" {
					ruleIdByDesc[cleanDesc] = rr.RuleID
				}
				if rr.PolicyID != 0 && policyID == 0 {
					policyID = rr.PolicyID
				}
			}
		}
	} else {
		log.Printf("[guardium-policies] /restAPI/rule call warning for %s: %v (code %d)", policyName, rawErr, rawCode)
	}

	// 2. Fetch rich rule info from /restAPI/ruleInfoFromPolicy
	infoEndpoint := fmt.Sprintf("/restAPI/ruleInfoFromPolicy?policyDesc=%s", url.QueryEscape(policyName))
	infoData, infoCode, infoErr := CallGuardiumRESTWithContext(ctx, cmIP, token, infoEndpoint, http.MethodGet)

	type guardiumRuleInfoResponse []struct {
		PolicyDescription string `json:"policyDescription"`
		Rules             []struct {
			RuleName           string `json:"ruleName"`
			RuleOrder          int    `json:"ruleOrder"`
			RuleType           string `json:"ruleType"`
			Severity           string `json:"severity"`
			SeverityLevel      int    `json:"severityLevel"`
			RuleLevel          int    `json:"ruleLevel"`
			ContinueToNextRule bool   `json:"continueToNextRule"`
			Parameters         []struct {
				GroupID           int64  `json:"groupId"`
				ParameterName     string `json:"parameterName"`
				ParameterOperator string `json:"parameterOperator"`
				ParameterType     string `json:"parameterType"`
				ParameterValue    string `json:"parameterValue"`
			} `json:"parameters"`
			Actions []struct {
				ActionCode int    `json:"actionCode"`
				ActionID   int64  `json:"actionID"`
				ActionName string `json:"actionName"`
				Order      int    `json:"order"`
				Parameters []struct {
					IDValue        int64  `json:"idValue"`
					ParameterName  string `json:"parameterName"`
					ParameterType  string `json:"parameterType"`
					ParameterValue string `json:"parameterValue"`
				} `json:"parameters"`
				Receivers []struct {
					IDValue        int64  `json:"idValue"`
					ParameterName  string `json:"parameterName"`
					ParameterType  string `json:"parameterType"`
					ParameterValue string `json:"parameterValue"`
				} `json:"recievers"`
			} `json:"actions"`
		} `json:"rules"`
	}

	var infoParsed guardiumRuleInfoResponse
	now := time.Now()
	var rules []GuardiumPolicyRule

	if infoErr == nil && infoCode == 200 && json.Unmarshal(infoData, &infoParsed) == nil && len(infoParsed) > 0 && len(infoParsed[0].Rules) > 0 {
		// Use rich rule information
		for _, r := range infoParsed[0].Rules {
			rName := strings.TrimSpace(r.RuleName)
			rID := ruleIdByDesc[rName]
			if rID == 0 {
				if len(r.Actions) > 0 && r.Actions[0].ActionID != 0 {
					rID = r.Actions[0].ActionID
				} else {
					rID = int64(r.RuleOrder)
				}
			}

			var params []PolicyRuleParameter
			for _, p := range r.Parameters {
				params = append(params, PolicyRuleParameter{
					GroupID:           p.GroupID,
					ParameterName:     p.ParameterName,
					ParameterOperator: p.ParameterOperator,
					ParameterType:     p.ParameterType,
					ParameterValue:    p.ParameterValue,
				})
			}

			var acts []PolicyRuleAction
			for _, a := range r.Actions {
				act := PolicyRuleAction{
					ActionCode: a.ActionCode,
					ActionID:   a.ActionID,
					ActionName: a.ActionName,
					Order:      a.Order,
				}
				for _, ap := range a.Parameters {
					act.Parameters = append(act.Parameters, PolicyActionParam{
						IDValue:        ap.IDValue,
						ParameterName:  ap.ParameterName,
						ParameterType:  ap.ParameterType,
						ParameterValue: ap.ParameterValue,
					})
				}
				for _, ar := range a.Receivers {
					act.Receivers = append(act.Receivers, PolicyActionReceiver{
						IDValue:        ar.IDValue,
						ParameterName:  ar.ParameterName,
						ParameterType:  ar.ParameterType,
						ParameterValue: ar.ParameterValue,
					})
				}
				acts = append(acts, act)
			}

			ruleItem := GuardiumPolicyRule{
				PolicyName:         policyName,
				PolicyID:           policyID,
				RuleID:             rID,
				RuleDescription:    rName,
				RuleOrder:          uint32(r.RuleOrder),
				RuleType:           strings.TrimSpace(r.RuleType),
				Severity:           strings.TrimSpace(r.Severity),
				ContinueToNextRule: r.ContinueToNextRule,
				Parameters:         params,
				Actions:            acts,
				SyncStatus:         "synced",
				LastSyncAt:         now,
			}
			rules = append(rules, ruleItem)
		}
	} else if len(rawRuleItems) > 0 {
		// Fallback to /restAPI/rule if ruleInfoFromPolicy failed or is empty
		log.Printf("[guardium-policies] Fallback to raw /restAPI/rule for %s", policyName)
		for idx, rr := range rawRuleItems {
			pID := rr.PolicyID
			if pID == 0 {
				pID = policyID
			}
			ruleItem := GuardiumPolicyRule{
				PolicyName:         policyName,
				PolicyID:           pID,
				RuleID:             rr.RuleID,
				RuleDescription:    strings.TrimSpace(rr.RuleDescription),
				RuleOrder:          uint32(idx + 1),
				RuleType:           "",
				Severity:           "",
				ContinueToNextRule: false,
				Parameters:         []PolicyRuleParameter{},
				Actions:            []PolicyRuleAction{},
				SyncStatus:         "synced",
				LastSyncAt:         now,
			}
			rules = append(rules, ruleItem)
		}
	} else {
		return nil, errL("politika kuralları Guardium CM üzerinden bulunamadı", "policy rules were not found on the Guardium CM")
	}

	return rules, nil
}

// fetchPolicyRulesFromGuardium calls getLivePolicyRulesFromGuardium and saves detailed results in ClickHouse.
func (gm *GuardiumManager) fetchPolicyRulesFromGuardium(ctx context.Context, cmIP, token, policyName string, policyID int64) ([]GuardiumPolicyRule, error) {
	rules, err := gm.getLivePolicyRulesFromGuardium(ctx, cmIP, token, policyName, policyID)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	// Batch save to ClickHouse
	if len(rules) > 0 {
		batch, err := gm.Repo.Conn.PrepareBatch(ctx, `
			INSERT INTO guardium_policy_rules (
				policy_name, policy_id, rule_id, rule_description,
				rule_order, sync_status, last_sync_at, created_at, updated_at,
				rule_type, severity, continue_next, parameters_json, actions_json
			)`)
		if err == nil {
			for _, r := range rules {
				paramsBytes, _ := json.Marshal(r.Parameters)
				actionsBytes, _ := json.Marshal(r.Actions)
				var contNext uint8
				if r.ContinueToNextRule {
					contNext = 1
				}

				_ = batch.Append(
					r.PolicyName,
					r.PolicyID,
					r.RuleID,
					r.RuleDescription,
					r.RuleOrder,
					r.SyncStatus,
					r.LastSyncAt,
					now,
					now,
					r.RuleType,
					r.Severity,
					contNext,
					string(paramsBytes),
					string(actionsBytes),
				)
			}
			_ = batch.Send()
		}

		// Update rules_count in guardium_policies
		_ = gm.Repo.Conn.Exec(ctx, `
			ALTER TABLE guardium_policies UPDATE rules_count = ?, updated_at = ?
			WHERE policy_name = ?`, len(rules), now, policyName)
	}

	return rules, nil
}

func (gm *GuardiumManager) getCMSettingsAndToken(ctx context.Context) (*GuardiumFullSettings, string, error) {
	s, err := gm.getFullSettingsRow(ctx)
	if err != nil || s == nil || s.CmIP == "" || s.APITokenEnc == "" {
		return nil, "", errL("Guardium CM entegrasyonu bulunamadı", "Guardium CM integration not found")
	}
	token, err := decryptPassword(s.APITokenEnc)
	if err != nil || token == "" {
		return nil, "", errL("Guardium token çözülemedi", "Guardium token could not be decrypted")
	}
	return s, token, nil
}

// Helper to extract actor and role from request context
func getActorAndRole(r *http.Request) (string, string) {
	if u, ok := auth.UserFromContext(r.Context()); ok && u != nil {
		return u.Username, string(u.Role)
	}
	return "anonymous", "unknown"
}

// StoredGuardiumPolicy represents a Guardium policy saved in ClickHouse.
type StoredGuardiumPolicy struct {
	ID                  int64     `json:"id"`
	PolicyName          string    `json:"policy_name"`
	PolicyLevel         string    `json:"policy_level"`
	PolicyCategory      string    `json:"policy_category"`
	SelectiveAuditTrail string    `json:"selective_audit_trail"`
	RulesOnFlat         string    `json:"rules_on_flat"`
	LogFlat             string    `json:"log_flat"`
	IsInstalled         uint8     `json:"is_installed"`
	InstalledAppliances []string  `json:"installed_appliances"`
	RulesCount          uint32    `json:"rules_count"`
	SyncStatus          string    `json:"sync_status"`
	LastSyncAt          time.Time `json:"last_sync_at"`
}

// PolicyRuleParameter describes a single filter/condition parameter in a rule.
type PolicyRuleParameter struct {
	GroupID           int64  `json:"group_id,omitempty"`
	ParameterName     string `json:"parameter_name"`
	ParameterOperator string `json:"parameter_operator"`
	ParameterType     string `json:"parameter_type"`
	ParameterValue    string `json:"parameter_value"`
}

// PolicyActionReceiver describes an alert/notification target for an action.
type PolicyActionReceiver struct {
	IDValue        int64  `json:"id_value,omitempty"`
	ParameterName  string `json:"parameter_name,omitempty"`
	ParameterType  string `json:"parameter_type"`
	ParameterValue string `json:"parameter_value"`
}

// PolicyActionParam describes parameter settings for an action (e.g. Message Template).
type PolicyActionParam struct {
	IDValue        int64  `json:"id_value,omitempty"`
	ParameterName  string `json:"parameter_name"`
	ParameterType  string `json:"parameter_type"`
	ParameterValue string `json:"parameter_value"`
}

// PolicyRuleAction describes an action executed when a rule triggers.
type PolicyRuleAction struct {
	ActionCode int                    `json:"action_code"`
	ActionID   int64                  `json:"action_id"`
	ActionName string                 `json:"action_name"`
	Order      int                    `json:"order"`
	Parameters []PolicyActionParam    `json:"parameters,omitempty"`
	Receivers  []PolicyActionReceiver `json:"receivers,omitempty"`
}

// GuardiumPolicyRule represents an individual rule belonging to a Guardium policy.
type GuardiumPolicyRule struct {
	PolicyName         string                `json:"policy_name"`
	PolicyID           int64                 `json:"policy_id"`
	RuleID             int64                 `json:"rule_id"`
	RuleDescription    string                `json:"rule_description"`
	RuleOrder          uint32                `json:"rule_order"`
	RuleType           string                `json:"rule_type"`
	Severity           string                `json:"severity"`
	ContinueToNextRule bool                  `json:"continue_to_next_rule"`
	Parameters         []PolicyRuleParameter `json:"parameters"`
	Actions            []PolicyRuleAction    `json:"actions"`
	SyncStatus         string                `json:"sync_status"`
	LastSyncAt         time.Time             `json:"last_sync_at"`
}

var policyTablesOnce sync.Once

// ensureGuardiumPolicyTables creates the necessary ClickHouse tables if they do not exist.
func (gm *GuardiumManager) ensureGuardiumPolicyTables(ctx context.Context) error {
	var initErr error
	policyTablesOnce.Do(func() {
		sql1 := `CREATE TABLE IF NOT EXISTS guardium_policies (
			id Int64,
			policy_name String,
			policy_level String DEFAULT '',
			policy_category String DEFAULT '',
			selective_audit_trail String DEFAULT 'false',
			rules_on_flat String DEFAULT 'false',
			log_flat String DEFAULT 'false',
			is_installed UInt8 DEFAULT 0,
			installed_appliances Array(String) DEFAULT [],
			rules_count UInt32 DEFAULT 0,
			sync_status LowCardinality(String) DEFAULT 'synced',
			last_sync_at DateTime DEFAULT now(),
			created_at DateTime DEFAULT now(),
			updated_at DateTime DEFAULT now()
		) ENGINE = ReplacingMergeTree(updated_at)
		PRIMARY KEY (policy_name)
		ORDER BY (policy_name);`

		if err := gm.Repo.Conn.Exec(ctx, sql1); err != nil {
			initErr = fmt.Errorf("guardium_policies tablosu oluşturulamadı: %w", err)
			return
		}

		sql2 := `CREATE TABLE IF NOT EXISTS guardium_policy_rules (
			policy_name String,
			policy_id Int64,
			rule_id Int64,
			rule_description String,
			rule_order UInt32 DEFAULT 0,
			sync_status LowCardinality(String) DEFAULT 'synced',
			last_sync_at DateTime DEFAULT now(),
			created_at DateTime DEFAULT now(),
			updated_at DateTime DEFAULT now(),
			rule_type String DEFAULT '',
			severity String DEFAULT '',
			continue_next UInt8 DEFAULT 0,
			parameters_json String DEFAULT '',
			actions_json String DEFAULT ''
		) ENGINE = ReplacingMergeTree(updated_at)
		PRIMARY KEY (policy_name, rule_id)
		ORDER BY (policy_name, rule_id);`

		if err := gm.Repo.Conn.Exec(ctx, sql2); err != nil {
			initErr = fmt.Errorf("guardium_policy_rules tablosu oluşturulamadı: %w", err)
			return
		}

		// Migrations for existing tables
		_ = gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_policy_rules ADD COLUMN IF NOT EXISTS rule_type String DEFAULT ''")
		_ = gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_policy_rules ADD COLUMN IF NOT EXISTS severity String DEFAULT ''")
		_ = gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_policy_rules ADD COLUMN IF NOT EXISTS continue_next UInt8 DEFAULT 0")
		_ = gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_policy_rules ADD COLUMN IF NOT EXISTS parameters_json String DEFAULT ''")
		_ = gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_policy_rules ADD COLUMN IF NOT EXISTS actions_json String DEFAULT ''")
	})

	return initErr
}

var (
	policiesListCacheMu sync.RWMutex
	policiesListCache   = make(map[string]cachedPolicyListEntry)
)

type cachedPolicyListEntry struct {
	data      []byte
	eTag      string
	createdAt time.Time
}

// errGuardiumCMNotConfigured: no Guardium CM integration has been added or there is no API token. Not a server error but a missing prerequisite (409).
var errGuardiumCMNotConfigured = errL("Guardium CM entegrasyonu bulunamadı veya yapılandırılmamış", "Guardium CM integration not found or not configured")
