// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/backupdest/sftptest"
	"golang.org/x/crypto/ssh"
)

const testHostKey = "SHA256:Q0123456789abcdefghijklmnopqrstuvwxyzABCDEF"

func backupPlan(t *testing.T, mode DeploymentMode, cold ColdTierSpec, b BackupLocationSpec) (*DetailedSetupPlan, error) {
	t.Helper()
	p := DefaultDetailedSetupPlan()
	p.AdminPassword = "Str0ng!Passw0rd"
	p.DeploymentMode = mode
	if mode == DeploymentDistributed {
		p.Hosts = []HostSpec{{ID: "cp", IPAddress: "10.0.0.1", Roles: []string{"control-plane", "clickhouse"}}, {ID: "w", IPAddress: "10.0.0.2", Roles: []string{"worker"}}}
	}
	p.ColdTier, p.Backup = cold, b
	return p, p.Normalize()
}

func sftpSpec() BackupLocationSpec {
	return BackupLocationSpec{Location: " SFTP ", SFTPHost: "backup.example.local", SFTPUser: "qs", SFTPPath: "/srv/qubesight-yedek", SFTPHostKey: " sha256:Q0123456789abcdefghijklmnopqrstuvwxyzABCDEF= ", SFTPPassword: "Sftp-Parola-99"}
}

func testPrivateKeyPEM(t *testing.T) string {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(block))
}

// Same rules as install.sh and the browser wizard: server, user, absolute plain directory, confirmed fingerprint, password or private key;
// the locked store requires the cold tier; SFTP only on a single-host installation.
func TestBackupLocationNormalize(t *testing.T) {
	p, err := backupPlan(t, DeploymentSingleHost, ColdTierSpec{}, sftpSpec())
	if err != nil {
		t.Fatal(err)
	}
	if b := p.Backup; b.Location != BackupLocationSFTP || b.SFTPPort != 22 || b.SFTPHostKey != testHostKey {
		t.Fatalf("normalleştirme: %+v", b)
	}
	for name, mut := range map[string]func(*BackupLocationSpec){
		"alt çizgili ad":    func(b *BackupLocationSpec) { b.SFTPHost = "qs_backup" },
		"kök dizin":         func(b *BackupLocationSpec) { b.SFTPPath = "/" },
		"göreli dizin":      func(b *BackupLocationSpec) { b.SFTPPath = "srv/x" },
		"..":                func(b *BackupLocationSpec) { b.SFTPPath = "/srv/../etc" },
		"sonda /":           func(b *BackupLocationSpec) { b.SFTPPath = "/srv/x/" },
		"boşluklu dizin":    func(b *BackupLocationSpec) { b.SFTPPath = "/srv/a b" },
		"kullanıcı":         func(b *BackupLocationSpec) { b.SFTPUser = "a b" },
		"port":              func(b *BackupLocationSpec) { b.SFTPPort = 70000 },
		"parmak izi yok":    func(b *BackupLocationSpec) { b.SFTPHostKey = "" },
		"MD5 parmak izi":    func(b *BackupLocationSpec) { b.SFTPHostKey = "MD5:aa:bb" },
		"sır yok":           func(b *BackupLocationSpec) { b.SFTPPassword = "" },
		"denetim karakteri": func(b *BackupLocationSpec) { b.SFTPPassword = "a\nb" },
		"bozuk özel anahtar": func(b *BackupLocationSpec) {
			b.SFTPPassword, b.SFTPPrivateKey = "", "-----BEGIN OPENSSH PRIVATE KEY-----\nbozuk\n-----END OPENSSH PRIVATE KEY-----"
		},
		"bilinmeyen yer": func(b *BackupLocationSpec) { b.Location = "ftp" },
	} {
		b := sftpSpec()
		mut(&b)
		if _, err := backupPlan(t, DeploymentSingleHost, ColdTierSpec{}, b); err == nil {
			t.Errorf("%s: reddedilmeliydi", name)
		}
	}
	key := sftpSpec()
	key.SFTPPassword, key.SFTPPrivateKey = "", testPrivateKeyPEM(t)
	if _, err := backupPlan(t, DeploymentSingleHost, ColdTierSpec{}, key); err != nil {
		t.Fatalf("parolasız özel anahtar geçerli: %v", err)
	}
	if _, err := backupPlan(t, DeploymentDistributed, ColdTierSpec{}, sftpSpec()); err == nil {
		t.Fatal("dağıtık kurulumda SFTP kurulumda kaydedilemez")
	}
	if _, err := backupPlan(t, DeploymentSingleHost, ColdTierSpec{Mode: ColdModeOff}, BackupLocationSpec{Location: "minio"}); err == nil {
		t.Fatal("kilitli depo soğuk depo ister")
	}
	if p, err := backupPlan(t, DeploymentSingleHost, ColdTierSpec{}, BackupLocationSpec{Location: "none", SFTPHost: "x", SFTPPassword: "gizli"}); err != nil || p.Backup != (BackupLocationSpec{Location: "none"}) {
		t.Fatalf("sonra: alanlar silinir: %+v %v", p.Backup, err)
	}
}

// SFTP or "later": control-plane does not make the locked store the backup location on first start (QUBESIGHT_BACKUP_METHOD=none); the password does not enter .env, the plan
// summary or the preview, and is deleted when the job finishes.
func TestBackupLocationEnvAndSecrets(t *testing.T) {
	render := func(b BackupLocationSpec) map[string]string {
		t.Helper()
		p, err := backupPlan(t, DeploymentSingleHost, ColdTierSpec{Mode: ColdModeLocal}, b)
		if err != nil {
			t.Fatal(err)
		}
		out, err := RenderStackEnv(StackEnvParams{Plan: p, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", PublicHost: "10.1.2.3", Random: deterministicRandom()})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "Sftp-Parola-99") {
			t.Fatal("SFTP parolası .env'ye yazılmamalı")
		}
		return ParseEnvFile([]byte(out))
	}
	if env := render(sftpSpec()); env["QUBESIGHT_BACKUP_METHOD"] != "none" {
		t.Fatalf("SFTP: %q", env["QUBESIGHT_BACKUP_METHOD"])
	}
	if env := render(BackupLocationSpec{Location: "none"}); env["QUBESIGHT_BACKUP_METHOD"] != "none" {
		t.Fatalf("sonra: %q", env["QUBESIGHT_BACKUP_METHOD"])
	}
	for _, b := range []BackupLocationSpec{{}, {Location: "minio"}} {
		if env := render(b); env["QUBESIGHT_BACKUP_METHOD"] != "minio" {
			t.Fatalf("%q: soğuk depo açıkken kilitli depo: %q", b.Location, env["QUBESIGHT_BACKUP_METHOD"])
		}
	}
	p, err := backupPlan(t, DeploymentSingleHost, ColdTierSpec{}, sftpSpec())
	if err != nil {
		t.Fatal(err)
	}
	canon, _ := p.CanonicalBytes()
	preview, _ := json.Marshal(p.SanitizedPreview())
	if bytes.Contains(canon, []byte("Sftp-Parola-99")) || bytes.Contains(preview, []byte("Sftp-Parola-99")) {
		t.Fatal("parola özete ve önizlemeye girmemeli")
	}
	if !bytes.Contains(preview, []byte(`"has_password":true`)) || !bytes.Contains(preview, []byte(testHostKey)) {
		t.Fatalf("önizleme: %s", preview)
	}
	p.ZeroizeCredentials()
	if p.Backup.SFTPPassword != "" || p.Backup.SFTPPrivateKey != "" {
		t.Fatal("iş bitince silinmeli")
	}
}

// destDocker: fake docker; returns the control-plane -set-backup-destination response.
type destDocker struct {
	*fakeDocker
	out  string
	code int
}

func (d *destDocker) RunWithInput(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, []byte, int, error) {
	if strings.Contains(strings.Join(args, " "), "-set-backup-destination") {
		d.mu.Lock()
		d.calls = append(d.calls, append([]string{}, args...))
		d.stdins = append(d.stdins, append([]byte(nil), stdin...))
		d.mu.Unlock()
		return []byte(d.out + "\n"), nil, d.code, nil
	}
	return d.fakeDocker.RunWithInput(ctx, dir, stdin, name, args...)
}

// Once the services are healthy, the SFTP backup location is saved to control-plane: the settings and secrets go via standard input (not on the command line). If the server
// key does not match or it cannot be saved, the installation does not stop; a warning is written to the event log (with the presented fingerprint; the password is masked).
func TestStepBackupDestination(t *testing.T) {
	for _, tc := range []struct {
		name, out, want string
		code            int
	}{
		{"kaydedildi", `{"ok":true,"method":"sftp"}`, "Backup location: SFTP (qs@backup.example.local:/srv/qubesight-yedek)", 0},
		{"anahtar", `{"ok":false,"code":"host_key","fingerprint":"SHA256:Sunulan"}`, "the server presented SHA256:Sunulan", 3},
		{"erisim", `{"ok":false,"code":"unreachable","message":"parola Sftp-Parola-99 reddedildi"}`, "could not be saved: parola *** reddedildi", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docker := &destDocker{fakeDocker: newFakeDocker(), out: tc.out, code: tc.code}
			executor, _, _, _, _ := deployExecutor(t, docker.fakeDocker)
			executor.SetLocalDeploy(&LocalDeployOptions{Enabled: true, StackDir: filepath.Join(t.TempDir(), "stack"), Runner: docker})
			p, err := backupPlan(t, DeploymentSingleHost, ColdTierSpec{}, sftpSpec())
			if err != nil {
				t.Fatal(err)
			}
			if err := executor.stepBackupDestination(context.Background(), p); err != nil {
				t.Fatalf("kurulum durmamalı: %v", err)
			}
			if len(docker.stdins) != 1 {
				t.Fatalf("control-plane bir kez çağrılmalı: %d", len(docker.stdins))
			}
			var in struct {
				Method string         `json:"method"`
				SFTP   map[string]any `json:"sftp"`
			}
			if err := json.Unmarshal(docker.stdins[0], &in); err != nil || in.Method != "sftp" || in.SFTP["password"] != "Sftp-Parola-99" || in.SFTP["host_key"] != testHostKey || in.SFTP["port"] != float64(22) {
				t.Fatalf("standart girdi: %s %v", docker.stdins[0], err)
			}
			args := strings.Join(docker.calls[len(docker.calls)-1], " ")
			if !strings.HasSuffix(args, "exec -T control-plane ./control-plane -set-backup-destination --replace") || strings.Contains(args, "Sftp-Parola-99") {
				t.Fatalf("argümanlar: %s", args)
			}
			_, _, _, events := executor.GetProgress()
			var found string
			for _, ev := range events {
				if ev.Step == "backup_destination" {
					found = ev.Status + " " + ev.Message
				}
			}
			if !strings.Contains(found, tc.want) || strings.Contains(found, "Sftp-Parola-99") {
				t.Fatalf("olay: %q", found)
			}
			if (tc.code == 0) == strings.HasPrefix(found, "warning") {
				t.Fatalf("durum: %q", found)
			}
		})
	}
	// If SFTP was not chosen, the step does nothing.
	docker := &destDocker{fakeDocker: newFakeDocker()}
	executor, _, _, _, _ := deployExecutor(t, docker.fakeDocker)
	p, _ := backupPlan(t, DeploymentSingleHost, ColdTierSpec{}, BackupLocationSpec{})
	if err := executor.stepBackupDestination(context.Background(), p); err != nil || len(docker.stdins) != 0 {
		t.Fatalf("SFTP yokken: %v %d", err, len(docker.stdins))
	}
}

// The wizard UI asks for the backup location; the SFTP password and private key are secret fields (deleted after the preview) and do not enter the browser draft.
func TestSetupWebAsksBackupLocation(t *testing.T) {
	html, err := WebFS.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	js, err := WebFS.ReadFile("web/setup.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="bk-location"`, `<option value="sftp">`, `id="bk-sftp-host-key"`, `id="btn-bk-sftp-check"`,
		`type="password" id="bk-sftp-password" class="secret-input"`, `id="bk-sftp-key" class="secret-input"`} {
		if !strings.Contains(string(html), want) {
			t.Errorf("index.html: %s yok", want)
		}
	}
	for _, want := range []string{"backup: backupFromForm(false)", "backup: backupFromForm(true)", "'/api/backup/sftp/check'"} {
		if !strings.Contains(string(js), want) {
			t.Errorf("setup.js: %s yok", want)
		}
	}
}

// "Check connection": when connecting without a fingerprint, the fingerprint presented by the server is returned (for confirmation); the connection is made with the confirmed fingerprint and the backups
// in the folder are reported. A wrong password is an access error; the password does not appear in the response.
func TestProbeBackupSFTPAndHandler(t *testing.T) {
	srv := sftptest.Start(t, "qs", "Sftp-Parola-99")
	dir := t.TempDir()
	spec := BackupLocationSpec{SFTPHost: srv.Host, SFTPPort: srv.Port, SFTPUser: "qs", SFTPPath: dir, SFTPPassword: "Sftp-Parola-99"}
	res := ProbeBackupSFTP(context.Background(), spec)
	if res.OK || res.Code != "host_key" || res.Fingerprint != srv.Fingerprint {
		t.Fatalf("onaysız: %+v", res)
	}
	spec.SFTPHostKey = res.Fingerprint
	if res := ProbeBackupSFTP(context.Background(), spec); !res.OK || res.HasBackups {
		t.Fatalf("onaylı: %+v", res)
	}
	if err := os.MkdirAll(filepath.Join(dir, "postgres"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "postgres", "qubesight-pg-20261027-100000.qsb"), []byte("QSB1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := ProbeBackupSFTP(context.Background(), spec); !res.OK || !res.HasBackups {
		t.Fatalf("klasörde yedek var: %+v", res)
	}
	bad := spec
	bad.SFTPPassword = "yanlis-parola-0"
	if res := ProbeBackupSFTP(context.Background(), bad); res.OK || res.Code != "unreachable" || strings.Contains(res.Message, "yanlis-parola-0") {
		t.Fatalf("yanlış parola: %+v", res)
	}
	invalid := spec
	invalid.SFTPPath = "goreli"
	if res := ProbeBackupSFTP(context.Background(), invalid); res.Code != "invalid" {
		t.Fatalf("geçersiz: %+v", res)
	}

	// Endpoint: same response; invalid input gives 400.
	s := &SetupServer{}
	body, _ := json.Marshal(spec)
	rec := httptest.NewRecorder()
	s.handleBackupSFTPCheck(rec, httptest.NewRequest(http.MethodPost, "/api/backup/sftp/check", bytes.NewReader(body)))
	var got BackupSFTPCheck
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || !got.OK || strings.Contains(rec.Body.String(), "Sftp-Parola-99") {
		t.Fatalf("uç nokta: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.handleBackupSFTPCheck(rec, httptest.NewRequest(http.MethodPost, "/api/backup/sftp/check", strings.NewReader(`{"sftp_host":"a_b"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("geçersiz girdi: %d", rec.Code)
	}
}
