// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"github.com/qubesight/control-plane/internal/archivesize"

	"github.com/qubesight/control-plane/internal/coldtier"
	"net"
	"strings"
)

// Archive move (2.0.140): the request, its validation, the recommendation and the size estimate are shared by both builds because the four
// routes are Community in the edition manifest (the licence check is inside: moving to the witness needs ha_cluster, moving to a company S3
// needs immutable_vault). The move engine itself is Enterprise (cluster_archive_*_ee.go); the Community answers are archive_move_ce.go.

const (
	moveTargetWitness = "witness"
	moveTargetS3      = "s3"
)

// MoveParams: gizli olmayan girdiler.
type MoveParams struct {
	// witness
	Node    string `json:"node,omitempty"`
	DataDir string `json:"data_dir,omitempty"`
	Port    int    `json:"port,omitempty"`
	// s3
	Endpoint       string `json:"endpoint,omitempty"`
	Secure         bool   `json:"secure,omitempty"`
	Bucket         string `json:"bucket,omitempty"`
	Region         string `json:"region,omitempty"`
	AccessKey      string `json:"access_key,omitempty"`
	Auth           string `json:"auth,omitempty"` // "" | iam
	CAPEM          string `json:"ca_pem,omitempty"`
	IncludeBackups bool   `json:"include_backups,omitempty"`
	KeepDays       int    `json:"keep_days,omitempty"`
}

// MoveRequest: the POST body.
type MoveRequest struct {
	Action        string     `json:"action"` // start | cutover | rollback | retire
	Target        string     `json:"target"` // witness | s3
	Params        MoveParams `json:"params"`
	SecretKey     string     `json:"secret_key,omitempty"`
	AutoCutover   bool       `json:"auto_cutover,omitempty"`
	AdminPassword string     `json:"admin_password"`
	ConfirmName   string     `json:"confirm_name,omitempty"` // retire: the name of the cluster
}

// moveRecommendation: the move recommendation (not enforced; the UI makes it dismissible per administrator). In a cluster in local mode with the store only on the source node, "witness"; on a single node
// if there is a product-managed store, only the information "s3" (can be moved to the company's S3).
func (a *Assurance) moveRecommendation(ctx context.Context) map[string]any {
	cfg, _, _ := a.ColdTier.Config(ctx)
	out := map[string]any{"witness": false, "s3": false, "node": ""}
	if !cfg.Enabled() {
		return out
	}
	managed := cfg.Mode == coldtier.ModeLocal || cfg.Placement == coldtier.PlacementWitness
	out["s3"] = managed
	out["local"] = cfg.Mode == coldtier.ModeLocal && cfg.Placement == "" // product-managed local archive: can be moved to the witness (the wizard says "Set up the archive on this node")
	out["placement"] = cfg.Placement
	if cfg.Mode == coldtier.ModeLocal {
		a.moveRecommendationCluster(ctx, out)
	}
	return out
}

func (a *Assurance) validateMoveRequest(req *MoveRequest) error {
	switch req.Target {
	case moveTargetWitness:
		if !a.moveSkipCaps && !a.haClusterAllowed() {
			return errL("tanığa taşıma Enterprise küme (ha_cluster) özelliğidir", "moving to the witness needs the Enterprise cluster feature (ha_cluster)")
		}
		if d := req.Params.DataDir; d != "" && (!coldVaultDirRe.MatchString(d) || strings.Contains(d, "..")) {
			return errL("veri dizini mutlak ve sade bir yol olmalı", "the data directory must be a plain absolute path")
		}
	case moveTargetS3:
		if !a.moveSkipCaps && !a.externalAllowed() {
			return errL("şirket S3'üne taşıma Enterprise \"immutable_vault\" özelliğini gerektirir (harici S3 için bugün de gerekir)", "moving to the company S3 needs the Enterprise \"immutable_vault\" capability (external S3 needs it today as well)")
		}
		p := &req.Params
		p.Endpoint = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(p.Endpoint, "https://"), "http://"))
		if h, _, err := net.SplitHostPort(p.Endpoint); err != nil || h == "" {
			if p.Endpoint == "" || strings.Contains(p.Endpoint, "/") {
				return errL("S3 adresi host:port biçiminde olmalı", "the S3 endpoint must be host:port")
			}
			if p.Secure {
				p.Endpoint += ":443"
			}
		}
		if p.Bucket == "" {
			return errL("bucket adı gerekli", "the bucket name is required")
		}
		if p.Auth != "" && p.Auth != "iam" {
			return errL("erişim yolu anahtar ya da iam olmalı", "access must be keys or iam")
		}
		if p.Auth == "" && (p.AccessKey == "" || req.SecretKey == "") {
			return errL("erişim anahtarı ve gizli anahtar gerekli", "access key and secret key are required")
		}
	default:
		return errL("hedef witness ya da s3 olmalı", "the target must be witness or s3")
	}
	return nil
}

// archiveEstimateFor: a size estimate from the registered archive and the measured ratios (if eps > 0 is given that is used).
func (a *Assurance) archiveEstimateFor(ctx context.Context, cfg coldtier.Config, eps float64) archivesize.ArchiveEstimate {
	in := archivesize.ArchiveEstimateInput{EPS: eps, ColdYears: cfg.ColdYears}
	if db := a.pg(); db != nil {
		var rows int64
		_ = db.QueryRowContext(ctx, `SELECT coalesce(sum(rows),0) FROM cold_days`).Scan(&rows)
		in.ArchivedRows = rows
		if st, err := coldtier.Open(cfg); err == nil && cfg.Enabled() && rows > 0 {
			if _, b, err := st.Usage(ctx, coldtier.DailyPrefix); err == nil {
				in.ArchivedBytes = b
			}
			if _, b, err := st.Usage(ctx, "backups/"); err == nil {
				in.BackupsBytes = b
			}
		}
		if eps <= 0 {
			var days int
			_ = db.QueryRowContext(ctx, `SELECT count(DISTINCT day) FROM cold_days`).Scan(&days)
			if days > 0 && rows > 0 {
				in.EPS = float64(rows) / float64(days) / 86400
			}
		}
	}
	return archivesize.EstimateArchive(in)
}
