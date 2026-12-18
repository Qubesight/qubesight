// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package locaudit is the common gate that checks that texts returned to the user are bilingual (Turkish + English) (2.0.133).
//
// Production code knows this package only for the Hook variable; the tests set up the audit: every package that serves users binds its response writer to
// Check and calls Exit in TestMain. Findings are reported (a) as a test failure by the package's last test (zz_locaudit_test.go: Recorder.RequireClean),
// (b) by writing to the file <package>.txt under QS_LOCAUDIT_DIR (default: os.TempDir()/qs-locaudit), (c) as a count to stderr; this way
// the findings of a passing package are visible too. The static gate is in static_test.go.
package locaudit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/qubesight/control-plane/internal/locerr"
)

// TurkishRE: a Turkish character or a common Turkish word (same as locerr.TurkishRE).
var TurkishRE = locerr.TurkishRE

// EnglishRE: a sign of an English sentence (plain English error text with two or more words). Single-word codes (forbidden, capability_disabled) are not counted.
var EnglishRE = regexp.MustCompile(`(?i)\b(?:is|are|was|were|not|the|must|cannot|can't|required|invalid|failed|unable|no such|does not|did not|has|have|already|unknown|missing|expected|should|please|without|exceeds?|unauthori[sz]ed|forbidden|denied|not found|could not|couldn't|needs?|allowed|supported|configured|available|empty|too (?:long|short|many)|at least|at most|between|only|never|cannot be)\b`)

// rawTechnical: raw driver / network / protocol text; not a product message, it is not translated into two languages (raw data).
var rawTechnical = []string{"pq:", "dial tcp", "connection refused", "i/o timeout", "EOF", "context deadline exceeded", "context canceled", "no such host", "x509:", "tls:", "ssh:", "ClickHouse", "clickhouse", "Code: ", "ERROR:", "SQLSTATE", "http2:", "net/http:", "unexpected status", "invalid character", "cannot unmarshal", "json: "}

// Allow: messages the test wrote itself / that carry raw user data (added per package).
type Recorder struct {
	Pkg   string
	Allow []string // not counted if the message contains one of these parts

	mu   sync.Mutex
	hits map[string]string
}

// NewRecorder creates a recorder with the package name (e.g. "auth").
func NewRecorder(pkg string, allow ...string) *Recorder {
	return &Recorder{Pkg: pkg, Allow: allow, hits: map[string]string{}}
}

func (r *Recorder) record(where, kind, text string) {
	for _, a := range r.Allow {
		if strings.Contains(text, a) {
			return
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := kind + ": " + text
	if _, ok := r.hits[k]; !ok {
		r.hits[k] = where
	}
}

func hasTR(s string) bool { return TurkishRE.MatchString(s) }

// englishOnly: the text is not Turkish and looks like an English sentence (not raw technical text).
func englishOnly(s string) bool {
	if hasTR(s) || !strings.Contains(strings.TrimSpace(s), " ") {
		return false
	}
	for _, raw := range rawTechnical {
		if strings.Contains(s, raw) {
			return false
		}
	}
	return EnglishRE.MatchString(s)
}

// Walk scans a decoded JSON value: whether "error"/"detail"/"message" is Turkish-only or English-only; whether the "en" side of a {"tr","en"} pair is empty.
// Bilingual response: Turkish "error" + "error_en"; or "message_tr" + "message_en" (role rejection).
func (r *Recorder) Walk(where string, v any, top bool) {
	switch x := v.(type) {
	case map[string]any:
		if tr, ok := x["tr"].(string); ok {
			if en, ok2 := x["en"].(string); ok2 && tr != "" && (en == "" || hasTR(en)) {
				r.record(where, "Loc without English", tr)
			}
		}
		for _, f := range []string{"error", "detail", "message"} {
			s, ok := x[f].(string)
			if !ok || s == "" {
				continue
			}
			if f == "message" && !top {
				continue
			}
			en, has := x[f+"_en"].(string)
			if _, hasTRtext := x[f+"_tr"].(string); hasTRtext && has && en != "" {
				continue
			}
			switch {
			case hasTR(s) && (!has || en == "" || hasTR(en)):
				r.record(where, f, s)
			case !hasTR(s) && !has && englishOnly(s):
				r.record(where, f+" (English only)", s)
			}
		}
		for k, c := range x {
			if k == "error" || k == "detail" || k == "message" {
				continue
			}
			r.Walk(where, c, false)
		}
	case []any:
		for _, c := range x {
			r.Walk(where, c, false)
		}
	}
}

// Check scans a response body. If it is JSON, Walk; plain text (http.Error) at status 400+ is counted as monolingual: if it finds a Turkish or English sentence it records it
// (a bilingual response must be JSON; plain text is either in "TR / EN" form or counted as monolingual).
func (r *Recorder) Check(where string, status int, body []byte) {
	t := strings.TrimSpace(string(body))
	if t == "" {
		return
	}
	var v any
	if (t[0] == '{' || t[0] == '[') && json.Unmarshal(body, &v) == nil {
		r.Walk(where, v, true)
		return
	}
	if status < 400 {
		return
	}
	if i := strings.LastIndex(t, " / "); i > 0 && hasTR(t[:i]) && !hasTR(t[i+3:]) {
		return
	}
	if hasTR(t) {
		r.record(where, "plain text (Turkish only)", t)
	} else if englishOnly(t) {
		r.record(where, "plain text (English only)", t)
	}
}

// Findings is the sorted list of findings ("kind: text  [place]").
func (r *Recorder) Findings() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.hits))
	for k, w := range r.hits {
		out = append(out, k+"  ["+w+"]")
	}
	sort.Strings(out)
	return out
}

// Dir is the directory of the findings files.
func Dir() string {
	if d := os.Getenv("QS_LOCAUDIT_DIR"); d != "" {
		return d
	}
	return filepath.Join(os.TempDir(), "qs-locaudit")
}

// WriteFile writes the findings to the file <Dir>/<package>.txt (if there are no findings the file is deleted; counts as "clean").
func (r *Recorder) WriteFile() string {
	_ = os.MkdirAll(Dir(), 0o755)
	p := filepath.Join(Dir(), strings.ReplaceAll(r.Pkg, "/", "_")+".txt")
	f := r.Findings()
	if len(f) == 0 {
		_ = os.Remove(p)
		return p
	}
	_ = os.WriteFile(p, []byte(strings.Join(f, "\n")+"\n"), 0o644)
	return p
}

// Exit is called at the end of TestMain: it writes the findings to the file and prints the count to stderr; if there are findings the exit code is 1 (unless QS_LOCAUDIT_REPORT_ONLY=1).
func (r *Recorder) Exit(code int) int {
	p := r.WriteFile()
	f := r.Findings()
	fmt.Fprintf(os.Stderr, "LOCAUDIT %s: %d single-language user-facing answers (file %s)\n", r.Pkg, len(f), p)
	if len(f) == 0 {
		return code
	}
	for _, l := range f {
		fmt.Fprintf(os.Stderr, "LOCAUDIT  %s\n", l)
	}
	if os.Getenv("QS_LOCAUDIT_REPORT_ONLY") == "1" {
		return code
	}
	return 1
}

// RequireClean is the package's last test (the file name starts with zz_, test order is file order): it fails the test if there are findings collected up to that point.
// TB is the used part of testing.TB (this package does not import "testing": so that it does not enter the production binary).
type TB interface {
	Helper()
	Errorf(format string, args ...any)
}

func (r *Recorder) RequireClean(t TB) {
	t.Helper()
	if f := r.Findings(); len(f) > 0 {
		t.Errorf("%d single-language user-facing answers in package %s:\n%s", len(f), r.Pkg, strings.Join(f, "\n"))
	}
}

// Install binds the recorder to the locerr hook: every response written with locerr.WriteError or locerr.Audit goes through Check.
func (r *Recorder) Install() {
	locerr.Hook = func(status int, body []byte) { r.Check(callerOf(), status, body) }
}

func callerOf() string {
	for i := 2; i < 10; i++ {
		if _, f, ln, ok := runtime.Caller(i); ok && !strings.HasSuffix(f, "locerr.go") && !strings.HasSuffix(f, "locaudit.go") {
			return fmt.Sprintf("%s:%d", filepath.Base(f), ln)
		}
	}
	return "?"
}

// HasTR and EnglishOnly are the classifiers used by the static scanner (staticscan).
func HasTR(s string) bool { return hasTR(s) }

// EnglishOnly: the text is not Turkish and looks like an English sentence (not raw technical text).
func EnglishOnly(s string) bool { return englishOnly(s) }
