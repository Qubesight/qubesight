// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeN1QL is a sufficiently faithful imitation of the Couchbase query service (POST /query/service, form encoded, HTTP basic authentication):
// it tests the connector's request building, credential, argument and response/error decoding logic with a real HTTP call.
type fakeN1QL struct {
	t       *testing.T
	user    string
	pass    string
	handler func(stmt string, args string) (int, string)
	mu      sync.Mutex
	stmts   []string
	args    []string
	srv     *httptest.Server
}

func newFakeN1QL(t *testing.T, user, pass string, h func(stmt, args string) (int, string)) *fakeN1QL {
	return newFakeN1QLMode(t, false, user, pass, h)
}

func newFakeN1QLMode(t *testing.T, useTLS bool, user, pass string, h func(stmt, args string) (int, string)) *fakeN1QL {
	f := &fakeN1QL{t: t, user: user, pass: pass, handler: h}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/query/service" {
			http.NotFound(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || u != f.user || p != f.pass {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"code":10000,"msg":"Authentication failure"}],"status":"errors"}`))
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		stmt, args := r.PostForm.Get("statement"), r.PostForm.Get("args")
		if r.PostForm.Get("timeout") == "" {
			f.t.Error("sorgu zaman aşımı parametresi gönderilmeli")
		}
		f.mu.Lock()
		f.stmts = append(f.stmts, stmt)
		f.args = append(f.args, args)
		f.mu.Unlock()
		code, body := f.handler(stmt, args)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})
	if useTLS {
		f.srv = httptest.NewTLSServer(handler)
	} else {
		f.srv = httptest.NewServer(handler)
	}
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeN1QL) params(password string) Params {
	host, portStr, _ := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(f.srv.URL, "http://"), "https://"))
	port, _ := strconv.Atoi(portStr)
	return Params{Engine: Couchbase, Host: host, Port: port, Username: f.user, Password: password, TLS: TLSDisable}
}

func (f *fakeN1QL) saw(substr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.stmts {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

func n1qlOK(results string) (int, string) {
	return 200, `{"requestID":"x","results":` + results + `,"status":"success"}`
}
func n1qlErr(status, code int, msg string) (int, string) {
	return status, `{"requestID":"x","errors":[{"code":` + strconv.Itoa(code) + `,"msg":"` + msg + `"}],"status":"errors"}`
}

func TestCouchbaseConnectorOverN1QL(t *testing.T) {
	const bigInt = "9007199254740993123" // does not fit int64: the digits must be kept
	docs := `[{"id":1,"name":"Ali Yılmaz","card":{"number":"4111111111111111"},"tags":["a","b"]},
		{"id":2,"name":"Ayşe","card":{"number":"5500005555555559"}},
		{"id":` + bigInt + `,"name":null}]`
	f := newFakeN1QL(t, "qs_scan", "Pw-12345", func(stmt, args string) (int, string) {
		switch {
		case strings.Contains(stmt, "CLUSTER_VERSION"):
			return n1qlOK(`["7.2.4-1234-enterprise"]`)
		case strings.Contains(stmt, "`scope` IS NOT MISSING"):
			return n1qlOK(`["inventory"]`)
		case strings.Contains(stmt, "FROM system:buckets"):
			return n1qlOK(`["beer-sample","travel-sample"]`)
		case strings.Contains(stmt, "FROM system:keyspaces WHERE `bucket` = $1"):
			if args != `["travel-sample"]` {
				t.Errorf("kova argümanı JSON dizisi olmalı: %q", args)
			}
			return n1qlOK(`[{"scope":"inventory","name":"customer"},{"scope":"inventory","name":"hotel"}]`)
		case strings.Contains(stmt, "`bucket` IS MISSING"):
			return n1qlOK(`[]`) // a bucket without a default collection
		case strings.HasPrefix(stmt, "SELECT RAW d FROM `travel-sample`.`inventory`.`customer` AS d LIMIT 3"):
			return n1qlOK(docs)
		}
		t.Errorf("beklenmeyen ifade: %s", stmt)
		return n1qlErr(400, 3000, "syntax error")
	})
	ctx := context.Background()
	sess, err := Open(ctx, f.params("Pw-12345"))
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if !sess.Schemaless() {
		t.Fatal("Couchbase şemasız olmalı")
	}
	if v, err := sess.Version(ctx); err != nil || v != "Couchbase 7.2.4-1234-enterprise" {
		t.Fatalf("sürüm: %q %v", v, err)
	}
	dbs, err := sess.Databases(ctx)
	if err != nil || len(dbs) != 2 || dbs[0] != "beer-sample" || dbs[1] != "travel-sample" {
		t.Fatalf("kovalar: %v %v", dbs, err)
	}
	tabs, err := sess.Tables(ctx, "travel-sample")
	if err != nil || len(tabs) != 2 || tabs[0].Schema != "inventory" || tabs[0].Name != "customer" || tabs[0].Type != "COLLECTION" {
		t.Fatalf("koleksiyonlar: %+v %v", tabs, err)
	}
	smp, err := sess.Sample(ctx, "travel-sample", tabs[0], nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	idx := map[string]int{}
	for i, c := range smp.Columns {
		idx[c.Name] = i
	}
	for _, want := range []string{"id", "name", "card.number", "tags"} {
		if _, ok := idx[want]; !ok {
			t.Fatalf("%s kolonu çıkarılmadı: %+v", want, smp.Columns)
		}
	}
	if len(smp.Rows) != 3 || smp.Rows[0][idx["card.number"]] != "4111111111111111" || smp.Rows[1][idx["card.number"]] != "5500005555555559" || smp.Rows[2][idx["id"]] != bigInt {
		t.Fatalf("örnek satırlar: %v", smp.Rows)
	}
	if smp.Rows[0][idx["tags"]] != "a,b" || smp.Rows[2][idx["name"]] != "" {
		t.Fatalf("dizi/null değerleri: %v", smp.Rows)
	}
	if !f.saw("SELECT RAW d FROM `travel-sample`.`inventory`.`customer` AS d LIMIT 3") {
		t.Fatal("anahtar uzayı kova.kapsam.koleksiyon olarak tırnaklanmalı")
	}
	for _, s := range f.stmts {
		if up := strings.ToUpper(strings.TrimSpace(s)); !strings.HasPrefix(up, "SELECT") {
			t.Fatalf("yalnızca SELECT çalıştırılmalı: %s", s)
		}
	}
}

func TestCouchbaseConnectorPreCollectionsCluster(t *testing.T) {
	f := newFakeN1QL(t, "u", "p", func(stmt, args string) (int, string) {
		switch {
		case strings.Contains(stmt, "CLUSTER_VERSION"):
			return n1qlOK(`["6.6.5-10114-enterprise"]`)
		case strings.Contains(stmt, "`scope` IS NOT MISSING"):
			return n1qlErr(400, 3000, "syntax error - scope is not a keyspaces field in this version")
		case strings.HasPrefix(stmt, "SELECT RAW d FROM `beer-sample` AS d LIMIT 2"):
			return n1qlOK(`[{"name":"IPA"},{"name":"Stout"}]`)
		}
		t.Errorf("beklenmeyen ifade: %s", stmt)
		return n1qlErr(400, 3000, "syntax error")
	})
	ctx := context.Background()
	sess, err := Open(ctx, f.params("p"))
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	tabs, err := sess.Tables(ctx, "beer-sample")
	if err != nil || len(tabs) != 1 || tabs[0].Name != "beer-sample" || tabs[0].Schema != "" {
		t.Fatalf("kapsamsız sürümde kova tek koleksiyon sayılmalı: %+v %v", tabs, err)
	}
	smp, err := sess.Sample(ctx, "beer-sample", tabs[0], nil, 2)
	if err != nil || len(smp.Rows) != 2 {
		t.Fatalf("örnek: %+v %v", smp, err)
	}
}

func TestCouchbaseConnectorErrorClasses(t *testing.T) {
	const secret = "Sup3rSecret!"
	// Wrong password: HTTP 401 -> authentication error; the password does not appear in the message and the error class.
	f := newFakeN1QL(t, "qs_scan", "right-password", func(stmt, args string) (int, string) { return n1qlOK(`[]`) })
	_, err := Open(context.Background(), f.params(secret))
	if err == nil || KindOf(err) != KindAuth {
		t.Fatalf("yanlış parola auth hatası olmalı: %v (%s)", err, KindOf(err))
	}
	if strings.Contains(Wrap(err, secret).Error(), secret) {
		t.Fatal("hata iletisi parola içermemeli")
	}

	// No primary index / no privilege: a classified error is returned during sampling.
	cases := []struct {
		name string
		code int
		msg  string
		kind string
		want string
	}{
		{"indeks yok", 4000, "No index available on keyspace `travel-sample`.`inventory`.`customer` that matches your query.", KindConfig, "birincil indeks"},
		{"yetki yok", 13014, "User does not have credentials to run SELECT queries on the travel-sample bucket.", KindPermission, "yetki yok"},
	}
	for _, c := range cases {
		g := newFakeN1QL(t, "u", "p", func(stmt, args string) (int, string) {
			switch {
			case strings.Contains(stmt, "CLUSTER_VERSION"):
				return n1qlOK(`["7.2.0"]`)
			case strings.Contains(stmt, "`scope` IS NOT MISSING"):
				return n1qlOK(`["inventory"]`)
			}
			return n1qlErr(404, c.code, c.msg)
		})
		sess, err := Open(context.Background(), g.params("p"))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_, err = sess.Sample(context.Background(), "travel-sample", Table{Schema: "inventory", Name: "customer"}, nil, 5)
		if err == nil || KindOf(err) != c.kind || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v (%s)", c.name, err, KindOf(err))
		}
		sess.Close()
	}
}

func TestCouchbaseTLSModesAndRedirects(t *testing.T) {
	okHandler := func(stmt, args string) (int, string) {
		switch {
		case strings.Contains(stmt, "CLUSTER_VERSION"):
			return n1qlOK(`["7.2.4"]`)
		case strings.Contains(stmt, "`scope` IS NOT MISSING"):
			return n1qlOK(`["inventory"]`)
		}
		return n1qlOK(`[]`)
	}
	// require: TLS is mandatory, the certificate is not verified (a self-signed server is accepted); verify: the same server is rejected with a certificate error.
	tlsSrv := newFakeN1QLMode(t, true, "u", "p", okHandler)
	p := tlsSrv.params("p")
	p.TLS = TLSRequire
	sess, err := Open(context.Background(), p)
	if err != nil {
		t.Fatalf("require kipinde TLS sunucusuna bağlanılmalı: %v", err)
	}
	if v, err := sess.Version(context.Background()); err != nil || v != "Couchbase 7.2.4" {
		t.Fatalf("sürüm: %q %v", v, err)
	}
	sess.Close()
	p.TLS = TLSVerify
	if _, err := Open(context.Background(), p); err == nil || KindOf(err) != KindTLS {
		t.Fatalf("verify kipinde kendinden imzalı sertifika TLS hatası olmalı: %v (%s)", err, KindOf(err))
	}
	// verify + the target's CA PEM (here the server's self-signed certificate): it is verified and connected (SEC-02 review).
	p.CAPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.srv.Certificate().Raw}))
	sessV, err := Open(context.Background(), p)
	if err != nil {
		t.Fatalf("verify + CA PEM ile bağlanılmalı: %v", err)
	}
	sessV.Close()
	p.CAPEM = ""
	// prefer + password: does not fall back to plain HTTP (in Basic authentication the password goes in the clear); the password never reaches a server without TLS (SEC-02 R2).
	plain := newFakeN1QL(t, "u", "p", okHandler)
	pp := plain.params("p")
	pp.TLS = TLSPrefer
	if _, err := Open(context.Background(), pp); err == nil || KindOf(err) != KindTLS {
		t.Fatalf("prefer + parola düz sunucuya bağlanmamalı (TLS hatası beklenir): %v (%s)", err, KindOf(err))
	}
	if len(plain.stmts) != 0 {
		t.Fatal("parola düz HTTP ile gönderilmemeli")
	}
	// The same mode connects with TLS on a TLS server (non-default port).
	pt := tlsSrv.params("p")
	pt.TLS = TLSPrefer
	sess2, err := Open(context.Background(), pt)
	if err != nil {
		t.Fatalf("prefer + parola TLS sunucusuna bağlanmalı: %v", err)
	}
	sess2.Close()
	// Redirects are not followed: the credential is not carried to another address, the redirecting server is reported as a configuration error.
	var hit int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit++ }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/query/service", http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	host, portStr, _ := net.SplitHostPort(strings.TrimPrefix(redir.URL, "http://"))
	port, _ := strconv.Atoi(portStr)
	_, err = Open(context.Background(), Params{Engine: Couchbase, Host: host, Port: port, Username: "u", Password: "p", TLS: TLSDisable})
	if err == nil || KindOf(err) != KindConfig || !strings.Contains(err.Error(), "yönlendirme") {
		t.Fatalf("yönlendirme yapılandırma hatası olmalı: %v (%s)", err, KindOf(err))
	}
	if hit != 0 {
		t.Fatal("yönlendirme izlenmemeli (kimlik bilgisi başka adrese gitmemeli)")
	}
}

// A bucket in 7.x that has only the default collection (lab: Couchbase 7.6 CE): system:keyspaces returns no scope/collection row, only the bucket's
// own row. The bucket must still be scanned (as the default collection); if there are named collections they are also listed.
func TestCouchbaseDefaultCollectionOnlyBucket(t *testing.T) {
	f := newFakeN1QL(t, "u", "p", func(stmt, args string) (int, string) {
		switch {
		case strings.Contains(stmt, "CLUSTER_VERSION"):
			return n1qlOK(`["7.6.2-3721-community"]`)
		case strings.Contains(stmt, "`scope` IS NOT MISSING"):
			return n1qlOK(`["musteri"]`)
		case strings.Contains(stmt, "WHERE `bucket` = $1"):
			if args == `["karisik"]` {
				return n1qlOK(`[{"scope":"satis","name":"siparis"}]`)
			}
			return n1qlOK(`[]`)
		case strings.Contains(stmt, "`bucket` IS MISSING"):
			return n1qlOK(`["` + strings.Trim(args, `[]"`) + `"]`)
		case strings.HasPrefix(stmt, "SELECT RAW d FROM `musteri` AS d LIMIT 2"):
			return n1qlOK(`[{"ad":"Ayşe","kart":{"no":"4111111111111111"}},{"ad":"Mehmet"}]`)
		}
		t.Errorf("beklenmeyen ifade: %s", stmt)
		return n1qlErr(400, 3000, "syntax error")
	})
	ctx := context.Background()
	sess, err := Open(ctx, f.params("p"))
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	tabs, err := sess.Tables(ctx, "musteri")
	if err != nil || len(tabs) != 1 || tabs[0].Name != "musteri" || tabs[0].Schema != "" {
		t.Fatalf("varsayılan koleksiyon taranmalı: %+v %v", tabs, err)
	}
	smp, err := sess.Sample(ctx, "musteri", tabs[0], nil, 2)
	if err != nil || len(smp.Rows) != 2 {
		t.Fatalf("örnek: %+v %v", smp, err)
	}
	// Named collection + default collection together.
	tabs, err = sess.Tables(ctx, "karisik")
	if err != nil || len(tabs) != 2 || tabs[0].Name != "karisik" || tabs[1].Schema != "satis" || tabs[1].Name != "siparis" {
		t.Fatalf("karışık kova: %+v %v", tabs, err)
	}
}
