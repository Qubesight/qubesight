// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
)

// Inventory of the locked store: taken before and after a MinIO upgrade (or rollback); the two inventories must be exactly identical
// (every version with the same ID, the same ETag/size, the same lock mode and expiry; the same delete markers; the same bucket lock setting and versioning).
// The inventory does not download object content (the ETag suffices); a content digest is computed separately for the requested sample keys (ContentDigests).

// VersionInfo is the summary of an object version.
type VersionInfo struct {
	Key          string    `json:"key"`
	VersionID    string    `json:"version_id"`
	ETag         string    `json:"etag,omitempty"`
	Size         int64     `json:"size"`
	DeleteMarker bool      `json:"delete_marker,omitempty"`
	Latest       bool      `json:"latest,omitempty"`
	Mode         string    `json:"mode,omitempty"`
	Until        time.Time `json:"until,omitempty"`
	LegalHold    bool      `json:"legal_hold,omitempty"`
}

// Inventory is all versions of the bucket and its lock setting.
type Inventory struct {
	Bucket     string                 `json:"bucket"`
	Lock       LockInfo               `json:"lock"`
	Versioning string                 `json:"versioning"`
	Versions   map[string]VersionInfo `json:"-"`
	Objects    int                    `json:"objects"` // number of versions carrying data
	Markers    int                    `json:"markers"` // number of delete markers
	Bytes      int64                  `json:"bytes"`
	Locked     int                    `json:"locked"`      // number of versions whose lock expiry is in the future
	LegalHolds int                    `json:"legal_holds"` // number of versions with legal hold on
	TakenAt    time.Time              `json:"taken_at"`
}

// BucketMissingError: the store answers but the bucket does not exist (callers that show the reason in English recognise it by type).
type BucketMissingError struct{ Bucket string }

func (e *BucketMissingError) Error() string { return fmt.Sprintf("bucket %s yok", e.Bucket) }

func versionKey(key, version string) string { return key + "\x00" + version }

// TakeInventory lists all versions of the bucket; if withLocks is set, each data version's lock mode/expiry and legal hold are also read
// (two requests per version; 8 concurrent).
func (s *Store) TakeInventory(ctx context.Context, withLocks bool) (Inventory, error) {
	inv := Inventory{Bucket: s.cfg.Bucket, Versions: map[string]VersionInfo{}, TakenAt: time.Now().UTC()}
	li, err := s.Inspect(ctx)
	if err != nil {
		return inv, err
	}
	inv.Lock = li
	if !li.Exists {
		return inv, &BucketMissingError{Bucket: s.cfg.Bucket}
	}
	vc, err := s.c.GetBucketVersioning(ctx, s.cfg.Bucket)
	if err != nil {
		return inv, fmt.Errorf("sürümleme okunamadı: %w", err)
	}
	inv.Versioning = vc.Status
	var data []VersionInfo
	for o := range s.c.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
		if o.Err != nil {
			return inv, o.Err
		}
		v := VersionInfo{Key: o.Key, VersionID: o.VersionID, ETag: strings.Trim(o.ETag, `"`), Size: o.Size, DeleteMarker: o.IsDeleteMarker, Latest: o.IsLatest}
		if v.DeleteMarker {
			inv.Markers++
			v.ETag, v.Size = "", 0
		} else {
			inv.Objects++
			inv.Bytes += o.Size
			data = append(data, v)
		}
		inv.Versions[versionKey(v.Key, v.VersionID)] = v
	}
	if !withLocks || len(data) == 0 {
		return inv, nil
	}
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
		next     = make(chan VersionInfo)
		now      = time.Now()
	)
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for v := range next {
				m, u, err := s.c.GetObjectRetention(ctx, s.cfg.Bucket, v.Key, v.VersionID)
				if err != nil && !noLockConfigured(err) {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("%s (%s) kilidi okunamadı: %w", v.Key, v.VersionID, err)
					}
					mu.Unlock()
					continue
				}
				if m != nil {
					v.Mode = string(*m)
				}
				if u != nil {
					v.Until = u.UTC()
				}
				if st, err := s.c.GetObjectLegalHold(ctx, s.cfg.Bucket, v.Key, minio.GetObjectLegalHoldOptions{VersionID: v.VersionID}); err == nil && st != nil {
					v.LegalHold = *st == minio.LegalHoldEnabled
				} else if err != nil && !noLockConfigured(err) {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("%s (%s) yasal tutma okunamadı: %w", v.Key, v.VersionID, err)
					}
					mu.Unlock()
					continue
				}
				mu.Lock()
				inv.Versions[versionKey(v.Key, v.VersionID)] = v
				if v.Until.After(now) {
					inv.Locked++
				}
				if v.LegalHold {
					inv.LegalHolds++
				}
				mu.Unlock()
			}
		}()
	}
	for _, v := range data {
		select {
		case next <- v:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(next)
	wg.Wait()
	if firstErr == nil && ctx.Err() != nil {
		firstErr = ctx.Err()
	}
	return inv, firstErr
}

// noLockConfigured: the version has no lock or legal hold at all (S3 returns this as an error).
func noLockConfigured(err error) bool {
	code := minio.ToErrorResponse(err).Code
	return code == "NoSuchObjectLockConfiguration" || code == "ObjectLockConfigurationNotFoundError" ||
		strings.Contains(err.Error(), "does not have a ObjectLock configuration")
}

// Diff compares after with before: every version in before must be identical in after, and the bucket lock setting and versioning must not change.
// If allowNew is false, extra versions in after also count as a difference (nothing must be written to the store during an upgrade). At most limit differences are returned.
func (before Inventory) Diff(after Inventory, allowNew bool, limit int) []string {
	var out []string
	add := func(f string, a ...any) {
		if limit <= 0 || len(out) < limit {
			out = append(out, fmt.Sprintf(f, a...))
		}
	}
	if before.Lock != after.Lock {
		add("bucket kilit ayarı değişti: %+v → %+v", before.Lock, after.Lock)
	}
	if before.Versioning != after.Versioning {
		add("sürümleme değişti: %q → %q", before.Versioning, after.Versioning)
	}
	keys := make([]string, 0, len(before.Versions))
	for k := range before.Versions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b := before.Versions[k]
		a, ok := after.Versions[k]
		switch {
		case !ok:
			add("sürüm kayıp: %s (%s)", b.Key, b.VersionID)
		case a.DeleteMarker != b.DeleteMarker || a.ETag != b.ETag || a.Size != b.Size:
			add("sürüm içeriği değişti: %s (%s) etag %s/%d → %s/%d", b.Key, b.VersionID, b.ETag, b.Size, a.ETag, a.Size)
		case a.Mode != b.Mode || !a.Until.Equal(b.Until):
			add("kilit değişti: %s (%s) %s %s → %s %s", b.Key, b.VersionID, b.Mode, b.Until.Format(time.RFC3339), a.Mode, a.Until.Format(time.RFC3339))
		case a.LegalHold != b.LegalHold:
			add("yasal tutma değişti: %s (%s) %v → %v", b.Key, b.VersionID, b.LegalHold, a.LegalHold)
		case !allowNew && a.Latest != b.Latest:
			add("en son sürüm değişti: %s (%s)", b.Key, b.VersionID)
		}
	}
	if !allowNew {
		for k, a := range after.Versions {
			if _, ok := before.Versions[k]; !ok {
				add("yeni sürüm belirdi: %s (%s)", a.Key, a.VersionID)
			}
		}
	}
	return out
}

// ContentDigests computes the SHA-256 digest of the given keys (latest version) by downloading them.
func (s *Store) ContentDigests(ctx context.Context, keys []string) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range keys {
		o, err := s.c.GetObject(ctx, s.cfg.Bucket, k, minio.GetObjectOptions{})
		if err != nil {
			return out, err
		}
		h := sha256.New()
		_, err = io.Copy(h, o)
		o.Close()
		if err != nil {
			return out, fmt.Errorf("%s okunamadı: %w", k, err)
		}
		out[k] = hex.EncodeToString(h.Sum(nil))
	}
	return out, nil
}

// SampleKeys picks at most n keys from the inventory to take a content digest of (one from each prefix first; the latest versions that carry data).
func (inv Inventory) SampleKeys(n int) []string {
	var latest []string
	for _, v := range inv.Versions {
		if v.Latest && !v.DeleteMarker {
			latest = append(latest, v.Key)
		}
	}
	sort.Strings(latest)
	seen := map[string]bool{}
	var out []string
	for _, k := range latest {
		p := k
		if i := strings.Index(k, "/"); i > 0 {
			p = k[:i]
		}
		if !seen[p] && len(out) < n {
			seen[p] = true
			out = append(out, k)
		}
	}
	for i := 0; len(out) < n && i < len(latest); i += 1 + len(latest)/(n+1) {
		if !contains(out, latest[i]) {
			out = append(out, latest[i])
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
