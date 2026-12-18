// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package patch

import (
	"archive/tar"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type fixture struct {
	t     *testing.T
	priv  ed25519.PrivateKey
	trust *TrustStore
	pkg   []byte
	man   *Manifest
}

func randBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func imageID(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// newFixture assembles a two-service package (control-plane + ui) signed by a fresh key that the returned trust
// store trusts. mutate may adjust the manifest before it is built.
func newFixture(t *testing.T, mutate func(*Manifest)) *fixture {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	trust := NewTrustStore(TrustedKey{Name: "test-release", Key: pub})
	dir := t.TempDir()
	cp := randBytes(t, 70_000)
	ui := randBytes(t, 33_333)
	cpPath, uiPath := filepath.Join(dir, "cp.tar"), filepath.Join(dir, "ui.tar")
	if err := os.WriteFile(cpPath, cp, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uiPath, ui, 0o600); err != nil {
		t.Fatal(err)
	}
	m := Manifest{
		ID: "2.1.0-1", Version: "2.1.0", Title: "Test patch", Notes: "notes",
		MinInstalled: "2.0.0", Architecture: "arm64", RollbackSafe: true,
		Schema: SchemaSpec{Target: 20, Policy: PolicyExpandOnly},
		Services: []ServiceSpec{
			{Name: "ui", Strategy: StrategyBlueGreen, Image: ImageSpec{Ref: "qubesight/ui:2.1.0", ID: imageID(ui), File: "payload/images/ui.tar"}},
			{Name: "control-plane", Strategy: StrategyBlueGreen, Image: ImageSpec{Ref: "qubesight/control-plane:2.1.0", ID: imageID(cp), File: "payload/images/control-plane.tar"}},
		},
	}
	if mutate != nil {
		mutate(&m)
	}
	var buf bytes.Buffer
	built, err := Build(&buf, BuildInput{Manifest: m, Sources: map[string]string{
		"payload/images/control-plane.tar": cpPath,
		"payload/images/ui.tar":            uiPath,
	}}, priv)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return &fixture{t: t, priv: priv, trust: trust, pkg: buf.Bytes(), man: built}
}

func (f *fixture) extract(pkg []byte, want string) (*Verification, string, error) {
	f.t.Helper()
	dest := filepath.Join(f.t.TempDir(), "stage")
	v, err := Extract(bytes.NewReader(pkg), dest, f.trust, Limits{}, want)
	return v, dest, err
}

func TestExtract_HappyPath(t *testing.T) {
	f := newFixture(t, nil)
	sum := sha256.Sum256(f.pkg)
	v, dest, err := f.extract(f.pkg, hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if v.PackageSHA256 != hex.EncodeToString(sum[:]) || v.PackageSize != int64(len(f.pkg)) {
		t.Fatalf("package digest/size mismatch: %s %d", v.PackageSHA256, v.PackageSize)
	}
	if v.SignerName != "test-release" || len(v.SignerKeyID) != 16 {
		t.Fatalf("signer not reported: %+v", v)
	}
	if len(v.Files) != 2 {
		t.Fatalf("expected 2 verified files, got %d", len(v.Files))
	}
	for _, fr := range v.Files {
		if !fr.OK {
			t.Fatalf("file %s not ok", fr.Path)
		}
		if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(fr.Path))); err != nil {
			t.Fatalf("payload not written: %v", err)
		}
	}
	// re-verification of the staged copy succeeds, and rejects a flipped byte
	if _, err := VerifyDir(dest, f.trust); err != nil {
		t.Fatalf("VerifyDir: %v", err)
	}
	target := filepath.Join(dest, "payload", "images", "ui.tar")
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(target)
	data[10] ^= 0xff
	if err := os.WriteFile(target, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyDir(dest, f.trust); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("VerifyDir should flag the modified payload, got %v", err)
	}
}

func TestExtract_PackageHashPinned(t *testing.T) {
	f := newFixture(t, nil)
	_, dest, err := f.extract(f.pkg, strings.Repeat("0", 64))
	if !errors.Is(err, ErrPackageMismatch) {
		t.Fatalf("expected ErrPackageMismatch, got %v", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("staging directory must be removed after a failed verification")
	}
}

func TestExtract_TamperedPayloadIsRejected(t *testing.T) {
	f := newFixture(t, nil)
	// flip one byte inside the control-plane image data (found by locating the random block after the headers)
	bad := append([]byte(nil), f.pkg...)
	// the manifest text also names the path, so use the last occurrence: the tar header of the payload entry
	idx := bytes.LastIndex(bad, []byte("payload/images/control-plane.tar"))
	if idx < 0 {
		t.Fatal("payload entry not found")
	}
	bad[idx+512+100] ^= 0x01
	_, dest, err := f.extract(bad, "")
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("expected ErrDigestMismatch, got %v", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("nothing may be left on disk after a digest mismatch")
	}
}

func TestExtract_TamperedManifestFailsSignature(t *testing.T) {
	f := newFixture(t, nil)
	bad := append([]byte(nil), f.pkg...)
	idx := bytes.Index(bad, []byte(`"version": "2.1.0"`))
	if idx < 0 {
		t.Fatal("version field not found in manifest")
	}
	bad[idx+len(`"version": "2.1.`)] = '9' // 2.1.0 -> 2.1.9
	_, _, err := f.extract(bad, "")
	if !errors.Is(err, ErrBadSignature) {
		t.Fatalf("expected ErrBadSignature, got %v", err)
	}
}

func TestExtract_UntrustedAndSelfSignedKeysAreRejected(t *testing.T) {
	f := newFixture(t, nil)
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	f.trust = NewTrustStore(TrustedKey{Name: "someone-else", Key: other})
	_, _, err := f.extract(f.pkg, "")
	if !errors.Is(err, ErrUntrusted) {
		t.Fatalf("a package signed by a key outside the trust store must be refused, got %v", err)
	}
	if _, _, err := (&fixture{t: t, trust: NewTrustStore()}).extract(f.pkg, ""); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("an empty trust store must refuse everything, got %v", err)
	}
}

func TestExtract_UnsignedArchive(t *testing.T) {
	f := newFixture(t, nil)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	data := []byte(`{"format":"qubesight-patch/1"}`)
	_ = tw.WriteHeader(&tar.Header{Name: ManifestName, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(data)
	_ = tw.Close()
	_, _, err := f.extract(buf.Bytes(), "")
	if !errors.Is(err, ErrUnsigned) {
		t.Fatalf("expected ErrUnsigned, got %v", err)
	}
}

func TestExtract_StructuralAttacks(t *testing.T) {
	f := newFixture(t, nil)
	rebuild := func(edit func(tw *tar.Writer)) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		edit(tw)
		_ = tw.Close()
		return buf.Bytes()
	}
	// copy the genuine archive entries so tests can append hostile ones
	type entry struct {
		hdr  tar.Header
		data []byte
	}
	var entries []entry
	tr := tar.NewReader(bytes.NewReader(f.pkg))
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		var b bytes.Buffer
		_, _ = b.ReadFrom(tr)
		entries = append(entries, entry{*h, b.Bytes()})
	}
	writeAll := func(tw *tar.Writer, extra ...entry) {
		for _, e := range append(append([]entry{}, entries...), extra...) {
			h := e.hdr
			h.Size = int64(len(e.data))
			if h.Typeflag == tar.TypeSymlink {
				h.Size = 0
			}
			_ = tw.WriteHeader(&h)
			if h.Size > 0 {
				_, _ = tw.Write(e.data)
			}
		}
	}

	cases := map[string][]byte{
		"extra unlisted file": rebuild(func(tw *tar.Writer) {
			writeAll(tw, entry{tar.Header{Name: "payload/images/evil.tar", Mode: 0o644, Typeflag: tar.TypeReg}, []byte("x")})
		}),
		"symlink entry": rebuild(func(tw *tar.Writer) {
			writeAll(tw, entry{tar.Header{Name: "payload/images/link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink}, nil})
		}),
		"traversal name": rebuild(func(tw *tar.Writer) {
			writeAll(tw, entry{tar.Header{Name: "payload/../../etc/passwd", Mode: 0o644, Typeflag: tar.TypeReg}, []byte("x")})
		}),
		"missing file": rebuild(func(tw *tar.Writer) {
			for _, e := range entries[:len(entries)-1] {
				h := e.hdr
				_ = tw.WriteHeader(&h)
				_, _ = tw.Write(e.data)
			}
		}),
		"payload before manifest": rebuild(func(tw *tar.Writer) {
			last := entries[len(entries)-1]
			h := last.hdr
			_ = tw.WriteHeader(&h)
			_, _ = tw.Write(last.data)
			for _, e := range entries[:len(entries)-1] {
				h := e.hdr
				_ = tw.WriteHeader(&h)
				_, _ = tw.Write(e.data)
			}
		}),
		"duplicate file": rebuild(func(tw *tar.Writer) {
			writeAll(tw, entries[len(entries)-1])
		}),
	}
	trailing := append(append([]byte(nil), f.pkg...), []byte("garbage after the end marker")...)
	cases["trailing data"] = trailing

	for name, pkg := range cases {
		t.Run(name, func(t *testing.T) {
			_, dest, err := f.extract(pkg, "")
			if err == nil {
				t.Fatal("hostile archive was accepted")
			}
			if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
				t.Fatalf("staging directory left behind after %q", name)
			}
		})
	}
}

func TestExtract_SizeLimit(t *testing.T) {
	f := newFixture(t, nil)
	dest := filepath.Join(t.TempDir(), "stage")
	_, err := Extract(bytes.NewReader(f.pkg), dest, f.trust, Limits{MaxPackageBytes: 20_000}, "")
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("staging directory must not survive a size-limit failure")
	}
	_, err = Extract(bytes.NewReader(f.pkg), filepath.Join(t.TempDir(), "s2"), f.trust, Limits{MaxFileBytes: 1000}, "")
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("per-file limit: expected ErrTooLarge, got %v", err)
	}
}

func TestManifestValidation(t *testing.T) {
	base := func() Manifest {
		return *newFixture(t, nil).man
	}
	cases := map[string]func(*Manifest){
		"wrong format":              func(m *Manifest) { m.Format = "qubesight-patch/9" },
		"wrong product":             func(m *Manifest) { m.Product = "other" },
		"bad id":                    func(m *Manifest) { m.ID = "../x" },
		"not newer than min":        func(m *Manifest) { m.Version = "2.0.0" },
		"non semver":                func(m *Manifest) { m.Version = "v2.1" },
		"unpatchable service":       func(m *Manifest) { m.Services[0].Name = "clickhouse" },
		"strategy not allowed":      func(m *Manifest) { m.Services[0].Strategy = StrategyRecreate },
		"foreign image repository":  func(m *Manifest) { m.Services[0].Image.Ref = "docker.io/library/alpine:3.20" },
		"image ref for other svc":   func(m *Manifest) { m.Services[0].Image.Ref = "qubesight/worker:2.1.0" },
		"image id format":           func(m *Manifest) { m.Services[0].Image.ID = "latest" },
		"image file not listed":     func(m *Manifest) { m.Services[0].Image.File = "payload/images/missing.tar" },
		"traversal in file path":    func(m *Manifest) { m.Files[0].Path = "payload/../x" },
		"bad file digest":           func(m *Manifest) { m.Files[0].SHA256 = "abc" },
		"blocking migration policy": func(m *Manifest) { m.Schema.Policy = "blocking" },
		"schema without control-plane": func(m *Manifest) {
			m.Services = []ServiceSpec{m.Services[0]}
			m.Services[0].Name = "ui"
		},
		"unsupported architecture": func(m *Manifest) { m.Architecture = "riscv64" },
		"duplicate service": func(m *Manifest) {
			m.Services = append(m.Services, m.Services[0])
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			m := base()
			mut(&m)
			if err := m.Validate(); !errors.Is(err, ErrFormat) {
				t.Fatalf("expected ErrFormat, got %v", err)
			}
		})
	}
	m := base()
	if err := m.Validate(); err != nil {
		t.Fatalf("baseline manifest must validate: %v", err)
	}
}

func TestCheckCompatibility(t *testing.T) {
	m := newFixture(t, func(m *Manifest) { m.MinInstalled = "2.0.0"; m.MaxInstalled = "2.0.9" }).man
	cases := []struct {
		installed, arch string
		ok              bool
	}{
		{"2.0.0", "arm64", true},
		{"2.0.5", "arm64", true},
		{"1.9.9", "arm64", false}, // below minimum
		{"2.1.0", "arm64", false}, // not older than the patch (downgrade/same)
		{"2.2.0", "arm64", false}, // above maximum
		{"2.0.0", "amd64", false}, // wrong architecture
		{"latest", "arm64", false},
		{"", "arm64", false},
	}
	for _, c := range cases {
		err := m.Check(c.installed, c.arch)
		if c.ok && err != nil {
			t.Errorf("%s/%s should be applicable: %v", c.installed, c.arch, err)
		}
		if !c.ok && !errors.Is(err, ErrIncompatible) {
			t.Errorf("%s/%s should be refused with ErrIncompatible, got %v", c.installed, c.arch, err)
		}
	}
}

func TestCheckForSourceSwitchAllowsOnlySameVersion(t *testing.T) {
	m := newFixture(t, func(m *Manifest) { m.MinInstalled = "2.0.0" }).man // version 2.1.0
	if err := m.CheckFor("2.1.0", "arm64", CheckOptions{}); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("same version without the flag: %v", err)
	}
	if err := m.Check("2.1.0", "arm64"); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("Check must stay unchanged: %v", err)
	}
	if err := m.CheckFor("2.1.0", "arm64", CheckOptions{SourceSwitch: true}); err != nil {
		t.Fatalf("same version with the flag: %v", err)
	}
	if err := m.CheckFor("2.2.0", "arm64", CheckOptions{SourceSwitch: true}); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("a downgrade stays refused even with the flag: %v", err)
	}
	if err := m.CheckFor("2.1.0", "amd64", CheckOptions{SourceSwitch: true}); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("wrong architecture stays refused: %v", err)
	}
}

func TestVersionCompare(t *testing.T) {
	if CompareVersions("2.0.9", "2.0.10") != -1 || CompareVersions("2.10.0", "2.9.0") != 1 || CompareVersions("1.0.0", "1.0.0") != 0 {
		t.Fatal("numeric comparison is wrong")
	}
	if CompareVersions("bogus", "1.0.0") != -1 {
		t.Fatal("an unparseable version must rank below any release")
	}
	for _, bad := range []string{"1.0", "1.0.0.0", "01.0.0", "1.0.x", "v1.0.0", "1.0.0-rc1", "",
		// what strconv.Atoi and TrimSpace used to let through: signs, padding, non-ASCII digits and spaces, huge numbers
		"+2.+1.+0", "-1.0.0", "1.-0.0", " 2.0.0", "2.0.0 ", "2.0.0\n", "\u00a02.0.0", "٢.٠.٠", "1000000.0.0", "2..0", ".2.0"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("%q must not parse", bad)
		}
	}
}

func TestOrderedServices(t *testing.T) {
	f := newFixture(t, nil)
	got := f.man.OrderedServices()
	if got[0].Name != "control-plane" || got[1].Name != "ui" {
		t.Fatalf("rollout order must follow ServiceOrder, got %s then %s", got[0].Name, got[1].Name)
	}
}

func TestTrustDirAndKeyFiles(t *testing.T) {
	dir := t.TempDir()
	key, err := GenerateKeyPair(dir, "release-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateKeyPair(dir, "release-test"); err == nil {
		t.Fatal("generating over an existing signing key must be refused")
	}
	if info, _ := os.Stat(filepath.Join(dir, "release-test.key")); info.Mode().Perm() != 0o600 {
		t.Fatalf("private key must be 0600, got %v", info.Mode().Perm())
	}
	ts := NewTrustStore()
	if err := LoadTrustDir(ts, dir); err != nil {
		t.Fatal(err)
	}
	if ts.Len() != 1 || ts.Keys()[0].ID != key.ID || ts.Keys()[0].Name != "release-test" {
		t.Fatalf("trust dir not loaded: %+v", ts.Keys())
	}
	if err := LoadTrustDir(ts, filepath.Join(dir, "does-not-exist")); err != nil {
		t.Fatalf("a missing trust dir is not an error: %v", err)
	}
	priv, err := ReadPrivateKeyFile(filepath.Join(dir, "release-test.key"))
	if err != nil || KeyID(priv.Public().(ed25519.PublicKey)) != key.ID {
		t.Fatalf("private key round trip failed: %v", err)
	}
	if DefaultTrustStore().Len() != 2 {
		t.Fatal("default trust store must contain exactly the embedded signing and recovery keys")
	}
}

func TestReadManifestUnverified(t *testing.T) {
	f := newFixture(t, nil)
	m, sig, err := ReadManifestUnverified(bytes.NewReader(f.pkg))
	if err != nil || m.ID != "2.1.0-1" || sig.Algorithm != "ed25519" {
		t.Fatalf("inspect failed: %v %+v", err, sig)
	}
}

func TestManifestTrailingDataIsRejected(t *testing.T) {
	f := newFixture(t, nil)
	raw, err := json.MarshalIndent(f.man, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseManifest(raw); err != nil {
		t.Fatalf("the plain manifest must parse: %v", err)
	}
	if _, err := ParseManifest(append(append([]byte(nil), raw...), "\n  \n"...)); err != nil {
		t.Fatalf("trailing whitespace is harmless: %v", err)
	}
	for _, tail := range []string{"}", "]", "{}", "1", "\"x\"", " null", "}}"} {
		if _, err := ParseManifest(append(append([]byte(nil), raw...), tail...)); !errors.Is(err, ErrFormat) {
			t.Errorf("trailing %q must be refused, got %v", tail, err)
		}
	}
}

// The release key also signs offline install bundles. A signature over the bare manifest bytes (what a signer that does
// not know the patch context would produce, or a signature lifted from another document type) must not verify.
func TestSignatureIsBoundToThePatchContext(t *testing.T) {
	f := newFixture(t, nil)
	if _, _, err := f.extract(f.pkg, ""); err != nil {
		t.Fatalf("the properly signed package must verify: %v", err)
	}
	tr := tar.NewReader(bytes.NewReader(f.pkg))
	hdr, err := tr.Next()
	if err != nil || hdr.Name != ManifestName {
		t.Fatalf("first entry: %v %v", hdr, err)
	}
	manifest, _ := io.ReadAll(tr)
	pub := f.priv.Public().(ed25519.PublicKey)
	bare, _ := json.Marshal(Signature{Algorithm: "ed25519", KeyID: KeyID(pub), Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(f.priv, manifest))})

	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	tr = tar.NewReader(bytes.NewReader(f.pkg))
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		data, _ := io.ReadAll(tr)
		if h.Name == SignatureName {
			data = bare
			h.Size = int64(len(data))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	if _, _, err := f.extract(out.Bytes(), ""); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("a signature without the patch context must be refused, got %v", err)
	}
}

// ---- image id derivation from the archive ----

func tarWith(t *testing.T, files map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "image.tar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(files[n])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(files[n]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestInspectArchive_ClassicLayoutUsesTheConfigDigest(t *testing.T) {
	cfg := []byte(`{"architecture":"amd64","os":"linux","config":{}}`)
	other := []byte(`{"architecture":"arm64","os":"linux"}`)
	manifest := fmt.Sprintf(`[{"Config":"%s.json","RepoTags":["qubesight/control-plane:2.0.1"],"Layers":["l1/layer.tar"]},{"Config":"%s.json","RepoTags":["qubesight/other:1"],"Layers":[]}]`, digestOf(cfg), digestOf(other))
	file := tarWith(t, map[string][]byte{"manifest.json": []byte(manifest), digestOf(cfg) + ".json": cfg, digestOf(other) + ".json": other, "l1/layer.tar": make([]byte, 8192)})
	got, err := InspectArchive(file, "qubesight/control-plane:2.0.1")
	if err != nil || got.ID != "sha256:"+digestOf(cfg) || got.Architecture != "amd64" {
		t.Fatalf("classic archive: %+v %v", got, err)
	}
	if got, err := InspectArchive(file, "qubesight/other:1"); err != nil || got.ID != "sha256:"+digestOf(other) || got.Architecture != "arm64" {
		t.Fatalf("the ref picks the entry: %+v %v", got, err)
	}
	if _, err := InspectArchive(file, "qubesight/missing:1"); err == nil {
		t.Fatal("an archive with several images and no match must be refused")
	}
}

func TestInspectArchive_OCILayoutThroughAnIndexUsesTheConfigDigestNotTheIndexDigest(t *testing.T) {
	cfg := []byte(`{"architecture":"amd64","os":"linux"}`)
	layer := []byte("layer")
	manifest := []byte(fmt.Sprintf(`{"schemaVersion":2,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:%s"},"layers":[{"digest":"sha256:%s"}]}`, digestOf(cfg), digestOf(layer)))
	attestation := []byte(`{"schemaVersion":2,"config":{"digest":"sha256:ffff"}}`)
	multi := []byte(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","platform":{"os":"unknown","architecture":"unknown"}},{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","platform":{"os":"linux","architecture":"amd64"}}]}`, digestOf(attestation), digestOf(manifest)))
	index := []byte(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"sha256:%s","annotations":{"io.containerd.image.name":"docker.io/qubesight/gateway:2.0.1"}}]}`, digestOf(multi)))
	file := tarWith(t, map[string][]byte{
		"index.json": index, "oci-layout": []byte(`{"imageLayoutVersion":"1.0.0"}`),
		"blobs/sha256/" + digestOf(multi): multi, "blobs/sha256/" + digestOf(manifest): manifest, "blobs/sha256/" + digestOf(attestation): attestation,
		"blobs/sha256/" + digestOf(cfg): cfg, "blobs/sha256/" + digestOf(layer): layer,
	})
	got, err := InspectArchive(file, "qubesight/gateway:2.0.1")
	if err != nil || got.ID != "sha256:"+digestOf(cfg) || got.Architecture != "amd64" {
		t.Fatalf("OCI archive must yield the config digest (what the target machine reports), not the index digest %s: %+v %v", digestOf(multi), got, err)
	}
	if got.ID == "sha256:"+digestOf(multi) {
		t.Fatal("the id of an image index is never the image id")
	}
}

func TestInspectArchive_RejectsFilesThatAreNotImageArchives(t *testing.T) {
	file := tarWith(t, map[string][]byte{"hello.txt": []byte("x")})
	if _, err := InspectArchive(file, "qubesight/x:1"); err == nil {
		t.Fatal("a tar without a manifest is not an image archive")
	}
	if _, err := InspectArchive(filepath.Join(t.TempDir(), "nope.tar"), "qubesight/x:1"); err == nil {
		t.Fatal("a missing file is an error")
	}
}

// A revoked key (embedded list or Revoke) is not trusted even if put in the trust directory, and its signature is rejected with ErrRevoked.
func TestRevokedKeysAreNeverTrusted(t *testing.T) {
	raw, _ := base64.StdEncoding.DecodeString("CbrcDbRkkrhMNGFU9ErPePqfZUjuvjOCOTZQE0M1ums=")
	ts := DefaultTrustStore()
	old := ts.Add("eski", ed25519.PublicKey(raw))
	if _, err := ts.Verify(old.ID, []byte("m"), make([]byte, ed25519.SignatureSize)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("eski gömülü anahtar reddedilmeli: %v", err)
	}
	for _, k := range ts.Keys() {
		if k.ID == old.ID {
			t.Fatal("eski anahtar güven deposuna girmemeli")
		}
	}

	pub, priv, _ := ed25519.GenerateKey(nil)
	ts.Add("operatör", pub)
	msg := []byte("manifest")
	if _, err := ts.Verify(KeyID(pub), msg, ed25519.Sign(priv, msg)); err != nil {
		t.Fatalf("operatör anahtarı geçerli olmalı: %v", err)
	}
	ts.Revoke(KeyID(pub), "test")
	ts.Add("operatör", pub)
	if _, err := ts.Verify(KeyID(pub), msg, ed25519.Sign(priv, msg)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("iptal edilen anahtar yeniden eklenince de reddedilmeli: %v", err)
	}
}

// A corrupt revocation record in the trust directory is not silently ignored (the operator wanted to revoke something).
func TestTrustDirWithAnInvalidRevocationRecordFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bozuk.revoke"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadTrustDir(NewTrustStore(), dir); err == nil {
		t.Fatal("geçersiz iptal kaydı hata vermeli")
	}
}
