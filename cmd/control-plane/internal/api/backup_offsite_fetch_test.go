// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/backup"
)

const fetchTestChunk = 1 << 20 // the chunk size of the backup package

func encryptForFetch(t *testing.T, plain, key []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc, err := backup.Encrypt(&buf, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enc.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fetchTestServer opens the internal endpoint only on 127.0.0.1 (the test client connects instead of ClickHouse).
func fetchTestServer(t *testing.T) *offsiteFetch {
	t.Helper()
	t.Setenv("QUBESIGHT_CH_FETCH_LISTEN", "127.0.0.1")
	t.Setenv("QUBESIGHT_CH_FETCH_HOST", "")
	f, err := startOffsiteFetch("127.0.0.1:8123")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func fetchReq(t *testing.T, method, url, token, rng string) (*http.Response, []byte, error) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	if token != "" {
		req.Header.Set(offsiteFetchHeader, token)
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(resp.Body)
	return resp, body, rerr
}

// Internal endpoint: HEAD reports the size and range support (ClickHouse url() reads Parquet like a file only this way), Range requests give exactly those
// bytes with 206 (those crossing chunk boundaries, the last n bytes, open-ended), a rangeless GET gives the whole file, a range outside the file 416.
func TestOffsiteFetchServesRangesOfDecryptedFile(t *testing.T) {
	key := backup.KeyFromSecret([]byte("fetch-test"))
	plain := make([]byte, 3*fetchTestChunk+777)
	_, _ = rand.Read(plain)
	file := encryptForFetch(t, plain, key)
	src, err := backup.OpenRandom(bytes.NewReader(file), int64(len(file)), key)
	if err != nil {
		t.Fatal(err)
	}
	f := fetchTestServer(t)
	if host, _, _ := net.SplitHostPort(f.addr); host != "127.0.0.1" {
		t.Fatalf("iç uç yalnız verilen adreste dinlemeli: %s", f.addr)
	}
	ff, token := f.add(src)
	if !strings.HasPrefix(ff.url, "http://127.0.0.1:") || strings.Contains(ff.url, token) {
		t.Fatalf("adres ClickHouse'un ulaştığı yeri göstermeli ve belirteci içermemeli: %s", ff.url)
	}

	resp, body, _ := fetchReq(t, http.MethodHead, ff.url, token, "")
	if resp.StatusCode != 200 || resp.Header.Get("Accept-Ranges") != "bytes" || resp.ContentLength != int64(len(plain)) || len(body) != 0 {
		t.Fatalf("HEAD: %d %q %d", resp.StatusCode, resp.Header.Get("Accept-Ranges"), resp.ContentLength)
	}
	size := int64(len(plain))
	for _, c := range []struct {
		rng        string
		start, end int64 // [start, end)
	}{
		{"bytes=0-99", 0, 100},
		{"bytes=1048570-1048585", fetchTestChunk - 6, fetchTestChunk + 10},
		{"bytes=100-2500000", 100, 2500001},
		{"bytes=3145000-", 3145000, size},
		{"bytes=-65536", size - 65536, size},
		{"bytes=5-" + strconv.FormatInt(size+1000, 10), 5, size},
	} {
		resp, body, err := fetchReq(t, http.MethodGet, ff.url, token, c.rng)
		if err != nil || resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, plain[c.start:c.end]) {
			t.Fatalf("%s: %d %d bayt %v", c.rng, resp.StatusCode, len(body), err)
		}
		if want := fmt.Sprintf("bytes %d-%d/%d", c.start, c.end-1, size); resp.Header.Get("Content-Range") != want {
			t.Fatalf("%s: Content-Range %q, beklenen %q", c.rng, resp.Header.Get("Content-Range"), want)
		}
	}
	resp, body, err = fetchReq(t, http.MethodGet, ff.url, token, "")
	if err != nil || resp.StatusCode != 200 || !bytes.Equal(body, plain) {
		t.Fatalf("bütün dosya: %d %d %v", resp.StatusCode, len(body), err)
	}
	resp, _, _ = fetchReq(t, http.MethodGet, ff.url, token, "bytes="+strconv.FormatInt(size, 10)+"-")
	if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes */%d", size) {
		t.Fatalf("dosya dışı aralık: %d %q", resp.StatusCode, resp.Header.Get("Content-Range"))
	}
	if st := ff.stats(); st.Requests != 8 || st.Heads != 1 || st.Ranges != 6 || st.Corrupt != nil || st.ReadErr != nil {
		t.Fatalf("istek sayıları: %+v", st)
	}
	// Empty file: size 0, a rangeless GET an empty body.
	empty := encryptForFetch(t, nil, key)
	esrc, err := backup.OpenRandom(bytes.NewReader(empty), int64(len(empty)), key)
	if err != nil || esrc.Size() != 0 {
		t.Fatalf("boş dosya: %v", err)
	}
	ef, etok := f.add(esrc)
	if resp, body, err := fetchReq(t, http.MethodGet, ef.url, etok, ""); err != nil || resp.StatusCode != 200 || len(body) != 0 || resp.ContentLength != 0 {
		t.Fatalf("boş dosya GET: %d %d %v", resp.StatusCode, len(body), err)
	}
}

// Nothing is read with no token, a wrong one, another file's or an expired token; a removed file 404; only GET/HEAD.
func TestOffsiteFetchRequiresTheFilesOwnToken(t *testing.T) {
	key := backup.KeyFromSecret([]byte("fetch-test"))
	mk := func(s string) *backup.RandomReader {
		file := encryptForFetch(t, []byte(strings.Repeat(s, 1000)), key)
		r, err := backup.OpenRandom(bytes.NewReader(file), int64(len(file)), key)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	f := fetchTestServer(t)
	a, tokA := f.add(mk("a"))
	b, tokB := f.add(mk("b"))
	if tokA == tokB || a.handle == b.handle || len(tokA) < 64 {
		t.Fatal("her dosyanın kendi adı ve güçlü belirteci olmalı")
	}
	for name, tok := range map[string]string{"yok": "", "yanlış": strings.Repeat("0", 64), "başka dosyanın": tokB, "önek": tokA[:32]} {
		resp, body, _ := fetchReq(t, http.MethodGet, a.url, tok, "bytes=0-9")
		if resp.StatusCode != http.StatusUnauthorized || bytes.Contains(body, []byte("aaaa")) {
			t.Fatalf("%s belirteç reddedilmeli: %d %q", name, resp.StatusCode, body)
		}
	}
	// The token does not come in the URL: a token in the query string is not accepted.
	if resp, _, _ := fetchReq(t, http.MethodGet, a.url+"?token="+tokA, "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("URL'deki belirteç kabul edilmemeli: %d", resp.StatusCode)
	}
	if resp, body, _ := fetchReq(t, http.MethodGet, a.url, tokA, "bytes=0-9"); resp.StatusCode != 206 || string(body) != "aaaaaaaaaa" {
		t.Fatalf("doğru belirteç: %d %q", resp.StatusCode, body)
	}
	resp, _, _ := fetchReq(t, http.MethodPost, a.url, tokA, "")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", resp.StatusCode)
	}
	// When the time expires the token is invalid.
	f.now = func() time.Time { return time.Now().Add(offsiteFetchTTL + time.Minute) }
	if resp, _, _ := fetchReq(t, http.MethodGet, b.url, tokB, "bytes=0-9"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("süresi dolmuş belirteç: %d", resp.StatusCode)
	}
	f.now = time.Now
	f.remove(a)
	if resp, _, _ := fetchReq(t, http.MethodGet, a.url, tokA, "bytes=0-9"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("kaldırılan dosya: %d", resp.StatusCode)
	}
	if resp, _, _ := fetchReq(t, http.MethodGet, strings.TrimSuffix(b.url, b.handle), tokB, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("dosya adı olmadan: %d", resp.StatusCode)
	}
	// After closing there is no endpoint.
	f.Close()
	if _, err := http.Get(b.url); err == nil {
		t.Fatal("kapanan uç bağlantı kabul etmemeli")
	}
}

// A tampered chunk: if the first chunk of the range is corrupt the response is a non-retried 400; if the corrupt chunk is in the middle of the response the response is cut (an incomplete
// body, the client sees an error). The file is marked corrupt, later requests get 400; ranges before the sound chunks could still be read.
func TestOffsiteFetchRejectsTamperedChunks(t *testing.T) {
	key := backup.KeyFromSecret([]byte("fetch-test"))
	plain := make([]byte, 3*fetchTestChunk+10)
	_, _ = rand.Read(plain)
	file := encryptForFetch(t, plain, key)
	file[24+(4+fetchTestChunk+16)*2+4+500] ^= 0x01 // the 3rd chunk (index 2)
	f := fetchTestServer(t)

	src, err := backup.OpenRandom(bytes.NewReader(file), int64(len(file)), key)
	if err != nil {
		t.Fatal(err)
	}
	ff, tok := f.add(src)
	if resp, body, err := fetchReq(t, http.MethodGet, ff.url, tok, "bytes=0-99"); err != nil || resp.StatusCode != 206 || !bytes.Equal(body, plain[:100]) {
		t.Fatalf("sağlam parça: %d %v", resp.StatusCode, err)
	}
	// Corrupt in the middle: a range starting at chunk 0 and extending to chunk 2 is cut.
	resp, body, err := fetchReq(t, http.MethodGet, ff.url, tok, "bytes=0-"+strconv.Itoa(3*fetchTestChunk-1))
	if resp.StatusCode != 206 || err == nil || len(body) >= 3*fetchTestChunk || len(body) > 2*fetchTestChunk {
		t.Fatalf("bozuk parça yanıtı kesmeli: %d %d bayt %v", resp.StatusCode, len(body), err)
	}
	st := ff.stats()
	if !errors.Is(st.Corrupt, backup.ErrCorrupt) || st.ReadErr != nil {
		t.Fatalf("dosya bozuk işaretlenmeli: %+v", st)
	}
	if resp, _, _ := fetchReq(t, http.MethodGet, ff.url, tok, "bytes=0-99"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bozuk dosyaya sonraki istek 400 almalı: %d", resp.StatusCode)
	}

	// A range whose first chunk is corrupt: 400 without sending the header.
	src2, _ := backup.OpenRandom(bytes.NewReader(file), int64(len(file)), key)
	ff2, tok2 := f.add(src2)
	if resp, _, _ := fetchReq(t, http.MethodGet, ff2.url, tok2, "bytes="+strconv.Itoa(2*fetchTestChunk+10)+"-"+strconv.Itoa(2*fetchTestChunk+20)); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bozuk parçayla başlayan aralık 400 almalı: %d", resp.StatusCode)
	}
	if !errors.Is(ff2.stats().Corrupt, backup.ErrCorrupt) || !fileCorrupt(ff2.stats().Corrupt) {
		t.Fatal("bozulma dosyanın kendisine yazılmalı")
	}
}

// A chunk that cannot be read from the backup location (the connection dropped) does not count as corruption: 502 returns, the job is retried.
func TestOffsiteFetchSourceReadErrorIsRetryable(t *testing.T) {
	key := backup.KeyFromSecret([]byte("fetch-test"))
	plain := make([]byte, 2*fetchTestChunk+10)
	file := encryptForFetch(t, plain, key)
	src := &flakyReaderAt{r: bytes.NewReader(file)}
	rr, err := backup.OpenRandom(src, int64(len(file)), key)
	if err != nil {
		t.Fatal(err)
	}
	f := fetchTestServer(t)
	ff, tok := f.add(rr)
	src.fail = true
	if resp, _, _ := fetchReq(t, http.MethodGet, ff.url, tok, "bytes=0-99"); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("okuma hatası 502 olmalı: %d", resp.StatusCode)
	}
	if st := ff.stats(); st.Corrupt != nil || st.ReadErr == nil || fileCorrupt(st.ReadErr) {
		t.Fatalf("okuma hatası bozulma sayılmamalı: %+v", st)
	}
	src.fail = false
	if resp, _, _ := fetchReq(t, http.MethodGet, ff.url, tok, "bytes=0-99"); resp.StatusCode != 206 {
		t.Fatalf("bağlantı dönünce okunmalı: %d", resp.StatusCode)
	}
}

type flakyReaderAt struct {
	r    io.ReaderAt
	fail bool
}

func (f *flakyReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if f.fail {
		return 0, errors.New("SFTP bağlantısı koptu")
	}
	return f.r.ReadAt(p, off)
}

func TestParseByteRange(t *testing.T) {
	for _, c := range []struct {
		h                string
		size, start, end int64
		partial, ok      bool
	}{
		{"", 100, 0, 100, false, true},
		{"bytes=0-0", 100, 0, 1, true, true},
		{"bytes=10-19", 100, 10, 20, true, true},
		{"bytes=90-", 100, 90, 100, true, true},
		{"bytes=90-500", 100, 90, 100, true, true},
		{"bytes=-10", 100, 90, 100, true, true},
		{"bytes=-500", 100, 0, 100, true, true},
		{"bytes=100-", 100, 0, 0, false, false},
		{"bytes=-0", 100, 0, 0, false, false},
		{"bytes=-5", 0, 0, 0, false, false},
		{"bytes=0-1,5-6", 100, 0, 100, false, true}, // a multiple range is ignored
		{"items=0-1", 100, 0, 100, false, true},
		{"bytes=x-1", 100, 0, 100, false, true},
		{"bytes=5-1", 100, 0, 100, false, true},
		{"bytes=0-9223372036854775807", 100, 0, 100, true, true}, // last+1 does not overflow
		{"bytes=99-99", 100, 99, 100, true, true},
	} {
		s, e, p, ok := parseByteRange(c.h, c.size)
		if s != c.start || e != c.end || p != c.partial || ok != c.ok {
			t.Fatalf("%q/%d: %d %d %v %v", c.h, c.size, s, e, p, ok)
		}
	}
}

// The address to listen on: if not given by hand the local address of the path to ClickHouse; the name reported to ClickHouse can be given separately.
func TestOffsiteFetchAddrs(t *testing.T) {
	t.Setenv("QUBESIGHT_CH_FETCH_LISTEN", "")
	t.Setenv("QUBESIGHT_CH_FETCH_HOST", "")
	listen, adv, err := offsiteFetchAddrs("127.0.0.1:8123")
	if err != nil || listen != "127.0.0.1:0" || adv != "127.0.0.1" {
		t.Fatalf("yol adresi: %s %s %v", listen, adv, err)
	}
	t.Setenv("QUBESIGHT_CH_FETCH_LISTEN", "127.0.0.1:18555")
	t.Setenv("QUBESIGHT_CH_FETCH_HOST", "host.docker.internal")
	if listen, adv, err = offsiteFetchAddrs("127.0.0.1:8123"); err != nil || listen != "127.0.0.1:18555" || adv != "host.docker.internal" {
		t.Fatalf("elle verilen: %s %s %v", listen, adv, err)
	}
	t.Setenv("QUBESIGHT_CH_FETCH_LISTEN", "0.0.0.0")
	t.Setenv("QUBESIGHT_CH_FETCH_HOST", "")
	if _, _, err = offsiteFetchAddrs("127.0.0.1:8123"); err == nil {
		t.Fatal("her yerde dinleyip ClickHouse'a 0.0.0.0 bildirilemez")
	}
}
