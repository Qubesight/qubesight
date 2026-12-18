// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sqlmine

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"
)

func tabs(ex Extraction) []string {
	var out []string
	for _, t := range ex.Tables {
		s := t.Name
		if t.Alias != "" {
			s += ":" + t.Alias
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func cols(ex Extraction) []string {
	var out []string
	for _, c := range ex.Columns {
		if c.Qualifier != "" {
			out = append(out, c.Qualifier+"."+c.Name)
		} else {
			out = append(out, c.Name)
		}
	}
	sort.Strings(out)
	return out
}

func vals(ex Extraction) []string {
	var out []string
	for _, v := range ex.Values {
		c := v.Column.Name
		if v.Column.Qualifier != "" {
			c = v.Column.Qualifier + "." + c
		}
		q := ""
		if v.Quoted {
			q = "'"
		}
		out = append(out, c+"="+q+v.Value+q)
	}
	sort.Strings(out)
	return out
}

func eq(a, b []string) bool { return strings.Join(a, "|") == strings.Join(b, "|") }

func sorted(in ...string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestParseExtractsTablesColumnsAndValues(t *testing.T) {
	cases := []struct {
		name   string
		sql    string
		opts   Options
		verb   string
		tables []string
		cols   []string
		vals   []string
		lits   []string
	}{
		{name: "PostgreSQL birleştirme, takma adlar", verb: "SELECT",
			sql:    `SELECT c.card_no, c.tckn, o.total FROM public.customers c JOIN orders AS o ON o.cid = c.id WHERE c.email = 'ali@example.com' AND o.total > 100`,
			tables: sorted("public.customers:c", "orders:o"),
			cols:   sorted("c.card_no", "c.tckn", "o.total", "o.cid", "c.id", "c.email"),
			vals:   sorted("c.email='ali@example.com'", "o.total=100")},
		{name: "MySQL çok satırlı INSERT", verb: "INSERT", opts: Options{BackslashEscapes: true},
			sql:    "INSERT INTO `customers` (`full_name`, `card_no`, `tckn`) VALUES ('Ali Yılmaz', '4111111111111111', '10000000146'), ('Ayşe', '5500005555555559', '12345678950')",
			tables: sorted("customers"),
			cols:   sorted("full_name", "card_no", "tckn"),
			vals:   sorted("full_name='Ali Yılmaz'", "card_no='4111111111111111'", "tckn='10000000146'", "full_name='Ayşe'", "card_no='5500005555555559'", "tckn='12345678950'")},
		{name: "UPDATE SET + WHERE (SQL Server N'' öneki)", verb: "UPDATE",
			sql:    `UPDATE dbo.customers SET email = 'x@y.com', phone = N'05321234567' WHERE id = 42`,
			tables: sorted("dbo.customers"),
			cols:   sorted("email", "phone", "id"),
			vals:   sorted("email='x@y.com'", "phone='05321234567'", "id=42")},
		{name: "T-SQL köşeli ayraçlı tanımlayıcılar", verb: "SELECT",
			sql:    `SELECT [Müşteri Adı], [TC Kimlik] FROM [dbo].[Musteri] WHERE [TC Kimlik] = '10000000146'`,
			tables: sorted("dbo.Musteri"),
			cols:   sorted("Müşteri Adı", "TC Kimlik"),
			vals:   sorted("TC Kimlik='10000000146'")},
		{name: "Oracle ROWNUM ve IN listesi", verb: "SELECT",
			sql:    `SELECT card_no FROM customers WHERE ROWNUM <= 10 AND tckn IN ('10000000146','12345678950')`,
			tables: sorted("customers"),
			cols:   sorted("card_no", "tckn"),
			vals:   sorted("tckn='10000000146'", "tckn='12345678950'")},
		{name: "yorumlar ve dize içindeki iki tırnak", verb: "SELECT",
			sql:    "/* ipucu */ SELECT name FROM t WHERE note = 'it''s -- not a comment' -- sondaki yorum\n",
			tables: sorted("t"),
			cols:   sorted("name", "note"),
			vals:   sorted("note='it's -- not a comment'")},
		{name: "PostgreSQL dolar tırnağı", verb: "SELECT",
			sql:    `SELECT $$a'b$$ AS x FROM t WHERE c = $tag$vvvvvv$tag$`,
			tables: sorted("t"),
			cols:   sorted("c"),
			vals:   sorted("c='vvvvvv'"),
			lits:   nil},
		{name: "bağlanan değişkenler değer değildir", verb: "SELECT",
			sql:    `SELECT * FROM t WHERE a = ? AND b = $1 AND c = :c AND d = @d`,
			tables: sorted("t"),
			cols:   sorted("a", "b", "c", "d"),
			vals:   nil},
		{name: "CTE ve alt sorgu", verb: "WITH",
			sql:    `WITH x AS (SELECT card_no FROM customers) SELECT card_no FROM x`,
			tables: sorted("customers", "x"),
			cols:   sorted("card_no")},
		{name: "işleve sarılı kolon değer çifti vermez", verb: "SELECT",
			sql:    `SELECT UPPER(name) FROM t WHERE LOWER(email) = 'a@b.co'`,
			tables: sorted("t"),
			cols:   sorted("name", "email"),
			vals:   nil,
			lits:   []string{"a@b.co"}}, // since the column side is a function the value is not bound to the column, but is kept as a free value
		{name: "tırnaksız sayı ve IN", verb: "DELETE",
			sql:    `DELETE FROM payments WHERE card = 4111111111111111 OR iban IN ('TR330006100519786457841326')`,
			tables: sorted("payments"),
			cols:   sorted("card", "iban"),
			vals:   sorted("card=4111111111111111", "iban='TR330006100519786457841326'")},
		{name: "EXTRACT ... FROM tablo değildir", verb: "SELECT",
			sql:    `SELECT EXTRACT(YEAR FROM created_at) FROM orders`,
			tables: sorted("orders"),
			cols:   sorted("created_at")},
		{name: "MySQL ters bölü kaçışı", verb: "SELECT", opts: Options{BackslashEscapes: true},
			sql:    `SELECT * FROM t WHERE n = 'O\'Brien'`,
			tables: sorted("t"),
			cols:   sorted("n"),
			vals:   sorted("n='O'Brien'")},
		{name: "Mongo komutu", verb: "INSERT", opts: Options{JSON: true, BackslashEscapes: true},
			sql:    `insert crm.customers { "name": "Ali", "card": { "number": "4111111111111111" }, "emails": ["a@x.com","b@y.org"] }`,
			tables: nil,
			cols:   sorted("name", "card", "card.number", "emails"),
			vals:   sorted("name='Ali'", "card.number='4111111111111111'", "emails='a@x.com'", "emails='b@y.org'")},
		{name: "Mongo NumberLong sarmalayıcı", verb: "INSERT", opts: Options{JSON: true},
			sql:  `insert crm.cards { "pan": NumberLong("4111111111111111"), "$set": { "x": 1 } }`,
			cols: sorted("pan", "x"),
			vals: sorted("pan='4111111111111111'", "x=1")},
		{name: "N1QL çift tırnaklı dize", verb: "SELECT", opts: Options{JSON: true},
			sql:    "SELECT name, email FROM `customers` WHERE `tckn` = \"10000000146\"",
			tables: sorted("customers"),
			cols:   sorted("name", "email", "tckn"),
			vals:   sorted("tckn='10000000146'")},
		{name: "kolon listesiz INSERT: değerler kolona bağlanamaz", verb: "INSERT",
			sql:    `INSERT INTO customers VALUES ('Ali', '4111111111111111', 'x@y.com.tr')`,
			tables: sorted("customers"),
			vals:   nil,
			lits:   []string{"4111111111111111", "x@y.com.tr"}},
		{name: "ON DUPLICATE KEY UPDATE", verb: "INSERT",
			sql:    `INSERT INTO t (a, b) VALUES ('1', '2') ON DUPLICATE KEY UPDATE b = 'zzzzzz'`,
			tables: sorted("t"),
			cols:   sorted("a", "b"),
			vals:   sorted("a='1'", "b='2'", "b='zzzzzz'")},
		{name: "AS ile takma ad kolon değildir", verb: "SELECT",
			sql:    `SELECT card_no AS cn FROM customers`,
			tables: sorted("customers"),
			cols:   sorted("card_no")},
		{name: "PostgreSQL tür dönüşümü", verb: "SELECT",
			sql:    `SELECT card_no::text FROM customers WHERE id = '5'::int`,
			tables: sorted("customers"),
			cols:   sorted("card_no", "id")},
		{name: "üç parçalı kolon adı", verb: "SELECT",
			sql:    `SELECT crm.dbo.customers.card_no FROM crm.dbo.customers`,
			tables: sorted("crm.dbo.customers"),
			cols:   sorted("customers.card_no")},
		{name: "LIKE ve BETWEEN", verb: "SELECT",
			sql:    `SELECT 1 FROM t WHERE name LIKE '%guard%' AND amount BETWEEN 10 AND 20000`,
			tables: sorted("t"),
			cols:   sorted("name", "amount"),
			vals:   sorted("amount=10", "amount=20000")}, // a LIKE pattern containing a wildcard is not a value
		{name: "TOP anahtar sözcüğü", verb: "SELECT",
			sql:    `SELECT TOP 10 card_no FROM customers`,
			tables: sorted("customers"),
			cols:   sorted("card_no")},
		{name: "ters sıra: değer = kolon", verb: "SELECT",
			sql:    `SELECT 1 FROM t WHERE 'ali@example.com' = email`,
			tables: sorted("t"),
			cols:   sorted("email"),
			vals:   sorted("email='ali@example.com'")},
		{name: "FOR UPDATE tablo değildir", verb: "SELECT",
			sql:    `SELECT card_no FROM customers FOR UPDATE`,
			tables: sorted("customers"),
			cols:   sorted("card_no")},
		{name: "tablo değerli işlev", verb: "SELECT",
			sql:    `SELECT * FROM generate_series(1,10) g`,
			tables: nil},
		{name: "virgüllü tablo listesi", verb: "SELECT",
			sql:    `SELECT a.x, b.y FROM t1 a, t2 b WHERE a.id = b.id`,
			tables: sorted("t1:a", "t2:b"),
			cols:   sorted("a.x", "b.y", "a.id", "b.id")},
		{name: "WITH (NOLOCK) takma ad değildir", verb: "SELECT",
			sql:    `SELECT card_no FROM dbo.customers WITH (NOLOCK) WHERE tckn = '10000000146'`,
			tables: sorted("dbo.customers"),
			cols:   sorted("card_no", "tckn"),
			vals:   sorted("tckn='10000000146'")},
	}
	for _, c := range cases {
		ex := Parse(c.sql, c.opts)
		if ex.Verb != c.verb {
			t.Errorf("%s: fiil %q, beklenen %q", c.name, ex.Verb, c.verb)
		}
		if got := tabs(ex); !eq(got, c.tables) {
			t.Errorf("%s: tablolar %v, beklenen %v", c.name, got, c.tables)
		}
		if c.cols != nil {
			if got := cols(ex); !eq(got, c.cols) {
				t.Errorf("%s: kolonlar %v, beklenen %v", c.name, got, c.cols)
			}
		}
		if got := vals(ex); !eq(got, c.vals) {
			t.Errorf("%s: değerler %v, beklenen %v", c.name, got, c.vals)
		}
		if c.lits != nil {
			if got := append([]string{}, ex.Literals...); !eq(sortedCopy(got), sortedCopy(c.lits)) {
				t.Errorf("%s: serbest değerler %v, beklenen %v", c.name, got, c.lits)
			}
		}
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestParseFlagsTruncatedStatements(t *testing.T) {
	ex := Parse(`SELECT a FROM t WHERE b = 'abc`, Options{})
	if !ex.Truncated {
		t.Fatal("kapanmamış tırnak Truncated olmalı")
	}
	if got := vals(ex); !eq(got, sorted("b='abc'")) {
		t.Fatalf("yarım ifadeden değer: %v", got)
	}
	if ex := Parse("SELECT 1 /* kapanmayan yorum", Options{}); !ex.Truncated {
		t.Fatal("kapanmayan yorum Truncated olmalı")
	}
}

// No input must crash; the time must be linear in the input.
func TestParseNeverPanicsAndStaysFast(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	alphabet := []string{"SELECT", "FROM", "WHERE", "INSERT", "INTO", "VALUES", "UPDATE", "SET", "(", ")", ",", "'", "\"", "`", "[", "]", ".", "=", "<", ">", "?", "$1", ":x", "@v", "--", "/*", "*/", "{", "}", ":", "::",
		"a", "b.c", "'x'", "123", "N'q'", "$$", "$t$", "AS", "IN", "BETWEEN", "AND", "LIKE", "NOT", "\\", "é", "\x00", "\xff", " ", "\n", "%s"}
	started := time.Now()
	for i := 0; i < 4000; i++ {
		var b strings.Builder
		for j := r.Intn(60); j >= 0; j-- {
			b.WriteString(alphabet[r.Intn(len(alphabet))])
			if r.Intn(3) > 0 {
				b.WriteByte(' ')
			}
		}
		for _, o := range []Options{{}, {BackslashEscapes: true}, {JSON: true}} {
			_ = Parse(b.String(), o)
		}
	}
	// very deep parentheses / a very long statement
	_ = Parse(strings.Repeat("(", 100000), Options{})
	_ = Parse("SELECT "+strings.Repeat("a,", 200000)+"b FROM t", Options{})
	_ = Parse("INSERT INTO t (a) VALUES "+strings.Repeat("('x'),", 100000), Options{})
	_ = Parse(strings.Repeat("'", 50001), Options{})
	if el := time.Since(started); el > 20*time.Second {
		t.Fatalf("çözümleme çok yavaş: %v", el)
	}
}

func TestParseBoundsItsOutput(t *testing.T) {
	var vs strings.Builder
	vs.WriteString("INSERT INTO t (a) VALUES ")
	for i := 0; i < 5000; i++ {
		vs.WriteString(fmt.Sprintf("('%06d'),", i))
	}
	s := strings.TrimSuffix(vs.String(), ",")
	ex := Parse(s, Options{})
	if len(ex.Values) > maxValuesPerStatement || len(ex.Literals) > maxLiteralsPerStatement || len(ex.Columns) > maxColumnsPerStatement {
		t.Fatalf("çıktı sınırları aşıldı: %d değer, %d serbest, %d kolon", len(ex.Values), len(ex.Literals), len(ex.Columns))
	}
	if len(ex.Values) == 0 {
		t.Fatal("ilk demetlerin değerleri alınmalı")
	}
}

func TestParseFlagsJSONCommands(t *testing.T) {
	if ex := Parse(`insert crm.customers { "tckn": "10000000146" }`, Options{}); !ex.JSON || len(ex.Tables) != 0 {
		t.Fatalf("JSON komutu tanınmalı: %+v", ex)
	}
	if ex := Parse(`SELECT card_no FROM customers WHERE id = 1`, Options{}); ex.JSON {
		t.Fatalf("SQL JSON komutu değildir: %+v", ex)
	}
	if ex := Parse(`find crm.customers`, Options{JSON: true}); !ex.JSON {
		t.Fatalf("JSON seçeneği komutu JSON sayar: %+v", ex)
	}
}

func TestParseIgnoresReusedColumnAliases(t *testing.T) {
	// An alias defined with "AS name" is not counted as a column in later clauses; real columns are preserved.
	ex := Parse(`SELECT COUNT(*) AS email_count, card_no FROM users GROUP BY card_no ORDER BY email_count DESC`, Options{})
	if got := cols(ex); !eq(got, sorted("card_no")) {
		t.Fatalf("takma ad kolon sanılmamalı: %v", got)
	}
	// A real column with the same name as the alias is preserved because it appears BEFORE the alias definition.
	ex = Parse(`SELECT email AS email FROM users WHERE email = 'ali@example.com' ORDER BY email`, Options{})
	if got := cols(ex); !eq(got, sorted("email")) {
		t.Fatalf("kolon korunmalı: %v", got)
	}
	if got := vals(ex); !eq(got, sorted("email='ali@example.com'")) {
		t.Fatalf("değer korunmalı: %v", got)
	}
	// A qualified reference is not confused with an alias.
	ex = Parse(`SELECT a.tckn AS kimlik FROM a ORDER BY a.kimlik`, Options{})
	if got := cols(ex); !eq(got, sorted("a.kimlik", "a.tckn")) {
		t.Fatalf("nitelikli başvuru: %v", got)
	}
	// The CTE name is still not a column.
	ex = Parse(`WITH card_totals AS (SELECT card_no FROM payments) SELECT * FROM card_totals`, Options{})
	if got := cols(ex); !eq(got, sorted("card_no")) {
		t.Fatalf("CTE: %v", got)
	}
}

func TestParseMongoCommandWrappers(t *testing.T) {
	mongo := Options{BackslashEscapes: true, JSON: true}
	cases := []struct {
		name string
		sql  string
		cols []string
		vals []string
	}{
		{"insert belgeleri", `crm.$cmd.insert({'insert':'c','ordered':true,'$db':'crm','lsid':{'id':binary('ab')},'documents':[{'a':'1','b':'x'}]})`,
			sorted("a", "b"), sorted("a='1'", "b='x'")},
		{"update q/u", `crm.$cmd.update({'update':'c','updates':[{'q':{'id':7},'u':{'$set':{'email':'x@y.com'}},'multi':false}],'ordered':true})`,
			sorted("email", "id"), sorted("email='x@y.com'", "id=7")},
		{"findAndModify", `crm.$cmd.findAndModify({'findAndModify':'c','query':{'tckn':'1'},'update':{'$set':{'email':'e@f.com'}},'new':true})`,
			sorted("email", "tckn"), sorted("email='e@f.com'", "tckn='1'")},
		{"aggregate $match", `crm.$cmd.aggregate({'aggregate':'c','pipeline':[{'$match':{'tckn':{'$in':['1','2']}}}],'cursor':{}})`,
			sorted("tckn"), sorted("tckn='1'", "tckn='2'")},
		{"find filtresi ve sıralama", `crm.$cmd.find({'find':'c','filter':{'address':{'city':'x'}},'sort':{'_id':1},'limit':5,'$db':'crm'})`,
			sorted("address", "address.city"), sorted("address.city='x'")}, // the nested document itself is also a field
		{"yalnız komut ve seçenek", `admin.$cmd.listCollections({'listCollections':1,'cursor':{},'$db':'admin','lsid':{'id':binary('zz')}})`, nil, nil},
	}
	for _, tc := range cases {
		ex := Parse(tc.sql, mongo)
		if got := cols(ex); !eq(got, tc.cols) {
			t.Errorf("%s: kolonlar %v, beklenen %v", tc.name, got, tc.cols)
		}
		if got := vals(ex); !eq(got, tc.vals) {
			t.Errorf("%s: değerler %v, beklenen %v", tc.name, got, tc.vals)
		}
	}
}

func TestParseDialectQuotingAndHygiene(t *testing.T) {
	// MySQL: double-quoted text is a string; a value must not leak out as a column name.
	my := Options{BackslashEscapes: true, DoubleQuotedStrings: true, HashComments: true}
	ex := Parse(`UPDATE users SET addr = "Bahçelievler Mahallesi 12. Sokak No 5", tckn = "10000000146" WHERE id = 3`, my)
	if got := cols(ex); !eq(got, sorted("addr", "id", "tckn")) {
		t.Fatalf("MySQL çift tırnaklı değerler kolon sanılmamalı: %v", got)
	}
	if got := vals(ex); !eq(got, sorted("addr='Bahçelievler Mahallesi 12. Sokak No 5'", "id=3", "tckn='10000000146'")) {
		t.Fatalf("MySQL çift tırnaklı değerler yakalanmalı: %v", got)
	}
	// In other dialects the double quote is an identifier.
	if got := cols(Parse(`SELECT "Card No" FROM "Payments"`, Options{})); !eq(got, sorted("Card No")) {
		t.Fatalf("çift tırnaklı tanımlayıcı: %v", got)
	}
	// A MySQL '#' comment produces no column; in PostgreSQL/SQL Server '#' is not a comment.
	if got := cols(Parse("SELECT card_no FROM t # password_backup\nWHERE id = 1", my)); !eq(got, sorted("card_no", "id")) {
		t.Fatalf("# yorumu: %v", got)
	}
	if ex := Parse(`SELECT * FROM #tmp_cards WHERE id = 1`, Options{}); len(ex.Tables) == 0 {
		t.Fatalf("T-SQL geçici tablo adı yorum sayılmamalı: %+v", ex)
	}
	// SELECT ... INTO new_table: the name after INTO is not a column.
	ex = Parse(`SELECT * INTO password_backup FROM users`, Options{})
	if got := cols(ex); len(got) != 0 {
		t.Fatalf("SELECT INTO hedefi kolon sanılmamalı: %v", got)
	}
	if got := tabs(ex); !eq(got, sorted("password_backup", "users")) {
		t.Fatalf("SELECT INTO tabloları: %v", got)
	}
	// A subquery alias is not a column (FROM and JOIN).
	ex = Parse(`SELECT x FROM (SELECT x FROM payments) AS card_totals ORDER BY x`, Options{})
	if got := cols(ex); !eq(got, sorted("x")) {
		t.Fatalf("FROM alt sorgu takma adı: %v", got)
	}
	ex = Parse(`SELECT p.x FROM payments p JOIN (SELECT id FROM cards) card_ids ON card_ids.id = p.id`, Options{})
	if got := cols(ex); !eq(got, sorted("card_ids.id", "p.id", "p.x", "id")) {
		t.Fatalf("JOIN alt sorgu takma adı: %v", got)
	}
	// LIKE: a pattern containing a wildcard and regular expressions are not values; a LIKE without wildcards is equality.
	ex = Parse(`SELECT 1 FROM t WHERE note LIKE '%@corp.com' AND mail LIKE 'ali@example.com' AND code REGEXP '^[0-9]+$'`, Options{})
	if got := vals(ex); !eq(got, sorted("mail='ali@example.com'")) {
		t.Fatalf("LIKE/REGEXP değerleri: %v", got)
	}
	if len(ex.Literals) != 0 {
		t.Fatalf("desenler serbest sabit olarak da sızmamalı: %v", ex.Literals)
	}
	// Mongo: command names/options and wrappers are skipped only in the Guardium envelope; real fields in a plain document are preserved.
	mg := Options{BackslashEscapes: true, JSON: true}
	if got := cols(Parse(`insert crm.docs { "comment": "x", "count": 3, "filter": "a", "tckn": "1" }`, mg)); !eq(got, sorted("comment", "count", "filter", "tckn")) {
		t.Fatalf("zarf dışı belgede alanlar korunmalı: %v", got)
	}
	if got := cols(Parse(`crm.$cmd.find({'find':'c','filter':{'comment':'x','count':1},'limit':5,'$db':'crm'})`, mg)); !eq(got, sorted("comment", "count")) {
		t.Fatalf("zarfta süzgeç içindeki gerçek alanlar korunmalı: %v", got)
	}
}
