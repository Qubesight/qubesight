// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/ingestallow"
)

// "Re-check with built-in parsers": rows that now parse or are counted noise are re-sent (stable id path), rows still unrecognised and rows that cannot be
// judged (a file line without its time zone) are not; a second run finds nothing left to send.
func TestUnparsedReevaluateSendsOnlyWhatTheBuiltInsNowRecognise(t *testing.T) {
	pm, repo := pipelineTestManager(t)
	ctx := context.Background()
	dbx, err := pm.db()
	if err != nil {
		t.Fatal(err)
	}
	token, err := ingestallow.EnsureInternalToken(ctx, dbx)
	if err != nil || !ingestallow.ValidToken(token) {
		t.Fatalf("token: %q %v", token, err)
	}
	first := time.Date(2026, 11, 27, 7, 30, 0, 0, time.UTC)
	rows := []struct{ src, line string }{
		{"syslog:192.0.2.32", "<134>1 2026-11-27T00:34:46.431823+03:00 db4.example.com postgres 4242 - -  2026-11-26 22:34:00 CET:192.0.2.5(51234):qs_app@wldb:[4242]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>"},
		{"syslog:192.0.2.32", "<38>1 2026-11-27T10:02:28+03:00 app1.example.com sshd 812 - -  Accepted publickey for root from 192.0.2.1 port 22"},
		{"syslog:192.0.2.31", "<134>Nov 23 19:01:34 app1.example.com appaudit: user=jdoe1 ip=198.51.100.7 action=select sql=\"SELECT 1\""},
		{"filebeat:db6.example.com", "20261127 12:46:09,db6.example.com,app,10.99.0.5,77,1,QUERY,db1,'SELECT ''X''',0"},
	}
	for _, r := range rows {
		if err := repo.Conn.Exec(ctx, "INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (fromUnixTimestamp64Milli(?), ?, ?)", first.UnixMilli(), r.src, r.line); err != nil {
			t.Fatal(err)
		}
	}
	lineRe := regexp.MustCompile(`^QSINT:` + token + ` QSRQ:([0-9a-f-]{36}):([0-9]+):([A-Za-z0-9_-]*) (.*)$`)
	var mu sync.Mutex
	var sent []string
	oldSender, oldWait, oldReady := reprocessSender, reprocessWait, reprocessVectorReady
	t.Cleanup(func() { reprocessSender, reprocessWait, reprocessVectorReady = oldSender, oldWait, oldReady })
	reprocessVectorReady = func() error { return nil }
	reprocessWait = 30 * time.Second
	reprocessSender = func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			sc := bufio.NewScanner(server)
			for sc.Scan() {
				m := lineRe.FindStringSubmatch(sc.Text())
				if m == nil {
					continue
				}
				mu.Lock()
				sent = append(sent, m[4])
				mu.Unlock()
				// the fake worker stores the event / counts the drop and then deletes the queue row
				_ = repo.Conn.Exec(ctx, "ALTER TABLE unparsed_logs_queue DELETE WHERE CAST(log_id AS String) = ? SETTINGS mutations_sync = 1", m[1])
			}
		}()
		return client, nil
	}
	run := func() reevalStatus {
		rec := httptest.NewRecorder()
		pm.UnparsedReevaluateHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/unparsed/reevaluate", nil))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
		}
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			if s := reevalSnapshot(); s.State != "running" {
				return s
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("run did not finish")
		return reevalStatus{}
	}
	s := run()
	if s.State != "done" || s.Parsed != 1 || s.Dropped != 1 || s.DroppedBy["host_system_log"] != 1 || s.Skipped != 1 || s.Unrecognised != 1 || s.Sent != 2 || s.InFlight != 0 {
		t.Fatalf("first run: %+v", s)
	}
	mu.Lock()
	n := len(sent)
	mu.Unlock()
	if n != 2 {
		t.Fatalf("exactly the parsed and the dropped row are re-sent, got %d: %v", n, sent)
	}
	for _, l := range sent {
		if strings.Contains(l, "appaudit") || strings.Contains(l, "QUERY") {
			t.Errorf("a row that is still unrecognised or cannot be judged was re-sent: %s", l)
		}
	}
	// idempotent: the queue now holds only the unrecognised and the skipped row; nothing is sent again
	s = run()
	if s.Parsed != 0 || s.Dropped != 0 || s.Sent != 0 || s.Skipped != 1 || s.Unrecognised != 1 {
		t.Fatalf("second run: %+v", s)
	}
	var left uint64
	if err := repo.Conn.QueryRow(ctx, "SELECT count() FROM unparsed_logs_queue").Scan(&left); err != nil || left != 2 {
		t.Fatalf("queue rows left: %d %v", left, err)
	}
	// GET returns the last result
	rec := httptest.NewRecorder()
	pm.UnparsedReevaluateHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/unparsed/reevaluate", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"done"`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body.String())
	}
}
