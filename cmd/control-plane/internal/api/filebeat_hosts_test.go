// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// Both builds: without a cluster definition Filebeat writes to this server's own broker (QUBESIGHT_PUBLIC_HOST, KAFKA_PORT).
func TestFilebeatKafkaHostsWithoutCluster(t *testing.T) {
	if got := filebeatKafkaHosts(nil, envOf(map[string]string{"QUBESIGHT_PUBLIC_HOST": "10.0.0.7", "KAFKA_PORT": "19092"})); len(got) != 1 || got[0] != "10.0.0.7:19092" {
		t.Fatalf("hosts: %v", got)
	}
	if got := filebeatKafkaHosts(nil, envOf(map[string]string{"QUBESIGHT_PUBLIC_HOST": "10.0.0.7"})); len(got) != 1 || got[0] != "10.0.0.7:9092" {
		t.Fatalf("default port: %v", got)
	}
	if adv := filebeatKafkaAdvertised(nil, envOf(nil)); len(adv) != 0 {
		t.Fatalf("advertised without cluster: %v", adv)
	}
}
