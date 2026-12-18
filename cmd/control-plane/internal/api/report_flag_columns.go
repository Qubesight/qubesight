// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/cmdclass"
)

// Stored flag columns (2.0.139). Report filters read the wide sql_query per row (~1.1 KB/row): for small results like "is there SQL", "failed?",
// "command class". These four columns are derived from the raw columns AT INSERT TIME (MATERIALIZED):
//
//	has_sql       sql_query has a non-whitespace character        (== match(sql_query, '\S'))
//	has_object    objects is filled                               (raw column; for the effective object see flagScope)
//	is_failed     succeeded FALSE/PARTIAL or error text filled    (== reportOutcomeCond)
//	command_class command class with the built-in rules, from the raw verb   (== commandClassExprWith("verb"), WITHOUT administrator assignments)
//
// Correctness never depends on the backfill: a MATERIALIZED column is computed at read time with the same expression if there is no disk file in the parts before it was added.
// The backfill (MATERIALIZE COLUMN, report_flag_backfill.go) only speeds up reading.
//
// A stored column is used only under these conditions (flagScope), otherwise today's computed expression runs:
//   - all four columns exist and their comment (COMMENT) is this version's signature (if the built-in command table changed the signature changes, the stored value would stay old);
//   - has_sql and is_failed depend only on the raw columns: unconditionally true;
//   - has_object / command_class depend on the EFFECTIVE object/verb: in restore rows the effective value comes from the mapping (joinGet). If there is no
//     row that needs the mapping the effective value is the raw column; otherwise the old expression is used. command_class is additionally used when there is no administrator assignment.
//
// The columns are added not in init.sql but at startup (EnsureFlagColumns): the class expression is produced from the command table in Go; that is the single source.

const flagColumnVersion = "qs-flags-v1"

const (
	flagHasSQLExpr    = `toUInt8(notEmpty(trimBoth(translate(sql_query, '\t\n\f\r', '    '))))`
	flagHasObjectExpr = `toUInt8(notEmpty(objects))`
	flagIsFailedExpr  = `toUInt8(match(toString(succeeded), '^(FALSE|PARTIAL)$') OR notEmpty(trimBoth(toString(error))))`
)

// builtinCommandClassExpr: the command class with the built-in rules (without administrator assignments); the verb is the raw "verb" column.
func builtinCommandClassExpr() string {
	table := chClassTable(cmdclass.Rules)
	return "arrayElement(arrayMap(_qs_v -> " + commandClassOf("_qs_v", table) + ", [" + opVerbOfWith(table, "verb") + "]), 1)"
}

// flagColumnSpecs: (name, type, expression) triples.
func flagColumnSpecs() [][3]string {
	return [][3]string{
		{"has_sql", "UInt8", flagHasSQLExpr},
		{"has_object", "UInt8", flagHasObjectExpr},
		{"is_failed", "UInt8", flagIsFailedExpr},
		{"command_class", "LowCardinality(String)", builtinCommandClassExpr()},
	}
}

// flagSignature: the signature of the expressions; stored in the column comment.
func flagSignature() string {
	h := sha256.New()
	for _, s := range flagColumnSpecs() {
		h.Write([]byte(s[0] + "\x00" + s[1] + "\x00" + s[2] + "\x00"))
	}
	return flagColumnVersion + ":" + hex.EncodeToString(h.Sum(nil))[:16]
}

func flagColumnDDL(s [3]string) string {
	return "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS " + s[0] + " " + s[1] + " MATERIALIZED " + s[2] +
		" COMMENT '" + flagSignature() + "'"
}

// EnsureFlagColumns: adds the columns (idempotent, metadata only; in a cluster to the replicated table from a single node). The old binary does not know the columns and
// continues to insert/read without them (a MATERIALIZED column is not in the INSERT list).
func EnsureFlagColumns(ctx context.Context, conn driver.Conn) bool {
	for _, s := range flagColumnSpecs() {
		if err := conn.Exec(ctx, flagColumnDDL(s)); err != nil {
			log.Printf("[report-flags] could not add %s (permission/schema): %v", s[0], err)
			return false
		}
	}
	return flagColumnsPresent(ctx, conn)
}

// flagColumnsPresent: all four columns exist, are MATERIALIZED and the signature is current.
func flagColumnsPresent(ctx context.Context, conn driver.Conn) bool {
	rows, err := conn.Query(ctx, `SELECT name, default_kind, comment FROM system.columns
		WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND name IN ('has_sql','has_object','is_failed','command_class')`)
	if err != nil {
		return false
	}
	defer rows.Close()
	sig, n := flagSignature(), 0
	for rows.Next() {
		var name, kind, comment string
		if rows.Scan(&name, &kind, &comment) != nil {
			return false
		}
		if kind != "MATERIALIZED" || comment != sig {
			return false
		}
		n++
	}
	return n == 4
}

var flagCapCache sync.Map // *GuardiumManager -> flagCap

type flagCap struct {
	ok bool
	at time.Time
}

// flagColumns: whether the columns are usable. A positive result is permanent; a negative result is asked again every 30 s (at startup the ALTER may pass later).
func (gm *GuardiumManager) flagColumns(ctx context.Context) bool {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return false
	}
	if v, ok := flagCapCache.Load(gm); ok {
		if c := v.(flagCap); c.ok || time.Since(c.at) < 30*time.Second {
			return c.ok
		}
	}
	ok := flagColumnsPresent(ctx, gm.Repo.Conn)
	flagCapCache.Store(gm, flagCap{ok: ok, at: time.Now()})
	return ok
}

// flagScope: which stored columns can be used for this request.
type flagScope struct {
	SQL, Failed   bool // unconditional (raw column)
	Object, Class bool // if the effective value is the raw column (no restore row that needs the mapping; for the class no separate assignment)
}

// flagScope computes. The row query that needs the mapping runs with narrow columns (source, meta_resolved, verb, construct_id) and stops at the first row.
// It comes from the cache once within a request (memoDo) and for a short time across requests (flagScopeTTL); a risk row added later is caught in the race recheck AFTER the query
// (flagScopeFresh, no cache at all), i.e. the cache leaves only the "scope was thought wide" case to be rechecked once more,
// it gives no wrong result.
func (gm *GuardiumManager) flagScope(ctx context.Context) flagScope {
	return memoDo(ctx, "flagScope", func() flagScope { return gm.flagScopeShared(ctx) })
}

// flagScopeTTL: the longest life of the cross-request scope cache; it also drops at the start of restore/rehydrate and at every table generation change.
const flagScopeTTL = 10 * time.Second

// flagScopeGen: the event counter that can change the scope (restore/rehydrate starts writing, the table generation increases).
var flagScopeGen atomic.Int64

// invalidateFlagScope: drops the cached scope (restore, rehydrate, every write path that affects the scope).
func invalidateFlagScope() { flagScopeGen.Add(1) }

type flagScopeEntry struct {
	sc    flagScope
	at    time.Time
	gen   int64
	epoch int64
	ovr   int
}

var flagScopeCache sync.Map // *GuardiumManager -> flagScopeEntry

func (gm *GuardiumManager) flagScopeShared(ctx context.Context) flagScope {
	if !gm.flagColumns(ctx) {
		return flagScope{}
	}
	overrides, _ := currentCommandOverrides()
	gen, ep := flagScopeGen.Load(), tableStateEpoch.Load()
	if v, ok := flagScopeCache.Load(gm); ok {
		e := v.(flagScopeEntry)
		if e.gen == gen && e.epoch == ep && e.ovr == len(overrides) && time.Since(e.at) < flagScopeTTL {
			return e.sc
		}
	}
	sc, ok := gm.flagScopeProbe(ctx, true, true)
	if ok { // okunamayan (hata) kapsam saklanmaz
		flagScopeCache.Store(gm, flagScopeEntry{sc: sc, at: time.Now(), gen: gen, epoch: ep, ovr: len(overrides)})
	}
	return sc
}

// flagScopeUncached: uses no cache; the race recheck (executeQubesightReport) always calls this.
func (gm *GuardiumManager) flagScopeUncached(ctx context.Context) flagScope {
	sc, _ := gm.flagScopeProbe(ctx, true, true)
	return sc
}

// flagScopeProbe: two risk probes in a SINGLE statement (formerly two separate ClickHouse queries); only the ones requested are asked. ok=false: could not be read.
func (gm *GuardiumManager) flagScopeProbe(ctx context.Context, needObj, needClass bool) (flagScope, bool) {
	if !gm.flagColumns(ctx) {
		return flagScope{}, true
	}
	sc := flagScope{SQL: true, Failed: true}
	verbNeed := "startsWith(source, 'restore:')"
	objNeed := "startsWith(source, 'restore:') AND notEmpty(construct_id)"
	if guardiumEffectiveVerbExpr != legacyEffectiveVerbExpr { // resolved metadata is on
		verbNeed += " AND NOT (meta_resolved = 1 AND toString(verb) != '')"
	}
	if guardiumEffectiveObjectsExpr != legacyEffectiveObjectsExpr {
		objNeed += " AND NOT (meta_resolved = 1 AND objects != '')"
	}
	overrides, _ := currentCommandOverrides()
	needClass = needClass && len(overrides) == 0
	var parts []string
	probe := func(cond string) string {
		return "(SELECT count() FROM (SELECT 1 FROM global_db_activity_logs WHERE " + cond + " LIMIT 1))"
	}
	if needObj {
		parts = append(parts, probe(objNeed))
	}
	if needClass {
		parts = append(parts, probe(verbNeed))
	}
	if len(parts) == 0 {
		return sc, true
	}
	var objN, classN uint64
	dst := []any{}
	if needObj {
		dst = append(dst, &objN)
	}
	if needClass {
		dst = append(dst, &classN)
	}
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT "+strings.Join(parts, ", ")).Scan(dst...); err != nil {
		return sc, false // could not be read: the flag is not turned on (computed expressions are used)
	}
	sc.Object = needObj && objN == 0
	sc.Class = needClass && classN == 0
	return sc, true
}

// flagUnionSelect: the definition of the flag columns in the cold/hot union. The hot side passes the stored columns ("SELECT *" does not include MATERIALIZED
// columns); the cold side (Parquet files have no columns) computes the same meaning with the EFFECTIVE values, i.e. exactly like the old expressions.
func flagUnionHot() string { return ", has_sql, has_object, is_failed, command_class" }

func flagUnionCold() string {
	// has_sql: the stored column's expression (translate+trimBoth) makes a copy of sql_query per row; on the Parquet side there is no stored value and every row is computed.
	// match(), which gives the same meaning, makes no copy and stops at the first non-whitespace character (lab: 4.6 s against 12.0 s on a wide-row day).
	return ", toUInt8(match(sql_query, '\\\\S')) AS has_sql, toUInt8(notEmpty(" + guardiumEffectiveObjectsExpr + ")) AS has_object, " +
		flagIsFailedExpr + " AS is_failed, CAST(" + commandClassExpr() + ", 'LowCardinality(String)') AS command_class"
}

var _ = strings.TrimSpace

// Race protection: the stored has_object/command_class are used only while "there is no restore row that needs the mapping" (flagScope). If a restore row is added while the query
// is running the result could differ from the old expression. The solution: the scope is re-evaluated AFTER the query; if a flag that was used is no longer valid
// (a risk row appeared between the two checks) the response is discarded and the request runs again with computed expressions. If there is no risk row in either check
// no row visible to the query needs the mapping (unless a row is added and deleted between the two), i.e. the result is the same as the old expression.
// flagRaceHook: test only; produces an event between the query and the scope recheck.
var flagRaceHook func()

type flagUsageKey struct{}
type flagOffKey struct{}

type flagUsage struct {
	object, class bool
	// scopeMismatch: conditions that use the flag column were built but the source subquery does not select the columns; the request runs again with computed expressions.
	scopeMismatch bool
}

type raceBufferedResponse struct {
	w      http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (b *raceBufferedResponse) Header() http.Header { return b.w.Header() }
func (b *raceBufferedResponse) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}
func (b *raceBufferedResponse) Write(p []byte) (int, error) { return b.buf.Write(p) }
func (b *raceBufferedResponse) flush() {
	if b.status != 0 {
		b.w.WriteHeader(b.status)
	}
	_, _ = b.w.Write(b.buf.Bytes())
}

func (gm *GuardiumManager) executeQubesightReport(w http.ResponseWriter, r *http.Request, req GuardiumReportExecuteRequest, fromStr, toStr string,
	reportParams map[string]interface{}, fetchSize int, indexFrom int) {
	usage := &flagUsage{}
	br := &raceBufferedResponse{w: w}
	r1 := r.WithContext(context.WithValue(r.Context(), flagUsageKey{}, usage))
	gm.executeQubesightReportOnce(br, r1, req, fromStr, toStr, reportParams, fetchSize, indexFrom)
	if flagRaceHook != nil {
		flagRaceHook()
	}
	flagOff := usage.scopeMismatch
	if !flagOff && (usage.object || usage.class) {
		sc, ok := gm.flagScopeProbe(r.Context(), usage.object, usage.class) // probe of only the flags in use, uncached
		flagOff = !ok || (usage.object && !sc.Object) || (usage.class && !sc.Class)
	}
	if flagOff {
		ctx2 := context.WithValue(r.Context(), flagOffKey{}, true)
		gm.executeQubesightReportOnce(w, r.WithContext(ctx2), req, fromStr, toStr, reportParams, fetchSize, indexFrom)
		return
	}
	br.flush()
}
