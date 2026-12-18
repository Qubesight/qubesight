// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"testing"
)

// Fake driver: returns a fixed result set (to test the container logic without a server).
type fakeDrv struct {
	cols []string
	rows [][]driver.Value
}

func (d *fakeDrv) Open(string) (driver.Conn, error) { return &fakeConn{d}, nil }

type fakeConn struct{ d *fakeDrv }

func (c *fakeConn) Prepare(q string) (driver.Stmt, error) { return &fakeStmt{c.d}, nil }
func (c *fakeConn) Close() error                          { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)             { return nil, io.EOF }

type fakeStmt struct{ d *fakeDrv }

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }
func (s *fakeStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, io.EOF
}
func (s *fakeStmt) Query([]driver.Value) (driver.Rows, error) { return &fakeRows{d: s.d}, nil }

type fakeRows struct {
	d *fakeDrv
	i int
}

func (r *fakeRows) Columns() []string { return r.d.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.i >= len(r.d.rows) {
		return io.EOF
	}
	copy(dest, r.d.rows[r.i])
	r.i++
	return nil
}

func fakeRowsFor(t *testing.T, d *fakeDrv) *sql.Rows {
	t.Helper()
	sql.Register("fake"+t.Name(), d)
	db, err := sql.Open("fake"+t.Name(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	rows, err := db.Query("x")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rows.Close() })
	return rows
}

func TestReadCappedRowsAndValues(t *testing.T) {
	long := strings.Repeat("ş", 600)
	d := &fakeDrv{cols: []string{"a", "b"}, rows: [][]driver.Value{{"1", long}, {int64(2), nil}, {"3", "x"}, {"4", "y"}}}
	called := false
	res, err := readCapped(fakeRowsFor(t, d), QueryRequest{MaxRows: 3}.norm(), func() { called = true })
	if err != nil || len(res.Rows) != 3 || !res.Truncated || !called {
		t.Fatalf("%v %+v called=%v", err, res, called)
	}
	if got := []rune(res.Rows[0][1]); len(got) != DefaultQueryMaxValue || res.ValueTruncated != 1 {
		t.Fatalf("value cap: %d trunc=%d", len(got), res.ValueTruncated)
	}
	if res.Rows[1][0] != "2" || res.Rows[1][1] != "" { // number to text, NULL to empty string
		t.Fatalf("%v", res.Rows[1])
	}
}

func TestReadCappedExactlyAtCapIsNotTruncated(t *testing.T) {
	d := &fakeDrv{cols: []string{"a"}, rows: [][]driver.Value{{"1"}, {"2"}}}
	res, err := readCapped(fakeRowsFor(t, d), QueryRequest{MaxRows: 2}.norm(), nil)
	if err != nil || len(res.Rows) != 2 || res.Truncated {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestReadCappedColumnCap(t *testing.T) {
	cols := make([]string, 5)
	for i := range cols {
		cols[i] = string(rune('a' + i))
	}
	_, err := readCapped(fakeRowsFor(t, &fakeDrv{cols: cols}), QueryRequest{MaxCols: 3}.norm(), nil)
	if err == nil || KindOf(err) != KindConfig {
		t.Fatalf("want config error, got %v", err)
	}
}

func TestQuerySupportedAndDefaults(t *testing.T) {
	for _, e := range []string{PostgreSQL, MySQL, SQLServer, Oracle} {
		if !QuerySupported(e) {
			t.Errorf("%s must support query", e)
		}
	}
	for _, e := range []string{MongoDB, Couchbase, "x"} {
		if QuerySupported(e) {
			t.Errorf("%s must not", e)
		}
	}
	r := QueryRequest{}.norm()
	if r.Timeout != DefaultQueryTimeout || r.MaxRows != DefaultQueryMaxRows || r.MaxCols != DefaultQueryMaxCols || r.MaxValueLen != DefaultQueryMaxValue {
		t.Fatalf("%+v", r)
	}
	if (QueryRequest{Timeout: 99 * MaxQueryTimeout}).norm().Timeout != MaxQueryTimeout {
		t.Fatal("timeout must be clamped")
	}
	if _, err := RunQuery(context.Background(), Params{Engine: MongoDB, Host: "h"}, QueryRequest{SQL: "SELECT 1"}); KindOf(err) != KindUnsupported {
		t.Fatalf("%v", err)
	}
	var _ QuerySession = (*pgSession)(nil)
	var _ QuerySession = (*mysqlSession)(nil)
	var _ QuerySession = (*mssqlSession)(nil)
	var _ QuerySession = (*oracleSession)(nil)
}
