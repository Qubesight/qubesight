// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/qubesight/control-plane/internal/notify"
	"net"
	"strconv"
	"time"
)

// scanErrorKindTR is the Turkish equivalent of the scan error class in the alert text.
func scanErrorKindTR(kind string) string {
	switch kind {
	case "auth":
		return "kimlik doğrulama"
	case "network":
		return "ağ/bağlantı"
	case "tls":
		return "TLS"
	case "permission":
		return "yetki"
	case "timeout":
		return "zaman aşımı"
	case "config":
		return "yapılandırma"
	case "unsupported":
		return "desteklenmiyor"
	}
	return "diğer"
}

// scanErrorKindEN is the English of scanErrorKindTR.
func scanErrorKindEN(kind string) string {
	switch kind {
	case "auth":
		return "authentication"
	case "network":
		return "network/connection"
	case "tls":
		return "TLS"
	case "permission":
		return "permission"
	case "timeout":
		return "timeout"
	case "config":
		return "configuration"
	case "unsupported":
		return "unsupported"
	}
	return "other"
}

// evalHealthScanFailed: raises an alert if a server's sensitive data scan fails repeatedly (account rejected, server unreachable ...);
// a later successful scan resolves the alert. Targets for which no credentials were ever entered are not counted as errors; they show as "missing" on the dashboard and scorecard.
func evalHealthScanFailed(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	db := scanHealthDB(e)
	if db == nil {
		return stateful(nil), nil
	}
	list, err := failingScanTargets(ctx, db, pInt(ec.Rule.Params, "consecutive_failures", 3))
	if err != nil {
		return evalResult{}, err
	}
	var ms []Match
	for _, f := range list {
		addr := net.JoinHostPort(f.Host, strconv.Itoa(f.Port))
		ms = append(ms, Match{Fingerprint: "scan|failed|" + f.ID, Title: "Hassas veri taraması başarısız: " + f.Name, Count: 1,
			Summary:   fmt.Sprintf("%s (%s, %s) taraması art arda %d kez başarısız oldu (%s): %s", f.Name, f.Engine, addr, f.Failures, scanErrorKindTR(f.ErrorKind), trunc(f.Error, 300)),
			TitleEN:   "Sensitive data scan failed: " + f.Name,
			SummaryEN: fmt.Sprintf("The scan of %s (%s, %s) failed %d times in a row (%s): %s", f.Name, f.Engine, addr, f.Failures, scanErrorKindEN(f.ErrorKind), trunc(f.Error, 300)),
			Evidence:  map[string]any{"target_id": f.ID, "engine": f.Engine, "address": addr, "error_kind": f.ErrorKind, "error": trunc(f.Error, 500), "consecutive_failures": f.Failures},
			Fields: []notify.Field{{Name: "Sunucu", Value: f.Name + " (" + addr + ")"}, {Name: "Motor", Value: f.Engine}, {Name: "Hata türü", Value: scanErrorKindTR(f.ErrorKind), ValueEN: scanErrorKindEN(f.ErrorKind)},
				{Name: "Hata", Value: trunc(f.Error, 200)}}})
	}
	return stateful(ms), nil
}

// FailingScan is the summary of a target that keeps failing its scan, as needed for the health rule.
type FailingScan struct {
	ID         string
	Name       string
	Engine     string
	Host       string
	Port       int
	ErrorKind  string
	Error      string
	Failures   int
	LastScanAt *time.Time
}

func failingScanTargets(ctx context.Context, db *sql.DB, n int) ([]FailingScan, error) {
	if db == nil {
		return nil, errScanNoDB
	}
	if n < 1 {
		n = 1
	}
	rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(NULLIF(display_name,''), host), engine, host, port, COALESCE(last_error_kind,''), COALESCE(last_error,''), consecutive_failures, last_scan_at
		FROM scan_targets WHERE status = $1 AND enabled AND consecutive_failures >= $2 ORDER BY consecutive_failures DESC, id`, "failed", n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FailingScan
	for rows.Next() {
		var f FailingScan
		var last sql.NullTime
		if err := rows.Scan(&f.ID, &f.Name, &f.Engine, &f.Host, &f.Port, &f.ErrorKind, &f.Error, &f.Failures, &last); err != nil {
			return nil, err
		}
		if last.Valid {
			t := last.Time
			f.LastScanAt = &t
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
