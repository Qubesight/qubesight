// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package main

import (
	"fmt"
	"os"
)

// The external WORM vault server (deploy and upgrade of a locked MinIO on a separate host) is Enterprise (capability immutable_vault).
func runColdVault(args []string) int {
	fmt.Fprintln(os.Stderr, "the external vault server is part of the Enterprise build")
	return 2
}

func runColdVaultUpgrade(args []string) int { return runColdVault(args) }

// runVaultSSHCheck: the setup wizard's pre-check of the vault server's SSH access belongs to the external vault as well.
func runVaultSSHCheck(args []string) int {
	fmt.Println(`{"ok":false,"code":"enterprise","message":"the external vault server is part of the Enterprise build"}`)
	return 2
}

// runColdVaultCheck: the vault integrity check (read-only check of the locked store against the product's records) is Enterprise as well.
func runColdVaultCheck(args []string) int { return runColdVault(args) }
