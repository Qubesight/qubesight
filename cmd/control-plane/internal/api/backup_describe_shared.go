// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"fmt"
	"github.com/qubesight/control-plane/internal/backup"
	"io"
	"strings"
)

// BackupCluster is the cluster record read from the settings backup (and the other records needed for the return decision).
type BackupCluster struct {
	Spec      *clusterSpec // nil: single server (or a Community build, which restores every backup as a single server)
	PublicKey string       // the product's cluster SSH public key (authorized_keys line)
	// Profiles: the install settings (install_profile) of servers installed with the install script; absent in old backups.
	Profiles []InstallProfile
	// GUIFingerprint: the SHA-256 fingerprint of the cluster-wide GUI certificate (empty if none).
	GUIFingerprint string
	// GUICertOrigin: the original source of that certificate (custom | self-signed | installer | cluster; empty in old records).
	GUICertOrigin string
	// HasGUICA: whether the backup has the product's GUI root certificate (gui_ca). On a single server / first node return, if the certificate in the record is the product's certificate
	// and the root also returns it is not installed on the front door (installRestoredGUICert): the front door continues with its own certificate.
	HasGUICA bool
	// Manifest: the backup's manifest (schema: the applied migrations, the version that took the backup).
	Manifest *backup.Manifest
}

type backupClusterReader struct{ out BackupCluster }

func (h *backupClusterReader) Row(table string, row json.RawMessage) error {
	if table != "system_settings" {
		return nil
	}
	var r struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	if json.Unmarshal(row, &r) != nil {
		return nil
	}
	switch r.Key {
	case settingClusterSpec:
		s, err := decodeBackupClusterSpec(r.Value)
		if err != nil {
			return err
		}
		h.out.Spec = s
	case settingClusterSSH:
		var v struct {
			PublicKey string `json:"public_key"`
		}
		_ = json.Unmarshal(r.Value, &v)
		h.out.PublicKey = strings.TrimSpace(v.PublicKey)
	case settingInstallProfile:
		h.out.Profiles = parseInstallProfiles(r.Value)
	case settingGUIClusterCert:
		var v struct {
			Fingerprint string `json:"fingerprint_sha256"`
			Origin      string `json:"origin"`
		}
		_ = json.Unmarshal(r.Value, &v)
		h.out.GUIFingerprint = strings.TrimSpace(v.Fingerprint)
		h.out.GUICertOrigin = strings.TrimSpace(v.Origin)
	case settingGUICA:
		h.out.HasGUICA = len(r.Value) > 0 && string(r.Value) != "null"
	}
	return nil
}

func (h *backupClusterReader) EndTable(string) error { return nil }

// ReadBackupCluster reads the encrypted settings backup without loading it into the database and extracts the cluster record, the install settings, the GUI certificate's fingerprint
// and the manifest (the backup is verified end to end).
func ReadBackupCluster(r io.Reader, key []byte) (*BackupCluster, error) {
	h := &backupClusterReader{}
	rep, err := backup.Verify(r, key, h)
	if err != nil {
		return nil, err
	}
	if len(rep.Problems) > 0 {
		return nil, fmt.Errorf("yedek doğrulanamadı: %s", strings.Join(rep.Problems, "; "))
	}
	h.out.Manifest = rep.Manifest
	return &h.out, nil
}

// RestorePeer is another node in the definition and whether it is up right now.
type RestorePeer struct {
	Name      string `json:"name"`
	Address   string `json:"address"`
	Role      string `json:"role"`
	Reachable bool   `json:"reachable"`
}

// RestorePlan is how the new server will return from the backup.
type RestorePlan struct {
	Mode      string        `json:"mode"` // standalone | first | rejoin
	Node      string        `json:"node,omitempty"`
	Address   string        `json:"address,omitempty"`
	Role      string        `json:"role,omitempty"`
	Layout    string        `json:"layout,omitempty"` // install | wizard
	Peers     []RestorePeer `json:"peers,omitempty"`
	PublicKey string        `json:"-"`
	Reason    string        `json:"reason"`
}

// RejoinOptions are the fields added to RequestRejoin: the server's real install directory (item 5) and the token of the replacement set (item 3).
type RejoinOptions struct {
	InstallDir string
	Token      string
	// TLS: how the rejoin request verifies the cluster's PostgreSQL (set for a kit, nil for a restore from backup). With a kit the connection
	// is fully verified against the kit's CA or, only when the kit says so explicitly, plaintext; never an unverified TLS fallback.
	TLS *RejoinTLS
}

// RejoinTLS is the TLS policy a rejoin kit carries (2.0.140 kit CA round).
type RejoinTLS struct {
	CAPEM       string   // cluster CA certificate(s), PEM, public part only
	ServerNames []string // names/addresses the servers must present; the connection goes only to these
	Plaintext   bool     // the kit explicitly says the cluster runs PostgreSQL without TLS
}
