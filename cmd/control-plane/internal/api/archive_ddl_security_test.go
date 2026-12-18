// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/xwb1989/sqlparser"
)

func TestArchiveDDLRejectsExternalIOAndExecutableSQL(t *testing.T) {
	base := "CREATE TABLE `GDM_TEST` (`id` bigint NOT NULL, PRIMARY KEY (`id`))"
	for _, suffix := range []string{
		" ENGINE=FEDERATED CONNECTION='mysql://attacker/db/t'",
		" ENGINE=InnoDB DATA DIRECTORY='/tmp/attacker'",
		" ENGINE=MyISAM INDEX DIRECTORY='/tmp/attacker'",
		" ENGINE=MRG_MYISAM UNION=(mysql.user)",
		" ENGINE=InnoDB TABLESPACE mysql",
		" ENGINE=InnoDB AS SELECT * FROM mysql.user",
		" ENGINE=InnoDB; DROP DATABASE mysql",
		" ENGINE=InnoDB /*!50100 DATA DIRECTORY='/tmp/attacker' */",
		" ENGINE=InnoDB AVG_ROW_LENGTH=300 CONNECTION='mysql://attacker/db/t'",
	} {
		if out, err := safeArchiveCreateTable(base+suffix, "GDM_TEST"); err == nil {
			t.Errorf("unsafe DDL accepted: %s", out)
		}
	}
	for _, suffix := range []string{
		" ENGINE=InnoDB DEFAULT CHARSET=utf8mb3 ROW_FORMAT=DYNAMIC",
		" ENGINE=MyISAM AUTO_INCREMENT=100 DEFAULT CHARACTER SET latin1 COLLATE latin1_swedish_ci",
	} {
		out, err := safeArchiveCreateTable(base+suffix, "GDM_TEST")
		if err != nil {
			t.Fatalf("valid archive: %v", err)
		}
		if _, err := sqlparser.ParseStrictDDL(out); err != nil {
			t.Fatalf("invalid generated SQL: %v", err)
		}
	}
	// Whatever follows COMMENT is dropped, never executed.
	if out, err := safeArchiveCreateTable(base+" ENGINE=InnoDB COMMENT='x' DATA DIRECTORY='/tmp/attacker'", "GDM_TEST"); err == nil && strings.Contains(strings.ToUpper(out), "DIRECTORY") {
		t.Fatalf("option after COMMENT kept: %s", out)
	}
	if _, err := safeArchiveCreateTable(base+" ENGINE=InnoDB", "OTHER"); err == nil {
		t.Fatal("different target accepted")
	}
}

func TestArchiveDDLAcceptsTheKnownRestoreTableLayouts(t *testing.T) {
	for _, table := range guardiumRestoreTables {
		// mysqldump quotes identifiers, including TIMESTAMP and COUNT.
		columns := regexp.MustCompile("(?m)^(\\s*)([A-Z_][A-Z0-9_]*)(\\s+)").ReplaceAllString(guardiumRestoreColumns[table], "$1`$2`$3")
		stmt := "CREATE TABLE `" + table + "` (" + columns + ") ENGINE=InnoDB DEFAULT CHARSET=utf8mb3"
		if _, err := safeArchiveCreateTable(stmt, table); err != nil {
			t.Errorf("%s: %v", table, err)
		}
	}
}

func TestArchiveDDLEnumValuesRemainLiteralOnRoundTrip(t *testing.T) {
	input := "CREATE TABLE `GDM_TEST` (`value` enum('a\\'b', 'c\\\\d')) ENGINE=InnoDB"
	out, err := safeArchiveCreateTable(input, "GDM_TEST")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := sqlparser.ParseStrictDDL(out)
	if err != nil {
		t.Fatalf("generated enum SQL invalid: %v", err)
	}
	values := parsed.(*sqlparser.DDL).TableSpec.Columns[0].Type.EnumValues
	if values[0] != "'a'b'" || values[1] != "'c\\d'" {
		t.Fatalf("enum changed: %q", values)
	}
}

func TestGuardiumCredentialRequestsDoNotFollowRedirects(t *testing.T) {
	useGuardiumTLSForTest(t, GuardiumTLSSettings{Mode: guardiumTLSInsecure})
	called := false
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer destination.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	resp, err := newGuardiumHTTPClient().Post(source.URL, "application/x-www-form-urlencoded", strings.NewReader("password=private"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if called || resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatal("credential request followed redirect")
	}
}

func TestGuardiumTLSVerifiesTheApplianceUnlessExplicitlyDisabled(t *testing.T) {
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer source.Close()
	for _, mode := range []string{guardiumTLSVerify, guardiumTLSInsecure} {
		useGuardiumTLSForTest(t, GuardiumTLSSettings{Mode: mode})
		resp, err := newGuardiumHTTPClient().Get(source.URL)
		if resp != nil {
			resp.Body.Close()
		}
		if (mode == guardiumTLSInsecure) != (err == nil) {
			t.Fatalf("TLS verification mode=%q: %v", mode, err)
		}
	}
}

func TestBootstrapCredentialStepsNeverExposeSecrets(t *testing.T) {
	for _, step := range []string{"2. OAuth Client Kaydı (grdapi)", "4. REST API Token Talebi"} {
		for _, status := range []string{"running", "success", "error"} {
			out, err := json.Marshal(safeBootstrapStep(GuardiumBootstrapStep{
				Step: step, Status: status, Command: "password=private", Output: "access_token=private", Detail: "Secret: private",
			}))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), "private") {
				t.Fatalf("credential leaked: %s", out)
			}
		}
	}
}

// Guardium's own DDL as MySQL 8.4 shows it after a lab import (lab 2026-10-22). AVG_ROW_LENGTH used to be rejected, the archive DDL was
// silently replaced by the built-in layout and every import then failed with "Schema mismatch". The regenerated statement was also run on
// MySQL 8.4 for all nine lab tables: SHOW CREATE TABLE matched the original byte for byte.
func TestArchiveDDLAcceptsGuardiumMysqldumpOptions(t *testing.T) {
	const real = "CREATE TABLE `GDM_CONSTRUCT_TEXT__0` (\n" +
		"  `CONSTRUCT_TEXT_ID` bigint NOT NULL AUTO_INCREMENT,\n" +
		"  `RETURNED_DATA` mediumtext,\n" +
		"  `TIMESTAMP` timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,\n" +
		"  `ORIGINAL_TIMEZONE` varchar(8) DEFAULT '+03:00',\n" +
		"  `COLLECTOR_ID` int NOT NULL DEFAULT '-1',\n" +
		"  PRIMARY KEY (`CONSTRUCT_TEXT_ID`,`TIMESTAMP`,`COLLECTOR_ID`),\n" +
		"  KEY `GDM_CONSTRUCT_TEXT_I3` (`RETURNED_DATA`(64))\n" +
		") ENGINE=InnoDB AUTO_INCREMENT=756228000000192798 DEFAULT CHARSET=utf8mb3 AVG_ROW_LENGTH=300 COMMENT='guardium''s table'"
	out, err := safeArchiveCreateTable(real, "GDM_CONSTRUCT_TEXT__0")
	if err != nil {
		t.Fatalf("Guardium DDL rejected: %v", err)
	}
	if _, err := sqlparser.ParseStrictDDL(out); err != nil {
		t.Fatalf("invalid generated SQL: %v\n%s", err, out)
	}
	for _, want := range []string{"AVG_ROW_LENGTH=300", "AUTO_INCREMENT=756228000000192798", "(RETURNED_DATA(64))", "on update current_timestamp"} {
		if !strings.Contains(strings.ToLower(out), strings.ToLower(want)) {
			t.Errorf("generated DDL lost %q:\n%s", want, out)
		}
	}
	if strings.Contains(strings.ToUpper(out), "COMMENT") {
		t.Errorf("table comment copied from the archive:\n%s", out)
	}
}
