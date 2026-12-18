// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"github.com/qubesight/control-plane/internal/jobs"
	"sync/atomic"
	"time"
)

func SetRestoreHeartbeatIntervalForTest(d time.Duration) func() {
	restoreConfigMu.Lock()
	old := restoreHeartbeatInterval
	restoreHeartbeatInterval = d
	restoreConfigMu.Unlock()
	return func() {
		restoreConfigMu.Lock()
		restoreHeartbeatInterval = old
		restoreConfigMu.Unlock()
	}
}

func SetRestoreArchiveConnectorForTest(f func(env *GuardiumRestoreEnvFull, password string) (*archiveConnection, error)) func() {
	restoreConfigMu.Lock()
	old := restoreArchiveConnector
	restoreArchiveConnector = f
	restoreConfigMu.Unlock()
	return func() {
		restoreConfigMu.Lock()
		restoreArchiveConnector = old
		restoreConfigMu.Unlock()
	}
}

func SetRestoreMySQLOpenerForTest(f func() (*sql.DB, error)) func() {
	restoreConfigMu.Lock()
	old := restoreMySQLOpener
	restoreMySQLOpener = f
	restoreConfigMu.Unlock()
	return func() {
		restoreConfigMu.Lock()
		restoreMySQLOpener = old
		restoreConfigMu.Unlock()
	}
}

func SetRestoreArchiveProcessorForTest(f func(ctx context.Context, gm *GuardiumManager, conn *archiveConnection, db *sql.DB, env *GuardiumRestoreEnvFull, sharedSecret string, file GuardiumRestoreFile, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) (restoreJobResult, error)) func() {
	restoreConfigMu.Lock()
	old := restoreArchiveProcessor
	restoreArchiveProcessor = f
	restoreConfigMu.Unlock()
	return func() {
		restoreConfigMu.Lock()
		restoreArchiveProcessor = old
		restoreConfigMu.Unlock()
	}
}

func SetRestoreLeaseTTLForTest(d time.Duration) func() {
	restoreConfigMu.Lock()
	old := restoreLeaseTTL
	restoreLeaseTTL = d
	restoreConfigMu.Unlock()
	return func() {
		restoreConfigMu.Lock()
		restoreLeaseTTL = old
		restoreConfigMu.Unlock()
	}
}

func SetRestoreWorkerIDForTest(id string) func() {
	old := restoreWorkerID
	restoreWorkerID = id
	return func() {
		restoreWorkerID = old
	}
}
