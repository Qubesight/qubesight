// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/reportdelivery"
	"strconv"
	"time"
)

const deliveryPDFMaxRows = 2000 // most rows in the PDF table (all in the CSV)

const deliveryPDFMaxCols = 12 // most columns in the PDF table (all in the CSV)

// ReportDelivery is a delivery definition (API view).
type ReportDelivery struct {
	ID          int64                     `json:"id"`
	Name        string                    `json:"name"`
	ReportName  string                    `json:"report_name"`
	Params      []GuardiumReportParamItem `json:"params"`
	Search      string                    `json:"search"`
	Columns     []string                  `json:"columns"`
	SortColumn  string                    `json:"sort_column"`
	SortOrder   string                    `json:"sort_order"`
	Window      string                    `json:"window"`
	Schedule    reportdelivery.Schedule   `json:"schedule"`
	TimeZone    string                    `json:"time_zone"`
	Recipients  []string                  `json:"recipients"`
	Formats     []string                  `json:"formats"`
	LinkTTLDays int                       `json:"link_ttl_days"`
	LinkBaseURL string                    `json:"link_base_url"`
	SkipEmpty   bool                      `json:"skip_empty"`
	Message     string                    `json:"message"`
	Enabled     bool                      `json:"enabled"`

	CreatedBy  string      `json:"created_by"`
	CreatedAt  time.Time   `json:"created_at"`
	UpdatedBy  string      `json:"updated_by"`
	UpdatedAt  time.Time   `json:"updated_at"`
	NextRunAt  *time.Time  `json:"next_run_at,omitempty"`
	LastRunAt  *time.Time  `json:"last_run_at,omitempty"`
	LastStatus string      `json:"last_status"`
	LastError  string      `json:"last_error,omitempty"`
	LastRows   int64       `json:"last_rows"`
	RetryCount int         `json:"retry_count"`
	Running    bool        `json:"running,omitempty"`
	Upcoming   []time.Time `json:"upcoming,omitempty"`
}

// pickColumns matches the columns selected in the delivery with the columns the report returns (exactly or as a cleaned key). If there is no selection or none
// matches all the columns of the report are used.
func pickColumns(available, wanted []string) []string {
	if len(wanted) == 0 {
		return append([]string(nil), available...)
	}
	byKey := map[string]string{}
	for _, c := range available {
		byKey[c] = c
		if k := sanitizeReportColumnKey(c); k != "" {
			if _, ok := byKey[k]; !ok {
				byKey[k] = c
			}
		}
	}
	var out []string
	used := map[string]bool{}
	for _, w := range wanted {
		c, ok := byKey[w]
		if !ok {
			c, ok = byKey[sanitizeReportColumnKey(w)]
		}
		if ok && !used[c] {
			used[c] = true
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), available...)
	}
	return out
}

// AlertCatReport: the "Report alarm" category (in the alarm list, in e-mail and in SIEM).
const AlertCatReport = "report_alert"

type raDefKey struct{}

type raDefOverride struct {
	name string
	def  *ReportDefinition
}

func reportDefOverrideFrom(ctx context.Context, name string) (*ReportDefinition, bool) {
	o, ok := ctx.Value(raDefKey{}).(*raDefOverride)
	if !ok || o == nil || o.def == nil || o.name != reportNameKey(name) {
		return nil, false
	}
	cp := *o.def
	return &cp, true
}

// raWindowText is the readable [from, to) window in the alert's time zone, in the house date shape of lang.
func raWindowText(from, to time.Time, loc *time.Location, lang string) string {
	f, t := from.In(loc), to.In(loc)
	return humantime.DateTime(f, lang) + " – " + humantime.DateTime(t, lang) + " " + t.Format("MST")
}

func raNum(v float64) string {
	if v == float64(int64(v)) && v < 1e15 && v > -1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// num writes the number with the language's thousands separator.
func (t deliveryText) num(n int) string { return t.numU(uint64(max(n, 0))) }

// numU writes the unsigned number with the language's thousands separator (EN: 6,434; TR: 6.434).
func (t deliveryText) numU(n uint64) string {
	if t.lang() == "en" {
		return formatNumberWithCommas(n)
	}
	return formatNumberWithDots(n)
}
