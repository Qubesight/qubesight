// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/qubesight/control-plane/internal/cloudcreds"
)

// Store is access to the locked bucket.
type Store struct {
	cfg Config
	c   *minio.Client
}

// Open sets up the client from the setting (does not open a network connection).
func Open(cfg Config) (*Store, error) {
	cfg = cfg.Normalize()
	creds := credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, "")
	if cfg.UsesIAM() {
		src, err := cloudcreds.AWS(cfg.Region)
		if err != nil {
			return nil, fmt.Errorf("bulut kimliği (örnek rolü) alınamadı: %w", err)
		}
		creds = cloudcreds.MinIO(src)
	}
	tr, err := TransportWithCA(cfg.Secure, cfg.CAPEM)
	if err != nil {
		return nil, err
	}
	c, err := minio.New(HostForClient(cfg.Endpoint, cfg.Secure), &minio.Options{Creds: creds, Secure: cfg.Secure, Region: cfg.Region, Transport: tr})
	if err != nil {
		return nil, err
	}
	return &Store{cfg: cfg, c: c}, nil
}

// HostForClient drops the scheme's default port from the address (s3.us-east-1.amazonaws.com:443 -> s3.us-east-1.amazonaws.com): so that the AWS endpoint
// is recognized (virtual-host addressing, signing) and the ClickHouse address is in AWS form. Other addresses do not change.
func HostForClient(endpoint string, secure bool) string {
	if secure {
		return strings.TrimSuffix(endpoint, ":443")
	}
	return strings.TrimSuffix(endpoint, ":80")
}

// lockMode is the minio equivalent of the setting's lock mode.
func (s *Store) lockMode() minio.RetentionMode {
	if s.cfg.ObjectLockMode() == LockGovernance {
		return minio.Governance
	}
	return minio.Compliance
}

// LockInfo is the lock status of the bucket.
type LockInfo struct {
	Exists      bool   `json:"exists"`
	LockEnabled bool   `json:"lock_enabled"`
	Mode        string `json:"mode"`  // COMPLIANCE beklenir
	Years       int    `json:"years"` // default lock duration (years)
	Days        int    `json:"days"`  // if given in days
}

// ErrNotLocked: the bucket exists but object lock is off (cannot be enabled afterwards: an S3 rule; a new bucket is required).
var ErrNotLocked = errors.New("bucket'ta nesne kilidi (Object Lock) devre dışı; kilit sonradan açılamaz, yeni bir bucket adı verin")

// Inspect reads the bucket's existence and its lock setting.
func (s *Store) Inspect(ctx context.Context) (LockInfo, error) {
	var li LockInfo
	ok, err := s.c.BucketExists(ctx, s.cfg.Bucket)
	if err != nil {
		return li, fmt.Errorf("depoya erişilemedi: %w", err)
	}
	if !ok {
		return li, nil
	}
	li.Exists = true
	en, mode, val, unit, err := s.c.GetObjectLockConfig(ctx, s.cfg.Bucket)
	if err != nil {
		if strings.Contains(err.Error(), "Object Lock configuration does not exist") {
			return li, nil
		}
		return li, err
	}
	li.LockEnabled = en == "Enabled"
	if mode != nil {
		li.Mode = string(*mode)
	}
	if val != nil && unit != nil {
		if *unit == minio.Years {
			li.Years = int(*val)
		} else {
			li.Days = int(*val)
		}
	}
	return li, nil
}

// TotalDays is the default lock expressed in days.
func (li LockInfo) TotalDays() int { return li.Years*365 + li.Days }

// Ensure sets up the locked bucket (if absent) and makes the default lock the setting's mode (COMPLIANCE; GOVERNANCE in trial) + block lock (BlockLockDays days). The default lock applies only
// to the 10-minute block files; the long retention (ColdYears) is given per object after the daily files are written (a lock can be extended,
// not shortened). The year-based default of old versions is brought down to days: the locks of existing objects do not change.
func (s *Store) Ensure(ctx context.Context) (LockInfo, error) {
	li, err := s.Inspect(ctx)
	if err != nil {
		return li, err
	}
	if !li.Exists {
		if err := s.c.MakeBucket(ctx, s.cfg.Bucket, minio.MakeBucketOptions{Region: s.cfg.Region, ObjectLocking: true}); err != nil {
			return li, fmt.Errorf("kilitli bucket oluşturulamadı: %w", err)
		}
		li.Exists, li.LockEnabled = true, true
	} else if !li.LockEnabled {
		return li, ErrNotLocked
	}
	days := int(s.cfg.BlockLock() / (24 * time.Hour))
	if li.Mode != string(s.lockMode()) || li.Years != 0 || li.Days != days {
		mode, unit, val := s.lockMode(), minio.Days, uint(days)
		if err := s.c.SetObjectLockConfig(ctx, s.cfg.Bucket, &mode, &val, &unit); err != nil {
			return li, fmt.Errorf("kilit süresi ayarlanamadı: %w", err)
		}
	}
	return s.Inspect(ctx)
}

// EnsureLike creates the bucket (if absent) as a locked, versioned bucket whose default retention equals want (the lock setting READ from another store:
// a move target must be a copy of the source, not of what the settings say today). A bucket that exists but is not locked is refused (ErrNotLocked).
func (s *Store) EnsureLike(ctx context.Context, want LockInfo) (LockInfo, error) {
	li, err := s.Inspect(ctx)
	if err != nil {
		return li, err
	}
	if !li.Exists {
		if err := s.c.MakeBucket(ctx, s.cfg.Bucket, minio.MakeBucketOptions{Region: s.cfg.Region, ObjectLocking: true}); err != nil {
			return li, fmt.Errorf("kilitli bucket oluşturulamadı: %w", err)
		}
		li.Exists, li.LockEnabled = true, true
	} else if !li.LockEnabled {
		return li, ErrNotLocked
	}
	if want.Mode != "" && (li.Mode != want.Mode || li.Years != want.Years || li.Days != want.Days) {
		mode := minio.RetentionMode(want.Mode)
		unit, val := minio.Days, uint(want.Days)
		if want.Years > 0 {
			unit, val = minio.Years, uint(want.Years)
		}
		if val > 0 {
			if err := s.c.SetObjectLockConfig(ctx, s.cfg.Bucket, &mode, &val, &unit); err != nil {
				return li, fmt.Errorf("kilit süresi ayarlanamadı: %w", err)
			}
		}
	}
	return s.Inspect(ctx)
}

// ExtendRetention extends the lock of the object (its latest version) to until; if the lock is already later than until it does nothing. A COMPLIANCE lock cannot be shortened.
func (s *Store) ExtendRetention(ctx context.Context, key string, until time.Time) (time.Time, error) {
	mode, cur, err := s.Retention(ctx, key)
	if err != nil {
		return cur, err
	}
	if mode == string(s.lockMode()) && !cur.Before(until) {
		return cur, nil
	}
	m, u := s.lockMode(), until.UTC().Truncate(time.Second).Add(time.Second)
	if err := s.c.PutObjectRetention(ctx, s.cfg.Bucket, key, minio.PutObjectRetentionOptions{Mode: &m, RetainUntilDate: &u}); err != nil {
		return cur, err
	}
	return u, nil
}

// RemoveExpired deletes all versions of the key (the lock must have expired; if not, the store rejects it and an error is returned). The number of deleted versions is returned.
func (s *Store) RemoveExpired(ctx context.Context, key string) (int, error) {
	n := 0
	for o := range s.c.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: key, WithVersions: true}) {
		if o.Err != nil {
			return n, o.Err
		}
		if o.Key != key {
			continue
		}
		if err := s.c.RemoveObject(ctx, s.cfg.Bucket, key, minio.RemoveObjectOptions{VersionID: o.VersionID}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// PutJSON writes a small JSON object (the bucket's default lock is applied).
func (s *Store) PutJSON(ctx context.Context, key string, v any) error {
	_, err := s.PutJSONVersion(ctx, key, v)
	return err
}

// PutJSONVersion is the variant of PutJSON that also returns the ID of the version written (this write's version, even if another writer got in between).
func (s *Store) PutJSONVersion(ctx context.Context, key string, v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	info, err := s.c.PutObject(ctx, s.cfg.Bucket, key, bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{ContentType: "application/json", SendContentMd5: true})
	if err != nil {
		return "", err
	}
	return info.VersionID, nil
}

// Put writes the object from the reader (the bucket's default lock is applied) and returns the new version's ID. size is -1 if unknown. Writes a NEW VERSION over an existing key (versions are preserved):
// the caller uses it only on the restore path where the key is not in the store or the pinned version has been lost.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) (version string, err error) {
	info, err := s.c.PutObject(ctx, s.cfg.Bucket, key, r, size, minio.PutObjectOptions{ContentType: contentType, SendContentMd5: size >= 0})
	if err != nil {
		return "", err
	}
	return info.VersionID, nil
}

// GetJSON reads a JSON object; found=false if it does not exist.
func (s *Store) GetJSON(ctx context.Context, key string, v any) (found bool, err error) {
	o, err := s.c.GetObject(ctx, s.cfg.Bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return false, err
	}
	defer o.Close()
	b, err := io.ReadAll(io.LimitReader(o, 4<<20))
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return false, nil
		}
		return false, err
	}
	return true, json.Unmarshal(b, v)
}

// Open reads the object's content (that of version if given); the caller closes it. For the daily file copies going to the backup (SFTP):
// the version recorded by the product is read, not one that was overwritten or hidden.
func (s *Store) Open(ctx context.Context, key, version string) (io.ReadCloser, error) {
	o, err := s.c.GetObject(ctx, s.cfg.Bucket, key, minio.GetObjectOptions{VersionID: version})
	if err != nil {
		return nil, err
	}
	if _, err := o.Stat(); err != nil {
		o.Close()
		return nil, err
	}
	return o, nil
}

// Exists reports whether the object exists.
func (s *Store) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.c.StatObject(ctx, s.cfg.Bucket, key, minio.StatObjectOptions{})
	if err == nil {
		return true, nil
	}
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		return false, nil
	}
	return false, err
}

// Retention reads the object's lock mode and expiry.
func (s *Store) Retention(ctx context.Context, key string) (mode string, until time.Time, err error) {
	m, u, err := s.c.GetObjectRetention(ctx, s.cfg.Bucket, key, "")
	if err != nil {
		return "", time.Time{}, err
	}
	if m != nil {
		mode = string(*m)
	}
	if u != nil {
		until = *u
	}
	return mode, until, nil
}

// RetentionOf is the variant of Retention that accepts a version: if version is empty, the topmost version.
func (s *Store) RetentionOf(ctx context.Context, key, version string) (mode string, until time.Time, err error) {
	m, u, err := s.c.GetObjectRetention(ctx, s.cfg.Bucket, key, version)
	if err != nil {
		return "", time.Time{}, err
	}
	if m != nil {
		mode = string(*m)
	}
	if u != nil {
		until = *u
	}
	return mode, until, nil
}

// ObjectCheck is whether the pinned version of an object is currently visible IN THE STORE (the final check for dropping from hot).
type ObjectCheck struct {
	Size  int64
	Mode  string    // lock mode (empty: no lock)
	Until time.Time // lock expiry
}

// StatVersion looks up the object's version version (the topmost if empty) in the store: an error if the version does not exist/cannot be read; if it exists and its lock information can be read, ObjectCheck is returned.
func (s *Store) StatVersion(ctx context.Context, key, version string) (ObjectCheck, error) {
	info, err := s.c.StatObject(ctx, s.cfg.Bucket, key, minio.StatObjectOptions{VersionID: version})
	if err != nil {
		return ObjectCheck{}, err
	}
	mode, until, err := s.RetentionOf(ctx, key, version)
	if err != nil {
		return ObjectCheck{}, err
	}
	return ObjectCheck{Size: info.Size, Mode: mode, Until: until}, nil
}

// ProbeImmutable tests that the lock really works: it writes a small test object and tries to delete it; the deletion must be REJECTED.
// The test object stays for the lock duration (deliberately: the test itself is the proof).
func (s *Store) ProbeImmutable(ctx context.Context, now time.Time) (string, error) {
	key := fmt.Sprintf("probes/v1/%s.json", now.UTC().Format("20060102T150405.000Z"))
	if err := s.PutJSON(ctx, key, map[string]any{"probe": "qubesight", "at": now.UTC()}); err != nil {
		return key, fmt.Errorf("sınama nesnesi yazılamadı: %w", err)
	}
	st, err := s.c.StatObject(ctx, s.cfg.Bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return key, err
	}
	err = s.c.RemoveObject(ctx, s.cfg.Bucket, key, minio.RemoveObjectOptions{VersionID: st.VersionID, GovernanceBypass: true})
	if err == nil {
		return key, errors.New("kilitli depo SİLMEYE İZİN VERDİ: nesne kilidi çalışmıyor")
	}
	return key, nil
}

// List returns the object names under the prefix (at most limit).
func (s *Store) List(ctx context.Context, prefix string, limit int) ([]string, error) {
	var out []string
	for o := range s.c.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return out, o.Err
		}
		out = append(out, o.Key)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// Usage is the number of objects under the prefix and their total bytes.
func (s *Store) Usage(ctx context.Context, prefix string) (objects int, bytes int64, err error) {
	for o := range s.c.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return objects, bytes, o.Err
		}
		objects++
		bytes += o.Size
	}
	return objects, bytes, nil
}

// ObjectState is the version state of a key.
type ObjectState struct {
	Latest       string   // latest version (may be a delete marker)
	LatestMarker bool     // the latest version is a delete marker: the file is hidden
	Markers      []string // all delete markers
	Versions     int      // number of real (data-carrying) versions
}

// ScanStates returns the version state of every key under the prefix (including delete markers).
func (s *Store) ScanStates(ctx context.Context, prefix string) (map[string]*ObjectState, error) {
	out := map[string]*ObjectState{}
	for o := range s.c.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true, WithVersions: true}) {
		if o.Err != nil {
			return out, o.Err
		}
		st := out[o.Key]
		if st == nil {
			st = &ObjectState{}
			out[o.Key] = st
		}
		if o.IsLatest {
			st.Latest, st.LatestMarker = o.VersionID, o.IsDeleteMarker
		}
		if o.IsDeleteMarker {
			st.Markers = append(st.Markers, o.VersionID)
		} else {
			st.Versions++
		}
	}
	return out, nil
}

// LatestVersion is the key's latest (visible) version.
func (s *Store) LatestVersion(ctx context.Context, key string) (string, error) {
	st, err := s.c.StatObject(ctx, s.cfg.Bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return "", err
	}
	return st.VersionID, nil
}

// RemoveMarkers removes the key's delete markers (allowed in a locked bucket; the hidden version becomes visible again).
func (s *Store) RemoveMarkers(ctx context.Context, key string, markers []string) error {
	for _, v := range markers {
		if err := s.c.RemoveObject(ctx, s.cfg.Bucket, key, minio.RemoveObjectOptions{VersionID: v}); err != nil {
			return err
		}
	}
	return nil
}

// RestoreVersion makes an old version of the key the latest version again by copying it server-side (for a locked file that was overwritten:
// the foreign version is also locked and cannot be deleted; reads see the original content again). The new version's ID is returned.
func (s *Store) RestoreVersion(ctx context.Context, key, version string) (string, error) {
	info, err := s.c.ComposeObject(ctx, minio.CopyDestOptions{Bucket: s.cfg.Bucket, Object: key},
		minio.CopySrcOptions{Bucket: s.cfg.Bucket, Object: key, VersionID: version})
	if err != nil {
		return "", err
	}
	return info.VersionID, nil
}

// URL is the object/pattern address for ClickHouse's s3() function.
func (s *Store) URL(key string) string {
	scheme := "http"
	if s.cfg.Secure {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s/%s/%s", scheme, HostForClient(s.cfg.Endpoint, s.cfg.Secure), s.cfg.Bucket, key)
}

// Config is the setting in use.
func (s *Store) Config() Config { return s.cfg }
