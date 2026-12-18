// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Recorded withdrawal (cold_withdrawn_rows): the locked store cannot be changed; a row deliberately removed from ClickHouse is recorded with its reason, who approved it and
// when. Verification does not count these ids as "deleted".
//
// First use: repairing the faulty client enrichment (RevertRekeyedEnrichment). Until 2.0.82 the enrichment that ran after a Guardium restore
// filled DB_SQL rows with an empty client address from other sources by session number and rewrote them with a NEW id and deleted the old one.
// Since the session number alone is not an identity, some of them were filled with another session's information (lab: the 30 August event got the client of a session
// closed on 4 August); the source file, collector, time zone and meta information were also lost. The original rows are still in the locked store.

// withdrawnIDs is the recorded withdrawn row ids on the given event days (YYYYMMDD).
func (s *ColdTierService) withdrawnIDs(ctx context.Context, days []string) []string {
	out := []string{}
	if s.db() == nil || len(days) == 0 {
		return out
	}
	rows, err := s.db().QueryContext(ctx, `SELECT log_id FROM cold_withdrawn_rows WHERE event_day = ANY($1)`, pq.Array(days))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// RevertReport is the day-by-day result of the repair.
type RevertReport struct {
	Applied bool              `json:"applied"`
	Days    []RevertDayReport `json:"days"`
	Rows    int               `json:"restored_rows"`
	Removed int               `json:"withdrawn_rows"`
}

type RevertDayReport struct {
	Day      string `json:"day"`
	Restored int    `json:"restored_rows"` // the original row restored from the locked copy (distinct id)
	Removed  int    `json:"withdrawn_rows"`
	Note     string `json:"note,omitempty"`
}

// revertKey is the content key that matches the original and the enriched copy of the same event (excluding the enriched fields and the id).
const revertKey = "sipHash64(toString(session_id), toUnixTimestamp64Milli(sql_timestamp), toString(construct_id), toString(sql_query), toString(request_type))"

// RevertRekeyedEnrichment reverts the rows rewritten by the faulty enrichment: the clientless DB_SQL rows (the originals) that are in a day's locked copy but not
// in ClickHouse are restored; the copies of the same event with an empty source file that were rewritten are recorded and removed from
// ClickHouse; the day's dashboard summaries are marked to be recomputed. With apply=false it only counts what would be done.
func (s *ColdTierService) RevertRekeyedEnrichment(ctx context.Context, cfg coldtier.Config, apply bool, by string) (RevertReport, error) {
	rep := RevertReport{Applied: apply, Days: []RevertDayReport{}}
	if !cfg.Enabled() || !s.chReady() || s.db() == nil {
		return rep, fmt.Errorf("kilitli depo ya da ClickHouse hazır değil")
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return rep, err
	}
	conn := s.a.GM.Repo.Conn
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return rep, err
	}
	names, casts, err := s.coldInsertColumns(ctx, cols)
	if err != nil {
		return rep, err
	}
	// Candidate days: days that have a restore row with an empty source file that was rewritten.
	var days []string
	rows, err := conn.Query(ctx, `SELECT DISTINCT formatDateTime(toDate(sql_timestamp, 'UTC'), '%Y%m%d') FROM global_db_activity_logs
		WHERE source LIKE 'restore:%' AND request_type = 'DB_SQL' AND source_file = '' AND client_ip != '' ORDER BY 1`)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var d string
		if rows.Scan(&d) == nil {
			days = append(days, d)
		}
	}
	rows.Close()
	bigCtx := feedbackQueryCtx(ctx)
	for _, day := range days {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		d, _ := time.ParseInLocation("20060102", day, time.UTC)
		files, err := s.coldDayFiles(ctx, day, day, nil)
		if err != nil {
			return rep, err
		}
		dr := RevertDayReport{Day: day}
		if len(files) == 0 {
			dr.Note = "kilitli dosya yok: dokunulmadı"
			rep.Days = append(rep.Days, dr)
			continue
		}
		src := coldUnionSource(st, files, cols)
		dayCond := "sql_timestamp >= ? AND sql_timestamp < ?"
		dayArgs := []any{d, d.Add(24 * time.Hour)}
		// Originals: the clientless DB_SQL rows that are in the locked copy but not in ClickHouse.
		missingQ := `SELECT DISTINCT toString(log_id) FROM ` + src + ` WHERE client_ip = '' AND request_type = 'DB_SQL'
			AND log_id NOT IN (SELECT toString(log_id) FROM global_db_activity_logs WHERE ` + dayCond + `) SETTINGS ` + coldParquetLoose
		missing, err := queryStrings(bigCtx, conn, missingQ, dayArgs...)
		if err != nil {
			return rep, fmt.Errorf("%s: %w", day, err)
		}
		// Rewritten copies: restore rows of the same event (content key) with an empty source file and a filled-in client.
		badQ := `SELECT toString(log_id) FROM global_db_activity_logs WHERE ` + dayCond + ` AND source LIKE 'restore:%' AND request_type = 'DB_SQL'
			AND source_file = '' AND client_ip != '' AND ` + revertKey + ` IN (SELECT ` + revertKey + ` FROM ` + src + ` WHERE toString(log_id) IN (?))
			SETTINGS ` + coldParquetLoose
		var bad []string
		if len(missing) > 0 {
			if bad, err = queryStrings(bigCtx, conn, badQ, append(append([]any{}, dayArgs...), missing)...); err != nil {
				return rep, fmt.Errorf("%s: %w", day, err)
			}
		}
		dr.Restored, dr.Removed = len(missing), len(bad)
		if len(missing) == 0 || len(bad) == 0 {
			dr.Note = "eşleşen asıl/kopya yok: dokunulmadı"
			dr.Restored, dr.Removed = 0, 0
			rep.Days = append(rep.Days, dr)
			continue
		}
		if apply {
			s.InvalidateTableProofs(ctx, day) // BEFORE the data changes: the day is read from the archive immediately
			// 1) The originals are restored from the locked copy as they are (including id and received_at): verification finds them consistent.
			ins := "INSERT INTO global_db_activity_logs (" + strings.Join(names, ", ") + ") SELECT " + strings.Join(casts, ", ") + " FROM " + src +
				" WHERE toString(log_id) IN (?) ORDER BY received_at DESC LIMIT 1 BY log_id SETTINGS " + coldParquetLoose + ", max_threads = 1, max_insert_threads = 1"
			if err := conn.Exec(bigCtx, ins, missing); err != nil {
				return rep, fmt.Errorf("%s: asıl satırlar geri yüklenemedi: %w", day, err)
			}
			// 2) The copies are recorded (record first: so that if it is interrupted, verification can still explain).
			reason := "Hatalı istemci zenginleştirmesinin yeniden yazdığı kopya (oturum numarası başka oturumla eşleşmişti); asıl satır kilitli kopyadan geri yüklendi."
			for _, id := range bad {
				if _, err := s.db().ExecContext(ctx, `INSERT INTO cold_withdrawn_rows (log_id, event_day, reason, created_by) VALUES ($1, $2, $3, $4) ON CONFLICT (log_id) DO NOTHING`,
					id, day, reason, by); err != nil {
					return rep, fmt.Errorf("%s: geri alma kaydı yazılamadı: %w", day, err)
				}
			}
			// 3) The dashboard summaries are recomputed for this day (the client/user dimensions changed).
			if err := conn.Exec(ctx, "INSERT INTO dash_repair_queue (day, marked, reason) VALUES (toDate(?), now64(3), 'cold_revert')", d); err != nil {
				log.Printf("[coldtier] %s: could not mark the summary repair: %v", day, err)
			}
			s.InvalidateTableProofs(ctx, day) // the table will diverge from the archive on this day: the proof is invalid
			// 4) The copies are removed from ClickHouse (waits until completed on all replicas).
			if err := conn.Exec(bigCtx, "ALTER TABLE global_db_activity_logs DELETE WHERE "+dayCond+" AND toString(log_id) IN (?) SETTINGS mutations_sync = 2",
				append(append([]any{}, dayArgs...), bad)...); err != nil {
				return rep, fmt.Errorf("%s: kopyalar kaldırılamadı: %w", day, err)
			}
			s.InvalidateTableProofs(ctx, day) // deletion finished: the generation increases again
			log.Printf("[coldtier] %s: the faulty enrichment was rolled back: %d original rows restored, %d copies recorded and removed", day, len(missing), len(bad))
		}
		rep.Rows += dr.Restored
		rep.Removed += dr.Removed
		rep.Days = append(rep.Days, dr)
	}
	if apply && rep.Rows > 0 {
		InvalidateReportExecCache()
	}
	return rep, nil
}

// coldInsertColumns are the column names and their conversions when writing from the locked file into the table (computed columns are not written).
func (s *ColdTierService) coldInsertColumns(ctx context.Context, cols []coldCol) ([]string, []string, error) {
	conn := s.a.GM.Repo.Conn
	computed := map[string]bool{}
	rows, err := conn.Query(ctx, `SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ? AND default_kind IN ('MATERIALIZED', 'ALIAS')`, coldActivityTbl)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			computed[n] = true
		}
	}
	rows.Close()
	var names, casts []string
	for _, c := range cols {
		if computed[c.Name] {
			continue
		}
		names = append(names, coldQuote(c.Name))
		switch {
		case c.Type == "UUID":
			casts = append(casts, "toUUID("+coldQuote(c.Name)+")")
		case coldFileType(c.Type) != c.Type:
			casts = append(casts, "CAST("+coldQuote(c.Name)+" AS "+c.Type+")")
		default:
			casts = append(casts, coldQuote(c.Name))
		}
	}
	return names, casts, nil
}

func queryStrings(ctx context.Context, conn driver.Conn, q string, args ...any) ([]string, error) {
	rows, err := conn.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
