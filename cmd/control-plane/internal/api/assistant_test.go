// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// fakeLLM imitates llama.cpp's /v1/chat/completions endpoint: returns the ready plan according to the last user message, checks the key
// and records that the request carries the JSON schema constraint.
type fakeLLM struct {
	mu        sync.Mutex
	key       string
	plans     map[string]assistantPlan
	lastBody  map[string]any
	unauthCnt int
	sleeping  *bool // nil: no /props (old version/remote server); otherwise is_sleeping
}

func (f *fakeLLM) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.key != "" && r.Header.Get("Authorization") != "Bearer "+f.key {
			f.mu.Lock()
			f.unauthCnt++
			f.mu.Unlock()
			http.Error(w, `{"error":"Invalid API Key"}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/props" {
			f.mu.Lock()
			sl := f.sleeping
			f.mu.Unlock()
			if sl == nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"is_sleeping": *sl})
			return
		}
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"/models/gemma-3-4b-it-Q4_K_M.gguf"}]}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.lastBody = body
		f.mu.Unlock()
		msgs := body["messages"].([]any)
		q := msgs[len(msgs)-1].(map[string]any)["content"].(string)
		p, ok := f.plans[q]
		if !ok {
			http.Error(w, "unexpected question "+q, http.StatusBadRequest)
			return
		}
		content, _ := json.Marshal(p)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": string(content)}}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func emptyPlan() assistantPlan {
	return assistantPlan{Users: []string{}, Databases: []string{}, Objects: []string{}, Servers: []string{}, Clients: []string{}, Engines: []string{},
		Operations: []string{}, SQLContains: []string{}, Answer: "list"}
}

func TestAssistantAskDropDatabase(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	day := 24 * time.Hour
	insertEvents(t, conn, []testEvent{
		{user: `CORP\AHMET`, verb: "DROP", sql: "DROP   DATABASE satis_test", db: "master", tsAgo: 3 * day, receivedNow: true},
		{user: `CORP\AHMET`, verb: "DROP", sql: "drop database eski_db", db: "master", tsAgo: day, receivedNow: true},
		{user: `CORP\AHMET`, verb: "DROP", sql: "DROP TABLE gecici", db: "satis", tsAgo: day, receivedNow: true},
		{user: "MEHMET", verb: "DROP", sql: "DROP DATABASE baska", db: "master", tsAgo: day, receivedNow: true},
		{user: `CORP\AHMET`, verb: "SELECT", sql: "SELECT 1", db: "satis", tsAgo: day, receivedNow: true},
		// Guardium's own audit record (coming from the archive): not counted in Q&A.
		{reqType: "GUARDIUM_ACTIVITY", user: `CORP\AHMET`, verb: "", sql: "drop database cli_kaydi", db: "", tsAgo: day, receivedNow: true},
	})
	when := emptyPlan()
	when.Users, when.SQLContains, when.Answer = []string{"ahmet"}, []string{"DROP DATABASE"}, "when"
	count := emptyPlan()
	count.Users, count.Operations, count.Answer = []string{"ahmet"}, []string{"drop"}, "count"
	nobody := emptyPlan()
	nobody.Users, nobody.Answer = []string{"ahmett"}, "list"
	llm := &fakeLLM{plans: map[string]assistantPlan{
		"ahmet ne zaman drop database yapmış?": when,
		"ahmet kaç drop yaptı":                 count,
		"ahmett ne yaptı":                      nobody,
		// even if the model skips the grouping the "most" rule builds it
		"en çok aktivite oluşturan kullanıcı kim?": emptyPlan(),
	}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})

	res, err := s.ask(ctx, "ahmet ne zaman drop database yapmış?", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	// "ahmet" matches the real user (CORP\AHMET); DROP DATABASE is two events (despite whitespace and case differences), DROP TABLE and
	// another user's DROP DATABASE are not counted.
	if res.Total != 2 || len(res.Plan.Unknown) != 0 {
		t.Fatalf("toplam %d, bilinmeyen %+v, süzgeçler %+v", res.Total, res.Plan.Unknown, res.Plan.Filters)
	}
	if !strings.Contains(res.Answer.TR, "2 olay") || !strings.Contains(res.Answer.TR, `CORP\AHMET`) || !strings.Contains(res.Answer.EN, "2 events") {
		t.Fatalf("cevap: %+v", res.Answer)
	}
	if res.Intent != "when" || res.First == nil || !strings.Contains(strings.ToUpper(res.First.SQL), "SATIS_TEST") {
		t.Fatalf("ilk olay: %+v (niyet %s)", res.First, res.Intent)
	}
	llm.mu.Lock()
	rf, _ := llm.lastBody["response_format"].(map[string]any)
	llm.mu.Unlock()
	if rf["type"] != "json_schema" {
		t.Fatalf("istek JSON şeması kısıtı taşımıyor: %v", rf)
	}

	res, err = s.ask(ctx, "ahmet kaç drop yaptı", map[string]bool{}, 50)
	if err != nil || res.Total != 3 || !strings.HasPrefix(res.Answer.TR, "Toplam 3 olay") {
		t.Fatalf("sayım: %d %+v (%v)", res.Total, res.Answer, err)
	}
	// A filter can be removed: without the operation type filter all of ahmet's events.
	res, err = s.ask(ctx, "ahmet kaç drop yaptı", map[string]bool{"op": true}, 50)
	if err != nil || res.Total != 4 {
		t.Fatalf("süzgeç kaldırma: %d (%v)", res.Total, err)
	}

	// A "most" question without filters (scanned if there is no summary): grouped by user. 2.0.98: no "all time" - the default last 1 year window is added to a question
	// without time (previously no time was added; the expectation encoded that unlimited behaviour).
	res, err = s.ask(ctx, "en çok aktivite oluşturan kullanıcı kim?", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res.GroupBy != "user" || len(res.ByGroup) != 2 || res.ByGroup[0].Key != `CORP\AHMET` || res.ByGroup[0].Count != 4 || res.ByGroup[1].Count != 1 ||
		!hasDefaultWindow(res.Plan) || !strings.Contains(res.Answer.TR, `En çok olay üreten kullanıcılar: CORP\AHMET (4)`) {
		t.Fatalf("en çok: %s %+v uyarı=%v cevap=%+v", res.GroupBy, res.ByGroup, res.Warning, res.Answer)
	}

	res, err = s.ask(ctx, "ahmett ne yaptı", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 0 || len(res.Plan.Unknown) != 1 || !containsStr(res.Plan.Unknown[0].Suggestions, `CORP\AHMET`) || !strings.Contains(res.Answer.TR, "bulunamadı") {
		t.Fatalf("bilinmeyen kullanıcı: %+v / %+v", res.Plan.Unknown, res.Answer)
	}
}

func TestAssistantUnavailableAndKeySync(t *testing.T) {
	gm, _ := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	dir := t.TempDir()
	t.Setenv("QUBESIGHT_MODELS_DIR", dir)
	t.Setenv("QUBESIGHT_ASSISTANT_URL", "http://127.0.0.1:1")
	s := NewAssistantService(&Assurance{GM: gm})
	if _, err := s.ask(ctx, "x ne yaptı", nil, 10); err == nil || !strings.Contains(err.Error(), "asistan sunucusuna ulaşılamadı") {
		t.Fatalf("erişilemeyen sunucu: %v", err)
	}
	// Key: if not in PostgreSQL it is generated, written to the file and (encrypted) to PostgreSQL.
	if err := s.ensureKey(ctx); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, assistantKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(b))
	var enc string
	if err := pg.QueryRow(`SELECT api_key FROM assistant_settings WHERE id = 0`).Scan(&enc); err != nil || enc == "" || strings.Contains(enc, key) {
		t.Fatalf("anahtar PostgreSQL'e şifreli yazılmalı (%v)", err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, assistantKeyFile)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("anahtar dosyası izinleri %v", fi.Mode().Perm())
	}
	// If another node's (same cluster) file differs it is made equal to the key in the cluster.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, assistantKeyFile), []byte("eski\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUBESIGHT_MODELS_DIR", other)
	s2 := NewAssistantService(&Assurance{GM: gm})
	if err := s2.ensureKey(ctx); err != nil {
		t.Fatal(err)
	}
	if b2, _ := os.ReadFile(filepath.Join(other, assistantKeyFile)); strings.TrimSpace(string(b2)) != key {
		t.Fatalf("ikinci düğümün anahtarı eşitlenmedi")
	}
	// It requires the key: the server rejects a request without a key, the service goes with the key in the cluster.
	llm := &fakeLLM{key: key, plans: map[string]assistantPlan{}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	s3 := NewAssistantService(&Assurance{GM: gm})
	st := s3.status(ctx)
	if !st.Reachable || st.Model != "gemma-3-4b-it-Q4_K_M.gguf" || !st.KeySet || st.URLSource != "env" || llm.unauthCnt != 0 {
		t.Fatalf("durum: %+v (yetkisiz istek %d)", st, llm.unauthCnt)
	}
}

func TestCleanPlanNamesAndEngineClash(t *testing.T) {
	for in, want := range map[string]string{
		"ahmet'in": "ahmet", "ahmet kullanıcısının": "ahmet", "POSTGRES kullanıcısı": "POSTGRES", "maas tablosunu": "maas",
		"maas tablosunu okuyan kullanıcılar": "", "kullanıcılar": "", "TABLE": "", `CORP\AHMET`: `CORP\AHMET`, "POSTGRES (SUPER USER)": "POSTGRES (SUPER USER)",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q, beklenen %q", in, got, want)
		}
	}
	loc := time.UTC
	p := emptyPlan()
	p.Users, p.Engines = []string{"POSTGRES kullanıcısı"}, []string{"POSTGRESQL"}
	plan := resolvePlan(p, askVocab{Users: []string{"POSTGRES"}}, loc)
	for _, f := range plan.Filters {
		if f.Key == "engine" {
			t.Fatalf("kullanıcı adıyla çakışan motor süzgeci eklendi: %+v", f)
		}
		if f.Key == "user" && f.Value != "POSTGRES" {
			t.Fatalf("kullanıcı: %q", f.Value)
		}
	}
	p = emptyPlan()
	p.Engines = []string{"ORACLE"}
	if plan := resolvePlan(p, askVocab{}, loc); len(plan.Filters) != 1 || plan.Filters[0].Key != "engine" {
		t.Fatalf("yalnız motor sorusu: %+v", plan.Filters)
	}
}

func TestResolvePlanTimeAndOps(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Istanbul")
	v := askVocab{Users: []string{"ALEXADMIN", `CORP\ALEX`}, Databases: []string{"SATIS"}, Objects: []string{"dbo.maas"}}
	p := emptyPlan()
	p.Users, p.Databases, p.Objects, p.Operations = []string{"alexadmin"}, []string{"satış"}, []string{"maas", "gizli_tablo"}, []string{"dml"}
	p.From, p.To = "2024-01-01", "2024-12-31" // an end given as a day is inclusive
	plan := resolvePlan(p, v, loc)
	keys := map[string]askFilter{}
	for _, f := range plan.Filters {
		keys[f.Key] = f
	}
	if f, ok := keys["time"]; !ok || !f.from.Equal(time.Date(2024, 1, 1, 0, 0, 0, 0, loc)) || !f.to.Equal(time.Date(2025, 1, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("zaman: %+v", keys["time"])
	}
	if f := keys["user"]; f.Value != "ALEXADMIN" { // when there is an exact match, the containing one is not added (not CORP\ALEX, that wants "alex")
		t.Fatalf("kullanıcı: %q", f.Value)
	}
	if f := keys["database"]; f.Value != "SATIS" {
		t.Fatalf("veritabanı (Türkçe harf katlama): %q", f.Value)
	}
	if f := keys["object"]; f.Value != "dbo.maas" {
		t.Fatalf("nesne: %q", f.Value)
	}
	if f, ok := keys["objtext0"]; !ok || f.Value != "gizli_tablo" {
		t.Fatalf("sözlükte olmayan tablo SQL metninde aranmalı: %+v", keys)
	}
	if f := keys["op"]; !strings.Contains(f.Value, "INSERT") || !strings.Contains(f.Value, "DELETE") || strings.Contains(f.Value, "SELECT") {
		t.Fatalf("işlem türü: %q", f.Value)
	}
}

func TestQuestionTimeRange(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Istanbul")
	now := time.Date(2026, 11, 2, 14, 0, 0, 0, loc)
	cases := []struct{ q, from, to string }{
		{"Mart 2026'da 192.0.2.171 sunucusundaki DDL komutları", "2026-03-01", "2026-03-31"},
		{"POSTGRES kullanıcısı nisan 2026'da hangi tablolara insert yapmış?", "2026-04-01", "2026-04-30"},
		{"Şubat 2024 DML", "2024-02-01", "2024-02-29"},
		{"alexadmin 2024'te ne yapmış?", "2024-01-01", "2024-12-31"},
		{"martta kim tablo sildi", "2026-03-01", "2026-03-31"},
		{"aralıkta kim tablo sildi", "", ""}, // an ambiguous month without a year: left to the model
		{"kasım kullanıcısı ne yapmış", "", ""},
		{"Kasım 2025'te kim giriş yaptı", "2025-11-01", "2025-11-30"},
		{"who may have dropped tables", "", ""},
		{"ROOT kullanıcısının geçen ayki DML'leri", "2026-10-01", "2026-10-31"},
		{"son 7 günde başarısız girişler", "2026-10-27", "2026-11-02"},
		{"dün kim GRANT çalıştırdı", "2026-11-01", "2026-11-01"},
		{"10.02.2026 tarihinde ROOT ne yaptı", "2026-02-10", "2026-02-10"},
		{"2026-02-10 günü ROOT", "2026-02-10", "2026-02-10"},
		{"192.0.2.171 sunucusundaki DDL", "", ""},
		{"10.0.0.5 adresinden gelenler", "", ""},
		{"ahmet ne zaman drop database yapmış?", "", ""},
		// Two explicit dates are a range; a single day written out is that day.
		{"1 ocak 2026 ile 15 şubat 2026 arasında DROP komutları", "2026-01-01", "2026-02-15"},
		{"2026-03-10 ile 2026-03-01 arası ROOT", "2026-03-01", "2026-03-10"},
		{"01.02.2026 - 05.02.2026 başarısız sorgular", "2026-02-01", "2026-02-05"},
		{"15 mart 2026'da kim giriş yaptı", "2026-03-15", "2026-03-15"},
		{"between January 5, 2026 and February 1, 2026", "2026-01-05", "2026-02-01"},
		{"2025 ocak ayında MASTER veritabanında kaç olay var?", "2025-01-01", "2025-01-31"},
		// Relative ranges (2.0.95 lab, MCP: "In the last 24 hours ..." without time counted the whole history). Hours/minutes counted back from the moment, with seconds.
		{"Son 24 saatte en çok sorgu çalıştıran kullanıcı kim?", "2026-11-01 14:00:00", "2026-11-02 14:00:00"},
		{"son 2 saatte başarısız girişler", "2026-11-02 12:00:00", "2026-11-02 14:00:00"},
		{"son bir saatte kim DROP çalıştırdı", "2026-11-02 13:00:00", "2026-11-02 14:00:00"},
		{"son saatte kaç olay var", "2026-11-02 13:00:00", "2026-11-02 14:00:00"},
		{"son yirmi dört saatte DDL", "2026-11-01 14:00:00", "2026-11-02 14:00:00"},
		{"son 30 dakikada ROOT ne yaptı", "2026-11-02 13:30:00", "2026-11-02 14:00:00"},
		{"24 saat içinde gelen başarısız sorgular", "2026-11-01 14:00:00", "2026-11-02 14:00:00"},
		{"geçen 48 saatte DML", "2026-10-31 14:00:00", "2026-11-02 14:00:00"},
		{"Who ran the most queries in the last 24 hours?", "2026-11-01 14:00:00", "2026-11-02 14:00:00"},
		{"failed logins in the past 24h", "2026-11-01 14:00:00", "2026-11-02 14:00:00"},
		{"top users within the last 30 minutes", "2026-11-02 13:30:00", "2026-11-02 14:00:00"},
		{"what happened in the past hour", "2026-11-02 13:00:00", "2026-11-02 14:00:00"},
		{"last hour DROP statements", "2026-11-02 13:00:00", "2026-11-02 14:00:00"},
		{"DDL over the past twenty-four hours", "2026-11-01 14:00:00", "2026-11-02 14:00:00"},
		{"son 2 haftada en çok erişilen tablolar", "2026-10-20", "2026-11-02"},
		{"son bir haftada başarısız girişler", "2026-10-27", "2026-11-02"},
		{"son 3 ayda DDL", "2026-08-03", "2026-11-02"},
		{"son 1 yılda kim tablo sildi", "2025-11-03", "2026-11-02"},
		{"last 7 days failed queries", "2026-10-27", "2026-11-02"},
		{"past 7d top clients", "2026-10-27", "2026-11-02"},
		{"in the past week", "2026-10-27", "2026-11-02"},
		{"last 2 months DDL", "2026-09-03", "2026-11-02"},
		{"dünden beri kim giriş yaptı", "2026-11-01", "2026-11-02"},
		{"since yesterday", "2026-11-01", "2026-11-02"},
		// The previous calendar period meaning is kept; "last" / plural forms without a number are not a range.
		{"last week DDL", "2026-10-26", "2026-11-01"},
		{"last month DDL", "2026-10-01", "2026-10-31"},
		{"en son kim GRANT çalıştırdı", "", ""},
		{"son günlerde neler oldu", "", ""},
		{"son derece önemli tablolar", "", ""},
		{"who was the last admin", "", ""},
		// Explicit times with hours are the instant itself (2.0.96 lab: the ISO range was rounded to the day and started a day earlier in the display time zone).
		// The ends are given with seconds in the display time zone (Europe/Istanbul, +03:00).
		{"2026-10-11T21:00Z – 2026-10-12T21:00Z arasında en çok sorgu çalıştıran kullanıcı", "2026-10-12 00:00:00", "2026-10-13 00:00:00"},
		{"between 2026-10-11T21:00:00+03:00 and 2026-10-12T09:30:00+03:00", "2026-10-11 21:00:00", "2026-10-12 09:30:00"},
		{"2026-10-11T21:00:00.000+0300 ile 2026-10-12T21:00:00.000+0300 arası DDL", "2026-10-11 21:00:00", "2026-10-12 21:00:00"},
		{"2026-10-11 21:00 ile 2026-10-12 21:00 arasında başarısız girişler", "2026-10-11 21:00:00", "2026-10-12 21:00:00"},
		{"from 2026-10-11 18:00 UTC to 2026-10-11 20:00 UTC", "2026-10-11 21:00:00", "2026-10-11 23:00:00"},
		{"11.10.2026 21:00 - 12.10.2026 09:15:30 DROP komutları", "2026-10-11 21:00:00", "2026-10-12 09:15:30"},
		{"2026-10-11T21:00Z ile 2026-10-13 arasında", "2026-10-12 00:00:00", "2026-10-13 23:59:59"},
		{"2026-11-01 10:00'dan beri kim giriş yaptı", "2026-11-01 10:00:00", "2026-11-02 14:00:00"},
		{"since 2026-11-01T07:00:00Z", "2026-11-01 10:00:00", "2026-11-02 14:00:00"},
		// A date without time is a calendar day (in the display time zone, both ends included): the old behaviour.
		{"2026-10-11 ile 2026-10-12 arasında", "2026-10-11", "2026-10-12"},
	}
	for _, c := range cases {
		f, to, ok := questionTimeRange(c.q, now)
		if c.from == "" {
			if ok {
				t.Errorf("%q: zaman beklenmiyordu, %s–%s", c.q, f, to)
			}
			continue
		}
		if !ok || f != c.from || to != c.to {
			t.Errorf("%q: %s–%s (%v), beklenen %s–%s", c.q, f, to, ok, c.from, c.to)
		}
	}
}

// The schema field order is the model's writing order (llama.cpp grammar): the natural order must be kept and the example plans must follow the same order.
func TestAssistantPlanSchemaOrder(t *testing.T) {
	raw := assistantPlanSchema()
	var sch struct {
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &sch); err != nil {
		t.Fatalf("şema geçerli JSON değil: %v", err)
	}
	keysInOrder := func(obj json.RawMessage) []string {
		dec := json.NewDecoder(bytes.NewReader(obj))
		_, _ = dec.Token()
		var keys []string
		for dec.More() {
			tok, _ := dec.Token()
			keys = append(keys, tok.(string))
			var skip json.RawMessage
			_ = dec.Decode(&skip)
		}
		return keys
	}
	order := keysInOrder(sch.Properties)
	if order[0] != "users" || order[len(order)-1] != "answer" || slices.Index(order, "sql_contains") < slices.Index(order, "users") {
		t.Fatalf("şema sırası: %v", order)
	}
	pos := map[string]int{}
	for i, k := range order {
		pos[k] = i
	}
	for _, sh := range assistantShots {
		keys := keysInOrder(json.RawMessage(sh.plan))
		for i := 1; i < len(keys); i++ {
			if pos[keys[i-1]] > pos[keys[i]] {
				t.Fatalf("örnek %q şema sırasında değil: %v", sh.q, keys)
			}
		}
	}
}

func TestQuestionGroupBy(t *testing.T) {
	cases := map[string]string{
		"en çok aktivite oluşturan kullanıcı kim?":     "user",
		"en çok erişilen tablolar hangileri?":          "object",
		"ROOT en fazla hangi veritabanında çalışmış":   "database",
		"which server has the most failed statements?": "server",
		"en çok kullanılan program":                    "program",
		"en çok çalıştırılan komutlar":                 "operation",
		"en çok kim GRANT çalıştırdı":                  "user",
		"ahmet ne zaman drop database yapmış?":         "",
		"en son kim GRANT çalıştırdı?":                 "",
		"en çok drop table yapan kullanıcı":            "user",
		"en çok hangi tablolar drop table ile silindi": "object",
		// What is counted is the noun phrase after "most": at the end in Turkish, at the start in English.
		"192.0.2.171 sunucusunda en çok çalışan kullanıcılar": "user",
		"en çok tabloya erişen kullanıcı":                     "user",
		"MASTER veritabanında en çok erişilen tablolar":       "object",
		"en çok bağlanan istemci IP'leri hangileri?":          "client",
		"top users on server 10.0.0.1":                        "user",
		"who ran the most queries?":                           "user",
		"which tables were accessed most in March 2026?":      "object",
	}
	for q, want := range cases {
		if got, _ := questionGroupBy(q); got != want {
			t.Errorf("%q: %q, beklenen %q", q, got, want)
		}
	}
}

func TestQuestionSQLPhrases(t *testing.T) {
	cases := map[string]string{
		"ROOT kullanıcısı ne zaman drop table yapmış?":    "DROP TABLE",
		"ahmet ne zaman DROP   DATABASE yapmış?":          "DROP DATABASE",
		"en son kim GRANT çalıştırdı?":                    "GRANT",
		"xp_cmdshell çalıştıran oldu mu?":                 "XP_CMDSHELL",
		"ilk kez ne zaman ALTER SERVER ROLE çalıştırıldı": "ALTER SERVER ROLE",
		"alexadmin 2024'te ne yapmış?":                    "",
		"maas tablosunu okuyan kullanıcılar":              "",
		"tabloları kim drop etti":                         "",
	}
	for q, want := range cases {
		got := strings.Join(questionSQLPhrases(q), ",")
		if got != want {
			t.Errorf("%q: %q, beklenen %q", q, got, want)
		}
	}
}

// A question with no time given and with pattern-level filters is answered from the summary: total/first/last without a scan, the list from the last activity day.
func TestAssistantAskFromSummary(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	an := NewAnalysisService(&Assurance{GM: gm})
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	// "last 3 days" is calendar days (today and the previous two): events are placed mid-day, otherwise just after midnight "2 days 1 hour ago"
	// would fall on the third calendar day (the 2.0.42 release test broke like this at 00:18).
	loc, err := time.LoadLocation(defaultDisplayTimeZone)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	at := func(daysBack int, hour int) time.Duration {
		return now.Sub(startOfDayIn(now).AddDate(0, 0, -daysBack).Add(time.Duration(hour) * time.Hour))
	}
	insertEvents(t, conn, []testEvent{
		{user: "ROOT", verb: "DROP", sql: "DROP TABLE eski_kayit", db: "demo", tsAgo: at(40, 12), receivedNow: true},
		{user: "ROOT", verb: "DROP", sql: "drop table gecici_1", db: "demo", tsAgo: at(2, 11), receivedNow: true},
		{user: "ROOT", verb: "DROP", sql: "DROP TABLE gecici_2", db: "demo", tsAgo: at(2, 12), receivedNow: true},
		{user: "ROOT", verb: "SELECT", sql: "SELECT 1", db: "demo", tsAgo: at(1, 12), receivedNow: true},
		{user: "MEHMET", verb: "DROP", sql: "DROP TABLE baska", db: "demo", tsAgo: at(5, 12), receivedNow: true},
		// A procedure definition that has DROP TABLE in its body does not drop a table at that moment: not counted.
		{user: "ROOT", verb: "CREATE PROCEDURE", sql: "CREATE PROCEDURE temizle AS BEGIN DROP TABLE gecici_3 END", db: "demo", tsAgo: at(3, 12), receivedNow: true},
		// The Guardium policy violation record of the same command: not counted a second time (the report does not count it either).
		{reqType: "POLICY_VIOLATION", user: "ROOT", verb: "DROP", sql: "DROP TABLE gecici_2", db: "demo", tsAgo: at(2, 12), receivedNow: true},
	})
	if err := an.ensureBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	rootDrop := emptyPlan()
	rootDrop.Users, rootDrop.SQLContains, rootDrop.Answer = []string{"ROOT"}, []string{"DROP TABLE"}, "when"
	anyDrop := emptyPlan()
	anyDrop.SQLContains, anyDrop.Answer = []string{"DROP TABLE"}, "count"
	rootFirst := emptyPlan()
	rootFirst.Users, rootFirst.SQLContains, rootFirst.Answer = []string{"ROOT"}, []string{"DROP TABLE"}, "first"
	rootOnly := emptyPlan()
	rootOnly.Users, rootOnly.Answer = []string{"ROOT"}, "last"
	timed := emptyPlan()
	timed.Users, timed.SQLContains, timed.Answer = []string{"ROOT"}, []string{"DROP TABLE"}, "list"
	llm := &fakeLLM{plans: map[string]assistantPlan{
		"ROOT kullanıcısı ne zaman drop table yapmış?": rootDrop,
		"kaç kez drop table yapılmış":                  anyDrop,
		"ROOT son 3 günde drop table":                  timed,
		"en çok drop table yapan kullanıcı":            anyDrop,
		"ROOT en son ne zaman aktivite yapmış":         rootOnly,
		"ROOT ilk drop table":                          rootFirst,
		"en çok aktivite oluşturan kullanıcı kim?":     emptyPlan(),
	}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})

	res, err := s.ask(ctx, "ROOT kullanıcısı ne zaman drop table yapmış?", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Summary || res.Total != 3 || res.First == nil || !strings.Contains(res.First.SQL, "eski_kayit") || len(res.Events) != 2 ||
		len(res.ByUser) != 1 || res.ByUser[0].Count != 3 || res.Warning == nil {
		t.Fatalf("özet cevabı: özet=%v toplam=%d ilk=%+v olay=%d kullanıcı=%+v", res.Summary, res.Total, res.First, len(res.Events), res.ByUser)
	}
	if !strings.Contains(res.Answer.TR, "3 olay") {
		t.Fatalf("cevap: %+v", res.Answer)
	}

	res, err = s.ask(ctx, "kaç kez drop table yapılmış", map[string]bool{}, 50)
	if err != nil || !res.Summary || res.Total != 4 || len(res.ByUser) != 2 || res.ByUser[0].Key != "ROOT" || res.ByUser[1].Count != 1 {
		t.Fatalf("kullanıcısız özet: %v toplam=%d kullanıcı=%+v (%v)", res.Summary, res.Total, res.ByUser, err)
	}

	// "most" + a pattern filter by scan (the execution count like the report's count mode); "most" without filters from the last 1 year summary (the default window).
	res, err = s.ask(ctx, "en çok drop table yapan kullanıcı", map[string]bool{}, 50)
	if err != nil || res.Summary || len(res.ByGroup) != 2 || res.ByGroup[0].Key != "ROOT" || res.ByGroup[0].Count != 3 {
		t.Fatalf("en çok + kalıp: %v %+v (%v)", res.Summary, res.ByGroup, err)
	}
	// "Most users" without filters: the rows are not yet in the dashboard summary (just ingested) -> an empty summary does not say "0", the scan gives the same numbers.
	res, err = s.ask(ctx, "en çok aktivite oluşturan kullanıcı kim?", map[string]bool{}, 50)
	if err != nil || res.Summary || !hasDefaultWindow(res.Plan) || len(res.ByGroup) != 2 || res.ByGroup[0].Key != "ROOT" || res.ByGroup[0].Count != 5 || res.Total != 6 {
		t.Fatalf("süzgeçsiz en çok: %v toplam=%d %+v (%v)", res.Summary, res.Total, res.ByGroup, err)
	}

	// User only: from the dashboard summary (dash_facts_hourly); the rows are not in the summary since they were just ingested -> the scan gives the same answer (ROOT's SQL
	// events: 3 DROP TABLE + 1 CREATE PROCEDURE + 1 SELECT), the last event is in the list.
	res, err = s.ask(ctx, "ROOT en son ne zaman aktivite yapmış", map[string]bool{}, 50)
	if err != nil || res.Total != 5 || len(res.Events) == 0 || !strings.Contains(res.Events[0].SQL, "SELECT 1") || !strings.HasPrefix(res.Answer.TR, "En son") {
		t.Fatalf("yalnız kullanıcı: özet=%v toplam=%d olay=%d ilk=%v cevap=%+v (%v)", res.Summary, res.Total, len(res.Events), res.First, res.Answer, err)
	}
	// The "first" question reads only the first activity day: the list is that day's events.
	res, err = s.ask(ctx, "ROOT ilk drop table", map[string]bool{}, 50)
	if err != nil || !res.Summary || len(res.Events) != 1 || !strings.Contains(res.Events[0].SQL, "eski_kayit") || res.First == nil || !strings.HasPrefix(res.Answer.TR, "İlk kez") {
		t.Fatalf("ilk: olay=%+v ilk=%v cevap=%+v (%v)", res.Events, res.First, res.Answer, err)
	}

	// A question with a time filter is scanned (the summary does not know the count in the time range).
	res, err = s.ask(ctx, "ROOT son 3 günde drop table", map[string]bool{}, 50)
	if err != nil || res.Summary || res.Total != 2 {
		t.Fatalf("zamanlı soru: özet=%v toplam=%d (%v)", res.Summary, res.Total, err)
	}
}

func TestApplyQuestionHints(t *testing.T) {
	cases := []struct {
		q      string
		failed bool
		answer string
	}{
		{"2026'da kaç tane başarısız sorgu var?", true, "count"},
		{"dün hata veren sorgular kaç tane?", true, "count"},
		{"en son kim GRANT çalıştırdı?", false, "last"},
		{"ilk kez ne zaman ALTER SERVER ROLE çalıştırıldı?", false, "first"},
		{"son 7 günde ROOT ne yaptı", false, "count"},
		{"ahmet ne zaman drop database yapmış?", false, "count"},
	}
	for _, c := range cases {
		p := assistantPlan{Answer: "count"}
		applyQuestionHints(&p, c.q)
		if p.FailedOnly != c.failed || p.Answer != c.answer {
			t.Errorf("%q: failed=%v answer=%s", c.q, p.FailedOnly, p.Answer)
		}
	}
	// Word boundary and ASCII form in the filter
	raw := assistantPlan{SQLContains: []string{"GRANT"}, Objects: []string{"maaş"}, Answer: "list"}
	plan := resolvePlan(raw, askVocab{}, time.UTC)
	var sqlArg, objCond string
	for _, f := range plan.Filters {
		if f.Kind == "sql" {
			for _, a := range f.args {
				if x, ok := a.(string); ok && strings.HasPrefix(x, "(?i)") {
					sqlArg = x
				}
			}
		}
		if f.Kind == "object" {
			objCond = f.cond
		}
	}
	if sqlArg != `(?i)\bGRANT\b` || !strings.Contains(objCond, " OR ") {
		t.Fatalf("sql=%q nesne=%q", sqlArg, objCond)
	}
}

// hasDefaultWindow: the plan's only time filter is the default "last 1 year" window (at most 1 year, from a UTC day start).
func hasDefaultWindow(p askPlan) bool {
	n, ok := 0, false
	for _, f := range p.Filters {
		if f.Key == "time" {
			n++
			span := f.to.Sub(f.from)
			ok = f.auto && span <= askDefaultWindow && span > askDefaultWindow-24*time.Hour && f.from.Equal(f.from.UTC().Truncate(24*time.Hour))
		}
	}
	return n == 1 && ok
}

func hasTimeFilter(p askPlan) bool {
	for _, f := range p.Filters {
		if f.Key == "time" {
			return true
		}
	}
	return false
}

func TestSQLToOps(t *testing.T) {
	p := assistantPlan{SQLContains: []string{"GRANT", "DROP TABLE", "insert", "XP_CMDSHELL"}, Operations: []string{"insert"}}
	sqlToOps(&p)
	if strings.Join(p.SQLContains, ",") != "DROP TABLE,XP_CMDSHELL" || strings.Join(p.Operations, ",") != "insert,grant" {
		t.Fatalf("sql=%v op=%v", p.SQLContains, p.Operations)
	}
}

func TestAskReportNamesExist(t *testing.T) {
	names := map[string]bool{}
	for _, r := range defaultAuditReportTemplates() {
		names[r.Name] = true
	}
	for _, n := range []string{askRepAllSQL, askRepSelect, askRepDML, askRepDDL, askRepDCL, askRepExec, askRepFailed, askRepViolations, askRepUserSum} {
		if !names[n] {
			t.Errorf("rapor katalogda yok: %q", n)
		}
	}
	for _, n := range askClassReport {
		if !names[n] {
			t.Errorf("sınıf raporu katalogda yok: %q", n)
		}
	}
}

func TestAskReportFor(t *testing.T) {
	params := func(r *AskReport) map[string]string {
		m := map[string]string{}
		for _, p := range r.Params {
			m[p.Key] = p.Value
		}
		return m
	}
	from, to := time.Date(2024, 9, 9, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 11, 0, 0, 0, 0, time.UTC)
	// ROOT + DROP TABLE -> the DDL report (the command's class); the template's filters + user + the SQL statement.
	raw := assistantPlan{Users: []string{"ROOT"}, SQLContains: []string{"DROP TABLE"}, Answer: "when"}
	r := askReportFor(resolvePlan(raw, askVocab{Users: []string{"ROOT"}}, time.UTC), nil, "", from, to)
	m := params(r)
	if r.Name != askRepDDL || m["command_class"] != "=DDL" || m["verb"] != `~(?i)^(DROP)\b` || m["db_user"] != "=ROOT" || m["sql_query"] != `~(?i)\bDROP\s+TABLE\b` || m["request_type"] != "~^(DB_SQL|DB_ACCESS)$" || !r.From.Equal(from) {
		t.Fatalf("ROOT drop table: %s %v", r.Name, m)
	}
	// GRANT -> the DCL report + verb filter (part of the class).
	r = askReportFor(resolvePlan(assistantPlan{Operations: []string{"grant"}, Answer: "last"}, askVocab{}, time.UTC), nil, "", from, to)
	m = params(r)
	if r.Name != askRepDCL || m["command_class"] != "=DCL" || m["verb"] != `~(?i)^(GRANT)\b` {
		t.Fatalf("grant: %s %v", r.Name, m)
	}
	// The whole DML class -> no verb filter.
	r = askReportFor(resolvePlan(assistantPlan{Operations: []string{"dml"}, Answer: "list"}, askVocab{}, time.UTC), nil, "", from, to)
	if m = params(r); r.Name != askRepDML || m["verb"] != "" {
		t.Fatalf("dml: %s %v", r.Name, m)
	}
	// Failed + server IP + a name with Turkish letters in the SQL (two forms).
	raw = assistantPlan{FailedOnly: true, Servers: []string{"192.0.2.171"}, Objects: []string{"maaş"}, Answer: "count"}
	r = askReportFor(resolvePlan(raw, askVocab{}, time.UTC), nil, "", from, to)
	m = params(r)
	if r.Name != askRepFailed || m["server_ip"] != "=192.0.2.171" || m["sql_query"] != "~(?i)(maaş|maas)" || m["succeeded"] == "" {
		t.Fatalf("başarısız: %s %v", r.Name, m)
	}
	// A removed filter is not carried to the report; "most users" without filters -> all SQL, count mode by user.
	raw = assistantPlan{Users: []string{"ROOT"}, Answer: "top", GroupBy: "user"}
	r = askReportFor(resolvePlan(raw, askVocab{Users: []string{"ROOT"}}, time.UTC), map[string]bool{"user": true}, "user", from, to)
	if m = params(r); r.Name != askRepAllSQL || r.GroupBy != "user" || m["db_user"] != "" {
		t.Fatalf("en çok: %s %v", r.Name, m)
	}
	// Even in a template without filters the parameter list goes as an empty array (not null: the UI used to crash).
	if b, _ := json.Marshal(r); strings.Contains(string(b), `"params":null`) || !strings.Contains(string(b), `"params":[`) {
		t.Fatalf("params null gitmemeli: %s", b)
	}
	// Policy violation takes priority; two classes -> the command_class regular expression.
	raw = assistantPlan{ViolationsOnly: true, Operations: []string{"select", "ddl"}, Answer: "list"}
	r = askReportFor(resolvePlan(raw, askVocab{}, time.UTC), nil, "", from, to)
	if m = params(r); r.Name != askRepViolations || m["command_class"] != "~^(DDL|SELECT)$" || m["request_type"] != "=POLICY_VIOLATION" {
		t.Fatalf("ihlal: %s %v", r.Name, m)
	}
}

// "Most accessed tables" from the dashboard summary (dash_object_access): the default last 1 year (2.0.98; previously the whole history), rows older than 1 year
// are not counted; the user filter is also applied.
func TestAssistantTopObjectsFromRollup(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:00:00", user: "ALI", verb: "SELECT", sql: "SELECT * FROM maas", objects: "maas", db: "ik"},
		{ts: "2026-10-01 10:01:00", user: "ALI", verb: "SELECT", sql: "SELECT * FROM maas", objects: "maas", db: "ik"},
		{ts: "2026-10-02 10:00:00", user: "VELI", verb: "SELECT", sql: "SELECT * FROM personel", objects: "personel", db: "ik"},
		{ts: "2026-10-02 10:01:00", user: "VELI", verb: "SELECT", sql: "SELECT * FROM personel", objects: "personel", db: "ik"},
		{ts: "2026-10-02 10:02:00", user: "VELI", verb: "SELECT", sql: "SELECT * FROM personel", objects: "personel", db: "ik"},
	})
	// Older than 1 year: it would be the most accessed, it must stay outside the window.
	old := time.Now().UTC().AddDate(0, 0, -400).Format("2006-01-02 15:04:05")
	var olds []testEvent
	for i := 0; i < 6; i++ {
		olds = append(olds, testEvent{ts: old, user: "ALI", verb: "SELECT", sql: "SELECT * FROM eski_arsiv", objects: "eski_arsiv", db: "ik"})
	}
	insertEvents(t, conn, olds)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	ali := emptyPlan()
	ali.Users = []string{"ALI"}
	llm := &fakeLLM{plans: map[string]assistantPlan{
		"en çok erişilen tablolar hangileri?": emptyPlan(),
		"ALI en çok hangi tablolara erişmiş":  ali,
	}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	res, err := s.ask(ctx, "en çok erişilen tablolar hangileri?", map[string]bool{}, 25)
	if err != nil || !res.Summary || res.GroupBy != "object" || !hasDefaultWindow(res.Plan) || len(res.ByGroup) != 2 || res.ByGroup[0].Key != "personel" || res.ByGroup[0].Count != 3 {
		t.Fatalf("en çok tablo: özet=%v grup=%s %+v (%v)", res.Summary, res.GroupBy, res.ByGroup, err)
	}
	res, err = s.ask(ctx, "ALI en çok hangi tablolara erişmiş", map[string]bool{}, 25)
	if err != nil || !res.Summary || len(res.ByGroup) != 1 || res.ByGroup[0].Key != "maas" || res.ByGroup[0].Count != 2 {
		t.Fatalf("ALI en çok tablo: özet=%v %+v (%v)", res.Summary, res.ByGroup, err)
	}
}

func TestResolvePlanUserNamedAsObject(t *testing.T) {
	v := askVocab{Users: []string{"ROOT", "POSTGRES (SUPER USER)"}, Objects: []string{"maas", "root_config"}}
	// Not in the tables, in the users: it becomes a user filter.
	plan := resolvePlan(assistantPlan{Objects: []string{"ROOT"}, GroupBy: "object", Answer: "top"}, v, time.UTC)
	if len(plan.Filters) != 1 || plan.Filters[0].Key != "user" {
		t.Fatalf("ROOT kullanıcı olmalı: %+v", plan.Filters)
	}
	// If it is in the table the table stays; if the user was already given it is not touched.
	plan = resolvePlan(assistantPlan{Objects: []string{"maas"}, Answer: "list"}, v, time.UTC)
	if len(plan.Filters) != 1 || plan.Filters[0].Kind != "object" {
		t.Fatalf("maas tablo kalmalı: %+v", plan.Filters)
	}
	// A user name taken for a server becomes a user; a known server name and IP stay a server.
	v.Servers, v.Hosts = []string{"192.0.2.171"}, []string{"dbsrv01"}
	plan = resolvePlan(assistantPlan{Servers: []string{"ROOT"}, Answer: "count"}, v, time.UTC)
	if len(plan.Filters) != 1 || plan.Filters[0].Key != "user" {
		t.Fatalf("ROOT kullanıcı olmalı: %+v", plan.Filters)
	}
	plan = resolvePlan(assistantPlan{Servers: []string{"192.0.2.171", "dbsrv01"}, Answer: "count"}, v, time.UTC)
	if len(plan.Filters) != 1 || plan.Filters[0].Key != "server" {
		t.Fatalf("sunucular kalmalı: %+v", plan.Filters)
	}
	// Not in the tables, in the databases: it becomes a database filter.
	v.Databases = []string{"MASTER"}
	plan = resolvePlan(assistantPlan{Objects: []string{"master"}, Answer: "count"}, v, time.UTC)
	if len(plan.Filters) != 1 || plan.Filters[0].Key != "database" {
		t.Fatalf("MASTER veritabanı olmalı: %+v", plan.Filters)
	}
	// A name given as a user is not searched again as an object.
	plan = resolvePlan(assistantPlan{Users: []string{"ROOT"}, Objects: []string{"root"}, GroupBy: "object", Answer: "top"}, v, time.UTC)
	if len(plan.Filters) != 1 || plan.Filters[0].Key != "user" {
		t.Fatalf("ROOT yalnız kullanıcı: %+v", plan.Filters)
	}
	plan = resolvePlan(assistantPlan{Users: []string{"POSTGRES"}, Objects: []string{"ROOT"}, Answer: "list"}, v, time.UTC)
	if len(plan.Filters) != 2 {
		t.Fatalf("kullanıcı verilmişse nesne taşınmaz: %+v", plan.Filters)
	}
}

// The prompt cache is warmed once a day: the second call does not send a request again on the same day; if the assistant went to sleep (the cache was emptied) it is warmed again.
func TestAssistantWarmPromptOncePerDay(t *testing.T) {
	gm, _ := testGM(t)
	warm := emptyPlan()
	warm.Answer = "count"
	llm := &fakeLLM{plans: map[string]assistantPlan{assistantWarmQuestion: warm}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	ctx := context.Background()
	s.warmPrompt(ctx)
	llm.mu.Lock()
	first := llm.lastBody != nil
	llm.lastBody = nil
	llm.mu.Unlock()
	s.warmPrompt(ctx)
	llm.mu.Lock()
	second := llm.lastBody != nil
	llm.mu.Unlock()
	if !first || second || s.warmDay == "" {
		t.Fatalf("ısıtma: ilk=%v ikinci=%v gün=%q", first, second, s.warmDay)
	}
	sent := func() bool {
		s.warmPrompt(ctx)
		llm.mu.Lock()
		defer llm.mu.Unlock()
		got := llm.lastBody != nil
		llm.lastBody = nil
		return got
	}
	// The assistant is awake (/props is_sleeping=false): not warmed again on the same day.
	awake, asleep := false, true
	llm.mu.Lock()
	llm.sleeping = &awake
	llm.mu.Unlock()
	if sent() {
		t.Fatal("uyanık asistan aynı gün yeniden ısıtıldı")
	}
	if st := s.status(ctx); !st.Reachable || st.Sleeping {
		t.Fatalf("durum uyanık olmalı: %+v", st)
	}
	// It was idle and went to sleep (the model and prompt cache were dropped from memory): warmed again when the tab opens.
	llm.mu.Lock()
	llm.sleeping = &asleep
	llm.mu.Unlock()
	if st := s.status(ctx); !st.Sleeping {
		t.Fatalf("durum uykuda olmalı: %+v", st)
	}
	if !sent() {
		t.Fatal("uyuyan asistan ısıtılmadı")
	}
}

func TestApplyQuestionHintsOperations(t *testing.T) {
	cases := map[string][]string{
		"ROOT kullanıcısının geçen ayki DML'leri":    {"dml"},
		"maas tablosunu okuyan kullanıcılar":         {"select"},
		"DDL komutları":                              {"ddl"},
		"ahmet ne zaman drop database yapmış?":       nil,
		"kim okudu personel tablosunu":               {"select"},
		"salary tablosuna yapılan UPDATE'ler":        {"update"},
		"mongodb'de 2026'da yapılan silme işlemleri": {"delete"},
		"hangi tablolara insert yapmış":              {"insert"},
		"en çok DELETE yapan kullanıcılar":           {"delete"},
		"xp_cmdshell çalıştıran oldu mu?":            {"exec"},
	}
	for q, want := range cases {
		p := assistantPlan{}
		applyQuestionHints(&p, q)
		if strings.Join(p.Operations, ",") != strings.Join(want, ",") {
			t.Errorf("%q: %v, beklenen %v", q, p.Operations, want)
		}
	} // A DDL verb on its own is an operation type; "drop table" stays as an SQL command.
	for q, want := range map[string]string{"1 ocak 2026 ile 15 şubat 2026 arasında DROP komutları": "drop", "ROOT ne zaman drop table yapmış": "", "create event session komutları": "create"} {
		p := assistantPlan{}
		applyQuestionHints(&p, q)
		if strings.Join(p.Operations, ",") != want {
			t.Errorf("%q: %v, beklenen %q", q, p.Operations, want)
		}
	}
	// Failed/violation only if the question says so; when both are asked, violation stays.
	p0 := assistantPlan{FailedOnly: true, ViolationsOnly: true}
	applyQuestionHints(&p0, "1 ocak 2026 ile 15 şubat 2026 arasında DROP komutları")
	if p0.FailedOnly || p0.ViolationsOnly {
		t.Fatalf("soruda yazmayan durum süzgeci kalmamalı: %+v", p0)
	}
	p0 = assistantPlan{FailedOnly: true}
	applyQuestionHints(&p0, "başarısız politika ihlalleri")
	if p0.FailedOnly || !p0.ViolationsOnly {
		t.Fatalf("ihlal kalır, başarısız düşer: %+v", p0)
	}
	// The model gave "dml", the question says only UPDATE: the filter is UPDATE.
	p := assistantPlan{Operations: []string{"dml"}}
	applyQuestionHints(&p, "salary tablosuna yapılan UPDATE'ler")
	if strings.Join(p.Operations, ",") != "update" {
		t.Fatalf("dml düşmeli: %v", p.Operations)
	}
}

// The server/client filter searches only the given form: when only an IP is given the host name condition is not added (until 2.0.52
// the filter on an empty server_hostname also took all rows with an empty name; the answer 863, the report 858).
func TestHostFilterMatchesOnlyGivenForm(t *testing.T) {
	plan := resolvePlan(assistantPlan{Servers: []string{"192.0.2.171"}, Clients: []string{"App01"}, Answer: "list"}, askVocab{}, time.UTC)
	got := map[string]string{}
	for _, f := range plan.Filters {
		got[f.Key] = f.cond
		for _, a := range f.args {
			if l, ok := a.([]string); ok && len(l) == 1 && l[0] == "" {
				t.Fatalf("%s: boş değer aranmamalı: %+v", f.Key, f.args)
			}
		}
	}
	if got["server"] != "server_ip IN ?" || got["client"] != "lower(client_hostname) IN ?" {
		t.Fatalf("koşullar: %v", got)
	}
}

// The engine filter is only the engine named in the question (the model can add one on its own).
func TestQuestionEngines(t *testing.T) {
	if got := questionEngines([]string{"SQLSERVER"}, "en çok olay gelen sunucular hangileri?"); len(got) != 0 {
		t.Fatalf("soruda motor yok: %v", got)
	}
	if got := questionEngines([]string{"MONGODB", "SQLSERVER"}, "mongodb'de 2026'da yapılan silme işlemleri"); len(got) != 1 || got[0] != "MONGODB" {
		t.Fatalf("mongodb kalmalı: %v", got)
	}
	if got := questionEngines([]string{"SQLSERVER"}, "SQL Server'da kaç hata var"); len(got) != 1 {
		t.Fatalf("sql server kalmalı: %v", got)
	} // If the plan is empty, the engine in the question becomes a filter; if there is another filter it is not added.
	if p := (assistantPlan{}); !planIsEmpty(p) || planIsEmpty(assistantPlan{Users: []string{"POSTGRES"}}) {
		t.Fatal("planIsEmpty")
	}
}

// The operation type only if the question says so (the model can add one on its own).
func TestQuestionOps(t *testing.T) {
	for q, c := range map[string]struct{ in, want string }{
		"2026 şubat ayında en çok kullanılan programlar": {"exec", ""},
		"ROOT kullanıcısının geçen ayki DML'leri":        {"dml", "dml"},
		"mongodb'de 2026'da yapılan silme işlemleri":     {"delete", "delete"},
		"maas tablosunu okuyan kullanıcılar":             {"select", "select"},
		"who dropped tables last week":                   {"drop", "drop"},
		"şema değişiklikleri":                            {"ddl", "ddl"},
		"en çok aktivite oluşturan kullanıcı":            {"select,dml", ""},
	} {
		got := strings.Join(questionOps(strings.Split(c.in, ","), q), ",")
		if got != c.want {
			t.Errorf("%q: %q, beklenen %q", q, got, c.want)
		}
	}
}

// If the model gives no user, a known name written in capitals in the question or before the word "user" is the user.
func TestQuestionUsers(t *testing.T) {
	vocab := []string{"SA", "ROOT", "alexadmin", "KIM", "couchbase", "NT SERVICE\\SQLTELEMETRY"}
	for q, want := range map[string]string{
		"SA en son ne zaman giriş yaptı?":          "SA",
		"ROOT'un geçen ayki DML'leri":              "ROOT",
		"alexadmin kullanıcısı en son ne yapmış":   "alexadmin",
		"en çok aktivite oluşturan kullanıcı kim?": "",
		"sa en son ne zaman giriş yaptı?":          "",
		"en çok erişilen tablolar hangileri":       "",
		"what did alexadmin do in 2024?":           "alexadmin",
		"show the tables accessed by test users":   "",
		"couchbase olayları kaç tane?":             "",
		"couchbase kullanıcısı ne yaptı":           "couchbase",
	} {
		if got := strings.Join(questionUsers(q, vocab), ","); got != want {
			t.Errorf("%q: %q, beklenen %q", q, got, want)
		}
	}
}

// If there is no time in the question the model's range is dropped; if there is a time word it stays.
func TestQuestionMentionsTime(t *testing.T) {
	for q, want := range map[string]bool{
		"when was the first DROP DATABASE?":                    false,
		"en son başarısız sorgu ne zaman?":                     false,
		"en çok erişilen tablolar hangileri?":                  false,
		"geçen hafta yapılan GRANT komutları":                  true,
		"dün kaç olay oldu?":                                   true,
		"show the GRANT commands from last week":               true,
		"martta kim tablo sildi":                               true,
		"ROOT 2026'da kaç sorgu çalıştırdı?":                   true,
		"bu ay en çok kim çalıştı":                             true,
		"SA kullanıcısı en çok hangi istemcilerden bağlanmış?": false,
	} {
		if got := questionMentionsTime(q); got != want {
			t.Errorf("%q: %v, beklenen %v", q, got, want)
		}
	}
}

// If the IP in the question is not in the plan it is added according to its place in the data or the word next to it.
func TestQuestionHosts(t *testing.T) {
	v := askVocab{Servers: []string{"192.0.2.171", "10.0.0.5"}, Clients: []string{"192.0.2.134", "10.0.0.5"}}
	for q, want := range map[string]string{
		"how many events came from client 192.0.2.134 between January 1, 2026 and February 15, 2026?": "c=192.0.2.134",
		"192.0.2.171'deki DDL'ler":        "s=192.0.2.171",
		"10.0.0.5 sunucusundaki olaylar":  "s=10.0.0.5",
		"10.0.0.5 istemcisinden gelenler": "c=10.0.0.5",
		"10.0.0.5 ne yaptı":               "",
		"1.2.3.4 adresinden kim bağlandı": "",
	} {
		p := assistantPlan{}
		questionHosts(&p, q, v)
		got := ""
		if len(p.Servers) > 0 {
			got = "s=" + strings.Join(p.Servers, ",")
		}
		if len(p.Clients) > 0 {
			got += "c=" + strings.Join(p.Clients, ",")
		}
		if got != want {
			t.Errorf("%q: %q, beklenen %q", q, got, want)
		}
	}
}

func TestQuestionDatabases(t *testing.T) {
	for q, want := range map[string]string{
		"2025 ocak ayında MASTER veritabanında kaç olay var?": "MASTER|",
		"MASTER veritabanında en çok erişilen tablolar":       "MASTER|",
		"which tables in the master database were used most":  "master|",
		"master tablosunu kim okudu":                          "|master",
	} {
		name := "MASTER"
		if strings.Contains(q, "master") {
			name = "master"
		}
		p := assistantPlan{Objects: []string{name}}
		questionDatabases(&p, q)
		if got := strings.Join(p.Databases, ",") + "|" + strings.Join(p.Objects, ","); got != want {
			t.Errorf("%q: %q, beklenen %q", q, got, want)
		}
	}
}

func TestQuestionEngineMentions(t *testing.T) {
	for q, want := range map[string]string{
		"mongodb'de 2026'da yapılan silme işlemleri":                        "MONGODB",
		"couchbase olayları kaç tane?":                                      "COUCHBASE",
		"POSTGRES kullanıcısı nisan 2026'da hangi tablolara insert yapmış?": "",
		"en çok olay gelen sunucular hangileri?":                            "",
		"oracle ve sql server hataları":                                     "ORACLE",
	} {
		if got := strings.Join(questionEngineMentions(q, nil), ","); got != want {
			t.Errorf("%q: %q, beklenen %q", q, got, want)
		}
	}
	if got := questionEngineMentions("postgres ne yaptı", []string{"POSTGRES"}); len(got) != 0 {
		t.Fatalf("plandaki kullanıcı motor değil: %v", got)
	}
}

// 2.0.98: a question without time is limited to the last 1 year and the summary fast path counts this window exactly. The pattern summary has no time dimension: if the matching
// pattern has an event older than 1 year the summary cannot know that window's count, the scan (last 1 year, the same as "Open in report") answers.
func TestAssistantSummaryRespectsDefaultWindow(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	an := NewAnalysisService(&Assurance{GM: gm})
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().AddDate(0, 0, -400).Format("2006-01-02 15:04:05")
	recent := func(d int) string { return time.Now().UTC().AddDate(0, 0, -d).Format("2006-01-02 15:04:05") }
	insertEvents(t, conn, []testEvent{
		{ts: old, user: "ROOT", verb: "DROP", sql: "DROP TABLE eski_1", db: "demo"},
		{ts: old, user: "ROOT", verb: "DROP", sql: "DROP TABLE eski_2", db: "demo"},
		{ts: old, user: "ROOT", verb: "DROP", sql: "DROP TABLE eski_3", db: "demo"},
		{ts: recent(3), user: "ROOT", verb: "DROP", sql: "DROP TABLE yeni_1", db: "demo"},
		{ts: recent(2), user: "MEHMET", verb: "DROP", sql: "DROP TABLE yeni_2", db: "demo"},
		{ts: recent(1), user: "MEHMET", verb: "TRUNCATE", sql: "TRUNCATE TABLE yeni_3", db: "demo"},
		{ts: recent(1), user: "MEHMET", verb: "SELECT", sql: "SELECT 1", db: "demo"},
	})
	if err := an.ensureBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	drop := emptyPlan()
	drop.SQLContains, drop.Answer = []string{"DROP TABLE"}, "count"
	trunc := emptyPlan()
	trunc.SQLContains, trunc.Answer = []string{"TRUNCATE TABLE"}, "count"
	root := emptyPlan()
	root.Users, root.Answer = []string{"ROOT"}, "last"
	top := emptyPlan()
	top.Answer, top.GroupBy = "top", "user"
	llm := &fakeLLM{plans: map[string]assistantPlan{"kaç drop table": drop, "yeni kalıp kaç kez": trunc, "ROOT en son": root, "en çok kullanıcı": top}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})

	// The pattern (DROP TABLE <name>) has an event older than 1 year -> scan; only those inside the window are counted.
	res, err := s.ask(ctx, "kaç drop table", map[string]bool{}, 50)
	if err != nil || res.Summary || res.Total != 2 || !hasDefaultWindow(res.Plan) {
		t.Fatalf("eski olaylı kalıp: özet=%v toplam=%d (%v)", res.Summary, res.Total, err)
	}
	// "Open in report" opens with the same window (the counts are the same definition).
	var wf time.Time
	for _, f := range res.Plan.Filters {
		if f.Key == "time" {
			wf = f.from
		}
	}
	if res.Report == nil || !res.Report.From.Equal(wf) {
		t.Fatalf("rapor penceresi: %+v, pencere %s", res.Report, wf)
	}
	// A pattern all of whose events are in the window -> from the summary.
	if res, err = s.ask(ctx, "yeni kalıp kaç kez", map[string]bool{}, 50); err != nil || !res.Summary || res.Total != 1 {
		t.Fatalf("pencere içi kalıp: özet=%v toplam=%d (%v)", res.Summary, res.Total, err)
	}
	// User only (dashboard summary, hourly): the old three DROPs are not counted.
	if res, err = s.ask(ctx, "ROOT en son", map[string]bool{}, 50); err != nil || !res.Summary || res.Total != 1 {
		t.Fatalf("yalnız kullanıcı: özet=%v toplam=%d (%v)", res.Summary, res.Total, err)
	}
	// "Most users" (dashboard summary): ROOT's old events are outside -> MEHMET is first.
	res, err = s.ask(ctx, "en çok kullanıcı", map[string]bool{}, 50)
	if err != nil || !res.Summary || len(res.ByGroup) != 2 || res.ByGroup[0].Key != "MEHMET" || res.ByGroup[0].Count != 3 || res.ByGroup[1].Count != 1 || res.Total != 4 {
		t.Fatalf("en çok: özet=%v toplam=%d %+v (%v)", res.Summary, res.Total, res.ByGroup, err)
	}
}
