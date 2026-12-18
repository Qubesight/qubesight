// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package backupdest holds the destinations the PostgreSQL (settings) backup goes to. There are two methods:
//   - minio: the locked (Object Lock, COMPLIANCE) store the activity data is already written to. The backup file is written encrypted and
//     cannot be deleted or modified for the given period; both data and settings can be restored from the same store.
//   - sftp: any Linux server (SSH/SFTP). The server key is pinned by its fingerprint; files are written under a temporary name and renamed once complete.
//
// With both methods the backup files are encrypted with a key derived from the backup passphrase (internal/backupkey); someone who reaches the destination cannot read them without the passphrase.
package backupdest

import (
	"context"
	"errors"
	"io"
	"time"
)

// Methods.
const (
	MethodMinIO = "minio"
	MethodSFTP  = "sftp"
)

// Object is a file at the destination (the key is relative to the destination root).
type Object struct {
	Key      string    `json:"key"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// Destination is a backup destination. Keys are relative paths with "/" separators (e.g. "postgres/qs-20261023-0230.qsb").
type Destination interface {
	// Method is the destination's method (minio | sftp).
	Method() string
	// Describe is a short human-readable address (contains no secrets).
	Describe() string
	// Put writes the file; if lockUntil is non-zero (minio), the object is locked until that time.
	Put(ctx context.Context, key string, r io.Reader, size int64, lockUntil time.Time) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// List returns the files under a prefix (including subfolders).
	List(ctx context.Context, prefix string) ([]Object, error)
	// Delete deletes the file; for a locked object it returns ErrLocked.
	Delete(ctx context.Context, key string) error
	Close() error
}

// RangeFile is a file read with random access (range by range); its size is known when opened.
type RangeFile interface {
	io.ReaderAt
	io.Closer
	Size() int64
}

// RangeOpener is a destination that can open a file with random access without streaming it from start to end (SFTP). Large log copies are read this way in a disaster:
// ClickHouse fetches only the ranges it needs, and the whole file is never loaded into memory.
type RangeOpener interface {
	OpenRange(ctx context.Context, key string) (RangeFile, error)
}

// ErrLocked: the object's lock has not expired yet.
var ErrLocked = errors.New("nesne kilitli (kilit süresi dolmadan silinemez)")

// ErrNotFound: dosya yok.
var ErrNotFound = errors.New("dosya bulunamadı")

// cleanKey keeps the key relative and safe ("..", absolute paths and backslashes are rejected).
func cleanKey(key string) (string, error) {
	if key == "" || key[0] == '/' {
		return "", errors.New("geçersiz yedek dosya adı")
	}
	for _, part := range splitKey(key) {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("geçersiz yedek dosya adı")
		}
	}
	for _, c := range key {
		if c == '\\' || c == 0 || c == '\n' || c == '\r' {
			return "", errors.New("geçersiz yedek dosya adı")
		}
	}
	return key, nil
}

func splitKey(key string) []string {
	var out []string
	start := 0
	for i := 0; i < len(key); i++ {
		if key[i] == '/' {
			out = append(out, key[start:i])
			start = i + 1
		}
	}
	return append(out, key[start:])
}
