// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/reportdelivery"
)

// Create/update tools for Ask AI and MCP (2.0.96). User request: "it should be able to create rules, policies, alarms, reports; not delete".
//
// "Policy" means QubeSight's own alarm rules (detection + notification policy: Alarms and Notifications > Rules). Guardium policies,
// ingest policies and pipeline rules are OUTSIDE these tools: they change the log flow and carry a risk of log loss.
//
// Tools:
//   - create_alert_rule, update_alert_rule (update only adds/changes: parameters are merged, channels are added, recipients
//     and parameter keys are not deleted; including enabling/disabling), create_saved_report (add only; the endpoint that replaces the
//     full list is not used), create_report_delivery (off by default).
//   - There is no delete tool; there is also no way meaning "change and throw the old one away".
//
// Approval: the model only produces a PROPOSAL. The proposal is stored on the server (ai_change_proposals, migration 071) and approved with a single-use token.
// The token is given to the user (in chat to the UI's approval card, in MCP to the client); it is never given to the model in chat, the model cannot
// approve its own proposal. The approval must come from the same user (in MCP from the same key), with the digest of the proposal's full content; if the content changed, it
// expired or it was used before, it is rejected. The change is applied as an internal request with the approver's own identity, with the same role decision (auth.Decide):
// an auditor cannot propose anything, only a role that can do it in the UI can do it here.

const (
	aiChangeTTL     = 15 * time.Minute
	aiChangeViaChat = "chat"
	aiChangeViaMCP  = "mcp"
	// aiChangeViaConsole: approving, in the key owner's browser session (in the UI), a change proposed with an MCP key. The MCP client
	// cannot approve its own proposal (SEC-05 #3): the approval token never returns to the client, the proposal is approved only by its id.
	aiChangeViaConsole = "console"
)

// aiChangeField is a row on the approval card (before/after in an update). Label is Turkish; its English is also written to the JSON (label_en)
// (i18n rule: field names must not appear in Turkish in the English UI). A label not in the dictionary (e.g. params.x, a raw key) goes as it is.
type aiChangeField struct {
	Label  string `json:"label"`
	Before string `json:"before,omitempty"`
	After  string `json:"after"`
	// AfterEN: if the English of the value differs from the Turkish (e.g. the name of the rule type); if empty, the aiChangeValueEN dictionary is consulted.
	AfterEN string `json:"after_en,omitempty"`
}

// aiChangeValueEN: the English of the Turkish values seen on the card (fmtVal's on/off).
var aiChangeValueEN = map[string]string{"etkin": "on", "devre dışı": "off", "açık": "on", "kapalı": "off"}

func valueEN(v string) string {
	if e, ok := aiChangeValueEN[v]; ok {
		return e
	}
	return v
}

var aiChangeFieldEN = map[string]string{
	"Ad": "Name", "Tür": "Type", "Parametreler": "Parameters", "Önem": "Severity", "Durum": "Status", "Kanallar": "Channels",
	"Açıklama": "Description", "Kanal ekle": "Add channel", "Temel rapor": "Base report", "Süzgeçler": "Filters",
	"Varsayılan aralık": "Default range", "Rapor": "Report", "Aralık": "Range", "Takvim": "Schedule", "Alıcılar": "Recipients", "Biçim": "Format",
	"Kişi": "Person", "Konu": "Subject", "Kayıt": "Evidence",
	"Akış": "Flow", "Çalıştırma": "Run", "Bulgu": "Finding", "Kural": "Rule", "Asistan güveni": "Assistant confidence", "Grup": "Group", "Gerekçe": "Reason",
}

func (f aiChangeField) MarshalJSON() ([]byte, error) {
	en := f.Label
	if v, ok := aiChangeFieldEN[f.Label]; ok {
		en = v
	}
	afterEN := f.AfterEN
	if afterEN == "" {
		afterEN = valueEN(f.After)
	}
	type plain aiChangeField
	return json.Marshal(struct {
		plain
		LabelEN  string `json:"label_en"`
		AfterEN  string `json:"after_en"`
		BeforeEN string `json:"before_en,omitempty"`
	}{plain(f), en, afterEN, valueEN(f.Before)})
}

// aiChangeSummary is the human summary of the proposal.
type aiChangeSummary struct {
	Title      Loc             `json:"title"`
	Action     string          `json:"action"`      // create | update
	ObjectType string          `json:"object_type"` // alert_rule | report | report_delivery
	Fields     []aiChangeField `json:"fields"`
	Notes      []Loc           `json:"notes,omitempty"`
}

// aiChange is the change to be applied itself: which documented API endpoint, with which body.
type aiChange struct {
	Tool    string          `json:"tool"`
	Method  string          `json:"method"`
	Path    string          `json:"path"`
	Body    any             `json:"body"`
	Summary aiChangeSummary `json:"-"`
}

// aiWriteTool is a write tool: plan validates the arguments, reads the rule/report, computes the diff and returns the change to be applied
// (it writes nothing).
type aiWriteTool struct {
	Name        string
	Title       string
	Description string
	Schema      json.RawMessage
	plan        func(ctx context.Context, c *mcpCall, args map[string]any) (*aiChange, error)
}

// ---- helpers ----

func aiArgStrings(a map[string]any, k string) []string {
	var out []string
	switch v := a[k].(type) {
	case []any:
		for _, x := range v {
			if s := strings.TrimSpace(fmt.Sprint(x)); s != "" {
				out = append(out, s)
			}
		}
	case string:
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func aiArgMap(a map[string]any, k string) map[string]any {
	if m, ok := a[k].(map[string]any); ok {
		return m
	}
	if s, ok := a[k].(string); ok && strings.HasPrefix(strings.TrimSpace(s), "{") {
		var m map[string]any
		if json.Unmarshal([]byte(s), &m) == nil {
			return m
		}
	}
	return nil
}

// aiArgParams: report filters {"DB_USER":"X"} or [{"key":"DB_USER","value":"X"}].
func aiArgParams(a map[string]any, k string) []GuardiumReportParamItem {
	out := []GuardiumReportParamItem{}
	switch v := a[k].(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for x := range v {
			keys = append(keys, x)
		}
		sort.Strings(keys)
		for _, x := range keys {
			out = append(out, GuardiumReportParamItem{Key: x, Value: fmt.Sprint(v[x])})
		}
	case []any:
		for _, it := range v {
			if m, ok := it.(map[string]any); ok && argStr(m, "key") != "" {
				out = append(out, GuardiumReportParamItem{Key: argStr(m, "key"), Value: argStr(m, "value")})
			}
		}
	}
	return out
}

func fmtVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "etkin"
		}
		return "devre dışı"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func fmtParams(p map[string]any) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+fmtVal(p[k]))
	}
	return strings.Join(parts, ", ")
}

// canonicalPayload is the stable JSON of the proposal's content (the digest is taken over it; what is read from JSONB returns to the same form).
func canonicalPayload(v any) ([]byte, string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, "", err
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, "", err
	}
	canon, err := json.Marshal(generic)
	if err != nil {
		return nil, "", err
	}
	h := sha256.Sum256(canon)
	return canon, hex.EncodeToString(h[:]), nil
}

func newChangeToken() (string, string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	tok := "qsc_" + hex.EncodeToString(b)
	h := sha256.Sum256([]byte(tok))
	return tok, hex.EncodeToString(h[:]), nil
}

// subGet is a read request with the role decision.
func (c *mcpCall) subGet(ctx context.Context, path string) (map[string]any, error) {
	return c.sub(ctx, http.MethodGet, path, nil, nil)
}

// alertRuleByID finds the rule in the list the caller sees.
func (c *mcpCall) alertRuleByID(ctx context.Context, id string) (map[string]any, error) {
	out, err := c.subGet(ctx, "/api/v1/assurance/alert-rules")
	if err != nil {
		return nil, err
	}
	rules, _ := out["rules"].([]any)
	if rules == nil {
		rules, _ = out["items"].([]any)
	}
	for _, x := range rules {
		if m, ok := x.(map[string]any); ok && argStr(m, "id") == id {
			return m, nil
		}
	}
	return nil, &mcpToolError{msg: "alert rule not found: " + id}
}

// channelNames validates the channel ids (only EXISTING channels; no new channel or credential is created).
func (c *mcpCall) channelNames(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := c.subGet(ctx, "/api/v1/assurance/notifications/channels")
	if err != nil {
		return nil, err
	}
	byID := map[string]string{}
	if chs, ok := out["channels"].([]any); ok {
		for _, x := range chs {
			if m, ok := x.(map[string]any); ok {
				byID[argStr(m, "id")] = argStr(m, "name") + " (" + argStr(m, "type") + ")"
			}
		}
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		n, ok := byID[id]
		if !ok {
			return nil, &mcpToolError{msg: "unknown notification channel id: " + id + " (use list_notification_channels; new channels cannot be created here)"}
		}
		names = append(names, n)
	}
	return names, nil
}

// ---- tools ----

func (a *Assurance) aiWriteTools() []aiWriteTool {
	kindNames := []string{}
	for _, k := range alertKindCatalog() {
		kindNames = append(kindNames, k.Kind)
	}
	sort.Strings(kindNames)
	kindsJSON, _ := json.Marshal(kindNames)
	return []aiWriteTool{
		{
			Name:  "create_alert_rule",
			Title: "Propose a new alert rule",
			Description: "Propose a NEW QubeSight alert rule (detection + notification policy). Nothing is created until the user confirms. Kind " +
				"\"security_detection\" alerts on Security dashboard detections: params {detector: sqli_any|sqli_exploitation|sqli_data|sqli_command|" +
				"sqli_probing|sqli_side_channel|data_tampering|schema_tampering|malicious_proc|priv_esc, threshold (events per window, 1 = every event), " +
				"window_minutes, group_by: user_ip|user|ip, followed_by: \"\"|tampering, follow_minutes}. Other kinds: see the alert rule catalog " +
				"(login_burst {threshold, window_minutes}, priv_change, audit_disable, object_op {ops, min_level}, mass_read …). channel_ids must be " +
				"existing channels (list_notification_channels). Use preview_alert_rule first to show what it would have matched.",
			Schema: mcpSchema(`"name":{"type":"string","maxLength":120},"description":{"type":"string","maxLength":1000},"kind":{"type":"string","enum":`+string(kindsJSON)+`},`+
				`"params":{"type":"object"},"severity":{"type":"string","enum":["info","low","medium","high","critical"]},"enabled":{"type":"boolean"},`+
				`"channel_ids":{"type":"array","items":{"type":"string"}},"dedupe_minutes":{"type":"integer","minimum":1,"maximum":10080}`, "name", "kind"),
			plan: a.planCreateAlertRule,
		},
		{
			Name:  "update_alert_rule",
			Title: "Propose a change to an alert rule",
			Description: "Propose a change to an existing alert rule: name, description, severity, params (merged into the current params; keys are never " +
				"removed), enabled (enable/disable), add_channel_ids (attach existing notification channels; nothing is detached), dedupe/renotify minutes. " +
				"The rule kind cannot change and rules cannot be deleted. Nothing changes until the user confirms.",
			Schema: mcpSchema(`"rule_id":{"type":"string"},"name":{"type":"string","maxLength":120},"description":{"type":"string","maxLength":1000},`+
				`"severity":{"type":"string","enum":["info","low","medium","high","critical"]},"params":{"type":"object"},"enabled":{"type":"boolean"},`+
				`"add_channel_ids":{"type":"array","items":{"type":"string"}},"dedupe_minutes":{"type":"integer","minimum":1,"maximum":10080},"renotify_minutes":{"type":"integer","minimum":1,"maximum":43200}`, "rule_id"),
			plan: a.planUpdateAlertRule,
		},
		{
			Name:  "create_saved_report",
			Title: "Propose a saved report",
			Description: "Propose a NEW saved report in Reports: a copy of an existing report template (base_report, e.g. the report name returned by " +
				"ask_activity or list_reports) with saved filters (params, e.g. {\"DB_USER\":\"QS_ATA_WEB\"} or the params list from ask_activity's " +
				"report) and a default time range (1h, 24h, 7d, 30d or 1y; there is no all-time range). Never overwrites an existing report. Nothing is created until the user confirms.",
			Schema: mcpSchema(`"name":{"type":"string","maxLength":120},"description":{"type":"string","maxLength":500},"base_report":{"type":"string"},`+
				`"params":{"description":"Filters: object {KEY: value} or list of {key, value}."},"time_range":{"type":"string","enum":["1h","24h","7d","30d","1y"]}`, "name", "base_report"),
			plan: a.planCreateSavedReport,
		},
		{
			Name:  "create_report_delivery",
			Title: "Propose a scheduled report delivery",
			Description: "Propose a NEW scheduled report e-mail delivery (Enterprise): report_name, params (filters), window (last_24h, last_7d, last_30d, " +
				"previous_day, previous_week, previous_month), schedule {kind: daily|weekly|monthly, hour, minute, weekdays [1-7], month_day}, recipients " +
				"(e-mail addresses), formats (csv, pdf, link). Created DISABLED unless enabled=true. Nothing is created until the user confirms.",
			Schema: mcpSchema(`"name":{"type":"string","maxLength":120},"report_name":{"type":"string"},"params":{"description":"Filters."},`+
				`"window":{"type":"string","enum":["last_24h","last_7d","last_30d","previous_day","previous_week","previous_month"]},"schedule":{"type":"object"},`+
				`"recipients":{"type":"array","items":{"type":"string"}},"formats":{"type":"array","items":{"type":"string","enum":["csv","pdf","link"]}},`+
				`"enabled":{"type":"boolean"},"message":{"type":"string","maxLength":1000}`, "name", "report_name", "window", "schedule", "recipients"),
			plan: a.planCreateDelivery,
		},
		{
			Name:  "open_person_tickets",
			Title: "Propose person tickets by mail",
			Description: "Propose opening one QubeSight ticket per PERSON behind suspicious database activity and mailing each person (Enterprise). Give alert_ids " +
				"(from the alerts list) or accounts [{db_user, server, note}]. The directory resolves each account to a person; accounts that cannot be resolved " +
				"are looked up in LDAP automatically when LDAP is configured (the user sees the mark LDAP on the confirm card); accounts still unresolved " +
				"are listed and not mailed (the user types their address on the Tickets screen). Optional lang (tr|en) sets the ticket mail language. Open tickets for the same person are reused, not duplicated. " +
				"Nothing is created or mailed until the user confirms.",
			Schema: mcpSchema(`"alert_ids":{"type":"array","items":{"type":"integer"},"maxItems":50},` +
				`"lang":{"type":"string","enum":["tr","en"]},` +
				`"accounts":{"type":"array","maxItems":20,"items":{"type":"object","properties":{"db_user":{"type":"string"},"os_user":{"type":"string"},"server":{"type":"string"},"note":{"type":"string","maxLength":300}}}}`),
			plan: a.planOpenPersonTickets,
		},
	}
}

func catalogKind(kind string) (AlertKindInfo, bool) {
	for _, k := range alertKindCatalog() {
		if k.Kind == kind {
			return k, true
		}
	}
	return AlertKindInfo{}, false
}

func (a *Assurance) planCreateAlertRule(ctx context.Context, c *mcpCall, args map[string]any) (*aiChange, error) {
	name := argStr(args, "name")
	kind := orStr(argStr(args, "kind"), "security_detection")
	info, ok := catalogKind(kind)
	if !ok {
		return nil, &mcpToolError{msg: "unknown rule kind: " + kind}
	}
	if name == "" || len(name) > 120 {
		return nil, &mcpToolError{msg: "name is required (at most 120 characters)"}
	}
	if err := aiRejectUnsupportedParams(kind, aiArgMap(args, "params")); err != nil {
		return nil, err
	}
	params := map[string]any{}
	for k, v := range info.Defaults {
		params[k] = v
	}
	for k, v := range aiArgMap(args, "params") {
		params[k] = v
	}
	sev := orStr(argStr(args, "severity"), info.Severity)
	if !validSeverity(sev) {
		return nil, &mcpToolError{msg: "severity must be info|low|medium|high|critical"}
	}
	rule := AlertRule{ID: "new", Name: name, Kind: kind, Params: params, Severity: sev, Category: info.Category}
	if err := validateRuleParams(rule); err != nil {
		return nil, &mcpToolError{msg: "invalid params: " + err.Error()}
	}
	if err := validateCatalogParams(rule); err != nil {
		return nil, &mcpToolError{msg: "invalid params: " + err.Error()}
	}
	enabled := true
	if v, ok := args["enabled"].(bool); ok {
		enabled = v
	}
	chans := aiArgStrings(args, "channel_ids")
	names, err := c.channelNames(ctx, chans)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"name": name, "description": argStr(args, "description"), "kind": kind, "category": info.Category, "params": params,
		"severity": sev, "enabled": enabled, "channel_ids": orSlice(chans)}
	if d := argInt(args, "dedupe_minutes", 0, 0, 10080); d > 0 {
		body["dedupe_minutes"] = d
	}
	fields := []aiChangeField{{Label: "Ad", After: name}, {Label: "Tür", After: info.Label.TR, AfterEN: info.Label.EN}, {Label: "Parametreler", After: fmtParams(params)},
		{Label: "Önem", After: sev}, {Label: "Durum", After: fmtVal(enabled)}}
	if len(names) > 0 {
		fields = append(fields, aiChangeField{Label: "Kanallar", After: strings.Join(names, ", ")})
	}
	if s := argStr(args, "description"); s != "" {
		fields = append(fields, aiChangeField{Label: "Açıklama", After: s})
	}
	return &aiChange{Method: http.MethodPost, Path: "/api/v1/assurance/alert-rules", Body: body, Summary: aiChangeSummary{
		Title: Lf("Yeni alarm kuralı: %s", "New alert rule: %s", name), Action: "create", ObjectType: "alert_rule", Fields: fields,
		Notes: []Loc{L("Kural yalnız bundan sonra gelen olayları değerlendirir; geçmişte ne yakalayacağı Alarmlar → Kurallar → Geriye dönük sına ile görülür.",
			"The rule evaluates events from now on; use Alerts → Rules → Test to see what it would have matched in the past.")}}}, nil
}

// aiRejectUnsupportedParams: if among the parameters the assistant gave there are some the rule type does not read, the tool returns an error; so the model does not
// assume the filter was applied, and tells the user that this type does not support this filter (2.0.107, priv_change {user}).
func aiRejectUnsupportedParams(kind string, params map[string]any) error {
	ign := unsupportedRuleParams(kind, params)
	if len(ign) == 0 {
		return nil
	}
	return &mcpToolError{msg: fmt.Sprintf("rule kind %s does not support these params: %s (nothing was evaluated). Supported params: %s. "+
		"Tell the user this kind cannot filter by them; do not claim such a filter applies.", kind, strings.Join(ign, ", "), strings.Join(supportedRuleParamList(kind), ", "))}
}

func orSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (a *Assurance) planUpdateAlertRule(ctx context.Context, c *mcpCall, args map[string]any) (*aiChange, error) {
	id := argStr(args, "rule_id")
	cur, err := c.alertRuleByID(ctx, id)
	if err != nil {
		return nil, err
	}
	kind := argStr(cur, "kind")
	if err := aiRejectUnsupportedParams(kind, aiArgMap(args, "params")); err != nil {
		return nil, err
	}
	curParams, _ := cur["params"].(map[string]any)
	if curParams == nil {
		curParams = map[string]any{}
	}
	params := map[string]any{}
	for k, v := range curParams {
		params[k] = v
	}
	var fields []aiChangeField
	for k, v := range aiArgMap(args, "params") {
		if fmtVal(curParams[k]) != fmtVal(v) {
			fields = append(fields, aiChangeField{Label: "params." + k, Before: fmtVal(curParams[k]), After: fmtVal(v)})
		}
		params[k] = v
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].Label < fields[j].Label })
	body := map[string]any{"params": params}
	str := func(key, label string) {
		if v, ok := args[key]; ok {
			nv := argStr(args, key)
			if nv != "" && nv != argStr(cur, key) {
				body[key] = nv
				fields = append(fields, aiChangeField{Label: label, Before: argStr(cur, key), After: nv})
			}
			_ = v
		}
	}
	str("name", "Ad")
	str("description", "Açıklama")
	str("severity", "Önem")
	if s, ok := body["severity"].(string); ok && !validSeverity(s) {
		return nil, &mcpToolError{msg: "severity must be info|low|medium|high|critical"}
	}
	if v, ok := args["enabled"].(bool); ok {
		body["enabled"] = v
		if curEn, _ := cur["enabled"].(bool); curEn != v {
			fields = append(fields, aiChangeField{Label: "Durum", Before: fmtVal(curEn), After: fmtVal(v)})
		}
	}
	for _, k := range []string{"dedupe_minutes", "renotify_minutes"} {
		if n := argInt(args, k, 0, 0, 43200); n > 0 && n != argInt(cur, k, 0, 0, 1<<30) {
			body[k] = n
			fields = append(fields, aiChangeField{Label: k, Before: argStr(cur, k), After: strconv.Itoa(n)})
		}
	}
	curChans := aiArgStrings(cur, "channel_ids")
	add := aiArgStrings(args, "add_channel_ids")
	if len(add) > 0 {
		names, err := c.channelNames(ctx, add)
		if err != nil {
			return nil, err
		}
		union := append([]string{}, curChans...)
		var added []string
		for i, id := range add {
			if !containsStr(union, id) {
				union = append(union, id)
				added = append(added, names[i])
			}
		}
		if len(added) > 0 {
			body["channel_ids"] = union
			fields = append(fields, aiChangeField{Label: "Kanal ekle", After: strings.Join(added, ", ")})
		}
	}
	if len(fields) == 0 {
		return nil, &mcpToolError{msg: "nothing to change: the requested values equal the current rule"}
	}
	rule := AlertRule{ID: id, Name: orStr(argStr(body, "name"), argStr(cur, "name")), Kind: kind, Params: params}
	if err := validateRuleParams(rule); err != nil {
		return nil, &mcpToolError{msg: "invalid params: " + err.Error()}
	}
	if err := validateCatalogParams(rule); err != nil {
		return nil, &mcpToolError{msg: "invalid params: " + err.Error()}
	}
	return &aiChange{Method: http.MethodPut, Path: "/api/v1/assurance/alert-rules/" + url.PathEscape(id), Body: body, Summary: aiChangeSummary{
		Title: Lf("Alarm kuralı güncellemesi: %s", "Alert rule change: %s", argStr(cur, "name")), Action: "update", ObjectType: "alert_rule", Fields: fields}}, nil
}

func (a *Assurance) planCreateSavedReport(ctx context.Context, c *mcpCall, args map[string]any) (*aiChange, error) {
	name, base := argStr(args, "name"), argStr(args, "base_report")
	if name == "" || base == "" {
		return nil, &mcpToolError{msg: "name and base_report are required"}
	}
	tr := argStr(args, "time_range")
	if tr != "" && !validReportTimeRanges[tr] {
		return nil, &mcpToolError{msg: "time_range must be 1h, 24h, 7d, 30d or 1y (there is no all-time range)"}
	}
	params := aiArgParams(args, "params")
	body := map[string]any{"name": name, "description": argStr(args, "description"), "base_report": base, "params": params, "time_range": tr,
		// 2.0.119: a report saved from chat gets the "AI" label in the catalog; as a sentence the description (otherwise the name) is stored.
		"source": "ai", "prompt": orStr(argStr(args, "description"), name)}
	var pf []string
	for _, p := range params {
		pf = append(pf, p.Key+" = "+p.Value)
	}
	fields := []aiChangeField{{Label: "Ad", After: name}, {Label: "Temel rapor", After: base, AfterEN: builtinReportNameEN(base)}, {Label: "Süzgeçler", After: strings.Join(pf, "; ")}}
	if tr != "" {
		fields = append(fields, aiChangeField{Label: "Varsayılan aralık", After: tr})
	}
	return &aiChange{Method: http.MethodPost, Path: "/api/v1/system/reports/create", Body: body, Summary: aiChangeSummary{
		Title: Lf("Yeni kayıtlı rapor: %s", "New saved report: %s", name), Action: "create", ObjectType: "report", Fields: fields}}, nil
}

func (a *Assurance) planCreateDelivery(ctx context.Context, c *mcpCall, args map[string]any) (*aiChange, error) {
	name, rep, win := argStr(args, "name"), argStr(args, "report_name"), argStr(args, "window")
	if name == "" || rep == "" {
		return nil, &mcpToolError{msg: "name and report_name are required"}
	}
	if !reportdelivery.ValidWindow(win) {
		return nil, &mcpToolError{msg: "window must be one of last_24h, last_7d, last_30d, previous_day, previous_week, previous_month"}
	}
	var sched reportdelivery.Schedule
	if m := aiArgMap(args, "schedule"); m != nil {
		b, _ := json.Marshal(m)
		if err := json.Unmarshal(b, &sched); err != nil {
			return nil, &mcpToolError{msg: "invalid schedule: " + err.Error()}
		}
	}
	if err := sched.Validate(); err != nil {
		return nil, &mcpToolError{msg: "invalid schedule: " + err.Error()}
	}
	rcpts, err := normalizeMailRecipients(aiArgStrings(args, "recipients"))
	if err != nil || len(rcpts) == 0 {
		return nil, &mcpToolError{msg: "at least one valid recipient e-mail address is required"}
	}
	formats := aiArgStrings(args, "formats")
	if len(formats) == 0 {
		formats = []string{"csv"}
	}
	enabled := false
	if v, ok := args["enabled"].(bool); ok {
		enabled = v
	}
	params := aiArgParams(args, "params")
	body := map[string]any{"name": name, "report_name": rep, "params": params, "window": win, "schedule": sched, "recipients": rcpts, "formats": formats,
		"enabled": enabled, "message": argStr(args, "message"), "columns": []string{}, "time_zone": ""}
	var pf []string
	for _, p := range params {
		pf = append(pf, p.Key+" = "+p.Value)
	}
	sb, _ := json.Marshal(sched)
	fields := []aiChangeField{{Label: "Ad", After: name}, {Label: "Rapor", After: rep, AfterEN: builtinReportNameEN(rep)}, {Label: "Süzgeçler", After: strings.Join(pf, "; ")}, {Label: "Aralık", After: win},
		{Label: "Takvim", After: string(sb)}, {Label: "Alıcılar", After: strings.Join(rcpts, ", ")}, {Label: "Biçim", After: strings.Join(formats, ", ")},
		{Label: "Durum", After: fmtVal(enabled)}}
	return &aiChange{Method: http.MethodPost, Path: "/api/v1/reports/deliveries", Body: body, Summary: aiChangeSummary{
		Title: Lf("Yeni zamanlanmış gönderim: %s", "New scheduled delivery: %s", name), Action: "create", ObjectType: "report_delivery", Fields: fields}}, nil
}

// ---- proposal store ----

// aiProposal is the form of a saved proposal returned to the client (the token is returned only once).
type aiProposal struct {
	ID          int64           `json:"proposal_id"`
	Token       string          `json:"confirmation_token,omitempty"`
	PayloadHash string          `json:"payload_hash"`
	Tool        string          `json:"tool"`
	Summary     aiChangeSummary `json:"summary"`
	ExpiresAt   time.Time       `json:"expires_at"`
}

var errAIChangeRole = errors.New("role")

// proposeChange validates the change, applies the role decision beforehand and stores the proposal.
func (a *Assurance) proposeChange(ctx context.Context, c *mcpCall, tool *aiWriteTool, args map[string]any, via, keyPrefix string) (*aiProposal, error) {
	db := a.GM.getDB()
	if db == nil {
		return nil, &mcpToolError{msg: "database unavailable"}
	}
	ch, err := tool.plan(ctx, c, args)
	if err != nil {
		return nil, err
	}
	ch.Tool = tool.Name
	sod := auth.SoDPolicy{}
	if a.Identity != nil && a.Identity.store != nil {
		sod = a.Identity.store.SoD()
	}
	if d := auth.Decide(c.user.Role, c.user.Permissions, ch.Method, ch.Path, sod); !d.Allowed {
		return nil, &mcpToolError{msg: "your role is not allowed to make this change: " + d.Message}
	}
	canon, hash, err := canonicalPayload(ch)
	if err != nil {
		return nil, err
	}
	tok, tokHash, err := newChangeToken()
	if err != nil {
		return nil, err
	}
	sum, _ := json.Marshal(ch.Summary)
	p := &aiProposal{Token: tok, PayloadHash: hash, Tool: tool.Name, Summary: ch.Summary, ExpiresAt: time.Now().UTC().Add(aiChangeTTL)}
	if err := db.QueryRowContext(ctx, `INSERT INTO ai_change_proposals (token_hash, user_id, username, via, api_key_prefix, tool, payload, payload_hash, summary, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`, tokHash, c.user.ID, c.user.Username, via, keyPrefix, tool.Name, string(canon), hash, string(sum), p.ExpiresAt).Scan(&p.ID); err != nil {
		return nil, err
	}
	a.auditReq(c.r, AuditCatConfig, "ai_change_proposed", "success", ch.Summary.ObjectType, strconv.FormatInt(p.ID, 10), map[string]any{
		"tool": tool.Name, "via": via, "api_key": keyPrefix, "title": ch.Summary.Title.EN})
	return p, nil
}

// aiChangeResult is the result of the approved change.
type aiChangeResult struct {
	Status     string         `json:"status"` // applied | cancelled
	ProposalID int64          `json:"proposal_id"`
	ObjectType string         `json:"object_type,omitempty"`
	ObjectID   string         `json:"object_id,omitempty"`
	Link       string         `json:"link,omitempty"`
	Result     map[string]any `json:"result,omitempty"`
}

// decideChange approves (apply) or abandons (cancel) the proposal. The token is single-use; the user, the channel (chat/MCP), the key and
// the content digest must match. The application is done as an internal request with the approver's identity.
func (a *Assurance) decideChange(ctx context.Context, c *mcpCall, token, wantHash, via, keyPrefix string, apply bool) (*aiChangeResult, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, "qsc_") {
		return nil, &mcpToolError{msg: "invalid confirmation token"}
	}
	h := sha256.Sum256([]byte(token))
	return a.decideChangeSel(ctx, c, changeSel{tokHash: hex.EncodeToString(h[:])}, wantHash, via, keyPrefix, apply)
}

// decideChangeByID approves or rejects, by its id, a change proposed with an MCP key: only from the browser session of the proposal's owner
// (the calling endpoint rejects API keys) and together with the proposal's content digest (the user approves what they saw on the card).
func (a *Assurance) decideChangeByID(ctx context.Context, c *mcpCall, id int64, wantHash string, apply bool) (*aiChangeResult, error) {
	if id <= 0 || strings.TrimSpace(wantHash) == "" {
		return nil, &mcpToolError{msg: "proposal_id and payload_hash are required"}
	}
	return a.decideChangeSel(ctx, c, changeSel{id: id}, wantHash, aiChangeViaConsole, "", apply)
}

// changeSel selects the proposal: the token digest (chat) or the id (console approval / MCP cancel).
type changeSel struct {
	tokHash string
	id      int64
}

func (a *Assurance) decideChangeSel(ctx context.Context, c *mcpCall, sel changeSel, wantHash, via, keyPrefix string, apply bool) (*aiChangeResult, error) {
	db := a.GM.getDB()
	if db == nil {
		return nil, &mcpToolError{msg: "database unavailable"}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id int64
	var userID, pVia, pPrefix, tool, status, payloadHash string
	var payload []byte
	var expires time.Time
	cols := `SELECT id, user_id, via, api_key_prefix, tool, payload, payload_hash, status, expires_at FROM ai_change_proposals`
	if sel.id > 0 {
		err = tx.QueryRowContext(ctx, cols+` WHERE id = $1 FOR UPDATE`, sel.id).Scan(&id, &userID, &pVia, &pPrefix, &tool, &payload, &payloadHash, &status, &expires)
	} else {
		err = tx.QueryRowContext(ctx, cols+` WHERE token_hash = $1 FOR UPDATE`, sel.tokHash).Scan(&id, &userID, &pVia, &pPrefix, &tool, &payload, &payloadHash, &status, &expires)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &mcpToolError{msg: "unknown proposal"}
	}
	if err != nil {
		return nil, err
	}
	switch {
	case userID != c.user.ID:
		return nil, &mcpToolError{msg: "this proposal belongs to another user"}
	case via == aiChangeViaConsole && (pVia != aiChangeViaMCP || sel.id == 0):
		return nil, &mcpToolError{msg: "only proposals made through an MCP key are approved here"}
	case via != aiChangeViaConsole && (pVia != via || pPrefix != keyPrefix):
		return nil, &mcpToolError{msg: "this proposal must be confirmed where it was made (same chat user or the same MCP key)"}
	case status != "pending":
		return nil, &mcpToolError{msg: "this proposal was already " + status + "; ask for a new one"}
	case time.Now().After(expires):
		return nil, &mcpToolError{msg: "this proposal expired; ask for a new one"}
	case wantHash != "" && wantHash != payloadHash:
		return nil, &mcpToolError{msg: "the proposal content does not match what was shown; ask for a new one"}
	}
	// A change proposed with an MCP key is not applied if the key has been revoked or has expired: revoking the key (e.g. because it is thought to have leaked)
	// also invalidates its pending proposals. There is no obstacle to cancelling.
	if apply && pVia == aiChangeViaMCP {
		var live bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM api_keys WHERE prefix = $1 AND user_id = $2 AND revoked_at IS NULL AND expires_at > NOW())`,
			pPrefix, userID).Scan(&live); err != nil {
			return nil, err
		}
		if !live {
			return nil, &mcpToolError{msg: "the MCP key that proposed this change was revoked or has expired; nothing was applied"}
		}
	}
	var ch aiChange
	if err := json.Unmarshal(payload, &ch); err != nil {
		return nil, err
	}
	if _, again, err := canonicalPayload(ch); err != nil || again != payloadHash {
		return nil, &mcpToolError{msg: "the stored proposal failed its integrity check"}
	}
	if !apply {
		if _, err := tx.ExecContext(ctx, `UPDATE ai_change_proposals SET status = 'cancelled', decided_at = NOW() WHERE id = $1`, id); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		cd := map[string]any{"tool": tool, "via": via, "api_key": keyPrefix, "by": c.user.Username}
		if via == aiChangeViaConsole {
			cd["api_key"] = pPrefix
			cd["note"] = "proposed via MCP key " + pPrefix + ", rejected in the console by " + c.user.Username
		}
		a.auditReq(c.r, AuditCatConfig, "ai_change_cancelled", "success", "ai_change", strconv.FormatInt(id, 10), cd)
		return &aiChangeResult{Status: "cancelled", ProposalID: id}, nil
	}
	// Claim first (single use), then apply: a second approval with the same token gets "already applying/applied".
	if _, err := tx.ExecContext(ctx, `UPDATE ai_change_proposals SET status = 'applying', decided_at = NOW() WHERE id = $1`, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out, applyErr := c.sub(ctx, ch.Method, ch.Path, nil, ch.Body)
	res := &aiChangeResult{Status: "applied", ProposalID: id, Result: out}
	objType := map[string]string{"create_alert_rule": "alert_rule", "update_alert_rule": "alert_rule", "create_saved_report": "report", "create_report_delivery": "report_delivery", "open_person_tickets": "person_ticket"}[tool]
	res.ObjectType = objType
	switch tool {
	case "create_alert_rule", "update_alert_rule":
		res.ObjectID = argStr(out, "id")
		res.Link = "/assurance/alerts?tab=rules&rule=" + url.QueryEscape(res.ObjectID)
	case "create_saved_report":
		if rep, ok := out["report"].(map[string]any); ok {
			res.ObjectID = argStr(rep, "name")
		}
		res.Link = "/reports?tab=catalog&open=" + url.QueryEscape(res.ObjectID)
	case "create_report_delivery":
		if d, ok := out["delivery"].(map[string]any); ok {
			res.ObjectID = argStr(d, "id")
		}
		res.Link = "/reports?tab=deliveries"
	case "open_person_tickets":
		if rs, ok := out["results"].([]any); ok {
			for _, x := range rs {
				if m, ok := x.(map[string]any); ok && argStr(m, "ticket_id") != "" {
					res.ObjectID = argStr(m, "ticket_id")
					break
				}
			}
		}
		res.Link = "/assurance/tickets"
		if res.ObjectID != "" {
			res.Link += "?id=" + url.QueryEscape(res.ObjectID)
		}
	}
	status, outcome := "applied", "success"
	details := map[string]any{"tool": tool, "via": map[string]string{aiChangeViaChat: "ai_chat", aiChangeViaMCP: "mcp", aiChangeViaConsole: "mcp_console_approval"}[via], "by": c.user.Username, "proposal_id": id, "object_id": res.ObjectID}
	if via == aiChangeViaConsole {
		details["api_key"] = pPrefix
		details["note"] = "proposed via MCP key " + pPrefix + ", approved in the console by " + c.user.Username
	} else if keyPrefix != "" {
		details["api_key"] = keyPrefix
		details["note"] = "via MCP key " + keyPrefix
	} else {
		details["note"] = "created via AI chat by " + c.user.Username
	}
	if applyErr != nil {
		status, outcome = "failed", "failure"
		details["error"] = trunc(applyErr.Error(), 300)
	}
	rb, _ := json.Marshal(map[string]any{"object_id": res.ObjectID, "link": res.Link, "error": errStr(applyErr)})
	_, _ = db.ExecContext(ctx, `UPDATE ai_change_proposals SET status = $2, result = $3 WHERE id = $1`, id, status, string(rb))
	a.auditReq(c.r, AuditCatConfig, "ai_change_applied", outcome, objType, res.ObjectID, details)
	if applyErr != nil {
		return nil, applyErr
	}
	return res, nil
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---- common MCP / chat read helpers (so that write tools can be called with the right identity and parameters) ----

func (a *Assurance) aiReadHelperTools() []mcpTool {
	return []mcpTool{
		{
			Name: "list_alert_rules", Title: "List alert rules",
			Description: "QubeSight alert rules (id, name, kind, enabled, severity, built-in, params, channel ids). Use the id with update_alert_rule or test_alert_rule.",
			Schema:      mcpSchema(`"q":{"type":"string","description":"Filter by name or kind."}`),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				out, err := c.subGet(ctx, "/api/v1/assurance/alert-rules")
				if err != nil {
					return nil, err
				}
				q := strings.ToLower(argStr(args, "q"))
				rules, _ := out["rules"].([]any)
				list := []any{}
				for _, x := range rules {
					m, ok := x.(map[string]any)
					if !ok {
						continue
					}
					if q != "" && !strings.Contains(strings.ToLower(argStr(m, "name")+" "+argStr(m, "kind")+" "+argStr(m, "id")), q) {
						continue
					}
					list = append(list, map[string]any{"id": m["id"], "name": m["name"], "kind": m["kind"], "enabled": m["enabled"], "severity": m["severity"],
						"built_in": m["built_in"], "params": m["params"], "channel_ids": m["channel_ids"]})
				}
				return map[string]any{"rules": list, "total": len(list)}, nil
			},
		},
		{
			Name: "list_notification_channels", Title: "List notification channels",
			Description: "Existing notification channels (id, name, type, enabled) that an alert rule can be attached to. Channels cannot be created here.",
			Schema:      mcpSchema(``),
			run: func(ctx context.Context, c *mcpCall, _ map[string]any) (any, error) {
				out, err := c.subGet(ctx, "/api/v1/assurance/notifications/channels")
				if err != nil {
					return nil, err
				}
				list := []any{}
				if chs, ok := out["channels"].([]any); ok {
					for _, x := range chs {
						if m, ok := x.(map[string]any); ok {
							list = append(list, map[string]any{"id": m["id"], "name": m["name"], "type": m["type"], "enabled": m["enabled"]})
						}
					}
				}
				return map[string]any{"channels": list}, nil
			},
		},
		{
			Name: "preview_alert_rule", Title: "Preview an alert rule on past events",
			Description: "Evaluate an UNSAVED alert rule definition (same fields as create_alert_rule) over the last N hours without creating anything: " +
				"what it would have matched (e.g. yesterday's SQL injection attempts). Side-effect free.",
			Schema: mcpSchema(`"kind":{"type":"string"},"params":{"type":"object"},"name":{"type":"string"},"hours":{"type":"integer","minimum":1,"maximum":720}`, "kind"),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				kind := orStr(argStr(args, "kind"), "security_detection")
				info, ok := catalogKind(kind)
				if !ok {
					return nil, &mcpToolError{msg: "unknown rule kind: " + kind}
				}
				if err := aiRejectUnsupportedParams(kind, aiArgMap(args, "params")); err != nil {
					return nil, err
				}
				params := map[string]any{}
				for k, v := range info.Defaults {
					params[k] = v
				}
				for k, v := range aiArgMap(args, "params") {
					params[k] = v
				}
				return c.sub(ctx, http.MethodPost, "/api/v1/assurance/alert-rules/preview", nil, map[string]any{
					"rule":  map[string]any{"name": orStr(argStr(args, "name"), "preview"), "kind": kind, "params": params, "severity": info.Severity, "category": info.Category},
					"hours": argInt(args, "hours", 48, 1, 720)})
			},
		},
		{
			Name: "test_alert_rule", Title: "Test an existing alert rule on past events",
			Description: "Run an existing alert rule (id from list_alert_rules) over a past range without raising alerts (backtest). Default last 48 hours.",
			Schema:      mcpSchema(`"rule_id":{"type":"string"},"hours":{"type":"integer","minimum":1,"maximum":720},"from":{"type":"string"},"to":{"type":"string"}`, "rule_id"),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				body := map[string]any{"hours": argInt(args, "hours", 48, 1, 720)}
				if f := argStr(args, "from"); f != "" {
					body["from"] = f
				}
				if t := argStr(args, "to"); t != "" {
					body["to"] = t
				}
				return c.sub(ctx, http.MethodPost, "/api/v1/assurance/alert-rules/"+url.PathEscape(argStr(args, "rule_id"))+"/backtest", nil, body)
			},
		},
	}
}

// aiPendingView is the UI view of a pending MCP proposal (no token: only the id and the content digest).
type aiPendingView struct {
	ID          int64           `json:"proposal_id"`
	Tool        string          `json:"tool"`
	APIKey      string          `json:"api_key"`
	PayloadHash string          `json:"payload_hash"`
	Summary     json.RawMessage `json:"summary"`
	CreatedAt   time.Time       `json:"created_at"`
	ExpiresAt   time.Time       `json:"expires_at"`
}

// mcpPendingFromWhere and mcpPendingListLimit: the pending-proposal list and the AI center's counter use the same filter and limit.
const (
	mcpPendingFromWhere = `FROM ai_change_proposals p
		JOIN api_keys k ON k.prefix = p.api_key_prefix AND k.user_id = p.user_id AND k.revoked_at IS NULL AND k.expires_at > NOW()
		WHERE p.user_id = $1 AND p.via = 'mcp' AND p.status = 'pending' AND p.expires_at > NOW()`
	mcpPendingListLimit = "50"
)

// countPendingMCPProposals is the number of proposals seen in the list (the list shows at most 50; the count stays at the same limit).
func (a *Assurance) countPendingMCPProposals(ctx context.Context, userID string) (int, error) {
	db := a.GM.getDB()
	if db == nil {
		return 0, errors.New("database unavailable")
	}
	var n int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 `+mcpPendingFromWhere+` LIMIT `+mcpPendingListLimit+`) x`, userID).Scan(&n)
	return n, err
}

// pendingMCPProposals are the changes proposed with the user's still-valid MCP keys, not expired and awaiting a decision.
func (a *Assurance) pendingMCPProposals(ctx context.Context, userID string) ([]aiPendingView, error) {
	db := a.GM.getDB()
	if db == nil {
		return nil, errors.New("database unavailable")
	}
	rows, err := db.QueryContext(ctx, `SELECT p.id, p.tool, p.api_key_prefix, p.payload_hash, p.summary, p.created_at, p.expires_at `+mcpPendingFromWhere+` ORDER BY p.id DESC LIMIT `+mcpPendingListLimit, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []aiPendingView{}
	for rows.Next() {
		var v aiPendingView
		var sum []byte
		if err := rows.Scan(&v.ID, &v.Tool, &v.APIKey, &v.PayloadHash, &sum, &v.CreatedAt, &v.ExpiresAt); err != nil {
			return nil, err
		}
		v.Summary = json.RawMessage(sum)
		out = append(out, v)
	}
	return out, rows.Err()
}

// chatPendingWhere: changes proposed in chat that are still waiting (not expired) on the user's approval card (2.0.139 Decisions tab and hub counter).
// A chat proposal is applied only with the token of the approval card in the chat: the Decisions tab lists it and links to the Assistant, it does not approve it itself.
const chatPendingWhere = `FROM ai_change_proposals p WHERE p.user_id = $1 AND p.via = 'chat' AND p.status = 'pending' AND p.expires_at > NOW()`

// countPendingChangeProposals is the number of the user's chat and MCP proposals awaiting a decision (same filter and limit as the lists).
func (a *Assurance) countPendingChangeProposals(ctx context.Context, userID string) (chat, mcp int, err error) {
	db := a.GM.getDB()
	if db == nil {
		return 0, 0, errors.New("database unavailable")
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 `+chatPendingWhere+` LIMIT `+mcpPendingListLimit+`) x`, userID).Scan(&chat); err != nil {
		return 0, 0, err
	}
	mcp, err = a.countPendingMCPProposals(ctx, userID)
	return chat, mcp, err
}

// pendingChatProposals are the user's proposals waiting in chat (at most 50).
func (a *Assurance) pendingChatProposals(ctx context.Context, userID string) ([]aiPendingView, error) {
	db := a.GM.getDB()
	if db == nil {
		return nil, errors.New("database unavailable")
	}
	rows, err := db.QueryContext(ctx, `SELECT p.id, p.tool, p.api_key_prefix, p.payload_hash, p.summary, p.created_at, p.expires_at `+chatPendingWhere+` ORDER BY p.id DESC LIMIT `+mcpPendingListLimit, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []aiPendingView{}
	for rows.Next() {
		var v aiPendingView
		var sum []byte
		if err := rows.Scan(&v.ID, &v.Tool, &v.APIKey, &v.PayloadHash, &sum, &v.CreatedAt, &v.ExpiresAt); err != nil {
			return nil, err
		}
		v.Summary = json.RawMessage(sum)
		out = append(out, v)
	}
	return out, rows.Err()
}
