// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updatechannel

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/patch"
)

var t0 = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

func testKey(t *testing.T) (ed25519.PrivateKey, *patch.TrustStore) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ts := patch.NewTrustStore()
	ts.Add("test", pub)
	return priv, ts
}

func art(path, arch, kind, minFrom string) Artifact {
	return Artifact{Path: path, SHA256: strings.Repeat("a", 64), Size: 100, Arch: arch, Kind: kind, MinFromVersion: minFrom}
}

// deltaArt: a delta package is applied only from the release it was produced from (min = max).
func deltaArt(path, arch, base string) Artifact {
	a := art(path, arch, "delta", base)
	a.MaxFromVersion = base
	return a
}

func sampleManifest() *Manifest {
	return &Manifest{Format: Format, Channel: "stable", Sequence: 7, IssuedAt: t0.Add(-time.Hour), ExpiresAt: t0.Add(30 * 24 * time.Hour),
		Releases: []Release{
			{Version: "2.1.0", ReleasedAt: t0, Artifacts: []Artifact{art("patches/2.1.0/full-amd64.qspatch", "amd64", "full", "2.0.0"), deltaArt("patches/2.1.0/delta-amd64.qspatch", "amd64", "2.0.5")}},
			{Version: "2.0.5", ReleasedAt: t0, Artifacts: []Artifact{art("patches/2.0.5/full-amd64.qspatch", "amd64", "full", "1.0.0")}},
		}}
}

func encode(t *testing.T, m *Manifest) []byte {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s, got nil", code)
	}
	if got := Code(err); got != code {
		t.Fatalf("expected code %s, got %s (%v)", code, got, err)
	}
}

func TestSignVerifyRoundTripAndTamper(t *testing.T) {
	priv, ts := testKey(t)
	raw := encode(t, sampleManifest())
	sig, err := Sign(priv, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyWith(ts, raw, sig); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// A manifest with a single byte changed.
	bad := bytes.Replace(raw, []byte(`"sequence":7`), []byte(`"sequence":9`), 1)
	_, err = VerifyWith(ts, bad, sig)
	wantCode(t, err, ErrCodeSignature)
	// Untrusted key.
	other, _ := testKey(t)
	sig2, _ := Sign(other, raw)
	_, err = VerifyWith(ts, raw, sig2)
	wantCode(t, err, ErrCodeUntrusted)
	// Revoked key.
	keyID, _, _ := ParseSignature(sig)
	ts.Revoke(keyID, "test")
	_, err = VerifyWith(ts, raw, sig)
	wantCode(t, err, ErrCodeUntrusted)
}

func TestPatchSignatureIsNotAChannelSignature(t *testing.T) {
	priv, ts := testKey(t)
	raw := encode(t, sampleManifest())
	// A signature made with the same key in the patch manifest context must not pass as a channel manifest.
	psig, err := patch.Sign(priv, raw)
	if err != nil {
		t.Fatal(err)
	}
	_, err = VerifyWith(ts, raw, psig)
	wantCode(t, err, ErrCodeSignature)
}

func TestParseRejectsUnsafeContent(t *testing.T) {
	for name, mut := range map[string]func(m *Manifest){
		"format":        func(m *Manifest) { m.Format = "qubesight-channel/2" },
		"dotdot":        func(m *Manifest) { m.Releases[0].Artifacts[0].Path = "patches/../../etc/passwd" },
		"absolute":      func(m *Manifest) { m.Releases[0].Artifacts[0].Path = "/patches/x.qspatch" },
		"other host":    func(m *Manifest) { m.Releases[0].Artifacts[0].Path = "https://evil.example/x.qspatch" },
		"scheme-rel":    func(m *Manifest) { m.Releases[0].Artifacts[0].Path = "//evil.example/x.qspatch" },
		"query":         func(m *Manifest) { m.Releases[0].Artifacts[0].Path = "patches/x.qspatch?y=1" },
		"oversize":      func(m *Manifest) { m.Releases[0].Artifacts[0].Size = MaxArtifactBytes + 1 },
		"zero size":     func(m *Manifest) { m.Releases[0].Artifacts[0].Size = 0 },
		"bad sha":       func(m *Manifest) { m.Releases[0].Artifacts[0].SHA256 = "XYZ" },
		"bad version":   func(m *Manifest) { m.Releases[0].Version = "v2.1.0" },
		"dup version":   func(m *Manifest) { m.Releases[1].Version = "2.1.0" },
		"min>=version":  func(m *Manifest) { m.Releases[0].Artifacts[0].MinFromVersion = "2.1.0" },
		"delta no max":  func(m *Manifest) { m.Releases[0].Artifacts[1].MaxFromVersion = "" },
		"edition":       func(m *Manifest) { m.Releases[0].Artifacts[0].Editions = []string{"gold"} },
		"deployment":    func(m *Manifest) { m.Releases[0].Artifacts[0].Deployments = []string{"k8s"} },
		"long validity": func(m *Manifest) { m.ExpiresAt = m.IssuedAt.Add(MaxValidity + time.Hour) },
		"no sequence":   func(m *Manifest) { m.Sequence = 0 },
		"channel name":  func(m *Manifest) { m.Channel = "Stable!" },
	} {
		m := sampleManifest()
		mut(m)
		if _, err := Parse(encode(t, m)); Code(err) != ErrCodeInvalid {
			t.Errorf("%s: expected channel_invalid, got %v", name, err)
		}
	}
	if _, err := Parse(bytes.Repeat([]byte(" "), MaxManifestBytes+1)); Code(err) != ErrCodeTooLarge {
		t.Errorf("oversized manifest: %v", err)
	}
	if _, err := Parse(append(encode(t, sampleManifest()), []byte(`{}`)...)); Code(err) != ErrCodeInvalid {
		t.Errorf("trailing data: %v", err)
	}
	// An unknown field is ignored (forward compatibility).
	raw := bytes.Replace(encode(t, sampleManifest()), []byte(`"format"`), []byte(`"future_field":1,"format"`), 1)
	if _, err := Parse(raw); err != nil {
		t.Fatalf("unknown field: %v", err)
	}
}

func TestAcceptFreshnessAndSequence(t *testing.T) {
	m := sampleManifest()
	raw := encode(t, m)
	if err := Accept(m, raw, "stable", Prev{}, t0); err != nil {
		t.Fatal(err)
	}
	wantCode(t, Accept(m, raw, "beta", Prev{}, t0), ErrCodeWrongChannel)
	wantCode(t, Accept(m, raw, "stable", Prev{}, m.ExpiresAt.Add(time.Second)), ErrCodeExpired)
	wantCode(t, Accept(m, raw, "stable", Prev{}, m.IssuedAt.Add(-2*time.Hour)), ErrCodeFuture)
	wantCode(t, Accept(m, raw, "stable", Prev{Channel: "stable", Sequence: 8}, t0), ErrCodeRollback)
	wantCode(t, Accept(m, raw, "stable", Prev{Channel: "stable", Sequence: 7, Digest: strings.Repeat("0", 64)}, t0), ErrCodeEquivocation)
	if err := Accept(m, raw, "stable", Prev{Channel: "stable", Sequence: 7, Digest: Digest(raw)}, t0); err != nil {
		t.Fatalf("same manifest again: %v", err)
	}
	if err := Accept(m, raw, "stable", Prev{Channel: "beta", Sequence: 99}, t0); err != nil {
		t.Fatalf("sequence of another channel must not block: %v", err)
	}
}

func TestSelect(t *testing.T) {
	env := Env{Installed: "2.0.5", Arch: "amd64", Edition: EditionEnterprise, Deployment: DeployCompose}
	m := sampleManifest()
	ch := Select(m, env, Prefs{})
	if ch.Candidate == nil || ch.Candidate.Release.Version != "2.1.0" || ch.Candidate.Artifact.Kind != "delta" {
		t.Fatalf("delta 2.1.0 expected, got %+v", ch.Candidate)
	}
	// A delta is applied only from 2.0.5: 2.0.3 and 2.0.7 get the full package (2.0.7 may not have the 2.0.5 layers).
	for _, v := range []string{"2.0.3", "2.0.7"} {
		env.Installed = v
		if ch = Select(m, env, Prefs{}); ch.Candidate == nil || ch.Candidate.Artifact.Kind != "full" || ch.Candidate.Release.Version != "2.1.0" {
			t.Fatalf("%s: full 2.1.0 expected, got %+v", v, ch.Candidate)
		}
	}
	// Never an older release or the same release.
	env.Installed = "2.1.0"
	if ch = Select(m, env, Prefs{}); ch.Candidate != nil || ch.Newest != "" {
		t.Fatalf("no candidate expected on 2.1.0, got %+v", ch)
	}
	env.Installed = "3.0.0"
	if ch = Select(m, env, Prefs{}); ch.Candidate != nil {
		t.Fatalf("downgrade selected: %+v", ch)
	}
	// Architecture mismatch.
	env = Env{Installed: "2.0.5", Arch: "arm64", Edition: EditionEnterprise, Deployment: DeployCompose}
	if ch = Select(m, env, Prefs{}); ch.Candidate != nil || ch.NewestBlocked != "no_artifact" {
		t.Fatalf("arm64 must not match amd64 artifacts: %+v", ch)
	}
	// Edition and installation kind.
	env.Arch = "amd64"
	m.Releases[0].Artifacts[0].Editions = []string{EditionEnterprise}
	m.Releases[0].Artifacts[1].Editions = []string{EditionEnterprise}
	m.Releases[0].Artifacts[0].Deployments = []string{DeployAWSAMI}
	env.Edition = EditionCommunity
	if ch = Select(m, env, Prefs{}); ch.Candidate != nil || ch.NewestBlocked != "no_artifact" {
		t.Fatalf("community edition got an enterprise-only artifact: %+v", ch)
	}
	env.Edition = EditionEnterprise
	if ch = Select(m, env, Prefs{}); ch.Candidate == nil || ch.Candidate.Artifact.Kind != "delta" {
		t.Fatalf("enterprise compose should get the delta: %+v", ch.Candidate)
	}
	env.Installed = "2.0.3" // delta not suitable; the full package is for aws-ami only
	if ch = Select(m, env, Prefs{}); ch.Candidate == nil || ch.Candidate.Release.Version != "2.0.5" || ch.NewestBlocked != "no_artifact" {
		t.Fatalf("multi-hop via 2.0.5 expected: %+v", ch)
	}
	env.Deployment = DeployAWSAMI
	if ch = Select(m, env, Prefs{}); ch.Candidate == nil || ch.Candidate.Release.Version != "2.1.0" {
		t.Fatalf("aws-ami should get 2.1.0 full: %+v", ch)
	}
	// Sabitleme ve atlama.
	if ch = Select(m, env, Prefs{Pinned: "2.0.9"}); ch.Candidate == nil || ch.Candidate.Release.Version != "2.0.5" || ch.NewestBlocked != "pinned" {
		t.Fatalf("pin: %+v", ch)
	}
	if ch = Select(m, env, Prefs{Skipped: []string{"2.1.0"}}); ch.Candidate == nil || ch.Candidate.Release.Version != "2.0.5" || ch.NewestBlocked != "skipped" {
		t.Fatalf("skip: %+v", ch)
	}
	if ch = Select(m, Env{Installed: "garbage", Arch: "amd64"}, Prefs{}); ch.Candidate != nil {
		t.Fatalf("unknown installed version must select nothing")
	}
}

func TestWindow(t *testing.T) {
	ist := time.FixedZone("IST", 3*3600)
	w, err := ParseWindow("mon,tue,wed,thu,fri,sat,sun", "03:00", 120)
	if err != nil {
		t.Fatal(err)
	}
	at := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, ist) } // 2026-11-10 Tuesday
	for _, c := range []struct {
		t  time.Time
		in bool
	}{{at(10, 2, 59), false}, {at(10, 3, 0), true}, {at(10, 4, 59), true}, {at(10, 5, 0), false}} {
		if got := w.Contains(c.t); got != c.in {
			t.Errorf("%s: contains=%v", c.t, got)
		}
	}
	if n := w.Next(at(10, 5, 30)); !n.Equal(at(11, 3, 0)) {
		t.Errorf("next after window: %s", n)
	}
	if n := w.Next(at(10, 3, 30)); !n.Equal(at(10, 3, 0)) {
		t.Errorf("next inside window must be its start: %s", n)
	}
	// Saturday 23:00 only, 3 hours: Sunday 01:00 is inside, Sunday 02:00 is outside; the first window after Tuesday is Saturday.
	w2, err := ParseWindow("sat", "23:00", 180)
	if err != nil {
		t.Fatal(err)
	}
	if !w2.Contains(at(15, 1, 0)) || w2.Contains(at(15, 2, 0)) || w2.Contains(at(15, 23, 30)) {
		t.Error("midnight-crossing window")
	}
	if n := w2.Next(at(10, 12, 0)); !n.Equal(at(14, 23, 0)) {
		t.Errorf("next saturday: %s", n)
	}
	if w2.DaysString() != "sat" || w2.StartString() != "23:00" {
		t.Error("formatting")
	}
	for _, bad := range [][3]string{{"", "03:00", "120"}, {"funday", "03:00", "120"}, {"mon", "3:00", "120"}, {"mon", "24:00", "120"}, {"mon", "03:00", "10"}} {
		n, _ := strconv.Atoi(bad[2])
		if _, err := ParseWindow(bad[0], bad[1], n); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	// Check interval +/-10%.
	if a, b := NextCheck(t0, 6*time.Hour, 0), NextCheck(t0, 6*time.Hour, 0.999); a.Sub(t0) < 5*time.Hour+24*time.Minute || b.Sub(t0) > 6*time.Hour+37*time.Minute {
		t.Errorf("jitter out of range: %s %s", a.Sub(t0), b.Sub(t0))
	}
}

// ---- HTTP ----

type channelServer struct {
	srv      *httptest.Server
	files    map[string][]byte
	cutAfter atomic.Int64 // >0: cut the response after this many bytes (once)
	noRange  bool
	redirect string
	gets     atomic.Int64
}

func newChannelServer(t *testing.T) *channelServer {
	cs := &channelServer{files: map[string][]byte{}}
	cs.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cs.gets.Add(1)
		if cs.redirect != "" && strings.HasSuffix(r.URL.Path, "manifest.json") {
			http.Redirect(w, r, cs.redirect, http.StatusFound)
			return
		}
		data, ok := cs.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		start := int64(0)
		if rg := r.Header.Get("Range"); rg != "" && !cs.noRange {
			start, _ = strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"), 10, 64)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(len(data)-int(start)))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		}
		body := data[start:]
		if n := cs.cutAfter.Swap(0); n > 0 && n < int64(len(body)) {
			_, _ = w.Write(body[:n])
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
				}
			}
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(cs.srv.Close)
	return cs
}

func (cs *channelServer) caPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cs.srv.Certificate().Raw}))
}

func (cs *channelServer) client(t *testing.T, ca string) *Client {
	t.Helper()
	c, err := NewClient(ClientConfig{BaseURL: cs.srv.URL + "/qs", CAPEM: ca, Idle: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFetchManifestNeedsTrustedTLSAndStaysOnHost(t *testing.T) {
	cs := newChannelServer(t)
	cs.files["/qs/channels/stable/manifest.json"] = []byte(`{"x":1}`)
	cs.files["/qs/channels/stable/manifest.sig"] = []byte(`{}`)
	// Without a custom root, the httptest certificate is not trusted.
	if _, _, err := cs.client(t, "").FetchManifest(context.Background(), "stable"); Code(err) != ErrCodeUnreachable {
		t.Fatalf("untrusted TLS must fail: %v", err)
	}
	c := cs.client(t, cs.caPEM())
	raw, sig, err := c.FetchManifest(context.Background(), "stable")
	if err != nil || string(raw) != `{"x":1}` || string(sig) != `{}` {
		t.Fatalf("fetch: %v %q %q", err, raw, sig)
	}
	// A redirect to another server is rejected.
	cs.redirect = "https://evil.example/manifest.json"
	if _, _, err := c.FetchManifest(context.Background(), "stable"); Code(err) != ErrCodeRedirect {
		t.Fatalf("cross-host redirect: %v", err)
	}
	// A redirect to the same server is allowed.
	cs.files["/qs/channels/stable/manifest2.json"] = []byte(`{"x":2}`)
	cs.redirect = cs.srv.URL + "/qs/channels/stable/manifest2.json"
	if raw, _, err := c.FetchManifest(context.Background(), "stable"); err != nil || string(raw) != `{"x":2}` {
		t.Fatalf("same-host redirect: %v %q", err, raw)
	}
	cs.redirect = ""
	// An oversized manifest.
	cs.files["/qs/channels/stable/manifest.json"] = bytes.Repeat([]byte("x"), MaxManifestBytes+1)
	if _, _, err := c.FetchManifest(context.Background(), "stable"); Code(err) != ErrCodeTooLarge {
		t.Fatalf("oversize: %v", err)
	}
	delete(cs.files, "/qs/channels/stable/manifest.json")
	if _, _, err := c.FetchManifest(context.Background(), "stable"); Code(err) != ErrCodeHTTP {
		t.Fatalf("404: %v", err)
	}
	// An unreachable channel.
	dead, _ := NewClient(ClientConfig{BaseURL: "https://127.0.0.1:1", ManifestTimeout: 2 * time.Second})
	if _, _, err := dead.FetchManifest(context.Background(), "stable"); Code(err) != ErrCodeUnreachable {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestConfigValidation(t *testing.T) {
	for _, bad := range []string{"http://updates.qubesight.io", "https://", "https://u:p@x.io", "https://x.io/?a=1", "ftp://x"} {
		if _, err := ValidateBaseURL(bad); err == nil {
			t.Errorf("base %q accepted", bad)
		}
	}
	if u, err := ValidateBaseURL("https://mirror.corp/qubesight/"); err != nil || u.String() != "https://mirror.corp/qubesight" {
		t.Errorf("mirror: %v %v", u, err)
	}
	for _, bad := range []string{"socks5://p:1080", "http://u:p@p:3128", "http://p:3128/x", "p:3128"} {
		if _, err := ValidateProxyURL(bad); err == nil {
			t.Errorf("proxy %q accepted", bad)
		}
	}
	if _, err := ParseCAPEM("not a pem"); err == nil {
		t.Error("garbage CA accepted")
	}
	c, _ := NewClient(ClientConfig{BaseURL: "https://u.example/base"})
	if _, err := c.URL("../x"); err == nil {
		t.Error("relative escape accepted")
	}
	if u, err := c.URL("patches/2.1.0/a.qspatch"); err != nil || u != "https://u.example/base/patches/2.1.0/a.qspatch" {
		t.Errorf("url: %s %v", u, err)
	}
}

func collect(dst *bytes.Buffer) func([]byte) error {
	return func(p []byte) error { dst.Write(p); return nil }
}

func TestDownloadResumesAndEnforcesSize(t *testing.T) {
	cs := newChannelServer(t)
	payload := make([]byte, 3<<20)
	_, _ = rand.Read(payload)
	cs.files["/qs/patches/2.1.0/p.qspatch"] = payload
	c := cs.client(t, cs.caPEM())
	var got bytes.Buffer
	cs.cutAfter.Store(1 << 20)
	err := c.Download(context.Background(), "patches/2.1.0/p.qspatch", "", 0, int64(len(payload)), collect(&got))
	if Code(err) != ErrCodeDownload || got.Len() == 0 || got.Len() >= len(payload) {
		t.Fatalf("cut download: err=%v got=%d", err, got.Len())
	}
	// Resumes from where it left off (Range).
	if err := c.Download(context.Background(), "patches/2.1.0/p.qspatch", "", int64(got.Len()), int64(len(payload)), collect(&got)); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatal("resumed bytes differ")
	}
	// A server without Range support: read from the start, skipped up to the offset.
	cs.noRange = true
	var tail bytes.Buffer
	if err := c.Download(context.Background(), "patches/2.1.0/p.qspatch", "", 1000, int64(len(payload)), collect(&tail)); err != nil || !bytes.Equal(tail.Bytes(), payload[1000:]) {
		t.Fatalf("no-range resume: %v", err)
	}
	cs.noRange = false
	// A file longer or shorter than the one in the manifest.
	if err := c.Download(context.Background(), "patches/2.1.0/p.qspatch", "", 0, int64(len(payload))-1, collect(&bytes.Buffer{})); Code(err) != ErrCodeSize {
		t.Fatalf("longer file: %v", err)
	}
	if err := c.Download(context.Background(), "patches/2.1.0/p.qspatch", "", 0, int64(len(payload))+1, collect(&bytes.Buffer{})); Code(err) != ErrCodeSize {
		t.Fatalf("shorter file: %v", err)
	}
	// The receiver's error stops the download.
	stop := errors.New("disk full")
	if err := c.Download(context.Background(), "patches/2.1.0/p.qspatch", "", 0, int64(len(payload)), func([]byte) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("sink error: %v", err)
	}
}

func TestDownloadIdleTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write(make([]byte, 10))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	c, err := NewClient(ClientConfig{BaseURL: srv.URL, CAPEM: ca, Idle: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = c.Download(context.Background(), "p.qspatch", "", 0, 1000, func([]byte) error { return nil })
	if Code(err) != ErrCodeDownload || time.Since(start) > 5*time.Second {
		t.Fatalf("stalled download must end with download_failed quickly: %v after %s", err, time.Since(start))
	}
}

func TestPublishSignAndVerifyDir(t *testing.T) {
	priv, ts := testKey(t)
	root := t.TempDir()
	pkg := []byte("fake package bytes")
	if err := os.MkdirAll(filepath.Join(root, "patches", "2.1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "patches", "2.1.0", "p.qspatch"), pkg, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pkg)
	m, err := LoadUnsigned(root, "stable")
	if err != nil {
		t.Fatal(err)
	}
	m.AddArtifact("2.1.0", "t", "n", t0, Artifact{Path: "patches/2.1.0/p.qspatch", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(pkg)), Arch: "amd64", Kind: "full", MinFromVersion: "2.0.0"})
	if _, err := SignAndWrite(root, m, priv, t0, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	hash := func(p string) (string, int64, error) {
		b, err := os.ReadFile(p)
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:]), int64(len(b)), err
	}
	got, _, err := VerifyDir(root, "stable", ts, t0, hash)
	if err != nil || got.Sequence != 1 {
		t.Fatalf("verify dir: %v %+v", err, got)
	}
	// Re-signing (heartbeat): the sequence increases, the validity is extended.
	m2, _ := LoadUnsigned(root, "stable")
	if _, err := SignAndWrite(root, m2, priv, t0.Add(24*time.Hour), 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	got, _, err = VerifyDir(root, "stable", ts, t0.Add(30*24*time.Hour+time.Hour), hash) // the first signature would have expired
	if err != nil || got.Sequence != 2 {
		t.Fatalf("resigned: %v", err)
	}
	// If a file changes, verification fails.
	if err := os.WriteFile(filepath.Join(root, "patches", "2.1.0", "p.qspatch"), []byte("tampered bytes!!!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := VerifyDir(root, "stable", ts, t0.Add(24*time.Hour), hash); err == nil {
		t.Fatal("tampered artifact passed")
	}
	_ = io.Discard
}

// 2.0.110: if the delta package was rejected on this installation (NoDelta), the same release's full package is selected; other releases' deltas are unaffected.
func TestSelectNoDeltaFallsBackToFull(t *testing.T) {
	env := Env{Installed: "2.0.5", Arch: "amd64", Edition: EditionEnterprise, Deployment: DeployCompose}
	m := sampleManifest()
	if ch := Select(m, env, Prefs{}); ch.Candidate == nil || ch.Candidate.Artifact.Kind != "delta" {
		t.Fatalf("delta expected without NoDelta, got %+v", ch.Candidate)
	}
	ch := Select(m, env, Prefs{NoDelta: []string{"2.1.0"}})
	if ch.Candidate == nil || ch.Candidate.Release.Version != "2.1.0" || ch.Candidate.Artifact.Kind != "full" || ch.NewestBlocked != "" {
		t.Fatalf("full 2.1.0 expected with NoDelta, got %+v", ch)
	}
	if ch := Select(m, env, Prefs{NoDelta: []string{"2.0.9"}}); ch.Candidate == nil || ch.Candidate.Artifact.Kind != "delta" {
		t.Fatalf("NoDelta of another version must not change the pick: %+v", ch.Candidate)
	}
}

// 2.0.110: delta packages are written to Deltas. 2.0.109 and earlier read only artifacts (unknown fields are ignored), so they see no delta there
// and get the full package; 2.0.110+ selects the delta and falls back to the full package if it is rejected (NoDelta).
func TestDeltasAreInvisibleToOldClients(t *testing.T) {
	m := &Manifest{Format: Format, Channel: "stable", Sequence: 21, IssuedAt: t0.Add(-time.Hour), ExpiresAt: t0.Add(30 * 24 * time.Hour)}
	m.AddArtifact("2.0.110", "t", "n", t0, art("patches/2.0.110/full.qspatch", "amd64", "full", "2.0.0"))
	m.AddArtifact("2.0.110", "", "", t0, deltaArt("patches/2.0.110/delta.qspatch", "amd64", "2.0.109"))
	raw := encode(t, m)
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	// What an old client sees: Release{version, ..., artifacts} (no deltas field).
	var old struct {
		Releases []struct {
			Version   string     `json:"version"`
			Artifacts []Artifact `json:"artifacts"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	for _, a := range old.Releases[0].Artifacts {
		if a.Kind == "delta" {
			t.Fatalf("delta visible to an old client: %+v", a)
		}
	}
	oldView := &Manifest{Releases: []Release{{Version: "2.0.110", Artifacts: old.Releases[0].Artifacts}}}
	env := Env{Installed: "2.0.109", Arch: "amd64", Edition: EditionEnterprise, Deployment: DeployAWSAMI}
	if ch := Select(oldView, env, Prefs{}); ch.Candidate == nil || ch.Candidate.Artifact.Kind != "full" {
		t.Fatalf("old client must get the full package: %+v", ch.Candidate)
	}
	if ch := Select(parsed, env, Prefs{}); ch.Candidate == nil || ch.Candidate.Artifact.Kind != "delta" {
		t.Fatalf("new client must prefer the delta: %+v", ch.Candidate)
	}
	if ch := Select(parsed, env, Prefs{NoDelta: []string{"2.0.110"}}); ch.Candidate == nil || ch.Candidate.Artifact.Kind != "full" {
		t.Fatalf("new client after a refused delta must get the full package: %+v", ch.Candidate)
	}
	// A delta only from the release it was produced from: 2.0.107 gets the full package.
	env.Installed = "2.0.107"
	if ch := Select(parsed, env, Prefs{}); ch.Candidate == nil || ch.Candidate.Artifact.Kind != "full" {
		t.Fatalf("2.0.107 must get the full package: %+v", ch.Candidate)
	}
	// When a delta that an old publisher wrote to artifacts is added again, it moves to Deltas (it is not listed twice).
	m.Releases[0].Artifacts = append(m.Releases[0].Artifacts, deltaArt("patches/2.0.110/old.qspatch", "amd64", "2.0.109"))
	m.AddArtifact("2.0.110", "", "", t0, deltaArt("patches/2.0.110/old.qspatch", "amd64", "2.0.109"))
	if len(m.Releases[0].Artifacts) != 1 || len(m.Releases[0].Deltas) != 2 {
		t.Fatalf("re-added delta not moved: %+v", m.Releases[0])
	}
}

func TestDeltasValidation(t *testing.T) {
	base := func() *Manifest {
		return &Manifest{Format: Format, Channel: "stable", Sequence: 1, IssuedAt: t0.Add(-time.Hour), ExpiresAt: t0.Add(24 * time.Hour),
			Releases: []Release{{Version: "2.0.110", ReleasedAt: t0, Artifacts: []Artifact{art("patches/2.0.110/full.qspatch", "amd64", "full", "2.0.0")},
				Deltas: []Artifact{deltaArt("patches/2.0.110/delta.qspatch", "amd64", "2.0.109")}}}}
	}
	if _, err := Parse(encode(t, base())); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	m := base()
	m.Releases[0].Artifacts = nil // delta only: old clients would reject the whole manifest with "package count 0"
	wantCode(t, func() error { _, err := Parse(encode(t, m)); return err }(), ErrCodeInvalid)
	m = base()
	m.Releases[0].Deltas[0] = art("patches/2.0.110/x.qspatch", "amd64", "full", "2.0.0")
	wantCode(t, func() error { _, err := Parse(encode(t, m)); return err }(), ErrCodeInvalid)
	m = base()
	m.Releases[0].Deltas[0].Path = m.Releases[0].Artifacts[0].Path
	wantCode(t, func() error { _, err := Parse(encode(t, m)); return err }(), ErrCodeInvalid)
	m = base()
	m.Releases[0].Deltas[0].MaxFromVersion = ""
	wantCode(t, func() error { _, err := Parse(encode(t, m)); return err }(), ErrCodeInvalid)
}
