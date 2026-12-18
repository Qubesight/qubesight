// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Binary payload quarantine (like a message arriving as Avro on Event Hubs): PostgreSQL text columns do not accept NUL bytes and invalid UTF-8.
// This error happened once: when the record was rejected with 500 the consumer retried the same batch forever and blocked all events from that source.

func TestPgText(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"düz metin olduğu gibi", "SELECT 1", "SELECT 1"},
		{"geçerli Unicode olduğu gibi", "müşteri şifre İstanbul 日本語 🙂", "müşteri şifre İstanbul 日本語 🙂"},
		{"yedek karakter (U+FFFD) geçerli sayılır", "a�b", "a�b"},
		{"NUL görünür kaçışa", "a\x00b", `a\x00b`},
		{"geçersiz bayt görünür kaçışa", "a\xffb\xfe", `a\xffb\xfe`},
		{"yarım çok baytlı karakter", "ok\xc3", `ok\xc3`},
		{"boş", "", ""},
	}
	for _, c := range cases {
		if got := pgText(c.in); got != c.want {
			t.Errorf("%s: pgText(%q) = %q, beklenen %q", c.name, c.in, got, c.want)
		}
	}
}

func TestSaveQuarantineAcceptsBinaryPayloads(t *testing.T) {
	repo := NewPostgresRepository(testutil.Postgres(t))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	avro := "Obj\x01\x04\x16avro.schema\x02{\"type\":\"record\"}\x00binary-avro-container\xff\xfe"
	cases := []struct {
		name, payload, errDetail, wantPayload, wantErr string
	}{
		{"avro gövdesi (NUL + geçersiz UTF-8)", avro, "JSON değil", `Obj` + "\x01\x04\x16" + `avro.schema` + "\x02" + `{"type":"record"}\x00binary-avro-container\xff\xfe`, "JSON değil"},
		{"hata metninde NUL", "plain line", "geçersiz karakter \x00 satırda", "plain line", `geçersiz karakter \x00 satırda`},
		{"geçerli Türkçe metin değişmez", "SELECT 'müşteri' FROM çalışan", "ayrıştırılamadı", "SELECT 'müşteri' FROM çalışan", "ayrıştırılamadı"},
	}
	for _, c := range cases {
		q := NewQuarantinedEvent(SourceTypeEventHub, "11111111-2222-3333-4444-555555555555", c.payload, c.errDetail)
		if err := repo.SaveQuarantine(ctx, q); err != nil {
			t.Fatalf("%s: karantina kaydı reddedildi (tüketici sonsuz yeniden denemeye girerdi): %v", c.name, err)
		}
		got, err := repo.GetQuarantine(ctx, q.ID)
		if err != nil {
			t.Fatalf("%s: okunamadı: %v", c.name, err)
		}
		if got.RawPayload != c.wantPayload {
			t.Errorf("%s: raw_payload %q, beklenen %q", c.name, got.RawPayload, c.wantPayload)
		}
		if got.ErrorDetail != c.wantErr {
			t.Errorf("%s: error_detail %q, beklenen %q", c.name, got.ErrorDetail, c.wantErr)
		}
		// The digest belongs to the original bytes: it is computed from the raw payload, not from the escaped view (for forensic verification).
		sum := sha256.Sum256([]byte(c.payload))
		if got.RawHash != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: raw_hash özgün baytların özeti olmalı", c.name)
		}
	}
}

// The worker sends the quarantine record to the control plane as JSON: NUL goes as \u0000 and becomes NUL again on the server.
// The end-to-end path (HTTP client -> API handler -> PostgreSQL) is the path the real error went through.
func TestQuarantineBinaryPayloadSurvivesJSONRoundTrip(t *testing.T) {
	repo := NewPostgresRepository(testutil.Postgres(t))
	q := NewQuarantinedEvent(SourceTypeEventHub, "abc", "Obj\x01\x04avro\x00binary", "json değil")
	b, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `\u0000`) {
		t.Fatalf("JSON NUL'u \\u0000 olarak taşımalı: %s", b)
	}
	var decoded QuarantinedEvent
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if !strings.ContainsRune(decoded.RawPayload, 0) {
		t.Fatal("sunucu tarafında NUL yeniden oluşmalı (hatanın kaynağı)")
	}
	if err := repo.SaveQuarantine(context.Background(), &decoded); err != nil {
		t.Fatalf("karantina kaydı reddedildi: %v", err)
	}
}
