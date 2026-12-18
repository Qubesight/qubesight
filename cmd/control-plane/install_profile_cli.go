// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/metadata"

	"strings"
)

// runSetInstallProfile: at the end of every successful installation / re-run, install.sh writes this server's installation settings to PostgreSQL
// (system_settings 'install_profile'); the record goes into the settings backup and on disaster restore the wizard does not ask for them again.
//
//	printf '%s' '{"address":"192.0.2.10","public_host":"192.0.2.10","bind_public":"0.0.0.0","ports":{"ui":3000,...},...}' |
//	  control-plane -set-install-profile
//
// The setting is read from standard input as JSON; it contains no secrets, and an unknown field is rejected. The output is single-line JSON: {"ok":true,"servers":N} |
// {"ok":false,"message":"..."} (exit 2: invalid input, 1: database).
func runSetInstallProfile(args []string) int {
	log.SetOutput(os.Stderr)
	out := map[string]any{"ok": false}
	defer func() { b, _ := json.Marshal(out); fmt.Println(string(b)) }()
	if len(args) > 0 {
		out["message"] = "bayrak almaz (ayar standart girdiden JSON)"
		return 2
	}
	p, err := decodeInstallProfile(io.LimitReader(os.Stdin, 64<<10))
	if err != nil {
		out["message"] = err.Error()
		return 2
	}
	dsn, err := metadataAdminDSN()
	if err != nil {
		out["message"] = err.Error()
		return 1
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		out["message"] = err.Error()
		return 1
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := repo.Migrate(ctx); err != nil {
		out["message"] = "şema güncellenemedi: " + err.Error()
		return 1
	}
	n, err := api.SaveInstallProfile(ctx, repo.DB(), p)
	if err != nil {
		out["message"] = err.Error()
		return 1
	}
	out["ok"], out["servers"] = true, n
	return 0
}

// decodeInstallProfile reads and checks the input (an unknown field is rejected: so that a field that accidentally carries a secret does not enter the record).
func decodeInstallProfile(r io.Reader) (api.InstallProfile, error) {
	var p api.InstallProfile
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("kurulum ayarı okunamadı: %w", err)
	}
	if p.Version == "" {
		p.Version = buildVersion
		if p.Version == "dev" {
			p.Version = ""
		}
	}
	p.UpdatedAt = time.Now().UTC()
	if err := p.Validate(); err != nil {
		return p, err
	}
	return p, nil
}

// runRecordInstallTuning: the updater, when it starts, records this server's tuned limits in its install profile entry if the entry has none
// (a record written before 2.0.140; api.RecordInstallTuning). Arguments only (no secrets, every value is format-checked):
//
//	control-plane -record-install-tuning PUBLIC_HOST KEY=VALUE...
//
// Output is one JSON line: {"ok":true,"recorded":true|false} | {"ok":false,"message":"..."} (exit 2: invalid input, 1: database).
func runRecordInstallTuning(args []string) int {
	log.SetOutput(os.Stderr)
	out := map[string]any{"ok": false}
	defer func() { b, _ := json.Marshal(out); fmt.Println(string(b)) }()
	if len(args) < 1 {
		out["message"] = "usage: -record-install-tuning PUBLIC_HOST KEY=VALUE..."
		return 2
	}
	tuning := map[string]string{}
	for _, kv := range args[1:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			out["message"] = fmt.Sprintf("invalid argument %q (KEY=VALUE)", kv)
			return 2
		}
		tuning[k] = v
	}
	dsn, err := metadataAdminDSN()
	if err != nil {
		out["message"] = err.Error()
		return 1
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		out["message"] = err.Error()
		return 1
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	recorded, err := api.RecordInstallTuning(ctx, repo.DB(), strings.TrimSpace(args[0]), tuning)
	if err != nil {
		out["message"] = err.Error()
		if strings.Contains(err.Error(), "tuning") {
			return 2
		}
		return 1
	}
	out["ok"], out["recorded"] = true, recorded
	return 0
}
