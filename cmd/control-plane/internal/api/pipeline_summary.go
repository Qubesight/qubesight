// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Pipeline -> Flow: what happened on the path of a log line in the last 24 hours, in a single response and with a single window.
//
//	recorded     = rows written to the event table (global_db_activity_logs, received_at), by the parser that read them
//	unrecognised = rows no parser recognised (unparsed_logs_queue): NOT written to the event table, in the queue in raw form
//	ignored      = rows a rule did not let be written (pipeline_drop_counts: built-in rule, ingest policy, raw-text rule): NOT written, counted
//	summarized   = events folded into the summary rows of noise management (the summary row was written, the individual rows were not)
//
// Activity that Guardium ignores (IGNORE) in its own policy never reaches QubeSight; it is not visible here (the screen says this separately).

type pipelineCount struct {
	ID       string `json:"id"`
	Rows     uint64 `json:"rows"`
	LastSeen string `json:"last_seen,omitempty"`
}

// pipelineLossKind: in pipeline_drop_counts, events Vector could not write to Kafka and dropped (worker.DropKindVectorLoss).
const pipelineLossKind = "vector_loss"

type pipelineDrop struct {
	Kind string `json:"kind"` // builtin | policy | raw
	Rule string `json:"rule"`
	N    int64  `json:"n"`
	Last string `json:"last,omitempty"`
}

type pipelineSummary struct {
	WindowHours int `json:"window_hours"`
	Stored      struct {
		Total     uint64          `json:"total"`
		ByParser  []pipelineCount `json:"by_parser"`
		UserRules []pipelineCount `json:"user_rules"`
	} `json:"stored"`
	Unrecognized struct {
		Window     uint64 `json:"window"`
		QueueTotal uint64 `json:"queue_total"`
		LastSeen   string `json:"last_seen,omitempty"`
	} `json:"unrecognized"`
	Dropped struct {
		Total  int64            `json:"total"`
		ByKind map[string]int64 `json:"by_kind"`
		Rules  []pipelineDrop   `json:"rules"`
	} `json:"dropped"`
	// Lost: events Vector could not write to Kafka and dropped (log LOSS; not a rule, a fault). Zero in a lossless configuration (worker/vectordrops.go).
	Lost struct {
		Total int64          `json:"total"`
		Rules []pipelineDrop `json:"rules"`
	} `json:"lost"`
	Summarized struct {
		SummaryRows  uint64 `json:"summary_rows"`
		FoldedEvents uint64 `json:"folded_events"`
	} `json:"summarized"`
	// Errors: sections that could not be read (section name -> error); the screen shows that number as "could not be read", not as zero.
	Errors map[string]string `json:"errors,omitempty"`
}

// PipelineSummaryHandler: GET /api/v1/pipeline/summary?hours=24 (1-168).
func (pm *PolicyManager) PipelineSummaryHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET gerekli", "GET required"))
		return
	}
	hours := 24
	if v := r.URL.Query().Get("hours"); v != "" {
		h, err := strconv.Atoi(v)
		if err != nil || h < 1 || h > 168 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("hours 1–168 olmalı", "hours must be 1–168"))
			return
		}
		hours = h
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out := pipelineSummary{WindowHours: hours, Errors: map[string]string{}}
	out.Stored.ByParser = []pipelineCount{}
	out.Stored.UserRules = []pipelineCount{}
	out.Dropped.ByKind = map[string]int64{"builtin": 0, "policy": 0, "raw": 0}
	out.Dropped.Rules = []pipelineDrop{}
	out.Lost.Rules = []pipelineDrop{}

	if pm.Repo == nil || pm.Repo.Conn == nil {
		out.Errors["clickhouse"] = "clickhouse"
	} else {
		// Recorded: the same classification as the built-in parser statistics, with the requested window.
		q := strings.Replace(builtinStatsQuery, "INTERVAL 1 DAY", "INTERVAL ? HOUR", 1)
		if rows, err := pm.Repo.Conn.Query(ctx, q, hours); err != nil {
			out.Errors["stored"] = err.Error()
		} else {
			counts := map[string]pipelineCount{}
			for rows.Next() {
				var k, last string
				var n uint64
				if rows.Scan(&k, &n, &last) != nil {
					continue
				}
				out.Stored.Total += n
				if strings.HasPrefix(k, "rule:") {
					out.Stored.UserRules = append(out.Stored.UserRules, pipelineCount{ID: strings.TrimPrefix(k, "rule:"), Rows: n, LastSeen: last})
					continue
				}
				counts[k] = pipelineCount{ID: k, Rows: n, LastSeen: last}
			}
			rows.Close()
			for _, b := range builtinParserIDs {
				c := counts[b.ID]
				c.ID = b.ID
				out.Stored.ByParser = append(out.Stored.ByParser, c)
			}
			if c, ok := counts["legacy_unrecognized"]; ok {
				out.Stored.ByParser = append(out.Stored.ByParser, c)
			}
			sort.Slice(out.Stored.UserRules, func(i, j int) bool { return out.Stored.UserRules[i].Rows > out.Stored.UserRules[j].Rows })
		}
		// Unrecognised: the total in the window and in the queue.
		// A Kafka redelivery can write the same row a second time with the same identity (B6, worker unparsedLogID): one is counted per identity.
		if err := pm.Repo.Conn.QueryRow(ctx, `SELECT toUInt64(uniqExactIf(log_id, event_time > now() - INTERVAL ? HOUR)), toUInt64(uniqExact(log_id)), if(count() = 0, '', toString(max(event_time)))
			FROM unparsed_logs_queue`, hours).Scan(&out.Unrecognized.Window, &out.Unrecognized.QueueTotal, &out.Unrecognized.LastSeen); err != nil {
			out.Errors["unrecognized"] = err.Error()
		}
		// Summarized: the summary rows of noise management (each represents event_count events).
		if err := pm.Repo.Conn.QueryRow(ctx, `SELECT count(), sum(event_count) FROM global_db_activity_logs
			WHERE received_at > now() - INTERVAL ? HOUR AND `+qsSummaryCond, hours).Scan(&out.Summarized.SummaryRows, &out.Summarized.FoldedEvents); err != nil {
			out.Errors["summarized"] = err.Error()
		}
	}

	// Ignored: the workers' hourly counters (PostgreSQL). The window is rounded to the hour (at most one hour more).
	if dbx, err := pm.db(); err != nil {
		out.Errors["dropped"] = err.Error()
	} else if rows, err := dbx.QueryContext(ctx, `SELECT kind, rule, SUM(n), MAX(bucket) FROM pipeline_drop_counts
		WHERE bucket >= date_trunc('hour', NOW()) - make_interval(hours => $1) GROUP BY kind, rule ORDER BY SUM(n) DESC LIMIT 200`, hours-1); err != nil {
		out.Errors["dropped"] = err.Error()
	} else {
		for rows.Next() {
			var d pipelineDrop
			var last time.Time
			if rows.Scan(&d.Kind, &d.Rule, &d.N, &last) != nil {
				continue
			}
			d.Last = last.UTC().Format(time.RFC3339)
			if d.Kind == pipelineLossKind {
				out.Lost.Total += d.N
				out.Lost.Rules = append(out.Lost.Rules, d)
				continue
			}
			out.Dropped.Total += d.N
			out.Dropped.ByKind[d.Kind] += d.N
			out.Dropped.Rules = append(out.Dropped.Rules, d)
		}
		if err := rows.Err(); err != nil {
			out.Errors["dropped"] = err.Error()
		}
		rows.Close()
	}
	if len(out.Errors) == 0 {
		out.Errors = nil
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// unparsedDiscardRequest: Unrecognised logs -> "Delete from queue". It does NOT CREATE a rule: it only deletes the matching rows in the queue (if the same row comes again it falls
// into the queue again). The old "Legitimate" button did the same job by writing a SYSTEM_EVENT rule with no effect and also deleted the UNKNOWN rows with
// exactly the same text from the event table; this endpoint does not touch the event table.
type unparsedDiscardRequest struct {
	Match  string `json:"match"` // exact | contains
	Text   string `json:"text"`
	DryRun bool   `json:"dry_run"`
}

// UnparsedDiscardHandler: POST /api/v1/system/unparsed/discard {match, text, dry_run} -> {queue_rows, deleted}.
func (pm *PolicyManager) UnparsedDiscardHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req unparsedDiscardRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek", "invalid request"))
		return
	}
	cond, args, err := unparsedDiscardCond(req)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L(err.Error(), err.Error()))
		return
	}
	if pm.Repo == nil || pm.Repo.Conn == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse bağlı değil", "ClickHouse is not connected"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var n uint64
	if err := pm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM unparsed_logs_queue WHERE `+cond, args...).Scan(&n); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("kuyruk okunamadı: "+err.Error(), "queue could not be read: "+err.Error()))
		return
	}
	resp := map[string]any{"queue_rows": n, "deleted": false}
	if req.DryRun || n == 0 {
		auth.SuppressRequestAudit(r) // counting (dry run) or nothing to delete: no change, no record
	}
	// The record names what was deleted: the matched text (shortened) is the target, the match mode and row count are details.
	target := truncateRunes(req.Text, 80)
	if !req.DryRun && n > 0 {
		if err := pm.Repo.Conn.Exec(ctx, `ALTER TABLE unparsed_logs_queue DELETE WHERE `+cond+` SETTINGS mutations_sync = 1`, args...); err != nil {
			pm.auditReq(r, AuditCatConfig, "unparsed_discard", "failure", "unparsed_queue", target, map[string]any{"rows": n, "match": req.Match})
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("kuyruktan silinemedi: "+err.Error(), "could not delete from the queue: "+err.Error()))
			return
		}
		resp["deleted"] = true
		pm.auditReq(r, AuditCatConfig, "unparsed_discard", "success", "unparsed_queue", target, map[string]any{"rows": n, "match": req.Match, "text": truncateRunes(req.Text, 200)})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// unparsedDiscardCond: the delete condition; the text is always a bound parameter (not added to the SQL text).
func unparsedDiscardCond(req unparsedDiscardRequest) (string, []any, error) {
	text := req.Text
	if strings.TrimSpace(text) == "" {
		return "", nil, errors.New("metin boş olamaz")
	}
	if len(text) > 8192 {
		return "", nil, errors.New("metin en çok 8192 bayt olabilir")
	}
	switch req.Match {
	case "exact":
		return "raw_payload = ?", []any{text}, nil
	case "contains":
		if len(strings.TrimSpace(text)) < 3 {
			return "", nil, errors.New("içerir koşulu en az 3 karakter olmalı (bütün kuyruğu silmesin)")
		}
		return "position(raw_payload, ?) > 0", []any{text}, nil
	case "regex":
		// "Those in this pattern" (unparsed_template.go): an anchored pattern expression. A pattern matching every row would delete the whole queue.
		if len(text) > policyRegexMax {
			return "", nil, fmt.Errorf("desen en çok %d bayt olabilir", policyRegexMax)
		}
		re, err := regexp.Compile(text)
		if err != nil {
			return "", nil, fmt.Errorf("geçersiz düzenli ifade: %v", err)
		}
		if regexMatchesEverything(re) {
			return "", nil, errors.New("desen her satırı eşliyor; bütün kuyruk silinemez")
		}
		return "match(raw_payload, ?)", []any{namedGroupRe.ReplaceAllString(text, "(")}, nil
	}
	return "", nil, errors.New("match exact, contains ya da regex olmalı")
}
