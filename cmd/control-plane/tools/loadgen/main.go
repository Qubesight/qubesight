// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command loadgen puts measured, realistic load on the ingestion pipeline (capacity/TPS measurement).
//
//	go run ./tools/loadgen kafka  -brokers 127.0.0.1:14092 -topic raw-db-logs -rate 5000 -duration 60s    # worker + ClickHouse capacity
//	go run ./tools/loadgen kafka  -brokers 127.0.0.1:14092 -rate 0 -count 500000                          # burst: as fast as possible (measures drain speed)
//	go run ./tools/loadgen syslog -addr 127.0.0.1:14514 -rate 5000 -duration 60s -conns 4                  # Vector (parsing) + Kafka + worker
//	go run ./tools/loadgen syslog -addr 127.0.0.1:14514 -rate 0 -count 500000 -tls -tls-insecure           # same with TLS (tls.enabled on the source; -tls-ca file: verify the certificate); the same flags also work in kafka mode
//
// In kafka mode the same message that Vector produces is sent: the full RawLog schema (about 70 keys, most of them empty) and the raw syslog line, roughly 1.7 KB.
// Events are unique (violation_id sequence number + timestamp), so ClickHouse does not deduplicate them. The output (stdout) is a JSON summary.
// WARNING: this fills a stack; use it only against a disposable/isolated stack.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/worker"
	"github.com/segmentio/kafka-go"
)

func compression(name string) kafka.Compression {
	switch name {
	case "snappy":
		return kafka.Snappy
	case "lz4":
		return kafka.Lz4
	case "zstd":
		return kafka.Zstd
	}
	return 0
}

func padText(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("x", n)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

var errOnce sync.Once

// reportOnce writes the first write error (only one) to stderr: the error count in the JSON summary alone does not tell the cause.
func reportOnce(err error) {
	errOnce.Do(func() { fmt.Fprintln(os.Stderr, "first write error:", err) })
}

// clientTLS builds the client TLS configuration from the -tls flags: if caFile is given, the server certificate is verified
// against that PEM file; if insecure is set it is not verified (lab: self-signed certificate).
func clientTLS(insecure bool, caFile string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure} //nolint:gosec // yalnızca açıkça istenen -tls-insecure
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s: PEM sertifika yok", caFile)
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// dialSyslog connects to Vector's TCP source; if cfg is given a TLS handshake is performed (the source must have tls.enabled: true).
func dialSyslog(addr string, cfg *tls.Config) (net.Conn, error) {
	if cfg == nil {
		return net.Dial("tcp", addr)
	}
	return tls.Dial("tcp", addr, cfg)
}

// mixHeavy (-mix heavy) and sqlLines (-sqlfile) are passed to the generator (worker.NewBenchGenerator); they are described there.
var (
	mixHeavy bool
	sqlLines []string
)

type result struct {
	Mode       string  `json:"mode"`
	Tag        string  `json:"tag"`
	TargetRate int     `json:"target_rate"`
	Sent       int64   `json:"sent"`
	Errors     int64   `json:"errors"`
	ElapsedS   float64 `json:"elapsed_s"`
	Achieved   float64 `json:"achieved_rate"`
	StartUnix  int64   `json:"start_unix_ms"`
	EndUnix    int64   `json:"end_unix_ms"`
	LatP50ms   float64 `json:"batch_latency_p50_ms"`
	LatP99ms   float64 `json:"batch_latency_p99_ms"`
	AvgBytes   int     `json:"avg_message_bytes"`
}

// run sends from every writer at rate/workers in 10 ms slices; if rate=0 it sends -count events as fast as possible.
func run(mode string, rate, workers int, duration time.Duration, count int64, tag, pad string, send func(w int, g *worker.BenchGenerator, n int) (int, int, time.Duration)) result {
	var sent, errs atomic.Int64
	var seq atomic.Int64
	var mu sync.Mutex
	var lats []time.Duration
	start := time.Now()
	deadline := start.Add(duration)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			g := worker.NewBenchGenerator(time.Now().UnixNano()+int64(w), tag, &seq, mixHeavy, sqlLines, pad)
			if rate <= 0 { // burst: fixed batch, up to the count (if 5 batches in a row fail completely this writer gives up: it must not loop forever if the target is unreachable)
				failed := 0
				for sent.Load() < count && failed < 5 {
					n := 500
					if rem := count - sent.Load(); rem < int64(n) {
						n = int(rem)
					}
					ok, bad, lat := send(w, g, n)
					if ok == 0 {
						failed++
					} else {
						failed = 0
					}
					sent.Add(int64(ok))
					errs.Add(int64(bad))
					mu.Lock()
					lats = append(lats, lat)
					mu.Unlock()
				}
				return
			}
			// Subtracts the number already sent from the number of events "that should have been sent by now" at the target rate; if write latency grows the batch grows (the target rate is kept).
			perWorker := float64(rate) / float64(workers)
			var done int
			for time.Now().Before(deadline) {
				due := int(perWorker*time.Since(start).Seconds()) - done
				if due < 20 {
					time.Sleep(2 * time.Millisecond)
					continue
				}
				if due > 5000 {
					due = 5000
				}
				ok, bad, lat := send(w, g, due)
				done += ok + bad
				sent.Add(int64(ok))
				errs.Add(int64(bad))
				mu.Lock()
				lats = append(lats, lat)
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	el := time.Since(start)
	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	pct := func(p float64) float64 {
		if len(lats) == 0 {
			return 0
		}
		return float64(lats[int(float64(len(lats)-1)*p)].Microseconds()) / 1000
	}
	return result{Mode: mode, Tag: tag, TargetRate: rate, Sent: sent.Load(), Errors: errs.Load(), ElapsedS: el.Seconds(), Achieved: float64(sent.Load()) / el.Seconds(),
		StartUnix: start.UnixMilli(), EndUnix: time.Now().UnixMilli(), LatP50ms: pct(0.5), LatP99ms: pct(0.99)}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: loadgen kafka|syslog [flags]")
		os.Exit(2)
	}
	mode := os.Args[1]
	fs := flag.NewFlagSet(mode, flag.ExitOnError)
	rate := fs.Int("rate", 1000, "saniyedeki olay sayısı (0 = en hızlı, -count kadar)")
	duration := fs.Duration("duration", 30*time.Second, "süre (rate>0)")
	count := fs.Int64("count", 100000, "rate=0 iken gönderilecek olay sayısı")
	workers := fs.Int("writers", 4, "paralel yazıcı sayısı")
	tag := fs.String("tag", fmt.Sprintf("lg%d", time.Now().Unix()), "olay kimliği öneki (aynı etiket tekrar kullanılmamalı)")
	brokers := fs.String("brokers", "127.0.0.1:9092", "kafka: Redpanda dış adresi")
	topic := fs.String("topic", "raw-db-logs", "kafka: konu")
	addr := fs.String("addr", "127.0.0.1:5140", "syslog: Vector TCP adresi")
	sqlPad := fs.Int("sqlpad", 0, "her SQL metnine eklenecek yorum baytı (büyük ifadeler: bellek davranışını ölçmek için)")
	compress := fs.String("compress", "none", "kafka: ileti sıkıştırması none|snappy|lz4|zstd (Redpanda diskinde ileti başına bayt farkını ölçmek için)")
	writeTimeout := fs.Duration("write-timeout", 30*time.Second, "syslog: bir yazmanın bekleyebileceği azami süre (Vector geri basıncı uzun sürerse yazma bu sürede hata verir)")
	useTLS := fs.Bool("tls", false, "TLS ile bağlan: syslog'ta Vector'ün kaynağına (tls.enabled: true), kafka'da TLS'li Redpanda dinleyicisine")
	tlsInsecure := fs.Bool("tls-insecure", false, "-tls ile sunucu sertifikasını doğrulama (laboratuvar: kendinden imzalı)")
	tlsCA := fs.String("tls-ca", "", "-tls ile sunucu sertifikasını bu PEM dosyasına (CA ya da sertifikanın kendisi) göre doğrula")
	sqlFile := fs.String("sqlfile", "", "SQL örnekleri dosyası (satır başına bir ifade): olayların SQL'i bunlardan seçilir (-mix'i geçersiz kılar)")
	mix := fs.String("mix", "simple", "SQL karışımı: simple (kısa ifadeler, ayrıştırıcıya en ucuz) | heavy (%15 uzun ORM SELECT, %10 toplu INSERT, %10 büyük IN listesi, %10 T-SQL; varsayım)")
	must(fs.Parse(os.Args[2:]))
	if *sqlFile != "" {
		data, err := os.ReadFile(*sqlFile)
		must(err)
		for _, l := range strings.Split(string(data), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "--") {
				sqlLines = append(sqlLines, l)
			}
		}
		if len(sqlLines) == 0 {
			must(fmt.Errorf("%s: SQL ifadesi yok", *sqlFile))
		}
	}
	switch *mix {
	case "simple":
	case "heavy":
		mixHeavy = true
	default:
		fmt.Fprintln(os.Stderr, "unknown -mix:", *mix)
		os.Exit(2)
	}

	var clientCfg *tls.Config // nil: plain connection
	if *useTLS {
		var err error
		clientCfg, err = clientTLS(*tlsInsecure, *tlsCA)
		must(err)
	}

	var res result
	switch mode {
	case "kafka":
		var transport kafka.RoundTripper // nil interface: kafka-go's default (plain)
		if clientCfg != nil {
			transport = &kafka.Transport{TLS: clientCfg}
		}
		writers := make([]*kafka.Writer, *workers)
		for i := range writers {
			idx := i
			// Each writer is pinned to a single partition (writer i -> partition i mod N): on multi-partition topics the number of requests per batch does not grow, and the producer is not a bottleneck.
			pin := kafka.BalancerFunc(func(_ kafka.Message, parts ...int) int { return parts[idx%len(parts)] })
			writers[i] = &kafka.Writer{Addr: kafka.TCP(*brokers), Topic: *topic, Balancer: pin, RequiredAcks: kafka.RequireOne, BatchSize: 1000, BatchTimeout: 2 * time.Millisecond, Compression: compression(*compress), Transport: transport}
		}
		defer func() {
			for _, w := range writers {
				w.Close()
			}
		}()
		var bytes, msgs atomic.Int64
		res = run("kafka", *rate, *workers, *duration, *count, *tag, padText(*sqlPad), func(w int, g *worker.BenchGenerator, n int) (int, int, time.Duration) {
			ms := make([]kafka.Message, n)
			for i := range ms {
				raw, _ := g.Event(time.Now())
				b, _ := json.Marshal(raw)
				ms[i] = kafka.Message{Value: b}
				bytes.Add(int64(len(b)))
			}
			msgs.Add(int64(n))
			t := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := writers[w].WriteMessages(ctx, ms...); err != nil {
				reportOnce(err)
				return 0, n, time.Since(t)
			}
			return n, 0, time.Since(t)
		})
		if msgs.Load() > 0 {
			res.AvgBytes = int(bytes.Load() / msgs.Load())
		}
	case "syslog":
		conns := make([]net.Conn, *workers)
		for i := range conns {
			c, err := dialSyslog(*addr, clientCfg)
			must(err)
			conns[i] = c
			defer c.Close()
		}
		var bytes, msgs atomic.Int64
		res = run("syslog", *rate, *workers, *duration, *count, *tag, padText(*sqlPad), func(w int, g *worker.BenchGenerator, n int) (int, int, time.Duration) {
			var buf []byte
			for i := 0; i < n; i++ {
				_, line := g.Event(time.Now())
				buf = append(buf, line...)
				buf = append(buf, '\n')
			}
			bytes.Add(int64(len(buf)))
			msgs.Add(int64(n))
			t := time.Now()
			_ = conns[w].SetWriteDeadline(time.Now().Add(*writeTimeout))
			if _, err := conns[w].Write(buf); err != nil {
				reportOnce(err)
				return 0, n, time.Since(t)
			}
			return n, 0, time.Since(t)
		})
		if msgs.Load() > 0 {
			res.AvgBytes = int(bytes.Load() / msgs.Load())
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown mode:", mode)
		os.Exit(2)
	}
	b, _ := json.Marshal(res)
	fmt.Println(string(b))
}
