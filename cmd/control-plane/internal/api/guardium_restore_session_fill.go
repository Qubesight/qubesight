// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"log"
	"strings"
	"time"
)

// Completing session fields in rows that come from the Guardium archive (2026-11-17).
//
// Lab finding: in collector1's daily archives the GDM_SESSION, GDM_ACCESS and GDM_CONSTRUCT_INSTANCE tables arrive empty (the files are the size
// of an empty InnoDB table; Guardium's own AGG_EXPORT_INFO counter also says GDM_SESSION=0). Full SQL (GDM_CONSTRUCT_TEXT) and errors
// (GDM_EXCEPTION) do arrive. Because there is no session record, Server Type, Service Name, Session Start/End, OS User, Source
// Program, Client Host Name and Database Name are ABSENT from Guardium's archive in the report row; they are not invented.
//
// The gap on our side: the client/server port and the server type (DB_PROTOCOL) carried by the error record itself were not mapped; the
// Full SQL rows of the same session therefore stayed empty as well. The fix has two parts:
//  1. exceptionInsertSQL (guardium_restore_derive.go) writes the error's own fields.
//  2. backfillEnrichment completes archive rows that have no session record from the error record of the same session (empty fields only, log_id preserved,
//     only events of the same collector and within +/-24 hours of the error time).
// For existing rows, repairRestoreExceptionFields re-derives the incomplete error rows from the mirror (same log_id; the mirror and integrity
// proof live in the ga_* tables, the report table is not part of the proof).

// backfillVictimWhere selects the DB_SQL rows that need enrichment: those with an empty client (old condition) and those from the archive whose port or
// server type is empty.
// backfillVictimWhere: rows waiting for enrichment. E7 (independent verifier): session information reaches the archive later (the next day); restore rows whose client
// address was filled from the error record but whose session start/end is empty stay candidates for the last 7 days (so older ones are not rescanned on every
// round; so the candidate list does not grow forever for collectors whose session is never archived).
const backfillVictimWhere = `request_type = 'DB_SQL' AND session_id != '' AND (client_ip = '' OR (startsWith(source, 'restore:') AND (server_port = '' OR server_type = '' OR (sql_timestamp >= now() - INTERVAL 7 DAY AND (session_start = '' OR session_end = '')))))`

// excSessionFacts is the connection information read from the GDM_EXCEPTION records of a session.
type excSessionFacts struct {
	clientIP, serverIP, clientPort, serverPort, serverType, dbUser, appUser string
	collector                                                               string // "" (ambiguous) for a session seen on more than one collector
	ambiguous                                                               bool
	first, last                                                             time.Time
}

const excFactsSlack = 24 * time.Hour

// matches: is the event within +/-24 hours of the error records' time range and (if both are known) on the same collector?
// The session number alone is not an identity (2026-11-07 enrichment re-key incident); therefore the window and the collector are required.
func (x *excSessionFacts) matches(ts time.Time, collector string) bool {
	if x == nil || x.ambiguous || x.first.IsZero() {
		return false
	}
	if ts.Before(x.first.Add(-excFactsSlack)) || ts.After(x.last.Add(excFactsSlack)) {
		return false
	}
	c := strings.TrimSpace(collector)
	if c != "" && x.collector != "" && c != x.collector {
		return false
	}
	return true
}

// fill fills only empty fields.
func (x *excSessionFacts) fill(clientIP, serverIP, clientPort, serverPort, serverType, dbUser, appUser *string) {
	set := func(dst *string, v string) {
		if *dst == "" && v != "" {
			*dst = v
		}
	}
	set(clientIP, x.clientIP)
	set(serverIP, x.serverIP)
	set(clientPort, x.clientPort)
	set(serverPort, x.serverPort)
	set(serverType, x.serverType)
	set(dbUser, x.dbUser)
	set(appUser, x.appUser)
}

// exceptionSessionFacts reads the connection information of the given sessions from the GDM_EXCEPTION mirror. Returns empty if there is no mirror or on error.
func (gm *GuardiumManager) exceptionSessionFacts(ctx context.Context, sids []string) map[string]*excSessionFacts {
	out := map[string]*excSessionFacts{}
	if len(sids) == 0 || !gm.mirrorTableExists(ctx, "ga_gdm_exception") {
		return out
	}
	q := `SELECT sid, coll,
		argMax(sip, n) , argMax(tip, n), argMax(sp, n), argMax(tp, n), argMax(proto, n), argMax(usr, n), argMax(app, n),
		min(ts), max(ts)
	FROM (
		SELECT ` + nz("SESSION_ID") + ` AS sid, ` + nz("COLLECTOR_ID") + ` AS coll,
			` + nz("SOURCE_IP") + ` AS sip, ` + nz("TARGET_IP") + ` AS tip, ` + nz("SOURCE_PORT") + ` AS sp, ` + nz("TARGET_PORT") + ` AS tp,
			` + nz("DB_PROTOCOL") + ` AS proto, ` + nz("DB_USER") + ` AS usr, ` + nz("APP_USER_NAME") + ` AS app,
			` + utcTS("TIMESTAMP") + ` AS ts,
			(sip != '') + (tip != '') + (sp != '') + (tp != '') + (proto != '') + (usr != '') AS n
		FROM ga_gdm_exception
		WHERE ` + nz("SESSION_ID") + ` IN (?)
	)
	WHERE sid != '' AND ts > toDateTime64('1971-01-01 00:00:00', 3, 'UTC')
	GROUP BY sid, coll`
	rows, err := gm.Repo.Conn.Query(ctx, q, sids)
	if err != nil {
		log.Printf("[backfill] could not read the session info of the error record: %v", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sid, coll string
		x := &excSessionFacts{}
		if err := rows.Scan(&sid, &coll, &x.clientIP, &x.serverIP, &x.clientPort, &x.serverPort, &x.serverType, &x.dbUser, &x.appUser, &x.first, &x.last); err != nil {
			log.Printf("[backfill] could not read the session row of the error record: %v", err)
			continue
		}
		x.collector = coll
		if prev, ok := out[sid]; ok {
			// The same session number on more than one collector: which one it is is ambiguous, so it is not used.
			prev.ambiguous = true
			continue
		}
		out[sid] = x
	}
	return out
}

// repairRestoreExceptionFields finds the files of archive EXCEPTION rows that were written without mapping the error record's own port/server type
// and re-derives the error events of those files from the mirror. Because the identities come from the archive key, rows change in place
// (ReplacingMergeTree(received_at)); no row is added, no row is deleted. Returns: the number of files re-derived.
func (gm *GuardiumManager) repairRestoreExceptionFields(ctx context.Context) int {
	if !gm.mirrorTableExists(ctx, "ga_gdm_exception") {
		return 0
	}
	// Missing: port or server type is empty in the report row, filled in the mirror's error record.
	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT g.source_file, any(g.source)
		FROM global_db_activity_logs AS g
		WHERE g.request_type = 'EXCEPTION' AND startsWith(g.source, 'restore:') AND g.source_file != ''
		  AND (g.client_port = '' OR g.server_port = '' OR g.server_type = '')
		  -- yalnız satırın en son sürümü (birleşmemiş eski sürüm onarılmış dosyayı her turda yeniden seçtirmesin)
		  AND (g.log_id, g.received_at) IN (
			SELECT log_id, max(received_at) FROM global_db_activity_logs
			WHERE request_type = 'EXCEPTION' AND startsWith(source, 'restore:') GROUP BY log_id)
		  AND g.source_file IN (
			SELECT _archive_file FROM ga_gdm_exception
			WHERE `+nz("SOURCE_PORT")+` != '' OR `+nz("TARGET_PORT")+` != '' OR `+nz("DB_PROTOCOL")+` != '')
		GROUP BY g.source_file
		ORDER BY g.source_file
		LIMIT 500`)
	if err != nil {
		log.Printf("[restore-repair] could not read the files of the missing error rows: %v", err)
		return 0
	}
	type fileRef struct{ file, device string }
	var files []fileRef
	for rows.Next() {
		var f, src string
		if err := rows.Scan(&f, &src); err == nil && f != "" {
			files = append(files, fileRef{file: f, device: strings.TrimPrefix(src, "restore:")})
		}
	}
	rows.Close()
	if len(files) == 0 {
		return 0
	}
	if err := gm.ensureFidelityColumns(ctx); err != nil {
		log.Printf("[restore-repair] extra columns: %v", err)
		return 0
	}
	hasCtx := gm.ensureSessionCtxView(ctx)
	done := 0
	for _, f := range files {
		if ctx.Err() != nil {
			break
		}
		excMeta := gm.sqlMetaColsFor(ctx, f.file, "hatalar", nz("e.SQL_STRING"), nz("e.DB_PROTOCOL"), "FROM ga_gdm_exception AS e\nWHERE e._archive_file = '"+escapeCH(f.file)+"'", "", "")
		if err := gm.Repo.Conn.Exec(sqlMetaContext(ctx), exceptionInsertSQLWith(f.device, f.file, excSQLOpts{hasCtx: hasCtx, errorCause: gm.mirrorHasColumn(ctx, "ga_gdm_exception", "ERROR_CAUSE"), sqlMeta: excMeta})); err != nil {
			log.Printf("[restore-repair] %s: could not re-derive the error events: %v", f.file, err)
			continue
		}
		done++
	}
	if done > 0 {
		log.Printf("[restore-repair] the error events of %d archive files were re-derived with their own port/server type fields", done)
		InvalidateReportExecCache()
	}
	return done
}

// ensureSessionCtxView builds the ga_session_ctx view (GDM_SESSION x GDM_ACCESS mirror); false if there is no mirror.
func (gm *GuardiumManager) ensureSessionCtxView(ctx context.Context) bool {
	if !gm.mirrorTableExists(ctx, "ga_gdm_session", "ga_gdm_access") {
		return false
	}
	view := fixNZ(strings.ReplaceAll(gm.sessionCtxViewSQL(ctx), "nz_(", "ifNull(nullIf("))
	if err := gm.Repo.Conn.Exec(ctx, view); err != nil {
		log.Printf("[restore-derive] session context view: %v", err)
		return false
	}
	return true
}

// runRestoreFieldRepair repairs the incomplete archive rows: first the error events, then the Full SQL rows of the same sessions. In a cluster only a single
// worker runs it (the restore scheduler's lock); it does not run while a restore wait (DR) is in effect.
func (gm *GuardiumManager) runRestoreFieldRepair(ctx context.Context, trigger string) {
	if restoreHold(ctx, gm.getDB(), "Guardium restore field repair") {
		return
	}
	// The lock is shared with the per-minute scheduler round: if it is mid-round, it is retried at short intervals (it used to collide with the first round at startup).
	var release func()
	for attempt := 0; ; attempt++ {
		rel, ok, err := clusterTryLock(ctx, gm.getDB(), lockRestoreSched)
		if err == nil && ok {
			release = rel
			break
		}
		if attempt >= 20 || ctx.Err() != nil {
			log.Printf("[restore-repair] %s: could not acquire the lock, the repair is left to the next restore (%v)", trigger, err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(7 * time.Second):
		}
	}
	defer release()
	t0 := time.Now()
	files := gm.repairRestoreExceptionFields(ctx)
	if files > 0 {
		log.Printf("[restore-repair] %s: %d files (error events) re-derived (%s)", trigger, files, time.Since(t0).Round(time.Millisecond))
	}
	gm.completeRestoreSessionFields(ctx, "repair:"+trigger, true)
}
