// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest"
	qsdb "github.com/qubesight/control-plane/internal/db"
)

// A large log copy in a disaster: if the Parquet file of a day on SFTP is given to ClickHouse as an HTTP body (input()) ClickHouse takes the whole file into memory to read
// Parquet; memory grows with the file and a very large day cannot be loaded. Instead the control-plane serves the file from a
// short-lived internal endpoint and ClickHouse reads it with url(). With the size the server reports (HEAD) and range support
// (Accept-Ranges) url() reads Parquet like a file: first the footer, then each row group with a Range request. The internal endpoint serves the requested range
// by reading and verifying from SFTP only the chunks of the QSB1 file that cover that range (backup.RandomReader); the file is nowhere
// held as a whole. Measurement (24.3, a real activity table, 1 KB rows): a 248 MB copy 1.48 GB with the body, 0.9 GB with url();
// a 495 MB copy 2.2 GB with the body, again 0.8 GB with url() (memory is bounded by a row group and the write block, independent of the file size).
//
// Security: the endpoint is open only while this load runs and listens only on the local address of the path to ClickHouse (on a Docker/Podman network this
// control-plane replica's own IP; the service name can resolve to two replicas during an update). Each file is served with its own random name and its own
// token; the token comes in a header (not in the URL; ClickHouse 24.3 hides the headers() value in the query log), opens only that
// file, expires and is deleted when the load ends.

const (
	offsiteFetchHeader = "X-QS-Fetch-Token"
	offsiteFetchPrefix = "/internal/offsite-logs/"
	offsiteFetchTTL    = 6 * time.Hour
	offsiteFetchPiece  = 256 << 10
)

// offsiteRangeMinBytes: (encrypted) copies smaller than this are loaded with the HTTP body as before; the internal endpoint and ClickHouse's reaching the control-plane
// are not needed. Tests set it to 0.
var offsiteRangeMinBytes int64 = 64 << 20

// offsiteRangeSettings are the ClickHouse settings of the load with range reads through url() (tried on 24.3).
var offsiteRangeSettings = map[string]string{
	"input_format_parquet_allow_missing_columns": "1",
	"max_threads":        "1",
	"max_insert_threads": "1",
	// url() reads Parquet like a file only with the size the server reports (HEAD) and range support; otherwise it takes all of it into memory. Both are
	// required (tried on 24.3: with one off or without Accept-Ranges in the response a single rangeless GET, 577 MB of memory on a 262 MB file).
	// max_download_threads=1: so that the reader that downloads the file from start to end in parallel pieces (ParallelReadBuffer) never kicks in.
	"http_make_head_request":   "1",
	"input_format_allow_seeks": "1",
	"max_download_threads":     "1",
	// A corrupt chunk returns a 400 that is not retried; a dropped connection is retried a few times.
	"http_max_tries": "3",
	// Write blocks smaller than the defaults (1 M rows / 256 MB): memory drops; the part count stays under the limit (parts_to_delay_insert 1000).
	"min_insert_block_size_rows":  "200000",
	"min_insert_block_size_bytes": "67108864",
}

// offsiteFetch is the short-lived internal endpoint (open while loading the SFTP log copies in a disaster).
type offsiteFetch struct {
	srv   *http.Server
	base  string // the address ClickHouse reaches: http://ip:port
	addr  string // dinlenen adres
	now   func() time.Time
	mu    sync.Mutex
	files map[string]*offsiteFetchFile
}

// offsiteFetchFile is a single file served from the internal endpoint.
type offsiteFetchFile struct {
	handle  string
	url     string
	token   [sha256.Size]byte // digest of the token (the token itself is not kept)
	expires time.Time
	src     *backup.RandomReader

	mu       sync.Mutex
	requests int // accepted requests (HEAD + ranged + rangeless GET)
	heads    int
	ranges   int
	served   int64
	corrupt  error // the file itself is corrupt/tampered (retrying does not change the result)
	readErr  error // could not be read from the backup location (connection)
}

type offsiteFetchStats struct {
	Requests, Heads, Ranges int
	Served                  int64
	Corrupt, ReadErr        error
}

func (f *offsiteFetchFile) stats() offsiteFetchStats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return offsiteFetchStats{Requests: f.requests, Heads: f.heads, Ranges: f.ranges, Served: f.served, Corrupt: f.corrupt, ReadErr: f.readErr}
}

func (f *offsiteFetchFile) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if errors.Is(err, backup.ErrCorrupt) {
		if f.corrupt == nil {
			f.corrupt = err
		}
	} else if f.readErr == nil {
		f.readErr = err
	}
}

// localIPTowards is the local address of the path to addr (host:port). A UDP "connection" sends no packet; it only picks a route from the routing table.
func localIPTowards(addr string) (string, error) {
	c, err := net.Dial("udp", addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	ua, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok || ua.IP == nil {
		return "", errors.New("yerel adres bulunamadı")
	}
	return ua.IP.String(), nil
}

// offsiteFetchAddrs are the address the internal endpoint will listen on and the host name to give to ClickHouse. QUBESIGHT_CH_FETCH_LISTEN (host or
// host:port) and QUBESIGHT_CH_FETCH_HOST (the name by which ClickHouse reaches this control-plane) are only for unusual networks and tests
// (e.g. ClickHouse in Docker, the control-plane on the host machine: 127.0.0.1 + host.docker.internal); if not given the local address of the path to ClickHouse.
func offsiteFetchAddrs(chAddr string) (listen, advertise string, err error) {
	listen = strings.TrimSpace(os.Getenv("QUBESIGHT_CH_FETCH_LISTEN"))
	advertise = strings.TrimSpace(os.Getenv("QUBESIGHT_CH_FETCH_HOST"))
	host, port := listen, "0"
	if h, p, err := net.SplitHostPort(listen); err == nil {
		host, port = h, p
	}
	if host == "" {
		if host, err = localIPTowards(chAddr); err != nil {
			return "", "", fmt.Errorf("ClickHouse'a (%s) giden yerel adres bulunamadı: %w", chAddr, err)
		}
	}
	if advertise == "" {
		advertise = host
	}
	if ip := net.ParseIP(advertise); ip != nil && ip.IsUnspecified() {
		return "", "", errors.New("QUBESIGHT_CH_FETCH_HOST, ClickHouse'un ulaşabileceği bir adres olmalı")
	}
	return net.JoinHostPort(host, port), advertise, nil
}

// startOffsiteFetch opens the internal endpoint; chAddr is the host:port of ClickHouse's HTTP interface.
func startOffsiteFetch(chAddr string) (*offsiteFetch, error) {
	listen, advertise, err := offsiteFetchAddrs(chAddr)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("iç uç açılamadı (%s): %w", listen, err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	f := &offsiteFetch{base: "http://" + net.JoinHostPort(advertise, port), addr: ln.Addr().String(), now: time.Now, files: map[string]*offsiteFetchFile{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/offsite-logs/{handle}", f.serve)
	// The write time is unlimited: ClickHouse asks for a row group (tens of MB) in a single request. Header reading and idle waiting are limited.
	f.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute,
		ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = f.srv.Serve(ln) }()
	return f, nil
}

// Close closes the internal endpoint (including open connections); the registered files become invalid.
func (f *offsiteFetch) Close() {
	f.mu.Lock()
	f.files = map[string]*offsiteFetchFile{}
	f.mu.Unlock()
	_ = f.srv.Close()
}

// add serves the file with a new name and a new token bound only to it; the token returns only here.
func (f *offsiteFetch) add(src *backup.RandomReader) (*offsiteFetchFile, string) {
	token := randHex(32)
	ff := &offsiteFetchFile{handle: randHex(16), token: sha256.Sum256([]byte(token)), expires: f.now().Add(offsiteFetchTTL), src: src}
	ff.url = f.base + offsiteFetchPrefix + ff.handle
	f.mu.Lock()
	f.files[ff.handle] = ff
	f.mu.Unlock()
	return ff, token
}

// remove ends the file's serving (the token no longer opens anything).
func (f *offsiteFetch) remove(ff *offsiteFetchFile) {
	f.mu.Lock()
	delete(f.files, ff.handle)
	f.mu.Unlock()
}

// parseByteRange parses a single-range "bytes=" header as [start, end). ok=false: the range is outside the file (416). An unrecognised unit, a multiple
// or malformed range is ignored (RFC 9110: the whole file is given with 200).
func parseByteRange(h string, size int64) (start, end int64, partial, ok bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(h), "bytes=")
	if h == "" || !found || strings.Contains(spec, ",") {
		return 0, size, false, true
	}
	a, b, found := strings.Cut(strings.TrimSpace(spec), "-")
	if !found {
		return 0, size, false, true
	}
	if a == "" { // son n bayt
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n < 0 {
			return 0, size, false, true
		}
		if n == 0 || size == 0 {
			return 0, 0, false, false
		}
		return max(0, size-n), size, true, true
	}
	s, err := strconv.ParseInt(a, 10, 64)
	if err != nil || s < 0 {
		return 0, size, false, true
	}
	e := size
	if b != "" {
		last, err := strconv.ParseInt(b, 10, 64)
		if err != nil || last < s {
			return 0, size, false, true
		}
		if last < size-1 { // so that last+1 does not overflow (bytes=0-9223372036854775807)
			e = last + 1
		}
	}
	if s >= size {
		return 0, 0, false, false
	}
	return s, e, true, true
}

// serve: GET/HEAD /internal/offsite-logs/{handle} - the token is in the X-QS-Fetch-Token header. The response is plain Parquet bytes (Range supported).
func (f *offsiteFetch) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	ff := f.files[r.PathValue("handle")]
	f.mu.Unlock()
	if ff == nil {
		http.NotFound(w, r)
		return
	}
	sum := sha256.Sum256([]byte(r.Header.Get(offsiteFetchHeader)))
	if subtle.ConstantTimeCompare(sum[:], ff.token[:]) != 1 || !f.now().Before(ff.expires) {
		writeJSONErrorLoc(w, http.StatusUnauthorized, L("yetkisiz", "unauthorized"))
		return
	}
	if st := ff.stats(); st.Corrupt != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("dosya bozuk", "file is corrupt")) // ClickHouse does not retry a 400
		return
	}
	size := ff.src.Size()
	start, end, partial, ok := parseByteRange(r.Header.Get("Range"), size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		writeJSONErrorLoc(w, http.StatusRequestedRangeNotSatisfiable, L("istenen aralık karşılanamıyor", "range not satisfiable"))
		return
	}
	ff.mu.Lock()
	ff.requests++
	if r.Method == http.MethodHead {
		ff.heads++
	} else if partial {
		ff.ranges++
	}
	ff.mu.Unlock()
	n := max(end-start, 0)
	buf := make([]byte, min(n, offsiteFetchPiece))
	// The first chunk is read before the header: a corrupt chunk returns a non-retried 400, a read error 502 (the response is not cut midway).
	if r.Method != http.MethodHead && n > 0 {
		if _, err := ff.src.ReadAt(buf, start); err != nil {
			ff.fail(err)
			if errors.Is(err, backup.ErrCorrupt) {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("dosya bozuk", "file is corrupt"))
			} else {
				writeJSONErrorLoc(w, http.StatusBadGateway, L("yedek konumu okunamadı", "backup location read failed"))
			}
			return
		}
	}
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(n, 10))
	h.Set("Cache-Control", "no-store")
	if partial {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, size))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	if r.Method == http.MethodHead || n == 0 {
		return
	}
	for off := start; off < end; {
		piece := buf[:min(int64(len(buf)), end-off)]
		if off != start {
			if _, err := ff.src.ReadAt(piece, off); err != nil {
				// The header has gone: the response is cut (Content-Length does not hold), ClickHouse counts the read as an error.
				ff.fail(err)
				panic(http.ErrAbortHandler)
			}
		}
		if _, err := w.Write(piece); err != nil {
			return // ClickHouse closed the connection (e.g. the query was cancelled)
		}
		ff.mu.Lock()
		ff.served += int64(len(piece))
		ff.mu.Unlock()
		off += int64(len(piece))
	}
}

// offsiteRangedResult is the result of the load with range reads.
type offsiteRangedResult int

const (
	offsiteRangedOK       offsiteRangedResult = iota
	offsiteRangedFailed                       // the file is skipped (corrupt, another key, or ClickHouse rejected it)
	offsiteRangedFallback                     // ClickHouse never reached the internal endpoint: the file is loaded with the body
)

// offsiteRangedHook: tests see the request counts of each range-read load.
var offsiteRangedHook func(file string, st offsiteFetchStats)

// restoreOffsiteRanged loads a log copy into ClickHouse with url() (range by range from the internal endpoint). insertHead is "INSERT ... SELECT ... FROM ",
// where is the dedup filter. If err returns (the backup location or ClickHouse could not be reached) the job is retried; failed is why the file
// was skipped.
func (s *BackupService) restoreOffsiteRanged(ctx context.Context, hc *qsdb.HTTPClient, fetch *offsiteFetch, dest backupdest.Destination, f string,
	keys [][]byte, insertHead, structure, where string) (offsiteRangedResult, string, error) {
	ro, ok := dest.(backupdest.RangeOpener)
	if !ok {
		return offsiteRangedFallback, "", nil
	}
	rf, err := ro.OpenRange(ctx, f)
	if err != nil {
		return 0, "", fmt.Errorf("%s okunamadı: %w", f, err) // the backup location is unreachable: retried
	}
	defer rf.Close()
	src, err := backup.OpenRandom(rf, rf.Size(), backup.PickKeyAt(rf, keys...))
	if err != nil {
		if fileCorrupt(err) {
			return offsiteRangedFailed, fmt.Sprintf("%s: açılamadı: %v", f, err), nil
		}
		return 0, "", fmt.Errorf("%s okunamadı: %w", f, err)
	}
	ff, token := fetch.add(src)
	defer fetch.remove(ff)
	q := insertHead + "url('" + ff.url + "', 'Parquet', '" + structure + "', headers('" + offsiteFetchHeader + "' = '" + token + "'))" + where
	err = hc.Exec(ctx, q, nil, offsiteRangeSettings)
	st := ff.stats()
	if offsiteRangedHook != nil {
		offsiteRangedHook(f, st)
	}
	switch {
	case err == nil:
		log.Printf("[backup] SFTP log copy uploaded with ranged reads: %s (%s, %d range requests)", f, humanBytes(st.Served), st.Ranges)
		return offsiteRangedOK, "", nil
	case st.Corrupt != nil && ctx.Err() == nil:
		return offsiteRangedFailed, fmt.Sprintf("%s: yüklenemedi: %v", f, st.Corrupt), nil
	case st.ReadErr != nil || ctx.Err() != nil || !qsdb.IsHTTPError(err):
		if st.ReadErr != nil {
			err = st.ReadErr
		}
		return 0, "", fmt.Errorf("%s ClickHouse'a yüklenemedi: %w", f, err) // a connection problem: retried
	case st.Requests == 0:
		log.Printf("[backup] could not reach the ClickHouse internal endpoint (%s), the log copies will be uploaded in the HTTP body: %v", fetch.addr, err)
		return offsiteRangedFallback, "", nil
	default:
		return offsiteRangedFailed, fmt.Sprintf("%s: yüklenemedi: %v", f, err), nil
	}
}
