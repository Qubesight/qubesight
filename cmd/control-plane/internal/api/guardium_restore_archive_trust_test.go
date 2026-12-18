// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- Archive authenticity: only data really decrypted with the shared secret is restored (security scan finding vuln-0001) ---

func trustTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

// trustGPG runs gpg in its own throwaway home (never the product's) and returns its output.
func trustGPG(t *testing.T, home string, in []byte, args ...string) []byte {
	t.Helper()
	all := append([]string{"--homedir", home, "--batch", "--yes", "--pinentry-mode", "loopback", "--s2k-count", "1024"}, args...)
	cmd := exec.Command("gpg", all...)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("gpg %v: %v: %s", args, err, stderr.String())
	}
	return out
}

// firstOpenPGPPacket returns the first packet (header + body) of a binary OpenPGP message with a definite length.
func firstOpenPGPPacket(t *testing.T, msg []byte) []byte {
	t.Helper()
	b := msg[0]
	if b&0x40 != 0 {
		if msg[1] >= 192 {
			t.Skip("unexpected packet length encoding")
		}
		return msg[:2+int(msg[1])]
	}
	hl := map[byte]int{0: 2, 1: 3, 2: 5}[b&3]
	if hl == 0 {
		t.Skip("indeterminate old-format length")
	}
	n := 0
	for _, c := range msg[1:hl] {
		n = n<<8 | int(c)
	}
	return msg[:hl+n]
}

func TestRestoreRefusesArchivesNotDecryptedWithTheSharedSecret(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg is not installed")
	}
	t.Setenv("QUBESIGHT_ALLOW_UNENCRYPTED_ARCHIVES", "")
	home, err := os.MkdirTemp("/tmp", "qs-gpg-trust-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	if conf, err := exec.LookPath("gpgconf"); err == nil {
		defer exec.Command(conf, "--homedir", home, "--kill", "gpg-agent").Run()
	}
	const secret = "operator-shared-secret"
	payload := trustTarGz(t, map[string]string{"GDM_SESSION.ibd": "TABLESPACE", "tmp_db_schema.sql": "-- schema"})
	encrypted := trustGPG(t, home, payload, "--passphrase", secret, "--symmetric", "--cipher-algo", "AES256")
	literal := trustGPG(t, home, payload, "--store")
	skeskThenLiteral := append(append([]byte{}, firstOpenPGPPacket(t, encrypted)...), literal...)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Real Guardium archives are ASCII-armored (lab witness, 2026-12-12: all 419 start with the armor header).
	armored := trustGPG(t, home, payload, "--passphrase", secret, "--armor", "--symmetric", "--cipher-algo", "AES256")
	armoredLiteral := trustGPG(t, home, payload, "--armor", "--store")

	// The real archives still restore, binary and armored.
	for name, good := range map[string][]byte{"binary": encrypted, "armored": armored} {
		wd := t.TempDir()
		if err := decryptAndExtract(ctx, bytes.NewReader(good), secret, wd, nil, nil); err != nil {
			t.Fatalf("%s archive encrypted with the shared secret refused: %v", name, err)
		}
		if got, _ := os.ReadFile(filepath.Join(wd, "GDM_SESSION.ibd")); string(got) != "TABLESPACE" {
			t.Fatalf("%s: extracted tablespace = %q", name, got)
		}
	}

	for name, forged := range map[string][]byte{
		"bare literal packet (gpg --store)":              literal,
		"armored literal packet (gpg --armor --store)":   armoredLiteral,
		"symmetric key packet followed by plain literal": skeskThenLiteral,
	} {
		wd := t.TempDir()
		err := decryptAndExtract(ctx, bytes.NewReader(forged), secret, wd, nil, nil)
		if !errors.Is(err, errArchiveNotEncrypted) {
			t.Errorf("%s: want errArchiveNotEncrypted, got %v", name, err)
		}
		if _, statErr := os.Stat(filepath.Join(wd, "GDM_SESSION.ibd")); statErr == nil {
			t.Errorf("%s: forged tablespace left in the work dir", name)
		}
	}
}

func TestOpenPGPFirstPacketTag(t *testing.T) {
	for _, c := range []struct {
		in   []byte
		want int
	}{
		{[]byte{0x8c, 0x0d}, 3},  // old format, symmetric-key encrypted session key
		{[]byte{0xc3, 0x0d}, 3},  // new format, same packet
		{[]byte{0xa3, 0x01}, 8},  // old format compressed data (gpg --store output starts like this)
		{[]byte{0xcb, 0x10}, 11}, // new format literal data
		{[]byte{0x1f, 0x8b}, -1}, // gzip
		{nil, -1},
	} {
		if got := openPGPFirstPacketTag(c.in); got != c.want {
			t.Errorf("% x: tag %d, want %d", c.in, got, c.want)
		}
	}
	// The start of a real lab archive (armor header and the first body line; ciphertext, no secret in it).
	real := "-----BEGIN PGP MESSAGE-----\nVersion: GnuPG v2.0.22 (GNU/Linux)\n\njA0ECQMCjhsMa5otaLTO0v8ABG4tAQON7yFkjz0YhI4GsgoOMlaarZdS\n"
	if err := requireSymmetricEncryptedStart([]byte(real)); err != nil {
		t.Errorf("real armored Guardium archive start refused: %v", err)
	}
	if err := requireSymmetricEncryptedStart([]byte(strings.ReplaceAll(real, "\n", "\r\n"))); err != nil {
		t.Errorf("CRLF armored archive start refused: %v", err)
	}
	if err := requireSymmetricEncryptedStart([]byte("-----BEGIN PGP MESSAGE-----\n\nowF")); err == nil {
		t.Error("armored literal/compressed start accepted")
	}
}

// --- MyISAM partition member names are table names in SQL (security scan finding vuln-0002) ---

type trustRecorder struct {
	mu    sync.Mutex
	stmts []string
}

func (r *trustRecorder) add(q string) { r.mu.Lock(); r.stmts = append(r.stmts, q); r.mu.Unlock() }

type trustDriver struct{ rec *trustRecorder }
type trustConn struct{ rec *trustRecorder }
type trustRows struct{}

func (d trustDriver) Open(string) (driver.Conn, error) { return trustConn(d), nil }
func (c trustConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare not supported")
}
func (c trustConn) Close() error              { return nil }
func (c trustConn) Begin() (driver.Tx, error) { return nil, errors.New("tx not supported") }
func (c trustConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.rec.add(q)
	return driver.RowsAffected(0), nil
}
func (c trustConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.rec.add(q)
	return trustRows{}, nil
}
func (trustRows) Columns() []string         { return []string{"a", "b", "c", "d"} }
func (trustRows) Close() error              { return nil }
func (trustRows) Next([]driver.Value) error { return io.EOF }

var trustDriverOnce sync.Once
var trustRec = &trustRecorder{}

func TestRestoreSkipsCraftedMyISAMMemberNames(t *testing.T) {
	trustDriverOnce.Do(func() { sql.Register("qs-trust-recorder", trustDriver{rec: trustRec}) })
	trustRec.mu.Lock()
	trustRec.stmts = nil
	trustRec.mu.Unlock()
	db, err := sql.Open("qs-trust-recorder", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t.Setenv("RESTORE_MYSQL_DATADIR", t.TempDir())

	workDir := t.TempDir()
	for _, name := range []string{
		"GDM_SESSION_1.MYD", // a real member: still imported
		"GDM_SESSION_2,mysql.db.MYD",
		"GDM_SESSION_1 SELECT * FROM mysql.user #.MYD",
		"GDM_SESSION_3`x.MYD",
	} {
		if err := os.WriteFile(filepath.Join(workDir, name), []byte("rows"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = importTablespaces(context.Background(), db, workDir)

	trustRec.mu.Lock()
	defer trustRec.mu.Unlock()
	sawReal := false
	for _, q := range trustRec.stmts {
		if strings.Contains(q, "mysql.") || strings.Contains(q, "SELECT * FROM mysql") || strings.Contains(q, "`x") || strings.Contains(q, "#") {
			t.Errorf("archive file name reached SQL: %s", q)
		}
		if q == "CREATE TABLE AGG_TMP.GDM_SESSION_1 LIKE AGG_TMP.GDM_SESSION" {
			sawReal = true
		}
	}
	if !sawReal {
		t.Errorf("the real member GDM_SESSION_1 was not imported; statements: %q", trustRec.stmts)
	}
}

// The secret probe (testFileDecryption) feeds gpg only the first 64 KiB of an archive. Real archives are larger: gpg prints
// BEGIN_DECRYPTION, PLAINTEXT and then DECRYPTION_FAILED (the end of the message is missing), which must not turn the right secret
// into "Invalid shared secret" (lab round 13, finding R13-2). Forged data must still be refused.
func TestSecretProbeAcceptsLargeArchivesAndStillRefusesForgeries(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg is not installed")
	}
	t.Setenv("QUBESIGHT_ALLOW_UNENCRYPTED_ARCHIVES", "")
	home, err := os.MkdirTemp("/tmp", "qs-gpg-probe-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	if conf, err := exec.LookPath("gpgconf"); err == nil {
		defer exec.Command(conf, "--homedir", home, "--kill", "gpg-agent").Run()
	}
	const secret = "operator-shared-secret"
	random := func(n int) string {
		b := make([]byte, n)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	smallPayload := trustTarGz(t, map[string]string{"GDM_SESSION.ibd": "TABLESPACE"})
	largePayload := trustTarGz(t, map[string]string{"GDM_SESSION.ibd": random(1500 * 1024)}) // incompressible: > 1 MiB encrypted

	dir := t.TempDir()
	put := func(name string, b []byte) string {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	// Encrypted from a file, like the real archives: gpg then writes definite-length packets. (Data piped into gpg is written in
	// partial-length chunks, and whether gpg prints any plaintext from a 64 KiB prefix of such data depends on where the cut falls.)
	enc := func(payload []byte, armor bool) []byte {
		src := filepath.Join(t.TempDir(), "payload.tar.gz")
		if err := os.WriteFile(src, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"--passphrase", secret, "--symmetric", "--cipher-algo", "AES256"}
		if armor {
			args = append(args, "--armor")
		}
		return trustGPG(t, home, nil, append(args, "--output", "-", src)...)
	}
	largeBin, largeAsc := enc(largePayload, false), enc(largePayload, true)
	literal := trustGPG(t, home, largePayload, "--store")
	skeskThenLiteral := append(append([]byte{}, firstOpenPGPPacket(t, largeBin)...), literal...)

	gm := &GuardiumManager{}
	conn := &archiveConnection{env: &GuardiumRestoreEnvFull{GuardiumRestoreEnv: GuardiumRestoreEnv{SourceType: ArchiveSourceLocal}}}
	gpgPath, _ := exec.LookPath("gpg")
	probe := func(name string, secrets ...string) (int, error) {
		return gm.testFileDecryption(context.Background(), conn, gpgPath, GuardiumRestoreFile{FileName: name, FilePath: dir}, secrets)
	}

	if len(largeBin) < 1<<20 || len(largeAsc) < 1<<20 {
		t.Fatalf("test archives must be larger than 1 MiB, got %d / %d", len(largeBin), len(largeAsc))
	}
	for name, b := range map[string][]byte{
		"small-binary": enc(smallPayload, false), "small-armored": enc(smallPayload, true),
		"large-binary": largeBin, "large-armored": largeAsc,
	} {
		f := put(name+".enc", b)
		if idx, err := probe(f, "wrong-secret", secret); err != nil || idx != 1 {
			t.Errorf("%s: right secret (2nd of 2): index %d, error %v", name, idx, err)
		}
		if idx, err := probe(f, "wrong-secret", "another-wrong"); err == nil || idx != -1 {
			t.Errorf("%s: wrong secrets accepted: index %d", name, idx)
		}
	}
	for name, b := range map[string][]byte{
		"literal":            literal,
		"armored-literal":    trustGPG(t, home, largePayload, "--armor", "--store"),
		"skesk-then-literal": skeskThenLiteral,
	} {
		f := put(name+".enc", b)
		if idx, err := probe(f, secret); !errors.Is(err, errArchiveNotEncrypted) || idx != -1 {
			t.Errorf("%s: want errArchiveNotEncrypted, got index %d, error %v", name, idx, err)
		}
	}
}
