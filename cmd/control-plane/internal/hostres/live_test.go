// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package hostres

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// Proof of measurement in a real Linux container (with the worker's mounts): skipped unless QUBESIGHT_HOSTRES_LIVE=1.
//
//	GOOS=linux go test -c -o hostres.test . && docker run --rm -v /proc:/hostfs/proc:ro -v <dir>:/hostfs/data:ro \
//	  -e QUBESIGHT_HOSTRES_LIVE=1 -e QUBESIGHT_HOST_PROC=/hostfs/proc -e QUBESIGHT_HOST_PATHS=data ... ./hostres.test -test.run TestLiveSample -test.v
func TestLiveSample(t *testing.T) {
	if os.Getenv("QUBESIGHT_HOSTRES_LIVE") != "1" {
		t.Skip("QUBESIGHT_HOSTRES_LIVE=1 değil")
	}
	c := NewCollector(os.Getenv(EnvPaths), os.Getenv(EnvProc))
	c.Sample(time.Now())
	time.Sleep(2 * time.Second)
	s := c.Sample(time.Now())
	raw, _ := json.MarshalIndent(s, "", "  ")
	t.Logf("snapshot:\n%s", raw)
	if !s.Available || s.Memory == nil || s.Memory.Total == 0 || s.CPU == nil {
		t.Fatalf("ölçüm yok: %+v", s)
	}
	if os.Getenv(EnvProc) != "" && (!s.HostProc || s.Memory.Source != SourceHost) {
		t.Fatalf("host /proc tercih edilmedi: %+v", s.Memory)
	}
	if os.Getenv(EnvPaths) != "" && !hasData(s) {
		t.Fatalf("veri diski yok: %+v", s.Disks)
	}
}

func hasData(s Snapshot) bool { _, ok := s.DataDisk(); return ok }
