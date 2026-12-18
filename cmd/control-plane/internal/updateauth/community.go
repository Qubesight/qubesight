// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updateauth

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Community (unlicensed) downloads, 2.0.140.
//
// Since 2.0.140 an install WITHOUT a licence also takes updates from the channel. There is no secret on such an install, so the proof is
// anonymous: {"type":"community","deployment_id":"<random install id>"} plus the installed version. What the server can and cannot know:
//
//   - the install id is a random value the product made for itself (system_settings 'install_id'); it identifies nothing about the customer
//     and can be invented by anyone, so it is only a soft per-install limit;
//   - the viewer IP (CloudFront X-Forwarded-For, see clientIP) is the limit that counts, plus a global ceiling that protects the bill.
//
// What a Community grant is worth less than an Enterprise grant: it is valid for ONE exact package address (not the whole /patches/*
// tree), for CommunityTTL (default 60 minutes), and it is rate limited. The package is the same official, signed build as for Enterprise; a
// licence key still decides what runs inside it, so nothing is unlocked by downloading it.
//
// Off by default (Config.Community.Enabled): deploying this code changes nothing until the Lambda environment sets QS_COMMUNITY_ENABLED=1.

// CommunityConfig switches on and limits the anonymous path.
type CommunityConfig struct {
	Enabled bool
	// Per-window grant limits. Zero means the default below; a negative value switches that limit off.
	PerIPHour, PerIPDay, PerInstallDay, GlobalHour int
	// TTL of a Community grant (default 60 minutes). The client re-authorises once on a 403 and resumes with Range.
	TTL time.Duration
	// ExactResource limits the signed URL to the one requested package path (default true via NewCommunityConfig; the zero value of the
	// struct means "whole Resource pattern" to keep older constructions working).
	ExactResource bool
	// Limiter holds the counters (DynamoDB in the Lambda, memory in tests and the mock). nil = a process-local memory limiter.
	Limiter RateLimiter
}

// Defaults: a company with many installs behind one NAT address (50 installs, a release day, a retry or two each) stays under PerIPDay;
// an install retries every 30 minutes at most, so 12 a day is its own limit; GlobalHour is a cost circuit breaker, not a fairness limit.
const (
	defaultPerIPHour     = 30
	defaultPerIPDay      = 300
	defaultPerInstallDay = 12
	defaultGlobalHour    = 2000
	defaultCommunityTTL  = 60 * time.Minute
)

// NewCommunityConfig returns an enabled configuration with the defaults and exact-resource grants.
func NewCommunityConfig(l RateLimiter) CommunityConfig {
	return CommunityConfig{Enabled: true, ExactResource: true, Limiter: l}
}

// RateLimiter counts events in a fixed window. Hit adds one event to key's counter for the window that contains now and returns the new
// count. A returned error means "could not count" (the caller falls back, see fallbackLimiter).
type RateLimiter interface {
	Hit(ctx context.Context, key string, window time.Duration, now time.Time) (int, error)
}

var (
	installIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{7,63}$`)
	versionRe   = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,5}(-[A-Za-z0-9.]{1,16})?$`)
)

func pick(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// checkCommunity validates the anonymous proof and counts it against the limits. It returns the subject for the log and a 429 Error
// (Code "rate_limited", RetryAfter set) when a limit is hit.
func (c *Config) checkCommunity(ctx context.Context, req Request, ip string) (Subject, error) {
	cc := c.Community
	if !cc.Enabled {
		return Subject{}, deny("proof_missing", "otomatik güncelleme için lisans kanıtı (license, aws-iid ya da azure-attested) gerekir")
	}
	id := strings.TrimSpace(req.Proof.DeploymentID)
	if !installIDRe.MatchString(id) {
		return Subject{}, deny("community_invalid", "kurulum kimliği geçersiz")
	}
	if !versionRe.MatchString(strings.TrimSpace(req.Installed)) {
		return Subject{}, deny("community_invalid", "kurulu sürüm geçersiz")
	}
	sub := Subject{Kind: "community", Instance: id}
	now := c.now()
	lim := cc.Limiter
	if lim == nil {
		lim = defaultMemoryLimiter
	}
	lim = fallbackLimiter{primary: lim, fallback: defaultMemoryLimiter}
	if ip == "" {
		ip = "unknown"
	}
	type rule struct {
		key    string
		window time.Duration
		limit  int
		why    string
	}
	rules := []rule{
		{"g", time.Hour, pick(cc.GlobalHour, defaultGlobalHour), "global_hour"},
		{"ip:" + ip, time.Hour, pick(cc.PerIPHour, defaultPerIPHour), "ip_hour"},
		{"ip:" + ip, 24 * time.Hour, pick(cc.PerIPDay, defaultPerIPDay), "ip_day"},
		{"id:" + id, 24 * time.Hour, pick(cc.PerInstallDay, defaultPerInstallDay), "install_day"},
	}
	for _, r := range rules {
		if r.limit < 0 {
			continue
		}
		n, err := lim.Hit(ctx, r.key, r.window, now)
		if err != nil {
			return sub, &Error{Status: 503, Code: "unavailable", Msg: "geçici hata"}
		}
		if n > r.limit {
			wait := r.window - time.Duration(now.UnixNano())%r.window
			return sub, &Error{Status: 429, Code: "rate_limited", Msg: fmt.Sprintf("çok sık istek (%s); daha sonra yeniden denenecek", r.why), RetryAfter: wait}
		}
	}
	return sub, nil
}

func (cc CommunityConfig) ttl() time.Duration {
	if cc.TTL > 0 {
		return cc.TTL
	}
	return defaultCommunityTTL
}

// ---- limiters ----

// MemoryLimiter is a process-local fixed-window counter (tests, the mock edge, and the fallback when the shared store fails). In a Lambda
// each warm instance has its own counters, so it limits less strictly than the shared store but still bounds a single hot instance.
type MemoryLimiter struct {
	mu   sync.Mutex
	n    map[string]int
	prev time.Time
}

// NewMemoryLimiter returns an empty limiter.
func NewMemoryLimiter() *MemoryLimiter { return &MemoryLimiter{n: map[string]int{}} }

var defaultMemoryLimiter = NewMemoryLimiter()

const memoryLimiterMaxKeys = 50000

func (m *MemoryLimiter) Hit(_ context.Context, key string, window time.Duration, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.n) >= memoryLimiterMaxKeys || now.Sub(m.prev) > 6*time.Hour {
		// Bounded memory: stale buckets (any earlier window) are dropped; a flood of distinct keys cannot grow the map without limit.
		m.n = map[string]int{}
		m.prev = now
	}
	k := BucketKey(key, window, now)
	m.n[k]++
	return m.n[k], nil
}

// BucketKey names the counter of the window that contains now.
func BucketKey(key string, window time.Duration, now time.Time) string {
	return fmt.Sprintf("%s|%d|%d", key, int64(window/time.Second), now.Unix()/int64(window/time.Second))
}

// fallbackLimiter uses the secondary limiter when the primary cannot count (a DynamoDB outage must not switch the limits off, and must
// not take the Community path down with it).
type fallbackLimiter struct{ primary, fallback RateLimiter }

func (f fallbackLimiter) Hit(ctx context.Context, key string, window time.Duration, now time.Time) (int, error) {
	n, err := f.primary.Hit(ctx, key, window, now)
	if err != nil {
		return f.fallback.Hit(ctx, key, window, now)
	}
	return n, nil
}
