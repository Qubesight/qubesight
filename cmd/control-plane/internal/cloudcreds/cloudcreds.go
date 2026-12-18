// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package cloudcreds is for accessing S3 with a cloud identity (without a static key). On AWS the product uses the server's role (EC2 instance profile):
// the credentials come from the AWS SDK's default chain (environment variables, shared config, web identity, ECS, EC2 IMDSv2)
// and renew themselves before they expire. No key is written to disk or to PostgreSQL.
//
// For access to IMDSv2 from a container the instance's "hop limit" value must be at least 2, for example (the CloudFormation template and the AMI set this).
package cloudcreds

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// AuthIAM is the setting value that says storage access is done with the cloud identity (AWS: the instance role).
const AuthIAM = "iam"

// Creds is the temporary credential used in signing.
type Creds struct {
	AccessKey    string
	SecretKey    string
	SessionToken string
	Expires      time.Time // if zero, never expires
}

// Source provides the credential (from the cache on every call; renewed when the expiry approaches).
type Source func(ctx context.Context) (Creds, error)

var (
	mu      sync.Mutex
	sources = map[string]*awsSource{}
	// loadConfig is replaced in tests.
	loadConfig = func(ctx context.Context, region string) (aws.Config, error) {
		return awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	}
)

type awsSource struct {
	cache *aws.CredentialsCache
}

// AWS returns the shared credential source for the region (one cache per process; IMDS is not called on every request).
func AWS(region string) (Source, error) {
	if region == "" {
		region = "us-east-1"
	}
	mu.Lock()
	defer mu.Unlock()
	if s, ok := sources[region]; ok {
		return s.get, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg, err := loadConfig(ctx, region)
	if err != nil {
		return nil, err
	}
	if cfg.Credentials == nil {
		return nil, errors.New("AWS kimlik zinciri boş")
	}
	s := &awsSource{cache: aws.NewCredentialsCache(cfg.Credentials)}
	sources[region] = s
	return s.get, nil
}

func (s *awsSource) get(ctx context.Context) (Creds, error) {
	v, err := s.cache.Retrieve(ctx)
	if err != nil {
		return Creds{}, err
	}
	c := Creds{AccessKey: v.AccessKeyID, SecretKey: v.SecretAccessKey, SessionToken: v.SessionToken}
	if v.CanExpire {
		c.Expires = v.Expires
	}
	return c, nil
}

// MinIO converts the source into minio-go's credential provider.
func MinIO(src Source) *credentials.Credentials {
	return credentials.New(&minioProvider{src: src})
}

type minioProvider struct {
	src Source
	mu  sync.Mutex
	exp time.Time
}

// Retrieve is minio-go's interface (context-free): the IMDS call is limited to a short time.
func (p *minioProvider) Retrieve() (credentials.Value, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := p.src(ctx)
	if err != nil {
		return credentials.Value{}, err
	}
	p.mu.Lock()
	p.exp = c.Expires
	p.mu.Unlock()
	return credentials.Value{AccessKeyID: c.AccessKey, SecretAccessKey: c.SecretKey, SessionToken: c.SessionToken, SignerType: credentials.SignatureV4}, nil
}

// IsExpired: it is renewed if less than 5 minutes remain to the expiry (the AWS SDK cache uses the same margin).
func (p *minioProvider) IsExpired() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exp.IsZero() {
		return true // the source is asked on every request; the source returns from its own cache
	}
	return time.Now().Add(5 * time.Minute).After(p.exp)
}
