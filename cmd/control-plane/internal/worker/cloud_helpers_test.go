// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"fmt"
	"reflect"
	"strings"
)

type eventHubTestConn struct {
	ch.Conn
	rows        *eventHubTestRows
	queryErr    error
	execErr     error
	execQueries []string
}

type eventHubTestRows struct {
	driver.Rows
	columns      []string
	records      []map[string]any
	index        int
	closed       bool
	scanErr      error
	iterationErr error
}

// fakeCfgQuery supplies the fake connection's rows as the settings query.
func fakeCfgQuery(c *eventHubTestConn) cfgQuery {
	return func(ctx context.Context, query string) (cfgRows, error) {
		rows, err := c.Query(ctx, query)
		if err != nil {
			return nil, err
		}
		return rows, nil
	}
}

func (c *eventHubTestConn) Exec(_ context.Context, query string, _ ...any) error {
	if c.execErr != nil {
		return c.execErr
	}
	c.execQueries = append(c.execQueries, query)
	return nil
}

func (c *eventHubTestConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	if c.queryErr != nil {
		return nil, c.queryErr
	}
	projection := strings.SplitN(strings.SplitN(query, "SELECT", 2)[1], "FROM", 2)[0]
	for _, col := range strings.Split(projection, ",") {
		c.rows.columns = append(c.rows.columns, strings.TrimSpace(col))
	}
	return c.rows, nil
}

func (r *eventHubTestRows) Next() bool {
	if r.index >= len(r.records) {
		return false
	}
	r.index++
	return true
}

func (r *eventHubTestRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != len(r.columns) {
		return fmt.Errorf("columns=%d destinations=%d", len(r.columns), len(dest))
	}
	for i, col := range r.columns {
		v, ok := r.records[r.index-1][col]
		if !ok {
			return fmt.Errorf("unknown column %s", col)
		}
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(v))
	}
	return nil
}

func (r *eventHubTestRows) Close() error { r.closed = true; return nil }

func (r *eventHubTestRows) Err() error { return r.iterationErr }
