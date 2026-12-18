// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/ingestallow"
)

// renderVectorConfig renders the Vector config with the ingest allow-list off (test helper over renderVectorConfigWith).
func renderVectorConfig(policies []db.SystemPolicy) ([]byte, error) {
	return renderVectorConfigWith(policies, ingestGate{Marker: ingestallow.ModeOff})
}

func vectorLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimRight(l, " \t\r"); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// When any system policy changes the control plane rewrites the Vector configuration from the template. The template must be the same as the pipeline file in the repository:
// a separate, stale copy lost mappings such as sql_timestamp/time/server_ip/session_id and every syslog event fell into quarantine as "event time missing".
func TestVectorTemplateMatchesRepoPipeline(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "pipeline", "vector", "vector.yaml"))
	if err != nil {
		t.Skipf("pipeline/vector/vector.yaml okunamadı (depo dışından çalıştırılıyor): %v", err)
	}
	got, err := renderVectorConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	g, w := vectorLines(string(got)), vectorLines(string(want))
	for i := 0; i < len(g) && i < len(w); i++ {
		if g[i] != w[i] {
			t.Fatalf("şablon pipeline/vector/vector.yaml'dan ayrışmış (satır %d):\n  şablon: %s\n  dosya : %s\nİki dosyayı eşit tutun (vector.yaml.tmpl = vector.yaml + kural döngüleri).", i+1, g[i], w[i])
		}
	}
	if len(g) != len(w) {
		t.Fatalf("şablon %d, dosya %d anlamlı satır içeriyor", len(g), len(w))
	}
}

func TestVectorConfigKeepsTheFieldsTheWorkerRequires(t *testing.T) {
	got, err := renderVectorConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{".sql_timestamp = .event_time", ".time = ", ".server_ip = ", ".session_id = ", ".verb = ", ".violation_id = ", ".received_at = ", `.raw_payload = msg`,
		".extra_fields = encode_json(extra)", ".query_type = "} { // extra_fields -> additional_info, query_type -> the query type hint of the "write directly" rule
		if !strings.Contains(string(got), must) {
			t.Errorf("üretilen Vector yapılandırmasında %q yok: işçi bu alanlara dayanır", must)
		}
	}
}

func TestVectorConfigAppliesParserAndRoutingPolicies(t *testing.T) {
	got, err := renderVectorConfig([]db.SystemPolicy{
		{Name: "noise", PolicyType: "IGNORE", RegexPattern: "healthcheck"},
		{Name: "exact-noise", PolicyType: "IGNORE", RegexPattern: "EXACT:ping"},
		{Name: "sys-alert", PolicyType: "SYSTEM_ALERT", RegexPattern: "panic"},
		{Name: "myrule", PolicyType: "PARSER_RULE", RegexPattern: `(?P<json_payload>\{.*\})`, FieldMappings: `{"user":"db_user"}`},
		{Name: "salary-delete", PolicyType: "DB_ALERT", RegexPattern: `{"affected_tables":["salary"]}`}, // the worker applies it; it does not go into Vector
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(got)
	for _, must := range []string{
		`if match(string!(.raw_payload), r'healthcheck') { if !exists(.qs_raw_ignore) { .qs_raw_ignore = "noise" } }`,
		`if string!(.raw_payload) == "ping" { if !exists(.qs_raw_ignore) { .qs_raw_ignore = "exact-noise" } }`,
		`.qubesight_kural_adi = "sys-alert"`,
		`parsed = parse_regex(msg, r'(?P<json_payload>\{.*\})') ?? {}`,
		`parsed.db_user = string(json_data.user) ?? ""`,
		`mapped_src = push(mapped_src, downcase(replace("user", "_", "")))`, // the mapped source key does not fall into extra_fields again
		".sql_timestamp = .event_time",                                      // the base mappings are kept when rules are added too
	} {
		if !strings.Contains(cfg, must) {
			t.Errorf("üretilen yapılandırmada %q yok", must)
		}
	}
	if strings.Contains(cfg, "salary-delete") || strings.Contains(cfg, "affected_tables") {
		t.Error("DB_ALERT kuralı Vector yapılandırmasına girmemeli")
	}
}

// "$" in the rule text is escaped so it does not enter Vector's environment variable interpolation (otherwise a one-click ignore rule containing "admin.$cmd" would make the configuration unloadable).
func TestVectorConfigEscapesDollarSignsInPolicyText(t *testing.T) {
	got, err := renderVectorConfig([]db.SystemPolicy{
		{Name: "mongo-heartbeat", PolicyType: "IGNORE", RegexPattern: "EXACT:admin.$cmd.hello({'$db':'admin'})"},
		{Name: "anchored", PolicyType: "IGNORE", RegexPattern: `\$db.*users$`},
		{Name: "r$ule", PolicyType: "SYSTEM_ALERT", RegexPattern: "panic$"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(got)
	for _, must := range []string{`== "admin.$$cmd.hello(\{'$$db':'admin'})" { if !exists(.qs_raw_ignore) { .qs_raw_ignore = "mongo-heartbeat" } }`, `r'\$$db.*users$$'`, `.qubesight_kural_adi = "r$$ule"`, `r'panic$$'`} {
		if !strings.Contains(cfg, must) {
			t.Errorf("yapılandırmada %q yok", must)
		}
	}
}

// A sender that keeps one connection open held the stop of the Vector container until Docker killed it at the end of the stop grace period (2.0.141, AWS: 25-88 events
// lost at 1000 events/s in the kill, 1 when Vector exits by itself). Every TCP socket source must close open connections shortly after the stop begins.
func TestVectorSocketSourcesCloseOpenConnectionsQuicklyOnStop(t *testing.T) {
	got, err := renderVectorConfigIngest(nil, ingestGate{Marker: ingestallow.ModeOff}, "tls")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"syslog_in:", "syslog_tls_in:"} {
		i := strings.Index(string(got), "\n  "+src)
		if i < 0 {
			t.Fatalf("source %s is not in the rendered configuration", src)
		}
		block := string(got)[i+1:]
		if j := strings.Index(block[len(src)+3:], "\n  qs_internal_metrics:"); j >= 0 {
			block = block[:j+len(src)+3]
		}
		if !strings.Contains(block, "shutdown_timeout_secs: 2") {
			t.Errorf("source %s must set shutdown_timeout_secs: 2, got:\n%s", src, block)
		}
	}
}

func TestVectorPipelineFilesSetTheSameShutdownTimeout(t *testing.T) {
	for _, p := range []string{
		filepath.Join("..", "..", "..", "..", "pipeline", "vector", "vector.yaml"),
		filepath.Join("..", "setup", "stack", "pipeline", "vector", "vector.yaml"),
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Skipf("%s unreadable (run outside the repository): %v", p, err)
		}
		if !strings.Contains(string(b), "shutdown_timeout_secs: 2") {
			t.Errorf("%s must set shutdown_timeout_secs: 2 on the syslog source", p)
		}
	}
}
