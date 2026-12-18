// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"

	"github.com/qubesight/control-plane/internal/llm"
)

// Taking a plain turn over on a peer (2.0.141, D1c). A plain answer that ends by its budget, whose connection died, or that was still waiting when the node was judged too slow is run
// once more on a healthy peer's assistant with a budget of its own (assistant_chat_plain.go, runPlain). This file is the cluster side: where the first attempt goes and which peer takes over.

// plainFailover is what runPlain needs from the cluster; nil / unset fields = no failover (a single server, a Community install, an address in the settings, a request that already goes to a peer).
type plainFailover struct {
	// start: where the first attempt will go: the node name and whether it is THIS node's own assistant.
	start func(ctx context.Context) (node string, local bool)
	// peer: the peer that takes the turn over (never the node named exclude) and the provider of its assistant; ok=false: none healthy.
	peer func(ctx context.Context, exclude string) (prov llm.Provider, node string, ok bool)
	// move: the decision "requests prefer a peer" is in force now (the node was judged slow while the turn was still waiting).
	move func() bool
}

// plainFailoverFor is the failover of this service's cluster (nil for a service that has none).
func (s *AssistantService) plainFailoverFor() *plainFailover {
	if s == nil {
		return nil
	}
	return &plainFailover{
		start: func(ctx context.Context) (string, bool) {
			ep := s.endpoint(ctx)
			return ep.Node, ep.Via == "local"
		},
		peer: func(ctx context.Context, exclude string) (llm.Provider, string, bool) {
			ep, ok := s.failoverPeerEndpoint(ctx, exclude)
			if !ok {
				return nil, "", false
			}
			return peerTimed{s.providerFor(ctx, ep)}, ep.Node, true // the peer's timings are never this node's
		},
		move: func() bool { slow, _ := s.slowNow(); return slow },
	}
}
