// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"net/http"
	"strings"

	"github.com/qubesight/control-plane/internal/s3lite"
)

// S3HTTPClient is the ONE constructor of the HTTP client for code that reads or writes the archive store through s3lite (the ClickHouse
// backup and its restore check, the restore drill, the disaster restore). The store may be served with a certificate signed by a private CA
// (the witness archive: the cluster CA, recorded in Config.CAPEM): the client then verifies with the system roots plus that CA, with full
// name/IP checking. nil means "use the s3lite default" (plain http, or https with only the system roots). There is no switch that skips
// verification.
func S3HTTPClient(endpoint, caPEM string) (*http.Client, error) {
	if strings.HasPrefix(strings.ToLower(endpoint), "http://") || strings.TrimSpace(caPEM) == "" {
		return nil, nil
	}
	tc, err := TLSConfig(caPEM)
	if err != nil || tc == nil {
		return nil, err
	}
	return s3lite.HTTPClient(tc), nil
}
