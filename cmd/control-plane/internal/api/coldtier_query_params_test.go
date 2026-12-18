// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// If clickhouse-go sees "{name:Type}" in the query text ("{.+:.+}" on a single line) it rejects the positional arguments ("?"): "unsupported query parameter
// type". The cold tier subquery carries "{a,b}" in the file patterns; when the report query was combined with this subquery every report in the "All" range
// failed with this error. The subquery must not match the driver's pattern.
func TestColdSourceSQLDoesNotLookLikeNamedParameters(t *testing.T) {
	st, err := coldtier.Open(coldtier.Config{Endpoint: "192.0.2.183:9400", Bucket: "qs-cold", AccessKey: "ak:1", SecretKey: "s:{k}"})
	if err != nil {
		t.Fatal(err)
	}
	files := []string{
		coldtier.BraceKeys(coldtier.DailyPrefix, []string{"d=20240201", "d=20240202"}, "/day-1.parquet"),
		coldtier.BraceKeys(coldtier.DailyPrefix, []string{"d=20240301", "d=20240302"}, "/day-2.parquet"),
	}
	cols := []coldCol{{Name: "sql_timestamp", Type: "DateTime64(3, 'UTC')"}, {Name: "attrs", Type: "Map(String, String)"}}
	src := coldUnionSource(st, files, cols)
	if !strings.Contains(src, "{") {
		t.Fatalf("test kalıp içermeli: %s", src)
	}
	q := "SELECT count() FROM (SELECT * FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64('2026-08-01 00:00:00', 3, 'UTC')\nUNION ALL\nSELECT * FROM " +
		src + "\nWHERE sql_timestamp < toDateTime64('2026-08-01 00:00:00', 3, 'UTC')) WHERE db_user = ? AND sql_query LIKE ?"
	if regexp.MustCompile("{.+:.+}").MatchString(q) {
		t.Fatalf("sorgu sürücüye adlı parametre gibi görünüyor:\n%s", q)
	}
}
