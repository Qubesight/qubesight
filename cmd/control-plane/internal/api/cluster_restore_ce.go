// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Community build: restore from backup is Community (docs/EDITIONS.md), the cluster return paths ("first" back, rejoin) are not. A source
// build restores every settings backup as a single server; a backup taken on a cluster (an earlier Enterprise period) keeps its data, its
// cluster records are cleared exactly as the Enterprise build does for a standalone return. Enterprise: cluster_restore_ee.go,
// disaster_fixups_cluster_ee.go.

var errClusterRestoreEnterprise = errL("küme dönüşü (yerine dönme) Enterprise sürümüne aittir", "returning a node into a cluster is part of the Enterprise build")

// decodeBackupClusterSpec: the definition in the backup is not used (single-server return).
func decodeBackupClusterSpec([]byte) (*clusterSpec, error) { return nil, nil }

// PlanRestore: always a single-server return.
func PlanRestore(bc *BackupCluster, _ []string, _ func(clusterSpecNode) bool) RestorePlan {
	if bc == nil || bc.Spec == nil {
		return RestorePlan{Mode: "standalone", Reason: "yedekte küme tanımı yok ya da bu derleme küme kurmuyor: tek sunucu olarak dönülür"}
	}
	return RestorePlan{Mode: "standalone"}
}

// PatroniAliveFor: no cluster peers are probed.
func PatroniAliveFor(*BackupCluster, string) func(clusterSpecNode) bool { return nil }

// RequestRejoin / RejoinResult: unreachable (PlanRestore never answers "rejoin"); refuse explicitly.
func RequestRejoin(context.Context, *clusterSpec, string, []string, func(string), ...RejoinOptions) error {
	return errClusterRestoreEnterprise
}

func RejoinResult(context.Context, *clusterSpec, string, ...RejoinOptions) error {
	return errClusterRestoreEnterprise
}

// clusterRestoreTick: no cluster restore job exists in a source build.
func (a *Assurance) clusterRestoreTick(context.Context) {}

// restoreClusterRecords: the stored cluster definition of a cluster backup is summarised (cluster_before_restore) and removed, as the
// Enterprise build does when the server returns standalone.
func restoreClusterRecords(ctx context.Context, db *sql.DB, _ RestoredBackup, rep *DisasterFixReport) (string, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingClusterSpec).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		rep.Problems = append(rep.Problems, "küme tanımı okunamadı: "+err.Error())
		return "", nil
	}
	var spec struct {
		SourceNode string `json:"source_node"`
		VIP        *struct {
			Address string `json:"address"`
		} `json:"vip"`
		Nodes []struct {
			Name    string `json:"name"`
			Address string `json:"address"`
			Role    string `json:"role"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		rep.Problems = append(rep.Problems, "küme tanımı okunamadı: "+err.Error())
		return "", nil
	}
	type node struct {
		Name    string `json:"name"`
		Address string `json:"address"`
		Role    string `json:"role"`
	}
	sum := struct {
		Nodes      []node    `json:"nodes"`
		VIP        string    `json:"vip,omitempty"`
		SourceNode string    `json:"source_node"`
		RemovedAt  time.Time `json:"removed_at"`
	}{SourceNode: spec.SourceNode, RemovedAt: time.Now().UTC()}
	for _, n := range spec.Nodes {
		sum.Nodes = append(sum.Nodes, node{Name: n.Name, Address: n.Address, Role: n.Role})
		rep.ClusterNodes = append(rep.ClusterNodes, n.Name+" ("+n.Address+")")
	}
	if spec.VIP != nil {
		sum.VIP = spec.VIP.Address
	}
	b, _ := json.Marshal(sum)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback() //nolint:errcheck
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO system_settings (key, value, updated_at) VALUES ('cluster_before_restore', $1::jsonb, NOW())
				ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, []any{string(b)}},
		{`DELETE FROM system_settings WHERE key IN ('cluster_spec', $2) OR key LIKE $1`, []any{settingGUICertNodePrefix + "%", sourceBehindKey}},
		{`DELETE FROM system_settings WHERE key = $1 AND value->>'source' = $2`, []any{settingTopology, TopologySourceCluster}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	rep.ClusterRemoved = true
	return "", nil
}
