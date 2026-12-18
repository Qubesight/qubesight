// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// Queue list parameters: the page size upper bound, the default time range, invalid values 400.
func TestOutboxQueryParsing(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	parse := func(raw string) (OutboxQuery, *Loc) {
		return parseOutboxQuery(httptest.NewRequest("GET", "/api/v1/assurance/notifications/outbox?"+raw, nil), now)
	}
	q, bad := parse("")
	if bad != nil || q.Limit != outboxDefaultPageSize || !q.From.Equal(now.Add(-outboxDefaultWindow)) || !q.To.IsZero() || q.BeforeID != 0 {
		t.Fatalf("varsayılanlar: %+v %v", q, bad)
	}
	if q, _ = parse("limit=100000"); q.Limit != outboxMaxPageSize {
		t.Fatalf("limit üst sınırı: %d", q.Limit)
	}
	if q, _ = parse("limit=-5"); q.Limit != outboxDefaultPageSize {
		t.Fatalf("negatif limit: %d", q.Limit)
	}
	q, bad = parse("from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z&before_id=42&status=dead&channel_id=c1")
	if bad != nil || q.BeforeID != 42 || q.Status != "dead" || q.ChannelID != "c1" ||
		!q.From.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) || !q.To.Equal(time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("açık aralık: %+v %v", q, bad)
	}
	// If only "to" is given no lower bound is added (the user chose explicitly); if only "from" is given there is no upper bound.
	if q, _ = parse("to=2026-10-02T00:00:00Z"); !q.From.IsZero() {
		t.Fatalf("yalnız to: %+v", q)
	}
	for _, raw := range []string{"status=failed", "before_id=abc", "before_id=0", "from=yesterday", "from=2026-10-02T00:00:00Z&to=2026-10-01T00:00:00Z"} {
		if _, bad := parse(raw); bad == nil {
			t.Errorf("geçersiz parametre kabul edildi: %s", raw)
		}
	}
}

func TestOutboxPagingTimeFilterAndRetention(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	// SMTP is a channel both builds can create (the syslog channel is Enterprise: the Community build refuses it, so this test used to fail there).
	ch, err := env.svc.SaveChannel(ctx, "", ChannelInput{Name: "mail", Type: ChanSMTP, Secrets: map[string]string{"password": "pw"},
		Config: map[string]any{"host": "smtp.example.com", "port": 587, "security": "starttls", "username": "bot", "from": "qs@example.com", "to": []any{"a@example.com"}}}, "t")
	if err != nil {
		t.Fatal(err)
	}
	ins := func(status string, age time.Duration, n int) {
		t.Helper()
		if _, err := env.db.ExecContext(ctx, `INSERT INTO notification_outbox (channel_id, kind, ref, severity, payload, status, created_at)
			SELECT $1, 'alert', 'r', 'info', jsonb_build_object('title', 't' || g), $2, NOW() - ($3::float8 * interval '1 second') - (g * interval '1 millisecond')
			FROM generate_series(1, $4) g`, ch.ID, status, age.Seconds(), n); err != nil {
			t.Fatal(err)
		}
	}
	const day = 24 * time.Hour
	ins("sent", 100*day, 2)
	ins("dead", 100*day, 3)
	ins("pending", 100*day, 1)
	ins("sending", 100*day, 1)
	ins("sent", 80*day, 1)
	ins("sent", time.Minute, 115)
	ins("dead", time.Minute, 5)

	// Paging: the last 7 days, pages of 50 -> 50 + 50 + 20, no overlap, id descending, total 120.
	from := time.Now().Add(-7 * day)
	seen := map[int64]bool{}
	var before int64
	var sizes []int
	for page := 0; ; page++ {
		p, err := env.svc.ListOutboxPage(ctx, OutboxQuery{From: from, Limit: 50, BeforeID: before})
		if err != nil {
			t.Fatal(err)
		}
		if p.Total != 120 || p.PageSize != 50 || p.RetentionDays != 90 {
			t.Fatalf("sayfa %d: total=%d size=%d ret=%d", page, p.Total, p.PageSize, p.RetentionDays)
		}
		for i, it := range p.Items {
			if seen[it.ID] {
				t.Fatalf("satır iki sayfada: %d", it.ID)
			}
			seen[it.ID] = true
			if i > 0 && it.ID >= p.Items[i-1].ID {
				t.Fatalf("sıra azalan değil: %d ≥ %d", it.ID, p.Items[i-1].ID)
			}
			if before > 0 && it.ID >= before {
				t.Fatalf("before_id süzgeci: %d ≥ %d", it.ID, before)
			}
		}
		sizes = append(sizes, len(p.Items))
		if !p.HasMore {
			if p.NextBeforeID != 0 {
				t.Fatalf("son sayfada next_before_id=%d", p.NextBeforeID)
			}
			break
		}
		if p.NextBeforeID != p.Items[len(p.Items)-1].ID {
			t.Fatalf("next_before_id=%d, son satır %d", p.NextBeforeID, p.Items[len(p.Items)-1].ID)
		}
		before = p.NextBeforeID
		if page > 5 {
			t.Fatal("sayfalama bitmedi")
		}
	}
	if len(sizes) != 3 || sizes[0] != 50 || sizes[1] != 50 || sizes[2] != 20 || len(seen) != 120 {
		t.Fatalf("sayfa boyları %v, görülen %d", sizes, len(seen))
	}
	// The page size upper bound (at the service level too).
	ins("sent", 2*time.Minute, 100) // 228 rows > 200
	if p, _ := env.svc.ListOutboxPage(ctx, OutboxQuery{Limit: 100000}); p.PageSize != outboxMaxPageSize || len(p.Items) != outboxMaxPageSize || !p.HasMore || p.Total != 228 {
		t.Fatalf("limit üst sınırı: size=%d items=%d more=%v total=%d", p.PageSize, len(p.Items), p.HasMore, p.Total)
	}
	// Time + state filter.
	old := OutboxQuery{From: time.Now().Add(-101 * day), To: time.Now().Add(-90 * day)}
	if p, _ := env.svc.ListOutboxPage(ctx, old); p.Total != 7 || len(p.Items) != 7 || p.HasMore {
		t.Fatalf("eski aralık: total=%d items=%d", p.Total, len(p.Items))
	}
	old.Status = "dead"
	if p, _ := env.svc.ListOutboxPage(ctx, old); p.Total != 3 || len(p.Items) != 3 {
		t.Fatalf("eski aralık + dead: total=%d items=%d", p.Total, len(p.Items))
	}
	if p, _ := env.svc.ListOutboxPage(ctx, OutboxQuery{From: from, Status: "dead", ChannelID: ch.ID}); p.Total != 5 {
		t.Fatalf("son 7 gün dead: %d", p.Total)
	}

	// The attempt record of an old finished row also goes (FK CASCADE).
	var oldID int64
	if err := env.db.QueryRowContext(ctx, `SELECT id FROM notification_outbox WHERE status='dead' AND created_at < NOW() - interval '95 days' LIMIT 1`).Scan(&oldID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx, `INSERT INTO notification_attempts (outbox_id, channel_id, ok, error, duration_ms) VALUES ($1,$2,false,'x',1)`, oldID, ch.ID); err != nil {
		t.Fatal(err)
	}

	// Retention: only sent/dead older than 90 days are deleted; pending/sending and the 80-day-old row stay.
	cutoff := time.Now().Add(-outboxRetention)
	n, err := env.svc.PruneOutbox(ctx, cutoff)
	if err != nil || n != 5 {
		t.Fatalf("silinen=%d err=%v", n, err)
	}
	counts := map[string]int{}
	rows, err := env.db.QueryContext(ctx, `SELECT status, count(*) FROM notification_outbox WHERE created_at < NOW() - interval '95 days' GROUP BY status`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		var c int
		_ = rows.Scan(&s, &c)
		counts[s] = c
	}
	rows.Close()
	if len(counts) != 2 || counts["pending"] != 1 || counts["sending"] != 1 {
		t.Fatalf("eski satırlardan kalanlar: %v", counts)
	}
	var total, attempts int
	_ = env.db.QueryRowContext(ctx, `SELECT count(*) FROM notification_outbox`).Scan(&total)
	_ = env.db.QueryRowContext(ctx, `SELECT count(*) FROM notification_attempts WHERE outbox_id=$1`, oldID).Scan(&attempts)
	if total != 223 || attempts != 0 {
		t.Fatalf("kalan toplam=%d (beklenen 223), silinen satırın denemeleri=%d", total, attempts)
	}
	if n, err := env.svc.PruneOutbox(ctx, cutoff); err != nil || n != 0 {
		t.Fatalf("ikinci tur silmemeli: %d %v", n, err)
	}

	// Batch loop: more than one batch of old rows finishes in a single round.
	ins("sent", 200*day, outboxPruneBatch+7)
	if n, err := env.svc.PruneOutbox(ctx, cutoff); err != nil || n != int64(outboxPruneBatch+7) {
		t.Fatalf("çok partili silme: %d %v", n, err)
	}
	_ = env.db.QueryRowContext(ctx, `SELECT count(*) FROM notification_outbox`).Scan(&total)
	if total != 223 {
		t.Fatalf("çok partili silmeden sonra kalan=%d", total)
	}
}
