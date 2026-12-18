// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

// clusterSpec / clusterSpecNode: opaque in the Community build. A source build cannot form a cluster, so no Community code path ever holds a
// cluster definition: loadClusterSpec answers "none", a settings backup taken on a cluster is restored as a single server. Community files may
// pass these pointers around but never read them; the Enterprise build aliases them to clusternode.Spec / clusternode.SpecNode.
type (
	clusterSpec     struct{}
	clusterSpecNode struct{}
)

func clusterSourceNode(*clusterSpec) string { return "" }

func clusterIngestTLS(*clusterSpec) string { return "" }

func clusterFullMemberNames(*clusterSpec) []string { return nil }

func clusterMemberAddresses(*clusterSpec) map[string]bool { return map[string]bool{} }

// Filebeat (filebeat.go): without a cluster definition Filebeat writes to this server's broker.
func filebeatClusterKafkaHosts(*clusterSpec) []string { return nil }

func filebeatKafkaAdvertised(*clusterSpec, func(string) string) []string { return nil }

func filebeatKafkaTLS(*clusterSpec) bool { return false }

func filebeatCloudLB(*clusterSpec) bool { return false }
