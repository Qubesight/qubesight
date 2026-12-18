// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package backupdest

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// SFTPConfig is the SFTP destination. Either a password or a private key is required; HostKey is the server's SHA256 fingerprint ("SHA256:...").
type SFTPConfig struct {
	Host       string
	Port       int
	User       string
	Password   string
	PrivateKey string // PEM (OpenSSH ya da PKCS)
	Path       string // remote folder (absolute)
	HostKey    string
}

// HostKeyError: the server's fingerprint is unknown or differs from the expected one. Fingerprint is the key the server presented (it is shown to the administrator
// for approval; it is NEVER accepted silently).
type HostKeyError struct {
	Fingerprint string
	Expected    string
}

func (e *HostKeyError) Error() string {
	if e.Expected == "" {
		return "SFTP sunucusunun anahtarı henüz onaylanmadı: parmak izi " + e.Fingerprint
	}
	return fmt.Sprintf("SFTP sunucusunun anahtarı değişmiş: beklenen %s, sunulan %s (ortadaki adam saldırısı olabilir)", e.Expected, e.Fingerprint)
}

// Validate checks the configuration without opening a connection.
func (c SFTPConfig) Validate() error {
	if strings.TrimSpace(c.Host) == "" || strings.ContainsAny(c.Host, " /\\") {
		return errors.New("SFTP sunucu adresi geçersiz")
	}
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("SFTP portu 1-65535 olmalı")
	}
	if strings.TrimSpace(c.User) == "" {
		return errors.New("SFTP kullanıcı adı gerekli")
	}
	if c.Password == "" && strings.TrimSpace(c.PrivateKey) == "" {
		return errors.New("SFTP için parola ya da özel anahtar gerekli")
	}
	if !path.IsAbs(c.Path) || path.Clean(c.Path) != c.Path || c.Path == "/" {
		return errors.New("SFTP klasörü mutlak ve sade bir yol olmalı (ör. /srv/qubesight-backup)")
	}
	return nil
}

type sftpDest struct {
	cfg  SFTPConfig
	ssh  *ssh.Client
	sftp *sftp.Client
}

// DialSFTP connects to the SFTP destination. If the server key does not match HostKey (or HostKey is empty), *HostKeyError is returned.
func DialSFTP(ctx context.Context, c SFTPConfig) (Destination, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	var auth []ssh.AuthMethod
	if strings.TrimSpace(c.PrivateKey) != "" {
		signer, err := ssh.ParsePrivateKey([]byte(c.PrivateKey))
		if err != nil {
			return nil, fmt.Errorf("SFTP özel anahtarı okunamadı: %w", err)
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if c.Password != "" {
		auth = append(auth, ssh.Password(c.Password))
	}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	sc, chans, reqs, err := sftpHandshake(ctx, c, auth, addr)
	if err != nil {
		return nil, err
	}
	client := ssh.NewClient(sc, chans, reqs)
	sf, err := sftp.NewClient(client)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("SFTP oturumu açılamadı (sunucuda SFTP alt sistemi devre dışı olabilir): %w", err)
	}
	if err := sf.MkdirAll(c.Path); err != nil {
		sf.Close()
		client.Close()
		return nil, fmt.Errorf("SFTP klasörü oluşturulamadı (%s): %w", c.Path, err)
	}
	return &sftpDest{cfg: c, ssh: client, sftp: sf}, nil
}

// sftpHostKeyFamilies: the approved fingerprint belongs to a single key, but its type (ED25519/ECDSA/RSA) cannot be told from the fingerprint. Which
// key the server presents depends on the client's algorithm order: Go asks for ECDSA first by default, while the setup wizard and the docs have the ED25519
// fingerprint approved ("ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub"). So when an approved key exists, the families are tried one by one:
// if the server has no key of that type ("no common algorithm") or the presented key is not the approved one, move on to the next family. (2.0.107 cloud test: on Ubuntu 24.04
// "Read from the server" wrote ED25519, the connection attempt saw ECDSA and reported "host key changed".)
var sftpHostKeyFamilies = [][]string{
	{ssh.KeyAlgoED25519},
	{ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521},
	{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA},
}

// sftpHandshake opens the SSH session. If there is no approved key, a single attempt (ED25519 first) is made and the server's fingerprint is returned with *HostKeyError.
func sftpHandshake(ctx context.Context, c SFTPConfig, auth []ssh.AuthMethod, addr string) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	want := strings.TrimSpace(c.HostKey)
	families := sftpHostKeyFamilies
	if want == "" {
		var all []string
		for _, f := range sftpHostKeyFamilies {
			all = append(all, f...)
		}
		families = [][]string{all}
	}
	var lastHK *HostKeyError
	var lastErr error
	for _, algos := range families {
		var hkErr *HostKeyError
		cfg := &ssh.ClientConfig{
			User:              c.User,
			Auth:              auth,
			HostKeyAlgorithms: algos,
			HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
				fp := ssh.FingerprintSHA256(key)
				if want == "" || subtle.ConstantTimeCompare([]byte(fp), []byte(want)) != 1 {
					hkErr = &HostKeyError{Fingerprint: fp, Expected: want}
					return hkErr
				}
				return nil
			},
			Timeout: 20 * time.Second,
		}
		d := net.Dialer{Timeout: 20 * time.Second}
		nc, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("SFTP sunucusuna bağlanılamadı (%s): %w", addr, err)
		}
		sc, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
		if err == nil {
			return sc, chans, reqs, nil
		}
		nc.Close()
		switch {
		case hkErr != nil:
			if lastHK == nil { // the administrator is shown the first (ED25519) key presented
				lastHK = hkErr
			}
		case strings.Contains(err.Error(), "no common algorithm for host key"):
			// the server has no key of this type
		default:
			// the key was accepted but the session could not be opened (e.g. wrong password): trying another type is pointless
			return nil, nil, nil, fmt.Errorf("SSH oturumu açılamadı: %w", err)
		}
		lastErr = err
	}
	if lastHK != nil {
		return nil, nil, nil, lastHK
	}
	return nil, nil, nil, fmt.Errorf("SSH oturumu açılamadı: %w", lastErr)
}

func (d *sftpDest) Method() string { return MethodSFTP }

func (d *sftpDest) Describe() string {
	return fmt.Sprintf("sftp://%s@%s%s", d.cfg.User, net.JoinHostPort(d.cfg.Host, strconv.Itoa(d.cfg.Port)), d.cfg.Path)
}

func (d *sftpDest) full(key string) (string, error) {
	k, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	return path.Join(d.cfg.Path, k), nil
}

// Put: written under a temporary name, the size is verified, then moved to its final name (a partial file never appears under the final name). SFTP has no lock.
func (d *sftpDest) Put(ctx context.Context, key string, r io.Reader, size int64, _ time.Time) error {
	p, err := d.full(key)
	if err != nil {
		return err
	}
	if err := d.sftp.MkdirAll(path.Dir(p)); err != nil {
		return err
	}
	tmp := p + ".part"
	f, err := d.sftp.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return fmt.Errorf("SFTP dosyası açılamadı: %w", err)
	}
	n, err := io.Copy(f, &ctxReader{ctx: ctx, r: r})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && size >= 0 && n != size {
		err = fmt.Errorf("SFTP'ye eksik yazıldı: %d/%d bayt", n, size)
	}
	if err != nil {
		_ = d.sftp.Remove(tmp)
		return err
	}
	_ = d.sftp.Chmod(tmp, 0o600)
	if err := d.sftp.PosixRename(tmp, p); err != nil {
		// If the PosixRename extension is missing: delete the target and do a classic rename.
		_ = d.sftp.Remove(p)
		if err2 := d.sftp.Rename(tmp, p); err2 != nil {
			_ = d.sftp.Remove(tmp)
			return fmt.Errorf("SFTP dosyası adlandırılamadı: %w", err2)
		}
	}
	return nil
}

func (d *sftpDest) Get(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := d.full(key)
	if err != nil {
		return nil, err
	}
	f, err := d.sftp.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return f, nil
}

// sftpRangeFile: an SFTP file allows concurrent ReadAt (each read is a separate request, the file position does not change).
type sftpRangeFile struct {
	*sftp.File
	size int64
}

func (f *sftpRangeFile) Size() int64 { return f.size }

// OpenRange opens the file with random access (its size is read from the server).
func (d *sftpDest) OpenRange(_ context.Context, key string) (RangeFile, error) {
	p, err := d.full(key)
	if err != nil {
		return nil, err
	}
	f, err := d.sftp.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &sftpRangeFile{File: f, size: st.Size()}, nil
}

func (d *sftpDest) List(_ context.Context, prefix string) ([]Object, error) {
	root := d.cfg.Path
	w := d.sftp.Walk(root)
	var out []Object
	for w.Step() {
		if w.Err() != nil {
			if errors.Is(w.Err(), os.ErrNotExist) {
				continue
			}
			return nil, w.Err()
		}
		st := w.Stat()
		if st.IsDir() {
			continue
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(w.Path(), root), "/")
		if strings.HasSuffix(rel, ".part") || !strings.HasPrefix(rel, prefix) {
			continue
		}
		out = append(out, Object{Key: rel, Size: st.Size(), Modified: st.ModTime().UTC()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (d *sftpDest) Delete(_ context.Context, key string) error {
	p, err := d.full(key)
	if err != nil {
		return err
	}
	if err := d.sftp.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d *sftpDest) Close() error {
	d.sftp.Close()
	return d.ssh.Close()
}

// ctxReader cuts the copy short when the context is cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
