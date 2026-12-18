// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package gwstate is the small contract between the updater (writer) and the gateway (reader): a JSON file that says
// which replica of the UI and the control plane currently receives traffic.
//
// Without a file, or in "dns" mode, the gateway sends traffic to the compose service names and Docker's DNS decides.
// During a rollout the updater switches to "pinned" mode so that exactly one named replica is primary and the previous
// replica stays available as a fallback until it has drained.
package gwstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Modes.
const (
	ModeDNS    = "dns"
	ModePinned = "pinned"
)

// Logical services the gateway routes.
const (
	ServiceUI = "ui"
	ServiceCP = "control-plane"
)

// Upstream is the replica (primary) and optional previous replica (fallback) of one logical service.
type Upstream struct {
	Primary  string `json:"primary"`
	Fallback string `json:"fallback,omitempty"`
}

// File is the on-disk document.
type File struct {
	Generation int64               `json:"generation"`
	Mode       string              `json:"mode"`
	UpdatedAt  string              `json:"updated_at"`
	Services   map[string]Upstream `json:"services,omitempty"`
}

// Validate rejects anything the gateway should not blindly dial: only plain http URLs with a host and no credentials.
func (f File) Validate() error {
	switch f.Mode {
	case ModeDNS:
		return nil
	case ModePinned:
	default:
		return fmt.Errorf("unknown mode %q", f.Mode)
	}
	for name, u := range f.Services {
		if name != ServiceUI && name != ServiceCP {
			return fmt.Errorf("unknown service %q", name)
		}
		if err := validURL(u.Primary); err != nil {
			return fmt.Errorf("%s primary: %w", name, err)
		}
		if u.Fallback != "" {
			if err := validURL(u.Fallback); err != nil {
				return fmt.Errorf("%s fallback: %w", name, err)
			}
		}
	}
	return nil
}

func validURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return errors.New("must be http://host:port")
	}
	if strings.ContainsAny(u.Host, " \t\r\n") {
		return errors.New("invalid host")
	}
	return nil
}

// Read loads the state file. A missing file is the DNS-mode default with generation 0.
func Read(path string) (File, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return File{Mode: ModeDNS}, nil
	}
	if err != nil {
		return File{}, err
	}
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return File{}, err
	}
	if f.Mode == "" {
		f.Mode = ModeDNS
	}
	if err := f.Validate(); err != nil {
		return File{}, err
	}
	return f, nil
}

// Write stores f atomically (temp file + rename) with the next generation number, and returns the stored document.
func Write(path string, f File) (File, error) {
	if f.Mode == "" {
		f.Mode = ModeDNS
	}
	if err := f.Validate(); err != nil {
		return File{}, err
	}
	prev, _ := Read(path)
	f.Generation = prev.Generation + 1
	f.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return File{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return File{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".upstreams-*.tmp")
	if err != nil {
		return File{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return File{}, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return File{}, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return File{}, err
	}
	if err := tmp.Close(); err != nil {
		return File{}, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return File{}, err
	}
	return f, nil
}
