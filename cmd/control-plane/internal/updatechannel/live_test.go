// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updatechannel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/patch"
)

// TestLiveChannel exercises the client's end-to-end path against a real channel (e.g. https://updates.qubesight.io/test); it runs only
// when QS_LIVE_CHANNEL_BASE is set:
//
//	QS_LIVE_CHANNEL_BASE   channel root
//	QS_LIVE_CHANNEL_TRUST  .pub file of the (test) key that signs the manifest
//	QS_LIVE_LICENSE_FILE   Enterprise license file (the proof; its content is never written anywhere)
//
// What it tries: manifest + signature + freshness; an unauthorized package request gets 403; no grant with missing/corrupt proof; a grant with valid proof; the first
// MiB of the package is downloaded and cut off, the rest is resumed with Range; the SHA-256 equals the manifest's.
func TestLiveChannel(t *testing.T) {
	base := os.Getenv("QS_LIVE_CHANNEL_BASE")
	if base == "" {
		t.Skip("QS_LIVE_CHANNEL_BASE not set")
	}
	pub, err := patch.ReadPublicKeyFile(os.Getenv("QS_LIVE_CHANNEL_TRUST"))
	if err != nil {
		t.Fatal(err)
	}
	ts := patch.NewTrustStore()
	ts.Add("live-test", pub)
	lic, err := os.ReadFile(os.Getenv("QS_LIVE_LICENSE_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewClient(ClientConfig{BaseURL: base})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	raw, sig, err := c.FetchManifest(ctx, "stable")
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if _, err := VerifyWith(ts, raw, sig); err != nil {
		t.Fatalf("signature: %v", err)
	}
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := Accept(m, raw, "stable", Prev{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if m.DownloadAuth == "" || len(m.Releases) == 0 {
		t.Fatalf("manifest without download auth/releases: %+v", m)
	}
	a := m.Releases[0].Artifacts[0]
	t.Logf("manifest seq %d, %s %s (%d bytes)", m.Sequence, m.Releases[0].Version, a.Path, a.Size)

	if err := c.Download(ctx, a.Path, "", 0, a.Size, func([]byte) error { return nil }); Code(err) != ErrCodeForbidden {
		t.Fatalf("unsigned download must be refused, got %v", err)
	}
	body := func(proof map[string]string) []byte {
		b, _ := json.Marshal(map[string]any{"proof": proof, "channel": "stable", "path": a.Path, "installed": "2.0.0"})
		return b
	}
	if _, err := c.Authorize(ctx, m.DownloadAuth, body(map[string]string{})); Code(err) != ErrCodeNotEntitled {
		t.Fatalf("no proof: %v", err)
	}
	if _, err := c.Authorize(ctx, m.DownloadAuth, body(map[string]string{"type": "license", "license": "eyJ.bogus.sig"})); Code(err) != ErrCodeNotEntitled {
		t.Fatalf("bogus licence: %v", err)
	}
	g, err := c.Authorize(ctx, m.DownloadAuth, body(map[string]string{"type": "license", "license": strings.TrimSpace(string(lic))}))
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	t.Logf("grant valid until %s", g.ExpiresAt.Format(time.RFC3339))
	var got bytes.Buffer
	stop := errors.New("stop")
	err = c.Download(ctx, a.Path, g.Query, 0, a.Size, func(p []byte) error {
		got.Write(p)
		if got.Len() >= 1<<20 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("first part: %v", err)
	}
	if err := c.Download(ctx, a.Path, g.Query, int64(got.Len()), a.Size, func(p []byte) error { got.Write(p); return nil }); err != nil {
		t.Fatalf("resume: %v", err)
	}
	sum := sha256.Sum256(got.Bytes())
	if hex.EncodeToString(sum[:]) != a.SHA256 {
		t.Fatal("downloaded bytes do not match the manifest digest")
	}
	t.Logf("downloaded %d bytes in two ranged requests; sha256 matches", got.Len())
}
