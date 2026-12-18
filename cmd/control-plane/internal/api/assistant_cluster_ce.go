// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"net/http"
)

// Community build: the Ask assistant runs on this server only (a source build cannot form a cluster). The endpoint choice therefore always
// ends at the local (or configured) llama.cpp server; the peer route (/api/v1/assistant/peer/, assistant_endpoint_shared.go) still answers
// with the same key check as in every build. Enterprise: assistant_cluster_ee.go (peer selection, node status, model sync).

type assistantCluster struct{}

func assistantClusterMode() bool { return false }

func (s *AssistantService) clusterEndpoint(ctx context.Context, st assistantSettings) assistantEndpoint {
	return assistantEndpoint{Base: s.localBase(), Client: s.client, Via: "local", Node: assistantSelfNode()}
}

func (s *AssistantService) invalidateEndpoint() {}

func (s *AssistantService) peerCanTake(context.Context, string, int) bool { return false }

// markLocalDown: there is no other route in a Community install.
func (s *AssistantService) markLocalDown() {}

// failoverPeerEndpoint: there is no peer in a Community install.
func (s *AssistantService) failoverPeerEndpoint(context.Context, string) (assistantEndpoint, bool) {
	return assistantEndpoint{}, false
}

func (s *AssistantService) startCluster(context.Context) {}

// jobsPeers: there is no other node in a Community install (assistant_jobs_http.go).
func (s *AssistantService) jobsPeers(context.Context) []jobsPeer { return nil }

func (s *AssistantService) jobsPeerClient(context.Context) *http.Client { return s.client }

func (s *AssistantService) nodeStatuses(context.Context) []AssistantNodeStatus { return nil }

// A Community install has no peers: nothing to publish and nothing to copy.
func (s *AssistantService) clusterModelPublish(context.Context, ModelManifest, bool) {}

func (s *AssistantService) clusterModelEnsure(context.Context, ModelManifest) {}

// peerPublishedSpeeds: there is no peer in a Community install.
func (s *AssistantService) peerPublishedSpeeds(context.Context, string) (prompt, gen float64) {
	return 0, 0
}

func (s *AssistantService) withLiveSelf(_ context.Context, rows []AssistantNodeStatus, _ assistantEndpoint) []AssistantNodeStatus {
	return rows
}
