// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package main

import (
	"fmt"
	"os"
)

// The HA cluster operator commands (-cluster-*: formation, certificates, Keeper/etcd/Kafka tooling, spec import) are Enterprise (capability ha_cluster): the
// Community build runs on one server and has no cluster to operate. The switch in main.go keeps dispatching; each command refuses with exit code 2.
func clusterRefused() int {
	fmt.Fprintln(os.Stderr, "the HA cluster tooling is part of the Enterprise build")
	return 2
}

func runClusterCH(mode string, args []string) int  { return clusterRefused() }
func runClusterSpecImport() int                    { return clusterRefused() }
func runClusterSpecImages(args []string) int       { return clusterRefused() }
func runClusterSpecEtcd() int                      { return clusterRefused() }
func runClusterSpecKafka() int                     { return clusterRefused() }
func runClusterTLS(mode string, args []string) int { return clusterRefused() }
func runClusterSSHPubKey() int                     { return clusterRefused() }
func runClusterSelfEnroll(args []string) int       { return clusterRefused() }
func runClusterKeeperACL() int                     { return clusterRefused() }
func runClusterPGTLS() int                         { return clusterRefused() }
func runClusterKafkaTLS(args []string) int         { return clusterRefused() }
func runClusterPatroniTLS(args []string) int       { return clusterRefused() }
func runClusterKeeperUpgrade(args []string) int    { return clusterRefused() }
func runClusterIngestTLS(args []string) int        { return clusterRefused() }
func runClusterOrphans(args []string) int          { return clusterRefused() }

// -cluster-archive-move / -cluster-archive-rotate (archive on the witness or a company S3) and `-disaster-restore --source kit` (rejoin a lost
// node from the live cluster) are cluster operations as well.
func runClusterArchiveMove(args []string) int   { return clusterRefused() }
func runClusterArchiveRotate(args []string) int { return clusterRefused() }
func runRejoinKit(o disasterOpts) int           { return clusterRefused() }
