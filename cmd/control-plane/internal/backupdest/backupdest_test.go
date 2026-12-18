// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package backupdest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/backupdest/sftptest"
	"github.com/qubesight/control-plane/internal/coldtier"
)

func testSFTPServer(t *testing.T) (host string, port int, fingerprint string, root string) {
	srv := sftptest.Start(t, "yedek", "dogru-parola")
	return srv.Host, srv.Port, srv.Fingerprint, t.TempDir()
}

func TestSFTPDestinationPinsHostKeyAndRoundTrips(t *testing.T) {
	host, port, fp, root := testSFTPServer(t)
	ctx := context.Background()
	dir := filepath.Join(root, "qs", "yedek")
	cfg := SFTPConfig{Host: host, Port: port, User: "yedek", Password: "dogru-parola", Path: dir}

	// No connection is made until the key is approved; the server's fingerprint is returned so it can be shown to the administrator.
	_, err := DialSFTP(ctx, cfg)
	var hk *HostKeyError
	if !errors.As(err, &hk) || hk.Fingerprint != fp || hk.Expected != "" {
		t.Fatalf("onaysız anahtar reddedilmeli ve parmak izi dönmeli: %v", err)
	}
	cfg.HostKey = "SHA256:baskasininanahtari"
	if _, err := DialSFTP(ctx, cfg); !errors.As(err, &hk) || hk.Expected == "" {
		t.Fatalf("farklı anahtar reddedilmeli: %v", err)
	}
	cfg.HostKey = fp
	bad := cfg
	bad.Password = "yanlis"
	if _, err := DialSFTP(ctx, bad); err == nil || errors.As(err, &hk) {
		t.Fatalf("yanlış parola reddedilmeli: %v", err)
	}

	d, err := DialSFTP(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	body := bytes.Repeat([]byte("qsb"), 100000)
	if err := d.Put(ctx, "postgres/qs-1.qsb", bytes.NewReader(body), int64(len(body)), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := d.Put(ctx, "keys/abcd1234.json", strings.NewReader(`{}`), 2, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// Partial write: if the size does not match, the file does not appear under its final name.
	if err := d.Put(ctx, "postgres/qs-2.qsb", strings.NewReader("kısa"), 999, time.Time{}); err == nil {
		t.Fatal("eksik yazım hata vermeli")
	}
	objs, err := d.List(ctx, "postgres/")
	if err != nil || len(objs) != 1 || objs[0].Key != "postgres/qs-1.qsb" || objs[0].Size != int64(len(body)) {
		t.Fatalf("liste: %+v %v", objs, err)
	}
	rc, err := d.Get(ctx, "postgres/qs-1.qsb")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, body) {
		t.Fatal("içerik aynen okunmalı")
	}
	st, err := os.Stat(filepath.Join(dir, "postgres", "qs-1.qsb"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("dosya yalnız sahibine açık olmalı: %v %v", st, err)
	}
	if _, err := d.Get(ctx, "postgres/yok.qsb"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("olmayan dosya: %v", err)
	}
	for _, k := range []string{"../disari", "/etc/passwd", "a/../../b", `a\b`} {
		if err := d.Put(ctx, k, strings.NewReader("x"), 1, time.Time{}); err == nil {
			t.Fatalf("kaçış yolu reddedilmeli: %q", k)
		}
	}
	if err := d.Delete(ctx, "postgres/qs-1.qsb"); err != nil {
		t.Fatal(err)
	}
	if objs, _ := d.List(ctx, "postgres/"); len(objs) != 0 {
		t.Fatalf("silinmeli: %+v", objs)
	}
	if !strings.Contains(d.Describe(), "yedek@127.0.0.1:"+strconv.Itoa(port)) || strings.Contains(d.Describe(), "dogru-parola") {
		t.Fatalf("açıklama sır içermemeli: %s", d.Describe())
	}
}

// An SFTP file is opened with random access: the size comes from the server, ranges (including concurrent ones) are read correctly, and a missing file gives ErrNotFound.
func TestSFTPOpenRangeReadsArbitraryRanges(t *testing.T) {
	host, port, fp, root := testSFTPServer(t)
	ctx := context.Background()
	d, err := DialSFTP(ctx, SFTPConfig{Host: host, Port: port, User: "yedek", Password: "dogru-parola", Path: filepath.Join(root, "qs"), HostKey: fp})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	body := make([]byte, 3<<20)
	for i := range body {
		body[i] = byte(i*7 + i/1000)
	}
	if err := d.Put(ctx, "logs/d=20261001/ch-1.parquet.qsb", bytes.NewReader(body), int64(len(body)), time.Time{}); err != nil {
		t.Fatal(err)
	}
	ro, ok := d.(RangeOpener)
	if !ok {
		t.Fatal("SFTP hedefi rastgele erişimi desteklemeli")
	}
	f, err := ro.OpenRange(ctx, "logs/d=20261001/ch-1.parquet.qsb")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Size() != int64(len(body)) {
		t.Fatalf("boyut %d, beklenen %d", f.Size(), len(body))
	}
	errs := make(chan string, 8)
	for g := 0; g < 8; g++ {
		go func(g int) {
			off := int64(g) * 377777
			p := make([]byte, 200000)
			n, err := f.ReadAt(p, off)
			if err != nil || n != len(p) || !bytes.Equal(p, body[off:off+int64(len(p))]) {
				errs <- "[" + strconv.FormatInt(off, 10) + "): " + strconv.Itoa(n)
				return
			}
			errs <- ""
		}(g)
	}
	for g := 0; g < 8; g++ {
		if e := <-errs; e != "" {
			t.Fatalf("eşzamanlı aralık yanlış okundu: %s", e)
		}
	}
	if _, err := ro.OpenRange(ctx, "logs/yok.qsb"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("olmayan dosya: %v", err)
	}
	if _, err := ro.OpenRange(ctx, "../disari"); err == nil {
		t.Fatal("kaçış yolu reddedilmeli")
	}
}

func TestSFTPConfigValidate(t *testing.T) {
	ok := SFTPConfig{Host: "10.0.0.5", Port: 22, User: "u", Password: "p", Path: "/srv/yedek"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []SFTPConfig{
		{Host: "", Port: 22, User: "u", Password: "p", Path: "/srv"},
		{Host: "h", Port: 0, User: "u", Password: "p", Path: "/srv"},
		{Host: "h", Port: 22, User: "", Password: "p", Path: "/srv"},
		{Host: "h", Port: 22, User: "u", Path: "/srv"},
		{Host: "h", Port: 22, User: "u", Password: "p", Path: "goreli"},
		{Host: "h", Port: 22, User: "u", Password: "p", Path: "/srv/../etc"},
		{Host: "h", Port: 22, User: "u", Password: "p", Path: "/"},
	} {
		if bad.Validate() == nil {
			t.Fatalf("reddedilmeli: %+v", bad)
		}
	}
}

// Locked store: the backup cannot be deleted during the lock period; list/read work under the prefix (real MinIO with Object Lock support).
func TestMinIODestinationLocksBackups(t *testing.T) {
	ep := os.Getenv("QUBESIGHT_TEST_WORM_S3_ENDPOINT")
	if ep == "" {
		t.Skip("QUBESIGHT_TEST_WORM_S3_ENDPOINT yok (Object Lock destekli MinIO gerekli)")
	}
	ctx := context.Background()
	ak, sk := os.Getenv("QUBESIGHT_TEST_WORM_S3_ACCESS_KEY"), os.Getenv("QUBESIGHT_TEST_WORM_S3_SECRET_KEY")
	bucket := "qs-bkptest-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	store, err := coldtier.Open(coldtier.Config{Mode: coldtier.ModeExternal, Endpoint: ep, Bucket: bucket, AccessKey: ak, SecretKey: sk, LockDaysForTest: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := OpenMinIO(MinIOConfig{Endpoint: ep, Bucket: bucket, AccessKey: ak, SecretKey: sk})
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(26 * time.Hour)
	if err := d.Put(ctx, "postgres/qs-1.qsb", strings.NewReader("sifreli-yedek"), 13, until); err != nil {
		t.Fatal(err)
	}
	mode, ru, err := store.Retention(ctx, BackupPrefix+"postgres/qs-1.qsb")
	if err != nil || mode != "COMPLIANCE" || ru.Before(until) {
		t.Fatalf("yedek COMPLIANCE kilitli olmalı: %s %v %v", mode, ru, err)
	}
	if err := d.Delete(ctx, "postgres/qs-1.qsb"); !errors.Is(err, ErrLocked) {
		t.Fatalf("kilitli yedek silinememeli: %v", err)
	}
	objs, err := d.List(ctx, "postgres/")
	if err != nil || len(objs) != 1 || objs[0].Key != "postgres/qs-1.qsb" {
		t.Fatalf("liste: %+v %v", objs, err)
	}
	rc, err := d.Get(ctx, "postgres/qs-1.qsb")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "sifreli-yedek" {
		t.Fatalf("içerik: %q", b)
	}
	if _, err := d.Get(ctx, "postgres/yok.qsb"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("olmayan dosya: %v", err)
	}
}

// Real OpenSSH servers offer an ED25519 + ECDSA + RSA key; the Go client asks for ECDSA by default. The wizard and the docs have the ED25519
// fingerprint approved: the connection must succeed whichever key type the approved key is (2.0.107 cloud test: "host key changed", ECDSA presented).
func TestSFTPAcceptsConfirmedKeyOfAnyTypeOnMultiKeyServer(t *testing.T) {
	srv := sftptest.StartMultiKey(t, "yedek", "dogru-parola")
	ctx := context.Background()
	base := SFTPConfig{Host: srv.Host, Port: srv.Port, User: "yedek", Password: "dogru-parola", Path: filepath.Join(t.TempDir(), "qs")}
	for _, typ := range []string{"ed25519", "ecdsa", "rsa"} {
		cfg := base
		cfg.HostKey = srv.Fingerprints[typ]
		d, err := DialSFTP(ctx, cfg)
		if err != nil {
			t.Fatalf("%s parmak izi onaylıyken bağlanmalı: %v", typ, err)
		}
		d.Close()
	}
	// Unapproved: the fingerprint shown must be ED25519 (what the wizard writes with "Read from the server" and what the docs have the user compare).
	var hk *HostKeyError
	if _, err := DialSFTP(ctx, base); !errors.As(err, &hk) || hk.Fingerprint != srv.Fingerprints["ed25519"] {
		t.Fatalf("onaysız bağlantı ED25519 parmak izini göstermeli: %v", err)
	}
	// A different key: rejected, with the expected and presented (ED25519) fingerprints reported; if the password is wrong, an authentication error is returned after the key is accepted.
	bad := base
	bad.HostKey = "SHA256:baskasininanahtari"
	if _, err := DialSFTP(ctx, bad); !errors.As(err, &hk) || hk.Expected != bad.HostKey || hk.Fingerprint != srv.Fingerprints["ed25519"] {
		t.Fatalf("farklı anahtar reddedilmeli: %v", err)
	}
	wrong := base
	wrong.HostKey = srv.Fingerprints["ecdsa"]
	wrong.Password = "yanlis"
	if _, err := DialSFTP(ctx, wrong); err == nil || errors.As(err, &hk) {
		t.Fatalf("yanlış parola kimlik hatası olmalı: %v", err)
	}
}
