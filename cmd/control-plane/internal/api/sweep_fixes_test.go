// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Automatic restore trigger: a corrupt body does not count as "all environments", it gets 400 and starts nothing.
func TestRestoreAutoTriggerRejectsAMalformedBody(t *testing.T) {
	gm := &GuardiumManager{}
	for _, body := range []string{`{"env_id":5}`, `{"env_id":"e1"`, `[]`} {
		w := httptest.NewRecorder()
		gm.RestoreAutoTriggerHandler(w, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/auto/trigger", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: 400 beklenirdi: %d %s", body, w.Code, w.Body.String())
		}
	}
}

// If the pending archive list cannot be read an error is returned (the scheduler does not close the day as "no new file"). Negative control: an empty list when the table exists.
func TestPendingRestoreFilesReportsReadErrors(t *testing.T) {
	conn := testutil.ClickHouse(t)
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	ctx := context.Background()
	if _, err := gm.pendingRestoreFiles(ctx, "env-1"); err == nil {
		t.Fatal("okunamayan liste hata vermeli")
	}
	if err := conn.Exec(ctx, `CREATE TABLE guardium_restore_files (env_id String, file_name String, status String, data_date Date) ENGINE = ReplacingMergeTree ORDER BY (env_id, file_name)`); err != nil {
		t.Fatal(err)
	}
	if got, err := gm.pendingRestoreFiles(ctx, "env-1"); err != nil || len(got) != 0 {
		t.Fatalf("negatif kontrol: %v %v", got, err)
	}
}

// The read errors of the dashboard sections are collected and the payload is marked "incomplete" (the handler does not write an incomplete payload to the cache).
func TestDashParMarksPartialPayloads(t *testing.T) {
	var p dashPar
	if got := p.mark(map[string]interface{}{}); got["partial"] != nil {
		t.Fatalf("hatasız yük eksik işaretlenmemeli: %v", got)
	}
	p.note("x", nil)
	p.note("günlük hacim", errors.New("MEMORY_LIMIT_EXCEEDED"))
	got := p.mark(map[string]interface{}{})
	if got["partial"] != true || len(got["partial_errors"].([]string)) != 1 {
		t.Fatalf("hatalı yük eksik işaretlenmeli: %v", got)
	}
}

// An audit event left in the queue after close is not lost in a channel nobody reads, it is written synchronously.
func TestAuditEnqueueAfterShutdownIsWrittenSynchronously(t *testing.T) {
	pg := testutil.Postgres(t)
	s := NewAuditService(func() *sql.DB { return pg })
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		closed := s.queue == nil
		s.mu.Unlock()
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("yazıcı kapanınca kuyruk kapatılmalı")
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.Enqueue(AuditEvent{Category: "auth", Action: "logout", Outcome: "success", Actor: "kapanis-sonrasi"})
	evs, _, err := s.List(context.Background(), AuditFilter{Actors: []string{"kapanis-sonrasi"}, Limit: 10})
	if err != nil || len(evs) != 1 {
		t.Fatalf("kapanıştan sonraki olay yazılmalı: %d %v", len(evs), err)
	}
}

// Old delivery attempt rows are deleted, the new ones and the delivery record (outbox) stay.
func TestPruneAttemptsRemovesOnlyOldAttemptRows(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	ch, err := env.svc.SaveChannel(ctx, "", smtpInput("k", "127.0.0.1", 25, nil), "admin")
	if err != nil {
		t.Fatal(err)
	}
	var outboxID int64
	if err := env.db.QueryRowContext(ctx, `INSERT INTO notification_outbox (channel_id, kind, payload, status) VALUES ($1, 'alert', '{}', 'sent') RETURNING id`, ch.ID).Scan(&outboxID); err != nil {
		t.Fatal(err)
	}
	for _, age := range []string{"200 days", "100 days", "1 day"} {
		if _, err := env.db.ExecContext(ctx, `INSERT INTO notification_attempts (outbox_id, channel_id, attempted_at, ok) VALUES ($1, $2, NOW() - $3::interval, TRUE)`, outboxID, ch.ID, age); err != nil {
			t.Fatal(err)
		}
	}
	n, err := env.svc.PruneAttempts(ctx)
	if err != nil || n != 2 {
		t.Fatalf("90 günden eski 2 satır silinmeli: %d %v", n, err)
	}
	var left, outbox int
	_ = env.db.QueryRowContext(ctx, `SELECT count(*) FROM notification_attempts`).Scan(&left)
	_ = env.db.QueryRowContext(ctx, `SELECT count(*) FROM notification_outbox`).Scan(&outbox)
	if left != 1 || outbox != 1 {
		t.Fatalf("yeni deneme ve teslim kaydı kalmalı: attempts=%d outbox=%d", left, outbox)
	}
}
