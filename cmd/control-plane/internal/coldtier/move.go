// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"github.com/minio/minio-go/v7"
)

// Store primitives for archive moves (2.0.140, verified copy to the company S3).

// SHA256Of reads the object's version version (the topmost if empty) from start to end and returns its SHA-256 and size.
func (s *Store) SHA256Of(ctx context.Context, key, version string) (string, int64, error) {
	o, err := s.Open(ctx, key, version)
	if err != nil {
		return "", 0, err
	}
	defer o.Close()
	h := sha256.New()
	n, err := io.Copy(h, o)
	if err != nil {
		return "", n, fmt.Errorf("%s okunamadı: %w", key, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// CopyFrom writes the srcVersion version of key in the src store to this store with the SAME key (the content digest is computed while writing). The new version's ID, the source content's SHA-256 and its size are returned.
// The target's default lock is applied; the permanent retention period is given separately with SetRetentionVersion.
func (s *Store) CopyFrom(ctx context.Context, src *Store, key, srcVersion string) (dstVersion, sha string, size int64, err error) {
	o, err := src.Open(ctx, key, srcVersion)
	if err != nil {
		return "", "", 0, err
	}
	defer o.Close()
	st, err := src.StatVersion(ctx, key, srcVersion)
	if err != nil {
		return "", "", 0, err
	}
	h := sha256.New()
	info, err := s.c.PutObject(ctx, s.cfg.Bucket, key, io.TeeReader(o, h), st.Size, minio.PutObjectOptions{SendContentMd5: false})
	if err != nil {
		return "", "", 0, err
	}
	return info.VersionID, hex.EncodeToString(h.Sum(nil)), st.Size, nil
}

// SetRetentionVersion puts a lock (mode + expiry) on a specific version; if the lock is already the same or longer it does nothing.
func (s *Store) SetRetentionVersion(ctx context.Context, key, version, mode string, until time.Time) error {
	if mode == "" || until.IsZero() {
		return nil
	}
	curMode, cur, err := s.RetentionOf(ctx, key, version)
	if err == nil && curMode == mode && !cur.Before(until) {
		return nil
	}
	m := minio.RetentionMode(mode)
	u := until.UTC()
	return s.c.PutObjectRetention(ctx, s.cfg.Bucket, key, minio.PutObjectRetentionOptions{Mode: &m, RetainUntilDate: &u, VersionID: version})
}

// SetLegalHold turns the version's legal hold on/off.
func (s *Store) SetLegalHold(ctx context.Context, key, version string, on bool) error {
	st := minio.LegalHoldDisabled
	if on {
		st = minio.LegalHoldEnabled
	}
	return s.c.PutObjectLegalHold(ctx, s.cfg.Bucket, key, minio.PutObjectLegalHoldOptions{VersionID: version, Status: &st})
}

// DataVersionsOf returns the data-carrying versions of exactly this key (newest first).
func (s *Store) DataVersionsOf(ctx context.Context, key string) ([]VersionInfo, error) {
	var out []VersionInfo
	for o := range s.c.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: key, WithVersions: true}) {
		if o.Err != nil {
			return out, o.Err
		}
		if o.Key != key || o.IsDeleteMarker {
			continue
		}
		out = append(out, VersionInfo{Key: o.Key, VersionID: o.VersionID, Size: o.Size, Latest: o.IsLatest})
	}
	return out, nil
}

// Versioning is the bucket's versioning state (Enabled | Suspended | "").
func (s *Store) Versioning(ctx context.Context) (string, error) {
	v, err := s.c.GetBucketVersioning(ctx, s.cfg.Bucket)
	if err != nil {
		return "", err
	}
	return v.Status, nil
}

// RemoveVersion deletes a single version (the store rejects it if it is locked).
func (s *Store) RemoveVersion(ctx context.Context, key, version string) error {
	return s.c.RemoveObject(ctx, s.cfg.Bucket, key, minio.RemoveObjectOptions{VersionID: version})
}
