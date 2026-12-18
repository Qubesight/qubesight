// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"reflect"
	"testing"
)

// The "SQL" in Guardium MongoDB events is in shell syntax; previously all were counted UNKNOWN and looked like "could not be parsed".
func TestParseQueryClassifiesMongoShellCommands(t *testing.T) {
	cases := []struct {
		name, sql, server string
		category          string
		tables            []string
	}{
		// real live data: MongoDB Compass driver heartbeat
		{"hello kalp atışı", `admin.$cmd.hello({'hello':1,'$db':'admin'})`, "MONGODB", "SESSION", []string{}},
		{"isMaster", `admin.$cmd.isMaster({'isMaster':1})`, "MONGODB", "SESSION", []string{}},
		{"find (db kabuk değişkeni)", `db.users.find({'age':{'$gt':30}})`, "MONGODB", "DQL_SELECT", []string{"users"}},
		{"find (veritabanı adıyla)", `shop.orders.find({})`, "MONGODB", "DQL_SELECT", []string{"shop.orders"}},
		{"aggregate", `shop.orders.aggregate([{'$match':{}}])`, "MONGODB", "DQL_SELECT", []string{"shop.orders"}},
		{"insertOne", `db.users.insertOne({'name':'x'})`, "MONGODB", "DML_MODIFY", []string{"users"}},
		{"updateMany", `shop.orders.updateMany({}, {'$set':{'a':1}})`, "MONGODB", "DML_MODIFY", []string{"shop.orders"}},
		{"deleteOne", `db.users.deleteOne({'_id':1})`, "mongodb", "DML_MODIFY", []string{"users"}},
		{"createIndex", `db.users.createIndex({'a':1})`, "MONGODB", "DDL", []string{"users"}},
		{"drop", `shop.orders.drop()`, "MONGODB", "DDL", []string{"shop.orders"}},
		{"createUser", `admin.$cmd.createUser({'createUser':'bob'})`, "MONGODB", "DCL", []string{}},
		{"grantRolesToUser", `admin.$cmd.grantRolesToUser({'grantRolesToUser':'bob'})`, "MONGODB", "DCL", []string{}},
		{"saslStart", `admin.$cmd.saslStart({'saslStart':1})`, "MONGODB", "AUTH", []string{}},
		{"commitTransaction", `admin.$cmd.commitTransaction({'commitTransaction':1})`, "MONGODB", "TCL", []string{}},
		{"buildInfo (sunucu bilgisi)", `admin.$cmd.buildInfo({'buildInfo':1})`, "MONGODB", "ADMIN", []string{}},
		{"atlasVersion (sözlükte yok, ortak tablodan)", `admin.$cmd.atlasVersion({'atlasVersion':1})`, "MONGODB", "ADMIN", []string{}},
		{"dbStats", `sales_db.$cmd.dbStats({'dbStats':1})`, "MONGODB", "ADMIN", []string{}},
		{"nokta içeren koleksiyon", `shop.system.profile.find({})`, "MONGODB", "DQL_SELECT", []string{"shop.system.profile"}},
		{"sunucu türü bilinmese de $cmd", `admin.$cmd.ping({'ping':1})`, "", "SESSION", []string{}},
	}
	for _, c := range cases {
		cat, tables, cols, err := ParseQuery(c.sql, c.server)
		if cat != c.category || !reflect.DeepEqual(tables, c.tables) || err != nil || len(cols) != 0 {
			t.Errorf("%s: kategori=%s tablolar=%v hata=%v (beklenen %s %v, hata yok)", c.name, cat, tables, err, c.category, c.tables)
		}
	}
}

// Unrecognised commands and SQL texts behave as before: the Mongo classification does not touch SQL.
func TestParseQueryMongoClassifierLeavesOtherTextAlone(t *testing.T) {
	// unknown command -> UNKNOWN (and the parser error is kept: so that an AST error note can be added)
	if cat, _, _, err := ParseQuery(`db.users.frobnicate({})`, "MONGODB"); cat != "UNKNOWN" || err == nil {
		t.Errorf("bilinmeyen Mongo komutu UNKNOWN kalmalı: %s %v", cat, err)
	}
	// On a non-Mongo server, without "$cmd", text of the form name.name.name( is not classified
	if cat, _, _, _ := ParseQuery(`pkg.users.find({})`, "ORACLE"); cat != "UNKNOWN" {
		t.Errorf("Mongo olmayan sunucuda dokunulmamalı: %s", cat)
	}
	// SQL text is parsed as SQL even on a Mongo server type
	if cat, tables, _, err := ParseQuery("SELECT * FROM customers WHERE id = 1", "MONGODB"); err != nil || cat != "DQL_SELECT" || !reflect.DeepEqual(tables, []string{"customers"}) {
		t.Errorf("SQL metni: %s %v %v", cat, tables, err)
	}
	// text without parentheses / not fitting the path form (alone, "hello" is a command name: SESSION from the common table)
	if cat, _, _, _ := ParseQuery("hello", "MONGODB"); cat != "SESSION" {
		t.Errorf("hello: %s", cat)
	}
	for _, sql := range []string{"", "db.users.find", "db users find (x)", "(x)"} {
		if cat, _, _, _ := ParseQuery(sql, "MONGODB"); cat != "UNKNOWN" {
			t.Errorf("%q UNKNOWN kalmalı: %s", sql, cat)
		}
	}
}

// Events that carry no SQL do not enter the parser and do not produce "[AST PARSE ERROR]" noise.
func TestEventsWithoutSQLAreCategorizedWithoutParserNoise(t *testing.T) {
	// correlation alert
	cat, tables, cols, err := categorizeRawLog(RawLog{RequestType: "GUARDIUM_ALERT"})
	if cat != "ALERT" || err != nil || len(tables) != 0 || len(cols) != 0 {
		t.Errorf("korelasyon uyarısı: %s %v %v", cat, tables, err)
	}
	// empty / whitespace-only SQL
	for _, sql := range []string{"", "   ", "\n\t"} {
		cat, _, _, err := ParseQuery(sql, "ORACLE")
		if cat != "UNKNOWN" || err != nil {
			t.Errorf("%q: boş metin hata notu üretmemeli: %s %v", sql, cat, err)
		}
	}
	// An event containing SQL as before
	if cat, tables, _, err := categorizeRawLog(RawLog{SqlQuery: "SELECT * FROM t", ServerType: "ORACLE", RequestType: "DB_SQL"}); err != nil || cat != "DQL_SELECT" || len(tables) != 1 {
		t.Errorf("SQL olayı: %s %v %v", cat, tables, err)
	}
}
