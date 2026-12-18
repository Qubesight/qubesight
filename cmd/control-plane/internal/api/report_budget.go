// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// Report budget (2.0.140 lab round 2, F3): if a report statement exceeds the time or memory budget the user does not see a raw "500 context deadline exceeded"; they get a 504 and a
// bilingual notice saying what to do (error_code = report_timeout). Data is not affected: only that request is cut short.
// 2.0.141 (lab build 26, F-26-1): when the statement reads archived days the answer is 422 with its own notice (error_code = report_archive_range), see writeReportQueryError.

// reportBudgetExceeded: whether the error comes from the context time or ClickHouse's time/memory limit being exceeded.
func reportBudgetExceeded(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return true
	}
	m := err.Error()
	for _, k := range []string{"context deadline exceeded", "code: 159", "code: 241", "TIMEOUT_EXCEEDED", "MEMORY_LIMIT_EXCEEDED", "Timeout exceeded", "Memory limit"} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

// reportBudgetLoc: the text shown to the user when the budget is exceeded.
func reportBudgetLoc() Loc {
	return L("Rapor süre sınırı içinde bitmedi. Tarih aralığını daraltın ya da bir süzgeç ekleyin; veri etkilenmedi.",
		"The report did not finish within its time limit. Narrow the date range or add a filter; no data was affected.")
}

// reportArchiveBudgetLoc: the notice when a report that reads ARCHIVED days (the hot tier no longer holds them: retention or the disk guard dropped the months) did not finish within the
// ClickHouse memory/time limit (2.0.141 lab build 26, F-26-1). It says what happened and what to do, and that nothing partial was shown.
func reportArchiveBudgetLoc() Loc {
	return L("Seçilen tarih aralığı arşivlenmiş günlere uzanıyor ve sunucunun bellek/süre sınırı içinde bitmedi. Tarih aralığını daraltın (örneğin son 30 gün ya da tek bir ay) ya da bir süzgeç ekleyin; veri etkilenmedi, eksik ya da kısmi bir sayı gösterilmedi.",
		"The selected date range reaches into archived days and did not finish within the server's memory/time limit. Narrow the date range (for example the last 30 days or a single month) or add a filter; no data was affected and no partial figure was shown.")
}

// reportArchiveInScope: this request's statement reads archive files (the cold union replaced the table in it; days read from the table do not count).
func reportArchiveInScope(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	if coldUsed(ctx) {
		return true
	}
	if a, _ := ctx.Value(srcAcctKey{}).(*sourceAcct); a != nil && a.dec != nil && a.dec.archiveFiles {
		return true
	}
	return false
}

// askBudgetLoc: the notice of a question (assistant) that ran over the memory/time limit; a question's range is wide by nature and usually reaches archived days.
func askBudgetLoc() Loc {
	return L("Sorunun kapsadığı süre sunucunun bellek/süre sınırı içinde işlenemedi; büyük olasılıkla arşivlenmiş günlere uzanıyor. Soruyu daha kısa bir dönem için sorun (örneğin \"son 30 gün\" ya da tek bir ay); veri etkilenmedi, kısmi bir sayı gösterilmedi.",
		"The period of the question could not be processed within the server's memory/time limit; it most likely reaches into archived days. Ask for a shorter period (for example \"last 30 days\" or a single month); no data was affected and no partial figure was shown.")
}

// writeReportBudgetBody: the bilingual body shared by the budget answers.
func writeReportBudgetBody(w http.ResponseWriter, status int, code string, msg Loc) {
	writeJSON(w, status, map[string]any{"status": "failed", "error_code": code, "timed_out": true,
		"error": msg.TR, "detail": msg.TR, "error_en": msg.EN, "detail_en": msg.EN})
}

// writeReportQueryError: writes a report statement error. A budget overrun of a statement that reads ARCHIVED days is 422 + the archive notice (error_code report_archive_range: the request cannot be
// answered as asked, narrow it; no 5xx, no raw ClickHouse text); any other budget overrun is 504 + notice (report_timeout); other errors are 500 with the prefix.
func writeReportQueryError(w http.ResponseWriter, ctx context.Context, err error, trPrefix, enPrefix string) {
	if reportBudgetExceeded(ctx, err) {
		if reportArchiveInScope(ctx) {
			writeReportBudgetBody(w, http.StatusUnprocessableEntity, "report_archive_range", reportArchiveBudgetLoc())
			return
		}
		writeReportBudgetBody(w, http.StatusGatewayTimeout, "report_timeout", reportBudgetLoc())
		return
	}
	writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix(trPrefix, enPrefix, err))
}
