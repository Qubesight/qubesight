// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	libinjection "github.com/corazawaf/libinjection-go"
)

// XSS detection (2.0.80): the decision is libinjection's (the Go version in OWASP Coraza; the HTML5 parser and signature
// logic ModSecurity uses). A regex pattern could only count event handler/tag names: in the lab test it caught 12 of 20 XSS payloads (it missed
// onmouseover, onfocus, ontoggle, data: URI, evasions such as "java&#x09;script") and counted plain texts like "JavaScript: The Good Parts" as XSS;
// libinjection 20/20, false alarm 1/15.
//
// Flow: ClickHouse selects candidates with a cheap candidate pattern (xssCandidatePattern); the SQL texts of the candidates are given to libinjection in Go and the decision
// is written to the qs_xss_verdicts table with the digest of the text (cityHash64). The detection condition (the xss detector's pred) looks at this table; so the dashboard
// counts, the event list and the Threat Analytics rule signals again share a single condition. The decision is per text: samples of the same SQL pattern with harmless and
// harmful values get separate decisions.
//
// The payload enters the SQL as data: libinjection is given not the whole text but the string constants in it (a full SQL statement misleads the HTML parser).
// If there is no string constant (e.g. a NoSQL command with a JSON body is double-quoted, that too counts as a constant) the whole text is tried.

const (
	xssVerdicts    = "qs_xss_verdicts"
	xssVerdictsDDL = `CREATE TABLE IF NOT EXISTS ` + xssVerdicts + ` (h UInt64, xss UInt8, checked_at DateTime64(3)) ENGINE = ReplacingMergeTree(checked_at) ORDER BY h`
	// xssCandidatePattern: candidates that will go to libinjection (RE2). A tag start ("<" followed by a letter, !, / or ?), script schemes and HTML character
	// references. Deliberately broad: the decision is libinjection's, "<" followed by a space (a < b) is not a candidate.
	xssCandidatePattern = `(?i)(<[a-z!/?]|javascript|vbscript|&#|data\s*:\s*text/html)`
	// xssConfirmBatch: the maximum number of distinct texts decided in one round.
	xssConfirmBatch = 20000
	xssConfirmMax   = 50 // at most this many batches per round (so there is no unbounded loop; the rest in the next round)
	xssMaxText      = 64 << 10
)

// xssHints: the XSS hints added to the secPrefilter substring pre-filter (the substring equivalent of the candidate pattern).
var xssHints = []string{"<", "javascript", "vbscript", "&#", "data:text"}

var sqlStringLiteral = regexp.MustCompile(`'(?:[^'\\]|\\.|'')*'|"(?:[^"\\]|\\.)*"`)

// scriptURL: a URL whose whole value runs script (stored XSS written to fields such as a profile address or link field). libinjection does not count the value
// "javascript:alert(1)" as XSS without an HTML context; and when put in a tag context it counts plain texts like "JavaScript: The Good Parts". The criterion:
// a code expression right after the scheme (name + "(" / "=" / "["). The harmless "javascript:void(0)" pattern is not counted.
var (
	scriptURL     = regexp.MustCompile(`(?i)^\s*(java|vb|live)\s*script\s*:\s*[a-z_$][\w$.]*\s*[(=\[]`)
	scriptURLVoid = regexp.MustCompile(`(?i)^\s*javascript\s*:\s*void\s*\(\s*0?\s*\)\s*;?\s*$`)
)

func isScriptURL(v string) bool { return scriptURL.MatchString(v) && !scriptURLVoid.MatchString(v) }

// xssConfirm decides with libinjection whether the text carries an XSS payload.
func xssConfirm(text string) bool {
	if len(text) > xssMaxText {
		text = text[:xssMaxText]
	}
	lits := sqlStringLiteral.FindAllString(text, -1)
	if len(lits) == 0 {
		return libinjection.IsXSS(text) || isScriptURL(text)
	}
	for _, l := range lits {
		v := l[1 : len(l)-1]
		if l[0] == '\'' {
			v = strings.ReplaceAll(v, "''", "'")
		}
		v = strings.ReplaceAll(v, `\'`, `'`)
		v = strings.ReplaceAll(v, `\"`, `"`)
		if libinjection.IsXSS(v) || isScriptURL(v) {
			return true
		}
	}
	return false
}

// xssPred: the condition of the xss detector (shared by the dashboard and Threat Analytics).
func xssPred(q *secQB) string {
	return q.re("sql_query", xssCandidatePattern) + " AND cityHash64(sql_query) IN (SELECT h FROM " + xssVerdicts + " WHERE xss = 1)"
}

// confirmXSS decides the candidate texts that have no decision. selectSQL returns two columns: the text digest (cityHash64) and the text; xssConfirmBatch
// must be limited by rows. It is repeated while the batch comes back full (at most xssConfirmMax).
func confirmXSS(ctx context.Context, conn driver.Conn, selectSQL string, args ...any) error {
	if err := conn.Exec(ctx, xssVerdictsDDL); err != nil {
		return err
	}
	for i := 0; i < xssConfirmMax; i++ {
		rows, err := conn.Query(ctx, selectSQL, args...)
		if err != nil {
			return err
		}
		type verdict struct {
			h   uint64
			xss uint8
		}
		var vs []verdict
		for rows.Next() {
			var h uint64
			var text string
			if err := rows.Scan(&h, &text); err != nil {
				rows.Close()
				return err
			}
			v := verdict{h: h}
			if xssConfirm(text) {
				v.xss = 1
			}
			vs = append(vs, v)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(vs) == 0 {
			return nil
		}
		batch, err := conn.PrepareBatch(ctx, `INSERT INTO `+xssVerdicts+` (h, xss, checked_at)`)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, v := range vs {
			if err := batch.Append(v.h, v.xss, now); err != nil {
				return err
			}
		}
		if err := batch.Send(); err != nil {
			return err
		}
		if len(vs) < xssConfirmBatch {
			return nil
		}
	}
	log.Printf("[xss] round limit reached (%d x %d texts); the remaining candidates are left for the next round", xssConfirmMax, xssConfirmBatch)
	return nil
}

// xssCandidatesRawSQL: the candidate texts without a decision in the raw table (or the archive source: from). cond: the slice condition.
func xssCandidatesRawSQL(cond string) string {
	return fmt.Sprintf(`SELECT cityHash64(sql_query) AS h, any(sql_query) FROM global_db_activity_logs WHERE %s AND %s AND match(sql_query, ?)
		AND cityHash64(sql_query) NOT IN (SELECT h FROM %s) GROUP BY h LIMIT %d`, cond, secSQLScope, xssVerdicts, xssConfirmBatch)
}

// xssCandidatesTemplatesSQL: the sample SQL of the Threat Analytics patterns (the rule condition is applied to the pattern's sample: ruleSource).
func xssCandidatesTemplatesSQL() string {
	return fmt.Sprintf(`SELECT cityHash64(sample) AS h, any(sample) FROM (%s) WHERE match(sample, ?) AND cityHash64(sample) NOT IN (SELECT h FROM %s)
		GROUP BY h LIMIT %d`, sqlTemplateView, xssVerdicts, xssConfirmBatch)
}
