// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/dbscan"
)

// monitoredTarget / monitoredActive: the two sources of the set of servers counted in the licence (N2, 2.0.111 RDS/Aurora test).
type monitoredTarget struct{ engine, host, asset, name string }

// cluster: the cluster identifier (service_name) in Database Activity Streams rows. The DAS asset is the instance name (qs-aurora-1); the same cluster appears in CloudWatch with the cluster name
// (qs-aurora). The identity is the cluster name: two ingest methods are one database, and instances of the same cluster are also one database (2.0.112 F3).
type monitoredActive struct{ engine, asset, cluster string }

// countMonitoredUnion: the number of DISTINCT servers with activity seen in recent days. scan_targets (discovered/manually added) + servers seen in logs but not yet
// turned into targets (sources without a server IP/port such as CloudWatch Logs appear with the host name; discovery runs every 6 hours and only in the
// Enterprise scan, so the target list alone would undercount). If the same server comes with two keys (IP target + log asset with a host name) it counts
// as one.
func countMonitoredUnion(targets []monitoredTarget, active []monitoredActive) int {
	keys := map[string]bool{}
	byShort := map[string]bool{}
	for _, t := range targets {
		eng := dbscan.Normalize(t.engine)
		for _, k := range []string{t.host, t.asset} {
			if k = strings.ToLower(strings.TrimSpace(k)); k != "" {
				keys[eng+"|"+k] = true
				if ip := ipFromAWSName(k); ip != "" {
					keys[eng+"|"+ip] = true
				}
			}
		}
		if t.name != "" {
			byShort[eng+"|"+shortHost(t.name)] = true
		}
		if t.host != "" && net.ParseIP(t.host) == nil {
			byShort[eng+"|"+shortHost(t.host)] = true
		}
	}
	n := len(targets) // one server per target
	extra := map[string]bool{}
	for _, a := range active {
		eng := dbscan.Normalize(a.engine)
		id := a.asset
		if strings.TrimSpace(a.cluster) != "" {
			id = a.cluster
		}
		if ip := ipFromAWSName(id); ip != "" {
			id = ip // EC2 host name "ip-10-0-1-5": the private IP of the same server
		}
		k := eng + "|" + strings.ToLower(strings.TrimSpace(id))
		if keys[k] {
			continue
		}
		if net.ParseIP(id) == nil && byShort[eng+"|"+shortHost(id)] {
			continue
		}
		extra[k] = true
	}
	return n + len(extra)
}

var awsIPNameRe = regexp.MustCompile(`^ip-(\d{1,3})-(\d{1,3})-(\d{1,3})-(\d{1,3})(?:\..*)?$`)

// ipFromAWSName: the EC2 default host name "ip-172-31-40-125[.ec2.internal]" -> "172.31.40.125" ("" = not in this form). PostgreSQL on its own server appears via syslog/Filebeat with the host name, and the
// manually added target with the private IP: the same server counts as one.
func ipFromAWSName(h string) string {
	m := awsIPNameRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(h)))
	if m == nil {
		return ""
	}
	ip := m[1] + "." + m[2] + "." + m[3] + "." + m[4]
	if net.ParseIP(ip) == nil {
		return ""
	}
	return ip
}

// CountMonitoredServers is the licence counter: the union of scan_targets (last windowDays days) and the servers with activity seen in the same window in dash_asset_hourly.
// The source (Guardium, syslog, CloudWatch, Event Hub ...) does not matter. If ClickHouse cannot be read it returns only the target count (the licence counter does not fail).
func CountMonitoredServers(ctx context.Context, pg *sql.DB, conn driver.Conn, windowDays int) (int, error) {
	if pg == nil {
		return 0, fmt.Errorf("metadata db yok")
	}
	var targets []monitoredTarget
	rows, err := pg.QueryContext(ctx, `SELECT engine, host, coalesce(asset,''), coalesce(display_name,'') FROM scan_targets WHERE last_seen >= NOW() - make_interval(days => $1)`, windowDays)
	if err != nil {
		if strings.Contains(err.Error(), "scan_targets") && strings.Contains(err.Error(), "does not exist") {
			rows = nil // very old schema: no table
		} else {
			return 0, err
		}
	}
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var t monitoredTarget
			if err := rows.Scan(&t.engine, &t.host, &t.asset, &t.name); err != nil {
				return 0, err
			}
			targets = append(targets, t)
		}
		if err := rows.Err(); err != nil {
			return 0, err
		}
	}
	var active []monitoredActive
	if conn != nil {
		ch, err := conn.Query(ctx, `SELECT DISTINCT asset, engine FROM dash_asset_hourly
			WHERE hour >= now() - INTERVAL `+fmt.Sprint(windowDays)+` DAY AND engine NOT IN ('UNKNOWN','GUARDIUM') AND NOT match(asset, '^(restore|live|backfill):') AND asset != ''`)
		if err == nil {
			defer ch.Close()
			for ch.Next() {
				var a monitoredActive
				if ch.Scan(&a.asset, &a.engine) == nil {
					active = append(active, a)
				}
			}
		}
		// The cluster name of a DAS instance asset (so that it counts as one with the same cluster's CloudWatch asset). If it cannot be read it is counted without cluster information.
		if len(active) > 0 {
			cl := dasClusterMap(ctx, conn, windowDays)
			for i := range active {
				active[i].cluster = resolveDASCluster(cl, active[i].engine, active[i].asset)
			}
		}
	}
	return countMonitoredUnion(targets, active), nil
}

// dasClusterMap: DAS asset -> cluster mapping (cached; the licence counter and the failed login alarm use the same map; for the key types see resolveDASCluster).
func dasClusterMap(ctx context.Context, conn driver.Conn, windowDays int) map[string]string {
	return dasClusters.get(ctx, windowDays,
		func(ctx context.Context, since time.Time) (map[string]string, error) {
			return queryDASClusters(ctx, conn, "now() - INTERVAL "+fmt.Sprint(windowDays)+" DAY")
		},
		func(ctx context.Context, since time.Time) (map[string]string, error) {
			return queryDASClusters(ctx, conn, "toDateTime("+strconv.FormatInt(since.Unix(), 10)+")")
		})
}

// DAS asset -> cluster mapping cache: the licence counter runs at every evaluation, the 30-day scan of the raw table is not done every time.
// A full scan is rare (dasClusterTTL); calls in between look only at the rows that came since the last scan (with a small overlap) and add the result.
// A failed read does not corrupt the old mapping (if there is no mapping, the old behaviour: counting by instance name).
const (
	dasClusterTTL     = 6 * time.Hour
	dasClusterOverlap = time.Hour
	dasClusterMinGap  = time.Minute // at least this much between incremental queries
)

type dasClusterCache struct {
	mu        sync.Mutex
	m         map[string]string
	days      int
	fullAt    time.Time
	scannedAt time.Time
	now       func() time.Time
}

var dasClusters = &dasClusterCache{}

func (c *dasClusterCache) get(ctx context.Context, days int,
	full func(context.Context, time.Time) (map[string]string, error),
	since func(context.Context, time.Time) (map[string]string, error)) map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	nowF := time.Now
	if c.now != nil {
		nowF = c.now
	}
	t := nowF()
	if c.m != nil && c.days == days && t.Sub(c.fullAt) < dasClusterTTL {
		if t.Sub(c.scannedAt) < dasClusterMinGap {
			return c.m
		}
		inc, err := since(ctx, c.scannedAt.Add(-dasClusterOverlap))
		if err != nil {
			return c.m
		}
		if len(inc) > 0 {
			merged := make(map[string]string, len(c.m)+len(inc))
			for k, v := range c.m {
				merged[k] = v
			}
			for k, v := range inc {
				merged[k] = v
			}
			c.m = merged
		}
		c.scannedAt = t
		return c.m
	}
	m, err := full(ctx, t)
	if err != nil {
		if c.m != nil && c.days == days {
			return c.m
		}
		return map[string]string{}
	}
	c.m, c.days, c.fullAt, c.scannedAt = m, days, t, t
	return m
}

// The cache map carries three kinds of keys (the same map[string]string; since merging is key by key, incremental queries work too):
//
//	"engine|asset"           -> the service name seen in the rows (if unresolved it may be a "cluster-..." identifier)
//	"\x00ls|engine|asset"    -> the DAS stream of the asset (log_source)
//	"\x00rn|log_source"      -> the resolved cluster name of that stream (the first service name that is not an identifier)
//
// The first events of the same stream ("db-..." server, "cluster-..." service) are written before the name resolution finishes; when the name is found ALL assets of the stream (rows with identifiers, instance name,
// the writer's private IP) resolve to the same cluster name (H8).
const (
	dasKeyStream = "\x00ls|"
	dasKeyName   = "\x00rn|"
)

func dasAssetKey(engine, asset string) string {
	return strings.ToLower(engine) + "|" + strings.ToLower(asset)
}

// resolveDASCluster, the cluster name of an asset ("" = not a DAS asset / cluster unknown).
func resolveDASCluster(m map[string]string, engine, asset string) string {
	k := dasAssetKey(engine, asset)
	if ls := m[dasKeyStream+k]; ls != "" {
		if n := m[dasKeyName+ls]; n != "" {
			return n
		}
	}
	return m[k]
}

// queryDASClusters: the (asset, engine) -> cluster name mapping of the DAS rows after from (a ClickHouse time expression) (for the key types see above).
func queryDASClusters(ctx context.Context, conn driver.Conn, from string) (map[string]string, error) {
	dr, err := conn.Query(ctx, `SELECT DISTINCT `+assetExpr+` AS asset, `+engineExpr+` AS engine, service_name, log_source FROM global_db_activity_logs
		WHERE sql_timestamp >= `+from+` AND startsWith(log_source, 'aws-das:') AND service_name != ''`)
	if err != nil {
		return nil, err
	}
	defer dr.Close()
	out := map[string]string{}
	for dr.Next() {
		var a, e, c, ls string
		if err := dr.Scan(&a, &e, &c, &ls); err != nil {
			return nil, err
		}
		dasAddRow(out, e, a, c, ls)
	}
	return out, dr.Err()
}

// dasAddRow: adds a single (engine, asset, service name, log_source) row to the map.
func dasAddRow(out map[string]string, engine, asset, service, logSource string) {
	k := dasAssetKey(engine, asset)
	id := dasStreamID(logSource)
	if cur, ok := out[k]; !ok || (dasResolvedName(service, id) && !dasResolvedName(cur, id)) {
		out[k] = service
	}
	out[dasKeyStream+k] = logSource
	if dasResolvedName(service, id) {
		out[dasKeyName+logSource] = service
	}
}
