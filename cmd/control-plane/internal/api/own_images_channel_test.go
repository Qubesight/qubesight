// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/updatechannel"
)

// The own-built images from the update channel (own_images_channel.go), driven by fakes: the real update service (staging, verification, SHA256SUMS), the fake channel edge of the
// update tests (signed manifest, short-lived authorisation per file) and fake image archives. No Docker, no network.

const ownTestRef = "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4"

type ownFx struct {
	ref    string
	tarGz  []byte
	sum    string
	id     string
	layers []string
}

// fakeImage builds a docker-save style archive of one image (gzipped): a configuration with diff_ids, a manifest and a layer file of the given size.
func ownFakeImage(t *testing.T, ref, arch string, layerBytes int, diffIDs ...string) ownFx {
	t.Helper()
	if len(diffIDs) == 0 {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		d := sha256.Sum256(b)
		diffIDs = []string{"sha256:" + hex.EncodeToString(d[:])}
	}
	cfg, _ := json.Marshal(map[string]any{"architecture": arch, "os": "linux", "rootfs": map[string]any{"type": "layers", "diff_ids": diffIDs}})
	cs := sha256.Sum256(cfg)
	id := hex.EncodeToString(cs[:])
	man, _ := json.Marshal([]map[string]any{{"Config": id + ".json", "RepoTags": []string{ref}, "Layers": []string{"l/layer.tar"}}})
	layer := make([]byte, layerBytes)
	_, _ = rand.Read(layer)
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	for _, f := range []struct {
		n string
		b []byte
	}{{id + ".json", cfg}, {"manifest.json", man}, {"l/layer.tar", layer}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.n, Mode: 0o644, Size: int64(len(f.b))})
		_, _ = tw.Write(f.b)
	}
	_ = tw.Close()
	var gzb bytes.Buffer
	zw := gzip.NewWriter(&gzb)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	s := sha256.Sum256(gzb.Bytes())
	return ownFx{ref: ref, tarGz: gzb.Bytes(), sum: hex.EncodeToString(s[:]), id: "sha256:" + id, layers: diffIDs}
}

type ownRig struct {
	*channelRig
	t       *testing.T
	a       *Assurance
	p       *patchAdmin
	stack   string
	fx      ownFx
	version string
}

// newOwnRig makes the channel rig plus the signed record in force in the update service, the channel release and (when publish) the archive of fx on the channel.
func newOwnRig(t *testing.T, publish bool) *ownRig {
	t.Helper()
	cr := newChannelRig(t, "2.0.0")
	r := &ownRig{channelRig: cr, t: t, version: "2.1.0"}
	r.stack = filepath.Join(cr.dir, "stack")
	r.a = cr.ch.a
	r.a.channel = cr.ch
	r.p = cr.upd.(updaterHTTP).p
	t.Setenv("UPDATER_URL", cr.updURL)
	t.Setenv("UPDATER_API_TOKEN", "chan-token")
	ts := patch.NewTrustStore()
	ts.Add("own-test", cr.priv.Public().(ed25519.PublicKey))
	old := ownImagesTrust
	ownImagesTrust = func() *patch.TrustStore { return ts }
	t.Cleanup(func() { ownImagesTrust = old })
	cr.store.s.Policy = channelPolicyDownload
	cr.publish(r.version, "2.0.0", 1)
	r.fx = ownFakeImage(t, ownTestRef, runtime.GOARCH, 12<<20)
	r.setRecord(r.fx.id, r.fx.layers)
	if publish {
		r.publishArchive(r.fx.tarGz)
	}
	return r
}

// setRecord installs the signed record in force in the update service.
func (r *ownRig) setRecord(id string, layers []string) {
	r.t.Helper()
	rec := ownimages.Record{Schema: ownimages.Schema, Release: r.version, Arch: runtime.GOARCH, Images: []ownimages.Image{{Ref: ownTestRef, ID: id, Layers: layers}}}
	raw, err := rec.Marshal()
	if err != nil {
		r.t.Fatal(err)
	}
	sig, _ := ownimages.Sign(r.priv, raw)
	if err := ownimages.Save(filepath.Join(r.dir, "state", "own-images"), raw, sig); err != nil {
		r.t.Fatal(err)
	}
}

// publishArchive puts an archive on the channel as the own image of the release; the manifest lists the SHA-256 and size of data.
func (r *ownRig) publishArchive(data []byte) string {
	r.t.Helper()
	rel := updatechannel.OwnImagesDir(r.version, runtime.GOARCH) + "/" + ownimages.ArchiveFileName(ownTestRef)
	full := filepath.Join(r.root, filepath.FromSlash(rel))
	_ = os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, data, 0o644); err != nil {
		r.t.Fatal(err)
	}
	s := sha256.Sum256(data)
	m, err := updatechannel.LoadUnsigned(r.root, "stable")
	if err != nil {
		r.t.Fatal(err)
	}
	if err := m.SetOwnImages(r.version, runtime.GOARCH, []updatechannel.OwnImage{{Ref: ownTestRef, Arch: runtime.GOARCH, Path: rel, SHA256: hex.EncodeToString(s[:]), Size: int64(len(data))}}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := updatechannel.SignAndWrite(r.root, m, r.priv, r.now.Add(-time.Minute), 30*24*time.Hour); err != nil {
		r.t.Fatal(err)
	}
	r.ch.ownMan = nil
	return full
}

func (r *ownRig) infraImages() string { return filepath.Join(r.stack, "infra-images") }

func (r *ownRig) noStaged() {
	r.t.Helper()
	ents, _ := os.ReadDir(r.infraImages())
	for _, e := range ents {
		if e.Name() != ownStageDirName {
			r.t.Fatalf("something is staged in infra-images: %s", e.Name())
		}
	}
	if left, _ := os.ReadDir(filepath.Join(r.infraImages(), ownStageDirName)); len(left) != 0 {
		r.t.Fatalf("a partial file was left behind: %v", left)
	}
}

const ownStageDirName = ".incoming"

func TestOwnImageDownloadedVerifiedAndStaged(t *testing.T) {
	r := newOwnRig(t, true)
	// the first download breaks after 3 MiB: it resumes where the update service stands
	var patches atomic.Int64
	inner := r.edge.Config.Handler
	r.edge.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/own-images/") && patches.Add(1) == 1 {
			rec := httptest.NewRecorder()
			inner.ServeHTTP(rec, req)
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes()[:3<<20])
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
				}
			}
			return
		}
		inner.ServeHTTP(w, req)
	})
	if got := r.a.offeredOwnImages(context.Background()); len(got) != 1 || got[0] != ownTestRef {
		t.Fatalf("offered: %v", got)
	}
	plan, ferr := r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef)
	if ferr != nil {
		t.Fatalf("supply: %+v", ferr)
	}
	if plan.Release != r.version || plan.Entry.SHA256 != r.fx.sum {
		t.Fatalf("plan: %+v", plan)
	}
	file := filepath.Join(r.infraImages(), ownimages.ArchiveFileName(ownTestRef))
	got, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(got, r.fx.tarGz) {
		t.Fatalf("the staged archive is not the published one: %v", err)
	}
	sums, _ := os.ReadFile(filepath.Join(r.infraImages(), "SHA256SUMS"))
	if want, ok := infraupg.SHA256SumOf(string(sums), filepath.Base(file)); !ok || want != r.fx.sum {
		t.Fatalf("SHA256SUMS: %q", sums)
	}
	if left, _ := os.ReadDir(filepath.Join(r.infraImages(), ownStageDirName)); len(left) != 0 {
		t.Fatalf("staging leftovers: %v", left)
	}
	if patches.Load() < 2 {
		t.Fatalf("the broken download did not resume (%d requests)", patches.Load())
	}
}

func TestOwnImageDownloadedIntoATemporaryFileForTheClusterJobs(t *testing.T) {
	r := newOwnRig(t, true)
	sink, ferr := r.a.supplyOwnImageToFile(context.Background(), ownTestRef)
	if ferr != nil {
		t.Fatalf("%+v", ferr)
	}
	b, err := os.ReadFile(sink.Path())
	if err != nil || !bytes.Equal(b, r.fx.tarGz) {
		t.Fatalf("temp file: %v", err)
	}
	p := sink.Path()
	sink.Close()
	if _, err := os.Stat(p); err == nil {
		t.Fatal("the temporary file was not removed")
	}
	// the same refusals as the update service: a changed archive never reaches the caller
	data := append([]byte(nil), r.fx.tarGz...)
	data[len(data)/2] ^= 0xff
	r.publishArchive(r.fx.tarGz)
	full := filepath.Join(r.root, filepath.FromSlash(updatechannel.OwnImagesDir(r.version, runtime.GOARCH)), ownimages.ArchiveFileName(ownTestRef))
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if s2, ferr := r.a.supplyOwnImageToFile(context.Background(), ownTestRef); s2 != nil || ferr == nil || !ferr.Refuse || ferr.Code != "own_image_sha256" {
		t.Fatalf("changed archive: %+v %+v", s2, ferr)
	}
}

func TestOwnImageWrongArchiveIsRefusedAndNothingIsStaged(t *testing.T) {
	// 1. the archive on the channel is not the file of the signed manifest (same size, other bytes): the SHA-256 does not match
	r := newOwnRig(t, true)
	full := filepath.Join(r.root, filepath.FromSlash(updatechannel.OwnImagesDir(r.version, runtime.GOARCH)), ownimages.ArchiveFileName(ownTestRef))
	b, _ := os.ReadFile(full)
	b[len(b)/2] ^= 0xff
	_ = os.WriteFile(full, b, 0o644)
	_, ferr := r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef)
	if ferr == nil || !ferr.Refuse || ferr.Code != "own_image_sha256" || ferr.TR == "" || ferr.EN == "" || !strings.Contains(ferr.EN, "--stage-infra-images") {
		t.Fatalf("digest: %+v", ferr)
	}
	r.noStaged()

	// 2. the manifest and the file agree, but the image is another one than the record's (the config digest differs)
	r = newOwnRig(t, false)
	other := ownFakeImage(t, ownTestRef, runtime.GOARCH, 1<<20)
	r.publishArchive(other.tarGz)
	_, ferr = r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef)
	if ferr == nil || !ferr.Refuse || ferr.Code != "own_image_identity" {
		t.Fatalf("identity: %+v", ferr)
	}
	r.noStaged()

	// 3. the configuration digest is the record's but the record lists other layers (a record that does not describe its own image)
	r = newOwnRig(t, false)
	r.setRecord(r.fx.id, []string{"sha256:" + strings.Repeat("a", 64)})
	r.publishArchive(r.fx.tarGz)
	_, ferr = r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef)
	if ferr == nil || !ferr.Refuse || ferr.Code != "own_image_identity" || !strings.Contains(ferr.EN, "layers") {
		t.Fatalf("layers: %+v", ferr)
	}
	r.noStaged()

	// 4. not an image archive at all
	r = newOwnRig(t, false)
	r.publishArchive([]byte("this is not a docker archive, but it is the file the manifest names"))
	_, ferr = r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef)
	if ferr == nil || !ferr.Refuse || ferr.Code != "own_image_unreadable" {
		t.Fatalf("unreadable: %+v", ferr)
	}
	r.noStaged()

	// 5. the file the channel serves has another size than the signed manifest announces
	r = newOwnRig(t, true)
	full = filepath.Join(r.root, filepath.FromSlash(updatechannel.OwnImagesDir(r.version, runtime.GOARCH)), ownimages.ArchiveFileName(ownTestRef))
	b, _ = os.ReadFile(full)
	_ = os.WriteFile(full, b[:len(b)-1000], 0o644)
	_, ferr = r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef)
	if ferr == nil || !ferr.Refuse || ferr.Code != "own_image_size" {
		t.Fatalf("size: %+v", ferr)
	}
	r.noStaged()
}

func TestOwnImageTruncatedDownloadResumesThenFallsToTheNextSource(t *testing.T) {
	r := newOwnRig(t, true)
	// the connection is cut after 2 MiB on EVERY attempt: after the retries the channel is "not usable" with a note, the partial file stays for the next try, nothing is staged
	inner := r.edge.Config.Handler
	var gets atomic.Int64
	r.edge.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.Contains(req.URL.Path, "/own-images/") {
			inner.ServeHTTP(w, req)
			return
		}
		gets.Add(1)
		rec := httptest.NewRecorder()
		inner.ServeHTTP(rec, req)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes()[:min(2<<20, rec.Body.Len())])
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
			}
		}
	})
	_, ferr := r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef)
	if ferr == nil || ferr.Refuse || ferr.Code != "own_image_download_failed" || !strings.Contains(ferr.EN, "--stage-infra-images") {
		t.Fatalf("truncated: %+v", ferr)
	}
	if gets.Load() < 2 {
		t.Fatalf("the download was not retried (%d)", gets.Load())
	}
	ents, _ := os.ReadDir(r.infraImages())
	for _, e := range ents {
		if e.Name() != ownStageDirName {
			t.Fatalf("a partial archive became visible: %s", e.Name())
		}
	}
}

func TestOwnImageChannelNotUsableIsTheNextSourceWithAReason(t *testing.T) {
	cases := []struct {
		name string
		mut  func(r *ownRig)
		code string
	}{
		{"channel unreachable", func(r *ownRig) { r.chanDown.Store(true) }, "own_image_channel_unreachable"},
		{"channel switched off", func(r *ownRig) { r.store.s.Policy = channelPolicyOff }, "own_image_channel_off"},
		{"no archive for this image in the manifest", func(r *ownRig) {
			m, _ := updatechannel.LoadUnsigned(r.root, "stable")
			rel, _ := m.Release(r.version)
			rel.OwnImages = nil
			_, _ = updatechannel.SignAndWrite(r.root, m, r.priv, r.now.Add(-time.Minute), 30*24*time.Hour)
			r.ch.ownMan = nil
		}, "own_image_not_published"},
		{"release of the record is not on the channel", func(r *ownRig) { r.setRecordRelease("2.5.0") }, "own_image_not_published"},
		{"no signed record", func(r *ownRig) { _ = os.RemoveAll(filepath.Join(r.dir, "state", "own-images")) }, "own_image_no_record"},
		{"manifest expired", func(r *ownRig) { r.now = r.now.Add(90 * 24 * time.Hour) }, "own_image_channel_unreachable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newOwnRig(t, true)
			c.mut(r)
			_, ferr := r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef)
			if ferr == nil || ferr.Refuse || ferr.Code != c.code || ferr.TR == "" || ferr.EN == "" {
				t.Fatalf("%+v", ferr)
			}
			r.noStaged()
			if got := r.a.offeredOwnImages(context.Background()); len(got) != 0 {
				t.Fatalf("offered although not usable: %v", got)
			}
		})
	}
}

func (r *ownRig) setRecordRelease(rel string) {
	r.t.Helper()
	rec := ownimages.Record{Schema: ownimages.Schema, Release: rel, Arch: runtime.GOARCH, Images: []ownimages.Image{{Ref: ownTestRef, ID: r.fx.id, Layers: r.fx.layers}}}
	raw, _ := rec.Marshal()
	sig, _ := ownimages.Sign(r.priv, raw)
	if err := ownimages.Save(filepath.Join(r.dir, "state", "own-images"), raw, sig); err != nil {
		r.t.Fatal(err)
	}
}

// A channel manifest as 2.0.140 publishes it (no own_images anywhere) is a normal channel: the update works as before and the image falls to the next source.
func TestOwnImageA2140ShapedChannelManifest(t *testing.T) {
	r := newOwnRig(t, false)
	raw, _ := os.ReadFile(filepath.Join(r.root, "channels", "stable", "manifest.json"))
	if strings.Contains(string(raw), "own_images") {
		t.Fatal("the fixture is not 2.0.140-shaped")
	}
	if _, ferr := r.a.supplyOwnImageToUpdater(context.Background(), r.p, ownTestRef); ferr == nil || ferr.Refuse || ferr.Code != "own_image_not_published" {
		t.Fatalf("%+v", ferr)
	}
	if st := r.tick(); !st.LastCheckOK || st.Available == nil {
		t.Fatalf("the normal check of the same channel: %+v", st)
	}
}

func TestOwnImageOldUpdateServiceWithoutTheTransferIsTheNextSource(t *testing.T) {
	r := newOwnRig(t, true)
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { http.NotFound(w, req) }))
	defer old.Close()
	p := &patchAdmin{base: old.URL, token: "x", client: old.Client()}
	_, ferr := r.a.supplyOwnImageToUpdater(context.Background(), p, ownTestRef)
	if ferr == nil || ferr.Refuse || ferr.Code != "own_image_stage_failed" || !strings.Contains(ferr.EN, "update service") {
		t.Fatalf("%+v", ferr)
	}
}

// startRig answers the preview the way the update service would for a server whose MinIO image is not there but offered, and forwards the staging calls to the real service.
func TestOwnImageStartStagesBeforeTheStepAndRefusalStopsTheUpdate(t *testing.T) {
	r := newOwnRig(t, true)
	var startedWith atomic.Value
	real := r.p.base
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/infra/preview":
			writeJSONExact(w, http.StatusOK, map[string]any{"services": []map[string]any{{"id": "minio", "image": "channel", "image_ref": ownTestRef}, {"id": "vector", "image": "pull"}}})
		case "/v1/infra/start":
			var b map[string]any
			_ = json.NewDecoder(req.Body).Decode(&b)
			startedWith.Store(b)
			writeJSONExact(w, http.StatusAccepted, map[string]any{"id": "i-1"})
		default: // staging: the real update service
			proxy, _ := http.NewRequestWithContext(req.Context(), req.Method, real+req.URL.RequestURI(), req.Body)
			proxy.Header = req.Header.Clone()
			resp, err := http.DefaultClient.Do(proxy)
			if err != nil {
				http.Error(w, err.Error(), 502)
				return
			}
			defer resp.Body.Close()
			w.WriteHeader(resp.StatusCode)
			buf := new(bytes.Buffer)
			_, _ = buf.ReadFrom(resp.Body)
			_, _ = w.Write(buf.Bytes())
		}
	}))
	defer fake.Close()
	p := &patchAdmin{base: fake.URL, token: "chan-token", client: fake.Client(), a: r.a}
	req := map[string]any{"services": []string{}, "offered_images": []string{ownTestRef}}
	refuse, notes := p.stageChannelImages(context.Background(), req)
	if refuse != nil || len(notes) != 1 || notes[0]["source"] != "channel" {
		t.Fatalf("stage: %+v %+v", refuse, notes)
	}
	if _, err := os.Stat(filepath.Join(r.infraImages(), ownimages.ArchiveFileName(ownTestRef))); err != nil {
		t.Fatalf("not staged before the start: %v", err)
	}

	// a refusal (changed archive) stops the update: nothing staged, the request is not sent on
	r2 := newOwnRig(t, true)
	full := filepath.Join(r2.root, filepath.FromSlash(updatechannel.OwnImagesDir(r2.version, runtime.GOARCH)), ownimages.ArchiveFileName(ownTestRef))
	b, _ := os.ReadFile(full)
	b[100] ^= 0xff
	_ = os.WriteFile(full, b, 0o644)
	p2 := &patchAdmin{base: r2.p.base, token: "chan-token", client: r2.p.client, a: r2.a}
	_ = p2
	fake2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/infra/preview" {
			writeJSONExact(w, http.StatusOK, map[string]any{"services": []map[string]any{{"id": "minio", "image": "channel", "image_ref": ownTestRef}}})
			return
		}
		proxy, _ := http.NewRequestWithContext(req.Context(), req.Method, r2.p.base+req.URL.RequestURI(), req.Body)
		proxy.Header = req.Header.Clone()
		resp, err := http.DefaultClient.Do(proxy)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(resp.Body)
		_, _ = w.Write(buf.Bytes())
	}))
	defer fake2.Close()
	p3 := &patchAdmin{base: fake2.URL, token: "chan-token", client: fake2.Client(), a: r2.a}
	req2 := map[string]any{"offered_images": []string{ownTestRef}}
	refuse, _ = p3.stageChannelImages(context.Background(), req2)
	if refuse == nil || !refuse.Refuse {
		t.Fatalf("a changed archive must refuse the start: %+v", refuse)
	}
	r2.noStaged()

	// the channel went away between the preview and the start: the image is no longer offered, the start goes on and the service reports the next source
	r3 := newOwnRig(t, true)
	r3.chanDown.Store(true)
	p4 := &patchAdmin{base: fake.URL, token: "chan-token", client: fake.Client(), a: r3.a}
	req3 := map[string]any{"offered_images": []string{ownTestRef}}
	refuse, notes = p4.stageChannelImages(context.Background(), req3)
	if refuse != nil || len(notes) != 1 || notes[0]["skipped"] == "" {
		t.Fatalf("skip: %+v %+v", refuse, notes)
	}
	if o, _ := req3["offered_images"].([]string); len(o) != 0 {
		t.Fatalf("a skipped image stays offered: %v", o)
	}
}

// A skipped archive stops the start with the preview's own refusal text (not a bare "state changed"); MinIO, which can still be built on the server, gets the "show the preview
// again" answer instead.
func TestSkippedOwnImageAnswersWithTheRefusalOfThePreview(t *testing.T) {
	notes := []map[string]string{{"image": "qubesight/restore-db:8.4.13-qs1", "source": "channel"},
		{"image": "qubesight/restore-db:8.4.13-qs1", "skipped": "download_failed", "reason_tr": "arşiv indirilemedi (404)", "reason_en": "the archive could not be downloaded (404)"}}
	tr, en, hard, ok := skippedOwnImage(notes)
	if !ok || !hard {
		t.Fatalf("restore-db: ok=%v hard=%v", ok, hard)
	}
	want := infraupg.NoImageText("", "qubesight/restore-db:8.4.13-qs1", true)
	if !strings.Contains(en, strings.TrimPrefix(want.EN, ": ")) || !strings.Contains(tr, strings.TrimPrefix(want.TR, ": ")) || !strings.Contains(en, "404") {
		t.Fatalf("text:\n%s\n%s", tr, en)
	}
	if _, _, hard, ok = skippedOwnImage([]map[string]string{{"image": "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4", "skipped": "x", "reason_tr": "a", "reason_en": "b"}}); !ok || hard {
		t.Fatalf("minio: ok=%v hard=%v", ok, hard)
	}
	if _, _, _, ok = skippedOwnImage([]map[string]string{{"image": "x", "source": "channel"}}); ok {
		t.Fatal("a delivered image is not a refusal")
	}
}

// Only the archives of the selected services are downloaded: updating "postgres" alone must not fetch the ClickHouse image.
func TestStageChannelImagesTakesOnlyTheSelectedServices(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		writeJSONExact(w, http.StatusOK, map[string]any{"services": []map[string]any{{"id": "clickhouse", "image": "channel", "image_ref": "qubesight/log-db:26.8.65.19-qs1"}}})
	}))
	defer fake.Close()
	p := &patchAdmin{base: fake.URL, token: "t", client: fake.Client()}
	req := map[string]any{"services": []string{"postgres"}, "offered_images": []string{"qubesight/log-db:26.8.65.19-qs1"}}
	refuse, notes := p.stageChannelImages(context.Background(), req)
	if refuse != nil || len(notes) != 0 {
		t.Fatalf("an unselected service's archive was fetched: %+v %+v", refuse, notes)
	}
}
