// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updateauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const comPath = "patches/2.0.140/qubesight-2.0.140-amd64.qspatch"

func comReq(id string) Request {
	return Request{Proof: Proof{Type: "community", DeploymentID: id}, Channel: "stable", Path: comPath, Installed: "2.0.139"}
}

func comCfg(t *testing.T, mut func(*CommunityConfig)) (*Config, *time.Time) {
	t.Helper()
	f := newFixture(t)
	clock := now0
	f.cfg.Now = func() time.Time { return clock }
	f.cfg.Community = NewCommunityConfig(NewMemoryLimiter())
	if mut != nil {
		mut(&f.cfg.Community)
	}
	return f.cfg, &clock
}

// Off by default: a Lambda that is deployed with this code but without QS_COMMUNITY_ENABLED answers an anonymous request exactly as the
// old code did (403), and licence proofs are untouched.
func TestCommunityProofIsOffByDefault(t *testing.T) {
	f := newFixture(t)
	_, _, err := f.cfg.AuthorizeFrom(context.Background(), comReq("install-abcdef12"), "203.0.113.5")
	if code(err) != "proof_missing" {
		t.Fatalf("disabled community proof: %v", err)
	}
	req := Request{Channel: "stable", Path: comPath, Proof: Proof{Type: "license", License: f.lic(t, "enterprise", now0.Add(24*time.Hour), nil)}}
	if _, _, err := f.cfg.AuthorizeFrom(context.Background(), req, "203.0.113.5"); err != nil {
		t.Fatalf("licence proof must work: %v", err)
	}
}

func TestCommunityGrantIsOnePackageAndShort(t *testing.T) {
	cfg, _ := comCfg(t, nil)
	g, sub, err := cfg.AuthorizeFrom(context.Background(), comReq("install-abcdef12"), "203.0.113.5")
	if err != nil || sub.Kind != "community" || sub.Instance != "install-abcdef12" {
		t.Fatalf("grant: %v %+v", err, sub)
	}
	if !g.ExpiresAt.Equal(now0.Add(60 * time.Minute)) {
		t.Errorf("community ttl: %v", g.ExpiresAt)
	}
	q, _ := url.ParseQuery(g.Query)
	pub := &cfg.SigningKey.PublicKey
	if err := VerifySignedURL("https://updates.example/"+comPath, q, pub, "K2TEST", now0); err != nil {
		t.Errorf("own package: %v", err)
	}
	for _, other := range []string{"patches/2.0.141/other.qspatch", "channels/stable/manifest.json", "patches/"} {
		if err := VerifySignedURL("https://updates.example/"+other, q, pub, "K2TEST", now0); err == nil {
			t.Errorf("community grant also covers %s", other)
		}
	}
	// A licensed grant keeps the whole /patches/* pattern and the long ttl (no change for Enterprise).
	f2 := newFixture(t)
	f2.cfg.Community = NewCommunityConfig(nil)
	lg, _, err := f2.cfg.AuthorizeFrom(context.Background(), Request{Channel: "stable", Path: comPath, Proof: Proof{Type: "license", License: f2.lic(t, "enterprise", now0.Add(24*time.Hour), nil)}}, "")
	if err != nil || !lg.ExpiresAt.Equal(now0.Add(time.Hour)) {
		t.Fatalf("licence grant: %v %+v", err, lg)
	}
	lq, _ := url.ParseQuery(lg.Query)
	if err := VerifySignedURL("https://updates.example/patches/anything/else", lq, &f2.cfg.SigningKey.PublicKey, "K2TEST", now0); err != nil {
		t.Errorf("licence grant must keep the pattern: %v", err)
	}
}

func TestCommunityRejectsBadIdentity(t *testing.T) {
	cfg, _ := comCfg(t, nil)
	for name, r := range map[string]Request{
		"empty id":        comReq(""),
		"short id":        comReq("abc"),
		"id with space":   comReq("install abcdef12"),
		"id with slash":   comReq("install/abcdef12"),
		"id too long":     comReq(strings.Repeat("a", 65)),
		"no version":      func() Request { r := comReq("install-abcdef12"); r.Installed = ""; return r }(),
		"garbage version": func() Request { r := comReq("install-abcdef12"); r.Installed = "latest"; return r }(),
	} {
		if _, _, err := cfg.AuthorizeFrom(context.Background(), r, "203.0.113.5"); code(err) != "community_invalid" {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := comReq("install-abcdef12")
	bad.Path = "channels/stable/manifest.json"
	if _, _, err := cfg.AuthorizeFrom(context.Background(), bad, "203.0.113.5"); code(err) != "bad_request" {
		t.Errorf("non-patch path: %v", err)
	}
}

func rateCode(err error) (string, time.Duration) {
	var e *Error
	if errors.As(err, &e) && e.Status == 429 {
		return e.Code, e.RetryAfter
	}
	return code(err), 0
}

func TestCommunityLimits(t *testing.T) {
	t.Run("per install a day", func(t *testing.T) {
		cfg, clock := comCfg(t, func(c *CommunityConfig) { c.PerIPHour, c.PerIPDay, c.GlobalHour = -1, -1, -1; c.PerInstallDay = 3 })
		for i := 0; i < 3; i++ {
			if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-aaaaaaaa"), "203.0.113.5"); err != nil {
				t.Fatalf("grant %d: %v", i, err)
			}
		}
		_, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-aaaaaaaa"), "203.0.113.5")
		if c, wait := rateCode(err); c != "rate_limited" || wait <= 0 {
			t.Fatalf("4th: %v wait %v", err, wait)
		}
		// Another install id from the same address is not blocked by this limit.
		if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-bbbbbbbb"), "203.0.113.5"); err != nil {
			t.Errorf("other install: %v", err)
		}
		// The window rolls over.
		*clock = clock.Add(25 * time.Hour)
		if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-aaaaaaaa"), "203.0.113.5"); err != nil {
			t.Errorf("next day: %v", err)
		}
	})
	t.Run("per address an hour, random ids do not help", func(t *testing.T) {
		cfg, clock := comCfg(t, func(c *CommunityConfig) { c.PerIPDay, c.GlobalHour, c.PerInstallDay = -1, -1, -1; c.PerIPHour = 5 })
		for i := 0; i < 5; i++ {
			id := "install-" + strings.Repeat(string(rune('a'+i)), 8)
			if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq(id), "198.51.100.9"); err != nil {
				t.Fatalf("grant %d: %v", i, err)
			}
		}
		if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-zzzzzzzz"), "198.51.100.9"); code(err) != "rate_limited" {
			t.Fatalf("6th with a fresh id: %v", err)
		}
		if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-zzzzzzzz"), "198.51.100.10"); err != nil {
			t.Errorf("other address: %v", err)
		}
		*clock = clock.Add(61 * time.Minute)
		if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-zzzzzzzz"), "198.51.100.9"); err != nil {
			t.Errorf("next hour: %v", err)
		}
	})
	t.Run("per address a day", func(t *testing.T) {
		cfg, clock := comCfg(t, func(c *CommunityConfig) { c.PerIPHour, c.GlobalHour, c.PerInstallDay = -1, -1, -1; c.PerIPDay = 4 })
		for i := 0; i < 4; i++ {
			*clock = clock.Add(2 * time.Hour)
			if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-"+strings.Repeat(string(rune('a'+i)), 8)), "198.51.100.9"); err != nil {
				t.Fatalf("grant %d: %v", i, err)
			}
		}
		if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-qqqqqqqq"), "198.51.100.9"); code(err) != "rate_limited" {
			t.Fatalf("5th in a day: %v", err)
		}
	})
	t.Run("global ceiling", func(t *testing.T) {
		cfg, _ := comCfg(t, func(c *CommunityConfig) { c.PerIPHour, c.PerIPDay, c.PerInstallDay = -1, -1, -1; c.GlobalHour = 3 })
		for i := 0; i < 3; i++ {
			if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-"+strings.Repeat(string(rune('a'+i)), 8)), "192.0.2."+string(rune('1'+i))); err != nil {
				t.Fatalf("grant %d: %v", i, err)
			}
		}
		if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-zzzzzzzz"), "192.0.2.77"); code(err) != "rate_limited" {
			t.Fatalf("over the ceiling: %v", err)
		}
	})
	t.Run("licence proofs never touch the limits", func(t *testing.T) {
		f := newFixture(t)
		f.cfg.Community = NewCommunityConfig(NewMemoryLimiter())
		f.cfg.Community.PerIPHour, f.cfg.Community.GlobalHour = 1, 1
		req := Request{Channel: "stable", Path: comPath, Proof: Proof{Type: "license", License: f.lic(t, "enterprise", now0.Add(24*time.Hour), nil)}}
		for i := 0; i < 20; i++ {
			if _, _, err := f.cfg.AuthorizeFrom(context.Background(), req, "203.0.113.5"); err != nil {
				t.Fatalf("licence grant %d: %v", i, err)
			}
		}
	})
}

type failingLimiter struct{}

func (failingLimiter) Hit(context.Context, string, time.Duration, time.Time) (int, error) {
	return 0, errors.New("dynamodb down")
}

// A broken shared store must neither switch the limits off nor take the path down.
func TestCommunityFallsBackToMemoryLimiter(t *testing.T) {
	cfg, _ := comCfg(t, func(c *CommunityConfig) {
		c.Limiter = failingLimiter{}
		c.PerIPHour, c.PerIPDay, c.GlobalHour, c.PerInstallDay = -1, -1, -1, 2
	})
	defaultMemoryLimiter.mu.Lock()
	defaultMemoryLimiter.n = map[string]int{}
	defaultMemoryLimiter.mu.Unlock()
	for i := 0; i < 2; i++ {
		if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-fallbk01"), "203.0.113.5"); err != nil {
			t.Fatalf("grant %d with the store down: %v", i, err)
		}
	}
	if _, _, err := cfg.AuthorizeFrom(context.Background(), comReq("install-fallbk01"), "203.0.113.5"); code(err) != "rate_limited" {
		t.Fatalf("limit must still hold with the store down: %v", err)
	}
}

func TestMemoryLimiterIsBounded(t *testing.T) {
	m := NewMemoryLimiter()
	for i := 0; i < memoryLimiterMaxKeys*2; i++ {
		_, _ = m.Hit(context.Background(), "k"+strings.Repeat("x", 3)+string(rune(i%1000))+url.QueryEscape(strings.Repeat("y", i%7)), time.Hour, now0.Add(time.Duration(i)*time.Millisecond))
		m.mu.Lock()
		n := len(m.n)
		m.mu.Unlock()
		if n > memoryLimiterMaxKeys {
			t.Fatalf("map grew to %d", n)
		}
	}
}

func TestClientIPIgnoresSpoofedPrefix(t *testing.T) {
	mk := func(xff string) *http.Request {
		r := httptest.NewRequest("POST", "/v1/authorize", nil)
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	// caller sends "6.6.6.6" itself; CloudFront appends the viewer (9.9.9.9); the function URL appends the CloudFront edge (130.176.1.1).
	if got := ClientIP(mk("6.6.6.6, 9.9.9.9, 130.176.1.1"), 1); got != "9.9.9.9" {
		t.Errorf("spoofed prefix: %q", got)
	}
	if got := ClientIP(mk("9.9.9.9, 130.176.1.1"), 1); got != "9.9.9.9" {
		t.Errorf("normal: %q", got)
	}
	if got := ClientIP(mk("9.9.9.9"), 1); got != "9.9.9.9" {
		t.Errorf("single entry: %q", got)
	}
	if got := ClientIP(mk("6.6.6.6, 9.9.9.9"), 0); got != "9.9.9.9" {
		t.Errorf("hops 0: %q", got)
	}
	if got := ClientIP(mk(""), 1); got == "" {
		t.Errorf("no header should fall back to the socket address")
	}
}

func TestHandlerAnswers429WithRetryAfterAndCountsPerViewer(t *testing.T) {
	cfg, _ := comCfg(t, func(c *CommunityConfig) { c.PerIPDay, c.GlobalHour, c.PerInstallDay = -1, -1, -1; c.PerIPHour = 1 })
	cfg.TrustedProxyHops = 1
	h := Handler(cfg, nil)
	post := func(viewer string) *httptest.ResponseRecorder {
		body := `{"proof":{"type":"community","deployment_id":"install-handler1"},"channel":"stable","path":"` + comPath + `","installed":"2.0.139"}`
		r := httptest.NewRequest("POST", "https://x/v1/authorize", strings.NewReader(body))
		// A caller forging a different first entry on every request must not get a fresh counter.
		r.Header.Set("X-Forwarded-For", "6.6.6."+string(rune('0'+len(viewer)%9))+", "+viewer+", 130.176.1.1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	if rec := post("9.9.9.9"); rec.Code != 200 {
		t.Fatalf("first: %d %s", rec.Code, rec.Body)
	}
	rec := post("9.9.9.9")
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "rate_limited") {
		t.Fatalf("second: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if rec := post("9.9.9.10"); rec.Code != 200 {
		t.Fatalf("other viewer: %d", rec.Code)
	}
}
