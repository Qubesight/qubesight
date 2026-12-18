// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

func TestRedactBundleLine(t *testing.T) {
	cases := map[string]string{
		`dial postgres://qs:S3cretPw@pg:5432/qs failed`:                      "S3cretPw",
		`{"password":"hunter22","user":"a"}`:                                 "hunter22",
		`Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.abc.def`:                 "eyJhbGciOiJIUzI1NiJ9",
		`aws key AKIAIOSFODNN7EXAMPLE used`:                                  "IOSFODNN7EXAMPLE",
		`license_key=QS-ABCD-1234-EFGH loaded`:                               "QS-ABCD-1234-EFGH",
		`sasl_password: "kafka-pass-1"`:                                      "kafka-pass-1",
		`-----BEGIN RSA PRIVATE KEY-----MIIEow-----END RSA PRIVATE KEY-----`: "MIIEow",
		`mysql dsn user:pw@tcp(h)/db?password=abc123&tls=true`:               "abc123",
	}
	for in, secret := range cases {
		out := redactBundleLine(in)
		if strings.Contains(out, secret) {
			t.Errorf("sızıntı: %q → %q", in, out)
		}
	}
	if got := redactBundleLine("2026-11-16T10:00:00Z worker started 12 consumers"); got != "2026-11-16T10:00:00Z worker started 12 consumers" {
		t.Errorf("zararsız satır değişti: %q", got)
	}
}
