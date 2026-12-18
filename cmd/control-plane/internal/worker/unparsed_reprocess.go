// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/chmut"
)

// Reprocessing from the unrecognised logs queue (Pipeline -> Parsing -> "also process those in the queue" in the rule record, Your rules -> reprocess).
//
// The control plane resends the queue row to Vector over the internal transport (QSINT marker) with the prefix "QSRQ:<queue id>:<first arrival ms>:<source b64> ".
// Vector decodes the prefix only if the marker is correct (a QSRQ prefix written by an external sender stays in the raw text) and adds the qs_rq_id / qs_rq_ms / qs_rq_src fields
// to the event. With these fields the worker:
//   - derives the event identity from the queue identity (source record identity "rq:<id>"): even if the same line is sent twice (retry, Kafka
//     redelivery) it gets the same identity in the event table; separate lines stay separate even if they arrive at the same time;
//   - if the line is still not recognised it writes it back to the queue with its FIRST arrival time and first source (with a new identity: deleting the old identity does not delete it);
//   - deletes the old row in the queue ONLY after the event (or re-quarantine / deliberate ignore) is durably written and before the Kafka position is committed.
//     If the delete fails the batch returns an error and is retried; at no moment does the row disappear from both places.

// rqMark: the identity of a reprocessed queue row, the moment it first entered the queue and its first source (trusted only from Vector's internal transport path).
type rqMark struct {
	ID  string
	Ms  int64
	Src string
}

func (m rqMark) ok() bool { return m.ID != "" }

// decodeRqMark reads the reprocess marker from the Vector JSON event. Only an event that arrives over the internal transport (qs_via=internal) and whose identity is a valid UUID
// carries the marker; in every other case the marker is ignored (fields forged by an external sender cannot delete a row from the queue).
func decodeRqMark(b []byte) (rqMark, bool) {
	var v struct {
		Via string `json:"qs_via"`
		ID  string `json:"qs_rq_id"`
		Ms  string `json:"qs_rq_ms"`
		Src string `json:"qs_rq_src"`
	}
	if json.Unmarshal(b, &v) != nil || v.Via != "internal" || v.ID == "" {
		return rqMark{}, false
	}
	id, err := uuid.Parse(v.ID)
	if err != nil {
		return rqMark{}, false
	}
	m := rqMark{ID: id.String()}
	if ms, err := strconv.ParseInt(v.Ms, 10, 64); err == nil && ms > 0 {
		m.Ms = ms
	}
	if v.Src != "" {
		if s, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(v.Src, "=")); err == nil {
			m.Src = string(s)
		}
	}
	return m, true
}

// EncodeReprocessPrefix produces the prefix the control plane puts in front of a queue row (Vector source_gate does the reverse; the format is the same in both places).
func EncodeReprocessPrefix(id string, firstSeen time.Time, source string) string {
	return fmt.Sprintf("QSRQ:%s:%d:%s ", id, firstSeen.UnixMilli(), base64.RawURLEncoding.EncodeToString([]byte(truncateStr(source, 290))))
}

// quarantineTimeAndSource: the time and source of the row to be written to the queue. A reprocessed row keeps its first arrival time and first source. The time is passed to INSERT as
// milliseconds (fromUnixTimestamp64Milli): clickhouse-go rounds a time.Time value to seconds in Exec.
func quarantineTimeAndSource(raw *RawLog) (time.Time, string) {
	t, src := time.Now(), raw.LogSource
	if raw.rq.ok() {
		if raw.rq.Ms > 0 {
			t = time.UnixMilli(raw.rq.Ms)
		}
		if raw.rq.Src != "" {
			src = raw.rq.Src
		}
	}
	return t, src
}

// reprocessedQueueIDs, the (unique) identities of the reprocessed queue rows in the batch.
func reprocessedQueueIDs(batch []RawLog) []string {
	var ids []string
	seen := map[string]bool{}
	for i := range batch {
		if id := batch[i].rq.ID; id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// deleteReprocessed deletes the batch's durably written reprocessed rows from the queue (the caller: AFTER the event/quarantine write, BEFORE the Kafka commit).
func (w *IngestionWorker) deleteReprocessed(ctx context.Context, batch []RawLog) error {
	if w.isolated || w.chConn == nil {
		return nil
	}
	ids := reprocessedQueueIDs(batch)
	if len(ids) == 0 {
		return nil
	}
	// NoStack: the worker retries the batch until the delete is durable; while an earlier DELETE of the queue is unfinished no new one is piled on it (chmut).
	if err := w.chConn.Exec(chmut.NoStack(ctx, "unparsed reprocess"), "ALTER TABLE unparsed_logs_queue DELETE WHERE CAST(log_id AS String) IN (?) SETTINGS mutations_sync = 1", ids); err != nil {
		return fmt.Errorf("yeniden işlenen %d satır kuyruktan silinemedi: %w", len(ids), err)
	}
	return nil
}
