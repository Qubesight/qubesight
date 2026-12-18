// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package cloudregion finds the region to suggest in AWS forms (CloudWatch Logs, Kinesis): the installation's own region (environment or EC2
// instance metadata, IMDSv2), otherwise the last used region. Until 2.0.111 the forms opened with a fixed eu-central-1; on an
// AWS installation in us-east-1, if the user did not notice this the integration read the wrong region.
package cloudregion

import (
	"context"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

var regionRe = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d{1,2}$`)

// imdsBase is replaced in tests.
var imdsBase = "http://169.254.169.254"

var (
	mu        sync.Mutex
	cached    string
	checkedAt time.Time
)

// imdsRetry: if IMDS did not respond (non-AWS installation) it is not retried within this time; requests do not wait.
const imdsRetry = 10 * time.Minute

// Instance is the installation's AWS region: QUBESIGHT_AWS_REGION, AWS_REGION, AWS_DEFAULT_REGION, then IMDSv2 placement/region. "" if not found.
func Instance(ctx context.Context) string {
	for _, k := range []string{"QUBESIGHT_AWS_REGION", "AWS_REGION", "AWS_DEFAULT_REGION"} {
		if v := strings.TrimSpace(os.Getenv(k)); regionRe.MatchString(v) {
			return v
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if cached != "" {
		return cached
	}
	if !checkedAt.IsZero() && time.Since(checkedAt) < imdsRetry {
		return ""
	}
	checkedAt = time.Now()
	cached = fromIMDS(ctx)
	return cached
}

func fromIMDS(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	client := &http.Client{}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, imdsBase+"/latest/api/token", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "60")
	res, err := client.Do(req)
	if err != nil {
		return ""
	}
	tok, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	res.Body.Close()
	if res.StatusCode != http.StatusOK || len(tok) == 0 {
		return ""
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, imdsBase+"/latest/meta-data/placement/region", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-aws-ec2-metadata-token", strings.TrimSpace(string(tok)))
	res, err = client.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 128))
	v := strings.TrimSpace(string(b))
	if res.StatusCode != http.StatusOK || !regionRe.MatchString(v) {
		return ""
	}
	return v
}

// Default is the region to suggest in the form: the installation's region, otherwise lastUsed (the region of the most recently saved integration), otherwise "".
func Default(ctx context.Context, lastUsed string) string {
	if v := Instance(ctx); v != "" {
		return v
	}
	if v := strings.TrimSpace(lastUsed); regionRe.MatchString(v) {
		return v
	}
	return ""
}

// reset is only for tests.
func reset() {
	mu.Lock()
	cached, checkedAt = "", time.Time{}
	mu.Unlock()
}
