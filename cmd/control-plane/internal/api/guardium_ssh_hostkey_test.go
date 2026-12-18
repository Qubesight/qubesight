// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
	"golang.org/x/crypto/ssh"
)

// memSSHPins is an in-memory pinning store for tests.
type memSSHPins struct {
	mu      sync.Mutex
	m       map[string]sshHostKeyPin
	failGet error
}

func newMemSSHPins() *memSSHPins { return &memSSHPins{m: map[string]sshHostKeyPin{}} }

func (s *memSSHPins) lookup(_ context.Context, purpose, address string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failGet != nil {
		return "", s.failGet
	}
	return s.m[purpose+"|"+address].Fingerprint, nil
}

func (s *memSSHPins) pin(_ context.Context, p sshHostKeyPin, replace bool) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := p.Purpose + "|" + p.Address
	if cur, ok := s.m[k]; ok && !replace {
		return cur.Fingerprint, false, nil
	}
	s.m[k] = p
	return p.Fingerprint, true, nil
}

func (s *memSSHPins) get(purpose, address string) sshHostKeyPin {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[purpose+"|"+address]
}

// testSSHServer: an in-process SSH server that records password and keyboard-interactive logins (like the server of an intervening attacker).
type testSSHServer struct {
	host, fp  string
	port      int
	passwords atomic.Int32 // gelen parola denemesi
	mu        sync.Mutex
	kiAnswers []string // answers received to keyboard-interactive questions
}

func startTestSSHServer(t *testing.T, password string, kiQuestion string) *testSSHServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	hk, _ := ssh.NewSignerFromKey(priv)
	s := &testSSHServer{fp: ssh.FingerprintSHA256(hk.PublicKey())}
	cfg := &ssh.ServerConfig{}
	if kiQuestion == "" {
		cfg.PasswordCallback = func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			s.passwords.Add(1)
			if string(p) == password {
				return nil, nil
			}
			return nil, errors.New("bad password")
		}
	} else {
		cfg.KeyboardInteractiveCallback = func(_ ssh.ConnMetadata, ch ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := ch("", "", []string{kiQuestion}, []bool{false})
			if err != nil {
				return nil, err
			}
			s.mu.Lock()
			s.kiAnswers = append(s.kiAnswers, ans...)
			s.mu.Unlock()
			if len(ans) == 1 && ans[0] == password {
				return nil, nil
			}
			return nil, errors.New("bad answer")
		}
	}
	cfg.AddHostKey(hk)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s.host = "127.0.0.1"
	s.port = ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					nc.Close()
					return
				}
				defer sc.Close()
				go ssh.DiscardRequests(reqs)
				for nch := range chans {
					_ = nch.Reject(ssh.Prohibited, "test")
				}
			}()
		}
	}()
	return s
}

func (s *testSSHServer) address() string { return sshPinAddress(s.host, s.port) }

func (s *testSSHServer) answers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.kiAnswers...)
}

func newPinnedTestManager() (*GuardiumManager, *memSSHPins, *[]AuditEvent) {
	pins := newMemSSHPins()
	gm := &GuardiumManager{sshPins: pins}
	var mu sync.Mutex
	events := &[]AuditEvent{}
	gm.SetAuditSink(func(ev AuditEvent) {
		mu.Lock()
		*events = append(*events, ev)
		mu.Unlock()
	})
	return gm, pins, events
}

// SEC-02 #8: in the administrator's on-screen connection no password is sent to an unconfirmed key; the presented fingerprint is returned.
func TestGuardiumSSHUnknownHostKeyInteractiveSendsNoPassword(t *testing.T) {
	srv := startTestSSHServer(t, "root-secret", "")
	gm, pins, _ := newPinnedTestManager()
	client, err := gm.dialGuardiumSSH(context.Background(), sshTrust{Purpose: sshPurposeArchive, Interactive: true, Actor: "admin"}, srv.host, srv.port, "root", "root-secret")
	if client != nil {
		client.Close()
	}
	hk, ok := asSSHHostKeyError(err)
	if !ok || hk.Expected != "" || hk.Fingerprint != srv.fp || hk.Address != srv.address() {
		t.Fatalf("onaylanmamış anahtar host_key_unknown ile geri çevrilmeli: %v", err)
	}
	if n := srv.passwords.Load(); n != 0 {
		t.Fatalf("onaylanmamış sunucuya parola gönderildi (%d deneme)", n)
	}
	if p := pins.get(sshPurposeArchive, srv.address()); p.Fingerprint != "" {
		t.Fatalf("onaysız anahtar sabitlenmemeli: %+v", p)
	}
	// The "confirmation" of a different fingerprint does not make this server accepted.
	_, err = gm.dialGuardiumSSH(context.Background(), sshTrust{Purpose: sshPurposeArchive, Interactive: true, Confirmed: "SHA256:baskasi"}, srv.host, srv.port, "root", "root-secret")
	if _, ok := asSSHHostKeyError(err); !ok || srv.passwords.Load() != 0 {
		t.Fatalf("yanlış parmak izi onayı geçmemeli: %v", err)
	}
}

// When the administrator confirms the presented fingerprint, it connects, the key is pinned and written to the audit.
func TestGuardiumSSHConfirmedFingerprintIsPinnedAndAudited(t *testing.T) {
	srv := startTestSSHServer(t, "cli-secret", "")
	gm, pins, events := newPinnedTestManager()
	client, err := gm.dialGuardiumSSH(context.Background(), sshTrust{Purpose: sshPurposeCLI, Interactive: true, Confirmed: srv.fp, Actor: "admin"}, srv.host, srv.port, "cli", "cli-secret")
	if err != nil {
		t.Fatalf("onaylanan anahtarla bağlanılmalı: %v", err)
	}
	client.Close()
	p := pins.get(sshPurposeCLI, srv.address())
	if p.Fingerprint != srv.fp || p.Source != sshPinConfirmed || p.PinnedBy != "admin" || p.KeyType != ssh.KeyAlgoED25519 {
		t.Fatalf("onaylanan anahtar sabitlenmeli: %+v", p)
	}
	if len(*events) != 1 || (*events)[0].Action != "guardium_ssh_host_key_pinned" || (*events)[0].Actor != "admin" {
		t.Fatalf("sabitleme denetime yazılmalı: %+v", *events)
	}
	// The next connection passes even without confirmation (pinned key).
	client, err = gm.dialGuardiumSSH(context.Background(), sshTrust{Purpose: sshPurposeCLI, Interactive: true}, srv.host, srv.port, "cli", "cli-secret")
	if err != nil {
		t.Fatalf("sabitlenen anahtarla bağlanılmalı: %v", err)
	}
	client.Close()
	// The purposes are separate: the CLI confirmation does not make the same address trusted for the archive.
	if _, err := gm.dialGuardiumSSH(context.Background(), sshTrust{Purpose: sshPurposeArchive, Interactive: true}, srv.host, srv.port, "cli", "cli-secret"); err == nil {
		t.Fatal("başka amaçla sabitlenen anahtar bu amaç için onay sayılmamalı")
	}
}

// Background job (scheduled restore, health CLI): if there is no record the first key is pinned (environments from before the upgrade continue
// uninterrupted); no password is sent to a server that presents a key different from the pinned one (an intervening attacker).
func TestGuardiumSSHBackgroundPinsFirstUseThenRefusesChangedKey(t *testing.T) {
	srv := startTestSSHServer(t, "root-secret", "")
	gm, pins, events := newPinnedTestManager()
	client, err := gm.dialGuardiumSSH(context.Background(), backgroundSSHTrust(sshPurposeArchive), srv.host, srv.port, "root", "root-secret")
	if err != nil {
		t.Fatalf("kayıt yokken arka plan işi bağlanmalı (ilk kullanımda sabitleme): %v", err)
	}
	client.Close()
	if p := pins.get(sshPurposeArchive, srv.address()); p.Fingerprint != srv.fp || p.Source != sshPinFirstUse {
		t.Fatalf("ilk anahtar sabitlenmeli: %+v", p)
	}
	if len(*events) != 1 || (*events)[0].Action != "guardium_ssh_host_key_pinned" || (*events)[0].Actor != "system" {
		t.Fatalf("ilk kullanımda sabitleme denetime yazılmalı: %+v", *events)
	}

	// Another key on the same address: we replace the pinned record and bring the attacker's server to life.
	before := srv.passwords.Load()
	pins.m[sshPurposeArchive+"|"+srv.address()] = sshHostKeyPin{Purpose: sshPurposeArchive, Address: srv.address(), Fingerprint: "SHA256:gercek-arsiv-sunucusu"}
	_, err = gm.dialGuardiumSSH(context.Background(), backgroundSSHTrust(sshPurposeArchive), srv.host, srv.port, "root", "root-secret")
	hk, ok := asSSHHostKeyError(err)
	if !ok || hk.Expected != "SHA256:gercek-arsiv-sunucusu" || hk.Fingerprint != srv.fp {
		t.Fatalf("değişen anahtar host_key_changed ile geri çevrilmeli: %v", err)
	}
	if srv.passwords.Load() != before {
		t.Fatal("değişen anahtarlı sunucuya parola gönderildi")
	}
	if p := pins.get(sshPurposeArchive, srv.address()); p.Fingerprint != "SHA256:gercek-arsiv-sunucusu" {
		t.Fatalf("arka plan işi sabitlenen anahtarı değiştirmemeli: %+v", p)
	}
	last := (*events)[len(*events)-1]
	if last.Action != "guardium_ssh_host_key_mismatch" || last.Outcome != "failure" {
		t.Fatalf("uyuşmazlık denetime yazılmalı: %+v", last)
	}
	if !strings.Contains(err.Error(), "parola gönderilmedi") {
		t.Fatalf("hata metni açıklayıcı olmalı: %v", err)
	}
}

// If the store cannot be read, no connection is made (it fails closed instead of staying open).
func TestGuardiumSSHPinStoreErrorFailsClosed(t *testing.T) {
	srv := startTestSSHServer(t, "root-secret", "")
	gm, pins, _ := newPinnedTestManager()
	pins.failGet = errors.New("pg down")
	if _, err := gm.dialGuardiumSSH(context.Background(), backgroundSSHTrust(sshPurposeArchive), srv.host, srv.port, "root", "root-secret"); err == nil {
		t.Fatal("sabitleme deposu okunamazken bağlanılmamalı")
	}
	if srv.passwords.Load() != 0 {
		t.Fatal("depo okunamazken parola gönderildi")
	}
	// It also fails closed when PostgreSQL is not attached (no store seam).
	if _, err := (&GuardiumManager{}).dialGuardiumSSH(context.Background(), backgroundSSHTrust(sshPurposeCLI), srv.host, srv.port, "cli", "x"); err == nil {
		t.Fatal("PostgreSQL yokken bağlanılmamalı")
	}
}

// In keyboard-interactive login only the password question is answered with the password; no password is written to another question (OTP, free text).
func TestGuardiumSSHKeyboardInteractiveAnswersOnlyPasswordPrompts(t *testing.T) {
	for _, tc := range []struct {
		question string
		wantOK   bool
	}{
		{"Verification code: ", false},
		{"Please type anything: ", false},
		{"Password: ", true},
		{"cli@guardium's password: ", true},
		{"Parola: ", true},
	} {
		srv := startTestSSHServer(t, "cli-secret", tc.question)
		gm, _, _ := newPinnedTestManager()
		client, err := gm.dialGuardiumSSH(context.Background(), sshTrust{Purpose: sshPurposeCLI, Interactive: true, Confirmed: srv.fp}, srv.host, srv.port, "cli", "cli-secret")
		if client != nil {
			client.Close()
		}
		for _, a := range srv.answers() {
			if a == "cli-secret" && !tc.wantOK {
				t.Fatalf("%q sorusuna parola yazıldı", tc.question)
			}
		}
		if tc.wantOK && err != nil {
			t.Fatalf("%q parola sorusu yanıtlanmalı: %v", tc.question, err)
		}
		if !tc.wantOK && err == nil {
			t.Fatalf("%q sorusuyla giriş tamamlanmamalı", tc.question)
		}
	}
	// A question with echo (showing what is typed) does not count as a password question.
	if _, err := passwordKeyboardInteractive("x")("", "", []string{"Password: "}, []bool{true}); err == nil {
		t.Fatal("ekolu soru yanıtlanmamalı")
	}
	// A round with no question (information only) passes with an empty answer.
	if a, err := passwordKeyboardInteractive("x")("", "bilgi", nil, nil); err != nil || len(a) != 0 {
		t.Fatalf("sorusuz tur geçmeli: %v %v", a, err)
	}
}

// Archive connection test: 409 and the fingerprint on an unconfirmed key; when repeated with the fingerprint confirmation the key is pinned.
func TestRestoreTestHandlerAsksForHostKeyConfirmation(t *testing.T) {
	srv := startTestSSHServer(t, "root-secret", "")
	gm, pins, _ := newPinnedTestManager()
	post := func(extra string) *httptest.ResponseRecorder {
		body := `{"source_type":"ssh","archive_host":"` + srv.host + `","archive_port":` + strconv.Itoa(srv.port) + `,"ssh_user":"root","ssh_password":"root-secret","archive_path":"/arsiv"` + extra + `}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/envs/test", strings.NewReader(body))
		rec := httptest.NewRecorder()
		gm.RestoreTestHandler(rec, req)
		return rec
	}
	rec := post("")
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusConflict || out["host_key_unknown"] != true || out["host_key_changed"] != false || out["fingerprint"] != srv.fp {
		t.Fatalf("onay istenmeli: %d %s", rec.Code, rec.Body.String())
	}
	if srv.passwords.Load() != 0 {
		t.Fatal("onaysız testte parola gönderildi")
	}
	rec = post(`,"host_key_fingerprint":"` + srv.fp + `"`)
	if rec.Code == http.StatusConflict {
		t.Fatalf("onaylı istek yeniden onay istememeli: %s", rec.Body.String())
	}
	if p := pins.get(sshPurposeArchive, srv.address()); p.Fingerprint != srv.fp || p.Source != sshPinConfirmed {
		t.Fatalf("onaylanan anahtar sabitlenmeli: %+v", p)
	}
}

// PostgreSQL store (migration 044): the first writer wins, replace=true writes the confirmed change.
func TestGuardiumSSHHostKeyPostgresStore(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	s := pgSSHHostKeyStore{db: func() *sql.DB { return pg }}
	addr := sshPinAddress("Arsiv.Example", 2222)
	if addr != "arsiv.example:2222" {
		t.Fatalf("adres küçük harf host:port olmalı: %s", addr)
	}
	if fp, err := s.lookup(ctx, sshPurposeArchive, addr); err != nil || fp != "" {
		t.Fatalf("kayıt yokken boş dönmeli: %q %v", fp, err)
	}
	stored, written, err := s.pin(ctx, sshHostKeyPin{Purpose: sshPurposeArchive, Address: addr, Fingerprint: "SHA256:ilk", KeyType: "ssh-ed25519", Source: sshPinFirstUse, PinnedBy: "system"}, false)
	if err != nil || !written || stored != "SHA256:ilk" {
		t.Fatalf("ilk sabitleme yazılmalı: %q %v %v", stored, written, err)
	}
	stored, written, err = s.pin(ctx, sshHostKeyPin{Purpose: sshPurposeArchive, Address: addr, Fingerprint: "SHA256:ikinci", Source: sshPinFirstUse}, false)
	if err != nil || written || stored != "SHA256:ilk" {
		t.Fatalf("ilk kullanımda var olan kayıt değişmemeli: %q %v %v", stored, written, err)
	}
	if fp, _ := s.lookup(ctx, sshPurposeCLI, addr); fp != "" {
		t.Fatalf("amaçlar ayrı tutulmalı: %q", fp)
	}
	stored, written, err = s.pin(ctx, sshHostKeyPin{Purpose: sshPurposeArchive, Address: addr, Fingerprint: "SHA256:onayli", Source: sshPinConfirmed, PinnedBy: "admin"}, true)
	if err != nil || !written || stored != "SHA256:onayli" {
		t.Fatalf("onaylı değişiklik yazılmalı: %q %v %v", stored, written, err)
	}
	var src, by string
	if err := pg.QueryRow(`SELECT pin_source, pinned_by FROM guardium_ssh_host_keys WHERE purpose = $1 AND address = $2`, sshPurposeArchive, addr).Scan(&src, &by); err != nil || src != sshPinConfirmed || by != "admin" {
		t.Fatalf("kaynak ve kişi saklanmalı: %q %q %v", src, by, err)
	}
}
