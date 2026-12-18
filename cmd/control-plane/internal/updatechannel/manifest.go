// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package updatechannel is the pure logic of the product's update channel client: the channel manifest signed by the publisher (manifest.json +
// manifest.sig), signature/freshness/sequence verification, choosing the patch suitable for the installation, maintenance window calculation, and downloading
// from a single HTTPS address (proxy server, custom root certificate, resumable download). The part that talks to the database and the update service is in internal/api.
//
// Trust: the SIGNATURE, not TLS, is the trust root. The manifest is signed with the same release key chain as the patch packages (internal/releasekeys: embedded signing and recovery
// keys, revocation records; the update service's trust directory) but with a SEPARATE signing context ("qubesight-update-channel-v1\n"):
// a signature made for a patch manifest or an offline installation package cannot be verified as a channel manifest. Everything coming from the server
// is treated as untrusted: sizes are limited, paths resolve only to the same server, redirects to another server are not allowed, and the downloaded package
// additionally passes the update service's patch verifier (signature + SHA-256 of every file + package SHA-256).
package updatechannel

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/patch"
)

const (
	// Format is the version of the manifest format; an unknown format is rejected.
	Format = "qubesight-channel/1"
	// DefaultBaseURL: the ONLY address the customer must allow on their firewall (HTTPS 443).
	DefaultBaseURL = "https://updates.qubesight.io"
	// DefaultChannel: stable releases.
	DefaultChannel = "stable"

	MaxManifestBytes  = 1 << 20
	MaxSignatureBytes = 4 << 10
	// MaxValidity: a manifest's validity period can be at most this long (the publisher must re-sign within this interval at the latest).
	MaxValidity = 90 * 24 * time.Hour
	// MaxFutureSkew: if the manifest appears to have been issued at a date further ahead than this, either the clock is wrong or the manifest is forged.
	MaxFutureSkew = time.Hour
	// MaxArtifactBytes is the upper limit of a single package (same as the update service's default upload limit).
	MaxArtifactBytes = 8 << 30

	maxReleases  = 200
	maxArtifacts = 32
	maxNotes     = 16 << 10
	maxTitle     = 200
)

// signingContext binds the signature to its purpose (see patch.signingContext, releasekeys.revocationDomain).
const signingContext = "qubesight-update-channel-v1\n"

// Installation kinds. "compose" covers Docker and podman: the patch package is an OCI image archive, and the update service follows the same path on both.
const (
	DeployCompose = "compose"
	DeployAWSAMI  = "aws-ami"
	DeployAWSHA   = "aws-ha"
	DeployCluster = "cluster"
)

// Editions (license type). An empty list means "all".
const (
	EditionCommunity  = "community"
	EditionEnterprise = "enterprise"
)

var (
	knownDeployments = map[string]bool{DeployCompose: true, DeployAWSAMI: true, DeployAWSHA: true, DeployCluster: true}
	knownEditions    = map[string]bool{EditionCommunity: true, EditionEnterprise: true}
	channelRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	// pathRe: relative to the channel root, safe characters only; no ".." and no hidden-file component (every component starts with a letter/digit).
	pathRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}(/[A-Za-z0-9][A-Za-z0-9._+-]{0,127}){0,7}$`)
	hexRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Manifest is the signed content of a channel: channels/<channel>/manifest.json.
type Manifest struct {
	Format    string    `json:"format"`
	Channel   string    `json:"channel"`
	Sequence  int64     `json:"sequence"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
	// DownloadAuth is the path, from the channel root, of the authorization endpoint called with the license proof before downloading a package (e.g. "v1/authorize").
	// If empty, packages download unauthorized (e.g. an internal corporate mirror). The endpoint is on the same server; its response is a short-lived query appended to the package address.
	DownloadAuth string    `json:"download_auth,omitempty"`
	Releases     []Release `json:"releases"`
}

// Release is a release in the channel.
type Release struct {
	Version    string     `json:"version"`
	Title      string     `json:"title,omitempty"`
	Notes      string     `json:"notes,omitempty"`
	ReleasedAt time.Time  `json:"released_at"`
	Artifacts  []Artifact `json:"artifacts"`
	// Deltas (2.0.110+): delta packages, for clients that can fall back to the same release's full package when the precheck rejects them. 2.0.109 and
	// earlier do not know this field (unknown fields are ignored) and select only from Artifacts; so an old client installed from a cloud image or an offline
	// package (the unchanged layers are not in its local images) never selects a delta it cannot apply, and gets the full package.
	Deltas []Artifact `json:"deltas,omitempty"`
	// OwnImages (2.0.141): the archives of the images the release builds itself (MinIO, Patroni, keepalived; internal/ownimages), for an ONLINE installation that has no offline package.
	// Additive: 2.0.140 and earlier decode the manifest without strict field checking and never look at it (own_images_test.go keeps a copy of their decoder). The archives are
	// only a transport: what makes one acceptable is the signed record (own-images.json) that came with the signed patch; see own_images.go.
	OwnImages []OwnImage `json:"own_images,omitempty"`
}

// Artifact is the downloadable package (.qspatch) of a release.
type Artifact struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Arch   string `json:"arch"`
	// Kind: "full" (applicable on every installation) or "delta" (takes the unchanged layers from the images on the server; smaller).
	Kind           string   `json:"kind"`
	MinFromVersion string   `json:"min_from_version"`
	MaxFromVersion string   `json:"max_from_version,omitempty"`
	Editions       []string `json:"editions,omitempty"`
	Deployments    []string `json:"deployments,omitempty"`
}

// Error is an error with a machine-readable code, shown on the client's status screen.
type Error struct {
	Code string
	Msg  string
	// Reason: the machine-readable rejection reason from the channel server (e.g. not_marketplace); empty if absent. For the English event text.
	Reason string
}

func (e *Error) Error() string { return e.Msg }

func errf(code, format string, a ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, a...)}
}

// Reason returns the channel server's rejection reason (only [a-z0-9_] and at most 64 characters; empty if absent).
func Reason(err error) string {
	var e *Error
	if !errors.As(err, &e) || len(e.Reason) > 64 {
		return ""
	}
	for _, r := range e.Reason {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return ""
		}
	}
	return e.Reason
}

// Code returns the error's code ("internal" for an error without a code).
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "internal"
}

// Error codes (the UI has a patch.channel.err.<code> translation).
const (
	ErrCodeUnreachable  = "channel_unreachable"
	ErrCodeHTTP         = "channel_http"
	ErrCodeTooLarge     = "channel_too_large"
	ErrCodeSignature    = "channel_signature"
	ErrCodeUntrusted    = "channel_untrusted"
	ErrCodeInvalid      = "channel_invalid"
	ErrCodeExpired      = "channel_expired"
	ErrCodeFuture       = "channel_future"
	ErrCodeRollback     = "channel_rollback"
	ErrCodeEquivocation = "channel_equivocation"
	ErrCodeWrongChannel = "channel_mismatch"
	ErrCodeRedirect     = "channel_redirect"
	ErrCodeDownload     = "download_failed"
	ErrCodeSize         = "download_size"
	ErrCodeConfig       = "channel_config"
	// ErrCodeForbidden: the channel server refused the download (no authorization/expired) or the authorization endpoint did not accept the proof.
	ErrCodeForbidden = "download_forbidden"
	// ErrCodeNotEntitled: the authorization endpoint did not count the installation as Enterprise (no license, expired, Community).
	ErrCodeNotEntitled = "not_entitled"
)

// SignedMessage is the bytes that are signed: the context + the exact bytes of the manifest.
func SignedMessage(raw []byte) []byte {
	msg := make([]byte, 0, len(signingContext)+len(raw))
	return append(append(msg, signingContext...), raw...)
}

// Sign produces the detached signature document (manifest.sig) for the manifest; the format is the same as the patch signature.
func Sign(priv ed25519.PrivateKey, raw []byte) ([]byte, error) {
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok || len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid private key")
	}
	sig := patch.Signature{Algorithm: "ed25519", KeyID: patch.KeyID(pub), Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, SignedMessage(raw)))}
	out, err := json.MarshalIndent(sig, "", "  ")
	return append(out, '\n'), err
}

// ParseSignature decodes the manifest.sig document.
func ParseSignature(doc []byte) (keyID string, sig []byte, err error) {
	if len(doc) == 0 || len(doc) > MaxSignatureBytes {
		return "", nil, errf(ErrCodeSignature, "imza belgesi boş ya da çok büyük (%d bayt)", len(doc))
	}
	var s patch.Signature
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return "", nil, errf(ErrCodeSignature, "imza belgesi okunamadı: %v", err)
	}
	if s.Algorithm != "ed25519" || len(s.KeyID) != 16 {
		return "", nil, errf(ErrCodeSignature, "imza belgesi desteklenmiyor (algoritma %q)", s.Algorithm)
	}
	raw, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil || len(raw) != ed25519.SignatureSize {
		return "", nil, errf(ErrCodeSignature, "imza değeri bozuk")
	}
	return s.KeyID, raw, nil
}

// VerifyWith verifies the manifest's signature against the trust store (a revoked key never passes). The key is not taken from the signature document:
// its identity is looked up in the trust store.
func VerifyWith(ts *patch.TrustStore, raw, sigDoc []byte) (patch.TrustedKey, error) {
	if len(raw) == 0 || len(raw) > MaxManifestBytes {
		return patch.TrustedKey{}, errf(ErrCodeTooLarge, "bildirge boş ya da çok büyük (%d bayt)", len(raw))
	}
	keyID, sig, err := ParseSignature(sigDoc)
	if err != nil {
		return patch.TrustedKey{}, err
	}
	k, err := ts.Verify(keyID, SignedMessage(raw), sig)
	switch {
	case err == nil:
		return k, nil
	case errors.Is(err, patch.ErrRevoked):
		return patch.TrustedKey{}, errf(ErrCodeUntrusted, "bildirgeyi imzalayan anahtar (%s) iptal edilmiş", keyID)
	case errors.Is(err, patch.ErrUntrusted):
		return patch.TrustedKey{}, errf(ErrCodeUntrusted, "bildirge güvenilen bir anahtarla imzalanmamış (anahtar %s)", keyID)
	default:
		return patch.TrustedKey{}, errf(ErrCodeSignature, "bildirgenin imzası geçersiz")
	}
}

// Digest is the SHA-256 of the manifest bytes (stored to catch different content being published under the same sequence number).
func Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Parse decodes a manifest whose signature has been verified and bounds its content. Unknown fields are ignored (forward compatibility; the content is signed),
// but the format version must match exactly.
func Parse(raw []byte) (*Manifest, error) {
	if len(raw) == 0 || len(raw) > MaxManifestBytes {
		return nil, errf(ErrCodeTooLarge, "bildirge boş ya da çok büyük (%d bayt)", len(raw))
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&m); err != nil {
		return nil, errf(ErrCodeInvalid, "bildirge okunamadı: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errf(ErrCodeInvalid, "bildirgenin sonunda fazladan veri var")
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func (m *Manifest) validate() error {
	bad := func(format string, a ...any) error { return errf(ErrCodeInvalid, "bildirge geçersiz: "+format, a...) }
	if m.Format != Format {
		return bad("biçim %q desteklenmiyor (beklenen %q)", m.Format, Format)
	}
	if !channelRe.MatchString(m.Channel) {
		return bad("kanal adı %q", m.Channel)
	}
	if m.Sequence <= 0 {
		return bad("sıra numarası pozitif olmalı")
	}
	if m.IssuedAt.IsZero() || m.ExpiresAt.IsZero() || !m.ExpiresAt.After(m.IssuedAt) {
		return bad("düzenlenme/son geçerlilik tarihleri")
	}
	if m.ExpiresAt.Sub(m.IssuedAt) > MaxValidity {
		return bad("geçerlilik süresi %s'den uzun olamaz", MaxValidity)
	}
	if m.DownloadAuth != "" && !ValidPath(m.DownloadAuth) {
		return bad("download_auth yolu %q güvenli değil", m.DownloadAuth)
	}
	if len(m.Releases) > maxReleases {
		return bad("%d'den fazla sürüm", maxReleases)
	}
	seen := map[string]bool{}
	for i := range m.Releases {
		r := &m.Releases[i]
		if _, err := patch.ParseVersion(r.Version); err != nil {
			return bad("sürüm %q: %v", r.Version, err)
		}
		if seen[r.Version] {
			return bad("sürüm %s iki kez listelenmiş", r.Version)
		}
		seen[r.Version] = true
		if len(r.Title) > maxTitle || len(r.Notes) > maxNotes {
			return bad("sürüm %s: başlık ya da notlar çok uzun", r.Version)
		}
		// Artifacts cannot be empty: old clients read only it (in addition to Deltas, at least one full package is required).
		if len(r.Artifacts) == 0 || len(r.Artifacts)+len(r.Deltas) > maxArtifacts {
			return bad("sürüm %s: paket sayısı %d", r.Version, len(r.Artifacts)+len(r.Deltas))
		}
		paths := map[string]bool{}
		for j := range r.Artifacts {
			a := &r.Artifacts[j]
			if err := a.validate(r.Version); err != nil {
				return bad("sürüm %s, paket %d: %v", r.Version, j+1, err)
			}
			if paths[a.Path] {
				return bad("sürüm %s: %s iki kez listelenmiş", r.Version, a.Path)
			}
			paths[a.Path] = true
		}
		for j := range r.Deltas {
			a := &r.Deltas[j]
			if a.Kind != "delta" {
				return bad("sürüm %s, fark paketi %d: tür %q (deltas yalnız delta içerir)", r.Version, j+1, a.Kind)
			}
			if err := a.validate(r.Version); err != nil {
				return bad("sürüm %s, fark paketi %d: %v", r.Version, j+1, err)
			}
			if paths[a.Path] {
				return bad("sürüm %s: %s iki kez listelenmiş", r.Version, a.Path)
			}
			paths[a.Path] = true
		}
		if err := r.validateOwnImages(paths); err != nil {
			return bad("sürüm %s: %v", r.Version, err)
		}
	}
	return nil
}

func (a *Artifact) validate(version string) error {
	if !ValidPath(a.Path) {
		return fmt.Errorf("yol %q güvenli değil (kanal kökünden göreli olmalı)", a.Path)
	}
	if !hexRe.MatchString(a.SHA256) {
		return errors.New("sha256 64 küçük onaltılık karakter olmalı")
	}
	if a.Size <= 0 || a.Size > MaxArtifactBytes {
		return fmt.Errorf("boyut %d sınır dışı", a.Size)
	}
	if a.Arch != "amd64" && a.Arch != "arm64" {
		return fmt.Errorf("mimari %q", a.Arch)
	}
	if a.Kind != "full" && a.Kind != "delta" {
		return fmt.Errorf("tür %q (full|delta)", a.Kind)
	}
	if _, err := patch.ParseVersion(a.MinFromVersion); err != nil {
		return fmt.Errorf("min_from_version: %v", err)
	}
	if patch.CompareVersions(a.MinFromVersion, version) >= 0 {
		return errors.New("min_from_version sürümden küçük olmalı")
	}
	if a.Kind == "delta" && a.MaxFromVersion == "" {
		// A delta is applied only on an installation that has the layers of the release it was produced from; a delta without an upper bound fails on older installations.
		return errors.New("delta paket max_from_version gerektirir")
	}
	if a.MaxFromVersion != "" {
		if _, err := patch.ParseVersion(a.MaxFromVersion); err != nil {
			return fmt.Errorf("max_from_version: %v", err)
		}
		if patch.CompareVersions(a.MaxFromVersion, a.MinFromVersion) < 0 || patch.CompareVersions(a.MaxFromVersion, version) >= 0 {
			return errors.New("max_from_version aralığı geçersiz")
		}
	}
	for _, e := range a.Editions {
		if !knownEditions[e] {
			return fmt.Errorf("sürüm türü %q", e)
		}
	}
	for _, d := range a.Deployments {
		if !knownDeployments[d] {
			return fmt.Errorf("kurulum türü %q", d)
		}
	}
	return nil
}

// ValidPath reports whether the package path is relative to the channel root and safe (no scheme, host, "..", absolute path, or query).
func ValidPath(p string) bool {
	if !pathRe.MatchString(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." || strings.Contains(seg, "..") {
			return false
		}
	}
	return true
}

// ValidChannel checks the format of the channel name.
func ValidChannel(s string) bool { return channelRe.MatchString(s) }

// Prev is the manifest the client most recently accepted (against rollback and different-content-under-the-same-sequence-number attacks).
type Prev struct {
	Channel  string
	Sequence int64
	Digest   string
}

// Accept checks that a manifest whose signature has been verified and which has been decoded is acceptable for this client: the requested channel, not expired,
// not issued in the future, the sequence number is not going backwards, and the same sequence number does not carry different content.
func Accept(m *Manifest, raw []byte, want string, prev Prev, now time.Time) error {
	if m.Channel != want {
		return errf(ErrCodeWrongChannel, "bildirge %q kanalı için, beklenen %q", m.Channel, want)
	}
	if now.After(m.ExpiresAt) {
		return errf(ErrCodeExpired, "bildirgenin süresi %s tarihinde dolmuş (yayıncı yeniden imzalamamış ya da bu sunucunun saati ileride)",
			m.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if m.IssuedAt.After(now.Add(MaxFutureSkew)) {
		return errf(ErrCodeFuture, "bildirge gelecekte düzenlenmiş görünüyor (%s): bu sunucunun saati geride olabilir",
			m.IssuedAt.UTC().Format(time.RFC3339))
	}
	if prev.Channel == want && prev.Sequence > 0 {
		if m.Sequence < prev.Sequence {
			return errf(ErrCodeRollback, "bildirgenin sıra numarası (%d) daha önce görülenden (%d) küçük: eski bir bildirge yeniden sunuluyor", m.Sequence, prev.Sequence)
		}
		if m.Sequence == prev.Sequence && prev.Digest != "" && Digest(raw) != prev.Digest {
			return errf(ErrCodeEquivocation, "aynı sıra numarasıyla (%d) farklı bir bildirge sunuluyor", m.Sequence)
		}
	}
	return nil
}

// Env is the information by which the client identifies itself.
type Env struct {
	Installed  string
	Arch       string
	Edition    string
	Deployment string
}

// Prefs are the administrator's release preferences and the releases that have failed in an automatic attempt.
type Prefs struct {
	// If Pinned is not empty, no release newer than this one is selected (release pinning).
	Pinned string
	// Skipped: these releases are never selected (the administrator skipped them).
	Skipped []string
	// NoDelta: the delta package of these releases is not selected; the full package is selected. If a delta package was rejected in the precheck on this installation
	// (the unchanged layers are not in the local images: a server installed from an AMI/Azure image or an offline package), the controller adds the release here.
	NoDelta []string
}

// Candidate is the release selected for the installation and its package.
type Candidate struct {
	Release  Release
	Artifact Artifact
}

// Choice is the selection result: the applicable candidate (nil if none) and the newest release in the channel (because of it if the candidate is older than it, or if there is none).
type Choice struct {
	Candidate *Candidate
	Newest    string
	// NewestBlocked is why the newest release was not selected (empty: it was selected or there is no newer release). Codes: pinned, skipped, no_artifact.
	NewestBlocked string
}

// Matches reports whether the package suits this installation.
func (a *Artifact) Matches(env Env) bool {
	if a.Arch != env.Arch {
		return false
	}
	if patch.CompareVersions(env.Installed, a.MinFromVersion) < 0 {
		return false
	}
	if a.MaxFromVersion != "" && patch.CompareVersions(env.Installed, a.MaxFromVersion) > 0 {
		return false
	}
	if len(a.Editions) > 0 && !contains(a.Editions, env.Edition) {
		return false
	}
	if len(a.Deployments) > 0 && !contains(a.Deployments, env.Deployment) {
		return false
	}
	return true
}

// Select picks, among releases NEWER than the installed one (never equal or older), the newest one that has a suitable package. If a release has no package
// for this installation (e.g. it can only be upgraded from a newer intermediate release), an older one is considered: the next check continues from that intermediate
// release (multi-step upgrade). Within the same release, a delta package is preferred if suitable (small), otherwise the full package.
func Select(m *Manifest, env Env, prefs Prefs) Choice {
	if _, err := patch.ParseVersion(env.Installed); err != nil {
		return Choice{}
	}
	rels := make([]Release, 0, len(m.Releases))
	for _, r := range m.Releases {
		if patch.CompareVersions(r.Version, env.Installed) > 0 {
			rels = append(rels, r)
		}
	}
	sort.Slice(rels, func(i, j int) bool { return patch.CompareVersions(rels[i].Version, rels[j].Version) > 0 })
	var ch Choice
	if len(rels) == 0 {
		return ch
	}
	ch.Newest = rels[0].Version
	for i, r := range rels {
		reason := ""
		switch {
		case prefs.Pinned != "" && patch.CompareVersions(r.Version, prefs.Pinned) > 0:
			reason = "pinned"
		case contains(prefs.Skipped, r.Version):
			reason = "skipped"
		}
		var pick *Artifact
		if reason == "" {
			for _, kind := range []string{"delta", "full"} {
				if kind == "delta" && contains(prefs.NoDelta, r.Version) {
					continue
				}
				for _, list := range [][]Artifact{r.Deltas, r.Artifacts} {
					for j := range list {
						if a := &list[j]; a.Kind == kind && a.Matches(env) {
							pick = a
							break
						}
					}
					if pick != nil {
						break
					}
				}
				if pick != nil {
					break
				}
			}
			if pick == nil {
				reason = "no_artifact"
			}
		}
		if i == 0 {
			ch.NewestBlocked = reason
		}
		if pick != nil {
			ch.Candidate = &Candidate{Release: r, Artifact: *pick}
			return ch
		}
	}
	return ch
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// SelectOfficial picks the package for the source-to-official switch (2.0.140): the newest release that is the installed version OR newer and
// has a FULL package matching this install (never a delta, pins and skips ignored: the admin asked for exactly this). An older eligible release
// is tried when the newest has no package for this install.
func SelectOfficial(m *Manifest, env Env) Choice {
	var ch Choice
	if _, err := patch.ParseVersion(env.Installed); err != nil {
		return ch
	}
	rels := make([]Release, 0, len(m.Releases))
	for _, r := range m.Releases {
		if patch.CompareVersions(r.Version, env.Installed) >= 0 {
			rels = append(rels, r)
		}
	}
	sort.Slice(rels, func(i, j int) bool { return patch.CompareVersions(rels[i].Version, rels[j].Version) > 0 })
	if len(rels) > 0 {
		ch.Newest = rels[0].Version
	}
	for i, r := range rels {
		for j := range r.Artifacts {
			if a := &r.Artifacts[j]; a.Kind == "full" && a.Matches(env) {
				ch.Candidate = &Candidate{Release: r, Artifact: *a}
				return ch
			}
		}
		if i == 0 {
			ch.NewestBlocked = "no_artifact"
		}
	}
	return ch
}
