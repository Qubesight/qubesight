// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The error of a question's data query (2.0.141, lab build 15). The question pipeline has two kinds of failure: the model's plan call and the ClickHouse query that follows. A one-year scan that hit
// ClickHouse's memory or time limit came out of the chat as "The provider did not answer in time: check the address or raise the timeout." (the text for a model provider's timeout); the Ask screen showed
// the database's raw text. Both now say what happened and what to do: narrow the time range.

import (
	"context"
	"errors"
	"net"
	"strings"
)

var (
	errAskQueryMemory = errL("Sorunun veri sorgusu veritabanının bellek sınırına takıldı; zaman aralığını daraltıp (örneğin \"son 7 gün\") yeniden deneyin.",
		"The data query for this question hit the database's memory limit; narrow the time range (for example \"last 7 days\") and try again.")
	errAskQueryTimeout = errL("Sorunun veri sorgusu süre sınırında bitmedi; zaman aralığını daraltıp (örneğin \"son 7 gün\") yeniden deneyin.",
		"The data query for this question did not finish in time; narrow the time range (for example \"last 7 days\") and try again.")
)

// askQueryFailed turns an error of the data query into a bilingual query-side message. An error that already carries its own bilingual text (no filter, a window that does not overlap...) and an error
// of a cancelled or timed-out turn (the caller says that itself) are left as they are. Any other failure of the data query says it was the query, with the database's text after it.
// The original error stays in the chain (errors.Is still finds it).
func askQueryFailed(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	var lt locText
	if errors.As(err, &lt) {
		return err
	}
	low := strings.ToLower(err.Error())
	var ne net.Error
	switch {
	case strings.Contains(low, "code: 241") || strings.Contains(low, "memory_limit_exceeded") || strings.Contains(low, "memory limit"):
		return wrapLocErr(errAskQueryMemory, err)
	case strings.Contains(low, "code: 159") || strings.Contains(low, "timeout_exceeded") || strings.Contains(low, "timeout exceeded") || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &ne) && ne.Timeout()) || strings.Contains(low, "i/o timeout"):
		return wrapLocErr(errAskQueryTimeout, err)
	}
	return &locErr{tr: "Sorunun veri sorgusu çalışmadı (" + trunc(err.Error(), 200) + "); zaman aralığını daraltıp yeniden deneyin.",
		en: "The data query for this question failed (" + trunc(err.Error(), 200) + "); narrow the time range and try again.", cause: err}
}

// wrapLocErr keeps the bilingual text of base and the original error as its cause.
func wrapLocErr(base, cause error) error {
	var le *locErr
	if errors.As(base, &le) {
		return &locErr{tr: le.tr, en: le.en, cause: cause}
	}
	return base
}
