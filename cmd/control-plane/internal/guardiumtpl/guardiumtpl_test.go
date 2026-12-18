// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumtpl

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// ALL alert variables in the Guardium document (the table the user pasted). The full template carries all of them; only those in Omitted are deliberately absent.
var guardiumDocumentedVariables = []string{
	"analyzedClientIP", "AppEventType", "AppUserName", "AuthorizationCode", "BindVarVal", "category", "CICSUser", "classification", "ClientAcctng", "ClientApplname",
	"clientHostname", "clientIP", "clientPort", "ClientWrkstn", "compressed_uid_chain", "ConstructID", "CurrentDBUser", "DBName", "DBProtocol", "DBProtocolVersion",
	"DBUser", "EndUser", "EventDate", "EventValueNum", "EventValueStr", "IMSPartArea", "lastError", "netProtocol", "Object", "objectType", "OSUser", "Program",
	"ProcessID", "receiptTime", "receiptTimeMills", "RecordsAffected", "requestType", "ResponseLength", "ReturnedDataCount", "ruleDescription", "ruleID", "SenderIP",
	"serverHostname", "serverIP", "serverPort", "serverType", "serviceName", "SessionID", "sessionStart", "sessionStartMills", "severity", "SourceProgram", "SQLNoValue",
	"SQLString", "SQLTimestamp", "Subject", "succeeded", "uid_chain", "UnitOfWork", "Verb", "violationID",
}

var canon = func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "")) }

func TestTheFullTemplateCarriesEveryDocumentedGuardiumVariable(t *testing.T) {
	inTemplate := map[string]bool{}
	for _, v := range Vars {
		if inTemplate[v.Name] {
			t.Fatalf("değişken iki kez var: %s", v.Name)
		}
		inTemplate[v.Name] = true
	}
	documented := map[string]bool{}
	for _, n := range guardiumDocumentedVariables {
		documented[n] = true
		if !inTemplate[n] && Omitted[n] == "" {
			t.Errorf("belgelenmiş Guardium değişkeni %%%%%s tam şablonda yok ve Omitted'da gerekçesi yok", n)
		}
	}
	for n := range inTemplate {
		if !documented[n] {
			t.Errorf("şablondaki %%%%%s Guardium belgesinde yok (yazım hatası?)", n)
		}
	}
	for n := range Omitted {
		if inTemplate[n] {
			t.Errorf("%s hem şablonda hem Omitted'da", n)
		}
	}
	if len(guardiumDocumentedVariables) != 61 {
		t.Fatalf("Guardium değişken listesi 61 girdi olmalı (belgedeki tablo): %d", len(guardiumDocumentedVariables))
	}
}

// The keys must be unique regardless of case and underscore: a duplicate key drops the second silently by the "first value wins" rule and marks the event.
func TestKeysAreUniqueAfterCanonicalisation(t *testing.T) {
	seen := map[string]string{"ruledescription": "(başlık)"}
	for _, v := range Vars {
		k := canon(v.Key)
		if prev, dup := seen[k]; dup && !(v.Name == "ruleDescription") {
			t.Errorf("anahtar %q (%s) daha önce %s olarak kullanıldı", v.Key, v.Name, prev)
		}
		seen[k] = v.Name
	}
}

func TestOrderRulesSqlLastServerFactsFirstDelayedBlockIsOptional(t *testing.T) {
	if got := Vars[len(Vars)-1]; got.Key != "sql" {
		t.Fatalf("SQL en son alan olmalı: %+v", got)
	}
	if got := Vars[len(Vars)-2]; got.Key != "sqlNoValue" {
		t.Fatalf("SQL'den hemen önce sqlNoValue (istemci metni) gelmeli: %+v", got)
	}
	idx := map[string]int{}
	for i, v := range Vars {
		idx[v.Name] = i
	}
	// the text fields determined by the client come AFTER dbUser (dbUser is the most important identity: the first); the server facts before it.
	clientText := []string{"DBUser", "OSUser", "AppUserName", "SourceProgram", "DBName", "serviceName", "clientHostname", "CurrentDBUser", "EndUser", "CICSUser", "ClientApplname", "ClientWrkstn",
		"ClientAcctng", "Program", "ProcessID", "UnitOfWork", "IMSPartArea", "AuthorizationCode", "AppEventType", "EventDate", "EventValueNum", "EventValueStr", "BindVarVal", "Verb",
		"Object", "objectType", "lastError", "SQLNoValue", "SQLString"}
	for _, n := range clientText {
		if idx[n] < idx["DBUser"] {
			t.Errorf("%s istemci metnidir ve DBUser'dan sonra gelmeli", n)
		}
	}
	for _, n := range []string{"ruleID", "ruleDescription", "severity", "violationID", "receiptTime", "serverIP", "serverPort", "clientIP", "clientPort", "requestType", "SessionID"} {
		if idx[n] > idx["DBUser"] {
			t.Errorf("%s sunucu tarafı olgudur ve DBUser'dan önce gelmeli", n)
		}
	}
	// devTime (receiptTime) is the FIRST time key: the listener takes the event time from the first time key from the left.
	for _, n := range []string{"receiptTimeMills", "SQLTimestamp"} {
		if idx[n] < idx["receiptTime"] {
			t.Errorf("%s receiptTime'dan önce gelmemeli", n)
		}
	}
	// the delayed variables a single block, before the client texts
	var delayed []string
	for _, v := range Vars {
		if v.Delayed {
			delayed = append(delayed, v.Name)
			if idx[v.Name] > idx["DBUser"] {
				t.Errorf("gecikmeli %s istemci metinlerinden önce gelmeli", v.Name)
			}
		}
	}
	if strings.Join(delayed, ",") != "RecordsAffected,ResponseLength,succeeded,uid_chain,compressed_uid_chain" {
		t.Fatalf("gecikmeli değişkenler Guardium belgesindeki beşlidir: %v", delayed)
	}
	a, b := Template(false), Template(true)
	for _, n := range delayed {
		if strings.Contains(a, "%%"+n) || !strings.Contains(b, "%%"+n) {
			t.Errorf("%s yalnızca gecikmeli şablonda olmalı", n)
		}
	}
}

func TestInstantiateLeavesNoPlaceholderAndKeepsTheSqlLast(t *testing.T) {
	c := Ctx{Now: time.Date(2026, 10, 19, 22, 10, 5, 0, time.UTC)}
	for _, delayed := range []bool{false, true} {
		line, err := Instantiate(Template(delayed), c)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(line, "%%") {
			t.Fatalf("yer tutucu kaldı: %s", line)
		}
		if !strings.HasPrefix(line, "LEEF:1.0|IBM|Guardium|11.0|Failed logins from outside|ruleID=20123|") {
			t.Fatalf("başlık/ilk alan: %.120s", line)
		}
		if !strings.HasSuffix(line, "|sql="+DefaultSQL) {
			t.Fatalf("SQL en sonda olmalı: …%s", line[len(line)-120:])
		}
		if !strings.Contains(line, "|dbUser=qs_template_test|") || !strings.Contains(line, "|devTime=2026-10-19 22:10:05|") {
			t.Fatalf("dbUser ve devTime örnekleri: %s", line)
		}
	}
	if _, err := Instantiate("LEEF:1.0|x|%%NoSuchVariable", c); err == nil {
		t.Fatal("bilinmeyen değişken hata vermeli")
	}
}

// The templates stay short (for the Guardium template field and the UDP packet): if the measured upper limit is exceeded a conscious decision is needed.
func TestTemplateStaysCompact(t *testing.T) {
	if n := len(Template(false)); n > 1700 {
		t.Fatalf("tam şablon %d karakter (sınır 1700)", n)
	}
	if n := len(Template(true)); n > 1950 {
		t.Fatalf("gecikmeli tam şablon %d karakter (sınır 1950)", n)
	}
}

// The template blocks in docs/GUARDIUM_LIVE.md must be IDENTICAL to the text produced from this package: the document cannot be edited by hand and drift from the code.
func TestTheDocumentCarriesTheTemplatesVerbatim(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "docs", "GUARDIUM_LIVE.md"))
	if err != nil {
		t.Skipf("belge okunamadı (depo dışından çalışıyor): %v", err)
	}
	for _, c := range []struct {
		marker  string
		delayed bool
	}{{"guardium-template:full", false}, {"guardium-template:full-delayed", true}} {
		re := regexp.MustCompile("(?s)<!-- " + regexp.QuoteMeta(c.marker) + " -->\\s*```[a-z]*\\n(.*?)\\n```")
		m := re.FindSubmatch(doc)
		if m == nil {
			t.Fatalf("belgede %q işaretli şablon bloğu yok", c.marker)
		}
		if got, want := strings.TrimSpace(string(m[1])), Template(c.delayed); got != want {
			t.Errorf("belgedeki %q şablonu koddan ayrışmış.\nbelge: %s\nkod:   %s", c.marker, got, want)
		}
	}
}
