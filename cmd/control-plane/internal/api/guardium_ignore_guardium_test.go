// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/capabilities"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
)

// fakeCM is a stateful imitation of the REST surface of the Guardium CM used for ignore: tuple groups, group members, policies and rules.
// The real CM's forms were taken from lab responses (ruleInfoFromPolicy, group, group_members_by_group_id, reinstall_policy).
type fakeCM struct {
	mu       sync.Mutex
	nextID   int64
	groups   []gdGroup
	members  map[string][]string // group description (lower case) -> members
	policies map[string][]*fakeRule
	calls    []string
	// reinstalled: "policy|target" records.
	reinstalled []string
	// failOn: "METHOD /endpoint" prefix -> Guardium error message (HTTP 200 + ErrorCode). Fires once, a key ending in "*" fires continuously.
	failOn map[string]string
	// tupleFields: tuple member validation (the real CM rejects an invalid member).
	tupleFields int
	// failHost: the reinstall to this target appliance always fails.
	failHost string
	// unsafe: a record of states that must never occur in Guardium (an ignore action without a criterion, loading an ignore rule tied to an empty group).
	unsafe []string
	// installed: cihaz -> o cihazda kurulu politikalar (list_installed_policies).
	installed map[string][]string
	// hook: runs on every call (under the lock); tests trigger side effects such as context cancellation exactly in the middle of the call.
	hook func(method, endpoint string)
	// ambiguousReinstall: appliance -> how many calls should fail UNCERTAINLY: the reinstall IS DONE in Guardium but the client sees a timeout (the response was lost).
	ambiguousReinstall map[string]int
	// ambiguousAdd: the member add call sees a timeout; addApplied: whether the add was nevertheless done in Guardium (response loss) or not done at all.
	ambiguousAdd int
	addApplied   bool
	// sessionPolicies: the session-level policies (the real CM accepts only the SESSION rule type on these, only ACCESS on the others).
	sessionPolicies map[string]bool
}

type fakeRule struct {
	Name     string
	Group    string
	Action   string
	Continue bool
}

func newFakeCM() *fakeCM {
	return &fakeCM{nextID: 1000, members: map[string][]string{}, policies: map[string][]*fakeRule{"Policy A": {{Name: "Log full details", Action: "LOG FULL DETAILS"}}}, failOn: map[string]string{}, tupleFields: 5,
		installed: map[string][]string{"collector1.example": {"Policy A"}}, ambiguousReinstall: map[string]int{}}
}

func (f *fakeCM) record(method, endpoint string) { f.calls = append(f.calls, method+" "+endpoint) }

func guardiumError(msg string) ([]byte, int, error) {
	b, _ := json.Marshal(map[string]string{"ErrorCode": "1", "ErrorMessage": msg})
	return b, http.StatusOK, nil
}

func (f *fakeCM) call(ctx context.Context, _, _, endpoint, method string, body []byte) ([]byte, int, error) {
	// Like a real REST client: no call can be made with a cancelled / expired context (so in the request-context cancellation tests the write has to be on a detached context).
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(method, endpoint)
	if f.hook != nil {
		f.hook(method, endpoint)
	}
	key := method + " " + strings.SplitN(endpoint, "?", 2)[0]
	for k, msg := range f.failOn {
		if strings.HasSuffix(k, "*") && strings.HasPrefix(key, strings.TrimSuffix(k, "*")) {
			return guardiumError(msg)
		}
		if k == key {
			delete(f.failOn, k)
			return guardiumError(msg)
		}
	}
	var in map[string]any
	_ = json.Unmarshal(body, &in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	ok := func(msg string) ([]byte, int, error) {
		b, _ := json.Marshal(map[string]string{"ID": "0", "Message": msg})
		return b, http.StatusOK, nil
	}
	path, query, _ := strings.Cut(endpoint, "?")
	switch method + " " + path {
	case "GET /restAPI/group":
		b, _ := json.Marshal(f.groups)
		return b, http.StatusOK, nil
	case "POST /restAPI/group":
		desc := str("desc")
		for _, g := range f.groups {
			if normSpace(g.Description) == normSpace(desc) {
				return guardiumError("Group already exists: " + desc)
			}
		}
		if str("type") == "" || str("appid") == "" {
			return guardiumError("Missing parameter: type/appid")
		}
		// The real CM: the "Tuples" type wants components (tuple_parameters mandatory).
		if str("type") == sessionTupleGroupType && str("tuple_parameters") == "" {
			return guardiumError("create_group: Missing required parameter tuple_parameters")
		}
		f.nextID++
		f.groups = append(f.groups, gdGroup{ID: f.nextID, Description: desc, Type: str("type"), Application: str("appid")})
		f.members[normSpace(desc)] = nil
		return ok("created")
	case "DELETE /restAPI/group":
		desc := str("desc")
		for i, g := range f.groups {
			if normSpace(g.Description) == normSpace(desc) {
				f.groups = append(f.groups[:i], f.groups[i+1:]...)
				delete(f.members, normSpace(desc))
				return ok("deleted")
			}
		}
		return guardiumError("Group not found: " + desc)
	case "GET /restAPI/group_members_by_group_id":
		id := strings.TrimPrefix(query, "id=")
		for _, g := range f.groups {
			if fmt.Sprint(g.ID) == id {
				var ms []map[string]string
				for _, m := range f.members[normSpace(g.Description)] {
					ms = append(ms, map[string]string{"member": m})
				}
				b, _ := json.Marshal(map[string]any{"group_members": ms})
				return b, http.StatusOK, nil
			}
		}
		return guardiumError("group id not found")
	case "POST /restAPI/group_member":
		desc := normSpace(str("desc"))
		if _, exists := f.members[desc]; !exists {
			return guardiumError("Group not found: " + str("desc"))
		}
		member := str("member")
		if f.ambiguousAdd > 0 {
			f.ambiguousAdd--
			if f.addApplied {
				f.members[desc] = append(f.members[desc], member)
			}
			return nil, 0, errors.New("context deadline exceeded (simulated timeout)")
		}
		if n := len(strings.Split(member, "+")); n != f.tupleFields {
			return guardiumError(fmt.Sprintf("Tuple member must have %d values, got %d", f.tupleFields, n))
		}
		if hasMember(f.members[desc], member) {
			return guardiumError("Member already exists")
		}
		f.members[desc] = append(f.members[desc], member)
		return ok("member added")
	case "DELETE /restAPI/group_member":
		desc := normSpace(str("desc"))
		member := str("member")
		for i, m := range f.members[desc] {
			if memberKey(m) == memberKey(member) {
				f.members[desc] = append(f.members[desc][:i], f.members[desc][i+1:]...)
				return ok("member removed")
			}
		}
		return guardiumError("Member not found")
	case "GET /restAPI/ruleInfoFromPolicy":
		name, _ := url.QueryUnescape(strings.TrimPrefix(query, "policyDesc="))
		rules, found := f.policies[name]
		if !found {
			return guardiumError("Policy not found: " + name)
		}
		var rs []map[string]any
		for i, r := range rules {
			rule := map[string]any{"ruleName": r.Name, "ruleOrder": i + 1, "continueToNextRule": r.Continue, "parameters": []any{}, "actions": []any{}}
			if r.Group != "" {
				rule["parameters"] = []map[string]any{{"groupId": 1, "parameterName": "Client IP/Source application/Database user/Server IP/Service name", "parameterOperator": "in group", "parameterType": "GROUP", "parameterValue": r.Group}}
			}
			if r.Action != "" {
				rule["actions"] = []map[string]any{{"actionName": r.Action}}
			}
			rs = append(rs, rule)
		}
		b, _ := json.Marshal([]map[string]any{{"policyDescription": name, "rules": rs}})
		return b, http.StatusOK, nil
	case "GET /restAPI/policy":
		var list []map[string]any
		for name := range f.policies {
			level := "Regular level policy"
			if f.sessionPolicies[name] {
				level = "Session level policy"
			}
			list = append(list, map[string]any{"id": 1, "policy_description": name, "policy_level": level})
		}
		b, _ := json.Marshal(list)
		return b, http.StatusOK, nil
	case "POST /restAPI/rule":
		p := str("fromPolicy")
		if _, found := f.policies[p]; !found {
			return guardiumError("Policy not found: " + p)
		}
		session := strings.EqualFold(str("ruleType"), "SESSION") || str("ruleType") == "12"
		if session != f.sessionPolicies[p] {
			level := "Regular level policy"
			if f.sessionPolicies[p] {
				level = "Session level policy"
			}
			return guardiumError("create_rule: Rule level of the rule does not match policy level of the policy. A session level policy can only have session level rules where a regular policy can only have regular rules.this policy is a " + level + ".")
		}
		f.policies[p] = append(f.policies[p], &fakeRule{Name: str("ruleDesc")})
		return ok("rule created")
	case "POST /restAPI/rule_action":
		r := f.rule(str("fromPolicy"), str("ruleDesc"))
		if r == nil {
			return guardiumError("Rule not found")
		}
		// Like the real CM (2.0.77 lab, error 6000): an action is added to a session rule only with the session level (actionLevel).
		if f.sessionPolicies[str("fromPolicy")] && !strings.EqualFold(str("actionLevel"), "session") {
			return guardiumError("create_rule_action: Rule level of the rule must match action level of the action. This rule is a Session level rule. Error executing the command")
		}
		// Like the real CM: a session rule's actions are separate (2.0.76 lab, error 5036: IGNORE S-TAP SESSION does not exist in a session rule, IGNORE SESSION does).
		valid := []string{"IGNORE S-TAP SESSION", "IGNORE SQL PER SESSION", "LOG FULL DETAILS"}
		if f.sessionPolicies[str("fromPolicy")] {
			valid = []string{"ALERT ONLY", "DISCARD SESSION", "IGNORE REQUEST", "IGNORE RESPONSES PER SESSION", "IGNORE SESSION", "LOG FULL DETAILS"}
		}
		known := false
		for _, v := range valid {
			known = known || v == str("actionName")
		}
		if !known {
			return guardiumError("create_rule_action: Invalid action name - valid actions for rule '" + r.Name + "' are:  " + strings.Join(valid, ","))
		}
		if strings.HasPrefix(strings.ToUpper(str("actionName")), "IGNORE") && r.Group == "" {
			f.unsafe = append(f.unsafe, "ignore eylemi ölçütsüz kurala eklendi: "+r.Name)
		}
		r.Action = str("actionName")
		return ok("action added")
	case "PUT /restAPI/update_rule":
		r := f.rule(str("fromPolicy"), str("ruleDesc"))
		if r == nil {
			return guardiumError("Rule not found")
		}
		// Like the real CM: the rule of a session-level policy takes the tuple group only with tuplesGroup, a normal rule with
		// clientProgramUserServerInstanceGroup; the wrong field is ignored without an error.
		key := tupleRuleParamKey
		if f.sessionPolicies[str("fromPolicy")] {
			key = sessionTupleRuleParamKey
		}
		if g := str(key); g != "" {
			if _, exists := f.members[normSpace(g)]; !exists {
				return guardiumError("Group not found: " + g)
			}
			// The real CM (2.0.75 lab, error 2304): a session rule's tuplesGroup criterion accepts only a group of the "Tuples" type.
			if key == sessionTupleRuleParamKey {
				for _, gr := range f.groups {
					if normSpace(gr.Description) == normSpace(g) && gr.Type != sessionTupleGroupType {
						return guardiumError("update_rule: Group <" + g + "> is not of type Tuples. Could not update the rule")
					}
				}
			}
			r.Group = g
		}
		return ok("rule updated")
	case "PUT /restAPI/change_rule_order":
		p, desc := str("fromPolicy"), str("ruleDesc")
		rules := f.policies[p]
		idx := -1
		for i, r := range rules {
			if normSpace(r.Name) == normSpace(desc) {
				idx = i
			}
		}
		if idx < 0 {
			return guardiumError("Rule not found")
		}
		order := int(in["order"].(float64))
		r := rules[idx]
		rules = append(rules[:idx], rules[idx+1:]...)
		if order-1 > len(rules) {
			order = len(rules) + 1
		}
		rules = append(rules[:order-1], append([]*fakeRule{r}, rules[order-1:]...)...)
		f.policies[p] = rules
		return ok("order changed")
	case "DELETE /restAPI/rule":
		p, desc := str("fromPolicy"), str("ruleDesc")
		for i, r := range f.policies[p] {
			if normSpace(r.Name) == normSpace(desc) {
				f.policies[p] = append(f.policies[p][:i], f.policies[p][i+1:]...)
				return ok("rule deleted")
			}
		}
		return guardiumError("Rule not found")
	case "POST /restAPI/policy":
		p := firstNonEmpty(str("policyDesc"), str("policy"))
		if p == "" {
			return guardiumError("no function was found that matches the given parameters")
		}
		if _, found := f.policies[p]; found {
			return guardiumError("Policy already exists")
		}
		f.policies[p] = nil
		return ok("policy created")
	case "DELETE /restAPI/policy":
		p := firstNonEmpty(str("policyDesc"), str("policy"))
		if _, found := f.policies[p]; !found {
			return guardiumError("Policy not found")
		}
		delete(f.policies, p)
		return ok("policy deleted")
	case "GET /restAPI/list_installed_policies":
		// The real CM's form: inside Message, a text in square brackets that is actually a map.
		var hosts []string
		for h := range f.installed {
			hosts = append(hosts, h)
		}
		sort.Strings(hosts)
		var parts []string
		for _, h := range hosts {
			qs, _ := json.Marshal(f.installed[h])
			parts = append(parts, fmt.Sprintf("%q:%s", h, qs))
		}
		return ok(`{"Installed_policies":[` + strings.Join(parts, ",") + `]}`)
	case "POST /restAPI/reinstall_policy":
		p := str("policy")
		if _, found := f.policies[p]; !found {
			return guardiumError("Policy not found: " + p)
		}
		for _, r := range f.policies[p] {
			if strings.HasPrefix(strings.ToUpper(r.Action), "IGNORE") && (r.Group == "" || len(f.members[normSpace(r.Group)]) == 0) {
				f.unsafe = append(f.unsafe, "politika ölçütsüz/boş gruba bağlı ignore kuralıyla yeniden yüklendi: "+r.Name)
			}
		}
		if h := str("api_target_host"); h != "" && h == f.failHost {
			return guardiumError("target host unreachable: " + h)
		}
		if h := str("api_target_host"); f.ambiguousReinstall[h] > 0 {
			f.ambiguousReinstall[h]--
			f.reinstalled = append(f.reinstalled, p+"|"+h) // the reinstall WAS DONE, the response was lost
			return nil, 0, errors.New("context deadline exceeded (simulated timeout)")
		}
		f.reinstalled = append(f.reinstalled, p+"|"+str("api_target_host"))
		return ok("policy reinstalled")
	}
	return []byte(`{"ErrorCode":"404","ErrorMessage":"unknown endpoint ` + endpoint + `"}`), http.StatusOK, nil
}

func (f *fakeCM) rule(policy, desc string) *fakeRule {
	for _, r := range f.policies[policy] {
		if normSpace(r.Name) == normSpace(desc) {
			return r
		}
	}
	return nil
}

func (f *fakeCM) ruleNames(policy string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.policies[policy] {
		out = append(out, r.Name)
	}
	return out
}

func (f *fakeCM) groupMembers(desc string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.members[normSpace(desc)]...)
}

func (f *fakeCM) unsafeStates() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.unsafe...)
}

func (f *fakeCM) callCount(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeCM) groupDescs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, g := range f.groups {
		out = append(out, g.Description)
	}
	sort.Strings(out)
	return out
}

func newTestIgnoreGuardium(t *testing.T) (*ignoreGuardium, *fakeCM) {
	t.Helper()
	cm := newFakeCM()
	gm := &GuardiumManager{}
	gm.healthRESTCall = cm.call
	return &ignoreGuardium{gm: gm, cmIP: "192.0.2.7", tok: "t"}, cm
}

func ignoreTestSettings() IgnoreSettings {
	s := defaultIgnoreSettings()
	s.Enabled, s.PolicyName = true, "Policy A"
	return s
}

func TestIgnoreGuardiumEnsureGroupAndMemberAreIdempotent(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	ctx := context.Background()
	set := ignoreTestSettings()
	desc := set.groupDesc(ignoreModeSTAPSession)

	gr, err := g.ensureGroup(ctx, set, desc)
	if err != nil || gr.ID == 0 || gr.Type != set.GroupType || gr.Application != "Public" {
		t.Fatalf("grup oluşturma: %+v %v", gr, err)
	}
	again, err := g.ensureGroup(ctx, set, desc)
	if err != nil || again.ID != gr.ID || cm.callCount("POST /restAPI/group") != 1 {
		t.Fatalf("ikinci çağrı yeni grup yaratmamalı: %+v %v (POST sayısı %d)", again, err, cm.callCount("POST /restAPI/group"))
	}
	member := IgnoreTuple{DBUser: "APP_BATCH", SourceProgram: "sqlplus", ClientIP: "10.1.2.3"}.member("")
	if err := g.addMember(ctx, desc, member); err != nil {
		t.Fatal(err)
	}
	members, err := g.groupMembers(ctx, gr.ID)
	if err != nil || !hasMember(members, member) {
		t.Fatalf("üye geri okunmalı: %v %v", members, err)
	}
	if err := g.removeMember(ctx, desc, member); err != nil || len(cm.groupMembers(desc)) != 0 {
		t.Fatalf("üye silme: %v %v", err, cm.groupMembers(desc))
	}
}

func TestIgnoreGuardiumRefusesAGroupOfAnotherType(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	set := ignoreTestSettings()
	cm.groups = append(cm.groups, gdGroup{ID: 5, Description: set.groupDesc(ignoreModeSTAPSession), Type: "Objects", Application: "Public"})
	cm.members[normSpace(set.groupDesc(ignoreModeSTAPSession))] = nil
	if _, err := g.ensureGroup(context.Background(), set, set.groupDesc(ignoreModeSTAPSession)); err == nil || !strings.Contains(err.Error(), "türü") {
		t.Fatalf("aynı adlı başka türde grup sessizce kullanılmamalı: %v", err)
	}
}

func TestIgnoreGuardiumRuleIsCreatedFirstAndVerified(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	ctx := context.Background()
	set := ignoreTestSettings()
	groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
	if _, err := g.ensureGroup(ctx, set, groupDesc); err != nil {
		t.Fatal(err)
	}
	if created, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION"); err != nil || !created {
		t.Fatalf("kural yaratılmalı ve bildirilmeli: created=%v err=%v", created, err)
	}
	if names := cm.ruleNames("Policy A"); len(names) != 2 || names[0] != ruleDesc || names[1] != "Log full details" {
		t.Fatalf("ignore kuralı politikanın EN ÜSTÜNDE olmalı (mevcut kurallardan önce): %v", names)
	}
	// The second call creates nothing.
	posts := cm.callCount("POST /restAPI/rule")
	if created, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION"); err != nil || created || cm.callCount("POST /restAPI/rule") != posts {
		t.Fatalf("idempotent olmalı ve yeniden yaratmamalı: created=%v err=%v", created, err)
	}
	// If someone moved the rule down it is put back at the very top.
	cm.mu.Lock()
	rules := cm.policies["Policy A"]
	cm.policies["Policy A"] = []*fakeRule{rules[1], rules[0]}
	cm.mu.Unlock()
	if _, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION"); err != nil {
		t.Fatal(err)
	}
	if names := cm.ruleNames("Policy A"); names[0] != ruleDesc {
		t.Fatalf("kural yeniden en üste alınmalı: %v", names)
	}
}

// In a session-level policy the rule is written with the SESSION type; to a normal policy with ACCESS ("0"). Guardium rejects the wrong type (2.0.74 lab:
// with "-ERP Session Level Policy" selected the ignore was rolled back with the error "Rule level of the rule does not match policy level").
func TestIgnoreGuardiumRuleTypeFollowsPolicyLevel(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	ctx := context.Background()
	set := ignoreTestSettings()
	groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
	if _, err := g.ensureGroup(ctx, set, groupDesc); err != nil {
		t.Fatal(err)
	}
	cm.mu.Lock()
	cm.policies["-ERP Session Level Policy"] = []*fakeRule{}
	cm.sessionPolicies = map[string]bool{"-ERP Session Level Policy": true}
	cm.mu.Unlock()
	// A normal policy's group ("Client IP/Src App./...") cannot be tied to a session rule (2.0.75 lab, error 2304); the rule is rolled back.
	if _, err := g.ensureRule(ctx, "-ERP Session Level Policy", ruleDesc, groupDesc, "IGNORE S-TAP SESSION"); err == nil || !strings.Contains(err.Error(), "not of type Tuples") {
		t.Fatalf("Tuples olmayan grup oturum kuralına bağlanmamalı: %v", err)
	}
	if names := cm.ruleNames("-ERP Session Level Policy"); len(names) != 0 {
		t.Fatalf("başarısız kural geri alınmalı: %v", names)
	}
	sessGroup := set.sessionGroupDesc(ignoreModeSTAPSession)
	if _, err := g.ensureSessionGroup(ctx, set, sessGroup); err != nil {
		t.Fatal(err)
	}
	if again, err := g.ensureSessionGroup(ctx, set, sessGroup); err != nil || again.Type != sessionTupleGroupType {
		t.Fatalf("oturum grubu Tuples türünde ve idempotent olmalı: %+v %v", again, err)
	}
	// An access rule's action is invalid in a session rule (error 5036): the rule is rolled back.
	if _, err := g.ensureRule(ctx, "-ERP Session Level Policy", ruleDesc, sessGroup, "IGNORE S-TAP SESSION"); err == nil || !strings.Contains(err.Error(), "Invalid action name") {
		t.Fatalf("IGNORE S-TAP SESSION oturum kuralında reddedilmeli: %v", err)
	}
	if names := cm.ruleNames("-ERP Session Level Policy"); len(names) != 0 {
		t.Fatalf("başarısız kural geri alınmalı: %v", names)
	}
	action, ok := set.actionFor(ignoreModeSTAPSession, true)
	if !ok || action != "IGNORE SESSION" {
		t.Fatalf("oturum kuralının S-TAP ignore eylemi: %q %v", action, ok)
	}
	if _, ok := set.actionFor(ignoreModeSQLSession, true); ok {
		t.Fatal("SQL düzeyi oturum kuralında sunulmamalı")
	}
	if _, err := g.ensureRule(ctx, "-ERP Session Level Policy", ruleDesc, sessGroup, action); err != nil {
		t.Fatalf("oturum düzeyindeki politikaya kural yazılmalı: %v", err)
	}
	if names := cm.ruleNames("-ERP Session Level Policy"); len(names) != 1 || names[0] != ruleDesc {
		t.Fatalf("oturum politikası kuralları: %v", names)
	}
	// The group criterion must be written in the session rule with tuplesGroup and verified together with its action (2.0.74 lab: the old field was ignored).
	if r := cm.rule("-ERP Session Level Policy", ruleDesc); r == nil || r.Group != sessGroup || r.Action != "IGNORE SESSION" {
		t.Fatalf("oturum kuralı tuple grubuna bağlı değil: %+v", r)
	}
	if _, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION"); err != nil {
		t.Fatalf("normal politikaya erişim kuralı yazılmalı: %v", err)
	}
	// If the live policy list cannot be obtained the synchronised list is consulted; if that does not exist either, an access rule (the earlier behaviour).
	cm.mu.Lock()
	cm.failOn["GET /restAPI/policy*"] = "temporarily unavailable"
	cm.mu.Unlock()
	g.sessionLevel = nil // the level is in the cache for one apply; a new apply reads again
	if got := g.ruleTypeFor(ctx, "-ERP Session Level Policy"); got != "0" {
		t.Fatalf("düzey bilinmiyorsa erişim kuralı: %q", got)
	}
}

func TestIgnoreGuardiumDoesNotOverwriteAHandEditedRule(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	ctx := context.Background()
	set := ignoreTestSettings()
	groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
	if _, err := g.ensureGroup(ctx, set, groupDesc); err != nil {
		t.Fatal(err)
	}
	// Someone manually turned the rule with the same name into another action.
	cm.policies["Policy A"] = append([]*fakeRule{{Name: ruleDesc, Group: groupDesc, Action: "LOG FULL DETAILS"}}, cm.policies["Policy A"]...)
	_, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION")
	if err == nil || !strings.Contains(err.Error(), "beklenenden farklı") {
		t.Fatalf("elle değiştirilmiş kuralın üzerine yazılmamalı: %v", err)
	}
	if r := cm.rule("Policy A", ruleDesc); r.Action != "LOG FULL DETAILS" {
		t.Fatalf("mevcut kural değişmemeli: %+v", r)
	}
	// A rule with "continue to next rule" on is also rejected (no other rule should run after the ignore).
	cm.policies["Policy A"][0].Action, cm.policies["Policy A"][0].Continue = "IGNORE S-TAP SESSION", true
	if _, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION"); err == nil || !strings.Contains(err.Error(), "devam") {
		t.Fatalf("devam eden kural reddedilmeli: %v", err)
	}
}

func TestIgnoreGuardiumNeverLeavesAnIgnoreActionWithoutCriteria(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// An Access rule with no criteria matches ALL sessions: the ignore action must be added only after the rule is tied to the tuple group; in whichever step the error occurs
	// there must be no "actioned but criterion-less" rule left in the saved policy.
	for _, failAt := range []string{"POST /restAPI/rule", "PUT /restAPI/update_rule", "POST /restAPI/rule_action", "PUT /restAPI/change_rule_order"} {
		g, cm := newTestIgnoreGuardium(t)
		ctx := context.Background()
		set := ignoreTestSettings()
		groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
		if _, err := g.ensureGroup(ctx, set, groupDesc); err != nil {
			t.Fatal(err)
		}
		cm.failOn[failAt] = "injected failure"
		created, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION")
		if err == nil || !strings.Contains(err.Error(), "injected failure") {
			t.Fatalf("%s: hata iletilmeli: %v", failAt, err)
		}
		// Even if the rule creation call fails, created=true is returned so that the rollback step tries to delete it (the rule may have been created despite the timeout).
		if !created {
			t.Fatalf("%s: created=true beklenirdi", failAt)
		}
		if u := cm.unsafeStates(); len(u) != 0 {
			t.Fatalf("%s: güvensiz durum oluştu: %v", failAt, u)
		}
		if r := cm.rule("Policy A", ruleDesc); r != nil && failAt != "PUT /restAPI/change_rule_order" {
			t.Fatalf("%s: yarım kalan kural silinmeli: %+v", failAt, r)
		}
		// Error in the ordering step: the rule is fully verified (criterion + action) but not in position 1; it is fixed when retried.
		if failAt == "PUT /restAPI/change_rule_order" {
			if r := cm.rule("Policy A", ruleDesc); r == nil || r.Group != groupDesc || r.Action != "IGNORE S-TAP SESSION" {
				t.Fatalf("sıralama hatasında kural eksiksiz olmalı: %+v", r)
			}
			if _, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION"); err != nil {
				t.Fatalf("yeniden deneme: %v", err)
			}
			if names := cm.ruleNames("Policy A"); names[0] != ruleDesc {
				t.Fatalf("yeniden denemede 1. sıraya alınmalı: %v", names)
			}
		}
	}
}

func TestIgnoreGuardiumRefusesAnExistingIgnoreRuleWithoutCriteriaAndWarns(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	set := ignoreTestSettings()
	groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
	cm.policies["Policy A"] = append([]*fakeRule{{Name: ruleDesc, Action: "IGNORE S-TAP SESSION"}}, cm.policies["Policy A"]...)
	_, err := g.ensureRule(context.Background(), "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION")
	if err == nil || !strings.Contains(err.Error(), "DİKKAT") {
		t.Fatalf("ölçütsüz ignore kuralı için uyarı verilmeli: %v", err)
	}
}

func TestIgnoreGuardiumCleansUpAHalfCreatedRule(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	ctx := context.Background()
	set := ignoreTestSettings()
	groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
	if _, err := g.ensureGroup(ctx, set, groupDesc); err != nil {
		t.Fatal(err)
	}
	cm.failOn["PUT /restAPI/update_rule"] = "Unknown criteria parameter"
	_, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, "IGNORE S-TAP SESSION")
	if err == nil || !strings.Contains(err.Error(), "Unknown criteria parameter") {
		t.Fatalf("Guardium'un hata iletisi kullanıcıya iletilmeli: %v", err)
	}
	if names := cm.ruleNames("Policy A"); len(names) != 1 || names[0] != "Log full details" {
		t.Fatalf("yarım kalan kural silinmeli: %v", names)
	}
}

func TestIgnoreGuardiumReinstallTargetsEveryInstalledApplianceAndReportsFailure(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	ctx := context.Background()
	cm.installed = map[string][]string{"collector1.example": {"Policy A", "Other"}, "collector2.example": {"Policy A"}, "collector3.example": {"Other"}}
	hosts, err := g.reinstall(ctx, "Policy A")
	if err != nil || len(hosts) != 2 || strings.Join(cm.reinstalled, ",") != "Policy A|collector1.example,Policy A|collector2.example" {
		t.Fatalf("yeniden yükleme yalnız politikanın kurulu olduğu cihazlara gitmeli: %v %v %v", hosts, err, cm.reinstalled)
	}
	// If one appliance fails an error is given but the other is tried and which one completed is reported.
	cm.failHost = "collector2.example"
	done, err := g.reinstall(ctx, "Policy A")
	if err == nil || !strings.Contains(err.Error(), "collector2.example") || len(done) != 1 || done[0] != "collector1.example" {
		t.Fatalf("kısmi başarı bildirilmeli: %v %v", done, err)
	}
	cm.failHost = ""
	cm.failOn["POST /restAPI/reinstall_policy*"] = "S-TAP busy"
	if _, err := g.reinstall(ctx, "Policy A"); err == nil || !strings.Contains(err.Error(), "S-TAP busy") {
		t.Fatalf("yeniden yükleme hatası iletilmeli: %v", err)
	}
}

func TestIgnoreGuardiumReinstallWarnsWhenTheApplianceDoesNotListThePolicyAfterwards(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	cm.installed = map[string][]string{"collector1.example": {"Policy A"}, "collector2.example": {"Policy A"}}
	// collector2 does not reflect the policy in the installed list although the call returned success.
	cm.hook = func(method, endpoint string) {
		if method == "POST" && strings.HasPrefix(endpoint, "/restAPI/reinstall_policy") {
			delete(cm.installed, "collector2.example")
		}
	}
	done, err := g.reinstall(context.Background(), "Policy A")
	if err != nil || len(done) != 2 {
		t.Fatalf("uyarı hata sayılmamalı (liste gecikebilir): %v %v", done, err)
	}
	warned := false
	for _, l := range g.log {
		if strings.Contains(l, "UYARI") && strings.Contains(l, "collector2.example") {
			warned = true
		}
		if strings.Contains(l, "UYARI") && strings.Contains(l, "collector1.example") {
			t.Fatalf("listede görünen cihaz için uyarı olmamalı: %v", g.log)
		}
	}
	if !warned {
		t.Fatalf("görünmeyen cihaz için uyarı beklenirdi: %v", g.log)
	}
}

func TestIgnoreGuardiumReinstallRefusesWhenNoInstalledApplianceIsKnown(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// A reinstall without a target may go to the wrong place (or nowhere): the ignore looks written but is not active on any collector. An error is given instead.
	g, cm := newTestIgnoreGuardium(t)
	cm.installed = map[string][]string{"collector1.example": {"Another policy"}}
	_, err := g.reinstall(context.Background(), "Policy A")
	if !errors.Is(err, errNoInstalledAppliance) {
		t.Fatalf("kurulu cihaz yoksa errNoInstalledAppliance beklenirdi: %v", err)
	}
	if cm.callCount("POST /restAPI/reinstall_policy") != 0 {
		t.Fatal("hiçbir yeniden yükleme çağrısı yapılmamalı")
	}
	// If the list never returns (empty response) and there is no cache either (no ClickHouse in the test) the same result.
	cm.installed = map[string][]string{}
	if apps, _ := g.installedAppliances(context.Background(), "Policy A"); len(apps) != 0 {
		t.Fatalf("kurulu cihaz bulunmamalı: %v", apps)
	}
}

func TestIgnoreGuardiumInstalledAppliancesAreReadLiveAndMatchLoosely(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	cm.installed = map[string][]string{"b.example": {"policy  a"}, "a.example": {"Policy A"}, "c.example": {"x"}}
	apps, src := g.installedAppliances(context.Background(), "Policy A")
	if src != "guardium" || strings.Join(apps, ",") != "a.example,b.example" {
		t.Fatalf("kurulu cihazlar canlı okunmalı (boşluk/harf farkı yok sayılır): %v (%s)", apps, src)
	}
}

func TestIgnoreGuardiumDeleteRuleLeavesAHandEditedRuleAlone(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	ctx := context.Background()
	set := ignoreTestSettings()
	groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
	// A rule with the same name was manually turned into something else (tied to another group): a rule QubeSight did not write is not touched.
	cm.policies["Policy A"] = append([]*fakeRule{{Name: ruleDesc, Group: "Başka grup", Action: "ALLOW"}}, cm.policies["Policy A"]...)
	if err := g.deleteRuleIfPresent(ctx, "Policy A", ruleDesc, groupDesc); err != nil {
		t.Fatal(err)
	}
	if cm.rule("Policy A", ruleDesc) == nil {
		t.Fatal("elle değiştirilmiş kural silinmemeli")
	}
	// Unconditional deletion (for a rule we have just created ourselves) deletes.
	if err := g.deleteRuleIfPresent(ctx, "Policy A", ruleDesc, ""); err != nil || cm.rule("Policy A", ruleDesc) != nil {
		t.Fatalf("koşulsuz silme kuralı silmeli: %v", err)
	}
}

// rollback scenarios: ignoreWrite directly, on the fake CM.

func newRollbackFixture(t *testing.T, extraMembers ...string) (*ignoreWrite, *fakeCM, IgnoreSettings) {
	t.Helper()
	g, cm := newTestIgnoreGuardium(t)
	ctx := context.Background()
	set := ignoreTestSettings()
	groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
	gr, err := g.ensureGroup(ctx, set, groupDesc)
	if err != nil {
		t.Fatal(err)
	}
	member := IgnoreTuple{DBUser: "APP", SourceProgram: "java", ClientIP: "10.0.0.5"}.member("")
	for _, m := range extraMembers {
		if err := g.addMember(ctx, groupDesc, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.addMember(ctx, groupDesc, member); err != nil {
		t.Fatal(err)
	}
	return &ignoreWrite{g: g, policy: "Policy A", groupDesc: groupDesc, ruleDesc: ruleDesc, member: member, groupID: gr.ID, added: true}, cm, set
}

func TestIgnoreRollbackRemovesTheRuleBeforeTheLastMember(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	w, cm, set := newRollbackFixture(t)
	ctx := context.Background()
	created, err := w.g.ensureRule(ctx, "Policy A", w.ruleDesc, w.groupDesc, set.ActionNames[ignoreModeSTAPSession])
	if err != nil || !created {
		t.Fatal(err, created)
	}
	w.ruleCreated = true
	w.reinstalled = []string{"collector1.example"}
	start := len(cm.calls)
	res := w.rollback(ctx)
	if !res.Clean || len(res.Leftover) != 0 {
		t.Fatalf("temiz geri alma beklenirdi: %+v", res)
	}
	// ORDER: the rule must be deleted BEFORE the last member (a rule tied to an empty group must never remain in the saved policy).
	ruleAt, memberAt := -1, -1
	for i, c := range cm.calls[start:] {
		switch {
		case strings.HasPrefix(c, "DELETE /restAPI/rule") && ruleAt < 0:
			ruleAt = i
		case strings.HasPrefix(c, "DELETE /restAPI/group_member") && memberAt < 0:
			memberAt = i
		}
	}
	if ruleAt < 0 || memberAt < 0 || ruleAt > memberAt {
		t.Fatalf("kural üyeden önce silinmeli: kural çağrısı %d, üye çağrısı %d (%v)", ruleAt, memberAt, cm.calls[start:])
	}
	if cm.rule("Policy A", w.ruleDesc) != nil || len(cm.groupMembers(w.groupDesc)) != 0 {
		t.Fatalf("kural ve üye kalkmalı: %v %v", cm.ruleNames("Policy A"), cm.groupMembers(w.groupDesc))
	}
	// Since it was partially reinstalled, the rolled-back policy must be reinstalled; a rule tied to an empty group must never have been loaded.
	if cm.callCount("POST /restAPI/reinstall_policy") != 1 {
		t.Fatalf("geri alınmış politika yeniden basılmalı: %v", cm.reinstalled)
	}
	if u := cm.unsafeStates(); len(u) != 0 {
		t.Fatalf("güvensiz durum oluştu: %v", u)
	}
}

func TestIgnoreRollbackKeepsTheMemberWhenTheRuleCannotBeDeleted(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	w, cm, set := newRollbackFixture(t)
	ctx := context.Background()
	if _, err := w.g.ensureRule(ctx, "Policy A", w.ruleDesc, w.groupDesc, set.ActionNames[ignoreModeSTAPSession]); err != nil {
		t.Fatal(err)
	}
	w.ruleCreated = true
	cm.failOn["DELETE /restAPI/rule*"] = "rule is locked"
	res := w.rollback(ctx)
	if res.Clean || len(res.Leftover) == 0 {
		t.Fatalf("kural silinemediyse temiz değil: %+v", res)
	}
	// As long as the rule stays in place the member stays in place too: no rule tied to an empty group arises.
	if len(cm.groupMembers(w.groupDesc)) != 1 || cm.rule("Policy A", w.ruleDesc) == nil {
		t.Fatalf("üye yerinde kalmalı: %v", cm.groupMembers(w.groupDesc))
	}
	// There is no step that triggers a reinstall (nothing was rolled back).
	if cm.callCount("POST /restAPI/reinstall_policy") != 0 {
		t.Fatal("yeniden yükleme yapılmamalı")
	}
}

func TestIgnoreRollbackOnlyRemovesOurMemberWhenOthersRemain(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	other := IgnoreTuple{DBUser: "OTHER", SourceProgram: "python", ClientIP: "10.0.0.9"}.member("")
	w, cm, set := newRollbackFixture(t, other)
	ctx := context.Background()
	// The rule existed beforehand (for other buckets); this call did not create it.
	if _, err := w.g.ensureRule(ctx, "Policy A", w.ruleDesc, w.groupDesc, set.ActionNames[ignoreModeSTAPSession]); err != nil {
		t.Fatal(err)
	}
	res := w.rollback(ctx)
	if !res.Clean {
		t.Fatalf("temiz geri alma beklenirdi: %+v", res)
	}
	if cm.rule("Policy A", w.ruleDesc) == nil {
		t.Fatal("diğer demetler için var olan kural silinmemeli")
	}
	if m := cm.groupMembers(w.groupDesc); len(m) != 1 || memberKey(m[0]) != memberKey(other) {
		t.Fatalf("yalnız bu çağrının eklediği üye kalkmalı: %v", m)
	}
}

func TestIgnoreRollbackNeverDeletesAHandEditedRule(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	w, cm, _ := newRollbackFixture(t)
	// A rule with the same name was manually turned into something else: ensureRule had rejected it (created=false); the rollback must not delete the rule, only remove the member.
	cm.policies["Policy A"] = append([]*fakeRule{{Name: w.ruleDesc, Group: "Başka grup", Action: "ALLOW"}}, cm.policies["Policy A"]...)
	res := w.rollback(context.Background())
	if !res.Clean || cm.rule("Policy A", w.ruleDesc) == nil {
		t.Fatalf("elle değiştirilmiş kural silinmemeli: %+v %v", res, cm.ruleNames("Policy A"))
	}
	if len(cm.groupMembers(w.groupDesc)) != 0 {
		t.Fatal("üye kaldırılmalı")
	}
}

func TestIgnoreRollbackReportsAMemberThatCannotBeRemoved(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	w, cm, _ := newRollbackFixture(t)
	cm.failOn["DELETE /restAPI/group_member*"] = "member busy"
	res := w.rollback(context.Background())
	if res.Clean || len(res.Leftover) != 1 || !strings.Contains(res.Leftover[0], "tuple üyesi") {
		t.Fatalf("kaldırılamayan üye kalıntı olarak bildirilmeli: %+v", res)
	}
}

func TestIgnorePreflightProvesThePathAndLeavesNothingBehind(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	res := g.preflight(context.Background(), ignoreTestSettings(), IgnorePreflightOptions{})
	if !res.OK {
		t.Fatalf("ön kontrol geçmeli: %+v", res.Steps)
	}
	keys := map[string]bool{}
	for _, st := range res.Steps {
		keys[st.Key] = st.OK || st.Skipped
	}
	for _, k := range []string{"rest", "group_create", "member_add", "member_readback", "member_remove", "group_delete", "policy", "installed", "rule_path"} {
		if !keys[k] {
			t.Errorf("adım %q başarılı olmalı: %+v", k, res.Steps)
		}
	}
	if len(res.Leftover) != 0 || len(cm.groupDescs()) != 0 || len(cm.policies) != 1 || len(cm.ruleNames("Policy A")) != 1 {
		t.Fatalf("ön kontrol geçici hiçbir şey bırakmamalı, kurulu politikaya dokunmamalı: %+v grup=%v politika=%v", res.Leftover, cm.groupDescs(), cm.policies)
	}
	if cm.callCount("POST /restAPI/reinstall_policy") != 0 {
		t.Fatal("ön kontrol hiçbir politikayı yeniden yüklememeli")
	}
}

func TestIgnorePreflightFailsWhenThePolicyIsInstalledNowhere(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	cm.installed = map[string][]string{}
	res := g.preflight(context.Background(), ignoreTestSettings(), IgnorePreflightOptions{})
	if res.OK {
		t.Fatalf("politika hiçbir cihazda kurulu değilse ön kontrol başarısız olmalı: %+v", res.Steps)
	}
	found := false
	for _, st := range res.Steps {
		if st.Key == "installed" && !st.OK {
			found = true
		}
	}
	if !found {
		t.Fatalf("installed adımı başarısız görünmeli: %+v", res.Steps)
	}
}

func TestIgnorePreflightReportsTheGuardiumErrorAndLeftovers(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	cm.failOn["POST /restAPI/group_member*"] = "Tuple syntax error"
	res := g.preflight(context.Background(), ignoreTestSettings(), IgnorePreflightOptions{})
	if res.OK {
		t.Fatalf("üye eklenemezse ön kontrol başarısız olmalı: %+v", res.Steps)
	}
	var detail string
	for _, st := range res.Steps {
		if st.Key == "member_add" {
			detail = st.Detail
		}
	}
	if !strings.Contains(detail, "Tuple syntax error") {
		t.Fatalf("Guardium'un hata iletisi görünmeli: %q", detail)
	}
	// A temporary group that cannot be deleted is reported as "leftover" (the user cleans it up manually).
	g2, cm2 := newTestIgnoreGuardium(t)
	cm2.failOn["DELETE /restAPI/group*"] = "Group is referenced"
	res2 := g2.preflight(context.Background(), ignoreTestSettings(), IgnorePreflightOptions{})
	if len(res2.Leftover) == 0 {
		t.Fatalf("silinemeyen grup kalıntı olarak bildirilmeli: %+v", res2)
	}
}

// ---- uncertain error classification and rewind (second review) ----

func TestIsAmbiguousFailureClassification(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// Guardium's own (definitive) rejection is NOT uncertain; transport/context errors and 5xx are uncertain (the operation may have been done in Guardium).
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"ErrorCode (HTTP 200)", fmt.Errorf("POST /x: %w", &guardiumReplyError{Status: 200, Msg: "Guardium hatası (1): reddedildi"}), false},
		{"HTTP 400", &guardiumReplyError{Status: 400, Msg: "Guardium HTTP 400"}, false},
		{"HTTP 502", &guardiumReplyError{Status: 502, Msg: "Guardium HTTP 502"}, true},
		{"zaman aşımı", fmt.Errorf("POST /x: %w", context.DeadlineExceeded), true},
		{"bağlam iptali", context.Canceled, true},
		{"düz hata", errors.New("connection reset by peer"), true},
	}
	for _, c := range cases {
		if got := isAmbiguousFailure(c.err); got != c.want {
			t.Errorf("%s: %v, beklenen %v", c.name, got, c.want)
		}
	}
	if err := guardiumResponseError([]byte(`{"ErrorCode":"1","ErrorMessage":"x"}`), 200); isAmbiguousFailure(err) {
		t.Fatal("ErrorCode yanıtı kesin ret sayılmalı")
	}
	if err := guardiumResponseError([]byte(`bad gateway`), 502); !isAmbiguousFailure(err) {
		t.Fatal("HTTP 502 belirsiz sayılmalı")
	}
}

func TestIgnoreGuardiumReinstallOnSeparatesDoneAmbiguousAndRefusedHosts(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	g, cm := newTestIgnoreGuardium(t)
	cm.installed = map[string][]string{"a.corp": {"Policy A"}, "b.corp": {"Policy A"}, "c.corp": {"Policy A"}}
	cm.ambiguousReinstall["b.corp"] = 1 // timeout (the reinstall was done)
	cm.failHost = "c.corp"              // Guardium kesin reddediyor
	done, maybe, err := g.reinstallOn(context.Background(), "Policy A", []string{"a.corp", "b.corp", "c.corp"})
	if err == nil || strings.Join(done, ",") != "a.corp" || strings.Join(maybe, ",") != "b.corp" {
		t.Fatalf("done=[a] maybe=[b] ve hata beklenirdi: done=%v maybe=%v err=%v", done, maybe, err)
	}
}

func TestIgnoreRollbackRepushesToEveryHostThatMayHaveTheNewPolicy(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	w, cm, set := newRollbackFixture(t)
	ctx := context.Background()
	if _, err := w.g.ensureRule(ctx, "Policy A", w.ruleDesc, w.groupDesc, set.ActionNames[ignoreModeSTAPSession]); err != nil {
		t.Fatal(err)
	}
	w.ruleCreated = true
	cm.installed = map[string][]string{"collector1.example": {"Policy A"}}
	w.reinstalled = []string{"collector1.example"} // the appliance whose call timed out is here too (it may have received the new policy)
	res := w.rollback(ctx)
	if !res.Clean {
		t.Fatalf("temiz geri alma beklenirdi: %+v", res)
	}
	if cm.callCount("POST /restAPI/reinstall_policy") != 1 {
		t.Fatalf("temiz politika belirsiz cihaza yeniden basılmalı: %v", cm.reinstalled)
	}
	// If the rewind reinstall fails too it is not counted as clean (the system retries).
	w2, cm2, set2 := newRollbackFixture(t)
	if _, err := w2.g.ensureRule(ctx, "Policy A", w2.ruleDesc, w2.groupDesc, set2.ActionNames[ignoreModeSTAPSession]); err != nil {
		t.Fatal(err)
	}
	w2.ruleCreated = true
	w2.reinstalled = []string{"collector1.example"}
	cm2.failOn["POST /restAPI/reinstall_policy*"] = "busy"
	if res := w2.rollback(ctx); res.Clean || len(res.Leftover) == 0 {
		t.Fatalf("yeniden basma başarısızsa temiz değil: %+v", res)
	}
}

func TestIgnoreRollbackMemberRemovalIsSkippedWhenKnownAbsentUnlessItMayHaveBeenAdded(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// The member is not in the group (known for certain) and there is no sign it may have been added: no removal call is made (deleting a non-existent member would give an error and a clean rollback would look dirty).
	w, cm, _ := newRollbackFixture(t)
	ctx := context.Background()
	if err := w.g.removeMember(ctx, w.groupDesc, w.member); err != nil { // the member is already absent
		t.Fatal(err)
	}
	start := len(cm.calls)
	if res := w.rollback(ctx); !res.Clean {
		t.Fatalf("olmayan üye temiz geri almayı bozmamalı: %+v", res)
	}
	for _, c := range cm.calls[start:] {
		if strings.HasPrefix(c, "DELETE /restAPI/group_member") {
			t.Fatalf("olmayan üye için silme çağrısı yapılmamalı: %v", cm.calls[start:])
		}
	}
	// If the add was reported successful but could not be read from the group (a display difference) the removal is tried ANYWAY.
	w2, cm2, _ := newRollbackFixture(t)
	if err := w2.g.removeMember(ctx, w2.groupDesc, w2.member); err != nil {
		t.Fatal(err)
	}
	w2.maybeAdded = true
	start = len(cm2.calls)
	res := w2.rollback(ctx)
	attempted := false
	for _, c := range cm2.calls[start:] {
		if strings.HasPrefix(c, "DELETE /restAPI/group_member") {
			attempted = true
		}
	}
	if !attempted || res.Clean {
		t.Fatalf("maybeAdded iken çıkarma denenmeli (fake'te üye yok → kalıntı): attempted=%v %+v", attempted, res)
	}
}

func TestIgnoreRollbackOfAnUncertainMemberWriteIsNeverClean(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// The write call timed out and the member is absent now: Guardium may complete the operation later -> a trace is left (revert_failed), the system looks again.
	w, _, _ := newRollbackFixture(t)
	ctx := context.Background()
	if err := w.g.removeMember(ctx, w.groupDesc, w.member); err != nil {
		t.Fatal(err)
	}
	w.uncertain = true
	res := w.rollback(ctx)
	if res.Clean || len(res.Leftover) == 0 || !strings.Contains(strings.Join(res.Leftover, " "), "belirsiz") {
		t.Fatalf("belirsiz yazım temiz sayılmamalı: %+v", res)
	}
}

func TestIgnoreLeaseOutlivesOperationPlusRollback(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	if ignoreLeaseTTL < ignoreOpTimeout+ignoreRollbackTimeout {
		t.Fatalf("kira işlem + geri alma süresinden kısa olmamalı: %v < %v + %v", ignoreLeaseTTL, ignoreOpTimeout, ignoreRollbackTimeout)
	}
	if ignoreStuckAfter <= ignoreLeaseTTL {
		t.Fatalf("takılı kayıt eşiği kira süresinden uzun olmalı (uygulaması süren kayıt toparlanmasın): %v <= %v", ignoreStuckAfter, ignoreLeaseTTL)
	}
}
