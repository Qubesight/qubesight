// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/ingestallow"
)

// The reprocess endpoint does not delete the line itself: the queue line goes to Vector with the internal forwarding marker and the QSRQ prefix (queue id, first arrival ms, source);
// when the worker writes an event/quarantine it deletes the old id. This test imitates the worker (line A was written as an event -> deleted; line B was still not recognised -> comes back
// with a new id and the first-arrival time, the old one is deleted) and checks the written/remaining/pending counts of the response, the count_only count and the rejection of a concurrent request.
func TestReprocessSendsQueueLinesWithTheirIdentityAndReportsTheOutcome(t *testing.T) {
	pm, repo := pipelineTestManager(t)
	ctx := context.Background()
	dbx, err := pm.db()
	if err != nil {
		t.Fatal(err)
	}
	token, err := ingestallow.EnsureInternalToken(ctx, dbx)
	if err != nil || !ingestallow.ValidToken(token) {
		t.Fatalf("iç iletim belirteci: %q %v", token, err)
	}
	first := time.Date(2025, 11, 18, 7, 30, 0, 123e6, time.UTC)
	for _, p := range []string{"acmeaudit user=a seq=1", "acmeaudit user=b broken", "other line"} {
		if err := repo.Conn.Exec(ctx, "INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (fromUnixTimestamp64Milli(?), 'syslog:192.0.2.128', ?)", first.UnixMilli(), p); err != nil {
			t.Fatal(err)
		}
	}
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		pm.ReprocessHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/policies/reprocess", strings.NewReader(body)))
		return rec
	}

	rec := post(`{"pattern":"^acmeaudit ","policy_type":"PARSER_RULE","count_only":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"matched":2`) {
		t.Fatalf("count_only: %d %s", rec.Code, rec.Body.String())
	}

	// Fake Vector + worker.
	lineRe := regexp.MustCompile(`^QSINT:` + token + ` QSRQ:([0-9a-f-]{36}):([0-9]+):([A-Za-z0-9_-]*) (.*)$`)
	var mu sync.Mutex
	var got []string
	oldSender, oldWait, oldReady := reprocessSender, reprocessWait, reprocessVectorReady
	t.Cleanup(func() { reprocessSender, reprocessWait, reprocessVectorReady = oldSender, oldWait, oldReady })
	reprocessVectorReady = func() error { return nil }
	reprocessWait = 30 * time.Second
	reprocessSender = func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			sc := bufio.NewScanner(server)
			for sc.Scan() {
				mu.Lock()
				got = append(got, sc.Text())
				mu.Unlock()
				m := lineRe.FindStringSubmatch(sc.Text())
				if m == nil {
					continue
				}
				if strings.Contains(m[4], "broken") {
					ms, _ := strconv.ParseInt(m[2], 10, 64)
					if err := repo.Conn.Exec(ctx, "INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (fromUnixTimestamp64Milli(?), 'syslog:192.0.2.128', ?)", ms, m[4]); err != nil {
						t.Errorf("sahte işçi kuyruğa geri yazamadı: %v", err)
					}
				}
				_ = repo.Conn.Exec(ctx, "ALTER TABLE unparsed_logs_queue DELETE WHERE CAST(log_id AS String) = ? SETTINGS mutations_sync = 1", m[1])
			}
		}()
		return client, nil
	}

	rec = post(`{"pattern":"^acmeaudit ","policy_type":"PARSER_RULE"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("yeniden işleme: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct{ Reprocessed, Written, Remaining, Pending int }
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Reprocessed != 2 || resp.Written != 1 || resp.Remaining != 1 || resp.Pending != 0 {
		t.Fatalf("sonuç: %+v (%s)", resp, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("yalnız desene uyan 2 satır gönderilmeli: %q", got)
	}
	for _, l := range got {
		m := lineRe.FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("satır iç iletim + QSRQ biçiminde değil: %q", l)
		}
		if m[2] != "1763451000123" {
			t.Errorf("ilk geliş ms taşınmalı: %s", m[2])
		}
		if src, _ := base64.RawURLEncoding.DecodeString(m[3]); string(src) != "syslog:192.0.2.128" {
			t.Errorf("kaynak taşınmalı: %q", src)
		}
	}
	var other uint64
	if err := repo.Conn.QueryRow(ctx, "SELECT count() FROM unparsed_logs_queue WHERE raw_payload = 'other line'").Scan(&other); err != nil || other != 1 {
		t.Fatalf("desene uymayan satıra dokunulmamalı: %d %v", other, err)
	}

	// A concurrent second request is rejected (the same lines are not sent twice).
	reprocessMu.Lock()
	rec = post(`{"pattern":"^acmeaudit ","policy_type":"PARSER_RULE"}`)
	reprocessMu.Unlock()
	if rec.Code != http.StatusConflict {
		t.Fatalf("eşzamanlı istek 409 almalı: %d", rec.Code)
	}
}

// If the worker never processes (Vector/worker stopped) the lines stay in the queue and are reported as "pending"; the endpoint deletes no line.
func TestReprocessNeverDeletesWhenTheWorkerDoesNotProcess(t *testing.T) {
	pm, repo := pipelineTestManager(t)
	ctx := context.Background()
	dbx, _ := pm.db()
	if _, err := ingestallow.EnsureInternalToken(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	if err := repo.Conn.Exec(ctx, "INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (now64(3), 's', 'acmeaudit user=c')"); err != nil {
		t.Fatal(err)
	}
	oldSender, oldWait, oldReady := reprocessSender, reprocessWait, reprocessVectorReady
	t.Cleanup(func() { reprocessSender, reprocessWait, reprocessVectorReady = oldSender, oldWait, oldReady })
	reprocessVectorReady = func() error { return nil }
	reprocessWait = 3 * time.Second
	reprocessSender = func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() { _, _ = bufio.NewReader(server).ReadString(0) }()
		return client, nil
	}
	rec := httptest.NewRecorder()
	pm.ReprocessHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/policies/reprocess", strings.NewReader(`{"pattern":"^acmeaudit ","policy_type":"PARSER_RULE"}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pending":1`) || !strings.Contains(rec.Body.String(), `"written":0`) {
		t.Fatalf("işlenmeyen satır pending olmalı: %d %s", rec.Code, rec.Body.String())
	}
	if n := countOf(t, repo, "unparsed_logs_queue"); n != 1 {
		t.Fatalf("satır kuyrukta kalmalı: %d", n)
	}
}

// If the Vector configuration does not carry the current template (right after an upgrade) no line is sent: 503, the lines stay in the queue.
func TestReprocessRefusesWhileVectorRunsAnOlderTemplate(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/vector.yaml"
	t.Setenv("VECTOR_CONFIG_PATH", path)
	if err := reprocessVectorReady(); err == nil {
		t.Fatal("yapılandırma yokken gönderilmemeli")
	}
	if err := os.WriteFile(path, []byte(vectorMarkerPrefix+"off p=1 t=00000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := reprocessVectorReady(); err == nil || !strings.Contains(err.Error(), "güncellenmedi") {
		t.Fatalf("eski şablonda gönderilmemeli: %v", err)
	}
	if err := os.WriteFile(path, []byte(vectorMarkerPrefix+"off p=1 t="+vectorTemplateDigest+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := reprocessVectorReady(); err != nil {
		t.Fatalf("güncel şablonda gönderilmeli: %v", err)
	}
}
