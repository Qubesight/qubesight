// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/restoremode"
	"github.com/qubesight/control-plane/internal/testutil"
)

// The disaster recovery background job: while the job waits the system is in restore mode; if an attempt fails it waits and retries (the mode stays);
// when attempts run out the job fails and the mode closes (the system works normally, log intake continues); when the administrator retries the mode
// opens again and the live rows written in the meantime are marked so they will be kept. The locked store's secret key is not written in plain text in the state. The state endpoint
// is public for the strip, the error detail only to the administrator.
func TestDisasterRestoreJobRetriesThenFailsAndAdminRetryResumes(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	gm := &GuardiumManager{} // no ClickHouse: every attempt fails
	gm.SetDB(pg)
	a := NewAssurance(gm)
	oldWaits, oldGrace := disasterRetryWaits, disasterGrace
	disasterRetryWaits, disasterGrace = []time.Duration{time.Millisecond, time.Millisecond}, 0
	defer func() { disasterRetryWaits, disasterGrace = oldWaits, oldGrace }()

	const secret = "kilitli-depo-gizli-anahtari-123"
	if err := BeginDisasterCHRestore(ctx, pg, DisasterCHParams{Endpoint: "127.0.0.1:1", Bucket: "qubesight-worm", AccessKey: "qsvault", SecretKey: secret}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := pg.QueryRow(`SELECT value::text FROM system_settings WHERE key = $1`, restoremode.SettingKey).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, secret) {
		t.Fatal("gizli anahtar durumda düz yazılmamalı")
	}
	if !restoreHold(ctx, pg, "test") {
		t.Fatal("iş beklerken geri yükleme kipi açık olmalı")
	}

	for attempt := 1; attempt <= 3; attempt++ {
		time.Sleep(5 * time.Millisecond)
		st, ran, err := a.RunDisasterRestoreAttempt(ctx)
		if !ran || err == nil || st.Attempts != attempt {
			t.Fatalf("deneme %d çalışıp düşmeli: ran=%v err=%v %+v", attempt, ran, err, st)
		}
		switch attempt {
		case 1, 2:
			if st.Status != restoremode.StatusPending || st.NextAttemptAt == nil || !restoreHold(ctx, pg, "test") {
				t.Fatalf("deneme %d sonrası iş beklemeli, kip sürmeli: %+v", attempt, st)
			}
		case 3:
			if st.Status != restoremode.StatusFailed || st.FinishedAt == nil || !strings.Contains(st.Error, "ClickHouse") {
				t.Fatalf("denemeler tükenince iş başarısız olmalı: %+v", st)
			}
			if restoreHold(ctx, pg, "test") {
				t.Fatal("başarısız işte kip kapanmalı (sistem normal çalışır, log alımı sürer)")
			}
		}
	}
	if _, ran, _ := a.RunDisasterRestoreAttempt(ctx); ran {
		t.Fatal("başarısız iş kendiliğinden yeniden çalışmamalı")
	}

	view := func(role auth.Role) disasterRestoreView {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assurance/restore/status", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "u", Role: role}))
		w := httptest.NewRecorder()
		a.handleRestoreStatus(w, req)
		var v disasterRestoreView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("durum ucu: %d %s", w.Code, w.Body.String())
		}
		return v
	}
	if v := view(auth.RoleAnalyst); v.Status != "failed" || v.Error != "" || v.CanRetry {
		t.Fatalf("analist hata ayrıntısını ve yeniden denemeyi görmemeli: %+v", v)
	}
	if v := view(auth.RoleAdmin); v.Error == "" || !v.CanRetry || strings.Contains(v.Error, secret) {
		t.Fatalf("yönetici hatayı ve yeniden denemeyi görmeli: %+v", v)
	}

	st, err := RetryDisasterRestore(ctx, pg)
	if err != nil || st.Status != restoremode.StatusPending || st.Attempts != 0 || st.LiveSince == nil {
		t.Fatalf("yeniden deneme işi bekleyene almalı ve canlı satır korumasını işaretlemeli: %+v %v", st, err)
	}
	if !restoreHold(ctx, pg, "test") {
		t.Fatal("yeniden denemede kip yeniden açılmalı")
	}
	if _, err := RetryDisasterRestore(ctx, pg); err == nil {
		t.Fatal("başarısız olmayan iş yeniden denenmemeli")
	}
}
