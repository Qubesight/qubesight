// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func seedFiles(dir string) (crt, key string) {
	return filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestSeedIsGeneratedWrittenAndThenReused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	hosts := []string{"qs.example.test", "10.1.2.3"}
	a, err := LoadOrCreateSeed(dir, hosts, now0)
	if err != nil {
		t.Fatal(err)
	}
	if a.Source != SeedGenerated || !a.Persisted || a.Note != "" || !a.Info.SelfSigned {
		t.Fatalf("first call: %+v", a)
	}
	crt, key := seedFiles(dir)
	if runtime.GOOS != "windows" {
		if mode(t, crt) != 0o644 || mode(t, key) != 0o644 {
			t.Fatalf("the gateway reads both files as an unprivileged user: crt %o key %o", mode(t, crt), mode(t, key))
		}
		if mode(t, dir) != 0o755 {
			t.Fatalf("directory %o", mode(t, dir))
		}
	}
	for _, name := range hosts {
		if err := a.Certificate.Leaf.VerifyHostname(name); err != nil {
			t.Fatalf("%s must be covered: %v", name, err)
		}
	}
	b, err := LoadOrCreateSeed(dir, hosts, now0)
	if err != nil || b.Source != SeedReused || b.Info.Fingerprint != a.Info.Fingerprint {
		t.Fatalf("second call must reuse the certificate: %v %+v", err, b)
	}
	// a key another tool left with 0600 must stay readable for the gateway
	if runtime.GOOS != "windows" {
		if err := os.Chmod(key, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateSeed(dir, hosts, now0); err != nil || mode(t, key) != 0o644 {
			t.Fatalf("reuse must make our own key readable again: %v %o", err, mode(t, key))
		}
	}
}

func TestOurSeedIsReplacedWhenItNoLongerFits(t *testing.T) {
	dir := t.TempDir()
	hosts := []string{"qs.example.test"}
	a, _ := LoadOrCreateSeed(dir, hosts, now0)
	more, err := LoadOrCreateSeed(dir, append(hosts, "new.example.test"), now0)
	if err != nil || more.Source != SeedGenerated || more.Info.Fingerprint == a.Info.Fingerprint {
		t.Fatalf("a name the certificate does not cover forces a new one: %v %+v", err, more)
	}
	if err := more.Certificate.Leaf.VerifyHostname("new.example.test"); err != nil {
		t.Fatal(err)
	}
	later := now0.Add(SelfSignedValidity - time.Duration(ExpiringSoonDays-1)*24*time.Hour)
	renewed, err := LoadOrCreateSeed(dir, append(hosts, "new.example.test"), later)
	if err != nil || renewed.Source != SeedGenerated || renewed.Info.Fingerprint == more.Info.Fingerprint {
		t.Fatalf("with fewer than %d days left it is renewed: %v %+v", ExpiringSoonDays, err, renewed)
	}
	if again, _ := LoadOrCreateSeed(dir, append(hosts, "new.example.test"), later); again.Source != SeedReused {
		t.Fatalf("and then reused: %+v", again)
	}
}

func TestSomebodyElsesCertificateIsNeverOverwritten(t *testing.T) {
	p := newPKI(t, now0)
	l := p.issue(now0, leafOpts{dns: []string{"corp.example"}, ips: []string{"10.9.9.9"}})
	chain, keyPEM := certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key)
	dir := t.TempDir()
	crt, key := seedFiles(dir)
	if err := os.WriteFile(crt, chain, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := LoadOrCreateSeed(dir, []string{"qs.example.test"}, now0) // a name the customer's certificate does not cover
	if err != nil || r.Source != SeedExisting || !r.Persisted || r.Info.CommonName != "qubesight.test" {
		t.Fatalf("a usable customer certificate is used as it is: %v %+v", err, r)
	}
	gotCrt, _ := os.ReadFile(crt)
	gotKey, _ := os.ReadFile(key)
	if !bytes.Equal(gotCrt, chain) || !bytes.Equal(gotKey, keyPEM) {
		t.Fatal("the customer's files must be byte for byte unchanged")
	}
	if runtime.GOOS != "windows" && mode(t, key) != 0o600 {
		t.Fatalf("the customer's key permissions are theirs to decide: %o", mode(t, key))
	}
}

func TestUnusableOrIncompleteFilesAreLeftAloneAndATemporaryCertificateIsUsed(t *testing.T) {
	p := newPKI(t, now0)
	good := p.issue(now0, leafOpts{})
	expired := p.issue(now0, leafOpts{notBefore: now0.Add(-400 * 24 * time.Hour), notAfter: now0.Add(-time.Hour)})
	other := p.issue(now0, leafOpts{})
	cases := map[string]struct {
		setup func(dir string)
		note  string
	}{
		"expired customer certificate": {func(d string) {
			c, k := seedFiles(d)
			_ = os.WriteFile(c, certPEM(expired.der), 0o644)
			_ = os.WriteFile(k, keyPKCS8(t, expired.key), 0o600)
		}, "existing_unusable"},
		"key does not match": {func(d string) {
			c, k := seedFiles(d)
			_ = os.WriteFile(c, certPEM(good.der), 0o644)
			_ = os.WriteFile(k, keyPKCS8(t, other.key), 0o600)
		}, "existing_unusable"},
		"only a key": {func(d string) {
			_, k := seedFiles(d)
			_ = os.WriteFile(k, keyPKCS8(t, good.key), 0o600)
		}, "existing_incomplete"},
		"only a certificate": {func(d string) {
			c, _ := seedFiles(d)
			_ = os.WriteFile(c, certPEM(good.der), 0o644)
		}, "existing_incomplete"},
		"unreadable certificate": {func(d string) {
			c, k := seedFiles(d)
			_ = os.WriteFile(c, []byte("this is not a certificate"), 0o644)
			_ = os.WriteFile(k, keyPKCS8(t, good.key), 0o600)
		}, "existing_incomplete"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			c.setup(dir)
			before := map[string][]byte{}
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				before[e.Name()], _ = os.ReadFile(filepath.Join(dir, e.Name()))
			}
			r, err := LoadOrCreateSeed(dir, []string{"qs.example.test"}, now0)
			if err != nil {
				t.Fatal(err)
			}
			if r.Persisted || r.Note != c.note || r.Source != SeedGenerated || r.Certificate.Leaf == nil {
				t.Fatalf("%+v", r)
			}
			entries, _ = os.ReadDir(dir)
			if len(entries) != len(before) {
				t.Fatalf("no file may be added or removed: %d → %d", len(before), len(entries))
			}
			for name, data := range before {
				got, _ := os.ReadFile(filepath.Join(dir, name))
				if !bytes.Equal(got, data) {
					t.Fatalf("%s was modified", name)
				}
			}
		})
	}
}

func TestSeedStaysInMemoryWhenTheDirectoryCannotBeWritten(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a user that is subject to file permissions")
	}
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	r, err := LoadOrCreateSeed(filepath.Join(parent, "tls"), []string{"qs.example.test"}, now0)
	if err != nil || r.Persisted || r.Note != "not_writable" || r.Certificate.Leaf == nil {
		t.Fatalf("%v %+v", err, r)
	}
	if _, err := os.Stat(filepath.Join(parent, "tls")); !os.IsNotExist(err) {
		t.Fatalf("nothing must be left behind: %v", err)
	}
}

func TestLocalNames(t *testing.T) {
	names := LocalNames("Qs.Lab.Example", "10.0.0.9", "bad host!", "[2001:db8::5]")
	has := func(n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	for _, want := range []string{"localhost", "127.0.0.1", "::1", "qs.lab.example", "10.0.0.9", "2001:db8::5"} {
		if !has(want) {
			t.Errorf("%s missing from %v", want, names)
		}
	}
	if has("bad host!") || has("Qs.Lab.Example") {
		t.Errorf("invalid or non-normalised entries: %v", names)
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] || strings.HasPrefix(n, "fe80:") {
			t.Errorf("duplicate or link-local entry %q in %v", n, names)
		}
		seen[n] = true
	}
	if len(names) > maxSANs {
		t.Errorf("%d names", len(names))
	}
	// the result is always acceptable to the generator
	if _, _, err := GenerateSelfSigned(names, now0); err != nil {
		t.Fatal(err)
	}
}
