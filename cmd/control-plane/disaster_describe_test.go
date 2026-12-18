// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"archive/tar"

	"bytes"
	"compress/gzip"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"

	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/backupdest/sftptest"
	"github.com/qubesight/control-plane/internal/backupkey"

	"github.com/qubesight/control-plane/internal/recovery"
)

// testPGArchive produces a database-less settings backup (.qsb): only the system_settings table and the given manifest.
func testPGArchive(t *testing.T, key []byte, settings map[string]any, man backup.Manifest) []byte {
	t.Helper()
	names := make([]string, 0, len(settings))
	for k := range settings {
		names = append(names, k)
	}
	sort.Strings(names)
	var rows bytes.Buffer
	for _, k := range names {
		b, err := json.Marshal(map[string]any{"key": k, "value": settings[k], "updated_at": "2026-10-27T10:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		rows.Write(append(b, '\n'))
	}
	sum := sha256.Sum256(rows.Bytes())
	man.Format, man.Version, man.CreatedAt = "qubesight-pg-backup", backup.FormatVersion, time.Now().UTC()
	man.Tables = []backup.TableInfo{{Name: "system_settings", Rows: int64(len(names)), SHA256: hex.EncodeToString(sum[:]), Bytes: int64(rows.Len())}}
	man.Rows = int64(len(names))
	var out bytes.Buffer
	enc, err := backup.Encrypt(&out, key)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(enc)
	tw := tar.NewWriter(gz)
	mb, _ := json.Marshal(man)
	for _, f := range []struct {
		name string
		data []byte
	}{{"tables/system_settings.ndjson", rows.Bytes()}, {"manifest.json", mb}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o600, Size: int64(len(f.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []io.Closer{tw, gz, enc} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

// captureStdout collects fn's standard output.
func captureStdout(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan []byte)
	go func() { b, _ := io.ReadAll(r); done <- b }()
	code := fn()
	w.Close()
	os.Stdout = old
	return string(<-done), code
}

type describeEnv struct {
	opts disasterOpts
	dir  string
	key  []byte
}

// newDescribeEnv: an in-process SFTP server, a key definition sealed with the backup passphrase (source version 2.0.3).
func newDescribeEnv(t *testing.T) describeEnv {
	t.Helper()
	srv := sftptest.Start(t, "qs", "sftp-parola")
	dir := t.TempDir()
	desc, key, err := backupkey.New("dogru-parola-123", "")
	if err != nil {
		t.Fatal(err)
	}
	desc.Escrow, err = backupkey.Seal(key, recovery.Bundle{Format: recovery.Format, SourceVersion: "2.0.3", SourceHost: "lab10", Env: map[string]string{"GUARDIUM_SECRET_KEY": "kaynak-anahtar-123"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(desc)
	for path, data := range map[string][]byte{backupkey.FileName(desc.KeyID): b} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o := disasterOpts{source: backupdest.MethodSFTP, check: true, describe: true, hostAddrs: "127.0.0.1 192.0.2.10",
		sftp: backupdest.SFTPConfig{Host: srv.Host, Port: srv.Port, User: srv.User, Password: srv.Password, Path: dir, HostKey: srv.Fingerprint}}
	return describeEnv{opts: o, dir: dir, key: key}
}

func (e describeEnv) put(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(e.dir, "postgres"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "postgres", name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func describeSettings(profileUI int) map[string]any {
	return map[string]any{
		// This server (192.0.2.10) is lab10 in the definition; the other full node has no REST port: not counted as up -> first to return.
		"cluster_spec": map[string]any{"nodes": []map[string]any{
			{"name": "lab10", "address": "192.0.2.10", "role": "full", "managed": false, "dir": "/opt/qubesight"},
			{"name": "node-2", "address": "192.0.2.11", "role": "full", "managed": true},
		}},
		"install_profile": map[string]any{"servers": []map[string]any{{
			"address": "192.0.2.10", "hostname": "lab10", "public_host": "192.0.2.10", "bind_public": "0.0.0.0", "timezone": "Europe/Istanbul",
			"ports":    map[string]int{"ui": profileUI, "api": 8085, "syslog": 5140, "kafka": 9092, "snmp": 162, "clickhouse_http": 8123, "clickhouse_native": 9002},
			"profiles": []string{"restore", "updater"}, "vip": "192.0.2.200/24", "tls": "on", "updated_at": "2026-10-27T09:00:00Z",
		}}},
		"gui_cluster_cert": map[string]any{"fingerprint_sha256": "AB:CD:EF", "certificate": "-----BEGIN CERTIFICATE-----", "key_enc": "x"},
	}
}
