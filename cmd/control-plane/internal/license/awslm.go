// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

// AWS Marketplace entitlement check (AWS License Manager).
//
// Enterprise is sold on AWS Marketplace with "contract pricing": the buyer's contract appears in License Manager as a license (the issuer is AWS
// Marketplace, product SKU = marketplace product ID) and the "monitored database" size is a count entitlement (Entitlement, Unit=Count, MaxCount =
// number of DBs purchased). Once an hour the product:
//
//  1. reads the license and the entitlement count with ListReceivedLicenses (ProductSKU),
//  2. does a PROVISIONAL CheckoutLicense for the current number of monitored DBs (at least 1, at most the entitlement); if the number has not changed it extends the existing consumption
//     with ExtendLicenseConsumption (if the number changed it releases the old one with CheckInLicense and checks out again; there is no double counting).
//
// Failure safety (user rule: live logs are never lost):
//   - The result of the check decides ONLY whether Enterprise features are on or off. Log ingest, retention, the locked archive, reports and stored
//     data never stop or get deleted in any case; DBs beyond the entitlement count are still monitored (a warning is shown on screen).
//   - Transient error (network, throttling, IMDS/role, AWS service error): Enterprise stays enabled for OfflineGraceDays (14 days) after the last successful check.
//   - Definite negative answer (no license / expired / suspended, no entitlement granted): Enterprise turns off after NoticeGrace (72 hours) (it does not turn off
//     immediately, because of momentary inconsistencies and the moment of contract renewal); when the contract is renewed it turns on again by itself at the next check.
//   - If there has never been a successful check on the installation, the product runs as Community (the Community marketplace listing needs no entitlement).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/licensemanager"
	lmtypes "github.com/aws/aws-sdk-go-v2/service/licensemanager/types"
	"github.com/aws/smithy-go"

	"github.com/qubesight/control-plane/internal/metadata"
)

// AWSMarketplaceKeyFingerprint is the fixed signing fingerprint of licenses issued by AWS Marketplace (AWS documentation).
const AWSMarketplaceKeyFingerprint = "aws:294406891311:AWS/Marketplace:issuer-fingerprint"

// Defaults.
const (
	DefaultAWSEntitlement      = "MonitoredDatabases"
	DefaultMarketplaceGrace    = 14 * 24 * time.Hour // after the last successful check, on a transient error
	DefaultMarketplaceNotice   = 72 * time.Hour      // after a definite negative answer
	DefaultMarketplaceInterval = time.Hour
)

// ErrMarketplaceNoEntitlement is the marketplace's DEFINITE negative answer (no license, expired/suspended, or no entitlement granted).
var ErrMarketplaceNoEntitlement = errors.New("no active AWS Marketplace entitlement for this product")

// AWSLicenseManagerAPI is the set of License Manager calls used (a fake is supplied in tests).
type AWSLicenseManagerAPI interface {
	ListReceivedLicenses(ctx context.Context, in *licensemanager.ListReceivedLicensesInput, opts ...func(*licensemanager.Options)) (*licensemanager.ListReceivedLicensesOutput, error)
	CheckoutLicense(ctx context.Context, in *licensemanager.CheckoutLicenseInput, opts ...func(*licensemanager.Options)) (*licensemanager.CheckoutLicenseOutput, error)
	ExtendLicenseConsumption(ctx context.Context, in *licensemanager.ExtendLicenseConsumptionInput, opts ...func(*licensemanager.Options)) (*licensemanager.ExtendLicenseConsumptionOutput, error)
	CheckInLicense(ctx context.Context, in *licensemanager.CheckInLicenseInput, opts ...func(*licensemanager.Options)) (*licensemanager.CheckInLicenseOutput, error)
}

// AWSMarketplaceConfig is the setting for the AWS Marketplace entitlement check (from environment variables; see AWSMarketplaceConfigFromEnv).
type AWSMarketplaceConfig struct {
	ProductSKU     string        // marketplace product ID (License Manager ProductSKU)
	Entitlement    string        // name of the count entitlement (API name of the pricing dimension)
	KeyFingerprint string        // if empty, AWSMarketplaceKeyFingerprint
	Region         string        // License Manager region (e.g. the instance's region)
	NodeID         string        // node ID in the consumption (instance ID)
	OfflineGrace   time.Duration // how long Enterprise stays on after a transient error
	NoticeGrace    time.Duration // how long to wait before Enterprise turns off after a definite negative answer
}

// AWSMarketplaceConfigFromEnv: ok=false (no check) unless QUBESIGHT_MARKETPLACE=aws.
//
//	QUBESIGHT_MARKETPLACE      aws
//	QUBESIGHT_AWS_PRODUCT_SKU  marketplace product ID
//	QUBESIGHT_AWS_ENTITLEMENT  name of the count entitlement (default MonitoredDatabases)
//	QUBESIGHT_AWS_REGION       region (if empty AWS_REGION, otherwise us-east-1)
func AWSMarketplaceConfigFromEnv(getenv func(string) string) (AWSMarketplaceConfig, bool) {
	if !strings.EqualFold(strings.TrimSpace(getenv("QUBESIGHT_MARKETPLACE")), "aws") {
		return AWSMarketplaceConfig{}, false
	}
	c := AWSMarketplaceConfig{ProductSKU: strings.TrimSpace(getenv("QUBESIGHT_AWS_PRODUCT_SKU")), Entitlement: strings.TrimSpace(getenv("QUBESIGHT_AWS_ENTITLEMENT")),
		Region: strings.TrimSpace(getenv("QUBESIGHT_AWS_REGION")), NodeID: strings.TrimSpace(getenv("QUBESIGHT_AWS_INSTANCE_ID"))}
	if c.Region == "" {
		c.Region = strings.TrimSpace(getenv("AWS_REGION"))
	}
	return c.normalize(), true
}

func (c AWSMarketplaceConfig) normalize() AWSMarketplaceConfig {
	if c.Entitlement == "" {
		c.Entitlement = DefaultAWSEntitlement
	}
	if c.KeyFingerprint == "" {
		c.KeyFingerprint = AWSMarketplaceKeyFingerprint
	}
	if c.Region == "" {
		c.Region = "us-east-1"
	}
	if c.OfflineGrace <= 0 {
		c.OfflineGrace = DefaultMarketplaceGrace
	}
	if c.NoticeGrace <= 0 {
		c.NoticeGrace = DefaultMarketplaceNotice
	}
	return c
}

// AWSEntitlement, son denetimin sonucudur.
type AWSEntitlement struct {
	LicenseArn   string
	ProductName  string
	Entitled     int // number of DBs purchased (0: unlimited/boolean entitlement)
	CheckedOut   int // consumed (checked out) count
	ExpiresAt    time.Time
	Monitored    int
	OverEntitled bool
}

// AWSLicenseManagerAdapter reads the AWS Marketplace entitlement from License Manager. It also satisfies the MarketplaceAdapter interface: once registered,
// the stored AWS marketplace license record is trusted (the worker and other nodes do not run the check, they only read the record).
type AWSLicenseManagerAdapter struct {
	cfg AWSMarketplaceConfig

	mu       sync.Mutex
	api      AWSLicenseManagerAPI
	token    string    // active consumption token
	tokenQty int       // count in the token
	tokenExp time.Time // token expiry
	now      func() time.Time
}

// NewAWSLicenseManagerAdapter creates the adapter; if api is nil it is created on the first check with the AWS SDK's default credential chain (instance role).
func NewAWSLicenseManagerAdapter(cfg AWSMarketplaceConfig, api AWSLicenseManagerAPI) *AWSLicenseManagerAdapter {
	return &AWSLicenseManagerAdapter{cfg: cfg.normalize(), api: api, now: time.Now}
}

// Config is the setting in use.
func (a *AWSLicenseManagerAdapter) Config() AWSMarketplaceConfig { return a.cfg }

func (a *AWSLicenseManagerAdapter) client(ctx context.Context) (AWSLicenseManagerAPI, error) {
	if a.api != nil {
		return a.api, nil
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(a.cfg.Region))
	if err != nil {
		return nil, err
	}
	a.api = licensemanager.NewFromConfig(cfg)
	return a.api, nil
}

// Provider: AWS Marketplace.
func (a *AWSLicenseManagerAdapter) Provider() LicenseProvider { return ProviderAWS }

// EmitUsage: no metering is sent under contract pricing (usage is counted against the entitlement via checkout).
func (a *AWSLicenseManagerAdapter) EmitUsage(ctx context.Context, record *metadata.MarketplaceMeteringRecord) error {
	return nil
}

// ValidateSubscription is the immediate check for a manual "marketplace activation" request (subID/planID are not used: the identity is the instance's role).
func (a *AWSLicenseManagerAdapter) ValidateSubscription(ctx context.Context, subID, planID string) (*MarketplaceSubscriptionInfo, error) {
	e, err := a.Check(ctx, 1)
	if err != nil {
		return nil, err
	}
	return a.subscriptionInfo(e), nil
}

func (a *AWSLicenseManagerAdapter) subscriptionInfo(e AWSEntitlement) *MarketplaceSubscriptionInfo {
	maxDB := e.Entitled
	if maxDB == 0 {
		maxDB = -1
	}
	return &MarketplaceSubscriptionInfo{Provider: ProviderAWS, SubscriptionID: e.LicenseArn, CustomerID: "aws-marketplace", PlanID: a.cfg.ProductSKU,
		OfferType: OfferContract, Status: "active", MaxDatabases: maxDB, Entitlements: defaultMarketplaceEntitlements, ExpiresAt: e.ExpiresAt}
}

// Check reads the entitlement and consumes monitored units. On a definite negative answer it wraps ErrMarketplaceNoEntitlement; other errors are transient.
func (a *AWSLicenseManagerAdapter) Check(ctx context.Context, monitored int) (AWSEntitlement, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var e AWSEntitlement
	if a.cfg.ProductSKU == "" {
		return e, errors.New("QUBESIGHT_AWS_PRODUCT_SKU is not set (AWS Marketplace product id)")
	}
	api, err := a.client(ctx)
	if err != nil {
		return e, err
	}
	out, err := api.ListReceivedLicenses(ctx, &licensemanager.ListReceivedLicensesInput{
		Filters: []lmtypes.Filter{{Name: aws.String("ProductSKU"), Values: []string{a.cfg.ProductSKU}}}})
	if err != nil {
		return e, classifyLMError(err)
	}
	var lic *lmtypes.GrantedLicense
	for i := range out.Licenses {
		l := &out.Licenses[i]
		if l.Status != lmtypes.LicenseStatusAvailable {
			continue
		}
		if l.Issuer != nil && l.Issuer.KeyFingerprint != nil && *l.Issuer.KeyFingerprint != a.cfg.KeyFingerprint {
			continue
		}
		lic = l
		break
	}
	if lic == nil {
		return e, fmt.Errorf("%w (product %s: no AVAILABLE licence)", ErrMarketplaceNoEntitlement, a.cfg.ProductSKU)
	}
	e.LicenseArn, e.ProductName = aws.ToString(lic.LicenseArn), aws.ToString(lic.ProductName)
	if lic.Validity != nil && lic.Validity.End != nil {
		if t, perr := time.Parse(time.RFC3339, *lic.Validity.End); perr == nil {
			e.ExpiresAt = t.UTC()
		}
	}
	if !e.ExpiresAt.IsZero() && a.now().After(e.ExpiresAt) {
		return e, fmt.Errorf("%w (licence ended %s)", ErrMarketplaceNoEntitlement, e.ExpiresAt.Format(time.RFC3339))
	}
	unit := lmtypes.EntitlementDataUnitNone
	found := false
	for _, ent := range lic.Entitlements {
		if !strings.EqualFold(aws.ToString(ent.Name), a.cfg.Entitlement) {
			continue
		}
		found = true
		if ent.Unit == lmtypes.EntitlementUnitCount {
			unit = lmtypes.EntitlementDataUnitCount
			if ent.MaxCount != nil {
				e.Entitled = int(*ent.MaxCount)
			} else if v, perr := strconv.Atoi(aws.ToString(ent.Value)); perr == nil {
				e.Entitled = v
			}
		}
		break
	}
	if !found {
		return e, fmt.Errorf("%w (licence has no %q entitlement)", ErrMarketplaceNoEntitlement, a.cfg.Entitlement)
	}
	e.Monitored = monitored
	qty := monitored
	if qty < 1 {
		qty = 1
	}
	if e.Entitled > 0 && qty > e.Entitled {
		qty, e.OverEntitled = e.Entitled, true
	}
	data := lmtypes.EntitlementData{Name: aws.String(a.cfg.Entitlement), Unit: unit}
	if unit == lmtypes.EntitlementDataUnitCount {
		data.Value = aws.String(strconv.Itoa(qty))
	}
	// Same count and valid token: extend. If that fails (token dropped) check out again.
	if a.token != "" && a.tokenQty == qty && a.now().Before(a.tokenExp) {
		x, xerr := api.ExtendLicenseConsumption(ctx, &licensemanager.ExtendLicenseConsumptionInput{LicenseConsumptionToken: aws.String(a.token)})
		if xerr == nil {
			a.token = aws.ToString(x.LicenseConsumptionToken)
			a.tokenExp = parseLMTime(x.Expiration, a.now().Add(time.Hour))
			e.CheckedOut = qty
			return e, nil
		}
	}
	if a.token != "" {
		// Count changed or could not be extended: the old consumption is released (to avoid double counting). The error is unimportant: the token expires on its own anyway.
		_, _ = api.CheckInLicense(ctx, &licensemanager.CheckInLicenseInput{LicenseConsumptionToken: aws.String(a.token)})
		a.token = ""
	}
	co, err := api.CheckoutLicense(ctx, &licensemanager.CheckoutLicenseInput{
		ProductSKU: aws.String(a.cfg.ProductSKU), CheckoutType: lmtypes.CheckoutTypeProvisional, KeyFingerprint: aws.String(a.cfg.KeyFingerprint),
		Entitlements: []lmtypes.EntitlementData{data}, ClientToken: aws.String(clientToken()), NodeId: optString(a.cfg.NodeID)})
	if err != nil {
		return e, classifyLMError(err)
	}
	a.token, a.tokenQty = aws.ToString(co.LicenseConsumptionToken), qty
	a.tokenExp = parseLMTime(co.Expiration, a.now().Add(time.Hour))
	e.CheckedOut = qty
	return e, nil
}

// classifyLMError classifies a License Manager error as definite negative (no entitlement) or transient.
func classifyLMError(err error) error {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "NoEntitlementsAllowedException", "EntitlementNotAllowedException", "ResourceNotFoundException":
			return fmt.Errorf("%w: %s", ErrMarketplaceNoEntitlement, ae.ErrorMessage())
		case "AccessDeniedException":
			// License Manager has never been set up in the account (no service-linked role; seen in the AWS test account on Nov 10 2026). Treated as transient: once it is set up
			// the next check succeeds.
			if strings.Contains(ae.ErrorMessage(), "Service role not found") {
				return fmt.Errorf("AWS License Manager is not set up in this account (open the License Manager console once and grant its permissions, or accept the AWS Marketplace license grant): %w", err)
			}
		}
	}
	return err
}

func parseLMTime(s *string, def time.Time) time.Time {
	if s == nil {
		return def
	}
	if t, err := time.Parse(time.RFC3339, *s); err == nil {
		return t
	}
	return def
}

func clientToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return aws.String(s)
}

// ---- LicenseManager side ----

// MarketplaceCheckStatus is the state of the marketplace entitlement check shown on screen (filled only on the control-plane that runs the check).
type MarketplaceCheckStatus struct {
	Provider          string     `json:"provider"`
	ProductSKU        string     `json:"product_sku,omitempty"`
	Entitlement       string     `json:"entitlement,omitempty"`
	LastAttemptAt     *time.Time `json:"last_attempt_at,omitempty"`
	LastSuccessAt     *time.Time `json:"last_success_at,omitempty"`
	LastError         string     `json:"last_error,omitempty"`
	Definitive        bool       `json:"definitive_denial"` // the last answer was definite negative (no entitlement)
	EntitledDatabases int        `json:"entitled_databases"`
	CheckedOut        int        `json:"checked_out"`
	OverEntitlement   bool       `json:"over_entitlement"`
	// EnterpriseUntil: the last moment up to which Enterprise features stay on without a new successful check (transient error: last success + 14 days;
	// definite negative: first negative answer + 72 hours). Log ingest continues after this date too.
	EnterpriseUntil *time.Time `json:"enterprise_until,omitempty"`
	// Checker: whether this node runs the check in the cluster ("this_node") or another node does ("other_node"; this node's status may be stale).
	Checker string `json:"checker,omitempty"`
	// ConfigSource: whether the marketplace setting came from this node's installation ("env") or from the cluster ("cluster").
	ConfigSource string `json:"config_source,omitempty"`
}

type marketplaceRuntime struct {
	adapter *AWSLicenseManagerAdapter
	status  MarketplaceCheckStatus
}

// UseAWSMarketplace enables the AWS Marketplace entitlement: the stored AWS marketplace license record is trusted. The check loop is started separately with
// StartMarketplaceRefresh (control-plane only; the worker only reads the record).
func (m *LicenseManager) UseAWSMarketplace(a *AWSLicenseManagerAdapter) {
	m.RegisterMarketplaceAdapter(a)
	m.mu.Lock()
	c := a.Config()
	m.market = &marketplaceRuntime{adapter: a, status: MarketplaceCheckStatus{Provider: string(ProviderAWS), ProductSKU: c.ProductSKU, Entitlement: c.Entitlement}}
	m.mu.Unlock()
}

// MarketplaceStatus is the state of the last check (nil if this is not a marketplace installation).
func (m *LicenseManager) MarketplaceStatus() *MarketplaceCheckStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.market == nil {
		return nil
	}
	s := m.market.status
	return &s
}

// RefreshMarketplace checks the entitlement immediately and records the result. The error is for the status screen only: no result affects log ingest.
func (m *LicenseManager) RefreshMarketplace(ctx context.Context) (*MarketplaceCheckStatus, error) {
	m.mu.RLock()
	rt := m.market
	m.mu.RUnlock()
	if rt == nil {
		return nil, ErrUnsupportedProvider
	}
	now := time.Now().UTC()
	monitored, cerr := m.monitoredCount(ctx)
	if cerr != nil {
		monitored = 1
	}
	e, err := rt.adapter.Check(ctx, monitored)

	stored, _ := m.repo.GetActiveLicense(ctx)
	// A manually uploaded signed (offline) license is left alone (BYOL): the marketplace check only shows status.
	offlineActive := stored != nil && !strings.HasPrefix(stored.RawToken, "marketplace:")

	m.mu.Lock()
	st := &rt.status
	st.LastAttemptAt = &now
	cur := m.cachedClaims
	m.mu.Unlock()

	switch {
	case err == nil:
		info := rt.adapter.subscriptionInfo(e)
		claims := &LicenseClaims{LicenseID: "lic-aws_marketplace-" + shortArn(e.LicenseArn), CustomerID: info.CustomerID, Edition: "enterprise",
			Provider: string(ProviderAWS), OfferType: string(OfferContract), SubscriptionID: e.LicenseArn, PlanID: info.PlanID, Entitlements: info.Entitlements,
			IssuedAt: now.Unix(), NotBefore: now.Unix(), GracePeriodDays: 0, DeploymentID: m.deploymentID, NodeBindings: []string{"*"},
			MaxMonitoredDatabases: info.MaxDatabases, VerifiedAt: now.Unix(), OfflineGraceSeconds: int64(rt.adapter.cfg.OfflineGrace / time.Second)}
		if !e.ExpiresAt.IsZero() {
			claims.ExpiresAt = e.ExpiresAt.Unix()
		}
		if !offlineActive {
			if serr := m.saveMarketplaceClaims(ctx, claims, cur, "verify"); serr != nil {
				err = serr
			}
		}
		m.mu.Lock()
		if err == nil {
			st.LastSuccessAt, st.LastError, st.Definitive = &now, "", false
		} else {
			st.LastError = err.Error()
		}
		st.EntitledDatabases, st.CheckedOut, st.OverEntitlement = e.Entitled, e.CheckedOut, e.OverEntitled
		until := now.Add(rt.adapter.cfg.OfflineGrace)
		st.EnterpriseUntil = &until
		m.mu.Unlock()
		return m.MarketplaceStatus(), err
	case errors.Is(err, ErrMarketplaceNoEntitlement):
		// Definite negative: the stored marketplace entitlement ends after NoticeGrace (the end is only brought forward, never extended).
		if cur != nil && NormalizeProvider(cur.Provider) == ProviderAWS && !offlineActive {
			c := *cur
			deadline := now.Add(rt.adapter.cfg.NoticeGrace).Unix()
			if c.ExpiresAt == 0 || c.ExpiresAt > deadline {
				c.ExpiresAt, c.GracePeriodDays = deadline, 0
				_ = m.saveMarketplaceClaims(ctx, &c, cur, "deny")
			}
			m.mu.Lock()
			t := time.Unix(c.ExpiresAt, 0).UTC()
			st.EnterpriseUntil = &t
			m.mu.Unlock()
		}
		m.mu.Lock()
		st.LastError, st.Definitive = err.Error(), true
		m.mu.Unlock()
		return m.MarketplaceStatus(), err
	default:
		// Transient: the record does not change; Enterprise stays on for OfflineGrace after the last successful check (IsEnterprise).
		m.mu.Lock()
		st.LastError, st.Definitive = err.Error(), false
		if cur != nil && cur.VerifiedAt > 0 && cur.OfflineGraceSeconds > 0 {
			t := time.Unix(cur.VerifiedAt+cur.OfflineGraceSeconds, 0).UTC()
			st.EnterpriseUntil = &t
		}
		m.mu.Unlock()
		return m.MarketplaceStatus(), err
	}
}

// saveMarketplaceClaims stores the marketplace entitlement as the active license. The raw token contains the moment of the check: other nodes and the worker
// (StartAutoReload) see the refreshed record.
func (m *LicenseManager) saveMarketplaceClaims(ctx context.Context, claims, prev *LicenseClaims, action string) error {
	b, err := jsonMarshal(claims)
	if err != nil {
		return err
	}
	raw := fmt.Sprintf("marketplace:%s:%s:%d:%d", ProviderAWS, shortArn(claims.SubscriptionID), claims.VerifiedAt, claims.ExpiresAt)
	now := time.Now().UTC()
	exp := time.Time{}
	if claims.ExpiresAt > 0 {
		exp = time.Unix(claims.ExpiresAt, 0).UTC()
	}
	if err := m.repo.SaveLicense(ctx, &metadata.StoredLicense{LicenseID: claims.LicenseID, CustomerID: claims.CustomerID, Edition: claims.Edition, RawToken: raw,
		ClaimsJSON: string(b), IsActive: true, IssuedAt: now, NotBefore: now, ExpiresAt: exp, CreatedAt: now}); err != nil {
		return fmt.Errorf("failed to persist marketplace entitlement: %w", err)
	}
	m.mu.Lock()
	m.cachedClaims, m.cachedRawToken = claims, raw
	m.mu.Unlock()
	// The audit record is written only when the state changes (first activation, count change, rejection); the hourly verification does not clutter the records.
	if prev == nil || prev.MaxMonitoredDatabases != claims.MaxMonitoredDatabases || action == "deny" || NormalizeProvider(prev.Provider) != ProviderAWS {
		details := fmt.Sprintf("AWS Marketplace entitlement verified (licence %s, entitled databases: %d)", claims.SubscriptionID, claims.MaxMonitoredDatabases)
		if action == "deny" {
			details = fmt.Sprintf("AWS Marketplace reported no entitlement; Enterprise features end at %s (log ingestion continues)", exp.Format(time.RFC3339))
		}
		_ = m.repo.SaveLicenseAudit(ctx, &metadata.LicenseAuditEntry{LicenseID: claims.LicenseID, Action: map[string]string{"verify": "activate", "deny": "expire"}[action],
			Actor: "aws-marketplace", Details: details, CreatedAt: now})
	}
	return nil
}

// SetMarketplaceConfigSource records where the setting came from (env | cluster) for the status screen.
func (m *LicenseManager) SetMarketplaceConfigSource(src string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.market != nil {
		m.market.status.ConfigSource = src
	}
}

// StartMarketplaceRefresh runs the check immediately and then at the every interval. If leader is not nil only the leader node checks (a single
// checker in the cluster; see awslm_cluster.go); a non-leader node retries for leadership every round and takes over in the next round if the leader goes down.
func (m *LicenseManager) StartMarketplaceRefresh(ctx context.Context, every time.Duration, logf func(string, ...any), leader ...func(context.Context) bool) {
	if every <= 0 {
		every = DefaultMarketplaceInterval
	}
	var isLeader func(context.Context) bool
	if len(leader) > 0 {
		isLeader = leader[0]
	}
	go func() {
		wait := 5 * time.Second // ilk denetim: servisler otursun
		retry := 0
		wasLeader := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if isLeader != nil {
				lead := isLeader(ctx)
				m.mu.Lock()
				if m.market != nil {
					m.market.status.Checker = map[bool]string{true: "this_node", false: "other_node"}[lead]
				}
				m.mu.Unlock()
				if lead != wasLeader && logf != nil {
					if lead {
						logf("[license] this node runs the AWS Marketplace entitlement check (cluster lock acquired)")
					} else {
						logf("[license] another node in the cluster runs the AWS Marketplace entitlement check; the record is read from PostgreSQL")
					}
				}
				wasLeader = lead
				if !lead {
					// Not the leader: if the node holding the lock goes down it is taken over within 5 minutes (independent of the check interval).
					wait = 5 * time.Minute
					if every < wait {
						wait = every
					}
					continue
				}
			}
			c, cancel := context.WithTimeout(ctx, 60*time.Second)
			_, err := m.RefreshMarketplace(c)
			cancel()
			wait = every
			if err != nil {
				if logf != nil {
					logf("[license] the AWS Marketplace entitlement check failed (log ingestion is not affected): %v", err)
				}
				if !errors.Is(err, ErrMarketplaceNoEntitlement) && retry < 6 {
					// Transient error: retry at short intervals (1, 2, 4 ... min), then hourly.
					wait = time.Duration(1<<retry) * time.Minute
					retry++
				}
			} else {
				retry = 0
			}
		}
	}()
}

func shortArn(arn string) string {
	if i := strings.LastIndex(arn, "/"); i >= 0 && i+1 < len(arn) {
		return arn[i+1:]
	}
	if arn == "" {
		return "unknown"
	}
	return arn
}
