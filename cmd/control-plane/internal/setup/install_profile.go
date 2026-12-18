// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Install settings are in PostgreSQL (system_settings 'install_profile'; same as install.sh): once the services are healthy, this server's ports,
// listen address, time zone, components, server address and virtual IP are passed to the control-plane via standard input (-set-install-profile; contains
// no secrets). The record goes into the settings backup; on disaster recovery the install does not ask for them again (docs/DISASTER_RECOVERY.md). If it cannot be written, the install does not stop.

// installProfileInput builds the install settings input from the stack's .env and the plan (the control-plane's InstallProfile format).
func installProfileInput(env map[string]string, p *DetailedSetupPlan, stackDir string) map[string]any {
	port := func(key string, def int) int {
		if n, err := strconv.Atoi(strings.TrimSpace(env[key])); err == nil && n > 0 && n <= 65535 {
			return n
		}
		return def
	}
	val := func(key, def string) string {
		if v := strings.TrimSpace(env[key]); v != "" {
			return v
		}
		return def
	}
	publicHost := val("QUBESIGHT_PUBLIC_HOST", "localhost")
	address := ""
	if ip := net.ParseIP(publicHost); ip != nil && ip.To4() != nil {
		address = ip.To4().String()
	}
	host, _ := os.Hostname()
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	if !profileHostnameOK(host) {
		host = ""
	}
	var profiles []string
	for _, x := range strings.Split(env["COMPOSE_PROFILES"], ",") {
		if x = strings.TrimSpace(x); x != "" {
			profiles = append(profiles, x)
		}
	}
	tls := val("GATEWAY_TLS", "on")
	if tls != "off" {
		tls = "on"
	}
	vip := ""
	if p != nil {
		vip = p.IngestVIP
	}
	version := val("QUBESIGHT_VERSION", "")
	if !safeEnvValue(version) || strings.ContainsAny(version, " /") {
		version = ""
	}
	return map[string]any{
		"address": address, "hostname": host, "public_host": publicHost, "bind_public": val("BIND_PUBLIC", "0.0.0.0"),
		"ports": map[string]int{"ui": port("UI_PORT", 3000), "api": port("API_PORT", 8085), "syslog": port("SYSLOG_PORT", 5140), "kafka": port("KAFKA_PORT", 9092),
			"snmp": port("SNMP_TRAP_PORT", 162), "clickhouse_http": port("CLICKHOUSE_HTTP_PORT", 8123), "clickhouse_native": port("CLICKHOUSE_NATIVE_PORT", 9002)},
		"timezone": val("TZ", ""), "profiles": profiles, "vip": vip, "tls": tls, "install_dir": val("QUBESIGHT_HOST_DIR", stackDir), "version": version,
	}
}

func profileHostnameOK(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, r := range h {
		if !(r == '-' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return false
		}
	}
	return true
}

// stepInstallProfile has the install settings written to the control-plane (the step at the end of install.sh's verification). An error does not stop the install.
func (e *PrivilegedExecutor) stepInstallProfile(ctx context.Context, p *DetailedSetupPlan) error {
	options := e.localDeployOptions()
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return err
	}
	event := func(status, msg string) {
		e.mu.Lock()
		e.appendEventLocked("install_profile", status, msg, e.percent)
		e.mu.Unlock()
	}
	runner, ok := options.runner().(LocalInputRunner)
	if !ok {
		event("warning", "Install settings could not be saved in PostgreSQL (the command runner cannot pass standard input); a restore from backup will ask for ports and components again.")
		return nil
	}
	input, err := json.Marshal(installProfileInput(readStackEnv(filepath.Join(stackDir, stackEnvFile)), p, stackDir))
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	args := append(composeBaseArgs(stackDir), "exec", "-T", "control-plane", "./control-plane", "-set-install-profile")
	stdout, stderr, code, runErr := runner.RunWithInput(cctx, stackDir, input, "docker", args...)
	if runErr != nil || code != 0 {
		var out struct {
			Message string `json:"message"`
		}
		lines := strings.Split(strings.TrimSpace(string(stdout)), "\n")
		_ = json.Unmarshal([]byte(lines[len(lines)-1]), &out)
		if out.Message == "" {
			out.Message = tailLines(stderr, 2)
		}
		event("warning", fmt.Sprintf("Install settings could not be saved in PostgreSQL (%s); a restore from backup will ask for ports and components again.", strings.TrimSpace(out.Message)))
		return nil
	}
	event("running", "Install settings (ports, bind address, time zone, components, server address) saved in PostgreSQL; they are part of the configuration backup.")
	return nil
}
