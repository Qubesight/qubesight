// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package updater implements QubeSight's in-app patch engine. It verifies a signed patch, loads its images, applies
// expand-only database migrations through the new control-plane image, and replaces services with a blue/green rollout:
// a replica on the new image is started next to the old one, checked, receives traffic through the gateway, and only then
// is the old replica drained and retired. Every step is journaled to disk, so the run survives a restart of the updater
// and can always be rolled back to the exact images that were running before.
//
// The updater is the only component that talks to the Docker daemon. It exposes a small token-protected HTTP API to
// the control plane and never accepts free-form commands: every Docker invocation is a fixed argv template whose
// variable parts (service names, container ids, image references) are validated first.
package updater

import (
	"time"

	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/patch"
)

// Step statuses.
const (
	StepPending    = "pending"
	StepRunning    = "running"
	StepDone       = "done"
	StepFailed     = "failed"
	StepSkipped    = "skipped"
	StepRolledBack = "rolled_back"
)

// Run states.
const (
	RunRunning     = "running"
	RunRollingBack = "rolling_back"
	RunSucceeded   = "succeeded"
	// RunRolledBack: the run failed (or was aborted) and everything was restored to the previous release.
	RunRolledBack = "rolled_back"
	// RunFailed: the run failed and the automatic rollback could not complete; the operator must intervene.
	RunFailed = "failed"
)

// Run kinds.
const (
	KindPatch    = "patch"
	KindRollback = "rollback"
)

// ImageRef identifies an image by the reference compose should use and its content ID.
type ImageRef struct {
	Ref string `json:"ref"`
	ID  string `json:"id"`
	// Held is set by the load_images step of a patch run, after the loaded image passed the identity check (steps.go: imageMatchesSigned). ID is what the signed manifest names (the
	// configuration digest); Held is what THIS host's runtime calls the loaded image (docker image inspect .Id, and the image of a container created from it): the same digest on the
	// classic Docker store and on Podman, the manifest digest on Docker with the containerd image store. The updater's own record, never part of the signed manifest.
	Held string `json:"held,omitempty"`
}

// Same reports whether id, as this host's runtime names an image or a container's image (a replica's ImageID), is the image this reference stands for: the signed ID, or the ID the
// runtime reported for the verified loaded image.
func (r ImageRef) Same(id string) bool {
	id = imageid.NormID(id)
	if id == "" {
		return false
	}
	return id == imageid.NormID(r.ID) || (r.Held != "" && id == imageid.NormID(r.Held))
}

// PinRef is a reference by which the runtime can find the image when no tag may be trusted: the ID the runtime reported for the verified loaded image, otherwise the signed ID (the same
// string on the classic Docker store and on Podman). The configuration digest alone is not resolvable on Docker with the containerd image store.
func (r ImageRef) PinRef() string {
	if r.Held != "" {
		return r.Held
	}
	return r.ID
}

// PlanService is the per-service part of a run plan.
type PlanService struct {
	Name     string   `json:"name"`
	Strategy string   `json:"strategy"`
	Target   ImageRef `json:"target"`
	// Previous is captured from the running replica at the start of the run and is what a rollback restores.
	Previous ImageRef `json:"previous"`
}

// Step is one entry of a run's checklist.
type Step struct {
	ID         string `json:"id"`
	TitleKey   string `json:"title_key"`
	Service    string `json:"service,omitempty"`
	Status     string `json:"status"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	Message    string `json:"message,omitempty"`
}

// Event is one line of the run's log. Key + Args let the UI localize it; Message is the English fallback.
type Event struct {
	Seq     int               `json:"seq"`
	Time    string            `json:"time"`
	Step    string            `json:"step,omitempty"`
	Level   string            `json:"level"` // info | warn | error
	Key     string            `json:"key"`
	Args    map[string]string `json:"args,omitempty"`
	Message string            `json:"message"`
}

// Run is the persisted state of one patch (or rollback) execution.
type Run struct {
	ID          string        `json:"id"`
	Kind        string        `json:"kind"`
	PatchID     string        `json:"patch_id"`
	Operator    string        `json:"operator"`
	FromVersion string        `json:"from_version"`
	ToVersion   string        `json:"to_version"`
	State       string        `json:"state"`
	Error       string        `json:"error,omitempty"`
	ErrorStep   string        `json:"error_step,omitempty"`
	StartedAt   string        `json:"started_at"`
	FinishedAt  string        `json:"finished_at,omitempty"`
	Steps       []Step        `json:"steps"`
	Services    []PlanService `json:"services"`
	Pct         int           `json:"pct"`
	// Committed is true once .env points at the new images; a failure after that point also restores .env.
	Committed    bool   `json:"committed"`
	RollbackSafe bool   `json:"rollback_safe"`
	BackupDir    string `json:"backup_dir,omitempty"`
	SchemaBefore int    `json:"schema_before,omitempty"`
	SchemaAfter  int    `json:"schema_after,omitempty"`
	Resumes      int    `json:"resumes,omitempty"`
	AbortRequest bool   `json:"abort_requested,omitempty"`
	// Aborted is true when the run ended because the operator stopped it (as opposed to a failed step).
	Aborted bool `json:"aborted,omitempty"`
	// AcceptedInfra: infrastructure services that were not healthy at the start and whose failed or unfinished "Update infrastructure" run the administrator
	// explicitly accepted as the reason to continue (the patch is the way to fix them). The preflight skips the health requirement for these only.
	AcceptedInfra []string `json:"accepted_infra,omitempty"`
}

// Summary is the compact form of a Run used in lists.
type Summary struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	PatchID     string `json:"patch_id"`
	Operator    string `json:"operator"`
	FromVersion string `json:"from_version"`
	ToVersion   string `json:"to_version"`
	State       string `json:"state"`
	Error       string `json:"error,omitempty"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
	Pct         int    `json:"pct"`
}

// Summary returns the list form of the run.
func (r *Run) Summary() Summary {
	return Summary{ID: r.ID, Kind: r.Kind, PatchID: r.PatchID, Operator: r.Operator, FromVersion: r.FromVersion, ToVersion: r.ToVersion,
		State: r.State, Error: r.Error, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Pct: r.Pct}
}

// Terminal reports whether the run has finished.
func (r *Run) Terminal() bool {
	return r.State == RunSucceeded || r.State == RunRolledBack || r.State == RunFailed
}

// PatchRecord is a staged (uploaded and verified) patch as shown to the operator.
type PatchRecord struct {
	ID           string              `json:"id"`
	Filename     string              `json:"filename"`
	UploadedAt   string              `json:"uploaded_at"`
	UploadedBy   string              `json:"uploaded_by"`
	Verification *patch.Verification `json:"verification"`
	// Compatible is false when the installed release/architecture cannot take this patch; CompatError says why.
	Compatible  bool     `json:"compatible"`
	CompatError string   `json:"compat_error,omitempty"`
	Installed   string   `json:"installed_version"`
	Plan        []Step   `json:"plan"`
	Warnings    []string `json:"warnings,omitempty"`
	// Applied is set after a successful run of this patch.
	Applied bool `json:"applied"`
	// SourceSwitch (2.0.140): an admin marked this package as the official build replacing a source build of the same version
	// (MarkSourceSwitch); only then a same-version package is compatible.
	SourceSwitch bool `json:"source_switch,omitempty"`
}

// HistoryEntry is one completed run kept for the audit trail.
type HistoryEntry struct {
	RunID         string        `json:"run_id"`
	Kind          string        `json:"kind"`
	PatchID       string        `json:"patch_id"`
	PackageSHA256 string        `json:"package_sha256,omitempty"`
	SignerKeyID   string        `json:"signer_key_id,omitempty"`
	FromVersion   string        `json:"from_version"`
	ToVersion     string        `json:"to_version"`
	Operator      string        `json:"operator"`
	State         string        `json:"state"`
	Error         string        `json:"error,omitempty"`
	StartedAt     string        `json:"started_at"`
	FinishedAt    string        `json:"finished_at"`
	Services      []PlanService `json:"services,omitempty"`
	RollbackSafe  bool          `json:"rollback_safe"`
	SchemaBefore  int           `json:"schema_before,omitempty"`
	SchemaAfter   int           `json:"schema_after,omitempty"`
}

// Release records which release is installed and what it replaced (enough to roll back one step).
type Release struct {
	Version  string `json:"version"`
	Since    string `json:"since"`
	RunID    string `json:"run_id,omitempty"`
	PatchID  string `json:"patch_id,omitempty"`
	Previous *struct {
		Version  string        `json:"version"`
		Services []PlanService `json:"services"`
		// RollbackSafe mirrors the patch flag: the previous release tolerates the current schema.
		RollbackSafe bool `json:"rollback_safe"`
	} `json:"previous,omitempty"`
}

// ReplicaView is one container of a service as shown in the UI.
type ReplicaView struct {
	Name    string `json:"name"`
	ShortID string `json:"short_id"`
	Image   string `json:"image"`
	ImageID string `json:"image_id"`
	State   string `json:"state"`
	Health  string `json:"health,omitempty"`
	Created string `json:"created"`
	// Role is "current" for a single replica, "old" / "new" while a rollout has both running.
	Role string `json:"role"`
}

// ServiceView groups the replicas of a compose service.
type ServiceView struct {
	Name     string        `json:"name"`
	Replicas []ReplicaView `json:"replicas"`
}

// State is what GET /v1/state returns.
type State struct {
	InstalledVersion string        `json:"installed_version"`
	Since            string        `json:"since,omitempty"`
	Services         []ServiceView `json:"services"`
	Gateway          *GatewayView  `json:"gateway,omitempty"`
	CurrentRun       *Summary      `json:"current_run,omitempty"`
	LastRun          *Summary      `json:"last_run,omitempty"`
	CanRollback      bool          `json:"can_rollback"`
	RollbackTo       string        `json:"rollback_to,omitempty"`
	// RollbackBlocked: why a return to RollbackTo is not offered ("images_missing": the previous images are gone from this host);
	// RollbackMissing lists the services concerned.
	RollbackBlocked string   `json:"rollback_blocked,omitempty"`
	RollbackMissing []string `json:"rollback_missing,omitempty"`
	// ImageDrift: running containers whose image is not the one .env configures for their service (none while a run is active).
	ImageDrift []ImageDrift `json:"image_drift,omitempty"`
	// InstallDir / InstallMissing (2.0.140): the install directory this updater serves and the required files or config paths that are gone from it
	// (install_health.go). Empty InstallMissing means the directory is intact.
	InstallDir     string   `json:"install_dir,omitempty"`
	InstallMissing []string `json:"install_missing,omitempty"`
	// BrokerReport (2.0.141): whether the Redpanda broker's daily usage report to the vendor is switched off (broker_report.go); absent when the watch is off.
	BrokerReport   *BrokerReportView `json:"broker_usage_report,omitempty"`
	DockerOK       bool              `json:"docker_ok"`
	DockerError    string            `json:"docker_error,omitempty"`
	TrustedKeys    []KeyView         `json:"trusted_keys"`
	MaxUploadBytes int64             `json:"max_upload_bytes"`
}

// GatewayView is the routing mode the updater last wrote.
type GatewayView struct {
	Mode       string `json:"mode"`
	Generation int64  `json:"generation"`
}

// KeyView names a trusted signing key without exposing key material.
type KeyView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// PublicStatus is the coarse, unauthenticated progress the gateway relays to browsers that cannot reach the API.
type PublicStatus struct {
	State     string `json:"state"` // idle | running | rolling_back | succeeded | rolled_back | failed
	Pct       int    `json:"pct"`
	UpdatedAt string `json:"updated_at"`
}

// Timeouts bounds each wait in a run. Tests shrink them.
type Timeouts struct {
	Healthy    time.Duration // a new replica must become healthy
	Worker     time.Duration // ... for the worker (slower start)
	Drain      time.Duration // in-flight requests on the old replica
	Poll       time.Duration // polling interval
	Settle     time.Duration // post-commit observation window
	GatewayAck time.Duration
}

// DefaultTimeouts are the production waits.
func DefaultTimeouts() Timeouts {
	return Timeouts{Healthy: 3 * time.Minute, Worker: 4 * time.Minute, Drain: 45 * time.Second, Poll: 2 * time.Second, Settle: 20 * time.Second, GatewayAck: 15 * time.Second}
}

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }
