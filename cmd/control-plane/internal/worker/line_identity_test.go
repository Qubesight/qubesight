// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"testing"

	"github.com/segmentio/kafka-go"
)

// Vector gives a line that has no time of its own the identity "vl:<uuid>" (parse_raw: .sequence_or_offset). Two lines arriving at the same time with identical content (only the extra field
// differs) must be two separate events; redelivery of the same line (Vector disk buffer / Kafka) must remain one event. Lines with a source time
// arrive without an identity and continue to be deduplicated by content (Guardium live <-> archive restore matching). 2.0.105 lab probe: 2431 lines -> 488 events.
func TestVectorLineIDSeparatesSameInstantLines(t *testing.T) {
	w := &IngestionWorker{isolated: true}
	vec := func(seq, lineID string) kafka.Message {
		body := `{"is_parsed":true,"event_time":"2026-11-20 07:43:42.123","sql_timestamp":"2026-11-20 07:43:42.123","db_user":"u1",` +
			`"server_hostname":"qs105probe","log_source":"QSRQ106 (key=value)","extra_fields":"{\"seq\":\"` + seq + `\"}"`
		if lineID != "" {
			body += `,"sequence_or_offset":"` + lineID + `"`
		}
		return kafka.Message{Topic: "raw-db-logs", Partition: 0, Offset: 1, Value: []byte(body + `}`)}
	}
	eventID := func(m kafka.Message) string {
		t.Helper()
		b := w.appendDecoded(nil, m)
		if len(b) != 1 || !b[0].IsParsed {
			t.Fatalf("olay çözülemedi: %+v", b)
		}
		env, err := RawLogToEnvelope(&b[0])
		if err != nil {
			t.Fatal(err)
		}
		return env.EventID
	}

	a := eventID(vec("1", "vl:6f1c2a50-0f4e-4d7a-9a51-1b2c3d4e5f60"))
	b := eventID(vec("2", "vl:0a9b8c7d-6e5f-4a3b-8c2d-1e0f9a8b7c6d"))
	if a == b {
		t.Fatal("aynı anda gelen iki ayrı satır aynı olay kimliğini aldı (tek olaya inerdi)")
	}
	if again := eventID(vec("1", "vl:6f1c2a50-0f4e-4d7a-9a51-1b2c3d4e5f60")); again != a {
		t.Fatal("aynı satırın yeniden teslimi farklı kimlik aldı (çift yazılırdı)")
	}
	// Lines without an identity (with a source time) are deduplicated by content: behaviour unchanged.
	if eventID(vec("1", "")) != eventID(vec("2", "")) {
		t.Fatal("kaynak zamanlı, içeriği aynı satırlar artık içerikten tekilleşmiyor (Guardium arşiv eşleşmesi bozulur)")
	}
}
