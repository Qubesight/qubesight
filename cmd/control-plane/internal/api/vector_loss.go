// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/vectorcheck"
)

// vectorLossWindow: events Vector could not write to Kafka are kept in the alarm for this long (so that a loss is not overlooked even if it happened once).
const vectorLossWindow = 24 * time.Hour

// vectorLossMatch returns the match of the "Platform component" (health_component) alarm if in the last 24 hours Vector dropped events because it could not write to Kafka.
// Source: the kind = vector_loss rows the workers write to pipeline_drop_counts (worker/vectordrops.go).
func vectorLossMatch(ctx context.Context, dbx *sql.DB) (Match, bool) {
	if dbx == nil {
		return Match{}, false
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := dbx.QueryContext(qctx, `SELECT rule, SUM(n), MAX(bucket) FROM pipeline_drop_counts
		WHERE kind = $1 AND bucket >= date_trunc('hour', NOW()) - make_interval(hours => $2) GROUP BY rule ORDER BY rule`,
		pipelineLossKind, int(vectorLossWindow/time.Hour))
	if err != nil {
		return Match{}, false // no table (before migration 062) or it could not be read: no alarm is produced
	}
	defer rows.Close()
	var total int64
	var parts []string
	var last time.Time
	for rows.Next() {
		var rule string
		var n int64
		var b time.Time
		if rows.Scan(&rule, &n, &b) != nil || n <= 0 {
			continue
		}
		total += n
		parts = append(parts, fmt.Sprintf("%s: %d", rule, n))
		if b.After(last) {
			last = b
		}
	}
	if total == 0 {
		return Match{}, false
	}
	detail := strings.Join(parts, ", ")
	tr := fmt.Sprintf("Son 24 saatte %s olay Kafka'ya yazılamadan atıldı (%s). Bu bir log kaybıdır: Vector günlüğünde (docker logs …_vector) "+
		"kalıcı Kafka hatasını (ileti boyutu, yetki, konu) arayın; Boru Hattı → Akış ekranı kaybı saat saat gösterir.", nTR(int64(total)), detail)
	en := fmt.Sprintf("%s discarded in the last 24 hours without being written to Kafka (%s). This is log loss: check the Vector log "+
		"(docker logs …_vector) for a permanent Kafka error (message size, authorization, topic); Pipeline → Flow shows the loss per hour.", enCount(total, "event was", "events were"), detail)
	return Match{
		Fingerprint: "component|vector-loss", Title: "Log kaybı: Vector olayları Kafka'ya yazamadı",
		Summary: tr, TitleEN: "Log loss: Vector could not write events to Kafka", SummaryEN: en, Count: total,
		Evidence: map[string]any{"component": "vector", "check": "kafka_sink_discarded", "lost": total, "by_component": detail, "last_hour": last.UTC().Format(time.RFC3339)},
		Fields: []notify.Field{{Name: "Bileşen", Value: "Vector → Kafka", ValueEN: "Vector → Kafka"},
			{Name: "Kaybolan olay", NameEN: "Lost events", Value: strconv.FormatInt(total, 10), ValueEN: strconv.FormatInt(total, 10)}},
	}, true
}

// vectorMetricsURL: Vector's metrics endpoint (vector.yaml qs_metrics_out, :9598 on the container network). If VECTOR_METRICS_URL is absent, the host of VECTOR_SYSLOG_ADDR /
// VECTOR_ADDR, and if that is absent too, "vector".
func vectorMetricsURL() string {
	if u := strings.TrimSpace(os.Getenv("VECTOR_METRICS_URL")); u != "" {
		return u
	}
	host := "vector"
	for _, k := range []string{"VECTOR_SYSLOG_ADDR", "VECTOR_ADDR"} {
		if a := strings.TrimSpace(os.Getenv(k)); a != "" {
			if h, _, err := net.SplitHostPort(a); err == nil && h != "" {
				host = h
				break
			}
		}
	}
	return "http://" + net.JoinHostPort(host, "9598") + "/metrics"
}

// vectorConfigSettle: the time to wait after the configuration is written for Vector to load it.
const vectorConfigSettle = 3 * time.Minute

var vectorMetricsHTTP = &http.Client{Timeout: 4 * time.Second}

// vectorConfigNotLoaded returns the problem if it sees that Vector has not loaded the configuration on disk (vectorcheck.Evaluate): if the file has a content
// digest the same digest (qs_cfg) is looked for on the metrics endpoint; if not, for the 2.0.102 template the metrics endpoint is expected to answer. The file must have been
// written at least 3 min ago. The observed situation (2.0.101 -> 2.0.102 lab installation): in the side-by-side switch the disk buffer stayed locked, Vector rejected the new configuration with "failed to lock
// buffer.lock" and carried on with the old one. The update service (its own node) and the cluster loop (nodes without an update service)
// restart Vector by themselves in this situation (2.0.103); the alarm stays open if it does not fix itself.
func vectorConfigNotLoaded(ctx context.Context, path string) (Loc, bool) {
	st, err := os.Stat(path)
	if err != nil || time.Since(st.ModTime()) < vectorConfigSettle {
		return Loc{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Loc{}, false
	}
	p := vectorcheck.Probe{Config: string(b), ConfigRead: true, ConfigAge: time.Since(st.ModTime()), Now: time.Now()}
	var fetchErr error
	if req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, vectorMetricsURL(), nil); rerr == nil {
		if resp, derr := vectorMetricsHTTP.Do(req); derr == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				p.MetricsOK, p.Metrics = true, string(body)
			} else {
				fetchErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			}
		} else {
			fetchErr = derr
		}
	} else {
		return Loc{}, false
	}
	v := vectorcheck.Evaluate(p)
	if !v.Stale {
		return Loc{}, false
	}
	at := st.ModTime().UTC().Format(time.RFC3339)
	whyTR := fmt.Sprintf("ölçüm ucu %s yanıt vermiyor: %v", vectorMetricsURL(), fetchErr)
	whyEN := fmt.Sprintf("metrics endpoint %s does not answer: %v", vectorMetricsURL(), fetchErr)
	if v.Reason == vectorcheck.ReasonHashMismatch {
		whyTR = fmt.Sprintf("dosyanın özeti %s, Vector'ün yüklü yapılandırmasında görünmüyor", v.Want)
		whyEN = fmt.Sprintf("the file's digest %s is not the one Vector has loaded", v.Want)
	}
	return Loc{
		TR: fmt.Sprintf("Vector yapılandırması %s'te yazıldı ama Vector onu yüklemedi (%s). Vector eski yapılandırmayla çalışıyor olabilir: "+
			"kayıpsız iletim (disk tamponu) ve log kaybı sayacı devrede olmayabilir. Güncelleme servisi Vector'ü kendiliğinden yeniden başlatır; "+
			"alarm sürüyorsa bu düğümde Vector'ü yeniden başlatın (docker compose restart vector) ve günlüğünde \"Reload was not successful\" satırını arayın.", at, whyTR),
		EN: fmt.Sprintf("The Vector configuration was written at %s but Vector did not load it (%s). Vector may be running the previous configuration: "+
			"lossless delivery (disk buffer) and the log-loss counter may not be active. The update service restarts Vector by itself; if the alarm "+
			"persists, restart Vector on this node (docker compose restart vector) and look for \"Reload was not successful\" in its log.", at, whyEN),
	}, true
}
