// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// MinIO is optional: on an install with no address given and the profile off it is not listed at all (previously the worker's server was probed and
// "MinIO is down" appeared); if the profile is on the service name, if MINIO_ADDR exists that is used.
func TestMinioComponentOnlyWhenConfigured(t *testing.T) {
	find := func() (Component, bool) {
		for _, c := range (&Assurance{}).Components() {
			if c.ID == "minio" {
				return c, true
			}
		}
		return Component{}, false
	}
	t.Setenv("WORKER_URL", "http://qubesight_worker:8088")
	t.Setenv("MINIO_ADDR", "")
	t.Setenv("QUBESIGHT_PROFILES", "restore,updater")
	if c, ok := find(); ok {
		t.Fatalf("MinIO yapılandırılmamışken listelenmemeli: %+v", c)
	}
	t.Setenv("QUBESIGHT_PROFILES", "restore, minio")
	if c, ok := find(); !ok || c.Endpoint != "minio:9000" {
		t.Fatalf("minio profili açıkken servis adı beklenir: %+v %v", c, ok)
	}
	t.Setenv("MINIO_ADDR", "s3.local:9100")
	if c, ok := find(); !ok || c.Endpoint != "s3.local:9100" {
		t.Fatalf("MINIO_ADDR kullanılmalı: %+v %v", c, ok)
	}
}
