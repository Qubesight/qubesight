// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

func TestUnparsedTemplateQs104Probe(t *testing.T) {
	line := "<134>1 - qs104probe test - - - QS104INST seq=3775"
	typed := maskLineTemplate(line)
	if got := templateDisplay(typed); got != "<134>1 - qs104probe test - - - QS104INST seq=*" {
		t.Fatalf("template = %q", got)
	}
	re := regexp.MustCompile(unparsedTemplateRegex(typed))
	for _, s := range []string{line, "<134>1 - qs104probe test - - - QS104INST seq=1", "<134>1 - qs104probe test - - - QS104INST seq=99999"} {
		if !re.MatchString(s) {
			t.Errorf("ignore regex does not match %q", s)
		}
	}
	for _, s := range []string{
		"<134>1 - other test - - - QS104INST seq=1",
		"<134>1 - qs104probe test - - - QS104INST seq=abc",
		"<134>1 - qs104probe test - - - QS104INST seq=1 extra",
		"xx <134>1 - qs104probe test - - - QS104INST seq=1",
		"<135>1 - qs104probe test - - - QS104INST seq=1",
	} {
		if re.MatchString(s) {
			t.Errorf("ignore regex must not match %q", s)
		}
	}
	// It is not a pattern that matches the whole queue (the save validation does not reject it either).
	if regexMatchesEverything(re) {
		t.Fatal("template regex matches everything")
	}
}

func TestUnparsedTemplateVariableKinds(t *testing.T) {
	cases := []struct{ in, want string }{
		{`user=bob ip=10.1.2.3 t=2026-11-19T00:17:50.123Z id=550e8400-e29b-41d4-a716-446655440000`, `user=* ip=* t=* id=*`},
		{`Nov 19 00:17:50 host app[123]: login ok`, `* host app[*]: login ok`},
		{`{"user":"alice","n":5}`, `{"user":"*","n":*}`},
		{`sql='select 1' dur=0.25 hash=3f9a2b1c4d5e6f70aa`, `sql='*' dur=* hash=*`},
		{`a=b c=d`, `a=* c=*`},
		{`qs104probe QS104INST user123 v2`, `qs104probe QS104INST user123 v2`},
		{`<134>2026-11-18T05:30:09Z qsprobe qsprobe: QSGP-REL2101 seq=12`, `<134>* qsprobe qsprobe: QSGP-* seq=*`},
		{`<14>Nov 18 05:30:09 h qsdup: b6c-U001150 free text`, `<14>* h qsdup: b6c-* free text`},
		{`{"msg":"run \"select 1\" now","n":1}`, `{"msg":"*","n":*}`},
		{`LEEF:2.0|IBM|Guardium|12|x|DBUser=qsqw_3|ServerType=ORACLE|SQL=select 1`, `LEEF:*|IBM|Guardium|*|x|DBUser=*|ServerType=*|SQL=* *`},
		{`<134>Nov 18 05:30:09 host app: x`, `<134>* host app: x`},
	}
	for _, c := range cases {
		if got := templateDisplay(maskLineTemplate(c.in)); got != c.want {
			t.Errorf("template(%q) = %q, want %q", c.in, got, c.want)
		}
		// The pattern expression matches its own line.
		if !regexp.MustCompile(unparsedTemplateRegex(maskLineTemplate(c.in))).MatchString(c.in) {
			t.Errorf("ignore regex does not match its own line %q", c.in)
		}
	}
}

func TestUnparsedTemplateCHExprIsConstant(t *testing.T) {
	e := unparsedTemplateExpr("raw_payload")
	if !strings.HasPrefix(e, "concat(extract(raw_payload,") || strings.Count(e, "replaceRegexpAll(") != len(tplMasks) {
		t.Fatalf("expr = %s", e)
	}
	// The Go replacement syntax (${1}) must not get into the ClickHouse expression.
	if strings.Contains(e, "${1}") {
		t.Fatal("go replacement syntax leaked into ClickHouse expression")
	}
}

func TestBuildSpanRegex(t *testing.T) {
	pieces := []spanPiece{
		{Text: "<134>1 - app - - - user="}, {Text: "bob", Name: "db_user"}, {Text: " src="}, {Text: "10.0.0.7", Name: "client_ip"},
		{Text: " q="}, {Text: "select * from t where id=5", Name: "sql"},
	}
	re, err := buildSpanRegex(pieces)
	if err != nil {
		t.Fatal(err)
	}
	cre := regexp.MustCompile(re)
	m := cre.FindStringSubmatch("<134>1 - app - - - user=alice src=192.168.1.20 q=update x set a=1")
	if m == nil {
		t.Fatalf("regex %s does not match another line of the same shape", re)
	}
	got := map[string]string{}
	for i, n := range cre.SubexpNames() {
		if n != "" {
			got[n] = m[i]
		}
	}
	if got["db_user"] != "alice" || got["client_ip"] != "192.168.1.20" || got["sql"] != "update x set a=1" {
		t.Fatalf("groups = %v (regex %s)", got, re)
	}
	if cre.MatchString("<134>1 - other - - - user=alice src=1.2.3.4 q=x") {
		t.Fatal("must not match a different app")
	}
	// Key=value split: the value goes up to the pair separator (Stop), a quoted value also covers the escaped quote (Quote).
	kv, err := buildSpanRegex([]spanPiece{{Text: "<134>1 - p t - - - QS102INST seq="}, {Text: "5", Name: "sira", Stop: " "}, {Text: " user="},
		{Text: "ali", Name: "user", Stop: " "}, {Text: ` q="`}, {Text: `select 1`, Name: "sql", Quote: `"`}, {Text: `"`}})
	if err != nil {
		t.Fatal(err)
	}
	kre := regexp.MustCompile(kv)
	km := kre.FindStringSubmatch(`<134>1 - p t - - - QS102INST seq=77 user=ali.veli q="say \"hi\" now"`)
	if km == nil || km[kre.SubexpIndex("sira")] != "77" || km[kre.SubexpIndex("user")] != "ali.veli" || km[kre.SubexpIndex("sql")] != `say \"hi\" now` {
		t.Fatalf("kv regex %s → %v", kv, km)
	}
	if strings.Contains(kv, `(?P<user>.+?)`) || !strings.Contains(kv, `(?P<sira>\d+(?:\.\d+)?)`) {
		t.Fatalf("value classes: %s", kv)
	}
	if _, err := buildSpanRegex([]spanPiece{{Text: "a"}, {Text: "b", Name: "x"}, {Text: "c", Name: "x"}}); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if _, err := buildSpanRegex([]spanPiece{{Text: "a", Name: "1bad"}}); err == nil {
		t.Fatal("bad name accepted")
	}
	if _, err := buildSpanRegex([]spanPiece{{Text: "only literal"}}); err == nil {
		t.Fatal("no field accepted")
	}
}

// Header (constant anchor) + key=value body: all seq values of the qs104probe line match and seq is captured; another application does not match.
func TestSpanRegexHeaderPlusKeyValue(t *testing.T) {
	re, err := buildSpanRegex([]spanPiece{{Text: "<134>1 - qs104probe test - - - QS104INST "}, {Text: "seq="}, {Text: "3774", Name: "seq", Stop: " \t"}})
	if err != nil {
		t.Fatal(err)
	}
	cre := regexp.MustCompile(re)
	for _, n := range []string{"1", "3774", "99999"} {
		m := cre.FindStringSubmatch("<134>1 - qs104probe test - - - QS104INST seq=" + n)
		if m == nil || m[cre.SubexpIndex("seq")] != n {
			t.Fatalf("%s: %v (regex %s)", n, m, re)
		}
	}
	for _, bad := range []string{"<134>1 - qs103probe test - - - QS104INST seq=1", "<134>1 - qs104probe test - - - QS104INST seq=1 x=2", "<134>1 - qs104probe test - - - QS104INST id=1"} {
		if cre.MatchString(bad) {
			t.Fatalf("must not match %q (regex %s)", bad, re)
		}
	}
	// Syslog fields from the header can be fields too (pri, host, app).
	re2, err := buildSpanRegex([]spanPiece{{Text: "<"}, {Text: "134", Name: "syslog_pri"}, {Text: ">1 - "}, {Text: "qs104probe", Name: "syslog_host"}, {Text: " "},
		{Text: "test", Name: "syslog_app"}, {Text: " - - - QS104INST seq="}, {Text: "3774", Name: "seq", Stop: " \t"}})
	if err != nil {
		t.Fatal(err)
	}
	c2 := regexp.MustCompile(re2)
	m := c2.FindStringSubmatch("<134>1 - qs104probe test - - - QS104INST seq=12")
	if m == nil || m[c2.SubexpIndex("syslog_pri")] != "134" || m[c2.SubexpIndex("syslog_host")] != "qs104probe" || m[c2.SubexpIndex("syslog_app")] != "test" || m[c2.SubexpIndex("seq")] != "12" {
		t.Fatalf("header fields %v (regex %s)", m, re2)
	}
}

func TestExplainCounter(t *testing.T) {
	samples := []string{"<134>1 - p t - - - X seq=1", "<134>1 - p t - - - X seq=2", "<134>1 - p t - - - X seq=7"}
	ex := explainVariables(maskLineTemplate(samples[0]), samples)
	found := false
	for _, e := range ex {
		if strings.Contains(e.EN, "seq=* is a monotonically increasing counter") {
			found = true
		}
	}
	if !found {
		t.Fatalf("explanations = %+v", ex)
	}
	if noiseHintFor(maskLineTemplate(samples[0])) != nil {
		// the word "t" is not noise
		t.Fatal("unexpected noise hint")
	}
	if noiseHintFor(maskLineTemplate("<134>1 - qs104probe test - - - QS104INST seq=1")) == nil {
		t.Fatal("probe/test line not flagged as noise candidate")
	}
}

// ---- AI suggestion (large model only; fake provider) ----

func fakeAI(text string, err error, seen *[]llm.Request) aiCompleteFunc {
	return func(ctx context.Context, req llm.Request) (llm.Response, llmUse, error) {
		if seen != nil {
			*seen = append(*seen, req)
		}
		return llm.Response{Text: text}, llmUse{Source: "external", Provider: "fake", Model: "fake-1"}, err
	}
}

func fakeProvider(active bool, pol dataPolicy) func(context.Context) aiProviderInfo {
	return func(context.Context) aiProviderInfo { return aiProviderInfo{Active: active, Name: "fake", Policy: pol} }
}

const aiSample = `2026-11-19T00:17:50Z mysqld[42]: user=alice host=10.1.2.3 db=sales query="SELECT * FROM orders"`

func TestAIParseSendsTemplateNotValues(t *testing.T) {
	var seen []llm.Request
	pm := &PolicyManager{aiProviderFn: fakeProvider(true, dataSmart), aiComplete: fakeAI("```json\n"+`{"kind":"MySQL general log","product":"MySQL","action":"parse","action_reason":"database queries",
"fields":[{"name":"time","token":1},{"name":"db_user","token":3,"confidence":90,"why":"user="},{"name":"client_ip","token":4},
{"name":"db_name","token":5},{"name":"sql","token":6},{"name":"verb","literal":"SELECT"},{"name":"source_program","literal":"mysqld"}]}`+"\n```", nil, &seen)}
	smp := []string{aiSample, strings.Replace(aiSample, "alice", "bob", 1)}
	res := pm.aiParse(context.Background(), aiParseRequest{Samples: smp})
	if len(seen) != 1 || !res.Called {
		t.Fatalf("calls=%d called=%v", len(seen), res.Called)
	}
	sent := seen[0].Messages[0].Content
	for _, v := range []string{"alice", "bob", "10.1.2.3", "sales", "orders", "42"} {
		if strings.Contains(sent, v) {
			t.Fatalf("raw value %q sent to the model:\n%s", v, sent)
		}
	}
	if !strings.Contains(sent, "user=<VAL#3> host=<IP#4>") || sent != res.Sent {
		t.Fatalf("sent = %s", sent)
	}
	if res.Fallback || res.Action != "parse" || res.Regex == "" || res.SampleMatch != 2 {
		t.Fatalf("res = %+v", res)
	}
	got := map[string]string{}
	for _, p := range res.Pieces {
		if p.Name != "" {
			got[p.Name] = p.Text
		}
	}
	if got["db_user"] != "alice" || got["client_ip"] != "10.1.2.3" || got["db_name"] != "sales" || got["sql"] != "SELECT * FROM orders" ||
		got["time"] != "2026-11-19T00:17:50Z" || got["source_program"] != "mysqld" {
		t.Fatalf("pieces = %v", got)
	}
	// verb=SELECT is not in the pattern's constant text (it is inside a quoted value): "not in the sample" is flagged.
	for _, f := range res.Fields {
		if f.Name == "verb" && f.Problem == "" {
			t.Fatalf("verb accepted: %+v", f)
		}
	}
}

func TestAIParseSamplesFollowDataPolicy(t *testing.T) {
	smp := []string{aiSample}
	for _, c := range []struct {
		pol      dataPolicy
		want     string
		mustMiss string
		allowed  bool
	}{
		{dataOpen, "user=alice", "", true},
		{dataSmart, "user=<VAL>", "alice", true},
		{dataStrict, "", "alice", false},
	} {
		pm := &PolicyManager{aiProviderFn: fakeProvider(true, c.pol)}
		res := pm.aiParse(context.Background(), aiParseRequest{Samples: smp, SendSamples: true, DryRun: true})
		if res.Called || res.SamplesAllowed != c.allowed || res.DataPolicy != string(c.pol) {
			t.Fatalf("%s: %+v", c.pol, res)
		}
		if c.want != "" && !strings.Contains(res.Sent, c.want) {
			t.Fatalf("%s: sent lacks %q:\n%s", c.pol, c.want, res.Sent)
		}
		if c.mustMiss != "" && strings.Contains(res.Sent, c.mustMiss) {
			t.Fatalf("%s: sent contains %q:\n%s", c.pol, c.mustMiss, res.Sent)
		}
		if c.pol == dataStrict && strings.Contains(res.Sent, "Sample lines") {
			t.Fatalf("strict sent samples: %s", res.Sent)
		}
	}
}

func TestAIParseNoLargeModelNeverCalls(t *testing.T) {
	called := false
	pm := &PolicyManager{aiProviderFn: fakeProvider(false, ""), aiComplete: func(ctx context.Context, req llm.Request) (llm.Response, llmUse, error) {
		called = true
		return llm.Response{}, llmUse{}, nil
	}}
	res := pm.aiParse(context.Background(), aiParseRequest{Samples: []string{aiSample}})
	if called || res.Called || res.ProviderActive || !res.Fallback || res.FallbackWhy == nil || !strings.Contains(res.FallbackWhy.TR, "Ayarlar → Asistan") {
		t.Fatalf("res = %+v called=%v", res, called)
	}
	// Rule-based: user= -> db_user, first IP client_ip, db= -> db_name, query= -> sql, time.
	got := map[string]string{}
	for _, p := range res.Pieces {
		if p.Name != "" {
			got[p.Name] = p.Text
		}
	}
	if got["db_user"] != "alice" || got["client_ip"] != "10.1.2.3" || got["db_name"] != "sales" || got["sql"] != "SELECT * FROM orders" || got["time"] == "" {
		t.Fatalf("rule pieces = %v", got)
	}
}

func TestAIParseInvalidAndErrors(t *testing.T) {
	// Invalid marker number and a non-IP IP -> cannot be validated -> rule-based, the reason is stated.
	pm := &PolicyManager{aiProviderFn: fakeProvider(true, dataSmart),
		aiComplete: fakeAI(`{"kind":"x","action":"parse","fields":[{"name":"client_ip","token":3},{"name":"db_user","token":99}]}`, nil, nil)}
	res := pm.aiParse(context.Background(), aiParseRequest{Samples: []string{aiSample}})
	if !res.Fallback || res.FallbackWhy == nil || res.Regex == "" {
		t.Fatalf("res = %+v", res)
	}
	problems := map[string]string{}
	for _, f := range res.Fields {
		if !f.Rule {
			problems[f.Name] = f.Problem
		}
	}
	if problems["client_ip"] != "not_an_ip" || problems["db_user"] != "bad_token" {
		t.Fatalf("problems = %v", problems)
	}
	pm.aiComplete = fakeAI(`{"kind":"x","action":"pa`, nil, nil)
	if res = pm.aiParse(context.Background(), aiParseRequest{Samples: []string{aiSample}}); !res.Fallback {
		t.Fatalf("unreadable: %+v", res)
	}
	pm.aiComplete = fakeAI("", errors.New("down"), nil)
	if res = pm.aiParse(context.Background(), aiParseRequest{Samples: []string{aiSample}}); !res.Fallback || res.AIError == "" {
		t.Fatalf("error: %+v", res)
	}
	// Noise suggestion: no parsing, the action is kept, no fallback is counted; the field list is not null even if empty (handler).
	pm.aiComplete = fakeAI(`{"kind":"synthetic test traffic","action":"ignore","action_reason":"probe lines"}`, nil, nil)
	res = pm.aiParse(context.Background(), aiParseRequest{Samples: []string{"<134>1 - qs104probe test - - - QS104INST seq=1"}})
	if res.Action != "ignore" || res.Fallback || res.Kind == "" {
		t.Fatalf("ignore: %+v", res)
	}
}

func TestAIParseHandlerNeverReturnsNullArrays(t *testing.T) {
	pm := &PolicyManager{aiProviderFn: fakeProvider(true, dataSmart), aiComplete: fakeAI(`{"kind":"probe","action":"ignore","action_reason":"x"}`, nil, nil)}
	rec := httptest.NewRecorder()
	pm.UnparsedAIParseHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/unparsed/ai-parse",
		strings.NewReader(`{"samples":["<134>1 - qs104probe test - - - QS104INST seq=1"]}`)))
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"fields":null`) || strings.Contains(rec.Body.String(), `"pieces":null`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

// The ClickHouse expression gives the same result as the pattern in Go; groups are aggregated by pattern; the "those in this pattern" deletion deletes only that pattern.
func TestUnparsedGroupsClickHouseMatchesGo(t *testing.T) {
	pm, repo := pipelineTestManager(t)
	ctx := context.Background()
	now := time.Now().UTC()
	lines := []string{
		"<134>1 - qs104probe test - - - QS104INST seq=3775",
		"<134>1 - qs104probe test - - - QS104INST seq=3776",
		"<134>1 - qs104probe test - - - QS104INST seq=3777",
		`user=bob ip=10.1.2.3 t=2026-11-19T00:17:50.123Z id=550e8400-e29b-41d4-a716-446655440000`,
		`Nov 19 00:17:50 host app[123]: login ok`,
		`{"user":"alice","n":5}`,
		`sql='select 1' dur=0.25 hash=3f9a2b1c4d5e6f70aa`,
		"<134>1 - other test - - - QS104INST seq=1",
		"<134>2026-11-18T05:30:09Z qsprobe qsprobe: QSGP-REL2101 seq=12",
		`{"msg":"run \"select 1\" now","n":1}`,
		`{"msg":"other \\ path","n":2}`,
	}
	for _, raw := range lines {
		if err := repo.Conn.Exec(ctx, `INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (?, 's', ?)`, now, raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range lines {
		var got string
		if err := repo.Conn.QueryRow(ctx, "SELECT "+unparsedTemplateExpr(chStr(raw))).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := maskLineTemplate(raw); got != want {
			t.Errorf("ClickHouse template %q != Go %q (line %q)", got, want, raw)
		}
	}
	groups, total, ng, err := pm.unparsedGroups(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	if total != uint64(len(lines)) || ng != 8 || groups[0].Template != "<134>1 - qs104probe test - - - QS104INST seq=*" || groups[0].Count != 3 || groups[0].Noise == nil {
		t.Fatalf("total=%d ng=%d groups[0]=%+v", total, ng, groups[0])
	}
	tot, m, err := pm.groupMatchCount(ctx, groups[0].Typed, groups[0].IgnoreRegex)
	if err != nil || tot != 3 || m != 3 {
		t.Fatalf("group count %d/%d %v", m, tot, err)
	}
	// A pattern and template with a backslash (an escaped quote inside JSON) are counted too (the server parameter is escaped).
	for _, g := range groups {
		if strings.HasPrefix(g.Template, `{"msg"`) {
			tot, m, err := pm.groupMatchCount(ctx, g.Typed, g.IgnoreRegex)
			if err != nil || tot != 2 || m != 2 {
				t.Fatalf("json group count %d/%d %v (typed %q)", m, tot, err, g.Typed)
			}
		}
	}
	rec := httptest.NewRecorder()
	body, _ := json.Marshal(map[string]any{"match": "regex", "text": groups[0].IgnoreRegex})
	pm.UnparsedDiscardHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/unparsed/discard", strings.NewReader(string(body))))
	if rec.Code != 200 {
		t.Fatalf("discard: %d %s", rec.Code, rec.Body.String())
	}
	if n := countOf(t, repo, "unparsed_logs_queue"); n != uint64(len(lines)-3) {
		t.Fatalf("after shape discard %d rows (want %d)", n, len(lines)-3)
	}
}
