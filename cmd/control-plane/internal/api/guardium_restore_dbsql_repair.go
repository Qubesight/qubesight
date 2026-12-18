// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
)

// repairRestoreDBSQLFile brings the Full SQL (DB_SQL) rows previously restored from an archive file to the 2.0.101 mapping:
//
//   - SQL metadata (query_category, affected_columns; affected_tables/objects if there is no Guardium object): with the live path's parser,
//     only on rows whose query_category is empty (old restore) and that have SQL text. If Guardium's own tables/objects are filled they are kept.
//   - E6: the unsourced session_ignored value on a row whose session record is not in the mirror is emptied (the old path wrote 'No').
//
// A re-restore does NOT FIX these rows: the Go path counts existing log_ids as duplicates and skips them (dup). All other columns of the row are kept
// (SELECT g.* REPLACE), log_id/sql_timestamp stay the same, received_at is renewed (the dashboard rule 04898570 does not double count). Returns: rows written.
func (gm *GuardiumManager) repairRestoreDBSQLFile(ctx context.Context, file string) (uint64, error) {
	f := "'" + escapeCH(file) + "'"
	src := "(SELECT * FROM global_db_activity_logs WHERE request_type = 'DB_SQL' AND source_file = " + f +
		" ORDER BY received_at DESC LIMIT 1 BY log_id)"
	hasCtx := gm.ensureSessionCtxView(ctx)
	orphan := "0"
	if hasCtx {
		orphan = "(g.session_ignored != '' AND g.session_id NOT IN (SELECT session_id FROM ga_session_ctx))"
	}
	metaNeed := "(g.query_category = '' AND g.sql_query != '')"
	m, err := gm.loadSQLMeta(ctx, "g.sql_query", "g.server_type", "FROM "+src+" AS g WHERE "+metaNeed)
	if err != nil {
		return 0, fmt.Errorf("SQL üst verisi: %w", err)
	}
	repl := []string{"now64(3) AS received_at"}
	for _, c := range m.cols("g.sql_query", "g.affected_tables", "g.objects") {
		repl = append(repl, "if("+metaNeed+", "+c.expr+", g."+c.col+") AS "+c.col)
	}
	repl = append(repl, "if("+orphan+", '', g.session_ignored) AS session_ignored")
	need := metaNeed
	if len(m.hashes) == 0 {
		need = "0"
	}
	where := "(" + need + ") OR " + orphan
	var n uint64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM "+src+" AS g WHERE "+where).Scan(&n); err != nil {
		return 0, fmt.Errorf("aday sayımı: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	q := "INSERT INTO global_db_activity_logs\nSELECT g.* REPLACE (" + strings.Join(repl, ", ") + ")\nFROM " + src + " AS g\nWHERE " + where
	if err := gm.Repo.Conn.Exec(sqlMetaContext(ctx), q); err != nil {
		return 0, fmt.Errorf("yeniden yazma: %w", err)
	}
	return n, nil
}
