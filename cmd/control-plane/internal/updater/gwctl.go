// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/gateway"
	"github.com/qubesight/control-plane/internal/gwstate"
)

// GatewayCtl moves traffic between replicas. The updater writes the routing document the gateway watches and then
// waits for the gateway to confirm (through its admin listener) that it applied that generation.
type GatewayCtl interface {
	// SetPin sets the replica that receives traffic for one logical service (keeping other pins) and returns the generation written.
	SetPin(ctx context.Context, service string, u gwstate.Upstream) (int64, error)
	// ClearPins returns the gateway to DNS mode (compose service names) and returns the generation written.
	ClearPins(ctx context.Context) (int64, error)
	// WaitApplied blocks until the gateway reports it applies generation gen (or later).
	WaitApplied(ctx context.Context, gen int64, timeout time.Duration) error
	// Snapshot returns the gateway's live routing table (health and in-flight counts).
	Snapshot(ctx context.Context) (gateway.Snapshot, error)
	// View returns the last document written (for the UI).
	View() GatewayView
}

// ErrNoGateway is returned when no gateway admin endpoint is configured.
var ErrNoGateway = errors.New("gateway admin endpoint is not configured")

// FileGateway is the production GatewayCtl: state file + admin HTTP.
type FileGateway struct {
	StateFile string
	AdminURL  string // e.g. http://gateway:9091
	Token     string
	Client    *http.Client
	Poll      time.Duration

	mu   sync.Mutex
	last gwstate.File
}

func (g *FileGateway) client() *http.Client {
	if g.Client != nil {
		return g.Client
	}
	return &http.Client{Timeout: 5 * time.Second}
}

// SetPin implements GatewayCtl.
func (g *FileGateway) SetPin(ctx context.Context, service string, u gwstate.Upstream) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	cur, _ := gwstate.Read(g.StateFile)
	if cur.Services == nil {
		cur.Services = map[string]gwstate.Upstream{}
	}
	cur.Mode = gwstate.ModePinned
	cur.Services[service] = u
	f, err := gwstate.Write(g.StateFile, cur)
	if err != nil {
		return 0, err
	}
	g.last = f
	return f.Generation, nil
}

// ClearPins implements GatewayCtl.
func (g *FileGateway) ClearPins(ctx context.Context) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f, err := gwstate.Write(g.StateFile, gwstate.File{Mode: gwstate.ModeDNS})
	if err != nil {
		return 0, err
	}
	g.last = f
	return f.Generation, nil
}

// Snapshot implements GatewayCtl.
func (g *FileGateway) Snapshot(ctx context.Context) (gateway.Snapshot, error) {
	var snap gateway.Snapshot
	if g.AdminURL == "" {
		return snap, ErrNoGateway
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(g.AdminURL, "/")+"/state", nil)
	if err != nil {
		return snap, err
	}
	req.Header.Set("X-Internal-Token", g.Token)
	resp, err := g.client().Do(req)
	if err != nil {
		return snap, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return snap, fmt.Errorf("gateway admin: HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &snap); err != nil {
		return snap, err
	}
	return snap, nil
}

// WaitApplied implements GatewayCtl.
func (g *FileGateway) WaitApplied(ctx context.Context, gen int64, timeout time.Duration) error {
	if g.AdminURL == "" {
		return ErrNoGateway
	}
	poll := g.Poll
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	var last error
	for {
		snap, err := g.Snapshot(ctx)
		if err == nil && snap.Generation >= gen {
			return nil
		}
		if err != nil {
			last = err
		} else {
			last = fmt.Errorf("gateway is at generation %d, want %d", snap.Generation, gen)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("gateway did not apply the routing change: %w", last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// View implements GatewayCtl.
func (g *FileGateway) View() GatewayView {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last.Mode == "" {
		if f, err := gwstate.Read(g.StateFile); err == nil {
			g.last = f
		}
	}
	return GatewayView{Mode: g.last.Mode, Generation: g.last.Generation}
}

// ---- .env editing ----

// UpdateEnvFile sets KEY=VALUE pairs in an env file, preserving every other line, and replaces the file atomically
// (keeping its owner and mode). It returns the previous content so the caller can snapshot it for rollback.
func UpdateEnvFile(path string, kv map[string]string) ([]byte, error) {
	orig, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for k, v := range kv {
		if !envKeyRe.MatchString(k) || strings.ContainsAny(v, "\n\r\x00") {
			return nil, fmt.Errorf("invalid env entry %q", k)
		}
	}
	lines := strings.Split(string(orig), "\n")
	done := map[string]bool{}
	for i, l := range lines {
		for k, v := range kv {
			if strings.HasPrefix(l, k+"=") {
				lines[i] = k + "=" + v
				done[k] = true
			}
		}
	}
	out := strings.Join(lines, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		if !done[k] {
			out += k + "=" + kv[k] + "\n"
		}
	}
	if err := atomicWritePreserving(path, []byte(out), 0o600); err != nil {
		return nil, err
	}
	return orig, nil
}

// ReadEnvValue returns the last value of KEY in an env file ("" when absent).
func ReadEnvValue(path, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	val := ""
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, key+"=") {
			val = strings.Trim(strings.TrimSpace(strings.TrimPrefix(l, key+"=")), `"'`)
		}
	}
	return val
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
