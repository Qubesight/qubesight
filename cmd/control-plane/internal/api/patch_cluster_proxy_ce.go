// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"crypto/x509"
	"net/url"
)

// sourceNodeTarget: a source build is a single server, so Patch Management is never forwarded to another node (patch_cluster_source_ee.go).
func (p *patchAdmin) sourceNodeTarget(context.Context) (*url.URL, *x509.CertPool, error) {
	return nil, nil, nil
}
