// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/cmdclass"
	"github.com/qubesight/control-plane/internal/db"
)

// additionalInfoRecheck is how often, while the additional_info column is absent, to check whether the column was added later (the DBA package was run).
const additionalInfoRecheck = 5 * time.Minute

// refreshAdditionalInfoColumn writes to w.additionalInfo whether the additional_info column exists in the event table. If force it checks immediately, otherwise only while the column is absent and
// additionalInfoRecheck after the last check (while the column exists no query is made on every tick). If it cannot be checked (a query error) it continues with the old INSERT.
func (w *IngestionWorker) refreshAdditionalInfoColumn(ctx context.Context, force bool) {
	if w.isolated || w.chConn == nil {
		return
	}
	if !force && (w.additionalInfo.Load() || time.Since(w.aiCheckedAt) < additionalInfoRecheck) {
		return
	}
	w.aiCheckedAt = time.Now()
	has := db.HasAdditionalInfoColumn(ctx, w.chConn)
	if has != w.additionalInfo.Load() {
		if has {
			log.Printf("[worker] additional_info column found: unmapped alert template keys will be written to the table")
		} else {
			log.Printf("[worker] no additional_info column: unmapped alert template keys will not be written to the table (the raw text stays in raw_payload)")
		}
	}
	w.additionalInfo.Store(has)
}

// disableAdditionalInfo, when the INSERT is rejected because of the column (the column was removed), goes back to the old INSERT and resets the next check so that it happens immediately.
func (w *IngestionWorker) disableAdditionalInfo(cause error) {
	log.Printf("[worker] the additional_info column cannot be used, falling back to the old INSERT: %v", cause)
	w.additionalInfo.Store(false)
	w.aiCheckedAt = time.Time{}
}

// directCategory is the query type of an event within the scope of the "write direct" rule: the SQL is not parsed (no AST). In order: a correlation alert without SQL -> ALERT;
// a MongoDB command (cheap text classification) -> its type; if Vector's hint is a category name, that; if the hint is a verb ("SET", "BEGIN") or
// UNKNOWN then the verb, otherwise the start of the SQL is classified from the table at read time (internal/cmdclass); if none apply UNKNOWN.
func directCategory(raw *RawLog) string {
	if raw.RequestType == "GUARDIUM_ALERT" && strings.TrimSpace(raw.SqlQuery) == "" {
		return "ALERT"
	}
	if cat, _, ok := classifyMongoCommand(raw.SqlQuery, strings.ToUpper(raw.ServerType)); ok {
		return cat
	}
	if q := strings.ToUpper(strings.TrimSpace(raw.QueryType)); q != "" && q != "UNKNOWN" {
		if slices.Contains(cmdclass.WorkerCategories, q) {
			return q
		}
		if c := cmdclass.WorkerCategory(cmdclass.OpClass(q)); c != "" {
			return c
		}
	}
	return keywordCategory(raw.SqlQuery)
}
