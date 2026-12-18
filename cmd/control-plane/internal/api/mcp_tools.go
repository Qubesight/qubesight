// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"time"

	"github.com/qubesight/control-plane/internal/auth"

	"github.com/qubesight/control-plane/internal/db"
)

// MCP server (Enterprise): assistants that support MCP, such as Claude, ChatGPT and Copilot, connect to QubeSight with a personal API key and ask about database activity
// with read-only tools. The transport is MCP "Streamable HTTP" (a single POST endpoint, JSON response; no streaming from the server).
//
// The tools do not open a new data path: each tool runs a documented API endpoint as an internal request with the caller's own identity and the same role/capability/separation-of-duties
// decision (auth.Decide). So what a role cannot see on the screen it cannot see over MCP either. Every tool call is written to the audit
// record (mcp_tool_called; only the names of the arguments, not the result data).

// mcpTool is a tool. run makes the internal requests through c and produces the object that returns to the model.
type mcpTool struct {
	Name        string
	Title       string
	Description string
	Schema      json.RawMessage
	run         func(ctx context.Context, c *mcpCall, args map[string]any) (any, error)
	// write: a create/update proposal or its approval; listed and called only with a write-scoped key (mcp_write).
	write bool
}

// mcpKeyPrefix is the prefix if the session is an API key (otherwise "").
func mcpKeyPrefix(c *mcpCall) string {
	if sess, ok := auth.SessionFromContext(c.r.Context()); ok && sess != nil && sess.AuthMethod == "api_key" {
		return strings.TrimPrefix(sess.ID, "apikey-")
	}
	return ""
}

// mcpCanWrite: write tools only for a key explicitly created with the write scope (off by default; old keys are read-only).
func mcpCanWrite(c *mcpCall) bool {
	sess, ok := auth.SessionFromContext(c.r.Context())
	return ok && sess != nil && sess.AuthMethod == "api_key" && sess.HasScope(auth.ScopeMCPWrite)
}

// mcpWriteTools: proposal tools + cancel_change. The proposal approval token does NOT return to the MCP client and there is no tool for the client to approve its own proposal
// (SEC-05 #3): even if text embedded in the audited data could fool the model, the change is applied only when the key owner presses "Apply" in the browser (Settings -> MCP access ->
// "Changes awaiting approval").
func (a *Assurance) mcpWriteTools() []mcpTool {
	var out []mcpTool
	for _, wt := range a.aiWriteTools() {
		wt := wt
		out = append(out, mcpTool{Name: wt.Name, Title: wt.Title, Description: wt.Description + " This only PROPOSES the change: it is applied when the key's owner approves it in the QubeSight console. You cannot apply it yourself.",
			Schema: wt.Schema, write: true,
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				p, err := a.proposeChange(ctx, c, &wt, args, aiChangeViaMCP, mcpKeyPrefix(c))
				if err != nil {
					return nil, err
				}
				return map[string]any{"status": "proposed_waiting_for_user_approval", "proposal_id": p.ID, "summary": p.Summary, "expires_at": p.ExpiresAt,
					"next_step": "Nothing has been changed. Show this summary to the user and tell them to approve or reject it in the QubeSight console " +
						"(Settings → Assistant → MCP access → Pending changes) within 15 minutes. There is no tool that applies it. To drop it, call cancel_change with proposal_id."}, nil
			}})
	}
	out = append(out,
		mcpTool{Name: "cancel_change", Title: "Drop a proposed change", write: true, Schema: mcpSchema(`"proposal_id":{"type":"integer"}`, "proposal_id"),
			Description: "Drop a change this key proposed and that is still pending (nothing is applied).",
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				return asMap(a.decideChangeSel(ctx, c, changeSel{id: int64(argInt(args, "proposal_id", 0, 0, 1<<31-1))}, "", aiChangeViaMCP, mcpKeyPrefix(c), false))
			}})
	return out
}

// asMap converts the result to an object for MCP's structured content.
func asMap(v any, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(v)
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return v, nil
	}
	return m, nil
}

// allReadTools: the read tools of MCP and the chat.
func (a *Assurance) allReadTools() []mcpTool {
	return append(a.mcpTools(), a.aiReadHelperTools()...)
}

// mcpCall is the context of a tool call: the outer request (identity context), the internal router and the user.
type mcpCall struct {
	a    *Assurance
	mux  http.Handler
	r    *http.Request
	user *auth.User
	// readOnly: the read identity of the job agent (2.0.139). In addition to the role decision only GET and read-only POST endpoints are allowed (readOnlyCallAllowed):
	// even if the role allows a change, this identity cannot change anything; writing happens only through a proposal, with the identity of the approving person.
	readOnly bool
}

// readOnlyCallAllowed: the endpoints the read identity may call: GET and POSTs that do not change data (question, report run, Investigate, rule
// preview and retrospective test). The list is deliberately narrow; no POST is added other than the endpoints the read tools call.
func readOnlyCallAllowed(method, path string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		return true
	}
	if method != http.MethodPost {
		return false
	}
	switch path {
	case "/api/v1/analysis/ask", "/api/v1/guardium/reports/execute", "/api/v1/system/reports/execute", "/api/v1/analysis/investigate", "/api/v1/assurance/alert-rules/preview",
		"/api/v1/person-tickets/plan": // person ticket plan: preview of who gets a ticket; does not write (LDAP records are written only on create)
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/assurance/alert-rules/"); ok {
		id, tail, found := strings.Cut(rest, "/")
		return found && tail == "backtest" && id != "" && !strings.Contains(id, "/")
	}
	return false
}

// mcpToolError is a tool that ran and failed (not a protocol error): it returns to the model with isError.
type mcpToolError struct{ msg string }

func (e *mcpToolError) Error() string { return e.msg }

// sub runs a documented API endpoint with the caller's identity. The role decision (auth.Decide) is the same as in the middleware.
func (c *mcpCall) sub(ctx context.Context, method, path string, q url.Values, body any) (map[string]any, error) {
	sod := auth.SoDPolicy{}
	if c.a != nil && c.a.Identity != nil && c.a.Identity.store != nil {
		sod = c.a.Identity.store.SoD()
	}
	if c.readOnly && !readOnlyCallAllowed(method, path) {
		return nil, &mcpToolError{msg: "this agent identity is read-only: changes are only proposed for a person to approve"}
	}
	if d := auth.Decide(c.user.Role, c.user.Permissions, method, path, sod); !d.Allowed {
		return nil, &mcpToolError{msg: "your role is not allowed to use this tool: " + d.Message}
	}
	var rd io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	u := path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", c.r.Header.Get("Accept-Language"))
	req.RemoteAddr = c.r.RemoteAddr
	rec := &mcpRecorder{header: http.Header{}, status: http.StatusOK}
	c.mux.ServeHTTP(rec, req)
	var out map[string]any
	if rec.buf.Len() > 0 {
		if err := json.Unmarshal(rec.buf.Bytes(), &out); err != nil {
			var arr []any
			if json.Unmarshal(rec.buf.Bytes(), &arr) == nil {
				out = map[string]any{"items": arr}
			} else {
				out = map[string]any{"text": trunc(rec.buf.String(), 2000)}
			}
		}
	}
	if rec.status >= 400 {
		msg := fmt.Sprintf("HTTP %d", rec.status)
		for _, k := range []string{"error_en", "message_en", "message", "error"} {
			if s, ok := out[k].(string); ok && s != "" {
				msg += ": " + s
				break
			}
		}
		return nil, &mcpToolError{msg: msg}
	}
	return out, nil
}

type mcpRecorder struct {
	header http.Header
	status int
	buf    bytes.Buffer
	wrote  bool
}

func (m *mcpRecorder) Header() http.Header { return m.header }
func (m *mcpRecorder) WriteHeader(code int) {
	if !m.wrote {
		m.status, m.wrote = code, true
	}
}
func (m *mcpRecorder) Write(b []byte) (int, error) {
	m.wrote = true
	if m.buf.Len() > 8<<20 { // anything over 8 MiB is dropped (the tool result is already truncated)
		return len(b), nil
	}
	return m.buf.Write(b)
}

// ---- argument helpers ----

func argStr(a map[string]any, k string) string {
	switch v := a[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

func argInt(a map[string]any, k string, def, lo, hi int) int {
	n := def
	switch v := a[k].(type) {
	case float64:
		n = int(v)
	case string:
		if x, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			n = x
		}
	}
	return max(lo, min(hi, n))
}

func argBool(a map[string]any, k string) bool {
	switch v := a[k].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	}
	return false
}

// mcpCompact reduces the result to a size suitable for the model: long texts and arrays are truncated, if the total size limit is exceeded arrays are halved.
// If an array was truncated the result is marked "truncated: true" with the reason (so the model does not take missing data for complete).
func mcpCompact(v any) any {
	limit := 200
	for {
		cut := false
		out := mcpTrimFlag(v, limit, 1500, &cut)
		b, _ := json.Marshal(out)
		if len(b) <= mcpMaxResultSize || limit <= 5 {
			if m, ok := out.(map[string]any); ok && cut {
				m["truncated"] = true
				m["truncated_reason"] = "response size limit: some lists were shortened (see the '… N more items not shown' entries); ask for fewer rows, a narrower window or page with offset"
			}
			return out
		}
		limit /= 2
	}
}

func mcpTrimFlag(v any, maxItems, maxStr int, cut *bool) any {
	switch x := v.(type) {
	case []any:
		n := len(x)
		if n > maxItems {
			*cut = true
			x = x[:maxItems]
		}
		out := make([]any, 0, len(x)+1)
		for _, e := range x {
			out = append(out, mcpTrimFlag(e, maxItems, maxStr, cut))
		}
		if n > maxItems {
			out = append(out, fmt.Sprintf("… %d more items not shown", n-maxItems))
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = mcpTrimFlag(e, maxItems, maxStr, cut)
		}
		return out
	}
	return mcpTrim(v, maxItems, maxStr)
}

func mcpTrim(v any, maxItems, maxStr int) any {
	switch x := v.(type) {
	case string:
		if len(x) > maxStr {
			return x[:maxStr] + "…"
		}
		return x
	case []any:
		n := len(x)
		if n > maxItems {
			x = x[:maxItems]
		}
		out := make([]any, 0, len(x)+1)
		for _, e := range x {
			out = append(out, mcpTrim(e, maxItems, maxStr))
		}
		if n > maxItems {
			out = append(out, fmt.Sprintf("… %d more items not shown", n-maxItems))
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = mcpTrim(e, maxItems, maxStr)
		}
		return out
	}
	return v
}

func mcpSchema(props string, required ...string) json.RawMessage {
	req := ""
	if len(required) > 0 {
		b, _ := json.Marshal(required)
		req = `,"required":` + string(b)
	}
	return json.RawMessage(`{"type":"object","properties":{` + props + `},"additionalProperties":false` + req + `}`)
}

// mcpRangeProps: the time fields of tools whose default is the last 24 hours, like the dashboards (mcp_window.go).
var mcpRangeProps = mcpWindowProps("last 24 hours")

// mcpTools are the server's tools. All of them are read-only.
func (a *Assurance) mcpTools() []mcpTool {
	return []mcpTool{
		{
			Name:  "ask_activity",
			Title: "Ask about database activity",
			Description: "Answer a natural-language question (Turkish or English) about audited database activity: who ran what, when, how many, " +
				"the most active users/tables/programs. QubeSight turns the question into filters with the same definitions as its reports, " +
				"searches hot data and the locked archive, and returns the answer sentence, totals, breakdowns, sample events and the matching " +
				"report (name, parameters, time range) that run_report can open. Example: \"who ran DROP TABLE last week?\". A question without a time " +
				"searches the last 1 year (never all history). Optional from/to/hours narrow the question's own time (intersection) or set it when the " +
				"question has none; older data needs explicit from/to. If nothing is found in the default year and older data exists, the result has " +
				"older_available, older_from, older_to and older_hint: ask the user before searching that older range with explicit from/to. " +
				"The answer's total is exact; events are a sample (see returned/truncated).",
			Schema: mcpSchema(`"question":{"type":"string","maxLength":500},"limit":{"type":"integer","minimum":1,"maximum":200,"description":"Sample events to return (default 50)."},`+
				mcpWindowProps("the question's own time, else the last 1 year"), "question"),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				q := argStr(args, "question")
				if q == "" {
					return nil, &mcpToolError{msg: "question is required"}
				}
				limit := argInt(args, "limit", 50, 1, 200)
				body := map[string]any{"question": q, "limit": limit}
				win, hasWin, err := mcpWindow(args, c.loc(ctx), time.Now(), 0)
				if err != nil {
					return nil, err
				}
				if hasWin {
					body["from"], body["to"] = win.From.UTC().Format(time.RFC3339), win.To.UTC().Format(time.RFC3339)
				}
				out, err := c.sub(ctx, http.MethodPost, "/api/v1/analysis/ask", nil, body)
				if err != nil {
					return nil, err
				}
				// Events are a sample (the newest); the total is exact. No paging: for more, narrow the question/window or use run_report.
				mcpListResult(out, "events", "total", 0, limit, nil)
				delete(out, "next_offset")
				if out["truncated"] == true {
					out["note"] = "events is a sample of the newest matches; total is exact. Narrow the question or window, or open the matching report with run_report and page it."
				}
				if hasWin {
					out["window"] = win.info()
				}
				// Plan check (2.0.140): a refused question has no count; the client must not read the 0 as an answer.
				if pc, ok := out["plan_check"].(map[string]any); ok && pc["path"] == "rejected" {
					delete(out, "total")
					out["note"] = "No count: the question could not be turned into a reliable query (see answer and plan_check.problems). Do not state a number; ask the user to rephrase or open the matching report."
				}
				// No unnecessary internal fields go to the model.
				for _, k := range []string{"llm_plan", "ignored", "took_ms", "llm_ms"} {
					delete(out, k)
				}
				return out, nil
			},
		},
		{
			Name:  "list_reports",
			Title: "List report templates",
			Description: "List the report templates (compliance and activity reports) with their parameters. Use a report_name with run_report " +
				"(unchanged: it is the identifier); built-in reports also carry name_en, their English display name. This is a " +
				"catalog (not time-based): it takes no time window; give the window to run_report.",
			Schema: mcpSchema(``),
			run: func(ctx context.Context, c *mcpCall, _ map[string]any) (any, error) {
				out, err := c.sub(ctx, http.MethodGet, "/api/v1/guardium/reports/list", nil, nil)
				if err != nil {
					return nil, err
				}
				return addReportNamesEN(out), nil
			},
		},
		{
			Name:  "run_report",
			Title: "Run a report",
			Description: "Run a report template over a time range and return the total and the first rows (or a grouped count). Parameters are the " +
				"template's filter values, e.g. {\"DB_USER\":\"ROOT\"}. The same report is available in the QubeSight UI under Reports." + mcpTruncationHint,
			Schema: mcpSchema(`"report_name":{"type":"string"},`+mcpWindowProps("last 24 hours")+`,"parameters":{"type":"object","additionalProperties":{"type":"string"}},`+
				`"limit":{"type":"integer","minimum":1,"maximum":200,"description":"Rows to return (default 50)."},`+mcpPageProps+`,`+
				`"count_only":{"type":"boolean"},"group_by":{"type":"string","enum":["user","object","database","server","client","program","operation"]}`, "report_name"),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				name := argStr(args, "report_name")
				if name == "" {
					return nil, &mcpToolError{msg: "report_name is required"}
				}
				win, _, err := mcpWindow(args, c.loc(ctx), time.Now(), 24)
				if err != nil {
					return nil, err
				}
				from, to := win.From.UTC().Format(time.RFC3339), win.To.UTC().Format(time.RFC3339)
				limit, offset := argInt(args, "limit", 50, 1, 200), argInt(args, "offset", 0, 0, 1<<30)
				params := map[string]any{}
				if p, ok := args["parameters"].(map[string]any); ok {
					params = p
				}
				// The same source as the UI's Reports screen: all logs in the QubeSight cluster (restore + live + filebeat + cloud).
				body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "datasource_name": "QubeSight Cluster (ClickHouse)",
					"report_name": name, "from_date": from, "to_date": to, "parameters": params,
					"fetch_size": limit, "index_from": offset + 1, "count_only": argBool(args, "count_only")}
				if g := argStr(args, "group_by"); g != "" {
					body["group_by"] = g
				}
				out, err := c.sub(ctx, http.MethodPost, "/api/v1/guardium/reports/execute", nil, body)
				if err != nil {
					return nil, err
				}
				if en := builtinReportNameEN(name); en != "" && out != nil {
					out["report_name_en"] = en
				}
				return mcpListResult(out, "data", "total_count", offset, limit, &win), nil
			},
		},
		{
			Name:  "security_overview",
			Title: "Security dashboard overview",
			Description: "The Security dashboard numbers for a time range: failed logins, brute force, SQL injection patterns, privilege changes, " +
				"data leak / tampering, malicious procedures and other detections, plus threat-analytics signal counts. Counts are exact for the " +
				"returned window (from, to).",
			Schema: mcpSchema(mcpRangeProps + `,"include_system":{"type":"boolean","description":"Include system/service accounts (default false)."}`),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				win, _, err := mcpWindow(args, c.loc(ctx), time.Now(), 24)
				if err != nil {
					return nil, err
				}
				q := url.Values{"type": {"security"}}
				mcpRangeQuery(q, win)
				if argBool(args, "include_system") {
					q.Set("include_system", "1")
				}
				dash, err := c.sub(ctx, http.MethodGet, "/api/v1/analytics/dash", q, nil)
				if err != nil {
					return nil, err
				}
				sq := url.Values{"summary": {"1"}}
				mcpRangeQuery(sq, win)
				sig, err := c.sub(ctx, http.MethodGet, "/api/v1/analysis/signals", sq, nil)
				if err != nil {
					sig = map[string]any{"error": err.Error()}
				}
				return map[string]any{"dashboard": dash, "signals": sig, "window": win.info()}, nil
			},
		},
		{
			Name:  "security_events",
			Title: "Events behind a security detection",
			Description: "The events behind one Security dashboard detection, with full SQL, user, client and server. Required key, one of: " +
				strings.Join(mcpSecurityEventKeys, ", ") + "." + mcpTruncationHint,
			Schema: mcpSchema(`"key":{"type":"string","enum":`+mcpJSONList(mcpSecurityEventKeys)+`},`+mcpRangeProps+`,"user":{"type":"string"},"ip":{"type":"string"},`+
				`"limit":{"type":"integer","minimum":1,"maximum":200},`+mcpPageProps+`,"grouped":{"type":"boolean","description":"Collapse identical events into one row with a count."}`, "key"),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				// Missing or unrecognised key: the field name and valid values are given (it used to return only "HTTP 400: unknown key:").
				if err := mcpCheckSecurityKey(argStr(args, "key")); err != nil {
					return nil, err
				}
				win, _, err := mcpWindow(args, c.loc(ctx), time.Now(), 24)
				if err != nil {
					return nil, err
				}
				limit, offset := argInt(args, "limit", 50, 1, 200), argInt(args, "offset", 0, 0, 1<<30)
				q := url.Values{"key": {argStr(args, "key")}, "limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
				mcpRangeQuery(q, win)
				for _, k := range []string{"user", "ip"} {
					if v := argStr(args, k); v != "" {
						q.Set(k, v)
					}
				}
				if argBool(args, "grouped") {
					q.Set("group", "1")
				}
				out, err := c.sub(ctx, http.MethodGet, "/api/v1/analytics/dash/events", q, nil)
				if err != nil {
					return nil, err
				}
				return mcpListResult(out, "events", "total", offset, limit, &win), nil
			},
		},
		{
			Name:  "threat_signals",
			Title: "Threat analytics signals",
			Description: "Threat-analytics signals (rule hits and never-seen SQL templates) with severity, entity (user, client, database) " +
				"and evidence. Filter by severity (high, medium, low, info), kind (rule, novelty), entity." + mcpTruncationHint,
			Schema: mcpSchema(`"severity":{"type":"string"},"kind":{"type":"string"},"entity":{"type":"string"},` +
				`"days":{"type":"integer","minimum":1,"maximum":365,"description":"Deprecated: same as hours=days*24."},` + mcpWindowProps("last 30 days") +
				`,"limit":{"type":"integer","minimum":1,"maximum":200},` + mcpPageProps),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				if d := argInt(args, "days", 0, 0, 1<<20); d > 0 && args["hours"] == nil {
					args["hours"] = float64(d * 24)
				}
				win, _, err := mcpWindow(args, c.loc(ctx), time.Now(), analysisLookbackDays*24)
				if err != nil {
					return nil, err
				}
				limit, offset := argInt(args, "limit", 50, 1, 200), argInt(args, "offset", 0, 0, 1<<30)
				q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
				mcpRangeQuery(q, win)
				for _, k := range []string{"severity", "kind", "entity"} {
					if v := argStr(args, k); v != "" {
						q.Set(k, v)
					}
				}
				out, err := c.sub(ctx, http.MethodGet, "/api/v1/analysis/signals", q, nil)
				if err != nil {
					return nil, err
				}
				return mcpListResult(out, "signals", "total", offset, limit, &win), nil
			},
		},
		{
			Name:  "investigate_activity",
			Title: "Investigate an activity",
			Description: "Investigate one database activity (e.g. an event from security_events): collects the timeline around it for the same " +
				"user/client, the same session, how it differs from the user's last 14 days (new client, program, database, operation class), " +
				"sensitive objects touched, change-ticket matches and threat signals; with assess=true QubeSight's configured model adds a " +
				"verdict (benign / suspicious / malicious / needs_more_info) whose findings cite the evidence ids. Time-bounded by design: the timeline " +
				"is time ± window_minutes (at most 1440) and the baseline is the 14 days before the event; it takes no from/to.",
			Schema: mcpSchema(`"time":{"type":"string","description":"Event time, RFC 3339 (UTC)."},"user":{"type":"string"},"ip":{"type":"string","description":"Client IP."},`+
				`"session_id":{"type":"string"},"db":{"type":"string"},"server":{"type":"string"},"program":{"type":"string"},"sql":{"type":"string"},`+
				`"key":{"type":"string","description":"Security detection key, if the event came from security_events."},`+
				`"window_minutes":{"type":"integer","minimum":5,"maximum":1440},"assess":{"type":"boolean"},"lang":{"type":"string","enum":["tr","en"]}`, "time"),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				body := map[string]any{"ai": argBool(args, "assess"), "lang": orStr(argStr(args, "lang"), "en"), "window_minutes": argInt(args, "window_minutes", 120, 5, 1440)}
				for _, k := range []string{"time", "user", "ip", "session_id", "db", "server", "program", "sql", "key"} {
					if v := argStr(args, k); v != "" {
						body[k] = v
					}
				}
				return c.sub(ctx, http.MethodPost, "/api/v1/analysis/investigate", nil, body)
			},
		},
		{
			Name:  "session_timeline",
			Title: "Timeline of one database session",
			Description: "The whole story of one database session around an event: connect, statements in execution order with the gap to the " +
				"previous one, errors, identity switches (SET ROLE, EXECUTE AS) and disconnect; counts, duration, user / effective user, client, " +
				"program, server, sensitive objects touched, and phases (long sessions are folded at long pauses). Keyed by server + session_id " +
				"around time (± 24 h; a reused id is cut at its connect/disconnect records); without a session id give user and client. " +
				"Returns the first page of events (limit, at most 500); it takes no from/to.",
			Schema: mcpSchema(`"time":{"type":"string","description":"A moment inside the session, RFC 3339 (UTC)."},"session_id":{"type":"string"},`+
				`"server":{"type":"string","description":"Server IP of the session."},"user":{"type":"string"},"client":{"type":"string","description":"Client IP."},`+
				`"program":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":500}`, "time"),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				q := url.Values{"at": {argStr(args, "time")}, "session": {argStr(args, "session_id")}, "limit": {strconv.Itoa(argInt(args, "limit", 100, 1, 500))}, "around": {"1"}}
				for _, k := range []string{"server", "user", "client", "program"} {
					if v := argStr(args, k); v != "" {
						q.Set(k, v)
					}
				}
				return c.sub(ctx, http.MethodGet, "/api/v1/analysis/session-timeline", q, nil)
			},
		},
		{
			Name:  "list_alerts",
			Title: "List alerts",
			Description: "QubeSight alerts (rule hits sent to e-mail/syslog/SIEM) with status, severity, rule and evidence. Filter by status (open, " +
				"acknowledged, resolved), severity, text and time: an alert matches when it was active in the window (last seen after from, first seen " +
				"before to)." + mcpTruncationHint,
			Schema: mcpSchema(`"status":{"type":"string"},"severity":{"type":"string"},"q":{"type":"string"},` + mcpWindowProps("last 1 year") +
				`,"limit":{"type":"integer","minimum":1,"maximum":100},` + mcpPageProps),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				win, _, err := mcpWindow(args, c.loc(ctx), time.Now(), db.MaxWindowHours)
				if err != nil {
					return nil, err
				}
				limit, offset := argInt(args, "limit", 25, 1, 100), argInt(args, "offset", 0, 0, 1<<30)
				q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
				mcpRangeQuery(q, win)
				for _, k := range []string{"status", "severity", "q"} {
					if v := argStr(args, k); v != "" {
						q.Set(k, v)
					}
				}
				out, err := c.sub(ctx, http.MethodGet, "/api/v1/assurance/alerts", q, nil)
				if err != nil {
					return nil, err
				}
				return mcpListResult(out, "alerts", "total", offset, limit, &win), nil
			},
		},
		{
			Name:  "sensitive_data",
			Title: "Sensitive data findings",
			Description: "Tables and columns classified as sensitive (national ID, card number, health, salary…) with the regulation, the evidence and " +
				"who accessed them. This is the current catalog: without a window it lists every finding; from/to/hours keep only findings seen in " +
				"that window (last seen after from, first seen before to)." + mcpTruncationHint,
			Schema: mcpSchema(`"q":{"type":"string","description":"Filter by table, column or category."},` + mcpWindowProps("no window (the whole catalog)") +
				`,"limit":{"type":"integer","minimum":1,"maximum":200},` + mcpPageProps),
			run: func(ctx context.Context, c *mcpCall, args map[string]any) (any, error) {
				win, hasWin, err := mcpWindow(args, c.loc(ctx), time.Now(), 0)
				if err != nil {
					return nil, err
				}
				limit, offset := argInt(args, "limit", 50, 1, 200), argInt(args, "offset", 0, 0, 1<<30)
				q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
				if hasWin {
					mcpRangeQuery(q, win)
				}
				if v := argStr(args, "q"); v != "" {
					q.Set("q", v)
				}
				out, err := c.sub(ctx, http.MethodGet, "/api/v1/assurance/sensitive/findings", q, nil)
				if err != nil {
					return nil, err
				}
				var wp *mcpWin
				if hasWin {
					wp = &win
				}
				return mcpListResult(out, "findings", "total", offset, limit, wp), nil
			},
		},
	}
}

// ---- HTTP / JSON-RPC ----

// mcpSecurityEventKeys: the valid values of the required "key" field of the security_events tool; the same rule as the /analytics/dash/events handler
// (pattern-based detections + failed_logins, brute_force, dos, data_leak, alert).
var mcpSecurityEventKeys = func() []string {
	out := []string{"brute_force", "failed_logins"}
	for _, d := range securityDetectors {
		if d.Basis == "pattern" && !containsStr(out, d.Key) {
			out = append(out, d.Key)
		}
	}
	for _, k := range []string{"data_leak", "dos", "alert"} {
		if !containsStr(out, k) {
			out = append(out, k)
		}
	}
	return out
}()

func mcpCheckSecurityKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("security_events: the required argument \"key\" is missing; use one of: %s", strings.Join(mcpSecurityEventKeys, ", "))
	}
	if !containsStr(mcpSecurityEventKeys, key) {
		return fmt.Errorf("security_events: unknown key %q; use one of: %s", key, strings.Join(mcpSecurityEventKeys, ", "))
	}
	return nil
}

const mcpMaxResultSize = 200 << 10

// buildVersionForMCP is the server version (the version on the licence/patch screens; "dev" if unknown).
func buildVersionForMCP() string {
	if v := strings.TrimSpace(BuildVersion); v != "" {
		return v
	}
	return "dev"
}

func mcpJSONList(xs []string) string {
	b, _ := json.Marshal(xs)
	return string(b)
}

// pgTextArray converts a PostgreSQL TEXT[] text ({a,b}) to a slice (simple values only: scope names).
func pgTextArray(s string) []string {
	s = strings.TrimSuffix(strings.TrimPrefix(s, "{"), "}")
	if s == "" {
		return []string{}
	}
	parts := strings.Split(s, ",")
	for i, p := range parts {
		parts[i] = strings.Trim(p, `"`)
	}
	return parts
}
