// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// Object stores: two stores are shown separately for the DR component list, the zone loss simulation and the cluster map.
//   - cold_store: the locked store of the immutable archive (cold tier: 10-minute files + daily files; Settings > Data Lifecycle).
//   - backup_store: the S3-compatible store where the remote copy of the nightly backups (PostgreSQL, ClickHouse) goes (Backup settings > External target).
// Both may be the same MinIO or on different servers. The settings are read from PostgreSQL and shared for 30 s (the component list is requested often).

const (
	storeKindCold   = "cold_store"
	storeKindBackup = "backup_store"
)

type storeSnapshot struct {
	at       time.Time
	cold     coldtier.Config
	coldOn   bool
	backup   S3Target
	backupOn bool
}

// stores is the copy of the store settings (at most 30 s old).
func (a *Assurance) stores() storeSnapshot {
	a.storeMu.Lock()
	if !a.storeSnap.at.IsZero() && time.Since(a.storeSnap.at) < 30*time.Second {
		v := a.storeSnap
		a.storeMu.Unlock()
		return v
	}
	a.storeMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	v := storeSnapshot{at: time.Now()}
	if a.ColdTier != nil && a.pg() != nil {
		if c, _, err := a.ColdTier.Config(ctx); err == nil && c.Enabled() {
			v.cold, v.coldOn = c, true
		}
	}
	if a.Backup != nil && a.pg() != nil {
		if b := a.Backup.Config(ctx); b.S3.Enabled && b.S3.Endpoint != "" {
			v.backup, v.backupOn = b.S3, true
		}
	}
	a.storeMu.Lock()
	a.storeSnap = v
	a.storeMu.Unlock()
	return v
}

// forgetStores invalidates the copy when the store setting changes.
func (a *Assurance) forgetStores() {
	a.storeMu.Lock()
	a.storeSnap = storeSnapshot{}
	a.storeMu.Unlock()
}

// s3HostPort: "http(s)://host[:port]" or "host:port" -> host:port (if there is no port 80/443 by the scheme).
func s3HostPort(endpoint string, secure bool) string {
	e := strings.TrimSpace(endpoint)
	if strings.Contains(e, "://") {
		if u, err := url.Parse(e); err == nil {
			secure = u.Scheme == "https"
			e = u.Host
		}
	}
	e = strings.TrimRight(e, "/")
	if _, _, err := net.SplitHostPort(e); err != nil && e != "" {
		if secure {
			return net.JoinHostPort(e, "443")
		}
		return net.JoinHostPort(e, "80")
	}
	return e
}

// storeComponents returns the defined stores as components.
func (a *Assurance) storeComponents() []Component {
	v := a.stores()
	var out []Component
	if v.coldOn {
		name := L("Kilitli depo (değiştirilemez arşiv, "+v.cold.Bucket+")", "Locked store (immutable archive, "+v.cold.Bucket+")")
		out = append(out, comp(storeKindCold, name, storeKindCold, s3HostPort(v.cold.Endpoint, v.cold.Secure), false))
	}
	if v.backupOn {
		name := L("Yedek deposu (uzak kopya, "+v.backup.Bucket+")", "Backup store (remote copy, "+v.backup.Bucket+")")
		out = append(out, comp(storeKindBackup, name, storeKindBackup, s3HostPort(v.backup.Endpoint, false), false))
	}
	return out
}

// probeColdStore probes the locked store: the bucket exists, object lock is on and COMPLIANCE.
func (a *Assurance) probeColdStore(ctx context.Context, st *ComponentStatus) {
	v := a.stores()
	if !v.coldOn {
		st.setDetail(L("soğuk katman devre dışı", "cold tier is off"))
		return
	}
	s, err := coldtier.Open(v.cold)
	if err != nil {
		st.Detail = err.Error()
		return
	}
	li, err := s.Inspect(ctx)
	switch {
	case err != nil:
		st.Detail = err.Error()
	case !li.Exists:
		st.setDetail(L("bucket yok: "+v.cold.Bucket, "bucket does not exist: "+v.cold.Bucket))
	case !li.LockEnabled || li.Mode != v.cold.ObjectLockMode():
		st.setDetail(L(fmt.Sprintf("bucket %s: nesne kilidi %s değil (%q)", v.cold.Bucket, v.cold.ObjectLockMode(), li.Mode),
			fmt.Sprintf("bucket %s: object lock is not %s (%q)", v.cold.Bucket, v.cold.ObjectLockMode(), li.Mode)))
	default:
		st.Up = true
		st.setDetail(L(fmt.Sprintf("bucket %s · %s · 10 dakikalık dosyalar %d gün, günlük dosyalar %d yıl kilitli", v.cold.Bucket, li.Mode, li.TotalDays(), v.cold.ColdYears),
			fmt.Sprintf("bucket %s · %s · 10-minute files locked for %d days, daily files for %d years", v.cold.Bucket, li.Mode, li.TotalDays(), v.cold.ColdYears)))
	}
}
