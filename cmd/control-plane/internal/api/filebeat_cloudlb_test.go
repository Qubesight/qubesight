// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"gopkg.in/yaml.v3"
	"strings"
	"testing"
	"time"
)

// 2.0.111: the tcp_retries2 step for the Filebeat server and the filebeat.yml note in a cluster behind an AWS NLB (docs/testing/2.0.111/filebeat-node-loss.md).
func TestFilebeatCloudLBGuidance(t *testing.T) {
	for _, db := range []string{"mongodb", "couchbase"} {
		plain := generateAuditInstructions(db, false)
		for _, s := range plain {
			if strings.Contains(s.EN, "tcp_retries2") {
				t.Fatalf("%s: on-premises instructions must not ask for tcp_retries2: %q", db, s.EN)
			}
		}
		lb := generateAuditInstructions(db, true)
		if len(lb) != len(plain)+1 {
			t.Fatalf("%s: want one extra step, got %d vs %d", db, len(lb), len(plain))
		}
		step, enable := -1, -1
		for i, s := range lb {
			if strings.Contains(s.EN, "net.ipv4.tcp_retries2 = 6") && strings.Contains(s.TR, "net.ipv4.tcp_retries2 = 6") &&
				strings.Contains(s.EN, "--sysctl net.ipv4.tcp_retries2=6") {
				step = i
			}
			if s.EN == "systemctl enable --now filebeat" {
				enable = i
			}
		}
		if step < 0 || enable < 0 || step > enable {
			t.Fatalf("%s: tcp_retries2 step (%d) must come before starting Filebeat (%d)", db, step, enable)
		}
		if looksTurkish(lb[step].EN) {
			t.Errorf("%s: English step has Turkish: %q", db, lb[step].EN)
		}
	}
	y := generateFilebeatYMLTLS("mongodb", []string{"nlb:19190", "nlb:19191", "nlb:19192"}, filebeatKafkaAuth{}, true)
	if withCloudLBNote(y, false) != y {
		t.Fatal("note must only be added for the cloud load balancer")
	}
	n := withCloudLBNote(y, true)
	if !strings.HasPrefix(n, "# AWS cluster behind a Network Load Balancer: on the Filebeat server set net.ipv4.tcp_retries2 = 6\n") || !strings.HasSuffix(n, y) {
		t.Fatalf("cloud LB note:\n%s", n)
	}
	for _, l := range strings.Split(strings.TrimSuffix(strings.TrimSuffix(n, y), "\n"), "\n") {
		if !strings.HasPrefix(l, "# ") {
			t.Fatalf("note line is not a YAML comment: %q", l)
		}
	}
}

// 2.0.111 (open-findings sweep): Filebeat's default close.on_state_change.inactive (5m) closed the file while sending waited after a node
// loss, so the last 1,966 lines of a file that was no longer written were read only after the next write. Every filestream input of the
// generated filebeat.yml must keep the file open longer than an expected sending stall.
func TestFilebeatYMLKeepsFileOpenDuringSendStall(t *testing.T) {
	for _, db := range []string{"mongodb", "couchbase", "both"} {
		y := generateFilebeatYMLTLS(db, []string{"h:19092"}, filebeatKafkaAuth{}, false)
		inputs := strings.Count(y, "\n  - type: filestream")
		closes := strings.Count(y, "\n    close.on_state_change.inactive: "+filebeatCloseInactive+"\n")
		if inputs == 0 || closes != inputs {
			t.Fatalf("%s: %d filestream inputs, %d close.on_state_change.inactive lines:\n%s", db, inputs, closes, y)
		}
		d, err := time.ParseDuration(filebeatCloseInactive)
		if err != nil || d < 30*time.Minute {
			t.Fatalf("inactive %q must be a duration well above the ~17 min stall", filebeatCloseInactive)
		}
		// The key must sit inside the input (4-space indent, before output.kafka), not at the top level.
		if i, o := strings.Index(y, "close.on_state_change.inactive"), strings.Index(y, "output.kafka:"); i < 0 || i > o {
			t.Fatalf("%s: close setting outside the inputs:\n%s", db, y)
		}
		if strings.Contains(y, "%!") {
			t.Fatalf("%s: format error in YAML:\n%s", db, y)
		}
	}
}

// 2.0.114: ready (commented) inputs for the self-managed engines. Uncommenting any block must give valid YAML with the same keep-open setting; the
// commented text itself must not leak into the active inputs.
func TestFilebeatYMLOffersSelfManagedInputs(t *testing.T) {
	y := generateFilebeatYMLTLS("both", []string{"h:19092"}, filebeatKafkaAuth{}, false)
	for _, id := range []string{"postgresql-log", "mariadb-server-audit", "percona-audit-log", "mysql-audit-log-filter", "mssql-audit-export", "oracle-audit-export", "clickhouse-audit-export", "hana-audit-export", "sap-hana-audit"} {
		if !strings.Contains(y, "  #   id: "+id+"\n") {
			t.Errorf("missing commented input %s", id)
		}
	}
	// every commented input keeps the file open like the active ones, and the multiline engines carry their record-start pattern
	if c, n := strings.Count(y, "  # - type: filestream"), strings.Count(y, "  #   close.on_state_change.inactive: "+filebeatCloseInactive+"\n"); c != 9 || n != c {
		t.Errorf("commented inputs %d, with close setting %d", c, n)
	}
	for _, want := range []string{`'^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}'`, `'^  \{\s*$'`, `flush_pattern: '^    \},?\s*$'`, `message: '^[\s\[\]{},]*$'`, "lang: javascript", "negate: true", "match: after", "timeout: 30m", "- add_locale: ~"} {
		if !strings.Contains(y, want) {
			t.Errorf("generated config lacks %s", want)
		}
	}
	// uncommenting everything yields valid YAML: 2 active + 9 offered inputs, unique ids, every one with the keep-open setting
	var live []string
	in := false
	for _, l := range strings.Split(y, "\n") {
		switch {
		case strings.HasPrefix(l, "  # ----"):
			in = true
		case strings.HasPrefix(l, "processors:"):
			in = false
		case in && strings.HasPrefix(l, "  # - type:"), in && strings.HasPrefix(l, "  #   "):
			l = "  " + strings.TrimPrefix(l, "  # ")
		case in && strings.HasPrefix(l, "  # "): // description line between blocks
			l = ""
		}
		live = append(live, l)
	}
	var doc struct {
		Inputs []map[string]any `yaml:"filebeat.inputs"`
	}
	if err := yaml.Unmarshal([]byte(strings.Join(live, "\n")), &doc); err != nil {
		t.Fatalf("uncommented config is not valid YAML: %v", err)
	}
	ids := map[string]bool{}
	for _, in := range doc.Inputs {
		id, _ := in["id"].(string)
		if id == "" || ids[id] || in["close.on_state_change.inactive"] != filebeatCloseInactive {
			t.Errorf("input %v: missing/duplicate id or keep-open setting", in)
		}
		ids[id] = true
	}
	if len(ids) != 11 {
		t.Errorf("%d inputs after uncommenting, want 11 (2 active + 9 offered)", len(ids))
	}
}

// E4 + E10 (lab E2E): the audit_log_filter block ends a record at its closing line (the old "starts with {" block lost the last record before every idle
// period), and the HANA zone entry sits in the GLOBAL processors AFTER add_locale (an input-level add_fields is overwritten by add_locale).
func TestFilebeatYMLAuditFilterBlockAndHanaZone(t *testing.T) {
	y := generateFilebeatYMLTLS("both", []string{"h:19092"}, filebeatKafkaAuth{}, false)
	if strings.Contains(y, `'^  \{$'`) || strings.Contains(y, "match: before") {
		t.Errorf("the old audit_log_filter multiline (record start without flush, or match: before) must be gone")
	}
	if strings.Contains(y, "processors: [{add_fields") {
		t.Errorf("the ineffective input-level HANA zone advice must be gone")
	}
	i := strings.Index(y, "\nprocessors:\n")
	if i < 0 {
		t.Fatal("no global processors")
	}
	tail := y[i:]
	if strings.Index(tail, "- add_locale: ~") > strings.Index(tail, "# - add_fields:") || !strings.Contains(tail, "# - add_fields:") {
		t.Fatalf("HANA zone add_fields must follow add_locale in the global processors:\n%s", tail)
	}
	// uncommented, the processors list is valid YAML and add_fields comes after add_locale
	var lines []string
	for _, l := range strings.Split(tail, "\n") {
		if strings.HasPrefix(l, "  #   ") || strings.HasPrefix(l, "  # - add_fields") {
			l = "  " + strings.TrimPrefix(l, "  # ")
		} else if strings.HasPrefix(l, "  # ") {
			l = ""
		}
		lines = append(lines, l)
	}
	var doc struct {
		Processors []map[string]any `yaml:"processors"`
	}
	if err := yaml.Unmarshal([]byte(strings.Join(lines, "\n")), &doc); err != nil {
		t.Fatalf("uncommented processors are not valid YAML: %v", err)
	}
	names := []string{}
	for _, p := range doc.Processors {
		for k := range p {
			names = append(names, k)
		}
	}
	if strings.Join(names, ",") != "add_host_metadata,add_locale,add_fields" {
		t.Errorf("processor order = %v", names)
	}
}
