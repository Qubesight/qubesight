// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"regexp"
	"strings"
	"sync"
)

// errVaultCheckNotInEdition: the vault integrity check (immutable_vault) is not part of the Community build (coldtier_vaultcheck_ce.go); the local MinIO update step names it.
var errVaultCheckNotInEdition = errors.New("the vault check is not part of this edition")

var coldVaultDirRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,200}$`)

type coldVaultState struct {
	mu  sync.Mutex
	job *ColdVaultJob
}

var coldVault coldVaultState

func (v *coldVaultState) snapshot() *ColdVaultJob {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.job == nil {
		return nil
	}
	j := *v.job
	j.Steps = append([]ColdVaultStep(nil), v.job.Steps...)
	return &j
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		id = id[:12]
	}
	return id
}
