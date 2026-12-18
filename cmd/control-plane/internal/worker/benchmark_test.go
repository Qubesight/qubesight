// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

func readDDL(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "benchddl", name+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// Real (lab) DDLs: none of the copied tables and views must keep a reference to the production database; otherwise a materialized view writes to the real summary table.
func TestBenchRewriteDDLLeavesNoReferenceToTheProductionDatabase(t *testing.T) {
	names := []string{"global_db_activity_logs", "unparsed_logs_queue", "activity_dim_states_v2", "activity_event_states_v2", "mv_activity_dims_v2", "mv_activity_events_v2"}
	for _, prod := range []string{"default", "qubesight"} {
		for _, name := range names {
			src := readDDL(t, name)
			if prod != "default" { // the same DDL with a different production database name
				src = strings.ReplaceAll(src, "default.", prod+".")
			}
			out, err := benchRewriteDDL(src, prod, "qubesight_bench_ab12cd34", names)
			if err != nil {
				t.Fatalf("%s/%s: %v", prod, name, err)
			}
			if !strings.Contains(out, "qubesight_bench_ab12cd34."+name) {
				t.Errorf("%s/%s: yalıtılmış ad yok: %.120s", prod, name, out)
			}
			if strings.Contains(out, prod+".") {
				t.Errorf("%s/%s: üretim veritabanı hâlâ geçiyor", prod, name)
			}
		}
	}
	mv := readDDL(t, "mv_activity_dims_v2")
	out, _ := benchRewriteDDL(mv, "default", "qubesight_bench_ab12cd34", names)
	if !strings.Contains(out, "TO qubesight_bench_ab12cd34.activity_dim_states_v2") || !strings.Contains(out, "FROM qubesight_bench_ab12cd34.global_db_activity_logs") {
		t.Errorf("görünümün hedefi ve kaynağı yalıtılmalı: %s", out)
	}
}

func TestBenchRewriteDDLRefusesWhatItCannotIsolate(t *testing.T) {
	names := []string{"global_db_activity_logs", "mv_x", "t_x"}
	cases := map[string]string{
		"kopyalanmayan tabloya JOIN":  "CREATE MATERIALIZED VIEW default.mv_x TO default.t_x AS SELECT a.log_id FROM default.global_db_activity_logs AS a LEFT JOIN default.dim_assets AS d ON d.k = a.db_name",
		"geri tırnaklı kopyalanmayan": "CREATE MATERIALIZED VIEW default.mv_x TO default.t_x AS SELECT log_id FROM `default`.`other_table`",
		"hedef kopyalanmayan tabloya": "CREATE MATERIALIZED VIEW default.mv_x TO default.real_aggregate AS SELECT log_id FROM default.global_db_activity_logs",
		"boşluklu nitelik":            "CREATE MATERIALIZED VIEW default.mv_x TO default.t_x AS SELECT log_id FROM default . someone_elses",
	}
	for name, ddl := range cases {
		if out, err := benchRewriteDDL(ddl, "default", "qubesight_bench_ab12cd34", names); err == nil {
			t.Errorf("%s: yalıtılamayan DDL kabul edildi: %s", name, out)
		}
	}
	// A DDL that references no other database is accepted.
	if _, err := benchRewriteDDL("CREATE TABLE default.global_db_activity_logs (a String) ENGINE = MergeTree ORDER BY a", "default", "qubesight_bench_ab12cd34", names); err != nil {
		t.Errorf("geçerli DDL reddedildi: %v", err)
	}
}

func TestBenchMVTargetTable(t *testing.T) {
	for name, want := range map[string]string{"mv_activity_dims_v2": "activity_dim_states_v2", "mv_activity_events_v2": "activity_event_states_v2"} {
		if got := benchMVTargetTable(readDDL(t, name)); got != want {
			t.Errorf("%s: hedef %q, beklenen %q", name, got, want)
		}
	}
	if got := benchMVTargetTable("CREATE TABLE default.x (a String) ENGINE = MergeTree ORDER BY a"); got != "" {
		t.Errorf("görünüm olmayan DDL'de hedef olmamalı: %q", got)
	}
}

// The pool messages go through the real decode path (appendDecoded) and every event gets a unique signature/event ID.
func TestBenchPoolMessagesDecodeAndAreUnique(t *testing.T) {
	for _, heavy := range []bool{false, true} {
		gen := NewBenchGenerator(1, "bench", nil, heavy, nil, "")
		pool, err := newBenchPool(gen, 1<<20, 64, 512, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if pool.avg < 500 {
			t.Fatalf("heavy=%v: ortalama ileti boyutu %d çok küçük", heavy, pool.avg)
		}
		w := &IngestionWorker{filebeatEnabled: true, isolated: true}
		ids := map[string]bool{}
		sessions := map[string]bool{}
		var batch []RawLog
		n := len(pool.msgs)*3 + 5 // the pool cycles three times
		for i := 0; i < n; i++ {
			batch = w.appendDecoded(batch[:0], kafka.Message{Topic: "raw-db-logs", Value: pool.Next()})
			if len(batch) != 1 || !batch[0].IsParsed {
				t.Fatalf("heavy=%v: ileti RawLog olarak çözülemedi: %+v", heavy, batch)
			}
			env, err := RawLogToEnvelope(&batch[0])
			if err != nil {
				t.Fatal(err)
			}
			env.EnsureEventID()
			if ids[env.EventID] {
				t.Fatalf("heavy=%v: olay %d kimliği tekrar etti (benchmark satırları ReplacingMergeTree'de birleşirdi)", heavy, i)
			}
			ids[env.EventID] = true
			sessions[batch[0].SessionId] = true
		}
		if len(sessions) != n {
			t.Fatalf("heavy=%v: %d olaydan %d benzersiz session_id", heavy, n, len(sessions))
		}
	}
}

func TestBenchPoolRefusesATemplateWithoutTheUniqueField(t *testing.T) {
	// Even if your own SQL contains the text `"session_id":"000000000"` the pool replaces only the first match (the field); if the field is absent it gives an error.
	gen := NewBenchGenerator(1, "bench", nil, false, []string{"SELECT 1"}, "")
	if _, err := newBenchPool(gen, 1<<10, 4, 8, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestBenchSummarizeSteadyRate(t *testing.T) {
	// 10 batches, each 5000 events, 0.5 s apart -> 10,000 events/s.
	t0 := time.Now()
	var fl []benchFlush
	for i := 0; i < 10; i++ {
		fl = append(fl, benchFlush{at: t0.Add(time.Duration(i) * 500 * time.Millisecond), events: 5000, latency: time.Duration(400+i*10) * time.Millisecond})
	}
	s := benchSummarize(fl)
	if math.Abs(s.TPSAvg-10000) > 1 || math.Abs(s.TPSMedian-10000) > 1 || math.Abs(s.TPSPeak-10000) > 1 {
		t.Fatalf("hız: %+v", s)
	}
	if s.Events != 50000 {
		t.Fatalf("olay sayısı %d", s.Events)
	}
	if len(s.Series) != 4 { // 4,5 sn'lik pencere -> 4 tam saniye
		t.Fatalf("saniyelik seri %v", s.Series)
	}
	if s.P50ms < 400 || s.P95ms > 490 || s.MaxMs != 490 {
		t.Fatalf("gecikme yüzdelikleri: %+v", s)
	}
}

func TestBenchSummarizeHandlesFewAndZeroBatches(t *testing.T) {
	if s := benchSummarize(nil); s.TPSAvg != 0 || len(s.Series) != 0 {
		t.Fatalf("boş: %+v", s)
	}
	now := time.Now()
	s := benchSummarize([]benchFlush{{at: now, events: 5000, latency: time.Second}, {at: now.Add(time.Second), events: 5000, latency: time.Second}})
	if s.TPSAvg <= 0 || s.Events != 10000 {
		t.Fatalf("iki toplu iş: %+v", s)
	}
}

func TestBenchRequestNormalize(t *testing.T) {
	var r BenchRequest
	if err := r.normalize(); err != nil || r.DurationSeconds != 20 || len(r.Profiles) != 2 {
		t.Fatalf("varsayılanlar: %+v %v", r, err)
	}
	bad := []BenchRequest{
		{DurationSeconds: 1}, {DurationSeconds: 61}, {Profiles: []string{"turbo"}}, {Profiles: []string{"custom"}},
		{Profiles: []string{"custom"}, SQLSamples: []string{"-- yalnızca yorum", "   "}},
	}
	for _, b := range bad {
		if err := b.normalize(); err == nil {
			t.Errorf("geçersiz istek kabul edildi: %+v", b)
		}
	}
	many := make([]string, benchMaxSQLSamples+1)
	for i := range many {
		many[i] = "SELECT 1"
	}
	if err := (&BenchRequest{Profiles: []string{"custom"}, SQLSamples: many}).normalize(); err == nil {
		t.Error("çok fazla SQL örneği kabul edildi")
	}
	ok := BenchRequest{DurationSeconds: 10, Profiles: []string{"Simple", "simple", "CUSTOM"}, SQLSamples: []string{"SELECT 1", "-- not", "", "UPDATE t SET a=1"}}
	if err := ok.normalize(); err != nil {
		t.Fatal(err)
	}
	if len(ok.Profiles) != 2 || ok.SQLSampleCount != 2 || len(ok.SQLSamples) != 2 {
		t.Fatalf("normalize: %+v", ok)
	}
	// If not custom, the samples are discarded.
	noCustom := BenchRequest{Profiles: []string{"simple"}, SQLSamples: []string{"SELECT 1"}}
	_ = noCustom.normalize()
	if noCustom.SQLSamples != nil || noCustom.SQLSampleCount != 0 {
		t.Fatalf("custom olmayan istekte SQL örneği kalmamalı: %+v", noCustom)
	}
}

func TestBenchStatusNeverCarriesTheUsersSQL(t *testing.T) {
	run := &benchRun{req: BenchRequest{Profiles: []string{"custom"}, SQLSamples: []string{"SELECT secret_column FROM payroll"}, SQLSampleCount: 1}}
	run.status = BenchStatus{Request: run.req, Results: []BenchProfileResult{}, Warnings: []string{}}
	b, _ := json.Marshal(run.snapshot())
	if strings.Contains(string(b), "payroll") || strings.Contains(string(b), "secret_column") {
		t.Fatalf("durum çıktısı kullanıcının SQL metnini taşıyor: %s", b)
	}
	if run.req.SQLSamples == nil {
		t.Fatal("tam istek (SQL örnekleriyle) çalışma için korunmalı")
	}
}

func TestBenchParseCPUMax(t *testing.T) {
	cases := map[string]float64{"max 100000": 0, "100000 100000": 1, "200000 100000\n": 2, "50000 100000": 0.5, "": 0, "abc def": 0, "-1 100000": 0, "100000 0": 0}
	for in, want := range cases {
		if got := benchParseCPUMax(in); math.Abs(got-want) > 1e-9 {
			t.Errorf("benchParseCPUMax(%q) = %v, beklenen %v", in, got, want)
		}
	}
}

func TestBenchEnvWarnings(t *testing.T) {
	w := benchEnvWarnings(&BenchEnvironment{BaselineCPUCores: 0.6, WorkerCPULimit: 0.5, TableEngine: "ReplacingMergeTree"})
	if len(w) != 2 || !strings.HasPrefix(w[0], "live_ingest_active") || !strings.HasPrefix(w[1], "worker_cpu_below_one") {
		t.Fatalf("uyarılar: %v", w)
	}
	if got := benchEnvWarnings(&BenchEnvironment{BaselineCPUCores: 0.05, WorkerCPULimit: 2}); len(got) != 0 {
		t.Fatalf("sakin ortamda uyarı olmamalı: %v", got)
	}
	r := benchResultWarnings(&BenchEnvironment{WorkerCPULimit: 1, WorkerMemoryLimit: 1 << 30}, BenchProfileResult{Profile: "heavy", Batches: 12, WorkerCPUCores: 0.97, WorkerRSSPeak: 950 << 20})
	if len(r) != 2 {
		t.Fatalf("CPU'ya ve belleğe dayanma uyarıları bekleniyordu: %v", r)
	}
	few := benchResultWarnings(&BenchEnvironment{WorkerCPULimit: 8}, BenchProfileResult{Profile: "simple", Batches: 3})
	if len(few) != 1 || few[0] != "few_batches:simple:3" {
		t.Fatalf("az toplu iş uyarısı bekleniyordu: %v", few)
	}
}

func TestBenchExtension(t *testing.T) {
	for d, want := range map[int]time.Duration{5: 20 * time.Second, 20: 20 * time.Second, 30: 30 * time.Second, 60: 40 * time.Second} {
		if got := benchExtension(d); got != want {
			t.Errorf("benchExtension(%d) = %v, beklenen %v", d, got, want)
		}
	}
	// In the worst case the maximum time for three profiles must stay below the run timeout.
	worst := time.Duration(0)
	for i := 0; i < benchMaxProfiles; i++ {
		worst += benchWarmup(benchMaxDuration) + time.Duration(benchMaxDuration)*time.Second + benchExtension(benchMaxDuration)
	}
	if worst+30*time.Second > benchRunTimeout {
		t.Errorf("en kötü durum %v + işlem payı, koşu zaman aşımını (%v) aşıyor", worst, benchRunTimeout)
	}
}

// HTTP layer (paths that do not need ClickHouse): format validation, idle status, method check.
func TestBenchmarkHTTPValidationAndIdle(t *testing.T) {
	m := NewBenchmarkManager(nil, "default", nil)
	mux := http.NewServeMux()
	m.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	call := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if cc := resp.Header.Get("Cache-Control"); resp.StatusCode != http.StatusMethodNotAllowed && cc != "no-store" {
			t.Errorf("%s %s: Cache-Control %q", method, path, cc)
		}
		return resp.StatusCode, out
	}
	if code, out := call("GET", "/api/v1/worker/benchmark/status", ""); code != 200 || out["state"] != "idle" {
		t.Fatalf("boşta durum: %d %v", code, out)
	}
	if code, out := call("POST", "/api/v1/worker/benchmark/cancel", ""); code != 200 || out["cancelled"] != false {
		t.Fatalf("boşta iptal: %d %v", code, out)
	}
	for name, body := range map[string]string{
		"süre çok kısa":     `{"duration_seconds":1}`,
		"bilinmeyen profil": `{"profiles":["turbo"]}`,
		"custom örneksiz":   `{"profiles":["custom"]}`,
		"bozuk JSON":        `{"duration_seconds":`,
		"çok büyük gövde":   `{"sql_samples":["` + strings.Repeat("x", benchMaxBody) + `"]}`,
	} {
		code, out := call("POST", "/api/v1/worker/benchmark/start", body)
		if code != 400 || out["error"] != "invalid_request" {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, _ := call("GET", "/api/v1/worker/benchmark/start", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET start: %d", code)
	}
	if code, _ := call("POST", "/api/v1/worker/benchmark/status", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("POST status: %d", code)
	}
}

// Empty result/warning lists must be [] in JSON: the UI would read .length on null.
func TestBenchSnapshotEncodesEmptyListsAsArrays(t *testing.T) {
	run := &benchRun{}
	run.status = BenchStatus{State: BenchStateRunning}
	b, err := json.Marshal(run.snapshot())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"results":[]`, `"warnings":[]`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("%s bekleniyordu: %s", want, b)
		}
	}
}

func TestBenchParseMemTotal(t *testing.T) {
	const info = "MemTotal:       32768000 kB\nMemFree:         1000 kB\n"
	if got := benchParseMemTotal(info); got != 32768000*1024 {
		t.Fatalf("MemTotal %d", got)
	}
	for _, bad := range []string{"", "MemFree: 5 kB\n", "MemTotal: abc kB\n", "MemTotal:\n", "MemTotal: -4 kB\n"} {
		if got := benchParseMemTotal(bad); got != 0 {
			t.Errorf("%q → %d, beklenen 0", bad, got)
		}
	}
}

// In a cluster the production tables must be replicated: the temporary copy is opened with a local engine with the Keeper path and replica name dropped (it does not interfere with production's replication);
// the engine's own arguments are preserved and if a replicated engine remains isolation is rejected.
func TestBenchLocalEngineDropsReplicationForTheScratchCopy(t *testing.T) {
	cases := map[string]string{
		"ENGINE = ReplicatedReplacingMergeTree('/clickhouse/tables/{shard}/qubesight/global_db_activity_logs', '{replica}', received_at) ORDER BY id": "ENGINE = ReplacingMergeTree(received_at) ORDER BY id",
		"ENGINE = ReplicatedMergeTree('/clickhouse/tables/{shard}/x', '{replica}') ORDER BY t":                                                        "ENGINE = MergeTree() ORDER BY t",
		"ENGINE = ReplicatedAggregatingMergeTree('/p\\'q', 'r') PARTITION BY d ORDER BY k":                                                            "ENGINE = AggregatingMergeTree() PARTITION BY d ORDER BY k",
		"ENGINE = ReplacingMergeTree(v) ORDER BY id":                                                                                                  "ENGINE = ReplacingMergeTree(v) ORDER BY id",
	}
	for in, want := range cases {
		if got := benchLocalEngine(in); got != want {
			t.Errorf("%s\n got  %s\n want %s", in, got, want)
		}
	}
	out, err := benchRewriteDDL("CREATE TABLE qubesight.t (id UInt64) ENGINE = ReplicatedReplacingMergeTree('/clickhouse/tables/01/qubesight/t', '{replica}') ORDER BY id",
		"qubesight", "qubesight_bench_1", []string{"t"})
	if err != nil || strings.Contains(out, "Replicated") || strings.Contains(out, "/clickhouse/") || !strings.Contains(out, "qubesight_bench_1.t") {
		t.Fatalf("yeniden yazım: %q %v", out, err)
	}
	if err := benchAssertIsolated("CREATE TABLE b.t (id UInt64) ENGINE = ReplicatedMergeTree ('/x', 'y') ORDER BY id", "qubesight"); err == nil {
		t.Fatal("çoğaltmalı motor kalırsa yalıtım reddedilmeli")
	}
}
