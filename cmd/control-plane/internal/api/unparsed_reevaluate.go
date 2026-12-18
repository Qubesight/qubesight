// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/ingestallow"
	"github.com/qubesight/control-plane/internal/worker"
)

// "Re-check with the built-in parsers" (2.0.116): re-evaluates the Unrecognised queue with the CURRENT built-in recognisers, e.g. after an upgrade that learned
// new formats. Every row is first classified in-process with the same dispatch a live line takes (worker.ClassifyQueuedLine); only rows that now become an
// event or a counted built-in drop are re-sent through the stable-id reprocess path (QSRQ prefix, event id = queue id, the queue row is deleted by the worker only after
// the event is stored / the drop is counted), so a run can be repeated or interrupted at any time without duplicate events or lost lines. Rows that are still
// unrecognised are not touched. Scope: syslog rows, and Filebeat rows only when the line itself states its time zone (never guessed); the rest is
// reported as skipped with the reason.

const (
	reevalChunk   = 500
	reevalMaxRows = 200000
)

type reevalStatus struct {
	State         string         `json:"state"` // idle | running | done | error
	StartedAt     *time.Time     `json:"started_at,omitempty"`
	FinishedAt    *time.Time     `json:"finished_at,omitempty"`
	Scanned       int            `json:"scanned"`
	Parsed        int            `json:"parsed"`  // rows that became events
	Dropped       int            `json:"dropped"` // rows counted under a built-in drop id
	DroppedBy     map[string]int `json:"dropped_by,omitempty"`
	Skipped       int            `json:"skipped"`
	SkippedBy     map[string]int `json:"skipped_by,omitempty"` // reason -> rows
	Unrecognised  int            `json:"unrecognised"`         // still unrecognised, left in the queue untouched
	Sent          int            `json:"sent"`
	InFlight      int            `json:"in_flight"` // sent but not yet processed by the worker when the run ended (still in the queue, not lost)
	MoreRemaining bool           `json:"more_remaining,omitempty"`
	Error         string         `json:"error,omitempty"`
}

var (
	reevalMu  sync.Mutex
	reevalCur = reevalStatus{State: "idle"}
)

func reevalSnapshot() reevalStatus {
	reevalMu.Lock()
	defer reevalMu.Unlock()
	s := reevalCur
	s.DroppedBy, s.SkippedBy = copyIntMap(reevalCur.DroppedBy), copyIntMap(reevalCur.SkippedBy)
	return s
}

func copyIntMap(m map[string]int) map[string]int {
	if m == nil {
		return nil
	}
	o := make(map[string]int, len(m))
	for k, v := range m {
		o[k] = v
	}
	return o
}

func reevalUpdate(f func(s *reevalStatus)) {
	reevalMu.Lock()
	f(&reevalCur)
	reevalMu.Unlock()
}

// UnparsedReevaluateHandler: POST /api/v1/system/unparsed/reevaluate starts the background run (202; 409 while one runs), GET returns the progress / last result.
func (pm *PolicyManager) UnparsedReevaluateHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reevalSnapshot())
		return
	case http.MethodPost:
	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET ya da POST gerekli", "GET or POST required"))
		return
	}
	if pm.Repo == nil || pm.Repo.Conn == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse bağlı değil", "ClickHouse is not connected"))
		return
	}
	if !reprocessMu.TryLock() {
		writeJSONErrorLoc(w, http.StatusConflict, L("başka bir yeniden işleme sürüyor; bitince tekrar deneyin", "another reprocessing run is in progress; try again when it finishes"))
		return
	}
	var token string
	if err := reprocessVectorReady(); err != nil {
		reprocessMu.Unlock()
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("yeniden kontrol başlatılmadı, satırlar kuyrukta: "+err.Error(), "re-check not started, the lines stay in the queue: "+err.Error()))
		return
	}
	if dbx, err := pm.db(); err == nil {
		token, _ = ingestallow.InternalToken(r.Context(), dbx)
	}
	if !ingestallow.ValidToken(token) {
		reprocessMu.Unlock()
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("iç iletim belirteci yok; başlatılmadı, satırlar kuyrukta", "no internal forwarding token; not started, the lines stay in the queue"))
		return
	}
	now := time.Now()
	reevalUpdate(func(s *reevalStatus) { *s = reevalStatus{State: "running", StartedAt: &now} })
	pm.auditReq(r, AuditCatData, "unparsed_reevaluate", "started", "unparsed_logs_queue", "", map[string]any{})
	ar := r.WithContext(context.WithoutCancel(r.Context()))
	go func() {
		defer reprocessMu.Unlock()
		pm.runReevaluate(token, ar)
	}()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(reevalSnapshot())
}

type reevalRow struct {
	id, payload, src string
	first            time.Time
}

func (pm *PolicyManager) runReevaluate(token string, ar *http.Request) {
	ctx := context.Background()
	finish := func(err error) {
		t := time.Now()
		reevalUpdate(func(s *reevalStatus) {
			s.FinishedAt = &t
			s.State = "done"
			if err != nil {
				s.State, s.Error = "error", err.Error()
			}
		})
		st := reevalSnapshot()
		log.Printf("[unparsed-reevaluate] %s %s", map[bool]string{true: "failed:", false: "finished:"}[err != nil], reevalSummary(st))
		outcome := "success"
		if err != nil {
			outcome = "failure"
		}
		pm.auditReq(ar, AuditCatData, "unparsed_reevaluate", outcome, "unparsed_logs_queue", "", map[string]any{
			"scanned": st.Scanned, "parsed": st.Parsed, "dropped": st.Dropped, "skipped": st.Skipped, "unrecognised": st.Unrecognised, "in_flight": st.InFlight, "error": st.Error})
		if st.Parsed > 0 {
			InvalidateReportExecCache()
		}
	}
	rows, err := pm.Repo.Conn.Query(ctx, `SELECT CAST(log_id AS String), raw_payload, event_time, source FROM unparsed_logs_queue
		WHERE startsWith(source, 'syslog') OR startsWith(source, 'filebeat:') ORDER BY event_time LIMIT ?`, uint64(reevalMaxRows+1))
	if err != nil {
		finish(fmt.Errorf("queue could not be read: %w", err))
		return
	}
	var send []reevalRow
	scanned := 0
	for rows.Next() {
		var rr reevalRow
		if err := rows.Scan(&rr.id, &rr.payload, &rr.first, &rr.src); err != nil {
			continue
		}
		if scanned == reevalMaxRows {
			reevalUpdate(func(s *reevalStatus) { s.MoreRemaining = true })
			break
		}
		scanned++
		v := worker.ClassifyQueuedLine(rr.src, rr.payload)
		reevalUpdate(func(s *reevalStatus) {
			s.Scanned = scanned
			switch v.Kind {
			case worker.QueueVerdictEvent:
				s.Parsed++
			case worker.QueueVerdictDrop:
				s.Dropped++
				if s.DroppedBy == nil {
					s.DroppedBy = map[string]int{}
				}
				s.DroppedBy[v.DropID]++
			case worker.QueueVerdictSkipped:
				s.Skipped++
				if s.SkippedBy == nil {
					s.SkippedBy = map[string]int{}
				}
				s.SkippedBy[v.Reason]++
			default:
				s.Unrecognised++
			}
		})
		if v.Kind == worker.QueueVerdictEvent || v.Kind == worker.QueueVerdictDrop {
			send = append(send, rr)
		}
	}
	rows.Close()
	// send in chunks: after each chunk wait (bounded) for the worker to store/count the rows and delete them from the queue
	for i := 0; i < len(send); i += reevalChunk {
		end := i + reevalChunk
		if end > len(send) {
			end = len(send)
		}
		chunk := send[i:end]
		sent, err := pm.reevalSend(token, chunk)
		reevalUpdate(func(s *reevalStatus) { s.Sent += len(sent) })
		if err != nil {
			reevalUpdate(func(s *reevalStatus) { s.InFlight += len(sent) })
			finish(fmt.Errorf("sending to Vector failed after %d rows (the rest stay in the queue): %w", len(sent), err))
			return
		}
		pending := pm.reevalAwait(ctx, sent)
		reevalUpdate(func(s *reevalStatus) { s.InFlight += pending })
	}
	finish(nil)
}

func (pm *PolicyManager) reevalSend(token string, chunk []reevalRow) ([]string, error) {
	conn, err := reprocessSender()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var ids []string
	for _, rr := range chunk {
		line := worker.EncodeReprocessPrefix(rr.id, rr.first, rr.src) + strings.ReplaceAll(strings.ReplaceAll(rr.payload, "\r", " "), "\n", " ")
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := conn.Write([]byte(ingestallow.PrefixLine(token, line) + "\n")); err != nil {
			return ids, err
		}
		ids = append(ids, rr.id)
	}
	return ids, nil
}

// reevalAwait waits until the worker removed the sent rows from the queue (event stored / drop counted) or reprocessWait passes; returns how many are still queued.
func (pm *PolicyManager) reevalAwait(ctx context.Context, ids []string) int {
	if len(ids) == 0 {
		return 0
	}
	deadline := time.Now().Add(reprocessWait)
	pending := len(ids)
	for {
		var n uint64
		if err := pm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM unparsed_logs_queue WHERE CAST(log_id AS String) IN (?)", ids).Scan(&n); err == nil {
			pending = int(n)
		}
		if pending == 0 || time.Now().After(deadline) {
			return pending
		}
		time.Sleep(2 * time.Second)
	}
}

// reevalSummary: one line for logs.
func reevalSummary(s reevalStatus) string {
	keys := make([]string, 0, len(s.DroppedBy))
	for k := range s.DroppedBy {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return fmt.Sprintf("scanned=%d parsed=%d dropped=%d skipped=%d unrecognised=%d in_flight=%d drop_ids=%v", s.Scanned, s.Parsed, s.Dropped, s.Skipped, s.Unrecognised, s.InFlight, keys)
}
