// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

// A stored secret value (password, connection string, authentication header) is reused only if the identity of the endpoint it was entered for has not changed:
// host:port and (if any) user/bind DN must stay the same. If the endpoint changed the secret must be re-entered; otherwise an administrator could capture the stored
// secret in plain text by having it sent to a server of their choice (even if the API never returns the secret). The same rule is also applied in
// mergeSSO, ScanService.UpdateTarget and the backup SFTP test.

// sameEndpointText compares two endpoint definitions (host, bootstrap list, URL, user) exactly apart from leading/trailing whitespace and upper/lower case
// differences.
func sameEndpointText(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// urlEndpoint returns the scheme://host:port identity of a URL (lowercase; if there is no port the scheme's usual port); if it cannot be parsed it returns the raw text
// in lowercase.
func urlEndpoint(raw string, defaultPorts map[string]int) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.ToLower(raw)
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		if p, ok := defaultPorts[scheme]; ok {
			port = strconv.Itoa(p)
		}
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}
