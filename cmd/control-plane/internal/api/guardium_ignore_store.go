// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// ignoreApplyLockKey: the hourly rate-limit check and the insertion of the ignore record are done in a single operation by a single instance in the cluster (so there is no check-then-act race).
const ignoreApplyLockKey int64 = 0x5153494758500005

var (
	errIgnoreRateLimited = errors.New("saatlik ignore sınırına ulaşıldı")
	// errIgnoreRuleBusy: a live (active / being written / unreverted) ignore record already exists for this tuple and level.
	errIgnoreRuleBusy = errors.New("bu demet için ignore kaydı zaten var")
)

// ignoreStore is the PostgreSQL store of ignore proposals, action tokens, active ignore entries and settings.
// The tokens themselves are not stored: only their SHA-256 digests (so links cannot be produced even if the database leaks).
type ignoreStore struct{ db func() *sql.DB }

var errIgnoreNoDB = errors.New("ignore özelliği için PostgreSQL gerekli")

func (s ignoreStore) conn() (*sql.DB, error) {
	if s.db == nil {
		return nil, errIgnoreNoDB
	}
	d := s.db()
	if d == nil {
		return nil, errIgnoreNoDB
	}
	return d, nil
}

// ---- ayarlar ----

func (s ignoreStore) settings(ctx context.Context) (IgnoreSettings, error) {
	db, err := s.conn()
	if err != nil {
		return defaultIgnoreSettings(), err
	}
	var raw []byte
	err = db.QueryRowContext(ctx, `SELECT value FROM guardium_ignore_settings WHERE id = 1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultIgnoreSettings(), nil
	}
	if err != nil {
		return defaultIgnoreSettings(), err
	}
	// Resolved on top of the defaults: fields added in later versions (e.g. the QubeSight summarize settings) take their default if missing from the saved row
	// (a zero value may mean "unlimited/off"; a missing field must not be interpreted that way).
	v := defaultIgnoreSettings()
	v.ActionNames = map[string]string{}
	_ = json.Unmarshal(raw, &v)
	return v.withDefaults(), nil
}

func (s ignoreStore) saveSettings(ctx context.Context, v IgnoreSettings, by string) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(v)
	_, err = db.ExecContext(ctx, `INSERT INTO guardium_ignore_settings (id, value, updated_by) VALUES (1, $1, $2)
		ON CONFLICT (id) DO UPDATE SET value = $1, updated_at = NOW(), updated_by = $2`, string(raw), by)
	return err
}

// ---- proposals ----

const proposalColumns = `id, alert_id, fingerprint, status, review_required, review_reasons, tuple, tuple_key, evidence, mode, source, created_at, updated_at,
	attempts, last_error, decided_by, decided_via, decided_at, decision_note, snooze_until, rule_id, detector_rule`

func scanProposal(sc interface{ Scan(...any) error }) (IgnoreProposal, error) {
	var p IgnoreProposal
	var alertID, ruleID sql.NullInt64
	var reasons, tuple, evidence []byte
	var decidedAt, snooze sql.NullTime
	if err := sc.Scan(&p.ID, &alertID, &p.Fingerprint, &p.Status, &p.ReviewReq, &reasons, &tuple, &p.TupleKey, &evidence, &p.Mode, &p.Source, &p.CreatedAt, &p.UpdatedAt,
		&p.Attempts, &p.LastError, &p.DecidedBy, &p.DecidedVia, &decidedAt, &p.DecisionNote, &snooze, &ruleID, &p.DetectorRule); err != nil {
		return p, err
	}
	p.DecisionNoteEN = ignoreNoteEN(p.DecisionNote)
	if alertID.Valid {
		v := alertID.Int64
		p.AlertID = &v
	}
	if ruleID.Valid {
		v := ruleID.Int64
		p.RuleID = &v
	}
	_ = json.Unmarshal(reasons, &p.ReviewReasons)
	if p.ReviewReasons == nil {
		p.ReviewReasons = []string{}
	}
	_ = json.Unmarshal(tuple, &p.Tuple)
	p.Evidence = map[string]any{}
	_ = json.Unmarshal(evidence, &p.Evidence)
	p.CreatedAt, p.UpdatedAt = p.CreatedAt.UTC(), p.UpdatedAt.UTC()
	if decidedAt.Valid {
		t := decidedAt.Time.UTC()
		p.DecidedAt = &t
	}
	if snooze.Valid {
		t := snooze.Time.UTC()
		p.SnoozeUntil = &t
	}
	return p, nil
}

// upsertProposal updates the open (pending / being applied) proposal for a tuple or opens a new one. created: whether a new proposal was opened.
// A detector proposal sets its evidence and review flags itself (recomputed every round); a manual proposal, however, does NOT OVERWRITE the evidence of an existing proposal and
// may only tighten the review flag (OR): a manual request cannot remove the "review required" set by the detector.
func (s ignoreStore) upsertProposal(ctx context.Context, p IgnoreProposal) (id string, created bool, err error) {
	db, err := s.conn()
	if err != nil {
		return "", false, err
	}
	if p.ID == "" {
		p.ID = newIgnoreID("ign_")
	}
	reasons, _ := json.Marshal(nonNilStrings(p.ReviewReasons))
	tuple, _ := json.Marshal(p.Tuple.normalized())
	evidence, _ := json.Marshal(nonNilMap(p.Evidence))
	var alert any
	if p.AlertID != nil {
		alert = *p.AlertID
	}
	err = db.QueryRowContext(ctx, `INSERT INTO guardium_ignore_proposals (id, alert_id, fingerprint, status, review_required, review_reasons, tuple, tuple_key, evidence, mode, source, detector_rule)
		VALUES ($1,$2,$3,'pending',$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (tuple_key) WHERE status IN ('pending','applying') DO UPDATE SET
			evidence = CASE WHEN EXCLUDED.source = 'manual' THEN guardium_ignore_proposals.evidence ELSE EXCLUDED.evidence END,
			review_required = CASE WHEN EXCLUDED.source = 'manual' THEN guardium_ignore_proposals.review_required OR EXCLUDED.review_required ELSE EXCLUDED.review_required END,
			review_reasons = CASE WHEN EXCLUDED.source = 'manual' AND NOT EXCLUDED.review_required THEN guardium_ignore_proposals.review_reasons ELSE EXCLUDED.review_reasons END,
			detector_rule = CASE WHEN EXCLUDED.detector_rule <> '' THEN EXCLUDED.detector_rule ELSE guardium_ignore_proposals.detector_rule END,
			updated_at = NOW(),
			alert_id = COALESCE(EXCLUDED.alert_id, guardium_ignore_proposals.alert_id)
		RETURNING id, (xmax = 0)`,
		p.ID, alert, trunc(p.Fingerprint, 240), p.ReviewReq, string(reasons), string(tuple), p.TupleKey, string(evidence), p.Mode, firstNonEmpty(p.Source, "detector"), trunc(p.DetectorRule, 64)).Scan(&id, &created)
	return id, created, err
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func nonNilMap(v map[string]any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	return v
}

func (s ignoreStore) proposal(ctx context.Context, id string) (IgnoreProposal, error) {
	db, err := s.conn()
	if err != nil {
		return IgnoreProposal{}, err
	}
	return scanProposal(db.QueryRowContext(ctx, `SELECT `+proposalColumns+` FROM guardium_ignore_proposals WHERE id = $1`, id))
}

func (s ignoreStore) proposals(ctx context.Context, statuses []string, limit int) ([]IgnoreProposal, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT ` + proposalColumns + ` FROM guardium_ignore_proposals`
	var args []any
	if len(statuses) > 0 {
		q += ` WHERE status = ANY($1)`
		args = append(args, pq.Array(statuses))
		q += fmt.Sprintf(` ORDER BY created_at DESC LIMIT %d`, limit)
	} else {
		q += fmt.Sprintf(` ORDER BY created_at DESC LIMIT %d`, limit)
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IgnoreProposal{}
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// claimProposal moves the pending proposal to the being-applied state; only the first caller gets it (two concurrent approvals produce a single apply).
func (s ignoreStore) claimProposal(ctx context.Context, id string) (IgnoreProposal, bool, error) {
	db, err := s.conn()
	if err != nil {
		return IgnoreProposal{}, false, err
	}
	p, err := scanProposal(db.QueryRowContext(ctx, `UPDATE guardium_ignore_proposals SET status='applying', claimed_at=NOW(), attempts=attempts+1, updated_at=NOW()
		WHERE id=$1 AND status='pending' RETURNING `+proposalColumns, id))
	if errors.Is(err, sql.ErrNoRows) {
		return IgnoreProposal{}, false, nil
	}
	return p, err == nil, err
}

// releaseProposal makes the proposal pending again when the apply failed (can be retried from the same link).
func (s ignoreStore) releaseProposal(ctx context.Context, id, errText string) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE guardium_ignore_proposals SET status='pending', claimed_at=NULL, last_error=$2, updated_at=NOW() WHERE id=$1 AND status='applying'`, id, trunc(errText, 1000))
	return err
}

func (s ignoreStore) finishApplied(ctx context.Context, id string, a ignoreActor, note string, ruleID int64) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_proposals SET status='applied', decided_by=$2, decided_via=$3, decided_at=NOW(), decision_note=$4, rule_id=$5,
		last_error='', updated_at=NOW() WHERE id=$1 AND status='applying'`, id, trunc(a.Name, 160), a.Via, trunc(note, 1000), ruleID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("öneri %s uygulanıyor durumunda değil (durumu başka bir işlem değiştirmiş)", id)
	}
	return nil
}

// decline rejects the pending proposal and does not propose the tuple again for snoozeDays days.
func (s ignoreStore) decline(ctx context.Context, id string, a ignoreActor, note string, snoozeDays int) (IgnoreProposal, bool, error) {
	db, err := s.conn()
	if err != nil {
		return IgnoreProposal{}, false, err
	}
	p, err := scanProposal(db.QueryRowContext(ctx, `UPDATE guardium_ignore_proposals SET status='declined', decided_by=$2, decided_via=$3, decided_at=NOW(), decision_note=$4,
		snooze_until = NOW() + ($5::int * interval '1 day'), updated_at=NOW() WHERE id=$1 AND status='pending' RETURNING `+proposalColumns, id, trunc(a.Name, 160), a.Via, trunc(note, 1000), snoozeDays))
	if errors.Is(err, sql.ErrNoRows) {
		return IgnoreProposal{}, false, nil
	}
	return p, err == nil, err
}

// closeStale closes the pending (detector-originated) proposals of this alarm rule that are no longer detected; keys: the tuples detected right now.
// (An empty slice would be bound as NULL and `NOT (x = ANY(NULL))` would match no row: so a non-empty array is always given.)
func (s ignoreStore) closeStale(ctx context.Context, ruleID string, keys []string, note string) (int, error) {
	db, err := s.conn()
	if err != nil {
		return 0, err
	}
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_proposals SET status='closed', decided_via='system', decided_by='system', decided_at=NOW(), decision_note=$3, updated_at=NOW()
		WHERE status='pending' AND source='detector' AND detector_rule = $1 AND NOT (tuple_key = ANY($2::text[]))`, ruleID, pq.Array(nonNilStrings(keys)), note)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// reapStuck makes proposals left in "applying" by a crashed apply pending again (the Guardium steps are idempotent).
func (s ignoreStore) reapStuck(ctx context.Context, olderThan time.Duration) (int, error) {
	db, err := s.conn()
	if err != nil {
		return 0, err
	}
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_proposals SET status='pending', claimed_at=NULL, last_error='uygulama yarıda kaldı; yeniden denenebilir', updated_at=NOW()
		WHERE status='applying' AND claimed_at < NOW() - ($1::float8 * interval '1 second')`, olderThan.Seconds())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// expireStalePending closes pending proposals that have not been refreshed for a long time: the detector updates (updated_at) the proposal of a tuple that is still excessive every round; a proposal that is not refreshed means it is
// no longer detected. It is the last resort for such proposals because in a quiet period with no data in the summary table "no longer excessive" cannot be concluded (see closeStale).
func (s ignoreStore) expireStalePending(ctx context.Context, olderThan time.Duration) (int, error) {
	db, err := s.conn()
	if err != nil {
		return 0, err
	}
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_proposals SET status='closed', decided_via='system', decided_by='system', decided_at=NOW(),
		decision_note='uzun süredir tespit edilmediği ve karara bağlanmadığı için kapandı', updated_at=NOW()
		WHERE status='pending' AND updated_at < NOW() - ($1::float8 * interval '1 second')`, olderThan.Seconds())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// snoozed are the keys of the rejected tuples whose snooze has not expired.
func (s ignoreStore) snoozed(ctx context.Context) (map[string]bool, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT tuple_key FROM guardium_ignore_proposals WHERE status='declined' AND snooze_until > NOW()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		if rows.Scan(&k) == nil {
			out[k] = true
		}
	}
	return out, rows.Err()
}

// ---- tokens ----

func (s ignoreStore) mintToken(ctx context.Context, proposalID, action, channel string, outboxID int64, ttl time.Duration) (string, string, error) {
	db, err := s.conn()
	if err != nil {
		return "", "", err
	}
	token, hash, err := newActionToken()
	if err != nil {
		return "", "", err
	}
	id := newIgnoreID("tok_")
	var outbox any
	if outboxID > 0 {
		outbox = outboxID
		// Earlier (unused) links of the same queue record are invalidated: links do not pile up on retries.
		_, _ = db.ExecContext(ctx, `UPDATE guardium_ignore_tokens SET revoked_at = NOW() WHERE proposal_id=$1 AND action=$2 AND outbox_id=$3 AND used_at IS NULL AND revoked_at IS NULL`, proposalID, action, outboxID)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO guardium_ignore_tokens (id, proposal_id, action, token_hash, channel, outbox_id, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6, NOW() + ($7::float8 * interval '1 second'))`, id, proposalID, action, hash, trunc(channel, 40), outbox, ttl.Seconds())
	if err != nil {
		return "", "", err
	}
	return token, id, nil
}

type ignoreTokenState string

const (
	tokenOK      ignoreTokenState = "ok"
	tokenInvalid ignoreTokenState = "invalid"
	tokenExpired ignoreTokenState = "expired"
	tokenUsed    ignoreTokenState = "used"
	tokenRevoked ignoreTokenState = "revoked"
)

// lookupToken finds the token by its digest and reports its state. The token is not consumed.
func (s ignoreStore) lookupToken(ctx context.Context, token string) (ignoreToken, ignoreTokenState, error) {
	db, err := s.conn()
	if err != nil {
		return ignoreToken{}, tokenInvalid, err
	}
	var t ignoreToken
	var used, revoked sql.NullTime
	var expired bool
	err = db.QueryRowContext(ctx, `SELECT id, proposal_id, action, channel, created_at, expires_at, used_at, revoked_at, fail_count, expires_at <= NOW()
		FROM guardium_ignore_tokens WHERE token_hash = $1`, hashActionToken(token)).Scan(&t.ID, &t.ProposalID, &t.Action, &t.Channel, &t.CreatedAt, &t.ExpiresAt, &used, &revoked, &t.FailCount, &expired)
	if errors.Is(err, sql.ErrNoRows) {
		return ignoreToken{}, tokenInvalid, nil
	}
	if err != nil {
		return ignoreToken{}, tokenInvalid, err
	}
	if used.Valid {
		u := used.Time.UTC()
		t.UsedAt = &u
	}
	if revoked.Valid {
		r := revoked.Time.UTC()
		t.RevokedAt = &r
	}
	switch {
	case t.UsedAt != nil:
		return t, tokenUsed, nil
	case t.RevokedAt != nil:
		return t, tokenRevoked, nil
	case expired:
		return t, tokenExpired, nil
	}
	return t, tokenOK, nil
}

// consumeToken consumes the token atomically; only the first caller succeeds.
func (s ignoreStore) consumeToken(ctx context.Context, id, ip, ua string) (bool, error) {
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_tokens SET used_at = NOW(), used_ip = $2, used_ua = $3
		WHERE id = $1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > NOW()`, id, trunc(ip, 64), trunc(ua, 255))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// unconsumeToken gives the token back when the apply failed temporarily; after 3 consecutive failures the token is revoked.
func (s ignoreStore) unconsumeToken(ctx context.Context, id string) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE guardium_ignore_tokens SET used_at = NULL, used_ip = '', used_ua = '', fail_count = fail_count + 1,
		revoked_at = CASE WHEN fail_count + 1 >= 3 THEN NOW() ELSE NULL END WHERE id = $1`, id)
	return err
}

// revokeProposalTokens revokes all unused tokens of a proposal (when a decision is made).
func (s ignoreStore) revokeProposalTokens(ctx context.Context, proposalID string) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE guardium_ignore_tokens SET revoked_at = NOW() WHERE proposal_id = $1 AND used_at IS NULL AND revoked_at IS NULL`, proposalID)
	return err
}

// ---- ignore girdileri ----

const ruleColumnsIgnore = `id, proposal_id, tuple, tuple_key, member, mode, action_name, policy_name, group_desc, rule_desc, status, created_by, created_via, created_at, expires_at,
	reverted_by, reverted_at, revert_note, last_error, apply_log`

func scanIgnoreRule(sc interface{ Scan(...any) error }) (IgnoreRule, error) {
	var r IgnoreRule
	var prop sql.NullString
	var tuple, logRaw []byte
	var expires, reverted sql.NullTime
	if err := sc.Scan(&r.ID, &prop, &tuple, &r.TupleKey, &r.Member, &r.Mode, &r.ActionName, &r.PolicyName, &r.GroupDesc, &r.RuleDesc, &r.Status, &r.CreatedBy, &r.CreatedVia,
		&r.CreatedAt, &expires, &r.RevertedBy, &reverted, &r.RevertNote, &r.LastError, &logRaw); err != nil {
		return r, err
	}
	r.ProposalID = prop.String
	r.Reverting = r.Status == ignoreRuleRevertFailed && r.LastError == ignoreRevertingNote
	_ = json.Unmarshal(tuple, &r.Tuple)
	_ = json.Unmarshal(logRaw, &r.ApplyLog)
	r.CreatedAt = r.CreatedAt.UTC()
	if expires.Valid {
		t := expires.Time.UTC()
		r.ExpiresAt = &t
	}
	if reverted.Valid {
		t := reverted.Time.UTC()
		r.RevertedAt = &t
	}
	return r, nil
}

// reserveRule opens an ignore record in the "applying" state BEFORE the FIRST write to Guardium: a revertible trace remains even if the process crashes during the write. The hourly rate-limit
// check and the insertion are done under the same advisory lock (two concurrent calls cannot exceed the limit together). Returns errIgnoreRateLimited / errIgnoreRuleBusy.
func (s ignoreStore) reserveRule(ctx context.Context, r IgnoreRule, maxPerHour int) (int64, error) {
	db, err := s.conn()
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, ignoreApplyLockKey); err != nil {
		return 0, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM guardium_ignore_rules WHERE created_at > NOW() - interval '1 hour' AND status <> 'failed'`).Scan(&n); err != nil {
		return 0, err
	}
	if maxPerHour > 0 && n >= maxPerHour {
		return 0, errIgnoreRateLimited
	}
	tuple, _ := json.Marshal(r.Tuple.normalized())
	var expires, prop any
	if r.ExpiresAt != nil {
		expires = *r.ExpiresAt
	}
	if r.ProposalID != "" {
		prop = r.ProposalID
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO guardium_ignore_rules (proposal_id, tuple, tuple_key, member, mode, action_name, policy_name, group_desc, rule_desc, status, created_by, created_via, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'applying',$10,$11,$12) RETURNING id`,
		prop, string(tuple), r.TupleKey, r.Member, r.Mode, r.ActionName, r.PolicyName, r.GroupDesc, r.RuleDesc, trunc(r.CreatedBy, 160), r.CreatedVia, expires).Scan(&id)
	if err != nil {
		var pe *pq.Error
		if errors.As(err, &pe) && pe.Code == "23505" {
			return 0, errIgnoreRuleBusy
		}
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// activateRule makes the record whose write to Guardium has completed active.
func (s ignoreStore) activateRule(ctx context.Context, id int64, lines []string) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(nonNilStrings(lines))
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_rules SET status='active', apply_log=$2, last_error='' WHERE id=$1 AND status='applying'`, id, string(raw))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("ignore kaydı %d yazılıyor durumunda değil", id)
	}
	return nil
}

// failRule finalizes the record being written: status=failed (Guardium returned to its old state) or revert_failed (the revert could not be completed; retried).
func (s ignoreStore) failRule(ctx context.Context, id int64, status, errText string, lines []string) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(nonNilStrings(lines))
	_, err = db.ExecContext(ctx, `UPDATE guardium_ignore_rules SET status=$2, last_error=$3, apply_log=$4, attempt_at=NOW() WHERE id=$1 AND status='applying'`, id, status, trunc(errText, 1000), string(raw))
	return err
}

func (s ignoreStore) touchAttempt(ctx context.Context, id int64) {
	if db, err := s.conn(); err == nil {
		_, _ = db.ExecContext(ctx, `UPDATE guardium_ignore_rules SET attempt_at = NOW() WHERE id = $1`, id)
	}
}

func (s ignoreStore) rule(ctx context.Context, id int64) (IgnoreRule, error) {
	db, err := s.conn()
	if err != nil {
		return IgnoreRule{}, err
	}
	return scanIgnoreRule(db.QueryRowContext(ctx, `SELECT `+ruleColumnsIgnore+` FROM guardium_ignore_rules WHERE id = $1`, id))
}

func (s ignoreStore) rules(ctx context.Context, statuses []string, limit int) ([]IgnoreRule, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT ` + ruleColumnsIgnore + ` FROM guardium_ignore_rules`
	var args []any
	if len(statuses) > 0 {
		q += ` WHERE status = ANY($1)`
		args = append(args, pq.Array(statuses))
	}
	q += fmt.Sprintf(` ORDER BY created_at DESC LIMIT %d`, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IgnoreRule{}
	for rows.Next() {
		r, err := scanIgnoreRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// liveRule returns the live (active / being written / unreverted) ignore entry for a tuple and level (there can be at most one: partial unique index).
func (s ignoreStore) liveRule(ctx context.Context, tupleKey, mode string) (IgnoreRule, bool, error) {
	db, err := s.conn()
	if err != nil {
		return IgnoreRule{}, false, err
	}
	r, err := scanIgnoreRule(db.QueryRowContext(ctx, `SELECT `+ruleColumnsIgnore+` FROM guardium_ignore_rules WHERE tuple_key = $1 AND mode = $2 AND status IN ('active','applying','revert_failed') LIMIT 1`, tupleKey, mode))
	if errors.Is(err, sql.ErrNoRows) {
		return IgnoreRule{}, false, nil
	}
	return r, err == nil, err
}

// recentlyIgnoredKeys are the tuple keys of ignore entries that are active or were reverted/applied within the last graceHours
// (after an ignore is applied the activity may continue until open sessions end; no new proposal is produced during this time).
func (s ignoreStore) recentlyIgnoredKeys(ctx context.Context, graceHours int) (map[string]bool, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT tuple_key FROM guardium_ignore_rules
		WHERE status IN ('active','applying','revert_failed') OR (status <> 'failed' AND created_at > NOW() - ($1::int * interval '1 hour'))`, graceHours)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		if rows.Scan(&k) == nil {
			out[k] = true
		}
	}
	return out, rows.Err()
}

// markReverted writes the outcome of the record; only for a record that is still active / unreverted / being written (so concurrent revert and expiry do not overwrite each other's outcome).
// changed=false: the record has already been finalized by another operation.
func (s ignoreStore) markReverted(ctx context.Context, id int64, status, by, note, errText string) (bool, error) {
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	var res sql.Result
	if status == ignoreRuleRevertFailed {
		res, err = db.ExecContext(ctx, `UPDATE guardium_ignore_rules SET status=$2, last_error=$3, attempt_at=NOW() WHERE id=$1 AND status IN ('active','revert_failed','applying')`, id, status, trunc(errText, 1000))
	} else {
		res, err = db.ExecContext(ctx, `UPDATE guardium_ignore_rules SET status=$2, reverted_by=$3, reverted_at=NOW(), revert_note=$4, last_error='' WHERE id=$1 AND status IN ('active','revert_failed','applying')`,
			id, status, trunc(by, 160), trunc(note, 1000))
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ignoreRevertingNote: marker in the record's last_error field while a revert is in progress (revert_failed + this text = "reverting"; the UI does not show this as an error).
const ignoreRevertingNote = "geri alma sürüyor"

// beginRevert turns the active record into revert_failed with the "reverting" marker BEFORE touching Guardium. changed=false: the record is no longer active (another operation took it).
func (s ignoreStore) beginRevert(ctx context.Context, id int64) (bool, error) {
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_rules SET status='revert_failed', last_error=$2, attempt_at=NOW() WHERE id=$1 AND status='active'`, id, ignoreRevertingNote)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// abortRevert removes the marker of a revert that was abandoned without writing anything to Guardium (because of the lock); only a record still carrying that marker returns to active.
func (s ignoreStore) abortRevert(ctx context.Context, id int64) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE guardium_ignore_rules SET status='active', last_error='' WHERE id=$1 AND status='revert_failed' AND last_error=$2`, id, ignoreRevertingNote)
	return err
}

// dueRules are the entries that must be reverted: active ones that have expired and unreverted (revert_failed) ones (retried 5 minutes after the last attempt).
func (s ignoreStore) dueRules(ctx context.Context) ([]IgnoreRule, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT `+ruleColumnsIgnore+` FROM guardium_ignore_rules
		WHERE (status = 'active' AND expires_at IS NOT NULL AND expires_at <= NOW())
		   OR (status = 'revert_failed' AND (attempt_at IS NULL OR attempt_at < NOW() - interval '5 minutes'))
		ORDER BY created_at LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IgnoreRule{}
	for rows.Next() {
		r, err := scanIgnoreRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// reconcileStuckRules turns records left in "applying" by a crash or disconnect into revert_failed: it is not known how much was written to Guardium, the revert
// is idempotent (the member and rule are removed if present) and is retried every round. So a half-done apply does not remain as an orphan ignore.
func (s ignoreStore) reconcileStuckRules(ctx context.Context, olderThan time.Duration) (int, error) {
	db, err := s.conn()
	if err != nil {
		return 0, err
	}
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_rules SET status='revert_failed', last_error='uygulama yarıda kaldı: Guardium durumu doğrulanıp geri alınacak'
		WHERE status='applying' AND created_at < NOW() - ($1::float8 * interval '1 second')`, olderThan.Seconds())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// purgeOld deletes old tokens and old decided proposals (the evidence is already in the self-audit): so the tables do not grow without bound.
func (s ignoreStore) purgeOld(ctx context.Context) {
	db, err := s.conn()
	if err != nil {
		return
	}
	_, _ = db.ExecContext(ctx, `DELETE FROM guardium_ignore_tokens WHERE created_at < NOW() - interval '30 days'`)
	_, _ = db.ExecContext(ctx, `DELETE FROM guardium_ignore_proposals WHERE status IN ('applied','declined','closed','failed') AND updated_at < NOW() - interval '365 days'
		AND NOT EXISTS (SELECT 1 FROM guardium_ignore_rules r WHERE r.proposal_id = guardium_ignore_proposals.id AND r.status IN ('active','applying','revert_failed'))`)
}

// counts are the status counts for the summary.
func (s ignoreStore) counts(ctx context.Context) (map[string]int, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	rows, err := db.QueryContext(ctx, `SELECT 'proposal_' || status, count(*) FROM guardium_ignore_proposals GROUP BY status
		UNION ALL SELECT 'rule_' || status, count(*) FROM guardium_ignore_rules GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if rows.Scan(&k, &n) == nil {
			out[k] = n
		}
	}
	return out, rows.Err()
}

// ignoreNoteEN is the English of a decision note the system wrote itself; "" for people's own notes and for texts that are not known.
func ignoreNoteEN(note string) string {
	if en := textEN(note); en != note && !textLooksTurkish(en) {
		return en
	}
	return ""
}
