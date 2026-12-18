// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"reflect"
	"testing"
)

func TestParseManagedUnitRowsWrappedResponse(t *testing.T) {
	data := []byte(`{"data":{"managed_units":[{"unit_host":"app-node-01","ip":"192.0.2.9","unit_type":"app-node","online":true}]}}`)
	rows := parseManagedUnitRows(data)
	if len(rows) != 1 {
		t.Fatalf("got %d managed units, want 1", len(rows))
	}
	if got := managedUnitString(rows[0], "Unit Host"); got != "app-node-01" {
		t.Fatalf("unit host = %q", got)
	}
	if got := managedUnitString(rows[0], "Type", "Unit Type"); got != "app-node" {
		t.Fatalf("unit type = %q", got)
	}
	if !managedUnitOnline(rows[0]) {
		t.Fatal("expected app-node online status")
	}
}

func TestParseStapHostsWrappedAndTextResponses(t *testing.T) {
	tests := []struct {
		name string
		data string
		want []string
	}{
		{name: "wrapped JSON", data: `{"data":{"staps":[{"STAP Host":"192.0.2.20"},{"stap_host":"192.0.2.21"}]}}`, want: []string{"192.0.2.20", "192.0.2.21"}},
		{name: "text response", data: `{"Message":"staps: stap host = 192.0.2.22\\nok"}`, want: []string{"192.0.2.22"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseStapHosts([]byte(tt.data)); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseStapHosts() = %#v, want %#v", got, tt.want)
			}
		})
	}
}
