// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"net/http"
	"time"
)

// Community build: the GUI certificate administration is single-server only (a source build cannot form a cluster). clusterMode always
// answers "no cluster", so the cluster branches of tls_admin.go are never taken; the methods below exist only so that tls_admin.go
// compiles unchanged in both builds. The Enterprise implementation is tls_cluster_ee.go / tls_cluster_fields_ee.go.

type tlsClusterFields struct{}

type guiCluster struct{}

func (t *tlsAdmin) initClusterStore(*GuardiumManager) {}

func (t *tlsAdmin) clusterMode(context.Context) (*guiCluster, error) { return nil, nil }

func (t *tlsAdmin) startSync(context.Context, time.Duration) {}

func (t *tlsAdmin) addClusterStatus(context.Context, map[string]any, []byte) {}

func (t *tlsAdmin) applyAsCluster(_ *http.Request, _ *guiCluster, _, _ string, _ map[string]any, data []byte) []byte {
	return data
}

func (t *tlsAdmin) clusterCSRKey(context.Context, string) (key, csrPEM string) { return "", "" }

func (t *tlsAdmin) regenerateCluster(w http.ResponseWriter, r *http.Request, _ *guiCluster, _ []string) {
	t.clusterUnavailable(w, r, "gui_certificate_regenerate")
}

func (t *tlsAdmin) rollbackCluster(w http.ResponseWriter, r *http.Request, _ *guiCluster) {
	t.clusterUnavailable(w, r, "gui_certificate_rollback")
}

func (t *tlsAdmin) createClusterCSR(w http.ResponseWriter, r *http.Request, _ *guiCluster, _ tlsCSRBody) {
	t.clusterUnavailable(w, r, "gui_certificate_csr_create")
}

func (t *tlsAdmin) discardClusterCSR(w http.ResponseWriter, r *http.Request) {
	t.clusterUnavailable(w, r, "gui_certificate_csr_discard")
}

func withPendingKeyFinding(data []byte) []byte { return data }
