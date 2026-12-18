// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The worker, the SNMP receiver and the control-plane must know their own version (cold tier heartbeat, locked store manifests). The version comes from the image itself:
// the Dockerfile makes QUBESIGHT_VERSION an environment variable in the final stage (the binary carries the same value via -ldflags). compose must not supply this variable
// from .env: when a patch changes only some services, the version in .env is not the image version of the others, and when the variable changes, the next
// `docker compose up -d` would recreate the untouched worker and trap receiver without a plan (the update service avoids this).
func TestImagesCarryTheirVersionAndComposeDoesNotOverrideIt(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	for _, rel := range []string{"cmd/worker/Dockerfile", "cmd/control-plane/Dockerfile"} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Skipf("%s okunamadı (depo dışından çalıştırılıyor): %v", rel, err)
		}
		lines := strings.Split(string(raw), "\n")
		last := 0
		for i, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), "FROM ") {
				last = i
			}
		}
		arg, env := -1, -1
		for i, l := range lines[last:] {
			switch strings.TrimSpace(l) {
			case "ARG QUBESIGHT_VERSION=dev":
				arg = i
			case "ENV QUBESIGHT_VERSION=${QUBESIGHT_VERSION}":
				env = i
			}
		}
		if arg < 0 || env < arg {
			t.Errorf("%s: son aşama sürümü ortam değişkeni yapmalı (ARG QUBESIGHT_VERSION, ardından ENV QUBESIGHT_VERSION=${QUBESIGHT_VERSION})", rel)
		}
	}

	raw, err := os.ReadFile(filepath.Join(root, "docker-compose.yml"))
	if err != nil {
		t.Skipf("docker-compose.yml okunamadı: %v", err)
	}
	var doc struct {
		Services map[string]struct {
			Image       string `yaml:"image"`
			Environment any    `yaml:"environment"` // list (A=b) or map
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, svc := range []string{"worker", "snmp-trap", "control-plane"} {
		s, ok := doc.Services[svc]
		if !ok {
			t.Fatalf("compose'da %s yok", svc)
		}
		var names []string
		switch env := s.Environment.(type) {
		case []any:
			for _, e := range env {
				name, _, _ := strings.Cut(strings.TrimSpace(e.(string)), "=")
				names = append(names, name)
			}
		case map[string]any:
			for k := range env {
				names = append(names, k)
			}
		}
		if len(names) == 0 {
			t.Fatalf("%s: ortam değişkenleri okunamadı", svc)
		}
		for _, n := range names {
			if n == "QUBESIGHT_VERSION" {
				t.Errorf("%s: QUBESIGHT_VERSION compose'dan verilmemeli (imajın sürümünü .env'deki sürümle ezer)", svc)
			}
		}
	}
	if img := doc.Services["snmp-trap"].Image; !strings.Contains(img, "WORKER_IMAGE") {
		t.Errorf("SNMP alıcısı worker imajını (ve onun sürümünü) kullanmalı: %s", img)
	}
}

// Version-independent layers (packages, model, llama-server) must come BEFORE QUBESIGHT_VERSION: if the ARG is defined first it enters the environment of the RUN steps,
// breaks the cache on every version, and all following layers (including the 330 MB model) are rebuilt and shipped with every patch;
// the delta patch (internal/patch/delta.go) then gains nothing.
func TestStableLayersComeBeforeTheVersionArg(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	for _, rel := range []string{"cmd/worker/Dockerfile", "cmd/control-plane/Dockerfile"} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Skipf("%s okunamadı (depo dışından çalıştırılıyor): %v", rel, err)
		}
		lines := strings.Split(string(raw), "\n")
		last := 0
		for i, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), "FROM ") {
				last = i
			}
		}
		arg := -1
		for i, l := range lines[last:] {
			l = strings.TrimSpace(l)
			if l == "ARG QUBESIGHT_VERSION=dev" {
				arg = i
			}
			if (strings.HasPrefix(l, "RUN apk ") || strings.HasPrefix(l, "COPY --from=embed-")) && arg >= 0 {
				t.Errorf("%s: %q, ARG QUBESIGHT_VERSION'dan sonra geliyor; sürümden bağımsız katmanlar önce gelmeli", rel, l)
			}
		}
		if arg < 0 {
			t.Errorf("%s: son aşamada ARG QUBESIGHT_VERSION yok", rel)
		}
	}
}
