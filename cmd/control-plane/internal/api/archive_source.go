// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Archive source abstraction: Guardium archive files can come from four different sources -
// SSH (a plain Linux box), SFTP, a Windows shared folder (SMB)
// and a local folder (the drop directory the archives are copied to on the QubeSight side).
// All scan/test/restore flows go through this abstraction;
// gpg decrypt and everything after it is exactly the same for every source.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cloudsoda/go-smb2"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	ArchiveSourceSSH   = "ssh"
	ArchiveSourceSFTP  = "sftp"
	ArchiveSourceSMB   = "smb"
	ArchiveSourceLocal = "local"
)

type archiveFileMeta struct {
	Name    string
	Path    string
	Size    uint64
	ModTime time.Time
}

// archiveConnection holds a live connection to whichever source type the env
// declares. Files are streamed (never fully downloaded) through openFile.
type archiveConnection struct {
	env        *GuardiumRestoreEnvFull
	sshClient  *ssh.Client
	sftpClient *sftp.Client
	smbSession *smb2.Session
	smbShare   *smb2.Share
}

func normalizeArchiveSourceType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case ArchiveSourceSFTP:
		return ArchiveSourceSFTP
	case ArchiveSourceSMB:
		return ArchiveSourceSMB
	case ArchiveSourceLocal:
		return ArchiveSourceLocal
	default:
		return ArchiveSourceSSH
	}
}

// errArchivePasswordReentry: the archive server, port, user or source type changed, and the password was not re-entered.
var errArchivePasswordReentry = L("arşiv sunucusu, portu, kullanıcısı ya da kaynak türü değişti: kayıtlı parola yeni hedefe gönderilmez; ssh_password'u yeniden girin",
	"the archive server, port, user or source type changed: the saved password is not sent to the new target; enter ssh_password again")

// archiveSecretEndpoint is the endpoint identity the archive server password was entered for: source type (SSH and SFTP are the same endpoint), server, port, user and
// SMB domain. A saved password is reused only if this identity did not change (see secret_endpoint.go).
func archiveSecretEndpoint(srcType, host string, port int, user, smbDomain string) string {
	srcType = normalizeArchiveSourceType(srcType)
	if srcType == ArchiveSourceSFTP {
		srcType = ArchiveSourceSSH
	}
	if port <= 0 {
		port = 22
		if srcType == ArchiveSourceSMB {
			port = 445
		}
	}
	if user = strings.TrimSpace(user); user == "" {
		user = "root"
	}
	return strings.Join([]string{srcType, strings.ToLower(strings.TrimSpace(host)), fmt.Sprint(port), user, strings.ToLower(strings.TrimSpace(smbDomain))}, "\x00")
}

func (e *GuardiumRestoreEnvFull) secretEndpoint() string {
	return archiveSecretEndpoint(e.SourceType, e.ArchiveHost, e.ArchivePort, e.SSHUser, e.SMBDomain)
}

// connectArchive connects to the environment's source. tr is the host key decision for an ssh/sftp source (background jobs give backgroundSSHTrust,
// the administrator's requests on screen give interactiveSSHTrust).
func (gm *GuardiumManager) connectArchive(ctx context.Context, env *GuardiumRestoreEnvFull, password string, tr sshTrust) (*archiveConnection, error) {
	conn := &archiveConnection{env: env}
	switch normalizeArchiveSourceType(env.SourceType) {
	case ArchiveSourceLocal:
		return conn, nil

	case ArchiveSourceSMB:
		dialer := &smb2.Dialer{
			Initiator: &smb2.NTLMInitiator{
				User:     env.SSHUser,
				Password: password,
				Domain:   env.SMBDomain,
			},
		}
		port := env.ArchivePort
		if port <= 0 {
			port = 445
		}
		addr := net.JoinHostPort(env.ArchiveHost, fmt.Sprintf("%d", port))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		session, err := dialer.Dial(ctx, addr)
		if err != nil {
			return nil, fmt.Errorf("SMB oturumu açılamadı (%s): %w", addr, err)
		}
		conn.smbSession = session
		share := strings.Trim(env.SMBShare, `\/`)
		if share == "" {
			session.Logoff()
			return nil, fmt.Errorf("SMB paylaşım adı (share) boş")
		}
		mount, err := session.Mount(`\\` + env.ArchiveHost + `\` + share)
		if err != nil {
			session.Logoff()
			return nil, fmt.Errorf("SMB paylaşımı bağlanamadı (%s): %w", share, err)
		}
		conn.smbShare = mount
		return conn, nil

	default: // ssh and sftp use the same SSH transport
		client, err := gm.createArchiveSSHClient(ctx, env, password, tr)
		if err != nil {
			return nil, fmt.Errorf("SSH bağlantısı kurulamadı: %w", err)
		}
		conn.sshClient = client
		if normalizeArchiveSourceType(env.SourceType) == ArchiveSourceSFTP {
			sclient, err := sftp.NewClient(client)
			if err != nil {
				client.Close()
				return nil, fmt.Errorf("SFTP oturumu açılamadı: %w", err)
			}
			conn.sftpClient = sclient
		}
		return conn, nil
	}
}

func (c *archiveConnection) Close() {
	if c.sftpClient != nil {
		c.sftpClient.Close()
	}
	if c.sshClient != nil {
		c.sshClient.Close()
	}
	if c.smbShare != nil {
		c.smbShare.Umount()
	}
	if c.smbSession != nil {
		c.smbSession.Logoff()
	}
}

// dirPathFor returns the archive directory without trailing slash for the given path.
func (c *archiveConnection) dirPathFor(p string) string {
	p = strings.TrimSpace(p)
	switch normalizeArchiveSourceType(c.env.SourceType) {
	case ArchiveSourceSMB:
		return strings.Trim(p, `\/`)
	default:
		return strings.TrimRight(p, "/")
	}
}

// dirPath returns the primary archive directory without trailing slash.
func (c *archiveConnection) dirPath() string {
	paths := c.env.pathList()
	if len(paths) > 0 {
		return c.dirPathFor(paths[0])
	}
	return c.dirPathFor(c.env.ArchivePath)
}

// filePathFor joins a directory and a file name with the correct separator.
func (c *archiveConnection) filePathFor(dir, name string) string {
	d := c.dirPathFor(dir)
	if normalizeArchiveSourceType(c.env.SourceType) == ArchiveSourceSMB {
		if d == "" {
			return name
		}
		return d + `\` + name
	}
	if d == "" {
		return name
	}
	return d + "/" + name
}

// filePath joins the primary archive dir and a file name.
func (c *archiveConnection) filePath(name string) string {
	return c.filePathFor(c.dirPath(), name)
}

func (c *archiveConnection) listDirForPath(dir string) ([]archiveFileMeta, error) {
	d := c.dirPathFor(dir)
	switch normalizeArchiveSourceType(c.env.SourceType) {
	case ArchiveSourceLocal:
		entries, err := os.ReadDir(d)
		if err != nil {
			return nil, fmt.Errorf("dizin listelenemedi (%s): %w", d, err)
		}
		out := make([]archiveFileMeta, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			out = append(out, archiveFileMeta{Name: e.Name(), Path: dir, Size: uint64(info.Size()), ModTime: info.ModTime()})
		}
		return out, nil

	case ArchiveSourceSMB:
		infos, err := c.smbShare.ReadDir(d)
		if err != nil {
			return nil, fmt.Errorf("SMB dizini listelenemedi (%s): %w", d, err)
		}
		out := make([]archiveFileMeta, 0, len(infos))
		for _, info := range infos {
			if info.IsDir() {
				continue
			}
			out = append(out, archiveFileMeta{Name: info.Name(), Path: dir, Size: uint64(info.Size()), ModTime: info.ModTime()})
		}
		return out, nil

	case ArchiveSourceSFTP:
		sftpDir := d
		if sftpDir == "" {
			sftpDir = "."
		}
		infos, err := c.sftpClient.ReadDir(sftpDir)
		if err != nil {
			return nil, fmt.Errorf("SFTP dizini listelenemedi (%s): %w", d, err)
		}
		out := make([]archiveFileMeta, 0, len(infos))
		for _, info := range infos {
			if info.IsDir() {
				continue
			}
			out = append(out, archiveFileMeta{Name: info.Name(), Path: dir, Size: uint64(info.Size()), ModTime: info.ModTime()})
		}
		return out, nil

	default: // ssh: ls long-iso parse
		out, err := sshRunOutput(c.sshClient, "ls -la --time-style=long-iso -- "+shellQuote(d))
		if err != nil {
			return nil, fmt.Errorf("dizin listelenemedi (%s): %v", d, err)
		}
		return parseSshLongIsoListing(out, dir), nil
	}
}

func (c *archiveConnection) listDir() ([]archiveFileMeta, error) {
	paths := c.env.pathList()
	if len(paths) == 0 {
		return nil, fmt.Errorf("tanımlı arşiv dizini (path) bulunamadı")
	}

	seen := make(map[string]bool)
	all := make([]archiveFileMeta, 0)
	var firstErr error

	for _, dir := range paths {
		files, err := c.listDirForPath(dir)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, f := range files {
			if !seen[f.Name] {
				seen[f.Name] = true
				all = append(all, f)
			}
		}
	}

	if len(all) == 0 && firstErr != nil {
		return nil, firstErr
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all, nil
}

func (c *archiveConnection) fileExists(fullPath string) bool {
	switch normalizeArchiveSourceType(c.env.SourceType) {
	case ArchiveSourceLocal:
		_, err := os.Stat(fullPath)
		return err == nil
	case ArchiveSourceSMB:
		_, err := c.smbShare.Stat(fullPath)
		return err == nil
	case ArchiveSourceSFTP:
		_, err := c.sftpClient.Stat(fullPath)
		return err == nil
	default: // ssh
		out, err := sshRunOutput(c.sshClient, "test -f -- "+shellQuote(fullPath)+" && echo 1")
		return err == nil && strings.TrimSpace(out) == "1"
	}
}

func (c *archiveConnection) locateFile(name string) string {
	paths := c.env.pathList()
	if len(paths) <= 1 {
		return c.filePath(name)
	}
	for _, dir := range paths {
		candidate := c.filePathFor(dir, name)
		if c.fileExists(candidate) {
			return candidate
		}
	}
	return c.filePath(name)
}

// parseSshLongIsoListing parses `ls -la --time-style=long-iso` output.
func parseSshLongIsoListing(out string, dir string) []archiveFileMeta {
	// long-iso layout: perms links owner group size yyyy-mm-dd hh:mm name...
	isoDate := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	files := make([]archiveFileMeta, 0)
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 || !isoDate.MatchString(fields[5]) {
			continue
		}
		var size uint64
		fmt.Sscanf(fields[4], "%d", &size)
		mt, _ := time.Parse("2006-01-02 15:04", fields[5]+" "+fields[6])
		files = append(files, archiveFileMeta{Name: strings.Join(fields[7:], " "), Path: dir, Size: size, ModTime: mt})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files
}

// openFile streams the archive file's raw bytes from the source.
func (c *archiveConnection) openFile(name string, preferredDir ...string) (io.ReadCloser, error) {
	var p string
	if len(preferredDir) > 0 && strings.TrimSpace(preferredDir[0]) != "" {
		p = c.filePathFor(strings.TrimSpace(preferredDir[0]), name)
	} else {
		p = c.locateFile(name)
	}
	switch normalizeArchiveSourceType(c.env.SourceType) {
	case ArchiveSourceLocal:
		f, err := os.Open(p)
		if err != nil {
			return nil, fmt.Errorf("dosya açılamadı (%s): %w", p, err)
		}
		return f, nil

	case ArchiveSourceSMB:
		f, err := c.smbShare.OpenFile(p, os.O_RDONLY, 0)
		if err != nil {
			return nil, fmt.Errorf("SMB dosyası açılamadı (%s): %w", name, err)
		}
		return f, nil

	case ArchiveSourceSFTP:
		f, err := c.sftpClient.Open(p)
		if err != nil {
			return nil, fmt.Errorf("SFTP dosyası açılamadı (%s): %w", p, err)
		}
		return f, nil

	default: // ssh cat stream
		session, err := c.sshClient.NewSession()
		if err != nil {
			return nil, err
		}
		pipe, err := session.StdoutPipe()
		if err != nil {
			session.Close()
			return nil, err
		}
		if err := session.Start("cat -- " + shellQuote(p)); err != nil {
			session.Close()
			return nil, err
		}
		return &sshReadCloser{pipe: pipe, session: session}, nil
	}
}

// sshReadCloser wraps a `cat` stdout pipe so Close() also reaps the session
// (its error carries the remote exit status, e.g. file-not-found mid-stream).
type sshReadCloser struct {
	pipe    io.Reader
	session *ssh.Session
	waited  bool
}

func (s *sshReadCloser) Read(p []byte) (int, error) { return s.pipe.Read(p) }

func (s *sshReadCloser) Close() error {
	// Close the channel immediately to cut the remote cat/process stream right away
	closeErr := s.session.Close()
	var waitErr error
	if !s.waited {
		s.waited = true
		waitCh := make(chan error, 1)
		go func() {
			waitCh <- s.session.Wait()
		}()
		select {
		case waitErr = <-waitCh:
		case <-time.After(200 * time.Millisecond):
			// So that it does not hang if the remote exit does not return within 200 ms after the channel closes
		}
	}
	if closeErr != nil && !errors.Is(closeErr, io.EOF) {
		return closeErr
	}
	if errors.Is(waitErr, io.EOF) {
		return nil
	}
	return waitErr
}
