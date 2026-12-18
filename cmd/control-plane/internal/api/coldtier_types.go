// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"io"
	"time"
)

// Cold tier (immutable archive) API - the interface contract:
//
//	GET  /api/v1/assurance/coldtier/config     -> ColdTierConfigView               (admin, auditor)
//	PUT  /api/v1/assurance/coldtier/config     <- ColdTierConfigInput -> ColdTierConfigView   (admin)
//	POST /api/v1/assurance/coldtier/test       <- ColdTierConfigInput -> ColdTierTestResult    (admin; tests without saving)
//	GET  /api/v1/assurance/coldtier/status     -> ColdTierStatus                   (admin, auditor)
//	GET  /api/v1/assurance/coldtier/blocks     ?from&to (RFC3339) &status=ok|violation|pending|all &limit -> {blocks: []ColdBlock}
//	GET  /api/v1/assurance/coldtier/violations ?limit -> {violations: []ColdViolation}
//	POST /api/v1/assurance/coldtier/verify     <- {from?, to?} -> ColdVerifyRun      (admin; manual verification)
//	POST /api/v1/assurance/coldtier/vault      <- ColdVaultDeployInput -> ColdVaultJob (admin; Enterprise immutable_vault: install a locked MinIO on a separate server)
//	GET  /api/v1/assurance/coldtier/vault      -> ColdVaultJob (last job)

// ColdTierConfigView is the setting as shown on screen (the secret key is never returned).
type ColdTierConfigView struct {
	Mode              string `json:"mode"` // off | local | external
	HotDays           int    `json:"hot_days"`
	HotMode           string `json:"hot_mode"`         // days | disk
	HotDiskPercent    int    `json:"hot_disk_percent"` // fill limit in disk mode
	ColdYears         int    `json:"cold_years"`
	Endpoint          string `json:"endpoint"`
	Secure            bool   `json:"secure"`
	Bucket            string `json:"bucket"`
	AccessKey         string `json:"access_key"`
	SecretSet         bool   `json:"secret_set"`
	Auth              string `json:"auth,omitempty"`      // "" (key) | iam (cloud identity)
	LockMode          string `json:"lock_mode,omitempty"` // COMPLIANCE | GOVERNANCE
	LiveFinalizeHours int    `json:"live_finalize_hours"`
	// Placement: "" | witness (the product-managed archive on the witness node). CAPEM: the CA of the https endpoint (public certificate; the private key is never kept).
	Placement    string    `json:"placement,omitempty"`
	CAPEM        string    `json:"ca_pem,omitempty"`
	ConfiguredAt time.Time `json:"configured_at"`
	ConfiguredBy string    `json:"configured_by"`
	// ExternalAllowed: the licence includes Enterprise immutable_vault (external mode and vault installation).
	ExternalAllowed bool `json:"external_allowed"`
	// FromInstall: the setting was given at install time and has not been changed from the UI yet.
	FromInstall bool `json:"from_install"`
}

// ColdTierConfigInput is the setting to be saved (if secret_key is empty the saved one is kept).
type ColdTierConfigInput struct {
	Mode              string `json:"mode"`
	HotDays           int    `json:"hot_days"`
	HotMode           string `json:"hot_mode"`
	HotDiskPercent    int    `json:"hot_disk_percent"`
	ColdYears         int    `json:"cold_years"`
	Endpoint          string `json:"endpoint"`
	Secure            bool   `json:"secure"`
	Bucket            string `json:"bucket"`
	AccessKey         string `json:"access_key"`
	SecretKey         string `json:"secret_key"`
	LiveFinalizeHours int    `json:"live_finalize_hours"`
	// Auth: empty (key) | iam (cloud identity: AWS instance role, no key is given). If it comes empty and the store (address + bucket) is the same, the saved
	// value is kept. LockMode: COMPLIANCE (default) | GOVERNANCE (trial only); same rule.
	Auth     string `json:"auth,omitempty"`
	LockMode string `json:"lock_mode,omitempty"`
	// Placement and CAPEM are pointers: if the field is not sent at all (old UI) the saved value is kept for the same store; if "" is sent it is cleared.
	Placement *string `json:"placement,omitempty"`
	CAPEM     *string `json:"ca_pem,omitempty"`
}

// ColdTierTestResult is the connection and lock test.
type ColdTierTestResult struct {
	OK           bool   `json:"ok"`
	Reachable    bool   `json:"reachable"`
	BucketReady  bool   `json:"bucket_ready"` // the bucket exists/was created and its lock is on
	LockMode     string `json:"lock_mode"`    // COMPLIANCE
	LockYears    int    `json:"lock_years"`
	LockDays     int    `json:"lock_days"`     // bucket default (block files); extended to ColdYears years after the daily files are written
	DeleteDenied bool   `json:"delete_denied"` // the attempt to delete the test object was rejected (the lock really works)
	ClickHouse   bool   `json:"clickhouse"`    // ClickHouse could write to and read from the store
	Error        string `json:"error,omitempty"`
	// TLS (https): the server certificate was verified in the Go client including name/IP (ClickHouse verifies only the chain; for the same endpoint this probe takes over name verification for both).
	CertSHA256   string `json:"cert_sha256,omitempty"`
	CertDaysLeft int    `json:"cert_days_left,omitempty"`
	CertExpiring bool   `json:"cert_expiring,omitempty"` // less than 60 days to expiry
	ErrorEN      string `json:"error_en,omitempty"`
	ClockSkewSec int    `json:"clock_skew_sec,omitempty"`
}

// ColdRunnerInfo is the process that runs the cold tier jobs.
type ColdRunnerInfo struct {
	Kind         string    `json:"kind"`                    // worker | control-plane
	Node         string    `json:"node"`                    // cluster node name; empty on a single server
	Host         string    `json:"host,omitempty"`          // host name (the container id in a container)
	NodeInferred bool      `json:"node_inferred,omitempty"` // the node name was derived from the cluster definition (the worker did not report its name)
	At           time.Time `json:"at,omitempty"`            // last heartbeat
}

// ColdRunnerNode is a process that runs the cold tier loop (or is ready to): a per-node heartbeat and that process's own round result.
type ColdRunnerNode struct {
	Kind         string    `json:"kind"`                    // worker | control-plane
	Node         string    `json:"node"`                    // cluster node name; empty on a single server
	Host         string    `json:"host,omitempty"`          // host name (the container id in a container)
	NodeInferred bool      `json:"node_inferred,omitempty"` // the node name was derived from the cluster definition
	Version      string    `json:"version,omitempty"`       // the process version
	At           time.Time `json:"at"`                      // last heartbeat
	Fresh        bool      `json:"fresh"`                   // heartbeat within the last 3 minutes
	Active       bool      `json:"active"`                  // this process ran the round most recently (the cluster lock is on it)
	LastRunAt    time.Time `json:"last_run_at,omitzero"`    // the last moment it took the cluster lock and ran the round
	LastOKAt     time.Time `json:"last_ok_at,omitzero"`     // last round without errors
	LastExportAt time.Time `json:"last_export_at,omitzero"` // the last moment this process transferred rows to the locked store
	LastError    string    `json:"last_error,omitempty"`
	LastErrorAt  time.Time `json:"last_error_at,omitzero"`
	Failing      bool      `json:"failing,omitempty"` // son turu hatayla bitti
	Legacy       bool      `json:"legacy,omitempty"`  // old-version worker: only the shared heartbeat exists (the round result is unknown)
	// Waiting: this process does not take part in rounds (archive_unreachable: the store is not visible from this process); WaitingReason: the probe reason code; WaitingSince: since when.
	Waiting       string    `json:"waiting,omitempty"`
	WaitingReason string    `json:"waiting_reason,omitempty"`
	WaitingSince  time.Time `json:"waiting_since,omitzero"`
}

// ColdTierStatus is the summary state on the dashboard.
type ColdTierStatus struct {
	Enabled   bool   `json:"enabled"`
	Mode      string `json:"mode"`
	ColdYears int    `json:"cold_years"` // lock period of the daily files
	// Runner: the process that runs the background jobs ("worker - <server>" or, as a fallback, "control-plane").
	Runner string `json:"runner"`
	// RunnerInfo: the same information parsed for the screen (node name primary, host/container name secondary).
	RunnerInfo ColdRunnerInfo `json:"runner_info"`
	// Runners: per-node view (every worker; if there is no worker, the control-plane running as a fallback). The running one comes first.
	Runners []ColdRunnerNode `json:"runners"`
	// Transfer
	ExportedThrough time.Time `json:"exported_through"` // the blocks up to this moment were transferred
	LagSeconds      int64     `json:"lag_seconds"`
	BacklogBlocks   int64     `json:"backlog_blocks"` // blocks waiting to be transferred (arriving late)
	Blocks          int64     `json:"blocks"`
	Rows            int64     `json:"rows"`
	LastExportAt    time.Time `json:"last_export_at"`
	LastError       string    `json:"last_error,omitempty"`
	LastErrorAt     time.Time `json:"last_error_at"`
	// Depo
	Store ColdStoreInfo `json:"store"`
	// Verification
	Verify ColdVerifySummary `json:"verify"`
	// Hot tier
	Hot ColdHotInfo `json:"hot"`
	// Finalisation of Guardium live rows
	PendingLiveRows int64 `json:"pending_live_rows"` // live rows not yet merged with the archive/not yet finalised
	// Daily files
	Daily ColdDailyInfo `json:"daily"`
	// Late-appearing rows: delay window, transfer wait (reason), completion errors, those awaiting approval, permanent records (2.0.138)
	Late ColdLateInfo `json:"late"`
	// Gate: the reason if the cold tier round is skipped because of the version gate (old node / mixed version); otherwise empty.
	Gate *ColdVersionGate `json:"version_gate,omitempty"`
	// Reach: per-node store reachability (which node cannot see the store, why, since when; certificate expiry).
	Reach []coldReach `json:"reach"`
	// ArchiveDisk: the state of the archive file system and the pause (2.0.140); empty if it cannot be measured.
	ArchiveDisk *ColdArchiveDisk `json:"archive_disk,omitempty"`
}

// ColdDailyInfo is the state of daily merging.
type ColdDailyInfo struct {
	Days           int64     `json:"days"`            // event days that have a daily file
	Files          int64     `json:"files"`           // daily files (late rows are an extra file)
	Rows           int64     `json:"rows"`            // rows in the daily files
	MergedThrough  string    `json:"merged_through"`  // newest merged event day (YYYYMMDD)
	UnmergedBlocks int64     `json:"unmerged_blocks"` // blocks whose day has not been merged yet (their data is only in the 10-minute files)
	PurgedBlocks   int64     `json:"purged_blocks"`   // blocks whose short lock expired and were deleted (their data is in the daily file)
	Unsealed       int64     `json:"unsealed"`        // daily files whose long lock has not been set yet
	DaysChecked    int64     `json:"days_checked"`
	DaysOK         int64     `json:"days_ok"`
	DayViolations  int64     `json:"day_violations"`
	DaysPending    int64     `json:"days_pending"`
	RetainUntilMin time.Time `json:"retain_until_min"` // earliest lock expiry of the daily files
}

type ColdStoreInfo struct {
	Endpoint  string `json:"endpoint"`
	Bucket    string `json:"bucket"`
	LockMode  string `json:"lock_mode"`
	LockYears int    `json:"lock_years"`
	LockDays  int    `json:"lock_days"` // the default lock in days (block files)
	// Tampered: tampering found in the store in the last 7 days (a hidden / overwritten / modified file); the original version stays locked.
	Tampered  int64     `json:"tampered"`
	Objects   int64     `json:"objects"`
	Bytes     int64     `json:"bytes"`
	CheckedAt time.Time `json:"checked_at"`
	Reachable bool      `json:"reachable"`
	Error     string    `json:"error,omitempty"`
}

type ColdVerifySummary struct {
	LastRunAt       time.Time `json:"last_run_at"`
	BlocksChecked   int64     `json:"blocks_checked"`
	OK              int64     `json:"ok"`
	Violations      int64     `json:"violations"` // open (unresolved) violation blocks
	Pending         int64     `json:"pending"`    // blocks not yet verified
	VerifiedThrough time.Time `json:"verified_through"`
}

type ColdHotInfo struct {
	HotDays     int       `json:"hot_days"`
	HotMode     string    `json:"hot_mode"`
	DiskPercent int       `json:"hot_disk_percent"`
	OldestMonth string    `json:"oldest_month"`      // ClickHouse'ta kalan en eski ay (YYYYMM)
	Cutoff      time.Time `json:"cutoff"`            // events older than this date are read from cold only
	NextDrop    string    `json:"next_drop"`         // the next month to be deleted (if its transfer is complete)
	Blocked     string    `json:"blocked,omitempty"` // why the deletion is waiting (e.g. an untransferred block exists)
	BlockedEN   string    `json:"blocked_en,omitempty"`
}

// ColdBlock is the record of one block transfer.
type ColdBlock struct {
	Merged     bool      `json:"merged"` // all event days have moved to the daily file
	Purged     bool      `json:"purged"` // the block files were deleted (the data is in the daily file)
	BlockStart time.Time `json:"block_start"`
	Kind       string    `json:"kind"` // blk | fin
	Rows       int64     `json:"rows"`
	Days       []string  `json:"days"`
	Digest     string    `json:"digest"`
	ExportedAt time.Time `json:"exported_at"`
	VerifiedAt time.Time `json:"verified_at"`
	Status     string    `json:"status"` // pending | ok | violation | cold_only (deleted from hot: the data is only in the locked store)
	Detail     string    `json:"detail,omitempty"`
	DetailEN   string    `json:"detail_en,omitempty"` // the English of the detail (derived at read time; empty if unknown)
}

// ColdViolation is a block or event day where the data in ClickHouse was found to differ from the locked copy. The locked copy is the record of truth.
type ColdViolation struct {
	BlockStart time.Time        `json:"block_start"` // block start; for kind=day, the start of the event day (UTC)
	Kind       string           `json:"kind"`        // blk | fin | day
	DetectedAt time.Time        `json:"detected_at"`
	Missing    int64            `json:"missing"`  // in the locked copy, not in ClickHouse (deleted)
	Modified   int64            `json:"modified"` // on both sides, the content differs
	Extra      int64            `json:"extra"`    // in ClickHouse, not in the locked copy (added later)
	Samples    []ColdDiffSample `json:"samples"`  // at most 20
	// Completable: there are only rows added later (none deleted/modified); an administrator can say "complete the archive with these N rows" (POST late/complete).
	Completable bool `json:"completable"`
	// AckStatus: the state of the approval request for this violation (requested | running | failed | ""): while waiting for approval or while executing it cannot be requested again.
	AckStatus  string `json:"ack_status,omitempty"`
	AckError   string `json:"ack_error,omitempty"`
	AckErrorEN string `json:"ack_error_en,omitempty"`
	// Digest: the digest of the unlocked (added later) row set (count:sum:xor, from (log_id, received_at) pairs). The approval pins this SET; it is recomputed before execution.
	Digest string `json:"digest,omitempty"`
	// Days: the event days of the unlocked rows (UTC, YYYYMMDD; at most 31).
	Days []string `json:"days,omitempty"`
	// Acceptable: an administrator can decide "seal without these rows" (POST late/accept): the rows are taken into a locked quarantine and do not enter the archive record.
	Acceptable bool `json:"acceptable,omitempty"`
}

// ColdDiffSample: the locked (original) and current state of the same log_id; field name -> value (only the differing fields + identity/time).
type ColdDiffSample struct {
	LogID    string            `json:"log_id"`
	Change   string            `json:"change"` // missing | modified | extra
	Original map[string]string `json:"original,omitempty"`
	Current  map[string]string `json:"current,omitempty"`
	// NewerVersion: the extra row's log_id already exists in the archive with a different received_at (a newer version of the same event: a rewritten row).
	NewerVersion bool `json:"newer_version,omitempty"`
}

// ColdVerifyRun is the result of a verification round.
type ColdVerifyRun struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Blocks     int64     `json:"blocks"`
	Days       int64     `json:"days"` // event days checked (daily files)
	OK         int64     `json:"ok"`
	Violations int64     `json:"violations"`
	Error      string    `json:"error,omitempty"`
	// Late: the permanent record of rows added to the locked copy as late rows (total and latest records): the verification output shows these explicitly.
	LateRows    int64            `json:"late_rows"`
	LateRecords []ColdLateRecord `json:"late_records"`
	// Exceptions: rows NOT taken into the archive by "seal without these rows" decisions (permanent record; the violation stays in this list).
	Exceptions []ColdLateException `json:"accepted_exceptions"`
	// ExceptionsTotal: the total number of decisions; ExceptionsMore: the number of decisions that do not fit in Exceptions (EXACT).
	ExceptionsTotal int64 `json:"accepted_exceptions_total"`
	ExceptionsMore  int64 `json:"accepted_exceptions_more"`
}

// ColdVaultDeployInput, Enterprise: installing a locked MinIO on a separate server (with the product's SSH key; the server is authorised once with a password, as in "Add cluster node").
// The address and keys of the installed store are written to the setting and the mode becomes external.
type ColdVaultDeployInput struct {
	Host      string `json:"host"`
	SSHUser   string `json:"ssh_user"`
	SSHPort   int    `json:"ssh_port"`
	Password  string `json:"password,omitempty"` // only at the first authorisation; not stored
	Port      int    `json:"port"`               // MinIO S3 port (default 9400)
	DataDir   string `json:"data_dir"`           // default /srv/qubesight-vault
	ColdYears int    `json:"cold_years"`
	HotDays   int    `json:"hot_days"`
	// HostKeyFP: the SSH host key fingerprint the user approved at install time ("SHA256:..."); if given, the key the server presents must
	// match it (if it does not match, the password is not sent). If empty, the presented key is pinned (the flow in the UI).
	HostKeyFP string `json:"host_key_fp,omitempty"`
	// ImageTar: the vault image (docker save output). If given, the image is loaded from here (offline install: the install script streams its own image).
	ImageTar io.Reader `json:"-"`

	container string // for testing; if empty, qubesight-vault
	image     string // for testing; if empty, coldVaultImage
}

// ColdVaultJob is the state of the vault installation job.
type ColdVaultJob struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind,omitempty"` // deploy | upgrade
	State     string          `json:"state"`          // running | succeeded | failed
	Host      string          `json:"host"`
	Steps     []ColdVaultStep `json:"steps"`
	Endpoint  string          `json:"endpoint,omitempty"`
	Error     string          `json:"error,omitempty"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
}

type ColdVaultStep struct {
	ID     string `json:"id"`     // connect | runtime | image | start | bucket | probe | configure
	Status string `json:"status"` // pending | running | done | failed
	Detail string `json:"detail,omitempty"`
}
