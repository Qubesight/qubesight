// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Marketplace trial: a server installed from an AWS / Azure Marketplace image starts a 30-day Enterprise trial at first boot
// (`control-plane -start-trial`, called by the first-boot script). The trial is only a record in PostgreSQL (system_settings 'license_trial'); it does not connect
// to the outside. A real license (offline file, AWS License Manager, Azure plan) always comes first; the trial turns on Enterprise only in its absence.
// When the term ends the product returns to Community; Enterprise ingest sources (Event Hub, Kinesis, CloudWatch Logs) pause without loss.
//
// Limit (documented): the record is in the installation's own database; if the server is deleted and reinstalled the trial starts again (a new installation starts
// with an empty database, and the old records are gone too). The record is written once, re-running the command does not extend the term.

// SettingTrial is the system_settings key of the trial record.
const SettingTrial = "license_trial"

// DefaultTrialDays is the length of the marketplace trial.
const DefaultTrialDays = 30

// TrialSources: the installation types that can start the trial.
var TrialSources = map[string]bool{"azure-marketplace": true, "aws-marketplace": true}

// Trial is the stored trial period.
type Trial struct {
	StartedAt  time.Time `json:"started_at"`
	EndsAt     time.Time `json:"ends_at"`
	Days       int       `json:"days"`
	Source     string    `json:"source"`
	InstanceID string    `json:"instance_id,omitempty"`
}

// Active says the trial is running.
func (t *Trial) Active(now time.Time) bool { return t != nil && now.Before(t.EndsAt) }

// DaysLeft is the days remaining (rounded up; 0 if over).
func (t *Trial) DaysLeft(now time.Time) int {
	if t == nil || !now.Before(t.EndsAt) {
		return 0
	}
	return int(math.Ceil(t.EndsAt.Sub(now).Hours() / 24))
}

// TrialStatus is the trial information on the status screen.
type TrialStatus struct {
	Active    bool      `json:"active"`
	StartedAt time.Time `json:"started_at"`
	EndsAt    time.Time `json:"ends_at"`
	DaysLeft  int       `json:"days_left"`
	Source    string    `json:"source"`
}

func (t *Trial) status(now time.Time) *TrialStatus {
	if t == nil {
		return nil
	}
	return &TrialStatus{Active: t.Active(now), StartedAt: t.StartedAt, EndsAt: t.EndsAt, DaysLeft: t.DaysLeft(now), Source: t.Source}
}

// ErrTrialSource: unknown installation type.
var ErrTrialSource = errors.New("unknown trial source (azure-marketplace | aws-marketplace)")

// StartTrial starts the trial. If a record already exists (started once) it is left alone and created=false is returned: the term never gets extended.
func StartTrial(ctx context.Context, db *sql.DB, source, instanceID string, days int, now time.Time) (Trial, bool, error) {
	source = strings.ToLower(strings.TrimSpace(source))
	if !TrialSources[source] {
		return Trial{}, false, ErrTrialSource
	}
	if days <= 0 {
		days = DefaultTrialDays
	}
	if days > 90 {
		return Trial{}, false, fmt.Errorf("trial days must be 1-90")
	}
	t := Trial{StartedAt: now.UTC().Truncate(time.Second), Days: days, Source: source, InstanceID: strings.TrimSpace(instanceID)}
	t.EndsAt = t.StartedAt.Add(time.Duration(days) * 24 * time.Hour)
	b, _ := json.Marshal(t)
	res, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO NOTHING`, SettingTrial, string(b))
	if err != nil {
		return Trial{}, false, err
	}
	n, _ := res.RowsAffected()
	cur, err := LoadTrial(ctx, db)
	if err != nil || cur == nil {
		return Trial{}, false, fmt.Errorf("trial record not readable after write: %v", err)
	}
	return *cur, n == 1, nil
}

// LoadTrial reads the stored trial (nil if none).
func LoadTrial(ctx context.Context, db *sql.DB) (*Trial, error) {
	if db == nil {
		return nil, nil
	}
	var raw string
	err := db.QueryRowContext(ctx, `SELECT value::text FROM system_settings WHERE key = $1`, SettingTrial).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t Trial
	if err := json.Unmarshal([]byte(raw), &t); err != nil || t.EndsAt.IsZero() {
		return nil, fmt.Errorf("trial record unreadable")
	}
	return &t, nil
}

// SetTrialStore supplies the PostgreSQL pool from which the trial record is read (control-plane and worker). If not supplied there is no trial.
func (m *LicenseManager) SetTrialStore(db func() *sql.DB) {
	m.mu.Lock()
	m.trialDB = db
	m.mu.Unlock()
}

// refreshTrial re-reads the trial record. If it cannot be read the one in hand is kept (so the trial does not drop when the database is temporarily unavailable).
func (m *LicenseManager) refreshTrial(ctx context.Context) {
	m.mu.RLock()
	f := m.trialDB
	m.mu.RUnlock()
	if f == nil {
		return
	}
	if n, err := loadTestMaxDatabases(ctx, f()); err == nil {
		m.mu.Lock()
		m.testMaxDB = n
		m.mu.Unlock()
	}
	t, err := LoadTrial(ctx, f())
	if err != nil {
		return
	}
	m.mu.Lock()
	m.trial = t
	m.mu.Unlock()
}

// Trial is a copy of the stored trial (nil if none).
func (m *LicenseManager) Trial() *Trial {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.trial == nil {
		return nil
	}
	t := *m.trial
	return &t
}

// OnTrial: Enterprise is on right now ONLY thanks to the trial (there is no real Enterprise license, the trial is running).
func (m *LicenseManager) OnTrial() bool {
	return !m.licensedEnterprise() && m.Trial().Active(time.Now())
}

// AWSInstanceProofAllowed: whether an AWS-signed instance identity document (aws-iid) can be sent to the update channel. Yes if the Enterprise entitlement comes from AWS
// Marketplace (License Manager) or if Enterprise is on right now ONLY through an AWS Marketplace trial (2.0.101; previously there was no proof
// during the trial and the 30-day Enterprise trial could not receive automatic updates). The channel server separately verifies the document's AWS signature and our
// product code (launched from our Marketplace AMI): for a trial launched from an AMI without a product code the server
// rejects with "not_marketplace" and this is shown on screen as is.
func (m *LicenseManager) AWSInstanceProofAllowed() bool {
	if m.IsAWSMarketplace() {
		return true
	}
	t := m.Trial()
	return m.OnTrial() && t != nil && t.Source == "aws-marketplace"
}

// AzureInstanceProofAllowed: whether an Azure attested document (azure-attested) can be sent to the update channel (2.0.101). Yes if the Enterprise entitlement comes from the
// Azure Marketplace plan or if Enterprise is on right now ONLY through an Azure Marketplace trial. The channel server separately verifies the document's
// Microsoft signature, its freshness and that the plan belongs to the QubeSight offer.
func (m *LicenseManager) AzureInstanceProofAllowed() bool {
	m.mu.RLock()
	az := m.cachedClaims != nil && NormalizeProvider(m.cachedClaims.Provider) == ProviderAzure
	m.mu.RUnlock()
	if az {
		return true
	}
	t := m.Trial()
	return m.OnTrial() && t != nil && t.Source == "azure-marketplace"
}

// PausedIngest is an Enterprise ingest source that paused because a license is required (the worker writes it: system_settings 'ingest_license_pause/<worker>').
type PausedIngest struct {
	Source string    `json:"source"`
	Since  time.Time `json:"since"`
	Worker string    `json:"worker"`
}

// PausedIngestSources are the pause records updated in the last 15 minutes (workers refresh every 5 minutes; the stale record of a worker that shut down is not counted).
func (m *LicenseManager) PausedIngestSources(ctx context.Context) []PausedIngest {
	m.mu.RLock()
	f := m.trialDB
	m.mu.RUnlock()
	if f == nil || f() == nil {
		return nil
	}
	rows, err := f().QueryContext(ctx, `SELECT key, value::text FROM system_settings WHERE key LIKE 'ingest_license_pause/%' AND updated_at > NOW() - INTERVAL '15 minutes' ORDER BY key`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []PausedIngest
	for rows.Next() {
		var key, raw string
		if rows.Scan(&key, &raw) != nil {
			continue
		}
		var v struct {
			Sources []struct {
				Source string    `json:"source"`
				Since  time.Time `json:"since"`
			} `json:"sources"`
		}
		if json.Unmarshal([]byte(raw), &v) != nil {
			continue
		}
		for _, s := range v.Sources {
			out = append(out, PausedIngest{Source: s.Source, Since: s.Since, Worker: strings.TrimPrefix(key, "ingest_license_pause/")})
		}
	}
	return out
}

// DefaultTrialWatch / DefaultTrialWatchFor: how often and for how long to look while the trial record does not (yet) exist after startup.
const (
	DefaultTrialWatch    = 3 * time.Second
	DefaultTrialWatchFor = 30 * time.Minute
	// MarketplaceTrialWatch: on a marketplace installation, while a trial is expected, it looks more often (so the record is seen as soon as it is written).
	MarketplaceTrialWatch = time.Second
)

// StartTrialWatch watches for the trial record at short intervals after startup. On a marketplace installation the first-boot script writes the trial a few seconds after
// the UI comes up (control-plane -start-trial, a separate process); if the minutely re-read (StartAutoReload) were awaited the license screen
// showed "Community" for the first minute (AWS 2.0.97). The watch ends when a trial or a real license is seen or when the time (for) runs out; if the record
// already exists it makes no query at all.
func (m *LicenseManager) StartTrialWatch(ctx context.Context, every, forDur time.Duration) {
	if every <= 0 {
		every = DefaultTrialWatch
	}
	m.mu.RLock()
	store := m.trialDB
	m.mu.RUnlock()
	if store == nil {
		return
	}
	until := time.Now().Add(forDur)
	m.mu.Lock()
	m.trialWatchUntil = until
	m.mu.Unlock()
	go m.trialWatch(ctx, every, until)
}

// ExpectMarketplaceTrial: this installation was created from a cloud marketplace image (QUBESIGHT_MARKETPLACE=aws|azure); first boot writes the 30-day trial
// a few seconds after the UI comes up.
func (m *LicenseManager) ExpectMarketplaceTrial() {
	m.mu.Lock()
	m.trialExpected = true
	m.mu.Unlock()
}

// TrialPending: on a marketplace installation the trial record has not been seen yet (first boot is about to write it), there is no real Enterprise license and the watch
// time has not run out. In this interval the edition is not shown as "Community" (the login page leaves the edition label empty): on Azure 2.0.104 the login
// info returned "community" for ~3 s before the trial was seen. It becomes false when the record is seen or when the watch ends (if no trial was ever written).
func (m *LicenseManager) TrialPending(now time.Time) bool {
	m.mu.RLock()
	pending := m.trialExpected && m.trial == nil && now.Before(m.trialWatchUntil)
	m.mu.RUnlock()
	return pending && !m.licensedEnterprise()
}

func (m *LicenseManager) trialWatch(ctx context.Context, every time.Duration, until time.Time) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if m.Trial() != nil || m.licensedEnterprise() || time.Now().After(until) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			m.refreshTrial(c)
			cancel()
		}
	}
}
