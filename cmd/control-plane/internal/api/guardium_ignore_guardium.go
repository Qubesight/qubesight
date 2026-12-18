// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// The steps that write an ignore to Guardium (the tuple group, the policy rule, the reinstall). Every step is idempotent: an apply left half done
// can be re-run with the same steps. Guardium is reached only through the product's REST integration (OAuth token); calls go
// through gm.callHealthREST (a fake Guardium can be plugged in tests).

const tupleRuleParamKey = "clientProgramUserServerInstanceGroup" // update_rule: the "Client IP/Source application/Database user/Server IP/Service name" group criterion

// sessionTupleRuleParamKey: the tuple group criterion in a rule of a session-level (Session level) policy. A session rule silently ignores the field above
// (2.0.74 lab: the rule was created but rolled back because it "does not appear tied to the tuple group"); existing session rules tie the tuple group
// with the general tuplesGroup criterion ("Client host name/Database user Not in group ...").
const sessionTupleRuleParamKey = "tuplesGroup"

// The session rule's tuple group is of the "Tuples" type and its components are chosen when the group is created (create_group tuple_parameters). The order is the same as the member form
// (IgnoreTuple.member: client IP + source program + DB user + server IP + service name); the "-One User One IP" group in a real CM
// is of this type too (Tuples = Client host name/Database user).
const (
	sessionTupleGroupType  = "Tuples"
	sessionTupleParameters = "client_ip,source_program,db_user,server_ip,service_name"
)

type ignoreGuardium struct {
	gm   *GuardiumManager
	cmIP string
	tok  string
	log  []string
	// sessionLevel: policy name -> is it session level (read once per apply).
	sessionLevel map[string]bool
}

func (gm *GuardiumManager) newIgnoreGuardium(ctx context.Context) (*ignoreGuardium, error) {
	s, token, err := gm.getCMSettingsAndToken(ctx)
	if err != nil {
		return nil, err
	}
	return &ignoreGuardium{gm: gm, cmIP: s.CmIP, tok: token}, nil
}

func (g *ignoreGuardium) note(format string, args ...any) {
	g.log = append(g.log, fmt.Sprintf(format, args...))
}

// guardiumReplyError is an error Guardium ITSELF gave (HTTP >= 400 or HTTP 200 + ErrorCode). Transport errors (timeout, connection drop, context cancellation) are NOT of this kind:
// with such an error it is uncertain whether the operation was done in Guardium (the request may have timed out but Guardium may have completed the operation).
type guardiumReplyError struct {
	Status int
	Msg    string
}

func (e *guardiumReplyError) Error() string { return e.Msg }

// definitive: Guardium explicitly rejected the operation (4xx or ErrorCode). 5xx is counted as uncertain: an intervening layer may have produced the error while the operation went through.
func (e *guardiumReplyError) definitive() bool { return e.Status < http.StatusInternalServerError }

// isAmbiguousFailure says that on a REST error the operation may have been done in Guardium (every error other than Guardium's definitive rejection).
func isAmbiguousFailure(err error) bool {
	if err == nil {
		return false
	}
	var re *guardiumReplyError
	if errors.As(err, &re) {
		return !re.definitive()
	}
	return true
}

// guardiumResponseError turns Guardium's error forms into a single error (HTTP >= 400 or HTTP 200 + ErrorCode).
func guardiumResponseError(data []byte, status int) error {
	var body struct {
		ErrorCode    any    `json:"ErrorCode"`
		ErrorMessage string `json:"ErrorMessage"`
		Message      string `json:"Message"`
	}
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "{") && json.Unmarshal(data, &body) == nil {
		code := strings.TrimSpace(fmt.Sprint(body.ErrorCode))
		if body.ErrorCode != nil && code != "" && code != "0" && code != "<nil>" {
			msg := firstNonEmpty(body.ErrorMessage, body.Message)
			return &guardiumReplyError{Status: status, Msg: fmt.Sprintf("Guardium hatası (%s): %s", code, trunc(msg, 1500))}
		}
	}
	if status >= http.StatusBadRequest {
		return &guardiumReplyError{Status: status, Msg: fmt.Sprintf("Guardium HTTP %d: %s", status, trunc(trimmed, 1500))}
	}
	return nil
}

func (g *ignoreGuardium) call(ctx context.Context, method, endpoint string, payload any) ([]byte, error) {
	var body []byte
	if payload != nil {
		body, _ = json.Marshal(payload)
	}
	data, status, err := g.gm.callHealthREST(ctx, g.cmIP, g.tok, endpoint, method, body)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, endpoint, err)
	}
	if e := guardiumResponseError(data, status); e != nil {
		return data, fmt.Errorf("%s %s: %w", method, endpoint, e)
	}
	return data, nil
}

// ---- gruplar ----

type gdGroup struct {
	ID          int64  `json:"id"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Application string `json:"application"`
}

func normSpace(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func (g *ignoreGuardium) groups(ctx context.Context) ([]gdGroup, error) {
	data, err := g.call(ctx, http.MethodGet, "/restAPI/group", nil)
	if err != nil {
		return nil, err
	}
	var out []gdGroup
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("Guardium grup listesi çözülemedi: %w", err)
	}
	return out, nil
}

func findGroup(groups []gdGroup, desc string) (gdGroup, bool) {
	for _, gr := range groups {
		if normSpace(gr.Description) == normSpace(desc) {
			return gr, true
		}
	}
	return gdGroup{}, false
}

func (g *ignoreGuardium) groupMembers(ctx context.Context, id int64) ([]string, error) {
	data, err := g.call(ctx, http.MethodGet, fmt.Sprintf("/restAPI/group_members_by_group_id?id=%d", id), nil)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Members []struct {
			Member string `json:"member"`
		} `json:"group_members"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		// A group without members returns {"Message": ...} in some versions.
		return nil, nil
	}
	out := make([]string, 0, len(parsed.Members))
	for _, m := range parsed.Members {
		if v := strings.TrimSpace(m.Member); v != "" {
			out = append(out, v)
		}
	}
	return out, nil
}

// memberKey ignores the small format differences (space, case) Guardium makes when showing a member back.
func memberKey(m string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "\t", "").Replace(m))
}

func hasMember(members []string, member string) bool {
	want := memberKey(member)
	for _, m := range members {
		if memberKey(m) == want {
			return true
		}
	}
	return false
}

// ensureGroup finds or creates the tuple group. If a group with the same name is of another type it gives an error (does not overwrite).
func (g *ignoreGuardium) ensureGroup(ctx context.Context, s IgnoreSettings, desc string) (gdGroup, error) {
	return g.ensureGroupOfType(ctx, s, desc, s.GroupType, nil)
}

// ensureSessionGroup finds or creates the "Tuples"-type group to be tied to the rule of a session-level policy.
func (g *ignoreGuardium) ensureSessionGroup(ctx context.Context, s IgnoreSettings, desc string) (gdGroup, error) {
	return g.ensureGroupOfType(ctx, s, desc, sessionTupleGroupType, map[string]any{"tuple_parameters": sessionTupleParameters})
}

// ensureGroupFor: the tuple group that matches the policy's level.
func (g *ignoreGuardium) ensureGroupFor(ctx context.Context, s IgnoreSettings, desc string, sessionPolicy bool) (gdGroup, error) {
	if sessionPolicy {
		return g.ensureSessionGroup(ctx, s, desc)
	}
	return g.ensureGroup(ctx, s, desc)
}

func (g *ignoreGuardium) ensureGroupOfType(ctx context.Context, s IgnoreSettings, desc, groupType string, extra map[string]any) (gdGroup, error) {
	groups, err := g.groups(ctx)
	if err != nil {
		return gdGroup{}, err
	}
	if gr, ok := findGroup(groups, desc); ok {
		if normSpace(gr.Type) != normSpace(groupType) {
			return gdGroup{}, fmt.Errorf("Guardium'da %q adlı grup zaten var ama türü %q (beklenen %q): başka bir ad öneki seçin ya da grubu yeniden adlandırın", desc, gr.Type, groupType)
		}
		g.note("grup var: %q (id %d)", gr.Description, gr.ID)
		return gr, nil
	}
	var errs []string
	created := false
	// Guardium versions may name the apply parameter differently; the first accepted form is used, all the error messages are reported together.
	for _, payload := range []map[string]any{
		{"desc": desc, "type": groupType, "appid": s.GroupApplication},
		{"desc": desc, "type": groupType, "application": s.GroupApplication},
		{"desc": desc, "type": groupType, "appid": s.GroupApplication, "category": "", "classification": ""},
		{"description": desc, "type": groupType, "appid": s.GroupApplication},
	} {
		for k, v := range extra {
			payload[k] = v
		}
		if _, err := g.call(ctx, http.MethodPost, "/restAPI/group", payload); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		created = true
		break
	}
	if !created {
		return gdGroup{}, fmt.Errorf("tuple grubu oluşturulamadı: %s", strings.Join(errs, " | "))
	}
	groups, err = g.groups(ctx)
	if err != nil {
		return gdGroup{}, err
	}
	gr, ok := findGroup(groups, desc)
	if !ok {
		return gdGroup{}, fmt.Errorf("grup oluşturuldu ama listede görünmüyor: %q", desc)
	}
	g.note("grup oluşturuldu: %q (id %d, tür %q)", gr.Description, gr.ID, gr.Type)
	return gr, nil
}

func (g *ignoreGuardium) addMember(ctx context.Context, desc, member string) error {
	_, err := g.call(ctx, http.MethodPost, "/restAPI/group_member", map[string]any{"desc": desc, "member": member})
	return err
}

func (g *ignoreGuardium) removeMember(ctx context.Context, desc, member string) error {
	_, err := g.call(ctx, http.MethodDelete, "/restAPI/group_member", map[string]any{"desc": desc, "member": member})
	return err
}

// ---- policy rules ----

type gdRule struct {
	Name     string
	Order    int
	Continue bool
	Params   []gdRuleParam
	Actions  []string
}

type gdRuleParam struct {
	Name, Operator, Type, Value string
	GroupID                     int64
}

func (g *ignoreGuardium) rules(ctx context.Context, policy string) ([]gdRule, error) {
	data, err := g.call(ctx, http.MethodGet, "/restAPI/ruleInfoFromPolicy?policyDesc="+url.QueryEscape(policy), nil)
	if err != nil {
		// A policy that has no rule yet (just created) returns a "no record" message instead of an error in some versions: counted as empty.
		if m := strings.ToLower(err.Error()); strings.Contains(m, "did not retrieve any records") || strings.Contains(m, "no rules") {
			return nil, nil
		}
		return nil, err
	}
	if strings.Contains(strings.ToLower(string(data)), "did not retrieve any records") {
		return nil, nil
	}
	var parsed []struct {
		Rules []struct {
			RuleName           string `json:"ruleName"`
			RuleOrder          int    `json:"ruleOrder"`
			ContinueToNextRule bool   `json:"continueToNextRule"`
			Parameters         []struct {
				GroupID           int64  `json:"groupId"`
				ParameterName     string `json:"parameterName"`
				ParameterOperator string `json:"parameterOperator"`
				ParameterType     string `json:"parameterType"`
				ParameterValue    string `json:"parameterValue"`
			} `json:"parameters"`
			Actions []struct {
				ActionName string `json:"actionName"`
			} `json:"actions"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("politika kuralları çözülemedi (%q): %w", policy, err)
	}
	var out []gdRule
	for _, p := range parsed {
		for _, r := range p.Rules {
			rule := gdRule{Name: strings.TrimSpace(r.RuleName), Order: r.RuleOrder, Continue: r.ContinueToNextRule}
			for _, pp := range r.Parameters {
				rule.Params = append(rule.Params, gdRuleParam{Name: pp.ParameterName, Operator: pp.ParameterOperator, Type: pp.ParameterType, Value: pp.ParameterValue, GroupID: pp.GroupID})
			}
			for _, a := range r.Actions {
				rule.Actions = append(rule.Actions, strings.TrimSpace(a.ActionName))
			}
			out = append(out, rule)
		}
	}
	return out, nil
}

func findRule(rules []gdRule, desc string) (gdRule, bool) {
	for _, r := range rules {
		if normSpace(r.Name) == normSpace(desc) {
			return r, true
		}
	}
	return gdRule{}, false
}

// ruleMatches says whether the existing rule matches the expected group and action (and why it does not).
func ruleMatches(r gdRule, groupDesc, action string) (bool, string) {
	groupOK := false
	for _, p := range r.Params {
		if normSpace(p.Value) == normSpace(groupDesc) && !strings.Contains(strings.ToLower(p.Operator), "not") {
			groupOK = true
		}
	}
	if !groupOK {
		return false, fmt.Sprintf("kural %q beklenen tuple grubuna (%q) bağlı değil", r.Name, groupDesc)
	}
	actionOK := false
	for _, a := range r.Actions {
		if normSpace(a) == normSpace(action) {
			actionOK = true
		}
	}
	if !actionOK {
		return false, fmt.Sprintf("kural %q beklenen eylemi (%s) içermiyor: %s", r.Name, action, strings.Join(r.Actions, ", "))
	}
	if r.Continue {
		return false, fmt.Sprintf("kural %q sonraki kurala devam ediyor", r.Name)
	}
	return true, ""
}

// ensureRule guarantees an ignore rule tied to the tuple group at the VERY TOP of the policy.
//
// SECURITY ORDER: an Access rule with no criteria matches ALL sessions. So the ignore action is added AFTER the rule is tied to the tuple group (the rule is first
// created without an action, then the group criterion is written and verified, and finally the action is added): at no moment is there an "actioned but criterion-less" rule in the saved policy; even if the process crashes between
// these steps and someone reloads the policy, nothing is ignored. The rule is finally moved to position 1.
//
// created: the rule was created BY THIS call (it stays true even if it fails: deleting a half-done rule is retried in the caller's rollback step).
func (g *ignoreGuardium) ensureRule(ctx context.Context, policy, ruleDesc, groupDesc, action string) (created bool, err error) {
	rules, err := g.rules(ctx, policy)
	if err != nil {
		return false, err
	}
	if r, ok := findRule(rules, ruleDesc); ok {
		if good, why := ruleMatches(r, groupDesc, action); !good {
			// A manually changed rule is not silently overwritten.
			msg := fmt.Sprintf("Guardium'daki mevcut ignore kuralı beklenenden farklı: %s", why)
			if hasIgnoreAction(r) && !hasGroupParam(r, groupDesc) {
				msg += " — DİKKAT: kural bir ignore eylemi taşıyor ama beklenen tuple grubuna bağlı değil; politikayı yeniden yüklemeden önce kuralı Guardium'da düzeltin ya da silin"
			}
			return false, errors.New(msg)
		}
		g.note("kural var: %q (sıra %d)", r.Name, r.Order)
		if r.Order != 1 {
			if err := g.moveRule(ctx, policy, ruleDesc, 1); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if _, err := g.call(ctx, http.MethodPost, "/restAPI/rule", map[string]any{"fromPolicy": policy, "ruleDesc": ruleDesc, "ruleType": g.ruleTypeFor(ctx, policy)}); err != nil {
		// The call returned an error but the rule may have been created (like a timeout): the rollback step tries to delete it.
		return true, fmt.Errorf("kural oluşturulamadı: %w", err)
	}
	created = true
	g.note("kural oluşturuldu (henüz eylemsiz): %q", ruleDesc)
	paramKey := tupleRuleParamKey
	if g.sessionLevelPolicy(ctx, policy) {
		paramKey = sessionTupleRuleParamKey
	}
	if _, err := g.call(ctx, http.MethodPut, "/restAPI/update_rule", map[string]any{"fromPolicy": policy, "ruleDesc": ruleDesc, paramKey: groupDesc}); err != nil {
		g.cleanupRule(ctx, policy, ruleDesc)
		return created, fmt.Errorf("kural ölçütü (tuple grubu) yazılamadı: %w", err)
	}
	// Was the criterion really written BEFORE the action: read and verify.
	rules, err = g.rules(ctx, policy)
	if err != nil {
		g.cleanupRule(ctx, policy, ruleDesc)
		return created, err
	}
	r, ok := findRule(rules, ruleDesc)
	if !ok || !hasGroupParam(r, groupDesc) {
		g.cleanupRule(ctx, policy, ruleDesc)
		return created, fmt.Errorf("kural ölçütü yazıldı ama doğrulanamadı: %q tuple grubuna (%q) bağlı görünmüyor (ölçüt alanı %s)", ruleDesc, groupDesc, paramKey)
	}
	g.note("kural tuple grubuna bağlandı: %q → %q", ruleDesc, groupDesc)
	if err := g.addRuleAction(ctx, policy, ruleDesc, action); err != nil {
		g.cleanupRule(ctx, policy, ruleDesc)
		return created, fmt.Errorf("kural eylemi eklenemedi (%s): %w", action, err)
	}
	rules, err = g.rules(ctx, policy)
	if err != nil {
		return created, err
	}
	r, ok = findRule(rules, ruleDesc)
	if !ok {
		return created, fmt.Errorf("kural oluşturuldu ama politikada görünmüyor: %q", ruleDesc)
	}
	if good, why := ruleMatches(r, groupDesc, action); !good {
		g.cleanupRule(ctx, policy, ruleDesc)
		return created, fmt.Errorf("yazılan kural doğrulanamadı: %s", why)
	}
	return created, g.moveRule(ctx, policy, ruleDesc, 1)
}

// sessionActionLevels: the actionLevel value when adding an action to a session rule. Guardium matches the action's level with the rule's level; a request without the parameter is rejected for a session
// rule (2.0.77 lab, error 6000: "Rule level of the rule must match action level of the action. This rule is a Session level rule").
// Since the way the value is written can vary by version, they are tried in order; only Guardium's DEFINITIVE rejection for a level mismatch moves on to the next one.
var sessionActionLevels = []string{"SESSION", "Session", "session"}

func (g *ignoreGuardium) addRuleAction(ctx context.Context, policy, ruleDesc, action string) error {
	base := map[string]any{"fromPolicy": policy, "ruleDesc": ruleDesc, "actionName": action}
	if !g.sessionLevelPolicy(ctx, policy) {
		_, err := g.call(ctx, http.MethodPost, "/restAPI/rule_action", base)
		return err
	}
	var errs []string
	for _, lvl := range sessionActionLevels {
		payload := map[string]any{"actionLevel": lvl}
		for k, v := range base {
			payload[k] = v
		}
		_, err := g.call(ctx, http.MethodPost, "/restAPI/rule_action", payload)
		if err == nil {
			g.note("oturum kuralına eylem eklendi: %s (actionLevel=%s)", action, lvl)
			return nil
		}
		errs = append(errs, err.Error())
		var re *guardiumReplyError
		if !errors.As(err, &re) || !re.definitive() || !isActionLevelRejection(err) {
			break // uncertain error or another rejection: so that the same action is not added a second time
		}
	}
	return errors.New(strings.Join(errs, " | "))
}

func isActionLevelRejection(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "action level") || strings.Contains(m, "actionlevel")
}

// ruleTypeFor: the rule type that matches the policy's level. Guardium lets only a session rule (ruleType=SESSION) be written to a session-level (Session level) policy,
// and only an access rule (ACCESS, "0") to a normal policy; the wrong type is rejected in create_rule ("Rule level of the rule does not match
// policy level of the policy", 2.0.74 lab: "-ERP Session Level Policy"). The level is first read live from Guardium, if it cannot be read the synchronised policy
// list is consulted; if neither knows, an access rule is assumed (the earlier behaviour).
func (g *ignoreGuardium) ruleTypeFor(ctx context.Context, policy string) string {
	if g.sessionLevelPolicy(ctx, policy) {
		g.note("politika oturum düzeyinde: %q → oturum kuralı (SESSION)", policy)
		return "SESSION"
	}
	return "0"
}

func (g *ignoreGuardium) sessionLevelPolicy(ctx context.Context, policy string) bool {
	if v, ok := g.sessionLevel[normSpace(policy)]; ok {
		return v
	}
	v := g.readSessionLevel(ctx, policy)
	if g.sessionLevel == nil {
		g.sessionLevel = map[string]bool{}
	}
	g.sessionLevel[normSpace(policy)] = v
	return v
}

func (g *ignoreGuardium) readSessionLevel(ctx context.Context, policy string) bool {
	if data, err := g.call(ctx, http.MethodGet, "/restAPI/policy?detail=1", nil); err == nil {
		var list []struct {
			Desc  string `json:"policy_description"`
			Level string `json:"policy_level"`
		}
		if json.Unmarshal(data, &list) == nil {
			for _, p := range list {
				if normSpace(p.Desc) == normSpace(policy) {
					return isSessionPolicyLevel(p.Level)
				}
			}
		}
	}
	var level string
	if g.gm != nil && g.gm.Repo != nil && g.gm.Repo.Conn != nil {
		_ = g.gm.Repo.Conn.QueryRow(ctx, `SELECT policy_level FROM guardium_policies FINAL WHERE policy_name = ? LIMIT 1`, policy).Scan(&level)
	}
	return isSessionPolicyLevel(level)
}

// isSessionPolicyLevel: Guardium'un policy_level metni ("Session level policy" / "Regular level policy").
func isSessionPolicyLevel(level string) bool {
	return strings.HasPrefix(normSpace(level), "session")
}

func hasGroupParam(r gdRule, groupDesc string) bool {
	for _, p := range r.Params {
		if normSpace(p.Value) == normSpace(groupDesc) && !strings.Contains(strings.ToLower(p.Operator), "not") {
			return true
		}
	}
	return false
}

func hasIgnoreAction(r gdRule) bool {
	for _, a := range r.Actions {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(a)), "IGNORE") {
			return true
		}
	}
	return false
}

// deleteRuleIfPresent deletes the rule (does nothing if absent). When the last member of the tuple group is removed the rule is deleted first: a rule tied to an empty group can match all sessions, depending on how
// Guardium evaluates an empty group; the rule exists only while the group has at least one member.
//
// onlyGroup: if not empty, the rule is deleted ONLY if it is tied to this tuple group. If a rule with the same name was manually turned into something else, a rule QubeSight did not write is not touched.
// Empty: unconditional (only for a rule this apply has just created).
func (g *ignoreGuardium) deleteRuleIfPresent(ctx context.Context, policy, ruleDesc, onlyGroup string) error {
	rules, err := g.rules(ctx, policy)
	if err != nil {
		return err
	}
	r, ok := findRule(rules, ruleDesc)
	if !ok {
		return nil
	}
	if onlyGroup != "" && !hasGroupParam(r, onlyGroup) {
		g.note("kural %q beklenen tuple grubuna bağlı değil: elle değiştirilmiş olabilir, silinmedi", ruleDesc)
		return nil
	}
	if _, err := g.call(ctx, http.MethodDelete, "/restAPI/rule", map[string]any{"fromPolicy": policy, "ruleDesc": ruleDesc}); err != nil {
		return fmt.Errorf("kural silinemedi (%q): %w", ruleDesc, err)
	}
	g.note("kural silindi (grup boşaldı): %q", ruleDesc)
	return nil
}

func (g *ignoreGuardium) moveRule(ctx context.Context, policy, ruleDesc string, order int) error {
	if _, err := g.call(ctx, http.MethodPut, "/restAPI/change_rule_order", map[string]any{"fromPolicy": policy, "ruleDesc": ruleDesc, "order": order}); err != nil {
		return fmt.Errorf("kural sırası değiştirilemedi: %w", err)
	}
	rules, err := g.rules(ctx, policy)
	if err != nil {
		return err
	}
	if r, ok := findRule(rules, ruleDesc); ok && r.Order != order {
		return fmt.Errorf("kural %d. sıraya taşınamadı (şu an %d)", order, r.Order)
	}
	g.note("kural %d. sıraya alındı", order)
	return nil
}

// cleanupRule deletes a new rule left half done (called only for a rule this apply has just created).
func (g *ignoreGuardium) cleanupRule(ctx context.Context, policy, ruleDesc string) {
	if _, err := g.call(ctx, http.MethodDelete, "/restAPI/rule", map[string]any{"fromPolicy": policy, "ruleDesc": ruleDesc}); err != nil {
		g.note("yarım kalan kural silinemedi (elle silin): %q: %v", ruleDesc, err)
		return
	}
	g.note("yarım kalan kural silindi: %q", ruleDesc)
}

// ---- reinstall ----

// errNoInstalledAppliance: the appliance the policy is installed on is unknown; a reinstall cannot be done.
var errNoInstalledAppliance = errors.New("politika hiçbir cihazda kurulu görünmüyor")

func noInstalledError(policy string) error {
	return fmt.Errorf("%w: %q (Guardium → Politikalar'dan eşitleyin ve politikanın bir kolektöre kurulu olduğunu doğrulayın)", errNoInstalledAppliance, policy)
}

// installedAppliances are the appliances the policy is installed on. It is first read LIVE from Guardium (list_installed_policies): the synchronised cache may be stale (the policy may
// have been moved to another collector or removed) and if the reinstall goes to the wrong appliance the ignore silently has no effect. If the live list cannot be obtained or
// cannot be parsed it falls back to the synchronised cache. source: "guardium" | "cache".
func (g *ignoreGuardium) installedAppliances(ctx context.Context, policy string) (apps []string, source string) {
	if data, err := g.call(ctx, http.MethodGet, "/restAPI/list_installed_policies", nil); err == nil {
		if _, byPolicy := parseInstalledPoliciesResponse(data); len(byPolicy) > 0 {
			for name, hosts := range byPolicy {
				if normSpace(name) == normSpace(policy) {
					apps = append(apps, hosts...)
				}
			}
			return uniqueStrings(apps), "guardium"
		}
	}
	if g.gm != nil && g.gm.Repo != nil && g.gm.Repo.Conn != nil {
		_ = g.gm.Repo.Conn.QueryRow(ctx, `SELECT installed_appliances FROM guardium_policies FINAL WHERE policy_name = ? LIMIT 1`, policy).Scan(&apps)
	}
	return uniqueStrings(apps), "önbellek"
}

// uniqueStrings drops empties and duplicates and returns sorted (so the appliance order is stable: the reinstall and the log are always in the same order).
func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// reinstall reinstalls the policy on every appliance it is installed on. If the installed appliance is unknown it is not attempted without a target: a reinstall without a specified target may go to the wrong place
// (or nowhere) and although the ignore looks written it would not be active on any collector; an error is given instead. It returns only those that completed successfully.
func (g *ignoreGuardium) reinstall(ctx context.Context, policy string) ([]string, error) {
	hosts, _ := g.installedAppliances(ctx, policy)
	if len(hosts) == 0 {
		return nil, noInstalledError(policy)
	}
	done, _, err := g.reinstallOn(ctx, policy, hosts)
	return done, err
}

// reinstallOn reinstalls the policy on the given appliances. done: those that completed successfully; maybe: those whose call failed in an UNCERTAIN way (like a timeout: Guardium may have
// completed the install, these appliances must also be counted as carrying the new policy); the appliances Guardium definitively rejected are in neither. One appliance's error does not block the others.
func (g *ignoreGuardium) reinstallOn(ctx context.Context, policy string, hosts []string) (done, maybe []string, err error) {
	var errs []string
	for _, host := range hosts {
		if _, cerr := g.call(ctx, http.MethodPost, "/restAPI/reinstall_policy", map[string]any{"policy": policy, "api_target_host": host}); cerr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", host, cerr))
			if isAmbiguousFailure(cerr) {
				maybe = append(maybe, host)
			}
			continue
		}
		done = append(done, host)
		g.note("politika yeniden yüklendi: %s", host)
	}
	if len(done) > 0 {
		// The reinstall call returning success does not prove the policy is installed on the appliance: the installed list is read again and an appliance that does not appear is recorded as a WARNING
		// (since the list may lag for a moment this is not counted as an error and does not trigger a rollback; but it does not stay silent either).
		if now, _ := g.installedAppliances(ctx, policy); len(now) > 0 {
			listed := map[string]bool{}
			for _, h := range now {
				listed[h] = true
			}
			for _, h := range done {
				if !listed[h] {
					g.note("UYARI: politika %s üzerinde yeniden yüklendi ama kurulu listesinde görünmüyor; Guardium → Politikalar'dan doğrulayın", h)
				}
			}
		}
	}
	if len(errs) > 0 {
		err = errors.New("politika yeniden yüklenemedi: " + strings.Join(errs, " | "))
	}
	return done, maybe, err
}

// tryVariants tries in order different parameter names that do the same job (Guardium versions/functions may name the parameter differently); it returns the first accepted one and the
// error messages of all.
func (g *ignoreGuardium) tryVariants(ctx context.Context, method, endpoint string, payloads []map[string]any) (int, []string) {
	var errs []string
	for i, p := range payloads {
		if _, err := g.call(ctx, method, endpoint, p); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		return i, errs
	}
	return -1, errs
}

func policyPayloads(name string) []map[string]any {
	return []map[string]any{
		{"policyDesc": name},
		{"policy": name},
		{"policyDesc": name, "category": "", "baselineDescription": ""},
		{"policyName": name},
		{"description": name},
	}
}

// ---- preflight ----

// IgnorePreflightStep is a step of the preflight.
type IgnorePreflightStep struct {
	Key     string `json:"key"`
	OK      bool   `json:"ok"`
	Skipped bool   `json:"skipped,omitempty"`
	// Warning: the step does not block but needs attention (e.g. the installed appliance is unknown).
	Warning bool   `json:"warning,omitempty"`
	Detail  string `json:"detail"`
}

// IgnorePreflight proves with temporary objects that the Guardium path works: it creates a temporary tuple group, adds a member and deletes it; then, WITHOUT touching the installed
// policy, it tries the rule + action + group criterion + order steps in a temporary policy. It deletes everything it created.
type IgnorePreflight struct {
	OK       bool                  `json:"ok"`
	Steps    []IgnorePreflightStep `json:"steps"`
	Leftover []string              `json:"leftover,omitempty"`
	Member   string                `json:"member_example,omitempty"`
	Duration int64                 `json:"duration_ms"`
}

func (r *IgnorePreflight) add(key string, err error, detail string) bool {
	st := IgnorePreflightStep{Key: key, OK: err == nil, Detail: detail}
	if err != nil {
		st.Detail = err.Error()
	}
	r.Steps = append(r.Steps, st)
	return err == nil
}

func (r *IgnorePreflight) skip(key, why string) {
	r.Steps = append(r.Steps, IgnorePreflightStep{Key: key, Skipped: true, Detail: why})
}

// IgnorePreflightOptions are the preflight's optional settings.
type IgnorePreflightOptions struct {
	// RulePathPolicy: a policy that is NOT INSTALLED, on which the rule path can be tried in Guardium versions where a temporary policy cannot be created (a temporary rule is created in it and deleted).
	RulePathPolicy string `json:"rule_path_policy"`
}

func (gm *GuardiumManager) ignorePreflight(ctx context.Context, s IgnoreSettings, opt IgnorePreflightOptions) IgnorePreflight {
	g, err := gm.newIgnoreGuardium(ctx)
	if err != nil {
		res := IgnorePreflight{}
		res.add("integration", err, "")
		return res
	}
	res := g.preflight(ctx, s, opt)
	res.Steps = append([]IgnorePreflightStep{{Key: "integration", OK: true, Detail: "Guardium CM entegrasyonu ve API belirteci hazır"}}, res.Steps...)
	return res
}

// preflight is the core of the preflight (after the integration setting is read).
func (g *ignoreGuardium) preflight(ctx context.Context, s IgnoreSettings, opt IgnorePreflightOptions) IgnorePreflight {
	started := time.Now()
	res := IgnorePreflight{}
	groups, err := g.groups(ctx)
	if !res.add("rest", err, fmt.Sprintf("Guardium REST erişilebilir (%d grup)", len(groups))) {
		res.Duration = time.Since(started).Milliseconds()
		return res
	}

	suffix := strings.ToUpper(newIgnoreID("")[:8])
	tmpGroup := "QS-PREFLIGHT-" + suffix
	sample := IgnoreTuple{ClientIP: "203.0.113.250", SourceProgram: "qs-preflight", DBUser: "QS_PREFLIGHT"}
	member := sample.member(s.MemberSeparator)
	res.Member = member
	groupMade := false
	memberAdded := false
	// If the installed policy is session-level the apply creates a group of the "Tuples" type: the preflight tries that type too.
	sessionPolicy := strings.TrimSpace(s.PolicyName) != "" && g.sessionLevelPolicy(ctx, s.PolicyName)
	tmpType := s.GroupType
	if sessionPolicy {
		tmpType = sessionTupleGroupType
	}
	if _, err := g.ensureGroupFor(ctx, s, tmpGroup, sessionPolicy); !res.add("group_create", err, fmt.Sprintf("geçici tuple grubu oluşturuldu: %q (tür %q)", tmpGroup, tmpType)) {
		res.skip("member_add", "grup oluşturulamadığı için denenmedi")
		res.skip("member_remove", "grup oluşturulamadığı için denenmedi")
		res.skip("group_delete", "grup oluşturulamadığı için denenmedi")
	} else {
		groupMade = true
		gr, _ := findGroup(mustGroups(g.groups(ctx)), tmpGroup)
		if addErr := g.addMember(ctx, tmpGroup, member); !res.add("member_add", addErr, "tuple üyesi eklendi: "+member) {
			res.skip("member_remove", "üye eklenemediği için denenmedi")
		} else {
			memberAdded = true
			members, rerr := g.groupMembers(ctx, gr.ID)
			if rerr == nil && !hasMember(members, member) {
				rerr = fmt.Errorf("üye eklendi ama geri okunamadı (Guardium şunu gösteriyor: %v)", members)
			}
			res.add("member_readback", rerr, fmt.Sprintf("üye geri okundu: %v", members))
			if rmErr := g.removeMember(ctx, tmpGroup, member); res.add("member_remove", rmErr, "tuple üyesi silindi") {
				memberAdded = false
			}
		}
	}
	if groupMade {
		if _, delErr := g.call(ctx, http.MethodDelete, "/restAPI/group", map[string]any{"desc": tmpGroup}); !res.add("group_delete", delErr, "geçici grup silindi") {
			res.Leftover = append(res.Leftover, "Guardium grubu: "+tmpGroup)
		}
	}
	if memberAdded {
		res.Leftover = append(res.Leftover, "Guardium tuple üyesi: "+member+" ("+tmpGroup+")")
	}

	// The installed policy (read only): the ignore rule will be written here.
	if strings.TrimSpace(s.PolicyName) == "" {
		res.add("policy", errors.New("ignore politikası seçilmemiş (ayarlardan kurulu bir politika seçin)"), "")
	} else if rules, perr := g.rules(ctx, s.PolicyName); !res.add("policy", perr, fmt.Sprintf("politika okundu: %q (%d kural)", s.PolicyName, len(rules))) {
	} else {
		if apps, src := g.installedAppliances(ctx, s.PolicyName); len(apps) == 0 {
			// If the installed appliance is unknown the policy cannot be reinstalled: the apply is rejected too (a reinstall without a target is not attempted).
			res.add("installed", noInstalledError(s.PolicyName), "")
		} else {
			res.add("installed", nil, fmt.Sprintf("kurulu cihazlar (%s): %s", src, strings.Join(apps, ", ")))
		}
	}

	// Rule path: WITHOUT touching the installed policy, tried in a temporary policy (if one can be created) or in a non-installed policy the administrator chose.
	policyForRules := ""
	var cleanupPolicy func()
	tmpPolicy := "QS-PREFLIGHT-" + suffix
	if made, perrs := g.tryVariants(ctx, http.MethodPost, "/restAPI/policy", policyPayloads(tmpPolicy)); made >= 0 {
		policyForRules = tmpPolicy
		cleanupPolicy = func() {
			if deleted, _ := g.tryVariants(ctx, http.MethodDelete, "/restAPI/policy", policyPayloads(tmpPolicy)[:2]); deleted < 0 {
				res.Leftover = append(res.Leftover, "Guardium politikası: "+tmpPolicy)
			}
		}
	} else if p := strings.TrimSpace(opt.RulePathPolicy); p != "" {
		switch installed, known := g.policyInstalledState(ctx, p); {
		case !known:
			res.add("rule_path", fmt.Errorf("seçilen politika (%q) Politikalar listesinde bulunamadı: önce Guardium → Politikalar'dan eşitleyin", p), "")
		case installed:
			res.add("rule_path", fmt.Errorf("seçilen politika (%q) bir cihazda kurulu: kural yolu yalnızca kurulu OLMAYAN bir politikada denenir", p), "")
		default:
			policyForRules = p
			res.Steps = append(res.Steps, IgnorePreflightStep{Key: "rule_policy", OK: true, Warning: true, Detail: fmt.Sprintf("geçici politika oluşturulamadı (%s); kural yolu kurulu olmayan %q politikasında denenecek (içinde geçici bir kural yaratılıp silinir)", trunc(strings.Join(perrs, " | "), 200), p)})
		}
	} else {
		res.skip("rule_path", "geçici politika oluşturulamadığı için kural yolu denenmedi (kurulu politikaya dokunulmadı); isterseniz kurulu OLMAYAN bir politika seçip yeniden deneyin. Ayrıntı: "+strings.Join(perrs, " | "))
	}
	if policyForRules != "" {
		ruleGroup := "QS-PREFLIGHT-R-" + suffix
		ruleMember := IgnoreTuple{ClientIP: "203.0.113.251", SourceProgram: "qs-preflight", DBUser: "QS_PREFLIGHT_RULE"}.member(s.MemberSeparator)
		var ruleErr error
		created := []string{}
		groupMade := false
		if _, gerr := g.ensureGroupFor(ctx, s, ruleGroup, g.sessionLevelPolicy(ctx, policyForRules)); gerr != nil {
			ruleErr = gerr
		} else {
			groupMade = true
			// A rule tied to an empty group is not created: the member first.
			if merr := g.addMember(ctx, ruleGroup, ruleMember); merr != nil {
				ruleErr = fmt.Errorf("kural grubuna üye eklenemedi: %w", merr)
			} else {
				rulesSession := g.sessionLevelPolicy(ctx, policyForRules)
				for _, mode := range ignoreModes {
					action, ok := s.actionFor(mode.Mode, rulesSession)
					if !ok {
						continue
					}
					desc := "QS preflight " + suffix + " " + mode.Suffix
					created = append(created, desc)
					if _, err := g.ensureRule(ctx, policyForRules, desc, ruleGroup, action); err != nil {
						ruleErr = fmt.Errorf("%s: %w", mode.Mode, err)
						break
					}
				}
			}
		}
		res.add("rule_path", ruleErr, "kural + tuple grubu ölçütü + eylem (ölçütten sonra) + 1. sıra doğrulandı (her iki ignore düzeyi)")
		// Cleanup: first the rules, then the member and the group, finally (if temporary) the policy.
		for _, desc := range created {
			if derr := g.deleteRuleIfPresent(ctx, policyForRules, desc, ""); derr != nil {
				res.Leftover = append(res.Leftover, fmt.Sprintf("Guardium kuralı: %q (%q politikasında)", desc, policyForRules))
			}
		}
		if groupMade {
			_ = g.removeMember(ctx, ruleGroup, ruleMember)
			if _, derr := g.call(ctx, http.MethodDelete, "/restAPI/group", map[string]any{"desc": ruleGroup}); derr != nil {
				res.Leftover = append(res.Leftover, "Guardium grubu: "+ruleGroup)
			}
		}
		if cleanupPolicy != nil {
			cleanupPolicy()
		}
	}
	res.OK = true
	for _, st := range res.Steps {
		if !st.OK && !st.Skipped {
			res.OK = false
		}
	}
	res.Duration = time.Since(started).Milliseconds()
	return res
}

func mustGroups(g []gdGroup, _ error) []gdGroup { return g }

// policyInstalledState says whether a policy is installed on an appliance: if the live installed list (list_installed_policies) or the synchronised cache says "installed" it is installed
// (the safe side so that no trial is made on an installed policy). known=false: the policy is not in the Policies list / there is no list.
func (g *ignoreGuardium) policyInstalledState(ctx context.Context, policy string) (installed, known bool) {
	if g.gm == nil || g.gm.Repo == nil || g.gm.Repo.Conn == nil {
		return false, false
	}
	var inst uint8
	var n uint64
	rows, err := g.gm.Repo.Conn.Query(ctx, `SELECT is_installed FROM guardium_policies FINAL WHERE policy_name = ?`, policy)
	if err != nil {
		return false, false
	}
	defer rows.Close()
	for rows.Next() {
		if rows.Scan(&inst) == nil {
			n++
		}
	}
	if live, _ := g.installedAppliances(ctx, policy); len(live) > 0 {
		inst = 1
	}
	return inst == 1, n > 0
}
