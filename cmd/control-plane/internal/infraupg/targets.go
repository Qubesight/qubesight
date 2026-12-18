// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

// The image every service of the suite moves to. deploy/images.lock is the single source: each constant below must be a row of it, except the images QubeSight builds itself
// (ClickHouseTargetRef, MinIO, the derived PostgreSQL and restore helper: their identity is the signed record of the release and their BASE is a lock row)
// (node scripts/release/image-lock.mjs check reads this file; TestTargetRefsAreLocked does the same in Go), and the constants kept by the service packages
// (vectorup.TargetImage, clusternode.DefaultRedpandaImage, DefaultKeeperImage) are compared with these in their own tests.
const (
	// ClickHouseTargetRef and ClickHouseBaseRef live in chversion.go.
	VectorTargetRef   = "timberio/vector:0.64.0-alpine"
	RedpandaTargetRef = "docker.redpanda.com/redpandadata/redpanda:v26.2.8"
	KeeperTargetRef   = "clickhouse/clickhouse-keeper:26.8.65.19"
	EtcdTargetRef     = "quay.io/coreos/etcd:v3.5.37"
)

// MinIOTargetRef is the patched MinIO build of 2.0.141 (deploy/minio, docs/plans/VENDOR_IMAGES_2_0_141.md section 4.8). It is the product's own image, so it is
// not in deploy/images.lock; TestMinIOTargetMatchesTheStack keeps it equal to the reference of install.sh and of the vault code.
const MinIOTargetRef = "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4"

// MetadataDBTargetRef is the PostgreSQL image of a single server of 2.0.141: the Docker official postgres 16.x-alpine3.25 image of the lock (row postgres:16-alpine) with the Alpine
// packages upgraded and gosu replaced by su-exec (deploy/derived/postgres/Containerfile, docs/security/CVE_VENDOR_IMAGES_2_0_141.md). It is built by QubeSight, not in deploy/images.lock; its
// identity is the signed record of the release (internal/ownimages). The name carries no PostgreSQL mark on purpose (the PostgreSQL trademark policy needs approval for it in a product name).
const MetadataDBTargetRef = "qubesight/metadata-db:16.16-qs1"

// MetadataDBTargetLabel is what the screen shows as the PostgreSQL target.
const MetadataDBTargetLabel = "16.16 qs1"

// RestoreDBTargetRef is the Guardium-restore helper database (compose service restore-mysql): the official mysql 8.4 image of the lock without MySQL Shell and with gosu rebuilt
// (deploy/derived/mysql/Containerfile). Built by QubeSight, identity in the signed record; the name carries no MySQL mark on purpose.
const RestoreDBTargetRef = "qubesight/restore-db:8.4.13-qs1"

// InitHelperRef is the alpine image of the data-init one-shot service (a row of deploy/images.lock).
const InitHelperRef = "alpine:3.25.0"

// HelpersTargetLabel is what the screen shows as the target of the helper images.
const HelpersTargetLabel = "alpine 3.25.0, restore-db 8.4.13 qs1"

// MinIOTargetLabel is what the screen shows as the MinIO target.
const MinIOTargetLabel = "RELEASE.2025-10-15 qs4"

// TargetRef returns the target image of a service that moves by an image (empty for the others).
func TargetRef(id ServiceID) string {
	switch id {
	case SvcClickHouse:
		return ClickHouseTargetRef
	case SvcVector:
		return VectorTargetRef
	case SvcRedpanda:
		return RedpandaTargetRef
	case SvcKeeper:
		return KeeperTargetRef
	case SvcEtcd:
		return EtcdTargetRef
	case SvcMinIO:
		return MinIOTargetRef
	case SvcPostgres:
		return MetadataDBTargetRef
	}
	return ""
}

// TargetLabel is the version the screen shows as the target.
func TargetLabel(id ServiceID) string {
	if id == SvcClickHouse {
		return ClickHouseTargetLabel
	}
	if ref := TargetRef(id); ref != "" {
		if l, ok := LockedImageFor(ref); ok {
			return l.Version
		}
	}
	switch id {
	case SvcGateway:
		return GatewayMinVersion + "+"
	case SvcKeepalived:
		return "tag 3"
	case SvcAssistant:
		return "wrapper 4"
	case SvcPatroni:
		return "4.1.6"
	case SvcMinIO:
		return MinIOTargetLabel
	case SvcPostgres:
		return MetadataDBTargetLabel
	case SvcHelpers:
		return HelpersTargetLabel
	}
	return ""
}
