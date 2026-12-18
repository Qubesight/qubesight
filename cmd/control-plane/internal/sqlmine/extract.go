// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sqlmine

import (
	"strings"
)

// TableRef is a table that appears in the statement.
type TableRef struct {
	Name  string // the form it was written in ("dbo.customers")
	Table string // the last part ("customers")
	Alias string
}

// ColumnRef is a column referenced in the statement.
type ColumnRef struct {
	Qualifier string // alias or table name (as written), or ""
	Name      string
}

// ColumnValue is a constant value that can be bound to a column (WHERE column = 'value', INSERT (columns) VALUES (values), UPDATE SET column = 'value', JSON "field": value).
type ColumnValue struct {
	Column ColumnRef
	Value  string
	Quoted bool // whether it was written as a string (numbers are unquoted)
}

// Extraction is the structure extracted from a statement.
type Extraction struct {
	Verb      string        // first word, uppercase (SELECT, INSERT, UPDATE, DELETE, MERGE, WITH...)
	Tables    []TableRef    // tables that appear with FROM/JOIN/INTO/UPDATE/USING
	Columns   []ColumnRef   // referenced columns (unique)
	Values    []ColumnValue // values bound to a column
	Literals  []string      // values that could not be bound to a column (e.g. INSERT with no column list)
	Truncated bool          // the statement may have been cut off midway
	JSON      bool          // JSON benzeri komut (MongoDB, Couchbase): alanlar komutun hedef nesnesine aittir, tablo bulunmaz
}

const (
	maxColumnsPerStatement  = 400
	maxValuesPerStatement   = 600
	maxLiteralsPerStatement = 600
	maxInList               = 60
	maxTuples               = 40
)

// keywords and type names: not counted as a column, cannot be an alias.
var keywords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`SELECT FROM WHERE AND OR NOT NULL IS IN LIKE ILIKE RLIKE REGEXP SIMILAR BETWEEN EXISTS ANY ALL SOME JOIN INNER LEFT RIGHT FULL OUTER CROSS NATURAL
		ON USING AS GROUP BY ORDER HAVING LIMIT OFFSET TOP DISTINCT UNION INTERSECT EXCEPT MINUS INSERT INTO VALUES VALUE UPDATE SET DELETE MERGE WHEN THEN ELSE END CASE CAST
		CONVERT TRY_CAST TRY_CONVERT ASC DESC WITH RECURSIVE OVER PARTITION ROWS RANGE TRUE FALSE UNKNOWN DEFAULT RETURNING OUTPUT FETCH FIRST NEXT ONLY FOR LOCK NOWAIT WINDOW TABLE
		CURRENT_DATE CURRENT_TIME CURRENT_TIMESTAMP CURRENT_USER SESSION_USER SYSTEM_USER USER ESCAPE COLLATE INTERVAL ARRAY UNIQUE PRIMARY KEY REPLACE UPSERT ROWNUM ROWID DUAL SYSDATE
		SYSTIMESTAMP GETDATE GETUTCDATE NEWID NOLOCK READUNCOMMITTED HOLDLOCK APPLY PIVOT UNPIVOT LATERAL TABLESAMPLE FORCE IGNORE STRAIGHT_JOIN MATCHED DUPLICATE
		INT INTEGER BIGINT SMALLINT TINYINT VARCHAR VARCHAR2 NVARCHAR NVARCHAR2 CHAR NCHAR TEXT NTEXT DATE DATETIME DATETIME2 TIMESTAMP BOOLEAN BOOL FLOAT DOUBLE REAL DECIMAL NUMERIC
		NUMBER MONEY BIT UUID UNIQUEIDENTIFIER JSON JSONB BYTEA BLOB CLOB BINARY VARBINARY SERIAL BIGSERIAL TIMESTAMPTZ TIMETZ TIME YEAR MONTH DAY HOUR MINUTE SECOND
		EXPLAIN ANALYZE SHOW DESCRIBE DESC USE BEGIN COMMIT ROLLBACK TRANSACTION IF THEN ELSEIF ELSIF LOOP WHILE DECLARE RETURN EXEC EXECUTE CALL GO TO NO OF AT ZONE`) {
		m[w] = true
	}
	return m
}()

// functions in which FROM has a separate meaning: EXTRACT(YEAR FROM d), TRIM(BOTH 'x' FROM c), SUBSTRING(c FROM 1)...
var fromInsideFunc = map[string]bool{"EXTRACT": true, "TRIM": true, "SUBSTRING": true, "SUBSTR": true, "OVERLAY": true, "POSITION": true, "NORMALIZE": true}

// words that come after a table and cannot be an alias are in the keyword set; in addition the hint words:
var afterTableNotAlias = map[string]bool{"WITH": true, "PARTITION": true, "USE": true, "FORCE": true, "IGNORE": true, "TABLESAMPLE": true, "FOR": true, "SET": true, "VALUES": true, "VALUE": true}

type parser struct {
	t       []token
	opts    Options
	ex      Extraction
	used    []bool
	names   map[string]bool // lowercase table name, last part and aliases
	seenCol map[string]bool
	aliases map[string]int // column alias defined with "AS name" (lowercase) -> definition position
	// envelope: Guardium's MongoDB command envelope ("db.$cmd.command({'command': 'collection', ..., '$db': 'db'})"); the command name/options and wrapper fields are skipped only in this envelope.
	envelope bool
}

// Parse extracts the table/column/value structure from the statement. It does not crash on any input; for a statement it does not understand it returns an empty result.
func Parse(sql string, opts Options) Extraction {
	toks, truncated := lex(sql, opts)
	p := &parser{t: toks, opts: opts, used: make([]bool, len(toks)), names: map[string]bool{}, seenCol: map[string]bool{}, aliases: map[string]int{}}
	p.ex.Truncated = truncated
	if len(toks) > 0 && toks[0].kind == tkIdent {
		p.ex.Verb = strings.ToUpper(toks[0].text)
	}
	jsonCmd := opts.JSON || p.looksLikeJSONCommand()
	p.ex.JSON = jsonCmd
	if jsonCmd {
		p.envelope = p.detectEnvelope()
		p.walkJSON()
	}
	p.findTables()
	if jsonCmd && len(p.ex.Tables) == 0 {
		// "insert crm.customers { ... }": the command words before the first { or [ and the collection name are not columns
		for i := range p.t {
			if p.isPunct(i, "{") || p.isPunct(i, "[") {
				break
			}
			p.used[i] = true
		}
	}
	p.insertValues()
	p.comparisons()
	p.columns()
	p.freeLiterals()
	return p.ex
}

func (p *parser) up(i int) string {
	if i < 0 || i >= len(p.t) || p.t[i].kind != tkIdent {
		return ""
	}
	return strings.ToUpper(p.t[i].text)
}

func (p *parser) isPunct(i int, s string) bool {
	return i >= 0 && i < len(p.t) && p.t[i].kind == tkPunct && p.t[i].text == s
}

func (p *parser) isLiteral(i int) bool {
	return i >= 0 && i < len(p.t) && (p.t[i].kind == tkString || p.t[i].kind == tkNumber)
}

// detectEnvelope: is the command in Guardium's MongoDB envelope (is there a "$db" field or a "$cmd" component).
func (p *parser) detectEnvelope() bool {
	for i, tk := range p.t {
		if (tk.kind == tkString || tk.kind == tkIdent || tk.kind == tkQuotedIdent) && tk.text == "$db" && p.isPunct(i+1, ":") {
			return true
		}
		if tk.kind == tkPunct && tk.text == "$" && p.up(i+1) == "CMD" {
			return true
		}
	}
	return false
}

func (p *parser) looksLikeJSONCommand() bool {
	// A command like "insert crm.customers { ... }": the first word is a command, followed by {.
	for i, tk := range p.t {
		if i > 6 {
			break
		}
		if tk.kind == tkPunct && tk.text == "{" {
			return true
		}
	}
	return false
}

// ---- tablolar ----

func (p *parser) findTables() {
	var fnStack []string
	verb := p.ex.Verb
	for i := 0; i < len(p.t); i++ {
		tk := p.t[i]
		if tk.kind == tkPunct {
			switch tk.text {
			case "(":
				name := ""
				if i > 0 && p.t[i-1].kind == tkIdent && !keywords[strings.ToUpper(p.t[i-1].text)] {
					name = strings.ToUpper(p.t[i-1].text)
				} else if i > 0 && p.t[i-1].kind == tkIdent {
					name = strings.ToUpper(p.t[i-1].text) // EXISTS (, IN (, VALUES (
				}
				fnStack = append(fnStack, name)
			case ")":
				if len(fnStack) > 0 {
					fnStack = fnStack[:len(fnStack)-1]
				}
			}
			continue
		}
		if tk.kind != tkIdent || p.used[i] {
			continue
		}
		switch strings.ToUpper(tk.text) {
		case "FROM":
			if len(fnStack) > 0 && fromInsideFunc[fnStack[len(fnStack)-1]] {
				continue
			}
			j := i + 1
			for {
				if k := p.derivedAlias(j); k >= 0 {
					j = k // FROM (subquery) name: the alias is not a column
				} else {
					_, end, ok := p.tableRef(j, true)
					j = end
					if !ok {
						break
					}
				}
				if p.isPunct(j, ",") && j+1 < len(p.t) && ((p.t[j+1].kind == tkIdent || p.t[j+1].kind == tkQuotedIdent) && !keywords[p.up(j+1)] || p.isPunct(j+1, "(")) {
					j++
					continue
				}
				break
			}
		case "JOIN":
			if p.derivedAlias(i+1) < 0 {
				p.tableRef(i+1, true)
			}
		case "INTO":
			switch verb {
			case "INSERT", "REPLACE", "MERGE", "UPSERT":
				p.tableRef(i+1, false)
			case "SELECT", "WITH":
				p.tableRef(i+1, false) // SELECT ... INTO new_table/variable FROM ...: the name after INTO is not a column
			}
		case "UPDATE":
			prev := p.up(i - 1)
			if prev == "FOR" || prev == "KEY" || prev == "THEN" || prev == "DO" {
				continue // FOR UPDATE, ON DUPLICATE KEY UPDATE, WHEN MATCHED THEN UPDATE SET...
			}
			if p.up(i+1) == "SET" {
				continue
			}
			p.tableRef(i+1, false)
		case "USING":
			if verb == "MERGE" && i+1 < len(p.t) && !p.isPunct(i+1, "(") {
				p.tableRef(i+1, true)
			}
		}
	}
}

// matchParen gives the index of the matching ')' for the '(' at position j (-1 if none).
func (p *parser) matchParen(j int) int {
	depth := 0
	for k := j; k < len(p.t); k++ {
		if p.isPunct(k, "(") {
			depth++
		} else if p.isPunct(k, ")") {
			if depth--; depth == 0 {
				return k
			}
		}
	}
	return -1
}

// derivedAlias, if there is "(subquery) [AS] name" at position j, consumes the alias and gives the next position; -1 if it is not a subquery.
func (p *parser) derivedAlias(j int) int {
	if !p.isPunct(j, "(") {
		return -1
	}
	m := p.matchParen(j)
	if m < 0 {
		return -1
	}
	k := m + 1
	if p.up(k) == "AS" {
		k++
	}
	if k < len(p.t) && (p.t[k].kind == tkIdent || p.t[k].kind == tkQuotedIdent) && !p.isPunct(k+1, "(") {
		u := p.up(k)
		if p.t[k].kind == tkQuotedIdent || (!keywords[u] && !afterTableNotAlias[u]) {
			p.used[k] = true
			p.names[strings.ToLower(p.t[k].text)] = true
			k++
		}
	}
	return k
}

// tableRef reads "[schema.]table [AS] [alias]" from position j. fromCtx: the FROM/JOIN context (a table function "name(" is not a table; INSERT INTO t (columns) is a table).
func (p *parser) tableRef(j int, fromCtx bool) (TableRef, int, bool) {
	if j >= len(p.t) {
		return TableRef{}, j, false
	}
	var parts []string
	var idxs []int
	k := j
	for k < len(p.t) {
		tk := p.t[k]
		if tk.kind != tkIdent && tk.kind != tkQuotedIdent {
			break
		}
		if tk.kind == tkIdent && len(parts) == 0 && keywords[strings.ToUpper(tk.text)] {
			return TableRef{}, j, false // like FROM SELECT, FROM (...): not a table
		}
		parts = append(parts, tk.text)
		idxs = append(idxs, k)
		k++
		if p.isPunct(k, ".") && k+1 < len(p.t) {
			k++
			if p.isPunct(k, ".") { // T-SQL: db..tablo
				k++
			}
			continue
		}
		break
	}
	if len(parts) == 0 {
		return TableRef{}, j, false
	}
	if fromCtx && p.isPunct(k, "(") {
		for _, ix := range idxs {
			p.used[ix] = true // table-valued function (generate_series(...), OPENJSON(...)): neither a table nor a column
		}
		return TableRef{}, k, false
	}
	ref := TableRef{Name: strings.Join(parts, "."), Table: parts[len(parts)-1]}
	for _, ix := range idxs {
		p.used[ix] = true
	}
	// Takma ad: [AS] ad
	if p.up(k) == "AS" {
		k++
		if k < len(p.t) && (p.t[k].kind == tkIdent || p.t[k].kind == tkQuotedIdent) {
			ref.Alias = p.t[k].text
			p.used[k] = true
			k++
		}
	} else if k < len(p.t) && (p.t[k].kind == tkIdent || p.t[k].kind == tkQuotedIdent) && !p.isPunct(k+1, "(") {
		u := strings.ToUpper(p.t[k].text)
		if p.t[k].kind == tkQuotedIdent || (!keywords[u] && !afterTableNotAlias[u]) {
			ref.Alias = p.t[k].text
			p.used[k] = true
			k++
		}
	}
	p.ex.Tables = append(p.ex.Tables, ref)
	p.names[strings.ToLower(ref.Table)] = true
	p.names[strings.ToLower(ref.Name)] = true
	if ref.Alias != "" {
		p.names[strings.ToLower(ref.Alias)] = true
	}
	return ref, k, true
}

// ---- INSERT ... (columns) VALUES (values) ----

func (p *parser) insertValues() {
	verb := p.ex.Verb
	if verb != "INSERT" && verb != "REPLACE" && verb != "UPSERT" {
		return
	}
	// INTO tablo ( kolonlar )
	var cols []string
	vi := -1
	for i := 0; i < len(p.t); i++ {
		if u := p.up(i); u == "VALUES" || u == "VALUE" {
			vi = i
			break
		}
	}
	if vi < 0 {
		return
	}
	for i := 0; i < vi; i++ {
		if p.up(i) == "INTO" {
			// the table name must have been consumed; the first '(' after it is the column list
			j := i + 1
			for j < vi && !p.isPunct(j, "(") {
				j++
			}
			if j < vi {
				depth := 0
				for k := j; k < vi; k++ {
					if p.isPunct(k, "(") {
						depth++
					} else if p.isPunct(k, ")") {
						depth--
						if depth == 0 {
							break
						}
					} else if depth == 1 && (p.t[k].kind == tkIdent || p.t[k].kind == tkQuotedIdent) {
						cols = append(cols, p.t[k].text)
					}
				}
			}
			break
		}
	}
	// value tuples
	i := vi + 1
	tuples := 0
	for i < len(p.t) && p.isPunct(i, "(") && tuples < maxTuples {
		tuples++
		depth := 0
		pos := 0
		var item []int
		flush := func() {
			// a single constant (and an optional minus sign) is a value; anything else is an expression/function
			lits := []int{}
			for _, ix := range item {
				if p.isLiteral(ix) {
					lits = append(lits, ix)
				}
			}
			clean := len(lits) == 1 && (len(item) == 1 || (len(item) == 2 && p.isPunct(item[0], "-")))
			if clean && pos < len(cols) && len(p.ex.Values) < maxValuesPerStatement {
				tk := p.t[lits[0]]
				p.ex.Values = append(p.ex.Values, ColumnValue{Column: ColumnRef{Name: cols[pos]}, Value: tk.text, Quoted: tk.kind == tkString})
				p.used[lits[0]] = true
			}
			pos++
			item = item[:0]
		}
		j := i
		for ; j < len(p.t); j++ {
			if p.isPunct(j, "(") {
				depth++
				if depth == 1 {
					continue
				}
			} else if p.isPunct(j, ")") {
				depth--
				if depth == 0 {
					flush()
					break
				}
			} else if depth == 1 && p.isPunct(j, ",") {
				flush()
				continue
			}
			if depth >= 1 {
				item = append(item, j)
			}
		}
		i = j + 1
		if p.isPunct(i, ",") {
			i++
		} else {
			break
		}
	}
}

// ---- comparisons: column op value ----

var cmpOps = map[string]bool{"=": true, "<>": true, "!=": true, "<": true, ">": true, "<=": true, ">=": true}

func (p *parser) comparisons() {
	for i := 0; i < len(p.t); i++ {
		op := ""
		opWidth := 1
		tk := p.t[i]
		switch tk.kind {
		case tkPunct:
			if cmpOps[tk.text] {
				op = tk.text
			}
		case tkIdent:
			switch u := strings.ToUpper(tk.text); u {
			case "LIKE", "ILIKE", "IN", "BETWEEN", "RLIKE", "REGEXP":
				op = u
			case "NOT":
				if nx := p.up(i + 1); nx == "LIKE" || nx == "ILIKE" || nx == "IN" || nx == "BETWEEN" {
					op, opWidth = nx, 2
				}
			}
		}
		if op == "" {
			continue
		}
		col, ok := p.colBefore(i)
		if ok && len(p.ex.Values) < maxValuesPerStatement {
			r := i + opWidth
			switch op {
			case "IN":
				if p.isPunct(r, "(") {
					n := 0
					for k := r + 1; k < len(p.t) && !p.isPunct(k, ")") && n < maxInList; k++ {
						if p.isLiteral(k) && (p.isPunct(k-1, "(") || p.isPunct(k-1, ",")) && (p.isPunct(k+1, ",") || p.isPunct(k+1, ")")) {
							p.addValue(col, k)
							n++
						}
					}
				}
			case "BETWEEN":
				if v := p.litAt(r); v >= 0 {
					p.addValue(col, v)
					if p.up(v+1) == "AND" {
						if w := p.litAt(v + 2); w >= 0 {
							p.addValue(col, w)
						}
					}
				}
			default:
				if v := p.litAt(r); v >= 0 {
					switch {
					case op == "RLIKE" || op == "REGEXP" || ((op == "LIKE" || op == "ILIKE") && strings.Contains(p.t[v].text, "%")):
						p.used[v] = true // a pattern containing a regular expression or wildcard is not a value
					case !p.isPunct(v+1, "||") && !p.isPunct(v+1, "+") && !p.isPunct(v+1, "::"):
						// in compound expressions like "column = 'a' || x" the value is not alone
						p.addValue(col, v)
					}
				}
			}
			continue
		}
		// reverse order: 'value' = column
		if cmpOps[op] || op == "LIKE" {
			if v := i - 1; p.isLiteral(v) && !p.used[v] {
				if cr, end := p.colAfter(i + opWidth); end > 0 {
					p.addValue(cr, v)
				}
			}
		}
	}
}

// litAt gives the index of the constant token if there is a constant (with an optional minus sign) at position k.
func (p *parser) litAt(k int) int {
	if p.isPunct(k, "-") || p.isPunct(k, "+") {
		k++
	}
	if p.isLiteral(k) {
		return k
	}
	return -1
}

func (p *parser) addValue(col ColumnRef, litIdx int) {
	if p.used[litIdx] || len(p.ex.Values) >= maxValuesPerStatement {
		return
	}
	tk := p.t[litIdx]
	p.ex.Values = append(p.ex.Values, ColumnValue{Column: col, Value: tk.text, Quoted: tk.kind == tkString})
	p.used[litIdx] = true
}

// colBefore gives the column reference to the left of the operator at position i ("a", "t.a", "s.t.a"); ok=false if it is a function/expression/keyword.
func (p *parser) colBefore(i int) (ColumnRef, bool) {
	k := i - 1
	if k < 0 {
		return ColumnRef{}, false
	}
	var parts []string
	for k >= 0 {
		tk := p.t[k]
		if tk.kind != tkIdent && tk.kind != tkQuotedIdent {
			return ColumnRef{}, false
		}
		if tk.kind == tkIdent && keywords[strings.ToUpper(tk.text)] {
			return ColumnRef{}, false
		}
		parts = append([]string{tk.text}, parts...)
		if k-1 >= 1 && p.isPunct(k-1, ".") {
			k -= 2
			continue
		}
		break
	}
	if len(parts) == 0 {
		return ColumnRef{}, false
	}
	// the end of a function call ("f(x) = 'a'") is not a column: the token on the left would be ')', rejected here already.
	return refFromParts(parts), true
}

// colAfter gives the column reference starting at position k and its end index.
func (p *parser) colAfter(k int) (ColumnRef, int) {
	var parts []string
	j := k
	for j < len(p.t) {
		tk := p.t[j]
		if tk.kind != tkIdent && tk.kind != tkQuotedIdent {
			break
		}
		if tk.kind == tkIdent && keywords[strings.ToUpper(tk.text)] {
			break
		}
		parts = append(parts, tk.text)
		j++
		if p.isPunct(j, ".") && j+1 < len(p.t) {
			j++
			continue
		}
		break
	}
	if len(parts) == 0 || p.isPunct(j, "(") {
		return ColumnRef{}, 0
	}
	return refFromParts(parts), j
}

func refFromParts(parts []string) ColumnRef {
	switch n := len(parts); {
	case n == 1:
		return ColumnRef{Name: parts[0]}
	default:
		return ColumnRef{Qualifier: parts[n-2], Name: parts[n-1]}
	}
}

// ---- kolonlar ----

// collectAliases records the aliases defined with "expression AS name": so that the name is not mistaken for a column in later clauses (ORDER BY name, GROUP BY name).
func (p *parser) collectAliases() {
	for i := 0; i+1 < len(p.t); i++ {
		if p.up(i) != "AS" || p.isPunct(i+2, "(") {
			continue // a CTE/subquery name ("WITH name AS (") is handled separately
		}
		if nx := p.t[i+1]; nx.kind == tkIdent || nx.kind == tkQuotedIdent {
			if _, ok := p.aliases[strings.ToLower(nx.text)]; !ok {
				p.aliases[strings.ToLower(nx.text)] = i + 1
			}
		}
	}
}

func (p *parser) columns() {
	p.collectAliases()
	for i := 0; i < len(p.t); i++ {
		tk := p.t[i]
		if p.used[i] || (tk.kind != tkIdent && tk.kind != tkQuotedIdent) {
			continue
		}
		if len(p.ex.Columns) >= maxColumnsPerStatement {
			return
		}
		// It is collected at the first part of the dotted chain; the middle/last parts are processed together with the chain.
		if i > 0 && p.isPunct(i-1, ".") && i-2 >= 0 && (p.t[i-2].kind == tkIdent || p.t[i-2].kind == tkQuotedIdent) {
			continue
		}
		if tk.kind == tkIdent && keywords[strings.ToUpper(tk.text)] {
			continue
		}
		if p.up(i-1) == "AS" || p.isPunct(i-1, "::") {
			continue // alias / type name
		}
		if p.up(i+1) == "AS" && p.isPunct(i+2, "(") {
			continue // WITH name AS ( ... ): the CTE name is not a column
		}
		parts := []string{tk.text}
		j := i + 1
		for p.isPunct(j, ".") && j+1 < len(p.t) && (p.t[j+1].kind == tkIdent || p.t[j+1].kind == tkQuotedIdent || p.isPunct(j+1, "*")) {
			if p.isPunct(j+1, "*") {
				parts = nil // t.* : not a column
				break
			}
			parts = append(parts, p.t[j+1].text)
			j += 2
		}
		if parts == nil {
			i = j + 1
			continue
		}
		if p.isPunct(j, "(") {
			i = j // function name (including schema.function(...))
			continue
		}
		ref := refFromParts(parts)
		if ref.Name == "" || ref.Name == "*" {
			continue
		}
		// A later use of an alias previously defined with "AS name" is not a column.
		if ref.Qualifier == "" {
			if def, ok := p.aliases[strings.ToLower(ref.Name)]; ok && def < i {
				i = j - 1
				continue
			}
		}
		key := strings.ToLower(ref.Qualifier) + "\x00" + strings.ToLower(ref.Name)
		if !p.seenCol[key] {
			p.seenCol[key] = true
			p.ex.Columns = append(p.ex.Columns, ref)
		}
		i = j - 1
	}
}

// ---- constants that cannot be bound to a column ----

func (p *parser) freeLiterals() {
	for i, tk := range p.t {
		if p.used[i] || (tk.kind != tkString && tk.kind != tkNumber) {
			continue
		}
		if len(p.ex.Literals) >= maxLiteralsPerStatement {
			return
		}
		if len(tk.text) >= 6 {
			p.ex.Literals = append(p.ex.Literals, tk.text)
		}
	}
}

// ---- JSON benzeri komutlar (MongoDB, Couchbase) ----

// jsonWrapperKeys: fields that wrap the document/filter in MongoDB commands (insert -> documents, find -> filter, update -> updates[].q/u, findAndModify -> query/update...);
// the fields under them are the fields of user data, so they do not join the column path ("tckn" instead of "filter.tckn").
var jsonWrapperKeys = map[string]bool{"filter": true, "q": true, "query": true, "documents": true, "updates": true, "deletes": true, "u": true, "update": true,
	"pipeline": true, "fields": true, "projection": true}

// jsonOptionKeys: command names and options (insert/find/..., lsid, ordered, writeConcern...) are not user data; the key and value are skipped.
var jsonOptionKeys = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`insert find update delete aggregate count distinct findandmodify getmore killcursors create drop createindexes dropindexes listindexes listcollections
		listdatabases dbstats collstats usersinfo rolesinfo connectionstatus ismaster hello buildinfo serverstatus ping hostinfo getparameter getlasterror
		lsid txnnumber ordered writeconcern readconcern readpreference cursor batchsize maxtimems allowdiskuse bypassdocumentvalidation autocommit startTransaction stmtid
		collation hint comment let limit skip sort multi upsert new scale namesonly showbuiltinroles showprivileges`) {
		m[strings.ToLower(w)] = true
	}
	return m
}()

// wrapperKey: is it a field wrapping the document/filter inside the envelope (in commands outside the envelope these names can be real fields).
func (p *parser) wrapperKey(k string) bool { return p.envelope && jsonWrapperKeys[strings.ToLower(k)] }

// skipValue consumes the value at position k (a constant, an identifier, or a whole in square/curly brackets) and returns the index of the last token consumed.
func (p *parser) skipValue(k int) int {
	if k >= len(p.t) {
		return len(p.t) - 1
	}
	if !p.isPunct(k, "{") && !p.isPunct(k, "[") {
		p.used[k] = true
		if p.up(k) != "" && p.isPunct(k+1, "(") { // NumberLong("1"), binary('...')
			depth := 0
			for j := k + 1; j < len(p.t); j++ {
				p.used[j] = true
				if p.isPunct(j, "(") {
					depth++
				} else if p.isPunct(j, ")") {
					if depth--; depth <= 0 {
						return j
					}
				}
			}
			return len(p.t) - 1
		}
		return k
	}
	depth := 0
	for j := k; j < len(p.t); j++ {
		p.used[j] = true
		if p.isPunct(j, "{") || p.isPunct(j, "[") {
			depth++
		} else if p.isPunct(j, "}") || p.isPunct(j, "]") {
			if depth--; depth <= 0 {
				return j
			}
		}
	}
	return len(p.t) - 1
}

func (p *parser) walkJSON() {
	type frame struct {
		key   string // the field path this frame (object/array) is bound to
		array bool
		// spec: the frame is the command's own structure (the root document or the updates/deletes specifications); it is not user data. Command options (multi, upsert, ordered...) are skipped only here.
		spec bool
	}
	var stack []frame
	pathOf := func(extra string) string {
		var parts []string
		for _, f := range stack {
			if f.key != "" && !f.array && !p.wrapperKey(f.key) {
				parts = append(parts, f.key)
			}
		}
		if extra != "" {
			parts = append(parts, extra)
		}
		return strings.Join(parts, ".")
	}
	// in an array frame the values are bound to the array's field path
	arrayKey := func() string {
		if len(stack) > 0 && stack[len(stack)-1].array {
			var parts []string
			for _, f := range stack {
				if f.key != "" && !p.wrapperKey(f.key) {
					parts = append(parts, f.key)
				}
			}
			return strings.Join(parts, ".")
		}
		return ""
	}
	add := func(col string, litIdx int) {
		if col == "" || p.used[litIdx] || len(p.ex.Values) >= maxValuesPerStatement {
			return
		}
		tk := p.t[litIdx]
		p.ex.Values = append(p.ex.Values, ColumnValue{Column: ColumnRef{Name: col}, Value: tk.text, Quoted: tk.kind == tkString})
		p.used[litIdx] = true
	}
	pending := ""
	for i := 0; i < len(p.t); i++ {
		tk := p.t[i]
		switch {
		case tk.kind == tkPunct && tk.text == "{":
			spec := len(stack) == 0 || (stack[len(stack)-1].array && stack[len(stack)-1].spec)
			stack = append(stack, frame{key: pending, spec: spec})
			pending = ""
		case tk.kind == tkPunct && tk.text == "[":
			spec := p.envelope && (strings.EqualFold(pending, "updates") || strings.EqualFold(pending, "deletes"))
			stack = append(stack, frame{key: pending, array: true, spec: spec})
			pending = ""
		case tk.kind == tkPunct && (tk.text == "}" || tk.text == "]"):
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			pending = ""
		case tk.kind == tkPunct && tk.text == ",":
			pending = ""
		case p.envelope && len(stack) > 0 && stack[len(stack)-1].spec && (tk.kind == tkString || tk.kind == tkIdent || tk.kind == tkQuotedIdent) && p.isPunct(i+1, ":") && !strings.HasPrefix(tk.text, "$") &&
			jsonOptionKeys[strings.ToLower(tk.text)] && !(jsonWrapperKeys[strings.ToLower(tk.text)] && (p.isPunct(i+2, "{") || p.isPunct(i+2, "["))):
			// command name or option ("insert": "collection", "lsid": {...}, "ordered": true): not user data
			p.used[i], p.used[i+1] = true, true
			i = p.skipValue(i + 2)
			pending = ""
		case (tk.kind == tkString || tk.kind == tkIdent || tk.kind == tkQuotedIdent) && p.isPunct(i+1, ":") && !strings.HasPrefix(tk.text, "$"):
			pending = tk.text
			// the key itself is also a column reference (except wrapper fields)
			col := pathOf(pending)
			if p.wrapperKey(pending) && !p.isLiteral(i+2) {
				col = ""
			}
			if col != "" && len(p.ex.Columns) < maxColumnsPerStatement {
				key := "\x00" + strings.ToLower(col)
				if !p.seenCol[key] {
					p.seenCol[key] = true
					p.ex.Columns = append(p.ex.Columns, ColumnRef{Name: col})
				}
			}
			p.used[i] = true
			i++ // ':' consumed
			// value
			v := i + 1
			if p.isPunct(v, "-") {
				v++
			}
			if p.isLiteral(v) {
				add(pathOf(pending), v)
				pending = ""
				i = v
			} else if p.up(v) != "" && p.isPunct(v+1, "(") && p.isLiteral(v+2) {
				// NumberLong("123"), ISODate("..."), ObjectId("...")
				add(pathOf(pending), v+2)
				pending = ""
				i = v + 2
			}
		case p.isLiteral(i):
			if k := arrayKey(); k != "" {
				add(k, i)
			}
		}
	}
}
