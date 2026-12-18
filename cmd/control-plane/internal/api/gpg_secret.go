// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

var (
	gpgHomeOnce sync.Once
	gpgHome     string
	gpgHomeErr  error
)

// gpgHomeDir is one GnuPG home per process, created before the first gpg runs. Archive verification starts up to 8 gpg processes at
// once; on a fresh container they raced to create ~/.gnupg ("Fatal: can't create directory ... File exists"), and the losing attempt
// was often the right secret, so the archive was marked "error" and never restored.
func gpgHomeDir() (string, error) {
	gpgHomeOnce.Do(func() { gpgHome, gpgHomeErr = os.MkdirTemp("", "qs-gnupg-") })
	return gpgHome, gpgHomeErr
}

// errArchiveNotEncrypted: the archive is an OpenPGP message that was not decrypted with a shared secret (for example a bare literal-data
// packet made with `gpg --store`, or a symmetric-key packet followed by plain literal data). gpg prints such data and exits 0 whatever
// passphrase it is given, so without this check anyone who can write to the archive source could restore forged audit data without
// knowing the secret.
var errArchiveNotEncrypted = errL("arşiv paylaşılan gizli anahtarla şifrelenmemiş (OpenPGP şifreli veri yok): reddedildi", "the archive is not encrypted with a shared secret: refused")

// gpgStatus collects gpg's machine-readable status lines (--status-fd 4) for one run.
type gpgStatus struct {
	w         *os.File
	done      chan struct{}
	mu        sync.Mutex
	plaintext chan struct{}
	ptOnce    sync.Once
	began     bool
	okay      bool
	failed    bool
	// The state of the stream when gpg announced the plaintext: decryption had begun, and nothing had failed yet.
	ptSeen         bool
	beganAtPT      bool
	failedBeforePT bool
}

func (s *gpgStatus) read(r *os.File) {
	defer close(s.done)
	defer r.Close()
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || f[0] != "[GNUPG:]" {
			continue
		}
		s.mu.Lock()
		switch f[1] {
		case "BEGIN_DECRYPTION":
			s.began = true
		case "DECRYPTION_OKAY":
			s.okay = true
		case "DECRYPTION_FAILED":
			s.failed = true
		case "PLAINTEXT":
			if !s.ptSeen {
				s.ptSeen, s.beganAtPT, s.failedBeforePT = true, s.began, s.failed
			}
		}
		s.mu.Unlock()
		if f[1] == "PLAINTEXT" {
			s.ptOnce.Do(func() { close(s.plaintext) })
		}
	}
}

// Started must be called right after cmd.Start: it closes the parent's copy of the status pipe so the reader sees EOF when gpg exits.
func (s *gpgStatus) Started() { _ = s.w.Close() }

// BeganDecryption is the verdict of the secret probe, which feeds gpg only a prefix of the archive and stops after the first bytes of
// output. It waits until gpg announces the plaintext (or the wait runs out) and answers true only if, at that moment, decryption had
// begun (BEGIN_DECRYPTION) and nothing had failed yet. A DECRYPTION_FAILED that comes after PLAINTEXT is expected here: the message
// is cut, so its end (and the integrity check) is missing. What this proves: a wrong passphrase makes gpg fail before any plaintext
// (measured with gpg 2.4.9: 0 of 200 random wrong secrets ever reached PLAINTEXT) and plain literal data (a bare literal packet, or
// a symmetric-key packet followed by literal data) has no BEGIN_DECRYPTION before PLAINTEXT. It does not prove the integrity of the
// whole file: the full restore decrypt keeps requiring DECRYPTION_OKAY (see Verify).
func (s *gpgStatus) BeganDecryption(wait time.Duration) bool {
	select {
	case <-s.plaintext:
	case <-s.done:
	case <-time.After(wait):
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ptSeen && s.beganAtPT && !s.failedBeforePT
}

// Verify is called after cmd.Wait: the output is trusted only if gpg really decrypted it with the passphrase and the integrity check
// passed (DECRYPTION_OKAY), and nothing failed.
func (s *gpgStatus) Verify() error {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.began || !s.okay || s.failed {
		return errArchiveNotEncrypted
	}
	return nil
}

// openPGPFirstPacketTag returns the tag of the first OpenPGP packet (RFC 4880 4.2), or -1 if b does not start with a packet header.
func openPGPFirstPacketTag(b []byte) int {
	if len(b) == 0 || b[0]&0x80 == 0 {
		return -1
	}
	if b[0]&0x40 != 0 {
		return int(b[0] & 0x3f)
	}
	return int((b[0] >> 2) & 0x0f)
}

const openPGPArmorHeader = "-----BEGIN PGP MESSAGE-----"

// openPGPMessageStart returns the first bytes of the binary message: as is, or decoded from ASCII armor. Real Guardium archives are
// armored (all 419 on the lab witness on 2026-12-12 start with the armor header and "jA0E", which is a tag-3 packet).
func openPGPMessageStart(head []byte) []byte {
	if !bytes.HasPrefix(head, []byte(openPGPArmorHeader)) {
		return head
	}
	// Armor headers end with an empty line; the base64 body follows.
	rest := head[len(openPGPArmorHeader):]
	i := bytes.Index(rest, []byte("\n\n"))
	j := bytes.Index(rest, []byte("\r\n\r\n"))
	switch {
	case i < 0 && j < 0:
		return nil
	case i < 0 || (j >= 0 && j < i):
		rest = rest[j+4:]
	default:
		rest = rest[i+2:]
	}
	var b64 []byte
	for _, c := range rest {
		if len(b64) == 4 {
			break
		}
		if c == '\r' || c == '\n' || c == ' ' || c == '\t' {
			continue
		}
		b64 = append(b64, c)
	}
	out, err := base64.StdEncoding.DecodeString(string(b64))
	if err != nil {
		return nil
	}
	return out
}

// requireSymmetricEncryptedStart refuses input whose first packet is not a symmetric-key encrypted session key (tag 3): Guardium
// archives are encrypted with the shared secret, so a bare literal (11) or compressed (8) message is refused before gpg ever runs.
// head must hold the first few hundred bytes (enough for the armor header when the archive is armored).
func requireSymmetricEncryptedStart(head []byte) error {
	if openPGPFirstPacketTag(openPGPMessageStart(head)) != 3 {
		return errArchiveNotEncrypted
	}
	return nil
}

// Keep archive passwords out of process listings. Descriptor 0 remains the encrypted archive stream; descriptor 3 carries only the
// passphrase; descriptor 4 carries gpg's status lines, which the caller must check (see gpgStatus).
func gpgDecryptCommand(ctx context.Context, binary, passphrase string) (*exec.Cmd, func(), *gpgStatus, error) {
	if strings.ContainsAny(passphrase, "\r\n\x00") {
		return nil, nil, nil, fmt.Errorf("archive passphrase contains unsupported control characters")
	}
	home, err := gpgHomeDir()
	if err != nil {
		return nil, nil, nil, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	statusR, statusW, err := os.Pipe()
	if err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, nil, nil, err
	}
	cmd := exec.CommandContext(ctx, binary, "--homedir", home, "--batch", "--yes", "--pinentry-mode", "loopback",
		"--passphrase-fd", "3", "--status-fd", "4", "--decrypt")
	cmd.ExtraFiles = []*os.File{reader, statusW}
	go func() {
		_, _ = io.WriteString(writer, passphrase+"\n")
		_ = writer.Close()
	}()
	st := &gpgStatus{w: statusW, done: make(chan struct{}), plaintext: make(chan struct{})}
	go st.read(statusR)
	return cmd, func() { _ = reader.Close(); _ = writer.Close(); _ = statusW.Close() }, st, nil
}
