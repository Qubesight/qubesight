// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"
)

// The silence of records without identity that appear under the stream name does not count as silence if the same stream continues to bring other servers; if the stream
// has stopped completely it stays silent.
func TestMarkLiveStreams(t *testing.T) {
	assets := []AssetHealth{
		{Asset: "kafka:raw-db-logs", Status: "silent", AuditOffSuspect: true},
		{Asset: "192.0.2.128", Status: "ok", Origins: []string{"kafka:raw-db-logs"}},
		{Asset: "kafka:dead-topic", Status: "silent"},
		{Asset: "10.0.0.9", Status: "silent", Origins: []string{"kafka:dead-topic"}},
		{Asset: "10.0.0.8", Status: "silent"}, // not a stream: not touched
	}
	markLiveStreams(assets)
	if a := assets[0]; a.Status != "inactive" || !a.StreamAlive || a.AuditOffSuspect {
		t.Fatalf("canlı akışın kimliksiz kayıtları sessiz sayılmamalı: %+v", a)
	}
	if assets[2].Status != "silent" || assets[2].StreamAlive {
		t.Fatalf("tamamen duran akış sessiz kalmalı: %+v", assets[2])
	}
	if assets[4].Status != "silent" {
		t.Fatalf("sunucu varlığı değişmemeli: %+v", assets[4])
	}
}
