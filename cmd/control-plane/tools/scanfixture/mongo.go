// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// runMongo is the -engine mongodb mode: with the administrator identity (environment variables QS_MONGO_ADDR, QS_MONGO_USER, QS_MONGO_PASSWORD; so the password does not show on the command line)
// it creates a disposable database (fake person/card/national ID/e-mail documents) and a read-only scan account with the roles named in the help (readAnyDatabase + clusterMonitor).
func runMongo(out, drop, mutate, op string, rows int) {
	addr, user, pass := os.Getenv("QS_MONGO_ADDR"), os.Getenv("QS_MONGO_USER"), os.Getenv("QS_MONGO_PASSWORD")
	if addr == "" || user == "" || pass == "" {
		fmt.Fprintln(os.Stderr, "MongoDB mode needs the QS_MONGO_ADDR (host:port), QS_MONGO_USER and QS_MONGO_PASSWORD environment variables")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	client, err := mongo.Connect(options.Client().SetHosts([]string{addr}).SetDirect(true).SetServerSelectionTimeout(20 * time.Second).
		SetAuth(options.Credential{Username: user, Password: pass, AuthSource: "admin"}))
	must(err)
	defer func() { _ = client.Disconnect(context.Background()) }()
	must(client.Ping(ctx, nil))

	switch {
	case drop != "":
		var f Fixture
		raw, err := os.ReadFile(drop)
		must(err)
		must(json.Unmarshal(raw, &f))
		_ = client.Database(f.Database).Drop(ctx)
		_ = client.Database("admin").RunCommand(ctx, bson.D{{Key: "dropUser", Value: f.Username}}).Err()
		_ = os.Remove(drop)
		fmt.Println("silindi:", f.Database, f.Username)
	case mutate != "":
		var f Fixture
		raw, err := os.ReadFile(mutate)
		must(err)
		must(json.Unmarshal(raw, &f))
		db := client.Database(f.Database)
		switch op {
		case "add":
			var docs []any
			for i := 0; i < rows; i++ {
				docs = append(docs, bson.D{{Key: "ad_soyad", Value: "Ayşe Demir"}, {Key: "telefon", Value: fmt.Sprintf("0532 %03d %02d %02d", 100+i, i%100, (i*7)%100)}, {Key: "maas", Value: 30000 + i*100}})
			}
			_, err = db.Collection("employees").InsertMany(ctx, docs)
			must(err)
			fmt.Println("eklendi: employees")
		case "drop":
			must(db.Collection("orders").Drop(ctx))
			fmt.Println("silindi: orders")
		default:
			fmt.Fprintln(os.Stderr, "unknown -op:", op)
			os.Exit(2)
		}
	default:
		suffix := randHex(4)
		host, portStr := splitAddr(addr)
		port, _ := strconv.Atoi(portStr)
		f := Fixture{Engine: "mongodb", Host: host, Port: port, Database: "qs_demo_" + suffix, Username: "qs_scan_" + suffix, Password: "Pw-" + randHex(8) + "-Ab1"}
		db := client.Database(f.Database)
		cards := []string{"4111111111111111", "5500005555555559", "378282246310005", "4012888888881881"}
		tckn := []string{"10000000146", "12345678950", "11111111110"}
		mails := []string{"ali@example.com", "ayse.kaya@firma.com.tr", "x_y@sub.domain.org"}
		var customers, orders, notes []any
		for i := 0; i < rows; i++ {
			customers = append(customers, bson.D{
				{Key: "full_name", Value: "Ali Yılmaz"},
				{Key: "contact", Value: bson.D{{Key: "email", Value: mails[i%3]}, {Key: "phones", Value: bson.A{"0532 111 22 33", "0533 222 33 44"}}}},
				{Key: "card", Value: bson.D{{Key: "number", Value: cards[i%4]}}},
				{Key: "tckn", Value: tckn[i%3]},
				{Key: "emails", Value: bson.A{mails[i%3], mails[(i+1)%3]}},
				{Key: "created", Value: time.Now().UTC()},
			})
			orders = append(orders, bson.D{{Key: "total", Value: 10 + i}, {Key: "status", Value: "NEW"}, {Key: "items", Value: bson.A{bson.D{{Key: "sku", Value: "A1"}, {Key: "qty", Value: 2}}, bson.D{{Key: "sku", Value: "B2"}}}}})
			notes = append(notes, bson.D{{Key: "text", Value: fmt.Sprintf("serbest metin %d", i)}})
		}
		for name, docs := range map[string][]any{"customers": customers, "orders": orders, "notes": notes} {
			_, err = db.Collection(name).InsertMany(ctx, docs)
			must(err)
		}
		must(db.CreateCollection(ctx, "empty"))
		must(client.Database("admin").RunCommand(ctx, bson.D{{Key: "createUser", Value: f.Username}, {Key: "pwd", Value: f.Password},
			{Key: "roles", Value: bson.A{bson.D{{Key: "role", Value: "readAnyDatabase"}, {Key: "db", Value: "admin"}}, bson.D{{Key: "role", Value: "clusterMonitor"}, {Key: "db", Value: "admin"}}}}}).Err())
		raw, _ := json.MarshalIndent(f, "", "  ")
		must(os.WriteFile(out, raw, 0o600))
		fmt.Println("hazır:", out, "(veritabanı", f.Database+", hesap", f.Username+")")
	}
}

func splitAddr(addr string) (string, string) {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return addr[:i], addr[i+1:]
		}
	}
	return addr, "27017"
}
