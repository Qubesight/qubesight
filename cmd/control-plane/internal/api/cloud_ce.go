// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

// Community build: the cloud ingest sources of the control plane (Kinesis / Event Hub / CloudWatch Logs configuration, status and history import)
// are Enterprise features and are not compiled in; their routes are the generated 501 stubs (ee_routes_ce.go). What the Community alert catalogue
// and the Guardium report code read of them stays in cloud_shared.go.
