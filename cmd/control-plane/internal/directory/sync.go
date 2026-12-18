// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

// PURE parts for person sync from the database (2.0.121): whether a single SELECT is safe and the difference between the incoming rows and the existing entries
// (new / changed / same / disappeared / manually edited). The connector (connecting to the customer database and running the query), scheduling and UI are NOT in this
// package: dbscan.Session today offers only scan operations (Version/Databases/Tables/Sample), there is no method that runs an arbitrary query.

import (
	"strings"
)

// Sync limits.
const (
	SyncMaxRows     = 200000
	SyncMaxSQLChars = 8000
)

// forbidden: the words that reject the query if seen outside quotes (a non-read operation, lock, file/side effect).
var forbidden = map[string]bool{
	"INTO": true, "INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true, "DROP": true, "ALTER": true, "CREATE": true, "TRUNCATE": true,
	"GRANT": true, "REVOKE": true, "EXEC": true, "EXECUTE": true, "CALL": true, "COPY": true, "SET": true, "LOCK": true, "REPLACE": true, "UPSERT": true,
	"VACUUM": true, "ANALYZE": true, "REINDEX": true, "COMMENT": true, "DO": true, "PREPARE": true, "DECLARE": true, "OPEN": true, "FETCH": true,
	"BEGIN": true, "COMMIT": true, "ROLLBACK": true, "SAVEPOINT": true, "LOAD": true, "OUTFILE": true, "DUMPFILE": true, "OPENROWSET": true, "OPENQUERY": true,
	"OPENDATASOURCE": true, "XP_CMDSHELL": true, "DBLINK": true, "PG_SLEEP": true, "WAITFOR": true, "SHUTDOWN": true,
}

// ValidateSelect verifies that the statement is a SINGLE SELECT (or WITH ... SELECT); comments and values inside quotes do not count. A single trailing ';'
// is accepted and dropped. The error is a bilingual message. This is a DEFENSE layer: the real guarantee is that the connection runs with a read-only transaction/account.
func ValidateSelect(sql string) (clean string, tr, en string, ok bool) {
	if len(sql) > SyncMaxSQLChars {
		return "", "ifade çok uzun", "the statement is too long", false
	}
	var b strings.Builder
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, strings.ToUpper(cur.String()))
			cur.Reset()
		}
	}
	rs := []rune(sql)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '-' && i+1 < len(rs) && rs[i+1] == '-': // line comment
			flush()
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			b.WriteRune(' ')
		case c == '/' && i+1 < len(rs) && rs[i+1] == '*': // blok yorumu
			flush()
			i += 2
			for i+1 < len(rs) && !(rs[i] == '*' && rs[i+1] == '/') {
				i++
			}
			if i+1 >= len(rs) {
				return "", "kapanmamış yorum", "unterminated comment", false
			}
			i++
			b.WriteRune(' ')
		case c == '\'' || c == '"' || c == '`':
			flush()
			q := c
			b.WriteRune(c)
			i++
			closed := false
			for ; i < len(rs); i++ {
				b.WriteRune(rs[i])
				if rs[i] == q {
					if i+1 < len(rs) && rs[i+1] == q { // escape: '' or ""
						i++
						b.WriteRune(rs[i])
						continue
					}
					closed = true
					break
				}
			}
			if !closed {
				return "", "kapanmamış tırnak", "unterminated quote", false
			}
			tokens = append(tokens, "") // quoted value: not a word
		case c == ';':
			flush()
			b.WriteRune(c)
			tokens = append(tokens, ";")
		case c == '_' || c == '$' || c == '#' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c > 127:
			cur.WriteRune(c)
			b.WriteRune(c)
		default:
			flush()
			b.WriteRune(c)
		}
	}
	flush()
	// tokens shows a "" quoted value; drop the empties
	var words []string
	for _, t := range tokens {
		if t != "" {
			words = append(words, t)
		}
	}
	// sondaki tek ';' serbest
	for len(words) > 0 && words[len(words)-1] == ";" {
		words = words[:len(words)-1]
		if len(words) > 0 && words[len(words)-1] == ";" {
			return "", "birden fazla ifade", "more than one statement", false
		}
		break
	}
	if len(words) == 0 {
		return "", "ifade boş", "the statement is empty", false
	}
	for _, w := range words {
		if w == ";" {
			return "", "birden fazla ifade", "more than one statement", false
		}
	}
	if words[0] != "SELECT" && words[0] != "WITH" {
		return "", "ifade SELECT (ya da WITH ... SELECT) ile başlamalı", "the statement must start with SELECT (or WITH ... SELECT)", false
	}
	for _, w := range words {
		if forbidden[w] {
			return "", "ifade yalnız okuma yapabilir (" + w + " kullanılamaz)", "the statement may only read (" + w + " is not allowed)", false
		}
	}
	// FOR UPDATE / FOR SHARE (row lock)
	for i := 0; i+1 < len(words); i++ {
		if words[i] == "FOR" && (words[i+1] == "UPDATE" || words[i+1] == "SHARE" || words[i+1] == "NO") {
			return "", "satır kilidi kullanılamaz", "row locks are not allowed", false
		}
	}
	out := strings.TrimSpace(b.String())
	out = strings.TrimSpace(strings.TrimSuffix(out, ";"))
	return out, "", "", true
}

// SyncChange is the result of a sync row.
type SyncChange struct {
	Account Account
	Action  string // create | update | unchanged | protected (manually edited, skipped)
	Before  *Account
}

// SyncDiff is the preview of the sync.
type SyncDiff struct {
	Changes   []SyncChange
	Removed   []Account // those that are from the database source and no longer in the source: NOT DELETED, marked
	Create    int
	Update    int
	Unchanged int
	Protected int
}

// DiffSync compares the incoming rows (source "db") with the existing entries (by scope key). An account with a manual/CSV/LDAP entry is NOT overwritten unless sourceWins
// is selected (Protected). A db entry that disappeared from the source goes to Removed; it is not deleted.
func DiffSync(incoming []Account, existing map[string]Account, sourceWins bool) SyncDiff {
	var d SyncDiff
	seen := map[string]bool{}
	for _, in := range incoming {
		in.Source = SourceDB
		k := in.ScopeKey()
		seen[k] = true
		cur, ok := existing[k]
		ch := SyncChange{Account: in}
		switch {
		case !ok:
			ch.Action = ActionCreate
			d.Create++
		case cur.Source != SourceDB && !sourceWins:
			ch.Action, ch.Before = "protected", &cur
			d.Protected++
		case sameContent(cur, in) && cur.Source == SourceDB:
			ch.Action, ch.Before = ActionUnchanged, &cur
			d.Unchanged++
		default:
			ch.Action, ch.Before = ActionUpdate, &cur
			d.Update++
		}
		d.Changes = append(d.Changes, ch)
	}
	for k, cur := range existing {
		if cur.Source == SourceDB && !seen[k] {
			d.Removed = append(d.Removed, cur)
		}
	}
	return d
}
