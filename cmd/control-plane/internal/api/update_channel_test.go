// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/releasekeys"
	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/testutil"
	"github.com/qubesight/control-plane/internal/updateauth"
	"github.com/qubesight/control-plane/internal/updatechannel"
	"github.com/qubesight/control-plane/internal/updater"
)

// ---- bellek deposu ----

type memChannelStore struct {
	mu     sync.Mutex
	s      ChannelSettings
	st     channelState
	events []ChannelEvent
}

func (m *memChannelStore) Load(context.Context) (ChannelSettings, channelState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, _ := json.Marshal(m.st)
	var st channelState
	_ = json.Unmarshal(b, &st)
	return m.s, st, nil
}
func (m *memChannelStore) SaveSettings(_ context.Context, s ChannelSettings, pw *string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pw != nil {
		s.proxyPasswordEnc = *pw
	} else {
		s.proxyPasswordEnc = m.s.proxyPasswordEnc
	}
	m.s = s
	return nil
}
func (m *memChannelStore) SaveState(_ context.Context, st channelState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st = st
	return nil
}
func (m *memChannelStore) AddEvent(_ context.Context, ev ChannelEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, ev)
	return nil
}
func (m *memChannelStore) Events(context.Context, int) ([]ChannelEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]ChannelEvent(nil), m.events...), nil
}

// ---- real update service (upload + staging are real; Docker and the run are imitated) ----

type channelDocker struct{ updater.DockerAPI }

func (channelDocker) Ping(context.Context) (updater.Info, error) {
	return updater.Info{Arch: runtime.GOARCH}, nil
}
func (channelDocker) Replicas(context.Context, string) ([]updater.Replica, error) { return nil, nil }

type channelRig struct {
	t            *testing.T
	edgeCfg      *updateauth.Config
	schemaTarget int      // publish: manifest schema target (0 = none)
	editions     []string // publish: artifact editions (nil = all)
	dir          string
	envFile      string
	priv         ed25519.PrivateKey
	licPriv      ed25519.PrivateKey
	root         string // kanal dizini
	edge         *httptest.Server
	caPEM        string
	cutOnce      atomic.Int64
	edgeGets     atomic.Int64
	chanDown     atomic.Bool  // manifest requests 502 (the channel is temporarily broken), packages still download
	runState     atomic.Value // result of the fake run
	runs         atomic.Int64
	updURL       string
	upd          channelUpdater
	store        *memChannelStore
	ch           *updateChannel
	now          time.Time
	staged       func() []string
	rejectAll    bool
	lastPatch    atomic.Value // patch id of the last started run
}

func newChannelRig(t *testing.T, installed string) *channelRig {
	t.Helper()
	channelRetryPause = 10 * time.Millisecond
	r := &channelRig{t: t, dir: t.TempDir()}
	stack := filepath.Join(r.dir, "stack")
	_ = os.MkdirAll(stack, 0o755)
	r.envFile = filepath.Join(stack, ".env")
	_ = os.WriteFile(r.envFile, []byte("QUBESIGHT_VERSION="+installed+"\n"), 0o600)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	r.priv = priv
	lpub, lpriv, _ := ed25519.GenerateKey(rand.Reader)
	r.licPriv = lpriv
	trust := patch.NewTrustStore()
	trust.Add("channel-test", pub)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := updater.OpenStore(filepath.Join(r.dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	eng := updater.NewEngine(ctx, updater.Config{StackDir: stack, Limits: patch.Limits{MaxPackageBytes: 1 << 30}}, st, channelDocker{}, nil, trust)
	ups, err := updater.OpenUploads(st.UploadsDir(), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	real := (&updater.Server{Eng: eng, Token: "chan-token", MaxUpload: 1 << 30, Uploads: ups}).Handler()
	r.runState.Store("succeeded")
	// The run (blue/green) is imitated here: on success .env switches to the new version (as the update service does).
	lastPatch := &r.lastPatch
	lastPatch.Store("")
	updSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/v1/runs":
			var b struct {
				PatchID  string `json:"patch_id"`
				Operator string `json:"operator"`
			}
			_ = json.NewDecoder(req.Body).Decode(&b)
			if b.Operator != channelOperator {
				t.Errorf("run operator %q", b.Operator)
			}
			r.runs.Add(1)
			lastPatch.Store(b.PatchID)
			writeJSON(w, http.StatusAccepted, map[string]any{"id": "r-20261110030000-ab12", "state": "running"})
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/runs/"):
			state := r.runState.Load().(string)
			errMsg := map[bool]string{true: "", false: "canary failed"}[state == "succeeded"]
			// A delta package (whose id ends with "-delta") cannot find the unchanged layers on this fake server: like the update service's pre-check it
			// rejects without touching anything (a server installed from a cloud image).
			if rec, _ := eng.Patch(req.Context(), lastPatch.Load().(string)); rec != nil && strings.HasSuffix(rec.Verification.Manifest.ID, "-delta") {
				state = "rolled_back"
				errMsg = "preflight: " + patch.ErrBaseLayerMissing.Error() + ": qubesight/control-plane:x needs 3 layers that no local qubesight/control-plane image has (a1, b2, c3); install the full patch instead of the delta patch"
			}
			if state == "succeeded" {
				rec, _ := eng.Patch(req.Context(), lastPatch.Load().(string))
				if rec != nil {
					_ = os.WriteFile(r.envFile, []byte("QUBESIGHT_VERSION="+rec.Verification.Manifest.Version+"\n"), 0o600)
				}
			}
			writeJSONExact(w, http.StatusOK, map[string]any{"run": map[string]any{"id": "r-20261110030000-ab12", "state": state, "error": errMsg}}) // the update service's own (English) response: it does not go through the api mapping
		case req.Method == http.MethodGet && req.URL.Path == "/v1/history" && r.runs.Load() > 0:
			// When the administrator starts it manually (the channel state does not know) the run is found in the history.
			writeJSON(w, http.StatusOK, []map[string]any{{"run_id": "r-20261110030000-ab12", "patch_id": lastPatch.Load().(string)}})
		default:
			real.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(updSrv.Close)
	r.updURL = updSrv.URL
	p := &patchAdmin{base: updSrv.URL, token: "chan-token", client: &http.Client{Timeout: time.Minute}}
	r.upd = updaterHTTP{p: p}
	r.staged = func() []string {
		recs, _ := eng.Patches(context.Background())
		var ids []string
		for _, x := range recs {
			ids = append(ids, x.Verification.Manifest.Version)
		}
		return ids
	}

	// Channel: fake CloudFront (packages with a signed URL) + authoriser (test licence key).
	r.root = filepath.Join(r.dir, "channel")
	cf, _ := rsa.GenerateKey(rand.Reader, 2048)
	ks := license.NewTrustedKeyStore()
	_ = ks.AddPublicKey(releasekeys.ID(lpub), lpub)
	var edgeH http.Handler
	r.edge = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.chanDown.Load() && strings.HasPrefix(req.URL.Path, "/channels/") {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		if strings.HasPrefix(req.URL.Path, "/patches/") {
			// The interruption applies to the first full download after the request that reads the head (first MiB).
			if g := r.edgeGets.Add(1); g >= 2 && r.cutOnce.Load() > 0 {
				n := r.cutOnce.Swap(0)
				rec := httptest.NewRecorder()
				edgeH.ServeHTTP(rec, req)
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes()[:min(int(n), rec.Body.Len())])
				if hj, ok := w.(http.Hijacker); ok {
					if c, _, err := hj.Hijack(); err == nil {
						c.Close()
					}
				}
				return
			}
		}
		edgeH.ServeHTTP(w, req)
	}))
	t.Cleanup(r.edge.Close)
	r.edgeCfg = &updateauth.Config{LicenseKeys: ks, KeyPairID: "KTEST", SigningKey: cf, Resource: r.edge.URL + "/patches/*", TTL: time.Hour,
		Community: updateauth.NewCommunityConfig(updateauth.NewMemoryLimiter())}
	edgeH = updateauth.MockEdge(r.root, r.edge.URL, r.edgeCfg, &cf.PublicKey, nil)
	r.caPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.edge.Certificate().Raw}))

	r.store = &memChannelStore{s: defaultChannelSettings()}
	r.store.s.BaseURL, r.store.s.CAPEM, r.store.s.Policy = r.edge.URL, r.caPEM, channelPolicyAuto
	a := &Assurance{}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	r.ch = a.newUpdateChannel(r.upd)
	r.ch.store = r.store
	r.ch.entitled = func() bool { return true }
	// 2026-11-10 03:30 local time: inside the default window (03:00 + 2 hours).
	r.now = time.Date(2026, 11, 10, 3, 30, 0, 0, time.Local)
	r.ch.now = func() time.Time { return r.now }
	r.ch.rnd = func() float64 { return 0.5 }
	r.ch.proof = func(context.Context) (updateauth.Proof, error) {
		tok, err := license.SignTokenKID(r.licPriv, releasekeys.ID(r.licPriv.Public().(ed25519.PublicKey)), license.LicenseClaims{LicenseID: "QS-T", CustomerID: "acme",
			Edition: "enterprise", IssuedAt: time.Now().Add(-time.Hour).Unix(), ExpiresAt: time.Now().Add(24 * time.Hour).Unix()})
		return updateauth.Proof{Type: "license", License: tok}, err
	}
	return r
}

// publish builds a real signed patch package for the version and adds it to the channel (the manifest is signed with the test key).
func (r *channelRig) publish(version, minFrom string, sizeMB int) (pkgPath string, sum string) {
	r.t.Helper()
	return r.publishKind(version, minFrom, "", "full", sizeMB)
}

// publishKind is like publish; if kind is "delta" the package is added as a delta package with min=max=maxFrom (its id ends with "-delta").
func (r *channelRig) publishKind(version, minFrom, maxFrom, kind string, sizeMB int) (pkgPath string, sum string) {
	r.t.Helper()
	img := filepath.Join(r.dir, "img-"+version+"-"+kind+".tar")
	f, _ := os.Create(img)
	_, _ = io.CopyN(f, rand.Reader, int64(sizeMB)<<20)
	f.Close()
	id, suffix := version+"-ch", ""
	if kind == "delta" {
		id, suffix = version+"-delta", "-delta"
	}
	m := patch.Manifest{ID: id, Version: version, Title: "Channel " + version, MinInstalled: minFrom, Architecture: runtime.GOARCH, RollbackSafe: true,
		Schema: func() patch.SchemaSpec {
			if r.schemaTarget > 0 {
				return patch.SchemaSpec{Policy: patch.PolicyExpandOnly, Target: r.schemaTarget}
			}
			return patch.SchemaSpec{Policy: patch.PolicyNone}
		}(),
		Services: []patch.ServiceSpec{{Name: "control-plane", Strategy: patch.ServicePolicy["control-plane"][0],
			Image: patch.ImageSpec{Ref: patch.RepoFor("control-plane") + ":" + version, ID: "sha256:" + strings.Repeat("0", 64), File: "payload/images/control-plane.tar"}}}}
	rel := "patches/" + version + "/qubesight-" + version + "-" + runtime.GOARCH + suffix + ".qspatch"
	pkgPath = filepath.Join(r.root, filepath.FromSlash(rel))
	_ = os.MkdirAll(filepath.Dir(pkgPath), 0o755)
	out, _ := os.Create(pkgPath)
	if _, err := patch.Build(out, patch.BuildInput{Manifest: m, Sources: map[string]string{"payload/images/control-plane.tar": img}}, r.priv); err != nil {
		r.t.Fatal(err)
	}
	out.Close()
	data, _ := os.ReadFile(pkgPath)
	s := sha256.Sum256(data)
	sum = hex.EncodeToString(s[:])
	cm, err := updatechannel.LoadUnsigned(r.root, "stable")
	if err != nil {
		r.t.Fatal(err)
	}
	cm.DownloadAuth = "v1/authorize"
	cm.AddArtifact(version, "Channel "+version, "notes", time.Now(), updatechannel.Artifact{Path: rel, SHA256: sum, Size: int64(len(data)), Arch: runtime.GOARCH,
		Kind: kind, MinFromVersion: minFrom, MaxFromVersion: maxFrom, Editions: r.editions})
	if _, err := updatechannel.SignAndWrite(r.root, cm, r.priv, r.now.Add(-time.Minute), 30*24*time.Hour); err != nil {
		r.t.Fatal(err)
	}
	return pkgPath, sum
}

func (r *channelRig) tick() channelState {
	r.ch.tick(context.Background())
	_, st, _ := r.store.Load(context.Background())
	return st
}

func (r *channelRig) installed() string {
	b, _ := os.ReadFile(r.envFile)
	return strings.TrimSpace(strings.TrimPrefix(string(b), "QUBESIGHT_VERSION="))
}

func TestUpdateChannelDetectsDownloadsVerifiesAndAppliesInWindow(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 20)
	// The first download breaks after 3 MiB: it must continue from where it stopped (Range) in the same round.
	r.cutOnce.Store(3 << 20)
	st := r.tick()
	if !st.LastCheckOK || st.Available == nil || st.Available.Version != "2.1.0" {
		t.Fatalf("check: %+v", st)
	}
	if st.Download.State != "staged" || st.Download.PatchID == "" {
		t.Fatalf("download: %+v", st.Download)
	}
	if g := r.edgeGets.Load(); g != 3 { // head (1 MiB) + broken download + download continuing from where it stopped
		t.Fatalf("expected head + cut + resumed request, got %d", g)
	}
	if got := r.staged(); len(got) != 1 || got[0] != "2.1.0" {
		t.Fatalf("staged in updater: %v", got)
	}
	if st.Apply.State != "running" || r.runs.Load() != 1 || st.Attempts["2.1.0"] != 1 {
		t.Fatalf("apply in window: %+v runs=%d", st.Apply, r.runs.Load())
	}
	st = r.tick()
	if st.Apply.State != "succeeded" || r.installed() != "2.1.0" || st.Available != nil {
		t.Fatalf("result: %+v installed=%s", st.Apply, r.installed())
	}
	// No new version: the next check downloads nothing, runs nothing.
	r.now = r.now.Add(2 * time.Minute)
	time.Sleep(1600 * time.Millisecond) // the update service's state cache (1.5 s); in reality rounds are 30 s apart
	before := r.edgeGets.Load()
	st = r.tick()
	if st.Available != nil || r.runs.Load() != 1 || r.edgeGets.Load() != before || st.Installed != "2.1.0" {
		t.Fatalf("after update: %+v runs=%d gets=%d/%d", st, r.runs.Load(), r.edgeGets.Load(), before)
	}
}

func TestUpdateChannelWaitsForWindowAndHonoursPolicy(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 2)
	r.now = time.Date(2026, 11, 10, 14, 0, 0, 0, time.Local) // outside the window
	st := r.tick()
	if st.Download.State != "staged" || r.runs.Load() != 0 {
		t.Fatalf("outside window: download yes, apply no: %+v runs=%d", st.Download, r.runs.Load())
	}
	// notify: nothing is downloaded.
	r2 := newChannelRig(t, "2.0.0")
	r2.publish("2.1.0", "2.0.0", 2)
	r2.store.s.Policy = channelPolicyNotify
	st = r2.tick()
	if st.Available == nil || st.Download.State != "" || len(r2.staged()) != 0 || r2.edgeGets.Load() != 0 {
		t.Fatalf("notify must only report: %+v", st)
	}
	// download: downloaded, not applied (even inside the window).
	r2.store.s.Policy = channelPolicyDownload
	r2.store.st.CheckRequested = true
	st = r2.tick()
	if st.Download.State != "staged" || r2.runs.Load() != 0 {
		t.Fatalf("download policy: %+v runs=%d", st.Download, r2.runs.Load())
	}
	// off: nothing.
	r3 := newChannelRig(t, "2.0.0")
	r3.publish("2.1.0", "2.0.0", 1)
	r3.store.s.Policy = channelPolicyOff
	if st = r3.tick(); st.LastCheckAt != nil {
		t.Fatalf("off must not check: %+v", st)
	}
	// Community: nothing.
	r4 := newChannelRig(t, "2.0.0")
	r4.publish("2.1.0", "2.0.0", 1)
	r4.ch.entitled = func() bool { return false }
	if st = r4.tick(); st.LastCheckAt != nil {
		t.Fatalf("community must not check: %+v", st)
	}
}

func TestUpdateChannelRejectsTamperingDowngradeAndReplay(t *testing.T) {
	// If the manifest changes after signing.
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 1)
	mp := filepath.Join(r.root, "channels", "stable", "manifest.json")
	b, _ := os.ReadFile(mp)
	_ = os.WriteFile(mp, []byte(strings.Replace(string(b), `"2.0.0"`, `"1.0.0"`, 1)), 0o644)
	st := r.tick()
	if st.LastCheckOK || st.LastErrorCode != updatechannel.ErrCodeSignature || st.Available != nil || r.edgeGets.Load() != 0 {
		t.Fatalf("tampered manifest: %+v", st)
	}

	// If the package changes after the manifest (same size): the update service's verifier rejects it, nothing is prepared, nothing is run.
	r = newChannelRig(t, "2.0.0")
	pkg, _ := r.publish("2.1.0", "2.0.0", 2)
	data, _ := os.ReadFile(pkg)
	data[len(data)/2] ^= 0xff
	_ = os.WriteFile(pkg, data, 0o644)
	st = r.tick()
	if st.Download.State != "failed" || len(r.staged()) != 0 || r.runs.Load() != 0 {
		t.Fatalf("tampered package: %+v staged=%v", st.Download, r.staged())
	}

	// Downgrade: installed 2.2.0, 2.1.0 in the channel -> nothing is selected.
	r = newChannelRig(t, "2.2.0")
	r.publish("2.1.0", "2.0.0", 1)
	st = r.tick()
	if !st.LastCheckOK || st.Available != nil || r.edgeGets.Load() != 0 || r.runs.Load() != 0 {
		t.Fatalf("downgrade: %+v", st)
	}

	// Replay of an old manifest (the sequence goes backwards).
	r = newChannelRig(t, "2.0.0")
	r.store.s.Policy = channelPolicyNotify
	r.publish("2.1.0", "2.0.0", 1)
	old := map[string][]byte{}
	for _, n := range []string{"manifest.json", "manifest.sig"} {
		old[n], _ = os.ReadFile(filepath.Join(r.root, "channels", "stable", n))
	}
	r.publish("2.2.0", "2.0.0", 1)
	if st = r.tick(); st.Sequence != 2 || st.Available.Version != "2.2.0" {
		t.Fatalf("new manifest: %+v", st)
	}
	for n, v := range old {
		_ = os.WriteFile(filepath.Join(r.root, "channels", "stable", n), v, 0o644)
	}
	r.store.st.CheckRequested = true
	if st = r.tick(); st.LastErrorCode != updatechannel.ErrCodeRollback || st.Sequence != 2 {
		t.Fatalf("replayed manifest: %+v", st)
	}
}

func TestUpdateChannelNeedsEntitlementAndSurvivesUnreachableChannel(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 1)
	good := r.ch.proof
	r.ch.proof = func(context.Context) (updateauth.Proof, error) {
		return updateauth.Proof{Type: "license", License: "not-a-license"}, nil
	}
	r.store.s.Policy = channelPolicyDownload
	st := r.tick()
	if st.Download.State != "failed" || st.Download.ErrorCode != updatechannel.ErrCodeNotEntitled || len(r.staged()) != 0 {
		t.Fatalf("no entitlement: %+v", st.Download)
	}
	// A Turkish error message does not leak into the English event text (2.0.107 cloud test).
	var dl *ChannelEvent
	for i := range r.store.events {
		if r.store.events[i].Kind == "download" && r.store.events[i].Outcome == "failure" {
			dl = &r.store.events[i]
		}
	}
	if dl == nil || !strings.HasPrefix(dl.MessageEN, "Download of 2.1.0 failed: the channel server did not authorize the download") ||
		strings.ContainsAny(dl.MessageEN, "çğıöşüÇĞİÖŞÜ") || !strings.Contains(dl.Message, "indirilemedi") {
		t.Fatalf("download failure event: %+v", dl)
	}
	// Licence fixed: the round does not retry before the wait time is over; the administrator's "Check now" removes the wait time.
	r.ch.proof = good
	if st = r.tick(); st.Download.State != "failed" || r.edgeGets.Load() != 0 {
		t.Fatalf("retried before retry_at: %+v", st.Download)
	}
	r.store.st.CheckRequested = true
	if st = r.tick(); st.Download.State != "staged" {
		t.Fatalf("manual check must retry the download: %+v", st.Download)
	}

	r = newChannelRig(t, "2.0.0")
	r.store.s.BaseURL = "https://127.0.0.1:1"
	st = r.tick()
	if st.LastCheckOK || st.LastErrorCode != updatechannel.ErrCodeUnreachable || st.Available != nil || r.runs.Load() != 0 || r.installed() != "2.0.0" {
		t.Fatalf("unreachable: %+v", st)
	}
	if st.NextCheckAt == nil || st.NextCheckAt.Sub(r.now) > 31*time.Minute {
		t.Fatalf("retry soon after a failed check: %v", st.NextCheckAt)
	}
}

func TestUpdateChannelFailedApplyRetriesOnceInNextWindow(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 1)
	r.runState.Store("rolled_back")
	r.tick() // check, download, start
	st := r.tick()
	if st.Apply.State != "rolled_back" || st.Attempts["2.1.0"] != 1 || st.Failures["2.1.0"] == "" {
		t.Fatalf("first failure: %+v", st)
	}
	// Not retried in the same window.
	r.now = r.now.Add(10 * time.Minute)
	r.tick()
	if r.runs.Load() != 1 {
		t.Fatalf("retried in the same window: %d", r.runs.Load())
	}
	// Ertesi gece bir kez daha.
	r.now = r.now.Add(24 * time.Hour)
	r.tick()
	st = r.tick()
	if r.runs.Load() != 2 || st.Attempts["2.1.0"] != 2 {
		t.Fatalf("second attempt: runs=%d %+v", r.runs.Load(), st.Attempts)
	}
	// Third night: no longer tried automatically.
	r.now = r.now.Add(24 * time.Hour)
	r.tick()
	r.tick()
	if r.runs.Load() != 2 {
		t.Fatalf("a version failing twice must not be retried automatically: runs=%d", r.runs.Load())
	}
	failedEvents := 0
	for _, e := range r.store.events {
		if e.Kind == "apply" && e.Outcome == "failure" {
			failedEvents++
		}
	}
	if failedEvents != 2 {
		t.Fatalf("failure events: %d", failedEvents)
	}
}

func TestValidateChannelSettings(t *testing.T) {
	good := defaultChannelSettings()
	if err := validateChannelSettings(&good); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*ChannelSettings){
		"policy":   func(s *ChannelSettings) { s.Policy = "yolo" },
		"http":     func(s *ChannelSettings) { s.BaseURL = "http://updates.qubesight.io" },
		"interval": func(s *ChannelSettings) { s.CheckIntervalMinutes = 5 },
		"window":   func(s *ChannelSettings) { s.WindowStart = "25:00" },
		"pin":      func(s *ChannelSettings) { s.PinnedVersion = "latest" },
		"skip":     func(s *ChannelSettings) { s.SkippedVersions = []string{"x"} },
		"proxy":    func(s *ChannelSettings) { s.ProxyURL = "socks5://p:1080" },
		"ca":       func(s *ChannelSettings) { s.CAPEM = "garbage" },
		"user":     func(s *ChannelSettings) { s.ProxyUsername = "a:b" },
	} {
		s := defaultChannelSettings()
		mut(&s)
		if err := validateChannelSettings(&s); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// TestPgChannelStoreRoundTrip: migration 060 (the default policy is "auto" in a new database), settings/state/history in PostgreSQL; the proxy password changes only
// when given and is stored encrypted.
func TestPgChannelStoreRoundTrip(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	st := pgChannelStore{db: func() *sql.DB { return db }}
	s, state, err := st.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Migration 060 writes "auto" for a fresh database; without a licence (and until an admin saves) the effective policy is "notify" (2.0.140).
	if s.Policy != channelPolicyNotify || s.BaseURL != updatechannel.DefaultBaseURL || s.WindowStart != "03:00" || s.Channel != "stable" {
		t.Fatalf("fresh unlicensed install defaults: %+v", s)
	}
	capabilities.EnterpriseForTest(t)
	if s2, _, err := st.Load(ctx); err != nil || s2.Policy != channelPolicyAuto {
		t.Fatalf("fresh licensed install keeps the migration default: %+v %v", s2, err)
	}
	enc, err := secrets.Encrypt("proxy-secret")
	if err != nil {
		t.Fatal(err)
	}
	s.Policy, s.ProxyURL, s.ProxyUsername, s.SkippedVersions, s.UpdatedBy = channelPolicyDownload, "http://proxy.corp:3128", "svc", []string{"2.1.0"}, "alice"
	if err := st.SaveSettings(ctx, s, &enc); err != nil {
		t.Fatal(err)
	}
	s.Policy = channelPolicyNotify
	if err := st.SaveSettings(ctx, s, nil); err != nil { // parola verilmedi: korunur
		t.Fatal(err)
	}
	got, _, err := st.Load(ctx)
	if err != nil || got.Policy != channelPolicyNotify || !got.HasProxyPassword || got.proxyPasswordEnc != enc || len(got.SkippedVersions) != 1 || got.UpdatedAt == nil {
		t.Fatalf("settings: %+v %v", got, err)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), enc) || strings.Contains(string(b), "proxy-secret") {
		t.Fatal("the proxy password must never be serialized")
	}
	state.Sequence, state.Attempts = 7, map[string]int{"2.1.0": 1}
	if err := st.SaveState(ctx, state); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := st.AddEvent(ctx, ChannelEvent{At: time.Now(), Kind: "check", Outcome: "info", Message: "m", MessageEN: "m", Actor: "system"}); err != nil {
			t.Fatal(err)
		}
	}
	_, state2, _ := st.Load(ctx)
	evs, err := st.Events(ctx, 2)
	if state2.Sequence != 7 || state2.Attempts["2.1.0"] != 1 || err != nil || len(evs) != 2 {
		t.Fatalf("state/events: %+v %d %v", state2, len(evs), err)
	}
}

// After a security error or after the accepted manifest has expired, a previously selected version is not downloaded/applied; only on a reachability
// error (the channel is temporarily unavailable) is a ready package still applied in the window.
func TestUpdateChannelHoldsAfterSecurityErrorOrExpiry(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.store.s.Policy = channelPolicyNotify
	r.publish("2.1.0", "2.0.0", 1)
	if st := r.tick(); st.Available == nil {
		t.Fatalf("candidate expected: %+v", st)
	}
	// The manifest is altered (signature error), then the policy is set to auto: nothing is downloaded.
	mp := filepath.Join(r.root, "channels", "stable", "manifest.json")
	b, _ := os.ReadFile(mp)
	_ = os.WriteFile(mp, []byte(strings.Replace(string(b), "notes", "notez", 1)), 0o644)
	r.store.s.Policy = channelPolicyAuto
	r.store.st.CheckRequested = true
	if st := r.tick(); st.LastErrorCode != updatechannel.ErrCodeSignature || st.Download.State != "" || r.edgeGets.Load() != 0 || r.runs.Load() != 0 {
		t.Fatalf("must hold after a signature error: %+v", st)
	}
	// Reachability error (manifest 502): the candidate of the previously accepted, unexpired manifest is downloaded and applied in the window.
	r.chanDown.Store(true)
	r.store.st.CheckRequested = true
	st := r.tick()
	if st.LastErrorCode != updatechannel.ErrCodeHTTP || st.Download.State != "staged" || r.runs.Load() != 1 {
		t.Fatalf("transient error must not block an already accepted candidate: %+v runs=%d", st, r.runs.Load())
	}
	// Expired manifest: nothing is done.
	r2 := newChannelRig(t, "2.0.0")
	r2.store.s.Policy = channelPolicyNotify
	r2.publish("2.1.0", "2.0.0", 1)
	r2.tick()
	r2.store.s.Policy = channelPolicyAuto
	r2.now = r2.now.Add(31 * 24 * time.Hour)
	if st := r2.tick(); st.Download.State != "" || r2.runs.Load() != 0 {
		t.Fatalf("expired manifest must not drive downloads: %+v", st)
	}
}

// A version installed outside the channel (manual upload / qs-apply-patch) drops the pending candidate immediately: the screen does not keep saying "will be applied in the maintenance window"
// and when the window opens the same version is not applied again (2.0.101 lab installation).
func TestUpdateChannelDropsCandidateInstalledOutsideChannel(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 2)
	inWindow := r.now
	r.now = time.Date(2026, 11, 10, 14, 0, 0, 0, time.Local) // outside the window: downloaded, not applied
	st := r.tick()
	if st.Available == nil || st.Available.Version != "2.1.0" || st.Download.State != "staged" || r.runs.Load() != 0 {
		t.Fatalf("staged outside window: %+v runs=%d", st, r.runs.Load())
	}
	// The administrator installs the same version manually; it is not yet time for the next channel check.
	_ = os.WriteFile(r.envFile, []byte("QUBESIGHT_VERSION=2.1.0\n"), 0o600)
	time.Sleep(1600 * time.Millisecond) // the update service's state cache
	r.now = inWindow
	if st.NextCheckAt == nil || !r.now.Before(*st.NextCheckAt) {
		r.store.st.NextCheckAt = ptrTime(r.now.Add(time.Hour))
	}
	st = r.tick()
	if st.Available != nil || st.Download.State != "" || st.Installed != "2.1.0" || r.runs.Load() != 0 {
		t.Fatalf("candidate must be dropped without a run: %+v runs=%d", st, r.runs.Load())
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestDropSupersededAvailable(t *testing.T) {
	mk := func(av, dl string) channelState {
		return channelState{Installed: "2.0.0", Newest: av, Available: &channelAvailable{Version: av}, Download: channelDownload{Version: dl, State: "staged", PatchID: "p"}}
	}
	// Equal version: it drops, the download record is cleared.
	st := mk("2.0.101", "2.0.101")
	if !dropSupersededAvailable(&st, "2.0.101") || st.Available != nil || st.Download.State != "" || st.Installed != "2.0.101" || st.Newest != "" {
		t.Fatalf("equal: %+v", st)
	}
	// A newer one is installed: it drops.
	st = mk("2.0.101", "2.0.101")
	if !dropSupersededAvailable(&st, "2.0.102") || st.Available != nil {
		t.Fatalf("newer installed: %+v", st)
	}
	// The candidate is newer: untouched (numeric comparison: 2.0.101 > 2.0.99).
	st = mk("2.0.101", "2.0.101")
	if dropSupersededAvailable(&st, "2.0.99") || st.Available == nil || st.Download.State != "staged" || st.Installed != "2.0.0" {
		t.Fatalf("newer candidate must stay: %+v", st)
	}
	// Unreadable version: untouched.
	st = mk("2.0.101", "2.0.101")
	if dropSupersededAvailable(&st, "dev") || st.Available == nil {
		t.Fatalf("unparsable installed: %+v", st)
	}
	// The record of the download in progress is kept (only the candidate drops).
	st = mk("2.0.101", "2.0.101")
	st.Download.State = "downloading"
	if !dropSupersededAvailable(&st, "2.0.101") || st.Download.State != "downloading" {
		t.Fatalf("downloading kept: %+v", st)
	}
}

func TestChannelErrTextEN(t *testing.T) {
	e := &updatechannel.Error{Code: updatechannel.ErrCodeNotEntitled, Msg: "kanal sunucusu indirme yetkisi vermedi (not_marketplace): …", Reason: "not_marketplace"}
	if got := channelErrTextEN(e); got != "the channel server did not authorize the download (licence proof or community request refused) (not_marketplace)" {
		t.Fatalf("not entitled: %q", got)
	}
	// The reason from the server is added only if it is [a-z0-9_] only (no free text from outside enters the message).
	e.Reason = "x <script>"
	if got := channelErrTextEN(e); strings.Contains(got, "<script") {
		t.Fatalf("unsafe reason echoed: %q", got)
	}
	if got := channelErrTextEN(errors.New("boom")); got != "unexpected error" {
		t.Fatalf("plain error: %q", got)
	}
	for _, c := range []string{updatechannel.ErrCodeUnreachable, updatechannel.ErrCodeExpired, updatechannel.ErrCodeForbidden} {
		if got := channelErrTextEN(&updatechannel.Error{Code: c, Msg: "Türkçe"}); got == "unexpected error" || strings.Contains(got, "Türkçe") {
			t.Fatalf("%s: %q", c, got)
		}
	}
}

// 2.0.110: when the delta package is rejected in the pre-check (the unchanged layers are not in the local images: AMI/Azure/offline package installation)
// the controller downloads and applies the full package in the same round; it is not counted as an attempt, the version is not tried with delta again.
func TestUpdateChannelFallsBackToFullWhenDeltaIsRefused(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 3)
	r.publishKind("2.1.0", "2.0.0", "2.0.0", "delta", 1)
	// A clock that advances like a real clock (+1 ms on every read): the time taken at the start of the round is older than fallbackToFull's NextCheckAt.
	// A test with a fixed clock could not see that the full package was left to the next round (2.0.110 AWS: after ~30 s; fixed in 2.0.111).
	var ticks atomic.Int64
	r.ch.now = func() time.Time { return r.now.Add(time.Duration(ticks.Add(1)) * time.Millisecond) }
	st := r.tick() // check -> delta is selected, downloaded, apply starts
	if st.Available == nil || st.Available.Kind != "delta" || st.Apply.Kind != "delta" || st.Apply.State != "running" || r.runs.Load() != 1 {
		t.Fatalf("delta first: avail=%+v apply=%+v runs=%d", st.Available, st.Apply, r.runs.Load())
	}
	time.Sleep(1600 * time.Millisecond) // the update service's state cache
	st = r.tick()                       // delta rejected -> full package in the same round: check, download, apply
	if !slices.Contains(st.DeltaRefused, "2.1.0") {
		t.Fatalf("delta refusal not remembered: %+v", st)
	}
	if st.Available == nil || st.Available.Kind != "full" || st.Download.State != "staged" {
		t.Fatalf("full package expected after the refusal: avail=%+v dl=%+v", st.Available, st.Download)
	}
	if st.Apply.Kind != "full" || st.Apply.State != "running" || r.runs.Load() != 2 || st.Attempts["2.1.0"] != 1 {
		t.Fatalf("full apply in the same window, refused delta not counted: apply=%+v runs=%d attempts=%v", st.Apply, r.runs.Load(), st.Attempts)
	}
	if len(st.Failures) != 0 {
		t.Fatalf("a refused delta is not a failure: %v", st.Failures)
	}
	// The prepared delta package was deleted; only the full package remains.
	if got := r.staged(); len(got) != 1 || got[0] != "2.1.0" {
		t.Fatalf("staged after fallback: %v", got)
	}
	st = r.tick()
	if st.Apply.State != "succeeded" || r.installed() != "2.1.0" {
		t.Fatalf("full apply result: %+v installed=%s", st.Apply, r.installed())
	}
	var fallbackEvent bool
	for _, e := range r.store.events {
		if e.Kind == "apply" && e.Outcome == "info" && strings.Contains(e.MessageEN, "full package will be downloaded and applied instead") {
			fallbackEvent = true
		}
		if e.Kind == "apply" && e.Outcome == "failure" {
			t.Fatalf("no failure event expected: %+v", e)
		}
	}
	if !fallbackEvent {
		t.Fatalf("fallback event missing: %+v", r.store.events)
	}
	// When the installed version passes it, the list is cleared.
	r.now = r.now.Add(2 * time.Minute)
	time.Sleep(1600 * time.Millisecond)
	if st = r.tick(); len(st.DeltaRefused) != 0 {
		t.Fatalf("delta_refused not pruned after install: %v", st.DeltaRefused)
	}
}

// 2.0.114 (H1): "Apply now" starts the delta package prepared by the channel directly through the patch API; the channel state does not know about it. A rejected delta package
// moves to the full package here too: the prepared delta is deleted, the full package is downloaded and applied without looking at the policy/maintenance window (the administrator wanted to apply anyway);
// the event and the audit record say why the full package was used.
func TestUpdateChannelManualApplyOfRefusedDeltaFallsBackToFull(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.store.s.Policy = channelPolicyDownload // no automatic apply: download only
	r.publish("2.1.0", "2.0.0", 3)
	r.publishKind("2.1.0", "2.0.0", "2.0.0", "delta", 1)
	var ticks atomic.Int64
	r.ch.now = func() time.Time { return r.now.Add(time.Duration(ticks.Add(1)) * time.Millisecond) }
	st := r.tick()
	if st.Available == nil || st.Available.Kind != "delta" || st.Download.State != "staged" || st.Apply.State != "" || r.runs.Load() != 0 {
		t.Fatalf("delta staged only: %+v %+v", st.Available, st.Download)
	}
	// The administrator presses "Apply now": the patch API starts it directly (st.Apply stays empty).
	r.runs.Add(1)
	r.lastPatch.Store(st.Download.PatchID)
	time.Sleep(1600 * time.Millisecond)
	st = r.tick() // rejected -> move to the full package, download, FORCE apply
	if !slices.Contains(st.DeltaRefused, "2.1.0") || st.Available == nil || st.Available.Kind != "full" {
		t.Fatalf("full expected after manual refusal: %+v %v", st.Available, st.DeltaRefused)
	}
	if st.Apply.Kind != "full" || st.Apply.State != "running" || st.Apply.Reason != "delta_fallback_full" || r.runs.Load() != 2 || st.ForceApply != "" {
		t.Fatalf("forced full apply: apply=%+v runs=%d force=%q", st.Apply, r.runs.Load(), st.ForceApply)
	}
	if len(st.Failures) != 0 {
		t.Fatalf("not a failure: %v", st.Failures)
	}
	var usedFull bool
	for _, e := range r.store.events {
		if e.Kind == "apply" && strings.Contains(e.MessageEN, "the full package is used") {
			usedFull = true
		}
	}
	if !usedFull {
		t.Fatalf("event saying the full package was used is missing: %+v", r.store.events)
	}
	if st = r.tick(); st.Apply.State != "succeeded" || r.installed() != "2.1.0" {
		t.Fatalf("result: %+v", st.Apply)
	}
}

// If there is no full package in the manifest: the error text says to upload the full patch from Patch Management, automatic apply does not start.
func TestUpdateChannelRefusedDeltaWithoutFullArtifactSaysUpload(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.store.s.Policy = channelPolicyDownload
	r.publish("2.1.0", "2.0.5", 3) // a full package exists but is not suitable for this installation (2.0.0)
	r.publishKind("2.1.0", "2.0.0", "2.0.0", "delta", 1)
	var ticks atomic.Int64
	r.ch.now = func() time.Time { return r.now.Add(time.Duration(ticks.Add(1)) * time.Millisecond) }
	st := r.tick()
	r.runs.Add(1)
	r.lastPatch.Store(st.Download.PatchID)
	time.Sleep(1600 * time.Millisecond)
	st = r.tick()
	if st.Available != nil || st.ForceApply != "" || r.runs.Load() != 1 || st.Failures["2.1.0"] == "" {
		t.Fatalf("no full artifact: %+v runs=%d failures=%v", st.Available, r.runs.Load(), st.Failures)
	}
	var said bool
	for _, e := range r.store.events {
		if e.Outcome == "failure" && strings.Contains(e.MessageEN, "Upload the full patch in Settings -> Patch Management") {
			said = true
		}
	}
	if !said {
		t.Fatalf("upload hint missing: %+v", r.store.events)
	}
}

func TestDeltaRefusedError(t *testing.T) {
	for msg, want := range map[string]bool{
		"preflight: " + patch.ErrBaseLayerMissing.Error() + ": x":           true,
		"load_images: x; install the full patch instead of the delta patch": true,
		"canary failed": false,
		"":              false,
	} {
		if got := deltaRefusedError(msg); got != want {
			t.Errorf("%q: %v", msg, got)
		}
	}
	if got := pruneDeltaRefused([]string{"2.0.109", "2.0.110", "2.0.111"}, "2.0.110"); !slices.Equal(got, []string{"2.0.111"}) {
		t.Errorf("prune: %v", got)
	}
}

// 2.0.115 D1: if the prepared package is deleted or the publisher changes the package of the same version (full <-> delta), the old package is not reused; the package is downloaded again.
func TestUpdateChannelRedownloadsAStagedPackageThatWasDeletedOrReplaced(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.store.s.Policy = channelPolicyDownload
	r.publish("2.1.0", "2.0.0", 2)
	st := r.tick()
	if st.Download.State != "staged" || st.Download.PatchID == "" {
		t.Fatalf("download: %+v", st.Download)
	}
	firstGets := r.edgeGets.Load()
	// 1) the prepared package was deleted manually: in the next round the same package is downloaded again (new id), the state stays ready
	if err := r.upd.DeletePatch(context.Background(), st.Download.PatchID); err != nil {
		t.Fatal(err)
	}
	st = r.tick()
	if st.Download.State != "staged" || len(r.staged()) != 1 || r.edgeGets.Load() <= firstGets {
		t.Fatalf("silinen paket yeniden indirilmeli: %+v staged=%v gets=%d/%d", st.Download, r.staged(), r.edgeGets.Load(), firstGets)
	}
	// 2) the publisher replaced the same version with a delta package (like a channel change): the old full package is not used
	r.publishKind("2.1.0", "2.0.0", "2.0.0", "delta", 1)
	r.store.st.CheckRequested = true
	r.now = r.now.Add(time.Minute)
	st = r.tick()
	if st.Available == nil || st.Available.Kind != "delta" || st.Download.State != "staged" {
		t.Fatalf("fark paketi seçilmeli ve indirilmeli: avail=%+v dl=%+v", st.Available, st.Download)
	}
	id, _, _, _ := r.upd.StagedBySHA(context.Background(), st.Available.SHA256)
	if id == "" || id != st.Download.PatchID {
		t.Fatalf("hazırlanan paket bildirgedeki paket olmalı: %q vs %q", id, st.Download.PatchID)
	}
}

type notFoundRunUpdater struct{ channelUpdater }

func (notFoundRunUpdater) StartRun(context.Context, string) (string, error) {
	return "", &updatechannel.Error{Code: "not_found", Msg: "not_found: patch missing"}
}

// If the package is missing at apply time (not_found) the attempt is not consumed; the state is reset and the package is downloaded again in the next round.
func TestUpdateChannelMissingPackageAtApplyDoesNotBurnAnAttempt(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 1)
	r.ch.upd = notFoundRunUpdater{r.upd}
	st := r.tick()
	if st.Attempts["2.1.0"] != 0 || st.Apply.State != "" || st.Download.State != "" {
		t.Fatalf("deneme tüketilmemeli, durum sıfırlanmalı: attempts=%v apply=%+v dl=%+v", st.Attempts, st.Apply, st.Download)
	}
	if len(st.Failures) != 0 {
		t.Fatalf("başarısızlık kaydı olmamalı: %v", st.Failures)
	}
}

type activeRunUpdater struct{ channelUpdater }

func (a activeRunUpdater) Installed(ctx context.Context) (string, bool, error) {
	v, _, err := a.channelUpdater.Installed(ctx)
	return v, true, err
}

// 2.0.129: when the administrator presses "Apply now" and an update is running (the package is consumed) the channel does not try to download the package again: no false
// "download failed" row is left in the history.
func TestUpdateChannelDoesNotRedownloadWhileARunIsActive(t *testing.T) {
	r := newChannelRig(t, "2.0.0")
	r.store.s.Policy = channelPolicyDownload
	r.publish("2.1.0", "2.0.0", 2)
	st := r.tick()
	if st.Download.State != "staged" {
		t.Fatalf("download: %+v", st.Download)
	}
	gets := r.edgeGets.Load()
	if err := r.upd.DeletePatch(context.Background(), st.Download.PatchID); err != nil { // the package was consumed during the run
		t.Fatal(err)
	}
	r.ch.upd = activeRunUpdater{r.upd}
	st = r.tick()
	if r.edgeGets.Load() != gets || st.Download.State == "failed" || st.Download.State == "downloading" {
		t.Fatalf("çalışma sürerken yeniden indirilmemeli: %+v gets=%d/%d", st.Download, r.edgeGets.Load(), gets)
	}
}

// 2.0.130 (lab 2.0.129 test, defect 14): after a manual patch is applied the channel card must show the running version as "Installed version", not the stale recorded value (even if there is no
// pending candidate), without waiting for the next check.
func TestChannelStatusReportsLiveInstalledVersion(t *testing.T) {
	r := newChannelRig(t, "2.0.128")
	st := r.tick()
	if st.Installed != "2.0.128" {
		t.Fatalf("ilk denetim: %+v", st.Installed)
	}
	// The administrator applied 2.0.129 manually: the update service changes .env, the channel has not checked yet.
	if err := os.WriteFile(r.envFile, []byte("QUBESIGHT_VERSION=2.0.129\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1600 * time.Millisecond) // the update service's state cache
	a := r.ch.a
	a.channel = r.ch
	rec := httptest.NewRecorder()
	a.handleChannelGet(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/patches/channel", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		State struct {
			Installed string `json:"installed"`
		} `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.State.Installed != "2.0.129" {
		t.Fatalf("kurulu sürüm çalışan sürüm olmalı: %q", out.State.Installed)
	}
}

// 2.0.140: an install WITHOUT a licence takes updates from the channel with the anonymous community proof.
func communityProof(id string) func(context.Context) (updateauth.Proof, error) {
	return func(context.Context) (updateauth.Proof, error) {
		return updateauth.Proof{Type: "community", DeploymentID: id}, nil
	}
}

func TestUpdateChannelCommunityInstallDownloadsAndAppliesWithoutLicence(t *testing.T) {
	capabilities.SetLicenseCheck(func() bool { return false })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 1)
	r.ch.proof = communityProof("qsi-communityinstall01")
	r.store.s.Policy = channelPolicyAuto
	if env := r.ch.env(context.Background(), "2.0.0"); env.Edition != updatechannel.EditionCommunity {
		t.Fatalf("edition without a licence: %q", env.Edition)
	}
	st := r.tick()
	if st.Download.State != "staged" || st.Apply.State != "running" || r.runs.Load() != 1 {
		t.Fatalf("community install did not download and start the apply in the window: %+v / %+v", st.Download, st.Apply)
	}
	if st = r.tick(); st.Apply.State != "succeeded" || r.installed() != "2.1.0" {
		t.Fatalf("result: %+v installed=%s", st.Apply, r.installed())
	}
}

// A release published for Enterprise only stays invisible to an unlicensed install, one published for everybody (no editions, the
// default of publish-channel.sh) is offered to both, and an Enterprise install keeps seeing both.
func TestUpdateChannelEditionsDecideWhoSeesARelease(t *testing.T) {
	check := func(licensed bool, editions []string) bool {
		capabilities.SetLicenseCheck(func() bool { return licensed })
		t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
		r := newChannelRig(t, "2.0.0")
		r.editions = editions
		r.publish("2.1.0", "2.0.0", 1)
		r.store.s.Policy = channelPolicyNotify
		return r.tick().Available != nil
	}
	if check(false, []string{"enterprise"}) {
		t.Error("an enterprise-only release must not be offered to a community install")
	}
	if !check(false, nil) || !check(false, []string{"community", "enterprise"}) {
		t.Error("a release for everybody must be offered to a community install")
	}
	if !check(true, []string{"enterprise"}) || !check(true, nil) || !check(true, []string{"community", "enterprise"}) {
		t.Error("an enterprise install must see every release as before")
	}
}

func TestUpdateChannelCommunityRateLimitIsATransientRetry(t *testing.T) {
	capabilities.SetLicenseCheck(func() bool { return false })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	r := newChannelRig(t, "2.0.0")
	r.publish("2.1.0", "2.0.0", 1)
	r.ch.proof = communityProof("qsi-communityinstall02")
	r.store.s.Policy = channelPolicyDownload
	r.edgeCfg.Community.PerIPHour, r.edgeCfg.Community.PerIPDay, r.edgeCfg.Community.GlobalHour, r.edgeCfg.Community.PerInstallDay = -1, -1, -1, 1
	// The install used its one grant for today (another package request); the download now meets the limit.
	for i := 0; i < 2; i++ {
		_, _, _ = r.edgeCfg.AuthorizeFrom(context.Background(), updateauth.Request{Proof: updateauth.Proof{Type: "community", DeploymentID: "qsi-communityinstall02"},
			Channel: "stable", Path: "patches/2.1.0/x.qspatch", Installed: "2.0.0"}, "127.0.0.1")
	}
	st := r.tick()
	if st.Download.State != "failed" || st.Download.ErrorCode != updatechannel.ErrCodeHTTP || st.Download.RetryAt == nil || st.Download.RetryAt.Sub(r.now) > 31*time.Minute {
		t.Fatalf("a 429 must be a 30 minute retry, not a refusal: %+v", st.Download)
	}
	if len(r.staged()) != 0 {
		t.Fatal("nothing may be staged")
	}
}

func TestCommunityDefaultPolicyIsNotifyUntilAnAdminSaves(t *testing.T) {
	for _, c := range []struct {
		policy, by string
		licensed   bool
		want       string
	}{
		{"auto", "", false, "notify"},    // fresh unlicensed install: nothing applies itself
		{"auto", "", true, "auto"},       // fresh licensed install: unchanged since 2.0.86
		{"auto", "alice", false, "auto"}, // an administrator chose auto: respected
		{"download", "", false, "download"},
		{"off", "", false, "off"},
		{"notify", "", false, "notify"},
	} {
		if got := communityDefaultPolicy(c.policy, c.by, c.licensed); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

// ---- 2.0.140: switch from a source build to the official build ----

func switchRig(t *testing.T, schemaTarget, installedSchema int) *channelRig {
	t.Helper()
	capabilities.SetLicenseCheck(func() bool { return false })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	r := newChannelRig(t, "2.0.0")
	r.schemaTarget = schemaTarget
	r.publish("2.0.0", "1.0.0", 1) // the official build of the SAME version
	r.ch.proof = communityProof("qsi-switchinstall01")
	r.ch.official = func() bool { return false }
	r.ch.schema = func(context.Context) (int, error) { return installedSchema, nil }
	r.store.s.Policy = channelPolicyOff // the switch ignores policy and window
	return r
}

func (r *channelRig) requestSwitch(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	a := r.ch.a
	a.channel = r.ch
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/patches/channel/official", strings.NewReader(`{"confirm":true}`))
	a.handleChannelOfficial(rec, req)
	return rec
}

func TestSwitchToOfficialSameVersionEndToEnd(t *testing.T) {
	r := switchRig(t, 7, 7)
	// Without the switch, the same version is never offered.
	r.store.s.Policy = channelPolicyAuto
	if st := r.tick(); st.Available != nil {
		t.Fatalf("same version offered without a switch: %+v", st.Available)
	}
	r.store.s.Policy = channelPolicyOff
	if rec := r.requestSwitch(t); rec.Code != http.StatusAccepted {
		t.Fatalf("request: %d %s", rec.Code, rec.Body)
	}
	st := r.tick()
	if st.Switch == nil || st.Switch.State != "applying" || st.Switch.Version != "2.0.0" || r.runs.Load() != 1 {
		t.Fatalf("after first tick: %+v runs=%d", st.Switch, r.runs.Load())
	}
	st = r.tick()
	if st.Switch.State != "done" || st.Apply.State != "succeeded" {
		t.Fatalf("after run: %+v / %+v", st.Switch, st.Apply)
	}
}

func TestSwitchRefusesUnknownSchema(t *testing.T) {
	for name, c := range map[string][2]int{"installed schema newer than the official build": {7, 9}, "official package carries no schema target": {0, 5}} {
		r := switchRig(t, c[0], c[1])
		r.requestSwitch(t)
		st := r.tick()
		if st.Switch.State != "failed" || st.Switch.ErrorCode != "schema_unknown" || st.Switch.Error == "" || st.Switch.ErrorEN == "" || r.runs.Load() != 0 {
			t.Fatalf("%s: %+v runs=%d", name, st.Switch, r.runs.Load())
		}
		if len(r.staged()) != 0 {
			t.Fatalf("%s: the refused package must not stay staged", name)
		}
	}
}

func TestSwitchRollbackOnFailedRunIsReported(t *testing.T) {
	r := switchRig(t, 7, 7)
	r.runState.Store("rolled_back")
	r.requestSwitch(t)
	r.tick()
	st := r.tick()
	if st.Switch.State != "failed" || st.Switch.ErrorCode != "apply_rolled_back" || st.Switch.ErrorEN == "" {
		t.Fatalf("failed run: %+v / %+v", st.Switch, st.Apply)
	}
}

func TestSwitchHandlerGuards(t *testing.T) {
	r := switchRig(t, 7, 7)
	a := r.ch.a
	a.channel = r.ch
	post := func(body string) int {
		rec := httptest.NewRecorder()
		a.handleChannelOfficial(rec, httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body)))
		return rec.Code
	}
	if c := post(`{}`); c != http.StatusBadRequest {
		t.Fatalf("no confirm: %d", c)
	}
	r.ch.official = func() bool { return true }
	if c := post(`{"confirm":true}`); c != http.StatusConflict {
		t.Fatalf("official build: %d", c)
	}
	r.ch.official = func() bool { return false }
	r.ch.upd = nil
	if c := post(`{"confirm":true}`); c != http.StatusConflict {
		t.Fatalf("no updater: %d", c)
	}
}

func TestSelectOfficialIsSameOrNewerFullOnly(t *testing.T) {
	mk := func(v string, kind, min, max string) updatechannel.Release {
		art := updatechannel.Artifact{Path: "patches/" + v + "/x.qspatch", SHA256: strings.Repeat("a", 64), Size: 1, Arch: "amd64", Kind: kind, MinFromVersion: min, MaxFromVersion: max}
		r := updatechannel.Release{Version: v}
		if kind == "delta" {
			r.Deltas = []updatechannel.Artifact{art}
		} else {
			r.Artifacts = []updatechannel.Artifact{art}
		}
		return r
	}
	env := updatechannel.Env{Installed: "2.0.5", Arch: "amd64", Edition: "community", Deployment: "compose"}
	m := &updatechannel.Manifest{Releases: []updatechannel.Release{mk("2.0.4", "full", "2.0.0", ""), mk("2.0.5", "full", "2.0.0", ""), mk("2.0.6", "delta", "2.0.5", "2.0.5")}}
	if ch := updatechannel.SelectOfficial(m, env); ch.Candidate == nil || ch.Candidate.Release.Version != "2.0.5" {
		t.Fatalf("same version expected (newer one is delta only, older never): %+v", ch.Candidate)
	}
	m.Releases = append(m.Releases, mk("2.0.7", "full", "2.0.0", ""))
	if ch := updatechannel.SelectOfficial(m, env); ch.Candidate == nil || ch.Candidate.Release.Version != "2.0.7" {
		t.Fatalf("newest full expected: %+v", ch.Candidate)
	}
	if ch := updatechannel.SelectOfficial(&updatechannel.Manifest{Releases: []updatechannel.Release{mk("2.0.4", "full", "2.0.0", "")}}, env); ch.Candidate != nil {
		t.Fatal("an older release must never be picked")
	}
}

func TestOfflineSourceSwitchMarksOnlyOnSourceBuildsAndChecksSchema(t *testing.T) {
	r := switchRig(t, 7, 7)
	// Stage the official package by hand (the offline upload): no switch requested.
	pkg, _ := r.publish("2.0.0", "1.0.0", 1)
	b, _ := os.ReadFile(pkg)
	req0, _ := http.NewRequest(http.MethodPost, r.updURL+"/v1/patches", bytes.NewReader(b))
	req0.Header.Set("Authorization", "Bearer chan-token")
	req0.Header.Set("X-Patch-Filename", "official.qspatch")
	resp0, err := http.DefaultClient.Do(req0)
	if err != nil || resp0.StatusCode >= 300 {
		t.Fatalf("stage: %v %v", err, resp0)
	}
	var staged struct {
		ID         string `json:"id"`
		Compatible bool   `json:"compatible"`
	}
	_ = json.NewDecoder(resp0.Body).Decode(&staged)
	resp0.Body.Close()
	if staged.ID == "" || staged.Compatible {
		t.Fatalf("a same-version package must stage as incompatible: %+v", staged)
	}
	id := staged.ID
	a := r.ch.a
	a.channel = r.ch
	call := func() (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/x", nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		a.handleStagedSourceSwitch(rec, req)
		return rec.Code, rec.Body.String()
	}
	r.ch.official = func() bool { return true }
	if c, _ := call(); c != http.StatusConflict {
		t.Fatalf("official build must refuse: %d", c)
	}
	r.ch.official = func() bool { return false }
	r.ch.schema = func(context.Context) (int, error) { return 7, nil }
	if c, body := call(); c != http.StatusOK || !strings.Contains(body, "marked") {
		t.Fatalf("same schema must mark: %d %s", c, body)
	}
	r.ch.schema = func(context.Context) (int, error) { return 9, nil }
	if c, body := call(); c != http.StatusUnprocessableEntity || !strings.Contains(body, "schema_unknown") {
		t.Fatalf("schema newer: %d %s", c, body)
	}
}

func TestSystemBuildEndpointShape(t *testing.T) {
	get := func(official bool, upd channelUpdater) map[string]any {
		a := &Assurance{channel: &updateChannel{official: func() bool { return official }, upd: upd}}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/system/build", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "v", Role: auth.RoleViewer}))
		rec := httptest.NewRecorder()
		a.handleSystemBuild(rec, req)
		if rec.Code != 200 {
			t.Fatalf("status %d %s", rec.Code, rec.Body)
		}
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return m
	}
	m := get(false, updaterHTTP{})
	sw := m["switch"].(map[string]any)
	if m["type"] != "source" || m["official"] != false || sw["available"] != true || sw["reason"] != "" {
		t.Fatalf("source: %v", m)
	}
	m = get(true, updaterHTTP{})
	if m["type"] != "official" || m["switch"].(map[string]any)["available"] != false || m["switch"].(map[string]any)["reason"] != "official_build" {
		t.Fatalf("official: %v", m)
	}
	m = get(false, nil)
	if m["switch"].(map[string]any)["reason"] != "no_updater" {
		t.Fatalf("no updater: %v", m)
	}
	// Anonymous callers are refused.
	a := &Assurance{channel: &updateChannel{official: func() bool { return false }}}
	rec := httptest.NewRecorder()
	a.handleSystemBuild(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", rec.Code)
	}
}
