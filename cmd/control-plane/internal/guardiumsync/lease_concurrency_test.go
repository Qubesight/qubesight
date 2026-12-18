// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// When the lease is held in PostgreSQL several processes may try to take the same object at the same time. If another process took the lease between the SELECT and the INSERT
// "ON CONFLICT DO UPDATE ... WHERE expires_at <= NOW()" changes no row and gives no error either: this case must not count as "lease taken" (so that two transactions do not change
// the same policy together).
func TestLeaseAcquireIsExclusiveAcrossConcurrentManagers(t *testing.T) {
	db := testutil.Postgres(t)
	for round := 0; round < 15; round++ {
		target := fmt.Sprintf("policy-%d", round)
		var wg sync.WaitGroup
		var mu sync.Mutex
		won := 0
		start := make(chan struct{})
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				m := NewLeaseManagerWithDB(db) // each process uses its own manager; exclusion comes only from the database
				<-start
				_, err := m.Acquire(TargetTypePolicy, target, fmt.Sprintf("owner-%d", i), time.Minute)
				switch {
				case err == nil:
					mu.Lock()
					won++
					mu.Unlock()
				case !errors.Is(err, ErrLeaseConflict):
					t.Errorf("beklenmeyen hata: %v", err)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		if won != 1 {
			t.Fatalf("tur %d: 16 eşzamanlı istekten tam biri kirayı almalı, %d kişi aldı", round, won)
		}
	}
}

func TestLeaseAcquireTakesOverAnExpiredLeaseAndRefusesALiveOne(t *testing.T) {
	db := testutil.Postgres(t)
	if _, err := db.Exec(`INSERT INTO metadata_leases (id, target_type, target_id, owner, acquired_at, expires_at)
		VALUES ('old', $1, 'p', 'gone', NOW() - interval '10 minutes', NOW() - interval '1 minute')`, string(TargetTypePolicy)); err != nil {
		t.Fatal(err)
	}
	m := NewLeaseManagerWithDB(db)
	l, err := m.Acquire(TargetTypePolicy, "p", "new-owner", time.Minute)
	if err != nil {
		t.Fatalf("süresi dolmuş kira devralınmalı: %v", err)
	}
	if _, err := NewLeaseManagerWithDB(db).Acquire(TargetTypePolicy, "p", "third", time.Minute); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("canlı kira reddedilmeli: %v", err)
	}
	if err := m.Release(l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLeaseManagerWithDB(db).Acquire(TargetTypePolicy, "p", "third", time.Minute); err != nil {
		t.Fatalf("bırakılan kira alınabilmeli: %v", err)
	}
}

// The lease times are written with the DATABASE's clock, not the application server's (expiry is also compared with NOW()): drift between the two clocks must not make the lease drop early or late.
func TestLeaseTimesComeFromTheDatabaseClock(t *testing.T) {
	db := testutil.Postgres(t)
	m := NewLeaseManagerWithDB(db)
	l, err := m.Acquire(TargetTypePolicy, "clock", "owner", 90*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var remaining, age float64
	if err := db.QueryRow(`SELECT extract(epoch FROM (expires_at - NOW())), extract(epoch FROM (NOW() - acquired_at)) FROM metadata_leases WHERE id = $1`, l.ID).Scan(&remaining, &age); err != nil {
		t.Fatal(err)
	}
	if remaining < 85 || remaining > 91 || age < 0 || age > 5 {
		t.Fatalf("süre veritabanı saatine göre 90 sn olmalı: kalan %.1f sn, yaş %.1f sn", remaining, age)
	}
	renewed, err := m.Renew(l.ID, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT extract(epoch FROM (expires_at - NOW())) FROM metadata_leases WHERE id = $1`, l.ID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining < 595 || remaining > 601 || renewed.ExpiresAt.IsZero() {
		t.Fatalf("yenileme de veritabanı saatiyle: kalan %.1f sn", remaining)
	}
}
