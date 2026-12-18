// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
)

func kvRule() db.SystemPolicy {
	return db.SystemPolicy{
		Name:          "TEST-UX myapp",
		PolicyType:    "PARSER_RULE",
		RegexPattern:  `^<\d+>(?P<syslog_ts>\w{3} +\d+ [\d:]+) (?P<syslog_host>\S+) myapp: (?P<kv_payload>.*)$`,
		FieldMappings: `{"user":"db_user","ip":"client_ip","query":"sql","at":"time","__kv_field":"space","__kv_value":"eq"}`,
	}
}

// The extra_fields exclusion list is read from the template: if it cannot be read the preview would count every key as extra.
func TestPreviewColumnsFollowTemplate(t *testing.T) {
	if !extraExcludeRe.MatchString("dbuser") || !extraExcludeRe.MatchString("sql") || extraExcludeRe.MatchString("customkey") {
		t.Fatalf("şablondaki extra_fields listesi okunamadı: %s", extraExcludeRe)
	}
	for _, c := range previewColumns {
		for _, k := range c.Keys {
			if !strings.Contains(vectorConfigTpl, "n."+k+")") {
				t.Errorf("önizleme sütunu %s için %q anahtarı şablonda okunmuyor", c.Column, k)
			}
		}
	}
}

func TestVRLParseKeyValueLikeVector(t *testing.T) {
	m, order := vrlParseKeyValue(`user=alice db="sales db" ip=10.1.1.1 flag q="SELECT a=1 FROM t"`, "=", " ")
	if m["user"] != "alice" || m["db"] != "sales db" || m["ip"] != "10.1.1.1" || m["flag"] != true || m["q"] != "SELECT a=1 FROM t" {
		t.Fatalf("bölme: %#v", m)
	}
	if strings.Join(order, ",") != "user,db,ip,flag,q" {
		t.Fatalf("sıra: %v", order)
	}
	m, _ = vrlParseKeyValue(`a:1|b:two words|a:3`, ":", "|")
	if m["b"] != "two words" {
		t.Fatalf("pipe/iki nokta: %#v", m)
	}
	if arr, ok := m["a"].([]any); !ok || len(arr) != 2 {
		t.Fatalf("yinelenen anahtar dizi olmalı (VRL gibi): %#v", m["a"])
	}
}

func TestPreviewParserRuleKeyValue(t *testing.T) {
	p := kvRule()
	re := regexp.MustCompile(p.RegexPattern)
	line := `<134>Nov  9 18:02:14 app01 myapp: user=alice ip=10.1.1.1 at="2026-11-09 18:02:14" query="SELECT * FROM t" custom=7 dbname=crm`
	got := previewParserRule(p, re, line)
	if !got.Matched || got.BuiltinFirst != "" {
		t.Fatalf("eşleşmeli: %+v", got)
	}
	c := got.Columns
	if c["db_user"] != "alice" || c["client_ip"] != "10.1.1.1" || c["sql_query"] != "SELECT * FROM t" || c["db_name"] != "crm" || c["sql_timestamp"] != "2026-11-09 18:02:14" {
		t.Fatalf("sütunlar: %#v", c)
	}
	if c["log_source"] != p.Name || c["product"] != p.Name {
		t.Fatalf("kural adı log kaynağı/ürün olmalı: %#v", c)
	}
	if got.QueryType != "DQL_SELECT" || got.TimeError != "" || got.TimeSource != "mapped" {
		t.Fatalf("tür/zaman: %+v", got)
	}
	// Mapped source keys (user, ip...) do not fall into extra; a custom key and the header groups do.
	if got.Extra["custom"] != "7" || got.Extra["syslogts"] == "" || got.Extra["user"] != "" {
		t.Fatalf("extra_fields: %#v", got.Extra)
	}
	// The syslog time is a format the worker cannot read: the preview reports this (the row would fall into quarantine).
	p.FieldMappings = `{"user":"db_user","__kv_field":"space"}`
	p.RegexPattern = `^<\d+>(?P<time>\w{3} +\d+ [\d:]+) (?P<syslog_host>\S+) myapp: (?P<kv_payload>.*)$`
	got = previewParserRule(p, regexp.MustCompile(p.RegexPattern), line)
	if got.TimeError == "" {
		t.Fatalf("syslog zamanı uyarısı beklenir: %+v", got)
	}
	// Non-matching row.
	if previewParserRule(p, regexp.MustCompile(p.RegexPattern), "hello").Matched {
		t.Fatal("eşleşmemeli")
	}
}

// If the first marker in the row is LEEF, parse_raw uses the built-in LEEF parser; the user rule does not run and the preview says so.
func TestPreviewReportsBuiltinLEEFFirst(t *testing.T) {
	p := db.SystemPolicy{Name: "x", PolicyType: "PARSER_RULE", RegexPattern: `LEEF:(?P<rest>.*)`}
	got := previewParserRule(p, regexp.MustCompile(p.RegexPattern), `<14>Nov 9 g01 LEEF:1.0|IBM|Guardium|11.0|SQL|dbUser=U|sql=SELECT 1`)
	if got.BuiltinFirst != "guardium_leef" {
		t.Fatalf("yerleşik LEEF önce okur: %+v", got)
	}
}

// The key=value rule is compiled into the Vector configuration with parse_key_value; reserved separator keys are not written to the field mapping.
func TestRenderKeyValueParserRule(t *testing.T) {
	cfg, err := renderVectorConfig([]db.SystemPolicy{kvRule()})
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	for _, must := range []string{
		`parse_key_value(string(parsed.kv_payload) ?? "", key_value_delimiter: "=", field_delimiter: " ")`,
		`del(parsed.kv_payload)`,
		`if exists(kv_data.user) {`,
		`parsed.db_user = string(kv_data.user) ?? ""`,
	} {
		if !strings.Contains(s, must) {
			t.Errorf("yapılandırmada %q yok", must)
		}
	}
	if strings.Contains(s, "__kv_field") || strings.Contains(s, "kv_data.__kv") {
		t.Error("ayrılmış ayraç anahtarı alan eşlemesi olarak yazılmamalı")
	}
	// The tab separator is written with a VRL escape.
	r := kvRule()
	r.FieldMappings = `{"__kv_field":"tab","__kv_value":"colon"}`
	cfg, _ = renderVectorConfig([]db.SystemPolicy{r})
	if !strings.Contains(string(cfg), `key_value_delimiter: ":", field_delimiter: "\t"`) {
		t.Error("sekme/iki nokta ayracı")
	}
	// A rule without a kv_payload group does not produce parse_key_value.
	r = db.SystemPolicy{Name: "plain", PolicyType: "PARSER_RULE", RegexPattern: `^x (?P<dbuser>\S+)$`}
	cfg, _ = renderVectorConfig([]db.SystemPolicy{r})
	if strings.Contains(string(cfg), "parse_key_value(string(parsed.kv_payload)") {
		t.Error("kv_payload'sız kural")
	}
}

func TestValidateKVOptions(t *testing.T) {
	p := kvRule()
	if err := validateSystemPolicy(p); err != nil {
		t.Fatalf("geçerli kural: %v", err)
	}
	p.FieldMappings = `{"__kv_field":"newline"}`
	if err := validateSystemPolicy(p); err == nil {
		t.Fatal("bilinmeyen ayraç reddedilmeli")
	}
	p.FieldMappings = `{"__kv_value":"arrow"}`
	if err := validateSystemPolicy(p); err == nil {
		t.Fatal("bilinmeyen anahtar/değer ayracı reddedilmeli")
	}
}

func TestRoutingConditionMatchesRender(t *testing.T) {
	p := db.SystemPolicy{Name: "n", PolicyType: "IGNORE", RegexPattern: `EXACT:a "b"`}
	if got := routingCondition(p); got != `string!(.raw_payload) == "a \"b\""` {
		t.Fatalf("EXACT koşulu: %s", got)
	}
	if !policyMatches(p, nil, `a "b"`) || policyMatches(p, nil, `a "b" `) {
		t.Fatal("EXACT birebir eşler")
	}
	p.RegexPattern = `qs-tls-check`
	re := regexp.MustCompile(p.RegexPattern)
	if !policyMatches(p, re, "<134>1 2026 dbowner qs-tls-check - x") {
		t.Fatal("regex")
	}
}
