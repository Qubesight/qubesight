// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command scanfixture creates a disposable PostgreSQL database and a read-only scan account to try out/demonstrate the sensitive data scan safely
// (with fake card/national ID/e-mail/IBAN data); it writes the connection details as JSON. It does not touch real data.
//
//	go run ./tools/scanfixture -dsn "$POSTGRES_ADMIN_DSN" -out /tmp/scan-fixture.json     # create
//	go run ./tools/scanfixture -dsn "$POSTGRES_ADMIN_DSN" -drop /tmp/scan-fixture.json    # delete
//	go run ./tools/scanfixture -dsn "$POSTGRES_ADMIN_DSN" -mutate /tmp/scan-fixture.json -op add    # adds a new sensitive table
//	go run ./tools/scanfixture -dsn "$POSTGRES_ADMIN_DSN" -mutate /tmp/scan-fixture.json -op drop   # drops the payments table
//
// For MongoDB: QS_MONGO_ADDR=host:port QS_MONGO_USER=... QS_MONGO_PASSWORD=... go run ./tools/scanfixture -engine mongodb -out /tmp/mongo-fixture.json (same -drop/-mutate modes; -op drop drops the orders collection)
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"time"

	_ "github.com/lib/pq"
)

// Fixture holds the connection details of the created environment.
type Fixture struct {
	Engine   string `json:"engine"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func main() {
	engine := flag.String("engine", "postgresql", "postgresql | mongodb (mongodb: QS_MONGO_ADDR, QS_MONGO_USER, QS_MONGO_PASSWORD ortam değişkenleri)")
	dsn := flag.String("dsn", os.Getenv("POSTGRES_ADMIN_DSN"), "CREATE DATABASE/ROLE yetkili PostgreSQL DSN")
	out := flag.String("out", "", "oluşturulan ortamın bağlantı bilgisinin yazılacağı JSON dosyası")
	drop := flag.String("drop", "", "daha önce oluşturulmuş ortamı silmek için JSON dosyası")
	mutate := flag.String("mutate", "", "mevcut ortamın içeriğini değiştirmek için JSON dosyası (-op ile)")
	op := flag.String("op", "add", "-mutate işlemi: add (yeni hassas tablo ekler) | drop (payments tablosunu siler)")
	rows := flag.Int("rows", 30, "tablo başına örnek satır")
	flag.Parse()
	modes := 0
	for _, m := range []string{*out, *drop, *mutate} {
		if m != "" {
			modes++
		}
	}
	if *engine == "mongodb" {
		if modes != 1 {
			fmt.Fprintln(os.Stderr, "usage: scanfixture -engine mongodb (-out file.json | -drop file.json | -mutate file.json [-op add|drop])")
			os.Exit(2)
		}
		runMongo(*out, *drop, *mutate, *op, *rows)
		return
	}
	if *dsn == "" || modes != 1 {
		fmt.Fprintln(os.Stderr, "usage: scanfixture -dsn <admin DSN> (-out file.json | -drop file.json | -mutate file.json [-op add|drop])")
		os.Exit(2)
	}
	u, err := url.Parse(*dsn)
	must(err)
	admin, err := sql.Open("postgres", *dsn)
	must(err)
	defer admin.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	must(admin.PingContext(ctx))

	if *drop != "" {
		raw, err := os.ReadFile(*drop)
		must(err)
		var f Fixture
		must(json.Unmarshal(raw, &f))
		_, _ = admin.ExecContext(ctx, `DROP DATABASE IF EXISTS `+pqIdent(f.Database)+` WITH (FORCE)`)
		_, _ = admin.ExecContext(ctx, `DROP ROLE IF EXISTS `+pqIdent(f.Username))
		_ = os.Remove(*drop)
		fmt.Println("silindi:", f.Database, f.Username)
		return
	}

	if *mutate != "" {
		raw, err := os.ReadFile(*mutate)
		must(err)
		var f Fixture
		must(json.Unmarshal(raw, &f))
		du := *u
		du.Path = "/" + f.Database
		db, err := sql.Open("postgres", du.String())
		must(err)
		defer db.Close()
		switch *op {
		case "add":
			_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS public.employees (id serial PRIMARY KEY, ad_soyad text, telefon text, dogum_tarihi date, maas numeric(12,2))`)
			must(err)
			for i := 0; i < *rows; i++ {
				_, err = db.ExecContext(ctx, `INSERT INTO public.employees (ad_soyad, telefon, dogum_tarihi, maas) VALUES ('Ayşe Demir', $1, '1990-05-17', $2)`, fmt.Sprintf("0532 %03d %02d %02d", 100+i, i%100, (i*7)%100), 30000+i*100)
				must(err)
			}
			_, err = db.ExecContext(ctx, fmt.Sprintf(`GRANT SELECT ON ALL TABLES IN SCHEMA public TO %s`, pqIdent(f.Username)))
			must(err)
			fmt.Println("eklendi: public.employees")
		case "drop":
			_, err = db.ExecContext(ctx, `DROP TABLE IF EXISTS public.payments`)
			must(err)
			fmt.Println("silindi: public.payments")
		default:
			fmt.Fprintln(os.Stderr, "unknown -op:", *op)
			os.Exit(2)
		}
		return
	}

	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		host, portStr = u.Host, "5432"
	}
	port, _ := strconv.Atoi(portStr)
	suffix := randHex(4)
	f := Fixture{Engine: "postgresql", Host: host, Port: port, Database: "qs_demo_" + suffix, Username: "qs_scan_" + suffix, Password: "Pw-" + randHex(8) + "-Ab1"}
	_, err = admin.ExecContext(ctx, `CREATE DATABASE `+pqIdent(f.Database))
	must(err)
	du := *u
	du.Path = "/" + f.Database
	db, err := sql.Open("postgres", du.String())
	must(err)
	defer db.Close()
	for _, s := range []string{
		`CREATE TABLE public.customers (id serial PRIMARY KEY, full_name text, email text, tckn text, card_no varchar(32), notes text)`,
		`CREATE TABLE public.payments (id serial PRIMARY KEY, iban text, amount numeric(12,2))`,
		`CREATE TABLE public.app_users (id serial PRIMARY KEY, username text, pw_hash text, api_key text)`,
		`CREATE TABLE public.products (id serial PRIMARY KEY, label text, qty int)`,
	} {
		_, err := db.ExecContext(ctx, s)
		must(err)
	}
	// Fake values that nevertheless pass the algorithms (not real person/card data)
	const bcryptLike = "$2a$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234" // in bcrypt format (53-character body), not a real password hash
	cards := []string{"4111111111111111", "5500005555555559", "378282246310005", "4012888888881881"}
	tckn := []string{"10000000146", "12345678950", "11111111110"}
	mails := []string{"ali@example.com", "ayse.kaya@firma.com.tr", "x_y@sub.domain.org"}
	for i := 0; i < *rows; i++ {
		_, err = db.ExecContext(ctx, `INSERT INTO public.customers (full_name, email, tckn, card_no, notes) VALUES ($1,$2,$3,$4,'serbest metin')`, "Ali Yılmaz", mails[i%3], tckn[i%3], cards[i%4])
		must(err)
		_, err = db.ExecContext(ctx, `INSERT INTO public.payments (iban, amount) VALUES ('TR330006100519786457841326', $1)`, 10*i)
		must(err)
		_, err = db.ExecContext(ctx, `INSERT INTO public.app_users (username, pw_hash, api_key) VALUES ($1, $2, $3)`, fmt.Sprintf("user%d", i), bcryptLike, "AKIAIOSFODNN7EXAMPLE")
		must(err)
		_, err = db.ExecContext(ctx, `INSERT INTO public.products (label, qty) VALUES ('kalem', $1)`, i)
		must(err)
	}
	_, err = admin.ExecContext(ctx, fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s'`, pqIdent(f.Username), f.Password))
	must(err)
	for _, g := range []string{
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO %s`, pqIdent(f.Database), pqIdent(f.Username)),
		fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, pqIdent(f.Username)),
		fmt.Sprintf(`GRANT SELECT ON ALL TABLES IN SCHEMA public TO %s`, pqIdent(f.Username)),
	} {
		_, err = db.ExecContext(ctx, g)
		must(err)
	}
	raw, _ := json.MarshalIndent(f, "", "  ")
	must(os.WriteFile(*out, raw, 0o600))
	fmt.Println("hazır:", *out, "(veritabanı", f.Database+", hesap", f.Username+")")
}

func pqIdent(s string) string { return `"` + s + `"` }
