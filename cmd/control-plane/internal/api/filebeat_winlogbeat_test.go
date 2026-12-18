// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWinlogbeatYMLIsValidAndMatchesTheFilebeatOutput(t *testing.T) {
	auth := filebeatKafkaAuth{Username: "qs-filebeat", Password: "secret", Mechanism: "SCRAM-SHA-512"}
	for _, tls := range []bool{false, true} {
		y := generateWinlogbeatYML([]string{"10.0.0.5:9092", "10.0.0.6:9092"}, auth, tls)
		var doc struct {
			Logs []struct {
				Name     string   `yaml:"name"`
				EventID  any      `yaml:"event_id"`
				Provider []string `yaml:"provider"`
			} `yaml:"winlogbeat.event_logs"`
			Out map[string]any `yaml:"output.kafka"`
		}
		if err := yaml.Unmarshal([]byte(y), &doc); err != nil {
			t.Fatalf("tls=%v invalid YAML: %v\n%s", tls, err, y)
		}
		if len(doc.Logs) != 1 || doc.Logs[0].Name != "Application" || doc.Logs[0].Provider[0] != "MSSQLSERVER" || doc.Logs[0].EventID != 33205 {
			t.Fatalf("event log block: %+v", doc.Logs)
		}
		if doc.Out["topic"] != filebeatTopic || doc.Out["username"] != "qs-filebeat" || doc.Out["password"] != filebeatPasswordPlaceholder || doc.Out["sasl.mechanism"] != "SCRAM-SHA-512" || doc.Out["required_acks"] != -1 {
			t.Fatalf("kafka output: %+v", doc.Out)
		}
		if hs, _ := doc.Out["hosts"].([]any); len(hs) != 2 {
			t.Fatalf("hosts: %+v", doc.Out["hosts"])
		}
		if tls != (doc.Out["ssl.enabled"] == true) || (tls && !strings.Contains(y, winCAPath)) {
			t.Fatalf("tls=%v: %v", tls, doc.Out)
		}
		if strings.Contains(y, "secret") || strings.Contains(y, "/etc/filebeat") {
			t.Fatal("password or Linux path leaked into the Windows file")
		}
		// the real password replaces the placeholder only in the quoted password line (reveal path)
		if got := fillFilebeatPassword(y, `p"w`); !strings.Contains(got, `password: "p\"w"`) {
			t.Fatalf("fill: %s", got)
		}
	}
	// without Kafka authentication: no credentials lines
	if y := generateWinlogbeatYML([]string{"h:9092"}, filebeatKafkaAuth{}, false); strings.Contains(y, "username") || strings.Contains(y, "password") {
		t.Fatal("no-auth config must not carry credentials")
	}
}

func TestFilebeatWindowsNote(t *testing.T) {
	n := filebeatWindowsNote(true)
	for _, want := range []string{`C:\ProgramData\QubeSight\mssql-audit.jsonl`, `Program Files\Elastic\Filebeat\filebeat.yml`, "mssql-audit-export", "ndjson", "ssl.certificate_authorities", filebeatCloseInactive} {
		if !strings.Contains(n, want) {
			t.Errorf("note lacks %q", want)
		}
	}
	if strings.Contains(filebeatWindowsNote(false), "ssl.certificate_authorities") {
		t.Error("TLS line without TLS")
	}
}

// The tested Winlogbeat configuration of the real Windows rig (2.0.115, Always On lab) and the generated file must describe the same
// event log block, Kafka output (apart from the hosts), queue and processors.
func TestWinlogbeatYMLMatchesTheTestedTemplate(t *testing.T) {
	raw, err := os.ReadFile("../worker/testdata/mssql/winlogbeat.yml.template")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := yaml.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	gen := generateWinlogbeatYML([]string{"<qubesight-kafka-host>:9092"}, filebeatKafkaAuth{Username: "qs-filebeat", Mechanism: "SCRAM-SHA-256"}, false)
	var got map[string]any
	if err := yaml.Unmarshal([]byte(gen), &got); err != nil {
		t.Fatal(err)
	}
	for _, m := range []map[string]any{got, want} { // the placeholder text of the password differs by design
		m["output.kafka"].(map[string]any)["password"] = ""
	}
	for _, k := range []string{"winlogbeat.event_logs", "output.kafka", "queue.mem", "processors"} {
		if !reflect.DeepEqual(got[k], want[k]) {
			t.Errorf("%s differs:\n generated %v\n tested    %v", k, got[k], want[k])
		}
	}
	if len(got) != len(want) {
		t.Errorf("top-level keys: generated %d, tested %d", len(got), len(want))
	}
}
