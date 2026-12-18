// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// With a cloud identity (keyless) the ClickHouse S3() expression carries only the address and error masking does not corrupt the message.
func TestChS3RefAndMaskSecretWithoutKeys(t *testing.T) {
	if got := chS3Ref("https://s3.us-east-1.amazonaws.com/b/backups/clickhouse/x/", "", ""); got != "S3('https://s3.us-east-1.amazonaws.com/b/backups/clickhouse/x/')" {
		t.Fatalf("anahtarsız S3() = %s", got)
	}
	if got := chS3Ref("http://minio:9000/b/x/", "ak", "sk"); got != "S3('http://minio:9000/b/x/', 'ak', 'sk')" {
		t.Fatalf("anahtarlı S3() = %s", got)
	}
	if got := maskSecret("Access Denied", ""); got != "Access Denied" {
		t.Fatalf("boş anahtarla maske iletiyi bozdu: %q", got)
	}
	if got := maskSecret("bad key s3cr3t", "s3cr3t"); got != "bad key ***" {
		t.Fatalf("maske = %q", got)
	}
}
