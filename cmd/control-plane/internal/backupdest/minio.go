// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package backupdest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/qubesight/control-plane/internal/cloudcreds"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// MinIOConfig is the backup destination in the locked store (the cold tier's bucket; backups live under Prefix).
type MinIOConfig struct {
	Endpoint  string // host:port
	Secure    bool
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string
	Prefix    string // e.g. "backups/"
	// IAM: keyless, uses the server's cloud identity (AWS instance role). LockMode: object lock mode (empty = COMPLIANCE; GOVERNANCE for trials only).
	IAM      bool
	LockMode string
	// CAPEM: the CA that signs the https endpoint's certificate (public certificate); if empty, only the system roots. Normal verification with the system roots + this CA.
	CAPEM string
}

// BackupPrefix is the prefix of the settings backups in the locked store (activity data lives under activity/ and daily/).
const BackupPrefix = "backups/"

type minioDest struct {
	cfg MinIOConfig
	c   *minio.Client
}

// OpenMinIO builds the client (it does not open a network connection).
func OpenMinIO(c MinIOConfig) (Destination, error) {
	if c.Endpoint == "" || c.Bucket == "" || (c.AccessKey == "" && !c.IAM) {
		return nil, errors.New("kilitli depo ayarı eksik (adres, bucket, erişim anahtarı)")
	}
	if c.Region == "" {
		c.Region = "us-east-1"
	}
	if c.Prefix == "" {
		c.Prefix = BackupPrefix
	}
	if !strings.HasSuffix(c.Prefix, "/") {
		c.Prefix += "/"
	}
	creds := credentials.NewStaticV4(c.AccessKey, c.SecretKey, "")
	if c.IAM {
		src, err := cloudcreds.AWS(c.Region)
		if err != nil {
			return nil, fmt.Errorf("bulut kimliği (örnek rolü) alınamadı: %w", err)
		}
		creds = cloudcreds.MinIO(src)
	}
	endpoint := c.Endpoint
	if c.Secure {
		endpoint = strings.TrimSuffix(endpoint, ":443")
	}
	tr, err := coldtier.TransportWithCA(c.Secure, c.CAPEM)
	if err != nil {
		return nil, err
	}
	cl, err := minio.New(endpoint, &minio.Options{Creds: creds, Secure: c.Secure, Region: c.Region, Transport: tr})
	if err != nil {
		return nil, err
	}
	return &minioDest{cfg: c, c: cl}, nil
}

func (d *minioDest) Method() string { return MethodMinIO }

func (d *minioDest) Describe() string {
	scheme := "http"
	if d.cfg.Secure {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s/%s/%s", scheme, d.cfg.Endpoint, d.cfg.Bucket, d.cfg.Prefix)
}

func (d *minioDest) object(key string) (string, error) {
	k, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	return d.cfg.Prefix + k, nil
}

// Put: if lockUntil is given, the object is locked in COMPLIANCE mode until that time (no one, including the store administrator, can delete or modify it).
func (d *minioDest) Put(ctx context.Context, key string, r io.Reader, size int64, lockUntil time.Time) error {
	obj, err := d.object(key)
	if err != nil {
		return err
	}
	opts := minio.PutObjectOptions{ContentType: "application/octet-stream", SendContentMd5: true}
	if !lockUntil.IsZero() {
		u := lockUntil.UTC().Truncate(time.Second).Add(time.Second)
		opts.Mode = minio.Compliance
		if strings.EqualFold(d.cfg.LockMode, "GOVERNANCE") {
			opts.Mode = minio.Governance
		}
		opts.RetainUntilDate = u
	}
	_, err = d.c.PutObject(ctx, d.cfg.Bucket, obj, r, size, opts)
	return err
}

func (d *minioDest) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := d.object(key)
	if err != nil {
		return nil, err
	}
	if _, err := d.c.StatObject(ctx, d.cfg.Bucket, obj, minio.StatObjectOptions{}); err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return d.c.GetObject(ctx, d.cfg.Bucket, obj, minio.GetObjectOptions{})
}

func (d *minioDest) List(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	for o := range d.c.ListObjects(ctx, d.cfg.Bucket, minio.ListObjectsOptions{Prefix: d.cfg.Prefix + prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		out = append(out, Object{Key: strings.TrimPrefix(o.Key, d.cfg.Prefix), Size: o.Size, Modified: o.LastModified.UTC()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// Delete deletes all versions of the object; if the lock has not expired it returns ErrLocked (no delete marker is left: since the bucket is versioned, a keyless
// delete only hides the object and the data remains; that is why it is deleted version by version).
func (d *minioDest) Delete(ctx context.Context, key string) error {
	obj, err := d.object(key)
	if err != nil {
		return err
	}
	for o := range d.c.ListObjects(ctx, d.cfg.Bucket, minio.ListObjectsOptions{Prefix: obj, WithVersions: true}) {
		if o.Err != nil {
			return o.Err
		}
		if o.Key != obj {
			continue
		}
		if err := d.c.RemoveObject(ctx, d.cfg.Bucket, obj, minio.RemoveObjectOptions{VersionID: o.VersionID}); err != nil {
			code := minio.ToErrorResponse(err).Code
			if code == "AccessDenied" || code == "ObjectLocked" || strings.Contains(err.Error(), "WORM") || strings.Contains(err.Error(), "retention") {
				return ErrLocked
			}
			return err
		}
	}
	return nil
}

func (d *minioDest) Close() error { return nil }
