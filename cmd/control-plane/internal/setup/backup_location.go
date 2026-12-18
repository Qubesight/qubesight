// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/backupdest"
	"golang.org/x/crypto/ssh"
)

// Backup location: the same choice as install.sh --backup-location and the browser wizard (scripts/installer). The settings backup, the ClickHouse backup (excluding the activity
// table) and the off-server copy of the activity logs go here:
//
//	minio  locked store (cold tier must be enabled; the logs are already there) - control-plane picks it up from .env on first start (QUBESIGHT_BACKUP_METHOD)
//	sftp   any Linux server (logs are copied encrypted every day). The server key is confirmed by fingerprint (the wizard connects and shows the
//	       presented fingerprint, the admin confirms). The password / private key is not written to .env or the command line: once the services are healthy it is given
//	       to control-plane via standard input (-set-backup-destination) and stored encrypted in PostgreSQL. If it cannot be saved, the installation does not stop (like install.sh):
//	       a warning is written to the event log and the location is chosen later in the Backup settings.
//	none   later, from the Backup settings
//
// An empty choice is the old behavior: the locked store if the cold tier is enabled.
const (
	BackupLocationMinIO = "minio"
	BackupLocationSFTP  = "sftp"
	BackupLocationNone  = "none"
)

// BackupLocationSpec, kurulumda sorulan yedek yeridir.
type BackupLocationSpec struct {
	Location    string `json:"location,omitempty"`
	SFTPHost    string `json:"sftp_host,omitempty"`
	SFTPPort    int    `json:"sftp_port,omitempty"`
	SFTPUser    string `json:"sftp_user,omitempty"`
	SFTPPath    string `json:"sftp_path,omitempty"`
	SFTPHostKey string `json:"sftp_host_key,omitempty"` // confirmed SHA256 fingerprint
	// Secrets: they do not enter the plan summary or the preview, and are deleted when the job finishes (ZeroizeCredentials).
	SFTPPassword   string `json:"sftp_password,omitempty"`
	SFTPPrivateKey string `json:"sftp_private_key,omitempty"`
}

var (
	// Same rules as install.sh (valid_vault_host, --backup-sftp-user, valid_sftp_path) and scripts/installer/lib/validate.mjs.
	backupSFTPHostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	backupSFTPUserRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	backupSFTPPathRE = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
	backupHostKeyRE  = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
)

// normalizeHostKey: "sha256:abc...=" -> "SHA256:abc..." (whitespace and padding are dropped).
func normalizeHostKey(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "=")
	if len(s) >= 7 && strings.EqualFold(s[:7], "sha256:") {
		return "SHA256:" + s[7:]
	}
	return s
}

func validSFTPPath(p string) bool {
	if !backupSFTPPathRE.MatchString(p) {
		return false
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

// normalizeConnection validates the SFTP connection fields. If requireHostKey is false (connection attempt), an empty fingerprint is allowed: when connected, the server
// shows the fingerprint it presents.
func (b *BackupLocationSpec) normalizeConnection(requireHostKey bool) error {
	b.SFTPHost, b.SFTPUser, b.SFTPPath = strings.TrimSpace(b.SFTPHost), strings.TrimSpace(b.SFTPUser), strings.TrimSpace(b.SFTPPath)
	b.SFTPHostKey = normalizeHostKey(b.SFTPHostKey)
	if !backupSFTPHostRE.MatchString(b.SFTPHost) {
		return errors.New("SFTP backup server must be a valid IP address or host name (no underscores)")
	}
	if b.SFTPPort == 0 {
		b.SFTPPort = 22
	}
	if b.SFTPPort < 1 || b.SFTPPort > 65535 {
		return errors.New("SFTP backup port must be between 1 and 65535")
	}
	if !backupSFTPUserRE.MatchString(b.SFTPUser) {
		return errors.New("SFTP backup user is invalid")
	}
	if !validSFTPPath(b.SFTPPath) {
		return errors.New("SFTP backup directory must be an absolute, plain path (e.g. /srv/qubesight-backup: not the root, no trailing slash, spaces, quotes, . or .. segments)")
	}
	if b.SFTPHostKey != "" && !backupHostKeyRE.MatchString(b.SFTPHostKey) {
		return errors.New("SFTP server key fingerprint must look like SHA256:… (ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub)")
	}
	if requireHostKey && b.SFTPHostKey == "" {
		return errors.New("confirm the SFTP server's key fingerprint first (Check connection shows the key the server presents)")
	}
	if b.SFTPPassword == "" && strings.TrimSpace(b.SFTPPrivateKey) == "" {
		return errors.New("SFTP backup location needs a password or a private key")
	}
	if len(b.SFTPPassword) > 1024 || hasControl(b.SFTPPassword) {
		return errors.New("SFTP backup password is invalid")
	}
	if k := strings.TrimSpace(b.SFTPPrivateKey); k != "" {
		if len(k) > 16<<10 {
			return errors.New("SFTP private key is too large")
		}
		if _, err := ssh.ParsePrivateKey([]byte(k)); err != nil {
			return errors.New("SFTP private key could not be read (an unencrypted OpenSSH/PEM private key is required)")
		}
	}
	return nil
}

// normalize validates the choice in the plan (the cold tier choice must have been normalized first).
func (b *BackupLocationSpec) normalize(mode DeploymentMode, cold ColdTierSpec) error {
	b.Location = strings.ToLower(strings.TrimSpace(b.Location))
	switch b.Location {
	case "", BackupLocationNone:
	case BackupLocationMinIO:
		if cold.Mode == ColdModeOff || cold.Mode == "" {
			return errors.New("backup location 'locked store' needs cold storage (local or external): choose SFTP or set up cold storage")
		}
	case BackupLocationSFTP:
		if mode != DeploymentSingleHost {
			return errors.New("the SFTP backup location is set up by the single-host install; in a distributed deployment choose it in Backup settings after installation")
		}
		if err := b.normalizeConnection(true); err != nil {
			return err
		}
	default:
		return fmt.Errorf("invalid backup location %q (expected minio, sftp or none)", b.Location)
	}
	if b.Location != BackupLocationSFTP {
		b.SFTPHost, b.SFTPPort, b.SFTPUser, b.SFTPPath, b.SFTPHostKey, b.SFTPPassword, b.SFTPPrivateKey = "", 0, "", "", "", "", ""
	}
	return nil
}

// backupLocationEnv is the .env equivalent of the choice (same as install.sh): when SFTP or "later" is chosen, QUBESIGHT_BACKUP_METHOD=none is set so that
// control-plane does not make the locked store the backup location on first start (a value other than minio/sftp counts as "not chosen"). The locked store and the empty choice are written
// with the cold tier setting (coldTierEnv).
func backupLocationEnv(b BackupLocationSpec) map[string]string {
	switch b.Location {
	case BackupLocationSFTP, BackupLocationNone:
		return map[string]string{"QUBESIGHT_BACKUP_METHOD": "none"}
	}
	return nil
}

// destinationInput is the standard input of control-plane -set-backup-destination (secrets only here).
func (b BackupLocationSpec) destinationInput() ([]byte, error) {
	return json.Marshal(map[string]any{"method": BackupLocationSFTP, "sftp": map[string]any{
		"host": b.SFTPHost, "port": b.SFTPPort, "user": b.SFTPUser, "path": b.SFTPPath, "host_key": b.SFTPHostKey,
		"password": b.SFTPPassword, "private_key": strings.TrimSpace(b.SFTPPrivateKey),
	}})
}

// stepBackupDestination: saves the SFTP backup location once the services are healthy (the backup_dest stage of install.sh). Secrets go via standard input.
// If it cannot be saved, the installation does not stop: a warning is written to the event log (including the presented fingerprint if the server key does not match).
func (e *PrivilegedExecutor) stepBackupDestination(ctx context.Context, p *DetailedSetupPlan) error {
	if p == nil || p.Backup.Location != BackupLocationSFTP {
		return nil
	}
	options := e.localDeployOptions()
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return err
	}
	warn := func(msg string) {
		e.mu.Lock()
		e.appendEventLocked("backup_destination", "warning", msg+" Choose it later in Backup and Disaster Recovery → Backup settings.", e.percent)
		e.mu.Unlock()
	}
	runner, ok := options.runner().(LocalInputRunner)
	if !ok {
		warn("The SFTP backup location could not be saved: the command runner cannot pass standard input.")
		return nil
	}
	input, err := p.Backup.destinationInput()
	if err != nil {
		return err
	}
	args := append(composeBaseArgs(stackDir), "exec", "-T", "control-plane", "./control-plane", "-set-backup-destination", "--replace")
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	stdout, stderr, code, runErr := runner.RunWithInput(cctx, stackDir, input, "docker", args...)
	var out struct {
		OK          bool   `json:"ok"`
		Code        string `json:"code"`
		Message     string `json:"message"`
		Fingerprint string `json:"fingerprint"`
	}
	lines := strings.Split(strings.TrimSpace(string(stdout)), "\n")
	_ = json.Unmarshal([]byte(lines[len(lines)-1]), &out)
	for _, s := range []string{p.Backup.SFTPPassword, strings.TrimSpace(p.Backup.SFTPPrivateKey)} {
		out.Message = RedactSecret(out.Message, s)
		stderr = []byte(RedactSecret(string(stderr), s))
	}
	where := fmt.Sprintf("%s@%s:%s", p.Backup.SFTPUser, p.Backup.SFTPHost, p.Backup.SFTPPath)
	switch {
	case runErr == nil && code == 0 && out.OK:
		e.mu.Lock()
		e.appendEventLocked("backup_destination", "running", "Backup location: SFTP ("+where+"). Configuration and ClickHouse backups and daily copies of the activity logs are written there, encrypted.", e.percent)
		e.mu.Unlock()
	case code == 3 || out.Code == "host_key":
		warn(fmt.Sprintf("The SFTP server's key was not confirmed (the server presented %s).", out.Fingerprint))
	default:
		msg := out.Message
		if msg == "" {
			msg = tailLines(stderr, 3)
		}
		warn(fmt.Sprintf("The SFTP backup location (%s) could not be saved: %s.", where, strings.TrimSpace(msg)))
	}
	return nil
}

// BackupSFTPCheck is the "Check connection" response (contains no secrets).
type BackupSFTPCheck struct {
	OK          bool   `json:"ok"`
	Code        string `json:"code,omitempty"` // invalid | host_key | unreachable
	Message     string `json:"message,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"` // presented by the server (shown for confirmation)
	Expected    string `json:"expected,omitempty"`
	Describe    string `json:"describe,omitempty"`
	HasBackups  bool   `json:"has_backups,omitempty"`
}

// sftpDial can be replaced in tests.
var sftpDial = backupdest.DialSFTP

// ProbeBackupSFTP connects to the SFTP backup location BEFORE installation: the server key (if not provided or different, the presented fingerprint is returned), the session and the
// folder. It reports if the folder contains a settings backup (it may hold backups of another installation).
func ProbeBackupSFTP(ctx context.Context, b BackupLocationSpec) BackupSFTPCheck {
	if err := b.normalizeConnection(false); err != nil {
		return BackupSFTPCheck{Code: "invalid", Message: err.Error()}
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	dest, err := sftpDial(cctx, backupdest.SFTPConfig{Host: b.SFTPHost, Port: b.SFTPPort, User: b.SFTPUser, Password: b.SFTPPassword,
		PrivateKey: strings.TrimSpace(b.SFTPPrivateKey), Path: b.SFTPPath, HostKey: b.SFTPHostKey})
	if err != nil {
		var hk *backupdest.HostKeyError
		if errors.As(err, &hk) {
			return BackupSFTPCheck{Code: "host_key", Message: err.Error(), Fingerprint: hk.Fingerprint, Expected: hk.Expected}
		}
		msg := RedactSecret(err.Error(), b.SFTPPassword)
		return BackupSFTPCheck{Code: "unreachable", Message: msg}
	}
	defer dest.Close()
	res := BackupSFTPCheck{OK: true, Describe: dest.Describe()}
	if objs, err := dest.List(cctx, "postgres/"); err == nil {
		for _, o := range objs {
			if strings.HasSuffix(o.Key, ".qsb") {
				res.HasBackups = true
				break
			}
		}
	}
	return res
}

// handleBackupSFTPCheck: POST /api/backup/sftp/check - connects to the SFTP backup location before installation (the wizard's "Check connection" button).
// If the fingerprint is empty or different, the fingerprint presented by the server is returned; the admin compares it with the one on the server's console and confirms.
func (s *SetupServer) handleBackupSFTPCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "method_not_allowed"})
		return
	}
	var spec BackupLocationSpec
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&spec); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(BackupSFTPCheck{Code: "invalid", Message: "invalid JSON"})
		return
	}
	res := ProbeBackupSFTP(r.Context(), spec)
	if res.Code == "invalid" {
		w.WriteHeader(http.StatusBadRequest)
	}
	_ = json.NewEncoder(w).Encode(res)
}
