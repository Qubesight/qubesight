// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dirsync

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/directory"
)

func goodInput() Input {
	return Input{Name: "HR", Engine: "postgresql", Host: "10.1.2.3", Port: 5432, Database: "hr", Username: "ro", Password: "s3cretPW!",
		TLSMode: "verify", Query: "SELECT sicil, ad, soyad, eposta, bolum, yonetici_sicil FROM personel"}
}

func TestInputNormalizeAcceptsAndRejects(t *testing.T) {
	in := goodInput()
	if err := in.Normalize(); err != nil || in.ScheduleMode != ScheduleOff || in.ScheduleTime != "03:00" {
		t.Fatalf("%v %+v", err, in)
	}
	bad := map[string]func(*Input){
		"name":          func(i *Input) { i.Name = " " },
		"engine":        func(i *Input) { i.Engine = "mongodb" },
		"host":          func(i *Input) { i.Host = "169.254.169.254" },
		"host2":         func(i *Input) { i.Host = "db:5432" },
		"username":      func(i *Input) { i.Username = "" },
		"tls_mode":      func(i *Input) { i.TLSMode = "maybe" },
		"query":         func(i *Input) { i.Query = "DELETE FROM personel" },
		"query_cte":     func(i *Input) { i.Query = "WITH x AS (INSERT INTO t VALUES (1) RETURNING *) SELECT * FROM x" },
		"query_multi":   func(i *Input) { i.Query = "SELECT 1; SELECT 2" },
		"schedule":      func(i *Input) { i.ScheduleMode = "hourly" },
		"schedule_time": func(i *Input) { i.ScheduleMode = "daily"; i.ScheduleTime = "25:00" },
		"oracle_svc":    func(i *Input) { i.Engine = "oracle"; i.Database = "" },
	}
	for name, mut := range bad {
		in := goodInput()
		mut(&in)
		err := in.Normalize()
		var ve *ValidationError
		if !errors.As(err, &ve) || ve.TR == "" || ve.EN == "" {
			t.Errorf("%s: want bilingual validation error, got %v", name, err)
		}
	}
}

func TestNextDaily(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	if got := NextDaily(at("2026-11-30T02:00:00Z"), "03:30"); !got.Equal(at("2026-11-30T03:30:00Z")) {
		t.Fatal(got)
	}
	if got := NextDaily(at("2026-11-30T03:30:00Z"), "03:30"); !got.Equal(at("2026-12-01T03:30:00Z")) { // exactly that moment: tomorrow
		t.Fatal(got)
	}
	if got := NextDaily(at("2026-12-31T23:59:00Z"), "00:00"); !got.Equal(at("2027-01-01T00:00:00Z")) {
		t.Fatal(got)
	}
}

func TestConnIdentityChange(t *testing.T) {
	cur := Source{Engine: "postgresql", Host: "DB.example.com", Port: 5432, Username: "ro"}
	in := Input{Engine: "postgresql", Host: "db.example.com", Port: 5432, Username: "ro"}
	if connIdentityChanged(cur, in) {
		t.Error("case-only host difference is not a change")
	}
	for _, mut := range []func(*Input){func(i *Input) { i.Host = "evil.example.com" }, func(i *Input) { i.Port = 5433 }, func(i *Input) { i.Username = "other" }, func(i *Input) { i.Engine = "mysql" }} {
		x := in
		mut(&x)
		if !connIdentityChanged(cur, x) {
			t.Errorf("must be a change: %+v", x)
		}
	}
}

func TestFriendlyNeverLeaksPasswordOrConnectionString(t *testing.T) {
	pw := "p@ss/w0rd:#1"
	errs := []error{
		errors.New(`pq: password authentication failed for user "ro" (postgres://ro:` + pw + `@10.1.2.3:5432/hr)`),
		errors.New(`dial tcp 10.1.2.3:5432: connect: connection refused; password=` + pw),
		&dbscan.Error{Kind: dbscan.KindConfig, Msg: "bad setting " + pw},
		errors.New("mysql: Error 1045: Access denied for user 'ro'@'x' (using password: YES) " + pw),
	}
	for _, e := range errs {
		f := Friendly(e, pw)
		all := f.TR + " | " + f.EN
		if strings.Contains(all, pw) || strings.Contains(all, "postgres://ro") || f.TR == "" || f.EN == "" {
			t.Errorf("leak or empty: %q", all)
		}
	}
	if f := Friendly(errors.New("pq: password authentication failed"), "x"); f.Kind != dbscan.KindAuth {
		t.Errorf("kind %s", f.Kind)
	}
	if f := Friendly(context.DeadlineExceeded); f.Kind != dbscan.KindTimeout {
		t.Errorf("kind %s", f.Kind)
	}
	if f := Friendly(dbscan.ErrQueryUnsupported("mongodb")); f.Kind != dbscan.KindUnsupported || !strings.Contains(f.EN, "Not supported") {
		t.Errorf("%+v", f)
	}
}

func TestRedactedHidesConnectionAndQuery(t *testing.T) {
	s := Source{ID: 3, Name: "HR", Host: "h", Port: 1, Database: "d", Username: "u", Query: "SELECT 1", TLSCAPEM: "PEM", Mapping: map[string]string{"mail": "m"}, LastError: "x", LastErrorEN: "y", LastState: StateFailed}
	r := s.Redacted()
	if r.Host != "" || r.Username != "" || r.Query != "" || r.TLSCAPEM != "" || len(r.Mapping) != 0 || r.LastError != "" || r.Name != "HR" || r.LastState != StateFailed {
		t.Fatalf("%+v", r)
	}
}

func newTestService(res dbscan.QueryResult, qerr error, calls *int) *Service {
	return &Service{
		Query: func(ctx context.Context, p dbscan.Params, req dbscan.QueryRequest) (dbscan.QueryResult, error) {
			*calls++
			if !strings.HasPrefix(strings.ToUpper(req.SQL), "SELECT") {
				panic("non-select reached the connector")
			}
			return res, qerr
		},
		Open: func(ctx context.Context, p dbscan.Params) (string, error) { return "PostgreSQL 16", nil },
		ExistingFn: func(ctx context.Context) (map[string]directory.Account, error) {
			return map[string]directory.Account{}, nil
		},
		Now: time.Now,
	}
}

func TestRunPlanGuardRunsAgainAtRunTime(t *testing.T) {
	calls := 0
	s := newTestService(dbscan.QueryResult{}, nil, &calls)
	in := goodInput()
	in.Query = "SELECT 1; DROP TABLE personel" // a record corrupted / manually changed after saving
	if _, err := s.runPlan(context.Background(), 1, in, "pw"); err == nil || calls != 0 {
		t.Fatalf("guard must stop before the connector: err=%v calls=%d", err, calls)
	}
	in.Query = "SELECT x FROM t"
	in.Host = "0.0.0.0" // the egress rule is also applied at run time
	if _, err := s.runPlan(context.Background(), 1, in, "pw"); err == nil || calls != 0 {
		t.Fatalf("egress rule must apply at run: err=%v calls=%d", err, calls)
	}
}

func TestPreviewMapsCountsAndErrors(t *testing.T) {
	calls := 0
	res := dbscan.QueryResult{Columns: []string{"sicil", "ad", "soyad", "eposta", "bolum", "yonetici_sicil"}, Rows: [][]string{
		{"u1042", "Ayşe", "YÄ±lmaz", "ayse@example.com", "Finans", "u0100"},
		{"u0100", "Mehmet", "Kaya", "mehmet@example.com", "Finans", ""},
		{"u0300", "Bozuk", "Posta", "bozuk", "IT", ""},
	}}
	s := newTestService(res, nil, &calls)
	// a draft with a password written: no saved source needed
	p, err := s.Preview(context.Background(), 0, goodInput())
	if err != nil {
		t.Fatal(err)
	}
	c := p.Counts
	if c.Read != 3 || c.Create != 2 || c.Errors != 1 || c.Removed != 0 || len(p.Rows) != 3 || len(p.Errors) != 1 || p.Errors[0].Field != "mail" {
		t.Fatalf("%+v rows=%d errs=%+v", c, len(p.Rows), p.Errors)
	}
	if p.Mapping["employee_no"] != "sicil" || p.Rows[0].Account.ManagerMail != "mehmet@example.com" {
		t.Fatalf("%v %+v", p.Mapping, p.Rows[0].Account)
	}
	// mapping invalid column
	in := goodInput()
	in.Mapping = map[string]string{"mail": "yok"}
	if _, err := s.Preview(context.Background(), 0, in); err == nil {
		t.Fatal("bad mapping must fail")
	}
	// no password + no saved source
	in = goodInput()
	in.Password = ""
	if _, err := s.Preview(context.Background(), 0, in); err == nil {
		t.Fatal("password required for an unsaved draft")
	}
}

func TestPreviewCapsRowLists(t *testing.T) {
	calls := 0
	var rows [][]string
	for i := 0; i < 100; i++ {
		rows = append(rows, []string{"u" + string(rune('A'+i%26)) + string(rune('a'+i/26)), "N", "S", "bad", "D", ""})
	}
	s := newTestService(dbscan.QueryResult{Columns: []string{"sicil", "ad", "soyad", "eposta", "bolum", "yonetici"}, Rows: rows}, nil, &calls)
	p, err := s.Preview(context.Background(), 0, goodInput())
	if err != nil || len(p.Rows) != PreviewRows || len(p.Errors) != PreviewErrors || p.Counts.Errors != 100 {
		t.Fatalf("%v rows=%d errs=%d %+v", err, len(p.Rows), len(p.Errors), p.Counts)
	}
}

func TestPreviewConnectorErrorIsFriendlyAndRedacted(t *testing.T) {
	calls := 0
	s := newTestService(dbscan.QueryResult{}, errors.New("pq: password authentication failed for user ro; s3cretPW!"), &calls)
	_, err := s.Preview(context.Background(), 0, goodInput())
	var se *SyncError
	if !errors.As(err, &se) || se.Kind != dbscan.KindAuth || strings.Contains(se.TR+se.EN, "s3cretPW!") {
		t.Fatalf("%v", err)
	}
}

func TestTestConnection(t *testing.T) {
	calls := 0
	s := newTestService(dbscan.QueryResult{}, nil, &calls)
	r, err := s.Test(context.Background(), 0, goodInput())
	if err != nil || !r.OK || r.Version != "PostgreSQL 16" {
		t.Fatalf("%v %+v", err, r)
	}
	if calls != 0 {
		t.Error("connection test must not run the query")
	}
	in := goodInput()
	in.Engine = "mongodb"
	if _, err := s.Test(context.Background(), 0, in); err == nil {
		t.Error("unsupported engine must fail")
	}
}

func jsonOf(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// The run time limit stays under the HTTP response time (10 min); the lease (20 min) is longer than it.
func TestRunTimeoutBelowHTTPWriteTimeout(t *testing.T) {
	if RunTimeout >= 10*time.Minute {
		t.Fatalf("RunTimeout %v must stay under the 10 minute HTTP write timeout", RunTimeout)
	}
	if RunTimeout >= 20*time.Minute {
		t.Fatal("the lease must outlive the run")
	}
}

// 2.0.124: a network error is shown to the user without the server address/port, with a classified bilingual message.
func TestFriendlyNetworkErrorHidesHostAndPort(t *testing.T) {
	e := Friendly(errors.New("dial tcp 10.1.2.3:5432: connect: connection refused"))
	if e.Kind != dbscan.KindNetwork {
		t.Fatalf("sınıf: %s", e.Kind)
	}
	for _, m := range []string{e.TR, e.EN} {
		if strings.Contains(m, "10.1.2.3") || strings.Contains(m, "5432") || strings.Contains(m, "dial tcp") {
			t.Fatalf("ham ağ ayrıntısı sızdı: %q", m)
		}
	}
	if e.TR == "" || e.EN == "" || e.TR == e.EN {
		t.Fatalf("iki dilli ileti: %+v", e)
	}
}
