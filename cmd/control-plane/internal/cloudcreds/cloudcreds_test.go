// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package cloudcreds

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// The source provides the temporary credential of the AWS chain (with the session token); the minio provider carries the same value and renews it 5 minutes before the expiry.
func TestAWSSourceAndMinIOAdapter(t *testing.T) {
	calls := 0
	exp := time.Now().Add(time.Hour)
	old := loadConfig
	loadConfig = func(ctx context.Context, region string) (aws.Config, error) {
		return aws.Config{Region: region, Credentials: aws.CredentialsProviderFunc(func(ctx context.Context) (aws.Credentials, error) {
			calls++
			return aws.Credentials{AccessKeyID: "ASIATEST", SecretAccessKey: "secret", SessionToken: "token", CanExpire: true, Expires: exp}, nil
		})}, nil
	}
	defer func() { loadConfig = old; mu.Lock(); delete(sources, "test-region-1"); mu.Unlock() }()

	src, err := AWS("test-region-1")
	if err != nil {
		t.Fatal(err)
	}
	c, err := src(context.Background())
	if err != nil || c.AccessKey != "ASIATEST" || c.SessionToken != "token" || !c.Expires.Equal(exp) {
		t.Fatalf("kimlik = %+v, %v", c, err)
	}
	_, _ = src(context.Background())
	if calls != 1 {
		t.Fatalf("önbellek: zincir %d kez çağrıldı, 1 beklenirdi", calls)
	}
	again, _ := AWS("test-region-1")
	if _, _ = again(context.Background()); calls != 1 {
		t.Fatal("aynı bölge için kaynak paylaşılmalı")
	}
	p := &minioProvider{src: src}
	if !p.IsExpired() {
		t.Fatal("ilk çağrıdan önce süresi dolmuş sayılmalı")
	}
	v, err := p.Retrieve()
	if err != nil || v.AccessKeyID != "ASIATEST" || v.SessionToken != "token" {
		t.Fatalf("minio değeri = %+v, %v", v, err)
	}
	if p.IsExpired() {
		t.Fatal("bir saat geçerli kimlik dolmuş sayılmamalı")
	}
	p.exp = time.Now().Add(2 * time.Minute)
	if !p.IsExpired() {
		t.Fatal("bitişe 5 dakikadan az kala yenilenmeli")
	}
}
