// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// opsTextTables: operational text translation tables (ops_text_i18n.go). A new table is added here.
var opsTextTables = map[string]*enTable{
	"cold":         coldTextTable,
	"backupNow":    backupNowTextTable,
	"guardiumSNMP": guardiumSNMPTextTable,
	"lifecycle":    lifecycleTextTable,
	"auditChain":   auditChainTextTable,
}

// Every English text must be filled and must not contain Turkish letters; patterns must match from start to end.
func TestOpsTextTablesEnglish(t *testing.T) {
	for name, tbl := range opsTextTables {
		for tr, en := range tbl.exact {
			if strings.TrimSpace(tr) == "" || strings.TrimSpace(en) == "" {
				t.Errorf("%s: boş girdi %q → %q", name, tr, en)
			}
			if strings.ContainsAny(en, turkishLetters) {
				t.Errorf("%s: İngilizce metinde Türkçe harf: %q", name, en)
			}
		}
		for _, p := range tbl.patterns {
			src := p.re.String()
			if !strings.HasPrefix(src, "^") || !strings.HasSuffix(src, "$") {
				t.Errorf("%s: kalıp baştan sona eşleşmeli: %s", name, src)
			}
			if strings.TrimSpace(p.en) == "" || strings.ContainsAny(p.en, turkishLetters) {
				t.Errorf("%s: kalıbın İngilizcesi boş ya da Türkçe harf içeriyor: %q", name, p.en)
			}
		}
	}
}

func TestSmallEnglishHelpers(t *testing.T) {
	if got := reportColumnSourceEN("GDM_SESSION.DB_USER (oturumdan)"); got != "GDM_SESSION.DB_USER (from the session)" {
		t.Errorf("oturumdan: %q", got)
	}
	if got := reportColumnSourceEN("GDM_ACCESS.CLIENT_IP (ACCESS_ID ile)"); got != "GDM_ACCESS.CLIENT_IP (via ACCESS_ID)" {
		t.Errorf("ACCESS_ID: %q", got)
	}
	if got := reportColumnSourceEN("GDM_CONSTRUCT_INSTANCE.CONSTRUCT_ID (INSTANCE_ID ile)"); got != "GDM_CONSTRUCT_INSTANCE.CONSTRUCT_ID (via INSTANCE_ID)" {
		t.Errorf("INSTANCE_ID: %q", got)
	}
	if got := reportColumnSourceEN("— (QubeSight olay türü)"); got != "— (QubeSight event type)" {
		t.Errorf("olay türü: %q", got)
	}
	if got := reportColumnSourceEN("GDM_CONSTRUCT_TEXT.FULL_SQL"); got != "" {
		t.Errorf("eksiz kaynak: %q", got)
	}
	// The English of every source text the code produces must not contain Turkish letters.
	for _, kind := range []byte{restoreKindSQL, restoreKindSession, 0} {
		for _, col := range []string{"db_user", "client_ip", "construct_id", "request_type", "sql_query", "session_start"} {
			if src := reportColumnSource(kind, col); src != "" {
				en := orTR(reportColumnSourceEN(src), src)
				if strings.ContainsAny(en, turkishLetters) {
					t.Errorf("%d/%s: %q", kind, col, en)
				}
			}
		}
	}
	if userEN("(bilinmeyen)") != "(unknown)" || userEN("SCOTT") != "SCOTT" {
		t.Error("userEN")
	}
	if healthDetailEN("12 dk") != "12 min" || healthDetailEN("3/4") != "3/4" {
		t.Error("healthDetailEN")
	}
	if got := excessDiskNoteEN("gc1 /var %85 (+3 puan/24 saat); gc2 /var %40"); got != "gc1 /var 85% (+3 points/24 h); gc2 /var 40%" {
		t.Errorf("excessDiskNoteEN: %q", got)
	}
	c := tupleActivity{IgnoreTuple: IgnoreTuple{DBUser: "APP", ClientIP: "10.1.1.1", SourceProgram: "JDBC"}, WindowHours: 4, RecentPerHour: 125000, BaselineDays: 14, BaselineAvg: 2300, Ratio: 54, SharePercent: 61}
	for _, nt := range []bool{false, true} {
		c.NewTuple = nt
		if en := excessSummaryEN(c, "gc1 /var %85 (+3 puan/24 saat)"); strings.ContainsAny(en, turkishLetters) || !strings.Contains(en, "125 thousand") {
			t.Errorf("excessSummaryEN: %q", en)
		}
	}
	if formatNumberWithCommas(17907902) != "17,907,902" {
		t.Error("formatNumberWithCommas")
	}
}
