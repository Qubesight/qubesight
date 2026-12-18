// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"reflect"
	"testing"
	"time"
)

func TestParseMissingParameters(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "single parameter",
			input:    "create_online_report: One or more report parameters missing - HostnameLike One or more report parameter is missing",
			expected: []string{"HostnameLike"},
		},
		{
			name:     "multiple comma separated parameters - user case",
			input:    "create_online_report: One or more report parameters missing - fullsql,dbusername,source One or more report parameter is missing",
			expected: []string{"fullsql", "dbusername", "source"},
		},
		{
			name:     "parameters with spaces around comma",
			input:    "One or more report parameters missing - fullsql, dbusername , source",
			expected: []string{"fullsql", "dbusername", "source"},
		},
		{
			name:     "parameter is missing singular",
			input:    "One or more report parameter is missing - DBUser",
			expected: []string{"DBUser"},
		},
		{
			name:     "empty error",
			input:    "",
			expected: nil,
		},
		{
			name:     "unrelated error",
			input:    "Guardium connection timeout",
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := parseMissingParameters(tt.input)
			if !reflect.DeepEqual(actual, tt.expected) {
				t.Errorf("parseMissingParameters(%q) = %v, want %v", tt.input, actual, tt.expected)
			}
		})
	}
}

func TestIsDateTimeParam(t *testing.T) {
	tests := []struct {
		param    string
		expected bool
	}{
		{"SS", true},
		{"SE", true},
		{"TS", true},
		{"time", true},
		{"date", true},
		{"Timestamp", true},
		{"SessionStart", true},
		{"SessionEnd", true},
		{"StartTime", true},
		{"EndTime", true},
		{"FromDate", true},
		{"ToDate", true},
		{"SqlTimestamp", true},
		{"event_date", true},
		{"HostnameLike", false},
		{"ClientIP", false},
		{"ServerIP", false},
		{"DBUser", false},
		{"FullSQL", false},
		{"source", false},
		{"response_time", false},
		{"duration", false},
	}

	for _, tt := range tests {
		t.Run(tt.param, func(t *testing.T) {
			if actual := isDateTimeParam(tt.param); actual != tt.expected {
				t.Errorf("isDateTimeParam(%q) = %v, want %v", tt.param, actual, tt.expected)
			}
		})
	}
}

func TestDefaultParamValue(t *testing.T) {
	if defaultParamValue("SS") != "2026-01-01 00:00:00" {
		t.Errorf("defaultParamValue(SS) = %s, want 2026-01-01 00:00:00", defaultParamValue("SS"))
	}
	if defaultParamValue("ClientIP") != "%" {
		t.Errorf("defaultParamValue(ClientIP) = %s, want %%", defaultParamValue("ClientIP"))
	}
}

func TestNormalizeGuardiumDateUsesEventInstantInUTC(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "Istanbul browser offset",
			in:   "2026-09-13T21:52:00+03:00",
			want: "2026-09-13 18:52:00",
		},
		{
			name: "UTC browser value",
			in:   "2026-09-13T18:52:00.000Z",
			want: "2026-09-13 18:52:00",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeGuardiumDate(tt.in, time.Time{}); got != tt.want {
				t.Fatalf("normalizeGuardiumDate(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}

	defaultAt := time.Date(2026, 9, 14, 21, 0, 0, 0, time.FixedZone("TRT", 3*60*60))
	if got := normalizeGuardiumDate("", defaultAt); got != "2026-09-14 18:00:00" {
		t.Fatalf("default instant = %q, want UTC", got)
	}
}
