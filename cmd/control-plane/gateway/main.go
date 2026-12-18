// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command qubesight-gateway is the stack's front door: it publishes the UI and API ports and forwards requests to the
// current UI and control-plane replicas, letting the in-app updater swap those replicas without dropping requests.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/qubesight/control-plane/internal/dnsfanout"
	"github.com/qubesight/control-plane/internal/gateway"
	"github.com/qubesight/control-plane/internal/tlsmgr"
)

// Version is injected at build time.
var Version = "dev"

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// secret reads a secret from NAME or, failing that, from the file named by NAME_FILE.
func secret(name string) string {
	if t := strings.TrimSpace(os.Getenv(name)); t != "" {
		return t
	}
	if f := os.Getenv(name + "_FILE"); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// token is the secret that protects the admin listener (GATEWAY_ADMIN_TOKEN or ..._FILE). It is not the stack-wide
// internal token: this process faces the internet and must not hold anything that opens other services.
func token() string { return secret("GATEWAY_ADMIN_TOKEN") }

// tlsToken protects the certificate management endpoints (GATEWAY_TLS_TOKEN or ..._FILE). It is separate from the admin
// token on purpose: the updater must not be able to replace the GUI certificate and the control plane must not be able to
// re-route traffic.
func tlsToken() string { return secret("GATEWAY_TLS_TOKEN") }

// envBool reads on/off style switches; anything unrecognised keeps the default.
func envBool(key string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "on", "yes":
		return true
	case "0", "false", "off", "no":
		return false
	}
	return def
}

// splitList splits a comma/space separated list.
func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
}

// parseCIDRs reads a comma-separated list of addresses or CIDR networks (a bare address means /32 or /128).
func parseCIDRs(list string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, tok := range strings.Split(list, ",") {
		if tok = strings.TrimSpace(tok); tok == "" {
			continue
		}
		if !strings.Contains(tok, "/") {
			if ip := net.ParseIP(tok); ip != nil && ip.To4() != nil {
				tok += "/32"
			} else {
				tok += "/128"
			}
		}
		_, n, err := net.ParseCIDR(tok)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", tok, err)
		}
		out = append(out, n)
	}
	return out, nil
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil {
		return v
	}
	return def
}

// healthcheck is the container health probe. The plain probe must answer on the public port; with TLS on, a TLS handshake
// on the same port must work too (a gateway whose certificate cannot be served is not healthy).
func healthcheck(uiAddr string, tlsOn bool) error {
	_, port, err := net.SplitHostPort(uiAddr)
	if err != nil {
		return err
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	probe := func(c *http.Client, url string) error {
		resp, err := c.Get(url)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: %s", url, resp.Status)
		}
		return nil
	}
	if err := probe(&http.Client{Timeout: 3 * time.Second, CheckRedirect: noRedirect}, "http://127.0.0.1:"+port+"/_qs/healthz"); err != nil {
		return err
	}
	if !tlsOn {
		return nil
	}
	// Only "does the listener complete a handshake and answer" is asked here; whom the certificate belongs to is not.
	tc := &http.Client{Timeout: 3 * time.Second, CheckRedirect: noRedirect, Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}, //nolint:gosec
		DisableKeepAlives: true,
	}}
	return probe(tc, "https://127.0.0.1:"+port+"/_qs/healthz")
}

func main() {
	// The front door is on two networks (default + ops_private): the ui/control-plane names are asked of all name servers (internal/dnsfanout).
	dnsfanout.Install()
	health := flag.Bool("healthcheck", false, "probe the local listener and exit 0/1 (container health check)")
	version := flag.Bool("version", false, "print the version")
	tlsReset := flag.Bool("tls-reset", false, "forget the stored GUI certificates (the next start generates a self-signed one) and exit; the recovery path when a customer certificate locks people out")
	flag.Parse()
	if *version {
		fmt.Println(Version)
		return
	}
	uiAddr := env("GATEWAY_UI_LISTEN", ":8080")
	apiAddr := env("GATEWAY_API_LISTEN", ":8081")
	adminAddr := env("GATEWAY_ADMIN_LISTEN", ":9091")
	tlsOn := envBool("GATEWAY_TLS", true)
	tlsDir := env("GATEWAY_TLS_DIR", "/tls")

	if *health {
		if err := healthcheck(uiAddr, tlsOn); err != nil {
			os.Exit(1)
		}
		return
	}
	if *tlsReset {
		if err := tlsmgr.Reset(tlsDir); err != nil {
			log.Fatalf("[gateway] tls-reset: %v", err)
		}
		fmt.Printf("stored GUI certificates in %s removed; a self-signed certificate is generated at the next start\n", tlsDir)
		return
	}

	trusted, err := parseCIDRs(env("GATEWAY_TRUSTED_PROXIES", ""))
	if err != nil {
		log.Fatalf("[gateway] GATEWAY_TRUSTED_PROXIES: %v", err)
	}
	var tm *tlsmgr.Manager
	if tlsOn {
		tm, err = tlsmgr.New(tlsmgr.Config{
			Dir:     tlsDir,
			SeedDir: env("GATEWAY_TLS_SEED_DIR", "/seed"),
			Hosts:   splitList(os.Getenv("GATEWAY_TLS_HOSTS")),
		})
		if err != nil {
			log.Fatalf("[gateway] TLS: %v", err)
		}
	}
	g, err := gateway.New(gateway.Config{
		UIDefault:       env("GATEWAY_UI_URL", "http://ui:3000"),
		APIDefault:      env("GATEWAY_API_URL", "http://control-plane:8080"),
		StateFile:       env("GATEWAY_STATE_FILE", "/state/upstreams.json"),
		UpdaterURL:      env("UPDATER_URL", "http://updater:9090"),
		AdminToken:      token(),
		TLS:             tm,
		TLSToken:        tlsToken(),
		TrustedProxies:  trusted,
		MaxConns:        envInt("GATEWAY_MAX_CONNS", 0),
		BodyIdleTimeout: time.Duration(envInt("GATEWAY_BODY_IDLE_SECONDS", 0)) * time.Second,
	})
	if err != nil {
		log.Fatalf("[gateway] %v", err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	// GATEWAY_TCP_FORWARD: Kafka through the virtual IP in a cluster (a port per broker -> the broker's external listener); see gateway.TCPForward.
	if fwds, err := gateway.ParseTCPForwards(os.Getenv("GATEWAY_TCP_FORWARD")); err != nil {
		log.Fatalf("[gateway] GATEWAY_TCP_FORWARD: %v", err)
	} else if len(fwds) > 0 {
		if err := gateway.ServeTCPForwards(ctx, fwds, log.Printf); err != nil {
			log.Fatalf("[gateway] %v", err)
		}
		log.Printf("[gateway] tcp forwards: %v", fwds)
	}
	scheme := "http"
	if tm != nil {
		scheme = "https"
	}
	log.Printf("[gateway] %s: ui %s, api %s, admin %s (%s)", Version, uiAddr, apiAddr, adminAddr, scheme)
	dnsfanout.LogStartup("[gateway]", 45*time.Second)
	if err := g.Serve(ctx, uiAddr, apiAddr, adminAddr); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatalf("[gateway] %v", err)
	}
	log.Printf("[gateway] stopped")
}
