// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/updateauth"
	"github.com/qubesight/control-plane/internal/updatechannel"
)

// The self-built infrastructure images (MinIO "...-qs4", Patroni, keepalived) for an ONLINE installation (2.0.141, docs/plans/INFRA_IMAGES_CHANNEL.md).
//
// Where a step finds such an image, in this order: already on the host, an archive staged in <install dir>/infra-images/ (offline package, ./install.sh --stage-infra-images), a
// copy from another node (cluster), THE UPDATE CHANNEL (this file), and only as the very last resort a build on the host (no signed identity: the screen says so).
//
// The channel supplies the archive the release published next to its patch. What is trusted: the signed channel manifest says which file and its SHA-256; the signed RECORD that came
// with the signed patch says which image it must be (configuration digest and layers). The control plane downloads (it holds the channel settings, the proxy, the CA and the
// licence proof: the same origin and transport rules as a patch: one HTTPS address, redirects only to it, a short-lived authorisation per file, idle timeout, resume), and hands the
// bytes to a sink:
//   - the update service of this server (single server): it checks size, SHA-256 and the record's identity before the archive becomes visible to the MinIO step (own_image_stage.go);
//   - a temporary file on the node that runs the job (the cluster jobs), checked the same way, then streamed into `docker load` on the host that needs it and checked by identity
//     after the load. The other nodes get the image by the verified node-to-node copy that already exists.
//
// Outcomes: nothing available or reachable -> the next source, with a note that names the reason (kind "skip"); an archive that fails a check -> nothing is loaded and the step REFUSES
// (kind "refuse"): the signed record or the signed manifest and what the channel served disagree, and a build on the host would hide that.

const (
	ownManifestCache = 2 * time.Minute
	ownDownloadTries = 4
)

// ownFetchError is a failure of the channel source; Refuse says the step must stop instead of going on to the next source.
type ownFetchError struct {
	Refuse bool
	Code   string
	TR, EN string
}

func (e *ownFetchError) Error() string { return e.EN }

func skipOwn(code, tr, en string) *ownFetchError {
	return &ownFetchError{Code: code, TR: tr, EN: en}
}

func refuseOwn(code, tr, en string) *ownFetchError {
	return &ownFetchError{Refuse: true, Code: code, TR: tr, EN: en}
}

// offlineHint is the sentence every refusal and note ends with: the way that works without the channel, and the one command it needs.
func offlineHint(ref string) (tr, en string) {
	return "Çevrimdışı yol: sürümün çevrimdışı paketini sunucuda açıp ./install.sh --stage-infra-images komutunu çalıştırın (" + ref + " imajını doğrulayıp yükler), sonra güncellemeyi yeniden başlatın",
		"Offline way: unpack the offline package of the release on the server and run ./install.sh --stage-infra-images (it verifies and loads " + ref + "), then start the update again"
}

// ownPlan is what a download needs, resolved from the signed record and the signed manifest.
type ownPlan struct {
	Ref          string
	Image        ownimages.Image
	Entry        updatechannel.OwnImage
	Release      string
	Arch         string
	DownloadAuth string
	Settings     ChannelSettings
	Installed    string
	client       *updatechannel.Client
}

type ownManifestEntry struct {
	at           time.Time
	key          string
	m            *updatechannel.Manifest
	downloadAuth string
	installed    string
	err          *ownFetchError
}

var ownManifestMu sync.Mutex

// channelAvailableForOwnImages resolves the archive of ref: the record in force names the release, the (signed, fresh) channel manifest lists the archive of that release for this
// architecture. It downloads nothing.
func (u *updateChannel) planOwnImage(ctx context.Context, ref string) (*ownPlan, *ownFetchError) {
	if u == nil || u.store == nil || u.a == nil {
		return nil, skipOwn("own_image_no_channel", "Güncelleme kanalı bu kurulumda hazır değil", "The update channel is not set up on this installation")
	}
	rec := u.a.ownImageRecord(ctx)
	im, ok := rec.Lookup(ref)
	if !ok {
		return nil, skipOwn("own_image_no_record", "Sürümün imzalı imaj kaydı yok ya da bu imajı listelemiyor; kanaldan indirilecek bir şey yok", "There is no signed image record for this release, or it does not list this image; there is nothing to download from the channel")
	}
	s, st, err := u.store.Load(ctx)
	if err != nil {
		return nil, skipOwn("own_image_no_channel", "Güncelleme kanalı ayarları okunamadı: "+trunc(err.Error(), 200), "The update channel settings could not be read: "+trunc(err.Error(), 200))
	}
	if s.Policy == channelPolicyOff || !u.entitled() {
		return nil, skipOwn("own_image_channel_off", "Güncelleme kanalı Ayarlar'da kapalı; imaj kanaldan indirilmedi", "The update channel is switched off in Settings; the image was not downloaded from it")
	}
	m, dauth, errf := u.ownManifest(ctx, s, st)
	if errf != nil {
		return nil, errf
	}
	rel, ok := m.Release(rec.Release)
	if !ok {
		return nil, skipOwn("own_image_not_published", fmt.Sprintf("Kanalda %s sürümü yok; imaj kanaldan indirilemez", rec.Release), fmt.Sprintf("The channel does not list release %s; the image cannot be downloaded from it", rec.Release))
	}
	entry, ok := rel.OwnImage(ref, rec.Arch)
	if !ok {
		return nil, skipOwn("own_image_not_published", fmt.Sprintf("Kanal %s sürümünün %s imajını (%s) yayımlamıyor", rec.Release, ref, rec.Arch), fmt.Sprintf("The channel does not publish the %s image (%s) of release %s", ref, rec.Arch, rec.Release))
	}
	c, cerr := u.clientFor(s)
	if cerr != nil {
		return nil, skipOwn("own_image_config", "Kanal bağlantısı kurulamadı: "+trunc(cerr.Error(), 200), "The channel connection could not be set up: "+channelErrTextEN(cerr))
	}
	return &ownPlan{Ref: ref, Image: im, Entry: entry, Release: rec.Release, Arch: rec.Arch, DownloadAuth: dauth, Settings: s, Installed: st.Installed, client: c}, nil
}

// ownManifest fetches the channel manifest (cached for two minutes), has its signature verified (the update service when this node has one: its trust directory and revocation records
// count; the embedded keys otherwise), and applies the freshness, channel and sequence rules the check job applies. Nothing of this is stored.
func (u *updateChannel) ownManifest(ctx context.Context, s ChannelSettings, st channelState) (*updatechannel.Manifest, string, *ownFetchError) {
	key := s.BaseURL + "|" + s.Channel
	ownManifestMu.Lock()
	defer ownManifestMu.Unlock()
	if c := u.ownMan; c != nil && c.key == key && u.now().Sub(c.at) < ownManifestCache {
		return c.m, c.downloadAuth, c.err
	}
	put := func(m *updatechannel.Manifest, dauth string, e *ownFetchError) (*updatechannel.Manifest, string, *ownFetchError) {
		u.ownMan = &ownManifestEntry{at: u.now(), key: key, m: m, downloadAuth: dauth, err: e}
		return m, dauth, e
	}
	unreach := func(err error) *ownFetchError {
		return skipOwn("own_image_channel_unreachable",
			"Güncelleme kanalına ulaşılamadı ya da bildirgesi kabul edilmedi: "+trunc(err.Error(), 200),
			"The update channel could not be reached or its manifest was not accepted: "+channelErrTextEN(err))
	}
	c, err := u.clientFor(s)
	if err != nil {
		return put(nil, "", unreach(err))
	}
	raw, sig, err := c.FetchManifest(ctx, s.Channel)
	if err != nil {
		return put(nil, "", unreach(err))
	}
	if u.upd != nil {
		if _, err := u.upd.VerifyChannel(ctx, raw, sig); err != nil {
			return put(nil, "", unreach(err))
		}
	} else if _, err := updatechannel.VerifyWith(patch.DefaultTrustStore(), raw, sig); err != nil {
		return put(nil, "", unreach(err))
	}
	m, err := updatechannel.Parse(raw)
	if err != nil {
		return put(nil, "", unreach(err))
	}
	prev := updatechannel.Prev{}
	if st.Channel == s.Channel {
		prev = updatechannel.Prev{Channel: st.Channel, Sequence: st.Sequence, Digest: st.ManifestSHA256}
	}
	if err := updatechannel.Accept(m, raw, s.Channel, prev, u.now()); err != nil {
		return put(nil, "", unreach(err))
	}
	return put(m, m.DownloadAuth, nil)
}

// ownSink receives the archive. Begin opens (or resumes) the transfer and returns how many bytes are already there; Put appends at an offset; Finish checks everything and makes the
// archive usable (an error from it means nothing was kept); Abort drops a partial transfer.
type ownSink interface {
	Begin(ctx context.Context, ref string, size int64, sha string) (received int64, err error)
	Put(ctx context.Context, offset int64, data []byte) (int64, error)
	Finish(ctx context.Context) error
	Abort(ctx context.Context)
}

// authorizePath asks the channel for the short-lived authorisation of ONE file (the authorisation covers a single path, so a grant kept for the patch is of no use here).
func (u *updateChannel) authorizePath(ctx context.Context, p *ownPlan) (string, error) {
	if p.DownloadAuth == "" {
		return "", nil
	}
	if u.proof == nil {
		return "", &updatechannel.Error{Code: updatechannel.ErrCodeNotEntitled, Msg: "indirme kanıtı üretilemiyor (bu kurulumda kanıt kaynağı yok)"}
	}
	pr, err := u.proof(ctx)
	if err != nil {
		return "", &updatechannel.Error{Code: updatechannel.ErrCodeNotEntitled, Msg: "indirme kanıtı hazırlanamadı: " + err.Error()}
	}
	body, _ := json.Marshal(updateauth.Request{Proof: pr, Channel: p.Settings.Channel, Path: p.Entry.Path, Installed: p.Installed})
	g, err := p.client.Authorize(ctx, p.DownloadAuth, body)
	if err != nil {
		return "", err
	}
	return g.Query, nil
}

// fetchOwnImage downloads the archive of the plan into the sink. It returns nil only when the sink has accepted a complete, verified archive.
func (u *updateChannel) fetchOwnImage(ctx context.Context, p *ownPlan, sink ownSink) *ownFetchError {
	hint := func() (string, string) { return offlineHint(p.Ref) }
	htr, hen := hint()
	skipDL := func(err error) *ownFetchError {
		return skipOwn("own_image_download_failed",
			"İmaj kanaldan indirilemedi: "+trunc(err.Error(), 200)+". "+htr,
			"The image could not be downloaded from the channel: "+channelErrTextEN(err)+". "+hen)
	}
	received, err := sink.Begin(ctx, p.Ref, p.Entry.Size, p.Entry.SHA256)
	if err != nil {
		return u.sinkError(p, err, "begin")
	}
	query, err := u.authorizePath(ctx, p)
	if err != nil {
		sink.Abort(ctx)
		return skipDL(err)
	}
	chunk := int64(channelChunk)
	var last error
	reauthorized := false
	for attempt := 0; attempt < ownDownloadTries && received < p.Entry.Size; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return skipDL(ctx.Err())
			case <-time.After(time.Duration(attempt) * channelRetryPause):
			}
			// where does the receiver stand now (a chunk may or may not have arrived before the break)?
			if r, berr := sink.Begin(ctx, p.Ref, p.Entry.Size, p.Entry.SHA256); berr == nil {
				received = r
			}
		}
		buf := make([]byte, 0, chunk)
		off := received
		flush := func() error {
			if len(buf) == 0 {
				return nil
			}
			r, perr := sink.Put(ctx, off, buf)
			if perr != nil {
				return perr
			}
			off, received, buf = r, r, buf[:0]
			return nil
		}
		err = p.client.Download(ctx, p.Entry.Path, query, received, p.Entry.Size, func(b []byte) error {
			for len(b) > 0 {
				n := min(int64(len(b)), chunk-int64(len(buf)))
				buf = append(buf, b[:n]...)
				b = b[n:]
				if int64(len(buf)) == chunk {
					if ferr := flush(); ferr != nil {
						return ferr
					}
				}
			}
			return nil
		})
		if ferr := flush(); err == nil {
			err = ferr
		}
		if err == nil {
			break
		}
		last = err
		var re *ownRemoteErr
		if errors.As(err, &re) || updatechannel.Code(err) == "internal" {
			// the receiver refused or failed (not the channel): a mismatch refuses, an unavailable update service is the next source
			sink.Abort(ctx)
			return u.sinkError(p, err, "put")
		}
		switch code := updatechannel.Code(err); {
		case code == updatechannel.ErrCodeForbidden && !reauthorized:
			reauthorized = true
			if query, err = u.authorizePath(ctx, p); err != nil {
				sink.Abort(ctx)
				return skipDL(err)
			}
		case code == updatechannel.ErrCodeDownload || code == updatechannel.ErrCodeUnreachable:
			// a broken connection: resume from where the receiver stands
		case code == updatechannel.ErrCodeSize:
			// the file the channel serves is not the size its signed manifest announced: not a link problem
			sink.Abort(ctx)
			return refuseOwn("own_image_size",
				"Kanalın sunduğu arşiv, imzalı kanal bildirgesindeki boyutla uyuşmuyor; hiçbir şey yüklenmedi. "+htr,
				"The archive the channel serves does not have the size its signed manifest announces; nothing was loaded. "+hen)
		default:
			sink.Abort(ctx)
			return skipDL(err)
		}
	}
	if received < p.Entry.Size {
		// the connection kept breaking: the partial file stays for the next try (it resumes); this step goes on to the next source
		err = last
		if err == nil {
			err = errors.New("indirme tamamlanmadı")
		}
		return skipDL(err)
	}
	if err := sink.Finish(ctx); err != nil {
		return u.sinkError(p, err, "finish")
	}
	return nil
}

// sinkError turns a refusal of the receiver into the outcome of the step: a mismatch refuses, an unreachable update service is the next source.
func (u *updateChannel) sinkError(p *ownPlan, err error, stage string) *ownFetchError {
	htr, hen := offlineHint(p.Ref)
	var re *ownRemoteErr
	if errors.As(err, &re) {
		switch re.Code {
		case "own_image_sha256", "own_image_identity", "own_image_unreadable", "own_image_size", "own_image_disk":
			return refuseOwn(re.Code, re.TR+". "+htr, re.EN+". "+hen)
		case "own_image_no_record":
			return skipOwn(re.Code, re.TR, re.EN)
		}
		return skipOwn("own_image_stage_failed", "İmaj arşivi hazırlanamadı: "+re.TR+". "+htr, "The image archive could not be prepared: "+re.EN+". "+hen)
	}
	return skipOwn("own_image_stage_failed", "İmaj arşivi hazırlanamadı: "+trunc(err.Error(), 200)+". "+htr, "The image archive could not be prepared: "+trunc(err.Error(), 200)+". "+hen)
}

// ownRemoteErr is the refusal the update service answered with (its code and both texts).
type ownRemoteErr struct{ Code, TR, EN string }

func (e *ownRemoteErr) Error() string { return e.EN }

// ---- sink 1: the update service of this server ----

type ownStagerHTTP struct{ p *patchAdmin }

func (s ownStagerHTTP) call(ctx context.Context, method, path string, body []byte, hdr map[string]string, out any) error {
	var rd io.Reader
	n := int64(-1)
	if body != nil {
		rd, n = bytes.NewReader(body), int64(len(body))
	}
	status, data, err := s.p.do(ctx, method, path, rd, n, hdr)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return &ownRemoteErr{Code: "own_image_updater_outdated", TR: "bu sunucunun güncelleme servisi imaj arşivi aktarımını bilmiyor (servisi içeren bir yama uygulanmalı)",
			EN: "the update service of this server does not know the image archive transfer (a patch that includes the update service must be applied)"}
	}
	if status >= 300 {
		var e struct {
			Code      string `json:"error"`
			Message   string `json:"message"`
			MessageEN string `json:"message_en"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Code == "" {
			e.Code = "http_" + strconv.Itoa(status)
		}
		return &ownRemoteErr{Code: e.Code, TR: strings.TrimSpace(e.Message), EN: strings.TrimSpace(ownFirstNonEmpty(e.MessageEN, e.Message))}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("güncelleme servisi yanıtı okunamadı: %w", err)
		}
	}
	return nil
}

func ownFirstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

type updaterStageView struct {
	Received int64 `json:"received"`
}

type stagerSink struct {
	s   ownStagerHTTP
	ref string
}

func (k *stagerSink) Begin(ctx context.Context, ref string, size int64, sha string) (int64, error) {
	k.ref = ref
	body, _ := json.Marshal(map[string]any{"ref": ref, "size": size, "sha256": sha})
	var v updaterStageView
	if err := k.s.call(ctx, http.MethodPost, "/v1/infra/own-images/stage", body, nil, &v); err != nil {
		return 0, err
	}
	return v.Received, nil
}

func (k *stagerSink) Put(ctx context.Context, offset int64, data []byte) (int64, error) {
	var v updaterStageView
	err := k.s.call(ctx, http.MethodPut, "/v1/infra/own-images/stage?ref="+url.QueryEscape(k.ref)+"&offset="+strconv.FormatInt(offset, 10), data,
		map[string]string{"Content-Type": "application/octet-stream"}, &v)
	return v.Received, err
}

func (k *stagerSink) Finish(ctx context.Context) error {
	return k.s.call(ctx, http.MethodPost, "/v1/infra/own-images/stage/complete?ref="+url.QueryEscape(k.ref), nil, nil, nil)
}

// Abort drops the partial transfer (a refusal or an error that a resume cannot cure). A transfer that merely broke off is not aborted: its partial file stays and resumes.
func (k *stagerSink) Abort(ctx context.Context) {
	if k.ref != "" {
		_ = k.s.call(ctx, http.MethodDelete, "/v1/infra/own-images/stage?ref="+url.QueryEscape(k.ref), nil, nil, nil)
	}
}

// ---- sink 2: a temporary file on the node that runs the job ----

type fileSink struct {
	ref  string
	im   ownimages.Image
	path string
	size int64
	sha  string
	f    *os.File
	h    hash.Hash
	n    int64
}

// newFileSink makes a sink that writes to a new temporary file (removed by Close).
func newFileSink(im ownimages.Image) *fileSink { return &fileSink{im: im} }

func (k *fileSink) Path() string { return k.path }

func (k *fileSink) Close() {
	if k.f != nil {
		_ = k.f.Close()
		k.f = nil
	}
	if k.path != "" {
		_ = os.Remove(k.path)
		k.path = ""
	}
}

func (k *fileSink) Begin(_ context.Context, ref string, size int64, sha string) (int64, error) {
	if k.f != nil && k.ref == ref && k.size == size && k.sha == sha {
		return k.n, nil
	}
	k.Close()
	f, err := os.CreateTemp("", "qs-own-image-*.tar.gz")
	if err != nil {
		return 0, &ownRemoteErr{Code: "own_image_io", TR: "geçici dosya açılamadı: " + err.Error(), EN: "the temporary file could not be created: " + err.Error()}
	}
	k.ref, k.size, k.sha, k.f, k.path, k.h, k.n = ref, size, sha, f, f.Name(), sha256.New(), 0
	return 0, nil
}

func (k *fileSink) Put(_ context.Context, offset int64, data []byte) (int64, error) {
	if k.f == nil || offset != k.n {
		return k.n, errors.New("parça kaldığı yerden devam etmiyor")
	}
	if _, err := k.f.Write(data); err != nil {
		return k.n, err
	}
	k.h.Write(data)
	k.n += int64(len(data))
	return k.n, nil
}

func (k *fileSink) Finish(context.Context) error {
	if k.f == nil || k.n != k.size {
		return &ownRemoteErr{Code: "own_image_incomplete", TR: "arşiv tamamlanmadı", EN: "the archive is not complete"}
	}
	if err := k.f.Close(); err != nil {
		return err
	}
	k.f = nil
	if got := hex.EncodeToString(k.h.Sum(nil)); got != k.sha {
		k.Close()
		return &ownRemoteErr{Code: "own_image_sha256", TR: "İndirilen arşivin SHA-256 değeri imzalı kanal bildirgesindekiyle tutmuyor; hiçbir şey yüklenmedi", EN: "The SHA-256 of the downloaded archive does not match the signed channel manifest; nothing was loaded"}
	}
	if err := ownimages.VerifyArchive(k.path, k.ref, k.im); err != nil {
		k.Close()
		code, tr, en := "own_image_identity", err.Error(), err.Error()
		var ae *ownimages.ArchiveError
		if errors.As(err, &ae) {
			if ae.Kind == ownimages.ArchiveUnreadable {
				code = "own_image_unreadable"
			}
			tr, en = ae.Text()
		}
		return &ownRemoteErr{Code: code, TR: tr + "; hiçbir şey yüklenmedi", EN: en + "; nothing was loaded"}
	}
	return nil
}

func (k *fileSink) Abort(context.Context) {}

// ---- entry points ----

// ownImageOffered says whether the channel offers the signed archive of ref (the preview of the screen; it downloads nothing).
func (a *Assurance) ownImageOffered(ctx context.Context, ref string) (*ownPlan, *ownFetchError) {
	return a.channel.planOwnImage(ctx, ref)
}

// supplyOwnImageToUpdater downloads the archive of ref through the update service of this server into <install dir>/infra-images/ (single server).
func (a *Assurance) supplyOwnImageToUpdater(ctx context.Context, p *patchAdmin, ref string) (*ownPlan, *ownFetchError) {
	plan, ferr := a.channel.planOwnImage(ctx, ref)
	if ferr != nil {
		return nil, ferr
	}
	if p == nil || p.base == "" {
		return plan, skipOwn("own_image_no_updater", "Bu düğümde güncelleme servisi yok", "There is no update service on this node")
	}
	if ferr := a.channel.fetchOwnImage(ctx, plan, &stagerSink{s: ownStagerHTTP{p: p}}); ferr != nil {
		return plan, ferr
	}
	return plan, nil
}

// supplyOwnImageToFile downloads the archive of ref into a temporary file of this node (cluster jobs). The caller removes it with Close once it has been loaded.
func (a *Assurance) supplyOwnImageToFile(ctx context.Context, ref string) (*fileSink, *ownFetchError) {
	plan, ferr := a.channel.planOwnImage(ctx, ref)
	if ferr != nil {
		return nil, ferr
	}
	sink := newFileSink(plan.Image)
	if ferr := a.channel.fetchOwnImage(ctx, plan, sink); ferr != nil {
		sink.Close()
		return nil, ferr
	}
	return sink, nil
}
