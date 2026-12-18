// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"errors"
	"time"
)

var (
	ErrInvalidTokenFormat        = errors.New("invalid license token format: expected RFC 7515 3-part JWS compact token")
	ErrUnsupportedAlgorithm      = errors.New("unsupported or disallowed algorithm in license header: only allowlisted algorithms are permitted")
	ErrAlgorithmNoneForbidden    = errors.New("algorithm 'none' is strictly prohibited")
	ErrUnknownKeyID              = errors.New("unknown or untrusted public key ID (kid) in license token")
	ErrNoTrustedKeys             = errors.New("this build has no trusted licence signing key: offline licence files cannot be verified")
	ErrInvalidSignature          = errors.New("cryptographic signature verification failed for license token")
	ErrLicenseNotYetValid        = errors.New("license token is not yet valid (not_before time is in the future)")
	ErrLicenseExpired            = errors.New("license token has expired and grace period has elapsed")
	ErrClockRollbackDetected     = errors.New("system clock rollback detected: current time is behind previously recorded time")
	ErrDeploymentMismatch        = errors.New("license deployment_id does not match target deployment")
	ErrNodeBindingMismatch       = errors.New("current node is not permitted by license node_bindings")
	ErrAssetLimitExceeded        = errors.New("monitored database asset count exceeds licence limit")
	ErrInvalidMarketplacePlan    = errors.New("unauthorized or unrecognized marketplace plan ID")
	ErrMarketplaceAuthFailed     = errors.New("marketplace authentication or customer token verification failed")
	ErrDuplicateMeteringRecord   = errors.New("duplicate metering record: usage already recorded for this hour")
	ErrMarketplaceNetworkOffline = errors.New("marketplace network endpoint unavailable")
	ErrUnsupportedProvider       = errors.New("unsupported marketplace provider")
)

// LicenseProvider defines the origin of the entitlement.
type LicenseProvider string

const (
	ProviderOffline LicenseProvider = "offline_file"
	ProviderAWS     LicenseProvider = "aws_marketplace"
	ProviderAzure   LicenseProvider = "azure_marketplace"
	ProviderGCP     LicenseProvider = "gcp_marketplace"
)

// NormalizeProvider maps legacy/alternative provider names to canonical constants.
func NormalizeProvider(p string) LicenseProvider {
	switch p {
	case "offline", "offline_file", "":
		return ProviderOffline
	case "aws", "aws_marketplace":
		return ProviderAWS
	case "azure", "azure_marketplace":
		return ProviderAzure
	case "gcp", "gcp_marketplace":
		return ProviderGCP
	default:
		return LicenseProvider(p)
	}
}

// OfferType defines the commercial model of the entitlement.
type OfferType string

const (
	OfferBYOL     OfferType = "byol"
	OfferContract OfferType = "contract"
	OfferMetered  OfferType = "metered"
)

// LicenseHeader represents the cryptographic JWS header.
type LicenseHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ,omitempty"`
}

// LicenseClaims represents the signed payload of a Qubesight EE license.
type LicenseClaims struct {
	LicenseID             string   `json:"license_id"`
	CustomerID            string   `json:"customer_id"`
	Edition               string   `json:"edition"`              // "enterprise", "standard"
	Provider              string   `json:"provider,omitempty"`   // "offline_file", "aws_marketplace", "azure_marketplace", "gcp_marketplace"
	OfferType             string   `json:"offer_type,omitempty"` // "byol", "contract", "metered"
	SubscriptionID        string   `json:"subscription_id,omitempty"`
	PlanID                string   `json:"plan_id,omitempty"`
	Entitlements          []string `json:"entitlements"` // "all", "guardium_sync", "sso", "restore_analysis", "compliance_reporting"
	IssuedAt              int64    `json:"issued_at"`
	NotBefore             int64    `json:"not_before"`
	ExpiresAt             int64    `json:"expires_at"`
	GracePeriodDays       int      `json:"grace_period_days"`
	DeploymentID          string   `json:"deployment_id,omitempty"`
	NodeBindings          []string `json:"node_bindings,omitempty"`
	MaxMonitoredDatabases int      `json:"max_monitored_databases"` // -1 or 0 for unconstrained
	LicenseSequence       int      `json:"license_sequence,omitempty"`
	// VerifiedAt / OfflineGraceSeconds: cloud marketplace entitlement only. The moment of the last successful check and how long Enterprise stays on
	// without a new successful check (if the marketplace API is unreachable; log ingest never stops in any case).
	VerifiedAt          int64 `json:"verified_at,omitempty"`
	OfflineGraceSeconds int64 `json:"offline_grace_seconds,omitempty"`
}

// marketplaceUnverified says that the marketplace entitlement's period after the last successful check has run out.
func (c *LicenseClaims) marketplaceUnverified(now time.Time) bool {
	return c != nil && c.VerifiedAt > 0 && c.OfflineGraceSeconds > 0 && now.Unix() > c.VerifiedAt+c.OfflineGraceSeconds
}

// LicenseStatus represents the public/API view of license state.
type LicenseStatus struct {
	Valid                      bool       `json:"valid"`
	Active                     bool       `json:"active"`
	LicenseID                  string     `json:"license_id"`
	CustomerID                 string     `json:"customer_id"`
	Edition                    string     `json:"edition"`
	Provider                   string     `json:"provider"`
	OfferType                  string     `json:"offer_type"`
	SubscriptionID             string     `json:"subscription_id,omitempty"`
	PlanID                     string     `json:"plan_id,omitempty"`
	IssuedAt                   time.Time  `json:"issued_at"`
	NotBefore                  time.Time  `json:"not_before"`
	ExpiresAt                  time.Time  `json:"expires_at"`
	DaysRemaining              int        `json:"days_remaining"`
	IsExpired                  bool       `json:"is_expired"`
	InGracePeriod              bool       `json:"in_grace_period"`
	DeploymentID               string     `json:"deployment_id,omitempty"`
	NodeBindings               []string   `json:"node_bindings,omitempty"`
	MaxMonitoredDatabases      int        `json:"max_monitored_databases"`
	CurrentMonitoredDatabases  int        `json:"current_monitored_databases"`
	Entitlements               []string   `json:"entitlements"`
	UndeliveredMeteringRecords int        `json:"undelivered_metering_records"`
	LastMeteringSync           *time.Time `json:"last_metering_sync,omitempty"`
	Message                    string     `json:"message"`
	// MessageCode: the machine-readable counterpart of Message (the UI shows it in its own language): community | active | grace | expired.
	MessageCode     string `json:"message_code"`
	GracePeriodDays int    `json:"grace_period_days,omitempty"`
	// MonitoredWindowDays: the window in which CurrentMonitoredDatabases is counted (database servers whose activity was seen in the logs in the last N days).
	MonitoredWindowDays int `json:"monitored_window_days"`
	// Marketplace: the state of the cloud marketplace entitlement check (only on a marketplace installation; AWS License Manager).
	Marketplace *MarketplaceCheckStatus `json:"marketplace,omitempty"`
	// VerifiedAt: the last successful check of the marketplace entitlement (from the record; visible on every node).
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
	// Trial: the marketplace trial (if a record exists; running or ended).
	Trial *TrialStatus `json:"trial,omitempty"`
	// PausedIngest: ingest sources paused without loss because there is no Enterprise license (Event Hub, Kinesis, CloudWatch Logs).
	PausedIngest []PausedIngest `json:"paused_ingest,omitempty"`
	// OverEntitlement: the number of monitored databases exceeds the limit in the license (ingest continues; the warning is persistent, until a new license is loaded).
	OverEntitlement *OverEntitlement `json:"over_entitlement,omitempty"`
}

// LicenseStatus.MessageCode values.
const (
	MessageCommunity = "community"
	MessageActive    = "active"
	MessageGrace     = "grace"
	MessageExpired   = "expired"
	// MessageUnverified: the marketplace entitlement could not be verified for a long time (Enterprise is off; log ingest continues).
	MessageUnverified = "marketplace_unverified"
	// MessageTrial: Enterprise is on through the marketplace trial (no real license).
	MessageTrial = "trial"
	// MessageOverEntitlement: the license is valid but the number of monitored databases exceeds the limit (ingest continues).
	MessageOverEntitlement = "over_entitlement"
	// Provider-specific Community states (no real license): trial ended; AWS entitlement not yet verified / absent; Azure plan not yet
	// read / not an Enterprise plan. Marketplace entitlement ended (marketplace_ended). In all of them Enterprise cloud ingest (Event Hub, Kinesis,
	// CloudWatch Logs) pauses without loss, other ingest continues; the message says so.
	MessageTrialEnded         = "trial_ended"
	MessageAWSPending         = "aws_pending"
	MessageAWSDenied          = "aws_denied"
	MessageAzurePending       = "azure_pending"
	MessageAzureCommunityPlan = "azure_community_plan"
	MessageMarketplaceEnded   = "marketplace_ended"
)
