// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net"
	"strings"
	"testing"
)

// `nc 127.0.0.1 5140` on the server arrives from the container network gateway; the rejected-sources view must explain that address (in both languages)
// and must not explain any other address.
func TestLocalGatewayHintExplainsOnlyTheContainerNetworkGateway(t *testing.T) {
	old := containerGateways
	defer func() { containerGateways = old }()
	containerGateways = func() []net.IP { return []net.IP{net.ParseIP("198.51.100.1")} }

	tr, en := localGatewayHint("198.51.100.1")
	if tr == "" || en == "" {
		t.Fatalf("gateway address must carry a TR and EN hint: %q / %q", tr, en)
	}
	if !strings.Contains(en, "allowed sources") || !strings.Contains(en, "server itself") {
		t.Fatalf("English hint lost its meaning: %q", en)
	}
	if tr == en {
		t.Fatal("TR and EN hints must differ")
	}
	for _, ip := range []string{"192.0.2.10", "198.51.100.2", "127.0.0.1", "not-an-ip", ""} {
		if a, b := localGatewayHint(ip); a != "" || b != "" {
			t.Fatalf("%q must not get a hint, got %q / %q", ip, a, b)
		}
	}
}

// Outside a container there is no gateway to explain.
func TestLocalGatewayHintIsEmptyWithoutContainerGateways(t *testing.T) {
	old := containerGateways
	defer func() { containerGateways = old }()
	containerGateways = func() []net.IP { return nil }
	if a, b := localGatewayHint("198.51.100.1"); a != "" || b != "" {
		t.Fatalf("no hint expected: %q / %q", a, b)
	}
}
