// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package patch defines the QubeSight signed patch package (".qspatch") used by the in-app "Yama Yönetimi" updater.
//
// A patch is a plain tar archive whose first two entries are the manifest and its detached Ed25519 signature,
// followed by the payload files the manifest lists (container image archives, release notes). Nothing in the
// archive is trusted before the signature over the exact manifest bytes verifies against a key from the local
// trust store, and every payload file must then match the SHA-256 and size the signed manifest declares.
//
// The package is deliberately free of Docker/Compose knowledge: it only produces and verifies packages.
package patch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// FormatV1 is a full package: every image archive is complete.
	FormatV1 = "qubesight-patch/1"
	// FormatV2 is a delta package: an image may leave out layers the target already has (ImageSpec.BaseLayers). Updaters that only
	// know FormatV1 refuse it as an unsupported format, never half-apply it.
	FormatV2 = "qubesight-patch/2"
	// Product is the product identifier a patch must declare.
	Product = "qubesight"

	// ManifestName and SignatureName are the two leading archive entries.
	ManifestName  = "manifest.json"
	SignatureName = "manifest.sig"
	// PayloadDir prefixes every payload file inside the archive.
	PayloadDir = "payload/"

	// PolicyExpandOnly means the schema change only adds objects (parallel change), so the previous release keeps
	// working against the new schema and an automatic rollback never has to touch the database.
	PolicyExpandOnly = "expand_only"
	// PolicyNone means the patch does not change the metadata schema.
	PolicyNone = "none"

	// Strategies a service can be rolled out with.
	StrategyBlueGreen = "blue_green" // start a second replica on the new image, switch traffic, retire the old one
	StrategyRecreate  = "recreate"   // edge services bound to host ports: replace in place (short, documented gap)
	StrategySelf      = "self"       // gateway/updater: replaced by a detached helper after the run

	maxManifestBytes  = 1 << 20
	maxSignatureBytes = 8 << 10
	maxNotesBytes     = 16 << 10
	maxFiles          = 64
)

// ServicePolicy lists which compose services a patch may touch and with which strategies. Stateful infrastructure
// (ClickHouse, Redpanda, the metadata database) is intentionally absent: its upgrades are separate procedures.
var ServicePolicy = map[string][]string{
	"control-plane": {StrategyBlueGreen},
	"worker":        {StrategyBlueGreen},
	"ui":            {StrategyBlueGreen},
	"snmp-trap":     {StrategyRecreate},
	"gateway":       {StrategySelf},
	"updater":       {StrategySelf},
}

// ImageRepo is the image repository a service may be patched with (default: qubesight/<service>). The SNMP trap
// receiver runs the worker image in its own role, so it ships the worker repository.
var ImageRepo = map[string]string{"snmp-trap": "qubesight/worker"}

// ServiceOrder is the rollout order: processing first, then the API, then the UI that talks to it, then edge/ops.
var ServiceOrder = []string{"worker", "control-plane", "ui", "snmp-trap", "gateway", "updater"}

// RepoFor returns the image repository a patch may use for the service.
func RepoFor(service string) string {
	if r, ok := ImageRepo[service]; ok {
		return r
	}
	return "qubesight/" + service
}

var (
	idPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	imageRefRe    = regexp.MustCompile(`^qubesight/[a-z0-9][a-z0-9-]{0,40}:[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	sha256HexRe   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	imageIDRe     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	payloadPathRe = regexp.MustCompile(`^payload/[A-Za-z0-9][A-Za-z0-9._/-]{0,200}$`)
)

// Manifest is the signed description of a patch. Field order is irrelevant for verification because the
// signature covers the exact bytes of manifest.json as stored in the archive.
type Manifest struct {
	Format       string        `json:"format"`
	Product      string        `json:"product"`
	ID           string        `json:"id"`
	Version      string        `json:"version"`
	Title        string        `json:"title"`
	Notes        string        `json:"notes,omitempty"`
	CreatedAt    string        `json:"created_at"`
	MinInstalled string        `json:"min_installed_version"`
	MaxInstalled string        `json:"max_installed_version,omitempty"`
	Architecture string        `json:"architecture"`
	Schema       SchemaSpec    `json:"schema"`
	Services     []ServiceSpec `json:"services"`
	Files        []FileEntry   `json:"files"`
	// RollbackSafe states that the previous release runs correctly against the schema this patch leaves behind.
	RollbackSafe bool `json:"rollback_safe"`
}

// SchemaSpec describes the metadata (PostgreSQL) schema change the patch carries inside its control-plane image.
type SchemaSpec struct {
	// Target is the highest migration version the new control-plane image applies (0 = no change).
	Target int    `json:"target"`
	Policy string `json:"policy"`
}

// ServiceSpec is one compose service the patch replaces.
type ServiceSpec struct {
	Name     string    `json:"name"`
	Strategy string    `json:"strategy"`
	Image    ImageSpec `json:"image"`
}

// ImageSpec identifies a container image shipped in the patch. ID is the content-addressed image ID
// ("sha256:...") that must match after `docker load`.
type ImageSpec struct {
	Ref  string `json:"ref"`
	ID   string `json:"id"`
	File string `json:"file"`
	// BaseLayers (FormatV2 only) are the diff ids ("sha256:...", uncompressed layer digests) the archive leaves out: the updater takes them
	// from the local image store, checks each one's digest and assembles the complete archive before loading it (delta.go).
	BaseLayers []string `json:"base_layers,omitempty"`
}

// Delta reports whether any image of the patch leaves out base layers.
func (m *Manifest) Delta() bool {
	for _, s := range m.Services {
		if len(s.Image.BaseLayers) > 0 {
			return true
		}
	}
	return false
}

// FileEntry is a payload file with its expected digest and size.
type FileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Sentinel errors let callers (and the UI) tell integrity failures apart from compatibility ones.
var (
	ErrFormat          = errors.New("patch: unsupported or malformed package")
	ErrUntrusted       = errors.New("patch: signature key is not in the trust store")
	ErrBadSignature    = errors.New("patch: manifest signature verification failed")
	ErrUnsigned        = errors.New("patch: package carries no signature")
	ErrDigestMismatch  = errors.New("patch: payload digest does not match the signed manifest")
	ErrPackageMismatch = errors.New("patch: package SHA-256 does not match the expected value")
	ErrTooLarge        = errors.New("patch: package exceeds the size limit")
	ErrIncompatible    = errors.New("patch: not applicable to the installed release")
)

// ParseManifest decodes manifest bytes strictly: unknown fields and trailing data are rejected so a signed
// manifest cannot smuggle in fields an older updater would silently ignore.
func ParseManifest(raw []byte) (*Manifest, error) {
	if len(raw) == 0 || len(raw) > maxManifestBytes {
		return nil, fmt.Errorf("%w: manifest size %d", ErrFormat, len(raw))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%w: manifest: %v", ErrFormat, err)
	}
	// More() is false for a stray closing bracket, so ask for the next token instead: only a clean end of input passes.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: manifest has trailing data", ErrFormat)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks structural rules that do not depend on the host (the host-dependent checks live in Check).
func (m *Manifest) Validate() error {
	bad := func(format string, a ...any) error { return fmt.Errorf("%w: %s", ErrFormat, fmt.Sprintf(format, a...)) }
	if m.Format != FormatV1 && m.Format != FormatV2 {
		return bad("format %q (expected %s or %s)", m.Format, FormatV1, FormatV2)
	}
	if (m.Format == FormatV2) != m.Delta() {
		return bad("format %s does not match the image layers (base layers are allowed, and required, only in %s)", m.Format, FormatV2)
	}
	if m.Product != Product {
		return bad("product %q", m.Product)
	}
	if !idPattern.MatchString(m.ID) {
		return bad("invalid patch id %q", m.ID)
	}
	if _, err := ParseVersion(m.Version); err != nil {
		return bad("version: %v", err)
	}
	if _, err := ParseVersion(m.MinInstalled); err != nil {
		return bad("min_installed_version: %v", err)
	}
	if m.MaxInstalled != "" {
		if _, err := ParseVersion(m.MaxInstalled); err != nil {
			return bad("max_installed_version: %v", err)
		}
		if CompareVersions(m.MaxInstalled, m.MinInstalled) < 0 {
			return bad("max_installed_version is lower than min_installed_version")
		}
	}
	if CompareVersions(m.Version, m.MinInstalled) <= 0 {
		return bad("version %s is not newer than min_installed_version %s", m.Version, m.MinInstalled)
	}
	if strings.TrimSpace(m.Title) == "" || len(m.Title) > 200 {
		return bad("title is required (max 200 characters)")
	}
	if len(m.Notes) > maxNotesBytes {
		return bad("notes exceed %d bytes", maxNotesBytes)
	}
	if _, err := time.Parse(time.RFC3339, m.CreatedAt); err != nil {
		return bad("created_at must be RFC 3339")
	}
	switch m.Architecture {
	case "amd64", "arm64":
	default:
		return bad("architecture %q (expected amd64 or arm64)", m.Architecture)
	}
	switch m.Schema.Policy {
	case PolicyExpandOnly:
		if m.Schema.Target <= 0 {
			return bad("schema policy %s needs a positive target", PolicyExpandOnly)
		}
	case PolicyNone:
		if m.Schema.Target != 0 {
			return bad("schema policy %s must not set a target", PolicyNone)
		}
	default:
		return bad("schema policy %q is not supported by the in-app updater (only %s or %s)", m.Schema.Policy, PolicyExpandOnly, PolicyNone)
	}
	if len(m.Services) == 0 {
		return bad("the patch replaces no service")
	}
	if len(m.Files) == 0 || len(m.Files) > maxFiles {
		return bad("file list must have 1..%d entries", maxFiles)
	}

	files := make(map[string]FileEntry, len(m.Files))
	for _, f := range m.Files {
		if !payloadPathRe.MatchString(f.Path) || strings.Contains(f.Path, "..") || strings.Contains(f.Path, "//") || strings.HasSuffix(f.Path, "/") {
			return bad("invalid payload path %q", f.Path)
		}
		if !sha256HexRe.MatchString(f.SHA256) {
			return bad("file %s: sha256 must be 64 lowercase hex characters", f.Path)
		}
		if f.Size < 0 {
			return bad("file %s: negative size", f.Path)
		}
		if _, dup := files[f.Path]; dup {
			return bad("duplicate payload path %s", f.Path)
		}
		files[f.Path] = f
	}

	seen := map[string]bool{}
	referenced := map[string]string{}
	for _, s := range m.Services {
		allowed, ok := ServicePolicy[s.Name]
		if !ok {
			return bad("service %q cannot be patched by the in-app updater", s.Name)
		}
		if seen[s.Name] {
			return bad("service %s listed twice", s.Name)
		}
		seen[s.Name] = true
		if !containsString(allowed, s.Strategy) {
			return bad("service %s: strategy %q not allowed (allowed: %s)", s.Name, s.Strategy, strings.Join(allowed, ", "))
		}
		if !imageRefRe.MatchString(s.Image.Ref) || !strings.HasPrefix(s.Image.Ref, RepoFor(s.Name)+":") {
			return bad("service %s: image ref %q must be %s:<tag>", s.Name, s.Image.Ref, RepoFor(s.Name))
		}
		if !imageIDRe.MatchString(s.Image.ID) {
			return bad("service %s: image id must be sha256:<64 hex>", s.Name)
		}
		if len(s.Image.BaseLayers) > 128 {
			return bad("service %s: too many base layers", s.Name)
		}
		dupLayer := map[string]bool{}
		for _, l := range s.Image.BaseLayers {
			if !imageIDRe.MatchString(l) || dupLayer[l] {
				return bad("service %s: base layer %q must be a unique sha256:<64 hex>", s.Name, l)
			}
			dupLayer[l] = true
		}
		if _, ok := files[s.Image.File]; !ok {
			return bad("service %s: image file %q is not in the file list", s.Name, s.Image.File)
		}
		// Two services may share one archive only when it is literally the same image (worker + snmp-trap).
		if prev, shared := referenced[s.Image.File]; shared && prev != s.Image.ID+strings.Join(s.Image.BaseLayers, ",") {
			return bad("image file %q is used by services with different image ids", s.Image.File)
		}
		referenced[s.Image.File] = s.Image.ID + strings.Join(s.Image.BaseLayers, ",")
	}
	if m.Schema.Policy == PolicyExpandOnly && !seen["control-plane"] {
		return bad("a schema change must ship with a control-plane image (it carries the migrations)")
	}
	return nil
}

// FileMap returns the payload files keyed by path.
func (m *Manifest) FileMap() map[string]FileEntry {
	out := make(map[string]FileEntry, len(m.Files))
	for _, f := range m.Files {
		out[f.Path] = f
	}
	return out
}

// OrderedServices returns the services in rollout order (ServiceOrder), regardless of manifest order.
func (m *Manifest) OrderedServices() []ServiceSpec {
	rank := make(map[string]int, len(ServiceOrder))
	for i, n := range ServiceOrder {
		rank[n] = i
	}
	out := append([]ServiceSpec(nil), m.Services...)
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Name] < rank[out[j].Name] })
	return out
}

// Check verifies the patch applies to the installed release on the given architecture.
// current may be "" when the installed release is unknown, which is an incompatibility, never a pass.
func (m *Manifest) Check(installed, arch string) error {
	return m.CheckFor(installed, arch, CheckOptions{})
}

// CheckOptions changes what CheckFor accepts.
type CheckOptions struct {
	// SourceSwitch allows the patch to carry the SAME version as the installed one (a source build replaced by the official build of that
	// version). Older versions stay refused. It is set only on a staged record that an admin marked for the switch.
	SourceSwitch bool
}

// CheckFor is Check with options.
func (m *Manifest) CheckFor(installed, arch string, opt CheckOptions) error {
	if _, err := ParseVersion(installed); err != nil {
		return fmt.Errorf("%w: installed release %q is not a semantic version", ErrIncompatible, installed)
	}
	if CompareVersions(installed, m.MinInstalled) < 0 {
		return fmt.Errorf("%w: installed %s is older than the minimum %s this patch supports", ErrIncompatible, installed, m.MinInstalled)
	}
	if m.MaxInstalled != "" && CompareVersions(installed, m.MaxInstalled) > 0 {
		return fmt.Errorf("%w: installed %s is newer than the maximum %s this patch supports", ErrIncompatible, installed, m.MaxInstalled)
	}
	if c := CompareVersions(m.Version, installed); c == 0 && opt.SourceSwitch {
		// same version, official build over a source build: allowed
	} else if c == 0 {
		// A rebuilt patch with the same number is not "a downgrade": say what to do (2.0.124 lab: the refusal read as a version-order problem).
		return fmt.Errorf("%w: patch version %s is the same as the installed %s (not newer; downgrades are refused). A rebuilt patch must carry a new version number: bump the version and build it again, or roll back first to re-apply the same version", ErrIncompatible, m.Version, installed)
	} else if c < 0 {
		return fmt.Errorf("%w: patch version %s is not newer than installed %s (downgrades are refused)", ErrIncompatible, m.Version, installed)
	}
	if arch != "" && m.Architecture != arch {
		return fmt.Errorf("%w: patch is built for %s but this host is %s", ErrIncompatible, m.Architecture, arch)
	}
	return nil
}

// ---- versions ----

// Version is a MAJOR.MINOR.PATCH release number.
type Version struct{ Major, Minor, Patch int }

// versionRe is the whole grammar of a release number: three plain decimal numbers without signs, padding or leading zeros.
var versionRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)

// ParseVersion accepts only plain numeric MAJOR.MINOR.PATCH (no "v" prefix, no pre-release suffix, no sign, no
// surrounding whitespace) so that comparisons are unambiguous and the raw string that ends up in .env and the release
// record is exactly the canonical one.
func ParseVersion(s string) (Version, error) {
	m := versionRe.FindStringSubmatch(s)
	if m == nil {
		return Version{}, errors.New("expected MAJOR.MINOR.PATCH, got " + strconv.Quote(s))
	}
	var n [3]int
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1]) // at most six digits: cannot overflow
	}
	return Version{n[0], n[1], n[2]}, nil
}

// CompareVersions returns -1, 0 or 1. Unparseable values compare as lower than any valid version.
func CompareVersions(a, b string) int {
	va, ea := ParseVersion(a)
	vb, eb := ParseVersion(b)
	switch {
	case ea != nil && eb != nil:
		return 0
	case ea != nil:
		return -1
	case eb != nil:
		return 1
	}
	for _, d := range [][2]int{{va.Major, vb.Major}, {va.Minor, vb.Minor}, {va.Patch, vb.Patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
