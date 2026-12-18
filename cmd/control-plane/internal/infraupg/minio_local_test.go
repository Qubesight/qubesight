// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// the compose file this release ships (what a fresh install copies) and the one a 2.0.140 install carries
func releaseCompose(t *testing.T) string { return readFile(t, "../../../../docker-compose.yml") }
func installed140Compose(t *testing.T) string {
	return readFile(t, "testdata/docker-compose.v2.0.140.yml")
}

// without puts a marker where the two local-store blocks stand, so that "everything else" can be compared byte for byte.
func without(t *testing.T, compose string) string {
	t.Helper()
	out, err := ReplaceServiceBlock(compose, "minio", "services:\n  minio:\n    x\n")
	if err != nil {
		t.Fatal(err)
	}
	out, err = ReplaceServiceBlock(out, "minio-init", "services:\n  minio-init:\n    x\n")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// THE test of finding 1: the definition of a 2.0.140 install, after the update, is the definition a fresh 2.0.141 install renders for the two services of
// the local store - and nothing else of the file moved.
func TestRenderLocalMinioFrom2_0_140EqualsTheFreshRendering(t *testing.T) {
	old, rel := installed140Compose(t), releaseCompose(t)
	r, err := RenderLocalMinioCompose(old, rel)
	if err != nil {
		t.Fatal(err)
	}
	if r.Shape != MinioShapeLegacy || !r.Changed {
		t.Fatalf("shape %q changed %v", r.Shape, r.Changed)
	}
	for _, svc := range []string{"minio", "minio-init"} {
		got, err1 := ServiceBlockText(r.Compose, svc)
		want, err2 := ServiceBlockText(rel, svc)
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		if got != want {
			t.Errorf("%s: the updated block is not the fresh rendering\n--- got\n%s\n--- want\n%s", svc, got, want)
		}
	}
	if without(t, r.Compose) != without(t, old) {
		t.Error("a line outside the two minio services changed")
	}
	// what the administrator relies on: no Console, the S3 port line, the data directory and the credentials as before
	m, _ := ServiceBlockText(r.Compose, "minio")
	for _, must := range []string{`MINIO_BROWSER: "off"`, "command: server /data\n", `${BIND_ADMIN:-127.0.0.1}:${MINIO_S3_PORT:-9000}:9000`, `${QUBESIGHT_DATA_DIR:-.}/minio_data:/data`,
		`MINIO_ROOT_USER: "${MINIO_ROOT_USER:-qubesight}"`, "MINIO_ROOT_PASSWORD:", "container_name: ${COMPOSE_PROJECT_NAME:-qubesight}_minio", `profiles: ["minio"]`} {
		if !strings.Contains(m, must) {
			t.Errorf("the new minio block lacks %q", must)
		}
	}
	for _, mustNot := range []string{"console-address", ":9001", "MINIO_CONSOLE_PORT", "Web UI"} {
		if strings.Contains(m, mustNot) {
			t.Errorf("the new minio block still has %q", mustNot)
		}
	}
	if !strings.Contains(m, MinIOTargetRef) {
		t.Error("the default image of the block is not the target")
	}
	// a second run finds the definition current and writes nothing
	r2, err := RenderLocalMinioCompose(r.Compose, rel)
	if err != nil || r2.Shape != MinioShapeCurrent || r2.Changed || r2.Compose != r.Compose {
		t.Fatalf("second render: %+v %v", r2, err)
	}
}

func TestRenderLocalMinioCurrentDefinitionIsLeftAlone(t *testing.T) {
	rel := releaseCompose(t)
	r, err := RenderLocalMinioCompose(rel, rel)
	if err != nil || r.Shape != MinioShapeCurrent || r.Changed || r.Compose != rel {
		t.Fatalf("%+v %v", r, err)
	}
}

// An edited definition is never overwritten: each hand edit that matters for the data (a changed data directory, a published port, a limit, another
// command flag, a sidecar volume) makes the step refuse.
func TestRenderLocalMinioRefusesACustomisedDefinition(t *testing.T) {
	old, rel := installed140Compose(t), releaseCompose(t)
	edits := map[string]func(string) string{
		"data dir": func(s string) string {
			return strings.Replace(s, "${QUBESIGHT_DATA_DIR:-.}/minio_data:/data", "/mnt/fast/minio:/data", 1)
		},
		"extra port": func(s string) string {
			return strings.Replace(s, `:9000" # S3 API`, `:9000" # S3 API`+"\n      - \"0.0.0.0:9100:9100\"", 1)
		},
		"memory": func(s string) string { return strings.Replace(s, "memory: 512M", "memory: 4G", 1) },
		"flag": func(s string) string {
			return strings.Replace(s, `command: server /data --console-address ":9001"`, `command: server /data --console-address ":9001" --address ":9005"`, 1)
		},
		"extra mount": func(s string) string {
			return strings.Replace(s, "      - ${QUBESIGHT_DATA_DIR:-.}/minio_data:/data\n", "      - ${QUBESIGHT_DATA_DIR:-.}/minio_data:/data\n      - /etc/minio-certs:/certs:ro\n", 1)
		},
		"init image": func(s string) string {
			return strings.Replace(s, "${MINIO_MC_IMAGE:-qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs1}", "my/mc:1", 1)
		},
	}
	for name, edit := range edits {
		changed := edit(old)
		if changed == old {
			t.Fatalf("%s: the edit did not apply", name)
		}
		if _, err := RenderLocalMinioCompose(changed, rel); !errors.Is(err, ErrMinioCustomised) {
			t.Errorf("%s: %v, want ErrMinioCustomised", name, err)
		}
	}
	// comments and blank lines are not part of the shape (a translated comment must not make an unedited block "customised")
	commented := strings.Replace(old, "    command: server /data --console-address \":9001\"", "    # my note\n\n    command: server /data --console-address \":9001\"", 1)
	if r, err := RenderLocalMinioCompose(commented, rel); err != nil || r.Shape != MinioShapeLegacy {
		t.Fatalf("a comment made the block customised: %v", err)
	}
	// a compose file without the local store is not understood either
	if _, err := RenderLocalMinioCompose("services:\n  other:\n    image: x\n", rel); !errors.Is(err, ErrMinioCustomised) {
		t.Fatalf("%v", err)
	}
}

func TestRenderLocalMinioNeedsAUsableReleaseBlock(t *testing.T) {
	old := installed140Compose(t)
	if _, err := RenderLocalMinioCompose(old, old); !errors.Is(err, ErrMinioNoReleaseBlock) { // 2.0.140's own block is not a valid release block (Console on)
		t.Fatalf("%v", err)
	}
	if _, err := RenderLocalMinioCompose(old, "services:\n  x:\n    image: y\n"); !errors.Is(err, ErrMinioNoReleaseBlock) {
		t.Fatalf("%v", err)
	}
}

func TestMinioConsoleOn(t *testing.T) {
	m140, _ := ServiceBlockText(installed140Compose(t), "minio")
	m141, _ := ServiceBlockText(releaseCompose(t), "minio")
	if !MinioConsoleOn(m140) || MinioConsoleOn(m141) {
		t.Fatalf("140 %v 141 %v", MinioConsoleOn(m140), MinioConsoleOn(m141))
	}
}

func TestSetEnvKeysChangesOnlyTheNamedPresentKeys(t *testing.T) {
	env := "# QubeSight\nQUBESIGHT_VERSION=2.0.140\n\nMINIO_IMAGE=qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs1\n# note\nMINIO_MC_IMAGE=\"qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs1\"\nBIND_ADMIN=127.0.0.1\nOTHER=a=b\n"
	kv := map[string]string{"MINIO_IMAGE": MinIOTargetRef, "MINIO_MC_IMAGE": MinIOTargetRef, "NOT_THERE": "x"}
	out, changed := SetEnvKeys(env, kv, false)
	want := "# QubeSight\nQUBESIGHT_VERSION=2.0.140\n\nMINIO_IMAGE=" + MinIOTargetRef + "\n# note\nMINIO_MC_IMAGE=" + MinIOTargetRef + "\nBIND_ADMIN=127.0.0.1\nOTHER=a=b\n"
	if out != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
	if strings.Join(changed, ",") != "MINIO_IMAGE,MINIO_MC_IMAGE" {
		t.Fatalf("changed %v", changed)
	}
	// idempotent: nothing changes the second time
	if out2, ch2 := SetEnvKeys(out, kv, false); out2 != out || len(ch2) != 0 {
		t.Fatalf("second pass changed %v", ch2)
	}
	// an absent key is added only on request, with a newline in front when the file did not end with one
	out3, ch3 := SetEnvKeys("A=1", map[string]string{"B": "2"}, true)
	if out3 != "A=1\nB=2\n" || len(ch3) != 1 {
		t.Fatalf("%q %v", out3, ch3)
	}
	// every occurrence of a duplicated key is rewritten (docker compose takes the last one)
	out4, _ := SetEnvKeys("K=1\nK=2\n", map[string]string{"K": "3"}, false)
	if out4 != "K=3\nK=3\n" {
		t.Fatalf("%q", out4)
	}
	// a key that only starts with the name is not the key
	out5, ch5 := SetEnvKeys("MINIO_IMAGE_X=1\n", map[string]string{"MINIO_IMAGE": "z"}, false)
	if out5 != "MINIO_IMAGE_X=1\n" || len(ch5) != 0 {
		t.Fatalf("%q %v", out5, ch5)
	}
	// CRLF files keep their line ends on the lines that are not touched
	out6, _ := SetEnvKeys("A=1\r\nK=1\r\n", map[string]string{"K": "2"}, false)
	if !strings.HasPrefix(out6, "A=1\r\n") {
		t.Fatalf("%q", out6)
	}
}

func TestEnvValueLastWinsAndQuotesGo(t *testing.T) {
	if v, ok := EnvValue("K=1\nK=\"2\"\n", "K"); !ok || v != "2" {
		t.Fatalf("%q %v", v, ok)
	}
	if _, ok := EnvValue("KK=1\n", "K"); ok {
		t.Fatal("prefix match")
	}
}

func TestMinioImageKnown(t *testing.T) {
	cases := map[string]bool{
		"": true, "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs1": true, "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs2": true,
		"qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs3": true, MinIOTargetRef: true,
		"qubesight/minio:RELEASE.2024-03-30T09-41-56Z": false, // the 2024 build: another on-disk format
		"minio/minio:RELEASE.2025-10-15T17-29-55Z":     false, // an upstream or user image: unknown content
		"qubesight/minio:latest":                       false, "my/minio:qs4": false,
		// Podman names the image of a running container with the registry
		"docker.io/qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs1": true, "docker.io/qubesight/minio:RELEASE.2024-03-30T09-41-56Z": false,
		"docker.io/minio/minio:RELEASE.2025-10-15T17-29-55Z": false,
	}
	for v, want := range cases {
		if got := MinioImageKnown(v); got != want {
			t.Errorf("MinioImageKnown(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestMinioLabel(t *testing.T) {
	if got := MinioLabel("qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs1"); got != "RELEASE.2025-10-15 qs1" {
		t.Fatal(got)
	}
	if got := MinioLabel(MinIOTargetRef); got != MinIOTargetLabel {
		t.Fatalf("%q != %q", got, MinIOTargetLabel)
	}
	if got := MinioLabel("docker.io/qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4"); got != MinIOTargetLabel {
		t.Fatal(got)
	}
	if MinioLabel("other:1") != "other:1" {
		t.Fatal("other references are shown as they are")
	}
}

// The recovery table (finding 2), phase by phase. The rules that must never break: before the new image can have opened the data directory the way is BACK
// (old files, old image); from the moment it may have, the way is never back automatically; a repeated rollback is the only automatic way "back" after the
// rollback began.
func TestMinioRecoveryTable(t *testing.T) {
	type row struct {
		phase  MinioPhase
		action MinioAction
		next   MinioPhase
	}
	for _, r := range []row{
		{MinioWaiting, MinioActNone, MinioAborted},
		{MinioStopping, MinioActStartOld, MinioAborted},
		{MinioSnapshotting, MinioActStartOldDropSnapshot, MinioAborted},
		{MinioSnapshotted, MinioActStartOldDropSnapshot, MinioAborted},
		{MinioDefined, MinioActRestoreOld, MinioAborted},
		{MinioStarting, MinioActStartNew, MinioSwapped},
		{MinioSwapped, MinioActKeepNew, MinioSwapped},
		{MinioRollingBack, MinioActRepeatRollback, MinioRolledBack},
		{MinioDone, MinioActNone, MinioDone},
		{MinioRolledBack, MinioActNone, MinioRolledBack},
		{MinioAborted, MinioActNone, MinioAborted},
		{"", MinioActNone, ""},
	} {
		d := MinioRecovery(r.phase)
		if d.Action != r.action || d.Next != r.next {
			t.Errorf("%q: got %s -> %s, want %s -> %s", r.phase, d.Action, d.Next, r.action, r.next)
		}
		if d.Action != MinioActNone && (d.TR == "" || d.EN == "") {
			t.Errorf("%q: the decision has no text in both languages", r.phase)
		}
	}
	// the new image may have run from `starting` on: no phase from there offers a way back to the old files by itself (only an explicit rollback does)
	for _, p := range []MinioPhase{MinioStarting, MinioSwapped} {
		if a := MinioRecovery(p).Action; a == MinioActRestoreOld || a == MinioActStartOld || a == MinioActStartOldDropSnapshot {
			t.Errorf("%s must not go back by itself (%s)", p, a)
		}
	}
	// and before `starting` no phase starts the new image
	for _, p := range []MinioPhase{MinioWaiting, MinioStopping, MinioSnapshotting, MinioSnapshotted, MinioDefined} {
		if MinioRecovery(p).Action == MinioActStartNew {
			t.Errorf("%s starts the new image by itself", p)
		}
	}
}

func TestMinioPhaseOpen(t *testing.T) {
	for _, p := range []MinioPhase{MinioWaiting, MinioStopping, MinioSnapshotting, MinioSnapshotted, MinioDefined, MinioStarting, MinioSwapped, MinioRollingBack} {
		if !p.Open() {
			t.Errorf("%s must be open", p)
		}
	}
	for _, p := range []MinioPhase{"", MinioDone, MinioRolledBack, MinioAborted} {
		if p.Open() {
			t.Errorf("%q must be terminal", p)
		}
	}
}

func TestMinioLocalBlockTextsAreBilingual(t *testing.T) {
	for _, c := range []string{"minio_not_running", "minio_customised", "minio_env_image", "minio_data_path", "minio_no_image", "minio_cold_other", "minio_restore", "minio_busy",
		"minio_journal_open", "minio_external", "minio_unknown_format", "minio_no_release"} {
		tx := MinioLocalBlockText(c, "x")
		if tx.TR == "" || tx.EN == "" || strings.HasPrefix(tx.EN, "MinIO: "+c) {
			t.Errorf("%s: %+v", c, tx)
		}
		if tx.TR == tx.EN {
			t.Errorf("%s: the Turkish and the English text are the same", c)
		}
	}
	if tx := MinioLocalBlockText("zz", "d"); !strings.Contains(tx.EN, "zz") {
		t.Fatal("an unknown code still says something")
	}
}

func writeFakeImageTar(t *testing.T, path string, tags []string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	m, _ := json.Marshal([]map[string]any{{"Config": "blobs/sha256/abc", "RepoTags": tags}})
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(m))}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write(m)
	_ = tw.Close()
}

func TestReadTarRepoTagsAndChecksumLine(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "minio.tar")
	writeFakeImageTar(t, p, []string{MinIOTargetRef})
	tags, err := ReadTarRepoTags(p)
	if err != nil || len(tags) != 1 || tags[0] != MinIOTargetRef {
		t.Fatalf("tags=%v err=%v", tags, err)
	}
	if _, err := ReadTarRepoTags(filepath.Join(dir, "missing.tar")); err == nil {
		t.Fatal("a missing archive must be an error")
	}
	hex := strings.Repeat("ab", 32)
	sums := hex + "  other.tar\n" + strings.ToUpper(hex[:32]) + hex[32:] + " *minio.tar\nnot a line\n"
	if got, ok := SHA256SumOf(sums, "minio.tar"); !ok || got != hex {
		t.Fatalf("got %q %v", got, ok)
	}
	if _, ok := SHA256SumOf(sums, "absent.tar"); ok {
		t.Fatal("a file without a line has no checksum")
	}
}
