// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// The gate of a MinIO upgrade (docs/plans/INFRA_UPGRADE_MECHANISM.md 5.8 and 5.8.1): hold the writers, take the inventory before, swap, compare, probe, record.
// These three pieces are shared by every layout that has one - a separate vault server and the archive on the witness (coldtier_vault_upgrade_ee.go, SSH
// to the host) and the local MinIO of a single server (infra_minio_local.go, the update service on the host). They were moved out of upgradeColdVault
// without a change of behaviour; the host half of each layout stays with the layout.

// holdColdTier waits for the cold-tier round to finish and takes the cluster lock (QSCOLD) so that no round writes to the store while it is swapped and
// verified. It refuses while a Guardium restore runs. The returned function releases the lock. The lock is a session lock: it dies with its connection, which
// is why the local layout also writes the durable hold (restoremode.ColdHold) before it takes it.
func (a *Assurance) holdColdTier(ctx context.Context, lockWait time.Duration) (func(), error) {
	if a.ColdTier.restoreRunning(ctx) {
		return nil, errors.New("bir Guardium geri yüklemesi sürüyor: kasa yükseltmesi sonra yapılmalı")
	}
	for deadline := time.Now().Add(lockWait); ; {
		u, ok, lerr := clusterTryLock(ctx, a.pg(), lockColdTier)
		if lerr == nil && ok {
			return u, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, fmt.Errorf("soğuk katman turu %s içinde bitmedi (kilit alınamadı): yükseltme yapılmadı", lockWait)
		}
		time.Sleep(5 * time.Second)
	}
}

// gateFailure is a gate that did not pass: Detail is what the step shows, Reason is what the rollback is told.
type gateFailure struct {
	Detail string
	Reason error
}

// verifyAgainst is the read-only gate: the inventory after the swap (retried for about 30 s, a starting store answers "server not ready") must equal the one
// before - every version with its ID, ETag, size, lock mode and date and legal hold, the lock configuration, the versioning - and the sampled objects must
// have the same content digest. allowNew admits versions that were NOT in the inventory before (and a changed "latest" flag): used only when ClickHouse
// itself writes to the store through an S3 disk (infra_minio_local.go says why that is safe); every version that existed before must still be identical.
// It returns the inventory after.
func verifyAgainst(ctx context.Context, st *coldtier.Store, before coldtier.Inventory, sample []string, digests map[string]string, allowNew bool) (coldtier.Inventory, *gateFailure) {
	var after coldtier.Inventory
	var err error
	for i := 0; ; i++ {
		after, err = st.TakeInventory(ctx, true)
		if err == nil || i == 10 || ctx.Err() != nil {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if err != nil {
		return after, &gateFailure{Detail: err.Error(), Reason: fmt.Errorf("yeni sürümde envanter alınamadı: %w", err)}
	}
	if d := before.Diff(after, allowNew, 5); len(d) > 0 {
		return after, &gateFailure{Detail: strings.Join(d, "; "), Reason: fmt.Errorf("yeni sürümde envanter farklı: %s", strings.Join(d, "; "))}
	}
	got, err := st.ContentDigests(ctx, sample)
	if err != nil {
		return after, &gateFailure{Detail: err.Error(), Reason: fmt.Errorf("yeni sürümde örnek nesneler okunamadı: %w", err)}
	}
	for k, want := range digests {
		if got[k] != want {
			return after, &gateFailure{Detail: k + " içeriği farklı", Reason: fmt.Errorf("yeni sürümde %s içeriği farklı", k)}
		}
	}
	return after, nil
}

// commitProbe is the commit of the gate: a lock probe (a delete of a locked probe version must be refused) and ClickHouse writing and reading through the
// store. It writes, so it runs only after verifyAgainst passed; from here on there is no exact way back. stage names what failed ("lock" or "clickhouse").
func (a *Assurance) commitProbe(ctx context.Context, st *coldtier.Store) (stage string, err error) {
	if _, err := st.ProbeImmutable(ctx, time.Now()); err != nil {
		return "lock", err
	}
	if a.chReady() {
		if err := a.ColdTier.clickHouseProbe(ctx, st); err != nil {
			return "clickhouse", err
		}
	}
	return "", nil
}

func invSummary(inv coldtier.Inventory) string {
	return fmt.Sprintf("%d sürüm, %d silme işareti, %d kilitli, %.1f MB", inv.Objects, inv.Markers, inv.Locked, float64(inv.Bytes)/1e6)
}
