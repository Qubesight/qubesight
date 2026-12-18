// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"fmt"
	"github.com/qubesight/control-plane/internal/locaudit"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// 2.0.132: Turkish-only user error audit. Every JSON response written during ALL the package's tests (writeJSON / writeJSONError) is scanned:
// if the "error", "detail" or "message" field has a Turkish character and has no English counterpart ("error_en", "detail_en", "message_en") or it is still
// Turkish; or if the "en" side of a {"tr":...,"en":...} pair is empty, the package tests FAIL (TestMain). This is the permanent gate that prevents a Turkish error
// from appearing in the English UI; if a new error message was not written bilingually it is caught in the first test. For messages that carry user data
// there is the locAuditAllow list (only those that show raw data).
// locAuditRec: the package's shared audit recorder (internal/locaudit). It catches Turkish-only, English-only and plain text responses.
// Messages that are test data (text the test wrote itself): not a product message.
var locAuditRec = locaudit.NewRecorder("api", "veritabanı sorgusu başarısız: boom", "silme işareti", "saklama süresi 90 gün",
	// raw technical text / test data: the Go text/template parser output and messages the test wrote itself
	"template: mail_html", "canary failed")

func locAuditHasTR(s string) bool { return turkishRE.MatchString(s) }

func init() {
	responseAudit = func(status int, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		var any0 any
		if json.Unmarshal(b, &any0) != nil {
			return
		}
		where := "?"
		for i := 2; i < 8; i++ {
			if _, f, ln, ok := runtime.Caller(i); ok && !strings.HasSuffix(f, "loc_response.go") && !strings.HasSuffix(f, "assurance.go") && !strings.HasSuffix(f, "guardium.go") {
				where = fmt.Sprintf("%s:%d", f[strings.LastIndex(f, "/")+1:], ln)
				break
			}
		}
		locAuditRec.Walk(where, any0, true)
	}
}

// locAuditExit is called at the end of TestMain: it writes the findings to a file (<QS_LOCAUDIT_DIR>/api.txt), prints the count; exit code 1 if there are findings.
func locAuditExit(code int) int { return locAuditRec.Exit(code) }

// TestLocAuditSelf tests the audit itself: a Turkish-only body is caught, a bilingual body is not.
func TestLocAuditSelf(t *testing.T) {
	r := locaudit.NewRecorder("self")
	r.Walk("t", map[string]any{"error": "geçersiz değer", "error_en": "invalid value"}, true)
	r.Walk("t", map[string]any{"error": "geçersiz değer"}, true)
	r.Walk("t", map[string]any{"x": map[string]any{"tr": "ayar", "en": ""}}, true)
	r.Walk("t", map[string]any{"error": "plain english"}, true)
	r.Walk("t", map[string]any{"error": "the name is required"}, true)
	if len(r.Findings()) != 3 {
		t.Fatalf("expected exactly 3 hits (Turkish-only, empty en, English-only), got %v", r.Findings())
	}
}

// TestLocAuditHookSeesRealResponses: the hook is attached to the real response writers (writeJSON and writeJSONError); a Turkish-only response is caught, a bilingual one is not.
func TestLocAuditHookSeesRealResponses(t *testing.T) {
	saved := locAuditRec
	locAuditRec = locaudit.NewRecorder("hook")
	defer func() { locAuditRec = saved }()
	rec := httptest.NewRecorder()
	writeJSON(rec, 400, map[string]string{"error": "geçersiz değer"})
	writeJSONError(httptest.NewRecorder(), 400, "başka bir geçersiz değer")
	writeJSONErrorLoc(httptest.NewRecorder(), 400, L("üçüncü hata", "third error"))
	writeJSONErrorLoc(httptest.NewRecorder(), 400, Loc{TR: "dördüncü hata"})
	if len(locAuditRec.Findings()) != 5 { // error+detail (writeJSONError), error (writeJSON), error+detail (fourth); the bilingual one is not counted
		t.Fatalf("5 Türkçe-yalnız kayıt beklenirdi (iki dilli olan değil): %v", locAuditRec.Findings())
	}
}

// trOnlyErrLiteral: a Turkish literal written to the "error"/"detail"/"message" field in a JSON error body with no English ("_en") in the same expression.
var trOnlyErrLiteral = regexp.MustCompile(`"(?:error|detail|message)":\s*"(?:[^"\\]|\\.)*[ğüşıöçĞÜŞİÖÇ](?:[^"\\]|\\.)*"`)

// TestNoTurkishOnlyErrorLiteralsInUserFacingHandlers (2.0.132): no Turkish-only error body literal remains in the API packages that return to the user (api, worker/benchmark);
// if a new one is added this test fails (add "message_en" / "error_en" or use writeJSONErrorLoc / errL).
// The metadata and gateway packages are internal (service-to-service) endpoints and are out of scope.
func TestNoTurkishOnlyErrorLiteralsInUserFacingHandlers(t *testing.T) {
	var files []string
	for _, g := range []string{"*.go", "../worker/benchmark_http.go"} {
		m, _ := filepath.Glob(g)
		files = append(files, m...)
	}
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, m := range trOnlyErrLiteral.FindAllStringIndex(src, -1) {
			n++
			end := m[1] + 260
			if end > len(src) {
				end = len(src)
			}
			start := m[0] - 160
			if start < 0 {
				start = 0
			}
			seg := src[start:end]
			if strings.Contains(seg, `_en"`) || strings.Contains(seg, "L(") || strings.Contains(seg, "Loc{") {
				continue
			}
			t.Errorf("%s:%d: Turkish-only error text without an English pair: %s", f, strings.Count(src[:m[0]], "\n")+1, src[m[0]:m[1]])
		}
	}
	if n < 5 {
		t.Fatalf("the scan found only %d literals; the pattern is stale", n)
	}
}

// TestAutoPairTranslatesNestedAndChained: Turkish messages in nested objects and with an inner error chain get an English mapping; the "TR / EN" string is split.
func TestAutoPairTranslatesNestedAndChained(t *testing.T) {
	body := autoPairBody(map[string]any{"steps": []any{map[string]any{"detail": "TCP bağlantısı kuruldu"}},
		"message": "Guardium'a yazılamadı (Guardium eski haline döndürüldü): tuple grubu oluşturulamadı: POST /x: Guardium hatası (1): down",
		"error":   "parolayla bağlanılamadı: ssh: handshake failed: sunucunun SSH host anahtarı onaylanan parmak iziyle eşleşmiyor (beklenen A, gelen B)"})
	b, _ := json.Marshal(body)
	s := string(b)
	for _, want := range []string{`"detail_en":"TCP connection established"`, `the tuple group could not be created`, `"error_en":"could not connect with the password: ssh: handshake failed: the server's SSH host key does not match the confirmed fingerprint (expected A, got B)"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	b2, _ := json.Marshal(autoPairBody(map[string]any{"message": "ön kapıya ulaşılamıyor / the gateway is not reachable"}))
	if !strings.Contains(string(b2), `"message":"ön kapıya ulaşılamıyor"`) || !strings.Contains(string(b2), `"message_en":"the gateway is not reachable"`) {
		t.Errorf("slash pair: %s", b2)
	}
}

// 2.0.132 (Community test findings): channel/rule/object validation messages get an English mapping; licence and disaster recovery messages are bilingual.
func TestCommunityRunFindingsHaveEnglish(t *testing.T) {
	for _, s := range []string{"bilinmeyen kanal türü: email", "kanal adı zorunlu", "bilinmeyen kural türü", "bilinmeyen kural türü: \"x\"", "nesne adı zorunlu", "kural adı zorunlu", "desen boş olamaz: yeniden işlenecek kayıtları seçen bir desen gerekli"} {
		if tr, en := pairEN(s); en == "" || turkishRE.MatchString(en) || tr != s {
			t.Errorf("no English for %q: %q", s, en)
		}
	}
	if l := locOfErr(errL("yeniden denenecek başarısız bir felaket kurtarma yok", "no failed disaster restore to retry")); l.EN != "no failed disaster restore to retry" {
		t.Errorf("disaster: %+v", l)
	}
}

// TestNoPlainTextHTTPErrorsInAPI (2.0.133): there is no plain-text (http.Error) response in internal/api; error responses are bilingual JSON.
func TestNoPlainTextHTTPErrorsInAPI(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	// Allow-list: exception with a justification (none at present).
	allow := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for i, ln := range strings.Split(string(b), "\n") {
			if strings.Contains(ln, "http.Error(") && !strings.HasPrefix(strings.TrimSpace(ln), "//") {
				if _, ok := allow[f]; !ok {
					t.Errorf("%s:%d: plain-text http.Error answer; use writeJSONErrorLoc(w, status, L(tr, en))", f, i+1)
				}
			}
		}
	}
}

// englishUserErrLiteral: an English-only literal in calls that return to the user: writeJSONError(w, code, "..."), "error"/"detail"/"message": "..." bodies.
var englishUserErrLiteral = regexp.MustCompile(`(?:writeJSONError\(\s*w,\s*[\w.]+,\s*|"(?:error|detail|message)":\s*)"((?:[^"\\]|\\.)*)"`)

// locAllowEnglishLiteral: constants that look English-only but are not product messages (with justification).
var locAllowEnglishLiteral = map[string]string{
	// Large model tool protocol: a tool result returned to the model / an event field read in the UI only as a status code; not user text.
	"invalid arguments":                   "assistant_chat tool_end event code",
	"arguments_json is not a JSON object": "tool result returned to the model, not shown",
	"unknown tool":                        "tool result returned to the model, not shown",
}

// TestNoEnglishOnlyErrorLiteralsInUserFacingHandlers: no English error text without a Turkish counterpart remains (or it is in the allow-list with its justification).
func TestNoEnglishOnlyErrorLiteralsInUserFacingHandlers(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	m2, _ := filepath.Glob("../worker/benchmark_http.go")
	files = append(files, m2...)
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		src := string(b)
		for _, m := range englishUserErrLiteral.FindAllStringSubmatchIndex(src, -1) {
			lit := src[m[2]:m[3]]
			if !strings.Contains(lit, " ") || locaudit.TurkishRE.MatchString(lit) || !locaudit.EnglishRE.MatchString(lit) {
				continue
			}
			n++
			if _, ok := locAllowEnglishLiteral[lit]; ok {
				continue
			}
			start := m[0] - 120
			if start < 0 {
				start = 0
			}
			end := m[1] + 200
			if end > len(src) {
				end = len(src)
			}
			seg := src[start:end]
			if strings.Contains(seg, `_en"`) || strings.Contains(seg, "L(") || strings.Contains(seg, "Loc{") || strings.Contains(seg, "errL(") {
				continue
			}
			t.Errorf("%s:%d: English-only error text without a Turkish twin: %q", f, strings.Count(src[:m[0]], "\n")+1, lit)
		}
	}
	t.Logf("%d English-looking error literals scanned", n)
}
