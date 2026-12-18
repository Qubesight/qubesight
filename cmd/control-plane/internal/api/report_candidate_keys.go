// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/qubesight/control-plane/internal/chmem"
)

// candidateKeyListMax: the largest number at which candidate keys are embedded in the query text as a constant list (anything larger stays on the old inner query path).
var candidateKeyListMax = 3000

// candidateKeyScans: the number of candidate key scans (test and observation).
var candidateKeyScans atomic.Int64

type candidateKey struct {
	ms int64
	id uuid.UUID
}

type candidateKeys []candidateKey

// sqlList: "(fromUnixTimestamp64Milli(ms), toUUID('...')), ...".
func (k candidateKeys) sqlList() string {
	var b strings.Builder
	for i, c := range k {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "(fromUnixTimestamp64Milli(%d),toUUID('%s'))", c.ms, c.id.String())
	}
	return b.String()
}

// candidateKeyList: the same candidate scan as the page query's inner query (FINAL-less candidate source, DISTINCT key, same order and limit), once.
func (gm *GuardiumManager) candidateKeyList(ctx context.Context, whereSQL, orderClause string, limit int, args []interface{}) (candidateKeys, error) {
	if constFalseWhere(whereSQL) || coldSourceConstFalse(ctx) {
		return nil, nil // the condition or the source is constant false (pruning left no day): the result is exactly empty, ClickHouse is not asked
	}
	candidateKeyScans.Add(1)
	q := fmt.Sprintf("SELECT DISTINCT sql_timestamp, log_id FROM "+coldCandidateTable+" WHERE %s ORDER BY %s LIMIT %d SETTINGS optimize_read_in_order = 1", whereSQL, orderClause, limit)
	rows, err := gm.Repo.Conn.Query(chmem.Threads(ctx, 4), coldSQL(ctx, q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out candidateKeys
	for rows.Next() {
		var ts timeValue
		var id uuid.UUID
		if err := rows.Scan(&ts.t, &id); err != nil {
			return nil, err
		}
		out = append(out, candidateKey{ms: ts.t.UnixMilli(), id: id})
	}
	return out, rows.Err()
}

type timeValue struct{ t time.Time }

// constFalseWhere: true if the WHERE expression itself is the constant "0" (other forms are not parsed: a query that cannot be sure is run).
func constFalseWhere(where string) bool { return strings.TrimSpace(where) == "0" }

// coldSourceConstFalse: true if all branches of the source subquery in the context are constant false (a hot-only pruned source "... WHERE 0").
func coldSourceConstFalse(ctx context.Context) bool {
	st, _ := ctx.Value(coldQueryKey{}).(*coldQueryState)
	if st == nil || st.sub == "" {
		return false
	}
	for _, arm := range strings.Split(st.sub, coldHotSep) {
		arm = strings.TrimSpace(arm)
		if !strings.HasSuffix(arm, " WHERE 0") && !strings.HasSuffix(arm, " AND 0") {
			return false
		}
	}
	return true
}
