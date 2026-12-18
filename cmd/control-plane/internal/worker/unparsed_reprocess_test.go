// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// The QSRQ pattern of Vector source_gate (the same as vector.yaml.tmpl; RE2-compatible): the prefix the control plane produces must match this pattern exactly.
var vectorRqRe = regexp.MustCompile(`(?s)^QSRQ:(?P<id>[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}):(?P<ms>[0-9]{1,15}):(?P<src>[A-Za-z0-9_=-]{0,400}) (?P<rest>.*)$`)

func TestReprocessPrefixMatchesTheVectorGateAndRoundTrips(t *testing.T) {
	first := time.Date(2025, 11, 18, 7, 30, 0, 123e6, time.UTC)
	for _, src := range []string{"syslog:192.0.2.128", "", "cloudwatch", "syslog:" + strings.Repeat("ş", 400)} {
		line := EncodeReprocessPrefix("3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b", first, src) + "<134>1 - app x - - - seq=5"
		m := vectorRqRe.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("Vector deseni öneki tanımadı (kaynak %d bayt): %.120s", len(src), line)
		}
		if m[1] != "3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b" || m[2] != "1763451000123" || m[4] != "<134>1 - app x - - - seq=5" {
			t.Fatalf("önek alanları: %q", m[1:])
		}
		ev := `{"qs_via":"internal","qs_rq_id":"` + m[1] + `","qs_rq_ms":"` + m[2] + `","qs_rq_src":"` + m[3] + `"}`
		mk, ok := decodeRqMark([]byte(ev))
		if !ok || mk.Ms != first.UnixMilli() {
			t.Fatalf("işaret okunamadı: %+v %v", mk, ok)
		}
		if want := truncateStr(src, 290); mk.Src != want {
			t.Fatalf("kaynak geri gelmedi: %q != %q", mk.Src, want)
		}
	}
}

func TestReprocessMarkIsOnlyTrustedFromTheInternalPath(t *testing.T) {
	for name, ev := range map[string]string{
		"dış giriş":         `{"qs_via":"socket","qs_rq_id":"3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b","qs_rq_ms":"1"}`,
		"TLS giriş":         `{"qs_via":"tls","qs_rq_id":"3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b"}`,
		"geçersiz kimlik":   `{"qs_via":"internal","qs_rq_id":"x' OR 1=1"}`,
		"kimlik yok":        `{"qs_via":"internal","qs_rq_ms":"5"}`,
		"JSON değil":        `qs_rq_id`,
		"yalnız LEEF olayı": `{"db_user":"u","qs_via":"internal"}`,
	} {
		if mk, ok := decodeRqMark([]byte(ev)); ok || mk.ok() {
			t.Errorf("%s: işaret güvenilmemeli: %+v", name, mk)
		}
	}
}

// The event identity derives from the queue identity: if the same queue row is sent twice the same identity (no duplicate event), two separate queue rows with the same text and the same time
// get separate identities (one does not delete the other in ReplacingMergeTree).
func TestReprocessedEventIDFollowsTheQueueID(t *testing.T) {
	mk := func(id string) RawLog {
		return RawLog{SqlTimestamp: "2025-11-18 07:30:00.123", Time: "2025-11-18 07:30:00.123", LogSource: "Guardium", RawPayload: "<134>1 - app x - - - seq=5",
			IsParsed: true, rq: rqMark{ID: id, Ms: 1763451000123}}
	}
	eid := func(r RawLog) string {
		env, err := RawLogToEnvelope(&r)
		if err != nil {
			t.Fatal(err)
		}
		if env.EventID == "" {
			t.Fatal("olay kimliği boş")
		}
		return env.EventID
	}
	a1, a2, b := eid(mk("3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b")), eid(mk("3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b")), eid(mk("9a1b3f2a-0b7d-4e21-9a3c-5d6e7f809a1b"))
	if a1 != a2 {
		t.Fatalf("aynı kuyruk satırı aynı olay kimliğini almalı: %s %s", a1, a2)
	}
	if a1 == b {
		t.Fatal("ayrı kuyruk satırları ayrı olay kimliği almalı")
	}
	if eid(mk("")) == a1 {
		t.Fatal("canlı satırın kimliği yeniden işleme kimliğiyle karışmamalı")
	}
}

func TestRequeuedLineKeepsItsFirstArrivalAndSource(t *testing.T) {
	r := RawLog{LogSource: "syslog:10.89.0.5", rq: rqMark{ID: "3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b", Ms: 1763451000123, Src: "syslog:192.0.2.128"}}
	at, src := quarantineTimeAndSource(&r)
	if at.UnixMilli() != 1763451000123 || src != "syslog:192.0.2.128" {
		t.Fatalf("ilk geliş/kaynak korunmalı: %v %s", at, src)
	}
	live := RawLog{LogSource: "syslog:192.0.2.8"}
	at, src = quarantineTimeAndSource(&live)
	if time.Since(at) > time.Minute || src != "syslog:192.0.2.8" {
		t.Fatalf("canlı satır şimdiki an ve kendi kaynağıyla yazılmalı: %v %s", at, src)
	}
	ids := reprocessedQueueIDs([]RawLog{r, live, r, {rq: rqMark{ID: "9a1b3f2a-0b7d-4e21-9a3c-5d6e7f809a1b"}}})
	if strings.Join(ids, ",") != "3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b,9a1b3f2a-0b7d-4e21-9a3c-5d6e7f809a1b" {
		t.Fatalf("silinecek kimlikler tekil olmalı: %v", ids)
	}
}
