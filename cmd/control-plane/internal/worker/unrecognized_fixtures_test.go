// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/segmentio/kafka-go"
)

// Real lines that sat in a lab's Unrecognised queue (hosts, addresses and client names scrubbed), with what the built-in recognisers must do with each.
// want: "event" (stored, fields checked), "drop:<id>" (counted, not stored), "unrec" (stays in the queue: not a supported line or deliberately malformed).
type queueFixture struct {
	Name       string `json:"name"`
	Via        string `json:"via"` // syslog | filebeat
	Host       string `json:"host"`
	Line       string `json:"line"`
	QueueCount int    `json:"queue_count"`
	Want       string `json:"want"`
	Engine     string `json:"engine,omitempty"`
	User       string `json:"user,omitempty"`
	DB         string `json:"db,omitempty"`
	Verb       string `json:"verb,omitempty"`
	Type       string `json:"type,omitempty"` // request_type (SESSION_CONNECT for a logon / failed logon)
	OK         string `json:"ok,omitempty"`   // succeeded: TRUE | FALSE
	Time       string `json:"time,omitempty"`
	Info       string `json:"info,omitempty"` // substring of additional_info
	Note       string `json:"note,omitempty"`
}

func loadQueueFixtures(t *testing.T) []queueFixture {
	t.Helper()
	f, err := os.Open("testdata/unrecognized/queue-lines.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []queueFixture
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var q queueFixture
		if err := json.Unmarshal(sc.Bytes(), &q); err != nil {
			t.Fatal(err)
		}
		out = append(out, q)
	}
	return out
}

// runQueueLine feeds one line through the same entry points production uses (syslog: the worker's unparsed-record branch; Filebeat: the envelope decoder).
func runQueueLine(t *testing.T, w *IngestionWorker, q queueFixture) (RawLog, string) {
	t.Helper()
	switch {
	case q.Via == "filebeat":
		env := dxEnvelope(t, q.Line)
		var m map[string]any
		_ = json.Unmarshal(env, &m)
		m["host"] = map[string]any{"name": q.Host, "ip": []string{"192.0.2.10"}}
		env, _ = json.Marshal(m)
		return dxFilebeat(t, env)
	case strings.HasPrefix(q.Line, "{"): // a record Vector wrapped itself: the queue row is the whole Kafka value
		takeDrops()
		batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(q.Line), Offset: 5})
		return batch[0], dxClaim(batch[0], takeDrops())
	}
	return dxSyslog(t, w, q.Line)
}

func TestQueueFixtures(t *testing.T) {
	oracleReset(t)
	w := &IngestionWorker{filebeatEnabled: true}
	dump := os.Getenv("QUEUE_FIXTURE_DUMP") != ""
	for _, q := range loadQueueFixtures(t) {
		r, claim := runQueueLine(t, w, q)
		got := "unrec"
		switch {
		case r.Ignored:
			got = "drop"
		case r.IsParsed:
			got = "event"
		}
		if dump {
			b, _ := json.Marshal(map[string]string{"name": q.Name, "got": got, "claim": claim, "engine": r.ServerType, "user": r.DbUser, "db": r.DbName, "verb": r.Verb, "type": r.RequestType, "ok": r.Succeeded, "time": r.SqlTimestamp, "info": r.AdditionalInfo})
			os.Stdout.Write(append(b, '\n'))
			continue
		}
		t.Run(q.Name, func(t *testing.T) {
			switch {
			case q.Want == "event":
				if got != "event" {
					t.Fatalf("want a stored event, got %s (%s)", got, claim)
				}
				if q.Engine != "" && r.ServerType != q.Engine {
					t.Errorf("engine %q, want %q", r.ServerType, q.Engine)
				}
				if q.User != "" && r.DbUser != q.User {
					t.Errorf("user %q, want %q", r.DbUser, q.User)
				}
				if q.DB != "" && r.DbName != q.DB {
					t.Errorf("db %q, want %q", r.DbName, q.DB)
				}
				if q.Verb != "" && r.Verb != q.Verb {
					t.Errorf("verb %q, want %q", r.Verb, q.Verb)
				}
				if q.Type != "" && r.RequestType != q.Type {
					t.Errorf("request type %q, want %q", r.RequestType, q.Type)
				}
				if q.OK != "" && !strings.EqualFold(r.Succeeded, q.OK) {
					t.Errorf("succeeded %q, want %q", r.Succeeded, q.OK)
				}
				if q.Info != "" && !strings.Contains(r.AdditionalInfo, q.Info) {
					t.Errorf("additional_info %q lacks %q", r.AdditionalInfo, q.Info)
				}
				if q.Time != "" && r.SqlTimestamp != q.Time {
					t.Errorf("event time %q, want %q", r.SqlTimestamp, q.Time)
				}
			case strings.HasPrefix(q.Want, "drop:"):
				if got != "drop" || !strings.HasSuffix(claim, strings.TrimPrefix(q.Want, "drop:")) {
					t.Fatalf("want %s, got %s (%s)", q.Want, got, claim)
				}
			case q.Want == "unrec":
				if got != "unrec" {
					t.Fatalf("must stay unrecognised, got %s (%s)", got, claim)
				}
			default:
				t.Fatalf("fixture %s has no want", q.Name)
			}
		})
	}
}

// Strictness of the 2.0.116 changes: a line of another engine or a damaged record must stay in the queue.
func TestQueueFixturesNegatives(t *testing.T) {
	oracleReset(t)
	w := &IngestionWorker{filebeatEnabled: true}
	for name, q := range map[string]queueFixture{
		"unified-tag-truncated-value": {Via: "syslog", Line: `<134>1 2026-11-27T07:34:51.721113+00:00 db2.example.com Oracle - - -  Unified Audit[1288]: LENGTH: "70" SESSIONID:[5] "70033" ENTRYID:[1] "4" USERID:[3] "AP`},
		"unified-tag-unknown-key":     {Via: "syslog", Line: `<134>1 2026-11-27T07:34:51.721113+00:00 db2.example.com Oracle - - -  Unified Audit[1288]: LENGTH: "79" SESSIONID:[5] "70033" ENTRYID:[1] "4" USERID:[3] "APP" ACTION:[1] "2" RETURNCODE:[1] "0" EXTRA:[1] "x"`},
		"unified-tag-no-action":       {Via: "syslog", Line: `<134>1 2026-11-27T07:34:51.721113+00:00 db2.example.com Oracle - - -  Unified Audit[1288]: LENGTH: "52" SESSIONID:[5] "70033" ENTRYID:[1] "4" USERID:[3] "APP"`},
		"pg-leading-space-other-line": {Via: "syslog", Line: `<134>1 2026-11-27T00:34:46+03:00 db4.example.com myapp 1 - -  Accepted publickey for root from 192.0.2.1 port 22`},
		"pg-leading-space-bad-prefix": {Via: "syslog", Line: `<134>1 2026-11-27T00:34:46+03:00 db4.example.com postgres 1 - -  22:34:46 CET:192.0.2.5(51234):qs_app@wldb:[4242]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`},
		"filebeat-unified-tag-text":   {Via: "filebeat", Host: "db2.example.com", Line: `Unified Audit[1]: hello world`},
	} {
		t.Run(name, func(t *testing.T) {
			r, claim := runQueueLine(t, w, q)
			if r.Ignored || r.IsParsed {
				t.Fatalf("must stay unrecognised, got ignored=%v parsed=%v (%s)", r.Ignored, r.IsParsed, claim)
			}
		})
	}
	// An empty record is dropped only when it carries no text at all; a record with any payload is not.
	for name, payload := range map[string]string{"text": `hello`, "space-then-text": `  x`} {
		t.Run("empty-record-not-for-"+name, func(t *testing.T) {
			r, claim := runQueueLine(t, w, queueFixture{Via: "syslog", Line: payload})
			if r.Ignored || r.IsParsed {
				t.Fatalf("payload %q must stay unrecognised (%s)", payload, claim)
			}
		})
	}
	// whitespace-only text is empty too (counted, not stored)
	b, _ := json.Marshal(map[string]any{"host": "192.0.2.32", "is_parsed": false, "db_user": "unknown", "raw_payload": "  \r\n"})
	takeDrops()
	batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: b, Offset: 5})
	drops := takeDrops()
	if len(batch) != 1 || !batch[0].Ignored || !dropsHave(drops, emptyRecordDrop, 1) {
		t.Fatalf("whitespace-only record: batch=%+v drops=%v", batch, drops)
	}
}

func dropsHave(d map[dropKey]int64, rule string, n int64) bool {
	var total int64
	for k, v := range d {
		if k.Kind == DropKindBuiltin && k.Rule == rule {
			total += v
		}
	}
	return total == n
}
