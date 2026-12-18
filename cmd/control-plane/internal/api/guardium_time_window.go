// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"math"
	"net/url"
	"time"
)

// Optional UTC bounds are shared by chart queries and CSV exports. Requiring
// both avoids silently exporting a different period from the visible chart.
func guardiumRequestedTimeWindow(query url.Values, start, end time.Time) (time.Time, time.Time, error) {
	fromText, toText := query.Get("from"), query.Get("to")
	if fromText == "" && toText == "" {
		return start, end, nil
	}
	if fromText == "" || toText == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("from ve to birlikte gerekli")
	}
	from, fromErr := time.Parse(time.RFC3339Nano, fromText)
	to, toErr := time.Parse(time.RFC3339Nano, toText)
	if fromErr != nil || toErr != nil || !from.Before(to) || to.Sub(from) > 3650*24*time.Hour || to.After(time.Now().Add(2*time.Minute)) {
		return time.Time{}, time.Time{}, fmt.Errorf("Geçersiz UTC zaman aralığı")
	}
	return from.UTC(), to.UTC(), nil
}

// Keep day views at source resolution. Wider views return about one screen's
// worth of points per device; zoomed windows are queried again at finer detail.
func guardiumSeriesBucketMinutes(start, end time.Time) int {
	span := end.Sub(start)
	if span <= 24*time.Hour {
		return 1
	}
	minutes := int(math.Ceil(span.Minutes() / 900))
	if minutes < 1 {
		return 1
	}
	if minutes > 525600 {
		return 525600
	}
	return minutes
}
