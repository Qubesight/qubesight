// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/chain"
	"github.com/qubesight/control-plane/internal/secrets"
)

// Self-audit: QubeSight's own management/access records. Records are kept in PostgreSQL append-only
// (trigger + privilege restriction); every record is chained to the hash of the previous record and
// signed with Ed25519. So deleting/changing/inserting records is both detected and proven.

const auditAdvisoryLock = 7770001

// Self-audit kategorileri.
const (
	AuditCatAuth      = "auth"      // login, logout, failed login, lockout, MFA
	AuditCatAccount   = "account"   // user/role creation, password reset
	AuditCatConfig    = "config"    // setting/integration/policy changes
	AuditCatData      = "data"      // log silme, restore, veri yok etme
	AuditCatExport    = "export"    // report/data export
	AuditCatAlert     = "alert"     // alarm rule, acknowledge/resolve
	AuditCatNotify    = "notify"    // notification channel changes
	AuditCatBackup    = "backup"    // backup/restore/DR
	AuditCatIntegrity = "integrity" // integrity verification/sealing
	AuditCatAccess    = "access"    // viewing audit records/evidence
	AuditCatSystem    = "system"    // internal system events
	AuditCatLicense   = "license"   // licence operations
	AuditCatSensitive = "sensitive" // sensitive data catalogue changes
)

// AuditEvent is a single self-audit record.
type AuditEvent struct {
	Seq        int64          `json:"seq"`
	EventID    string         `json:"event_id"`
	OccurredAt time.Time      `json:"occurred_at"`
	Category   string         `json:"category"`
	Action     string         `json:"action"`
	Outcome    string         `json:"outcome"` // success | failure | denied
	Severity   string         `json:"severity"`
	Actor      string         `json:"actor"`
	ActorRole  string         `json:"actor_role"`
	AuthMethod string         `json:"auth_method"`
	SourceIP   string         `json:"source_ip"`
	UserAgent  string         `json:"user_agent"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	HTTPMethod string         `json:"http_method"`
	HTTPPath   string         `json:"http_path"`
	HTTPStatus int            `json:"http_status"`
	RequestID  string         `json:"request_id"`
	Details    map[string]any `json:"details"`
	PrevHash   string         `json:"prev_hash"`
	RowHash    string         `json:"row_hash"`
	Signature  string         `json:"signature"`
	KeyID      string         `json:"key_id"`
}

// ErrAuditUnavailable is returned when there is no PostgreSQL connection.
var ErrAuditUnavailable = errors.New("denetim kaydı için PostgreSQL bağlantısı gerekli")

// AuditService writes/reads/verifies the self-audit records.
type AuditService struct {
	db func() *sql.DB

	mu      sync.Mutex
	signer  *chain.Signer
	pubKeys map[string]ed25519.PublicKey

	failures   int64 // count of records that could not be written PERMANENTLY and were dropped (health rule)
	lastFail   time.Time
	lastFailMu sync.Mutex

	// On transient write errors (PostgreSQL failover, switch to read-only, connection loss) records are not dropped: they wait in an in-memory retry queue
	// and are written when the database returns (2.0.115 N2).
	spoolMu    sync.Mutex
	spool      []AuditEvent
	spoolSince time.Time
	retrying   bool

	queue   chan AuditEvent
	pending atomic.Int64

	diskMu sync.Mutex
	disk   *auditDisk // write-ahead spool (assurance_audit_spool.go); nil = memory only
}

// NewAuditService creates the service with a connection provider.
func NewAuditService(db func() *sql.DB) *AuditService {
	return &AuditService{db: db, pubKeys: map[string]ed25519.PublicKey{}}
}

// FailureCount is the number of records that could not be written since the last start.
func (s *AuditService) FailureCount() (int64, time.Time) {
	s.lastFailMu.Lock()
	defer s.lastFailMu.Unlock()
	return s.failures, s.lastFail
}

// auditSpoolMax: the limit of the retry queue; if exceeded a new record is dropped and the dropped ones are counted (alarm).
const auditSpoolMax = 100000

// errAuditInvalid: the record itself is invalid (retrying is useless).
var errAuditInvalid = errors.New("geçersiz denetim kaydı")

// retryable: whether the error comes from a transient state of the database (retried) or from the record / is permanent (dropped and counted).
func auditRetryable(err error) bool {
	return err != nil && !errors.Is(err, errAuditInvalid) && !errors.Is(err, ErrAuditUnavailable)
}

// AuditBacklog is the number of records waiting to be written (the database is temporarily not writable) and the moment the oldest wait started.
func (s *AuditService) AuditBacklog() (int, time.Time) {
	s.spoolMu.Lock()
	defer s.spoolMu.Unlock()
	return len(s.spool), s.spoolSince
}

func (s *AuditService) countDropped(n int) {
	s.lastFailMu.Lock()
	s.failures += int64(n)
	s.lastFail = time.Now()
	s.lastFailMu.Unlock()
}

// spoolEvents: puts the records that could not be written into the retry queue (those exceeding the limit are dropped and counted). Starts the loop that drains the queue.
func (s *AuditService) spoolEvents(evs []AuditEvent) {
	s.spoolMu.Lock()
	room := auditSpoolMax - len(s.spool)
	if room < 0 {
		room = 0
	}
	take := evs
	if len(take) > room {
		take = evs[:room]
	}
	if len(s.spool) == 0 && len(take) > 0 {
		s.spoolSince = time.Now()
	}
	s.spool = append(s.spool, take...)
	start := !s.retrying && len(s.spool) > 0
	if start {
		s.retrying = true
	}
	s.spoolMu.Unlock()
	if over := len(evs) - len(take); over > 0 {
		s.ackDisk(evs[len(take):]...)
		s.pending.Add(-int64(over))
		s.countDropped(over)
		log.Printf("[self-audit] retry queue is full: %d records dropped", over)
	}
	if start {
		go s.retryLoop()
	}
}

// retryLoop writes the queued records when the database becomes writable (exponential backoff, at most 10 s); it stops when the queue empties.
func (s *AuditService) retryLoop() {
	wait := time.Second
	for {
		time.Sleep(wait)
		s.spoolMu.Lock()
		n := len(s.spool)
		if n == 0 {
			s.retrying = false
			s.spoolSince = time.Time{}
			s.spoolMu.Unlock()
			return
		}
		if n > 500 {
			n = 500
		}
		batch := append([]AuditEvent(nil), s.spool[:n]...)
		s.spoolMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := s.recordBatch(ctx, batch)
		cancel()
		switch {
		case err == nil:
			s.ackDisk(batch...)
		case auditRetryable(err):
			if wait < 10*time.Second {
				wait *= 2
			}
			continue
		default: // the record is invalid: try one by one, drop the invalid ones
			for _, ev := range batch {
				s.ackDisk(ev)
				if _, e := s.recordBatch(context.Background(), []AuditEvent{ev}); e != nil {
					s.countDropped(1)
					log.Printf("[self-audit] record dropped (%s.%s): %v", ev.Category, ev.Action, e)
				}
			}
		}
		wait = time.Second
		s.spoolMu.Lock()
		s.spool = s.spool[n:]
		if len(s.spool) == 0 {
			s.spoolSince = time.Time{}
		}
		s.spoolMu.Unlock()
		s.pending.Add(-int64(n))
	}
}

// trunc shortens the text to at most n bytes and cleans content PostgreSQL would reject: NUL bytes are dropped, invalid UTF-8 becomes "?" and the cut does not fall in the middle of a character
// (otherwise a single bad character coming from user input would make a whole audit or record row unwritable).
func trunc(v string, n int) string {
	if strings.IndexByte(v, 0) >= 0 {
		v = strings.ReplaceAll(v, "\x00", "")
	}
	if !utf8.ValidString(v) {
		v = strings.ToValidUTF8(v, "?")
	}
	if len(v) <= n {
		return v
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(v[cut]) {
		cut--
	}
	return v[:cut]
}

// auditDetails brings the details into a form that does not change in a JSONB round trip: floating-point numbers are converted to text.
func auditDetails(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = auditValue(v)
	}
	return out
}

// cleanAuditString cleans content PostgreSQL cannot write to JSONB (NUL; invalid UTF-8): so that a single bad character does not drop a whole batch write.
func cleanAuditString(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	return s
}

func auditValue(v any) any {
	switch t := v.(type) {
	case nil, bool:
		return t
	case string:
		return cleanAuditString(t)
	case int:
		return int64(t)
	case int32:
		return int64(t)
	case int64:
		return t
	case uint, uint32, uint64:
		return fmt.Sprint(t)
	case float32:
		return strconv.FormatFloat(float64(t), 'f', -1, 32)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case time.Time:
		return t.UTC().Format(time.RFC3339Nano)
	case map[string]any:
		return auditDetails(t)
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = cleanAuditString(s)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = auditValue(e)
		}
		return out
	default:
		return fmt.Sprint(t)
	}
}

// auditPayload is the deterministic (canonical) content that a record's hash covers.
func auditPayload(e AuditEvent) ([]byte, error) {
	return chain.Canonical(map[string]any{
		"seq": e.Seq, "event_id": e.EventID, "occurred_at": e.OccurredAt.UTC().Format(time.RFC3339Nano),
		"category": e.Category, "action": e.Action, "outcome": e.Outcome, "severity": e.Severity,
		"actor": e.Actor, "actor_role": e.ActorRole, "auth_method": e.AuthMethod,
		"source_ip": e.SourceIP, "user_agent": e.UserAgent, "target_type": e.TargetType, "target_id": e.TargetID,
		"http_method": e.HTTPMethod, "http_path": e.HTTPPath, "http_status": e.HTTPStatus, "request_id": e.RequestID,
		"details": e.Details,
	})
}

func (s *AuditService) loadSigner(ctx context.Context, db *sql.DB) (*chain.Signer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.signer != nil {
		return s.signer, nil
	}
	var keyID, pubPEM, privEnc string
	err := db.QueryRowContext(ctx, `SELECT key_id, public_pem, private_enc FROM assurance_keys WHERE status = 'active' ORDER BY created_at DESC LIMIT 1`).Scan(&keyID, &pubPEM, &privEnc)
	if err == nil {
		privPEM, derr := secrets.Decrypt(privEnc)
		if derr != nil {
			return nil, fmt.Errorf("imza anahtarı çözülemedi: %w", derr)
		}
		sg, serr := chain.SignerFromPEM([]byte(privPEM))
		if serr != nil {
			return nil, serr
		}
		s.signer = sg
		if pub, perr := chain.ParsePublicPEM([]byte(pubPEM)); perr == nil {
			s.pubKeys[keyID] = pub
		}
		return sg, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	sg, err := chain.NewSigner()
	if err != nil {
		return nil, err
	}
	privPEM, _ := sg.PrivatePEM()
	enc, err := secrets.Encrypt(string(privPEM))
	if err != nil {
		return nil, err
	}
	res, err := db.ExecContext(ctx, `INSERT INTO assurance_keys (key_id, public_pem, private_enc) VALUES ($1, $2, $3) ON CONFLICT (key_id) DO NOTHING`, sg.KeyID, string(sg.PublicPEM()), enc)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errors.New("imza anahtarı oluşturulamadı")
	}
	s.signer = sg
	s.pubKeys[sg.KeyID] = sg.Public()
	return sg, nil
}

// Signer returns the active signer (generates one if there is none).
func (s *AuditService) Signer(ctx context.Context) (*chain.Signer, error) {
	db := s.db()
	if db == nil {
		return nil, ErrAuditUnavailable
	}
	return s.loadSigner(ctx, db)
}

// TrustedKeys are all the public keys (active and retired) that can be used in verification.
func (s *AuditService) TrustedKeys(ctx context.Context) (map[string]ed25519.PublicKey, error) {
	db := s.db()
	if db == nil {
		return nil, ErrAuditUnavailable
	}
	rows, err := db.QueryContext(ctx, `SELECT key_id, public_pem FROM assurance_keys`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ed25519.PublicKey{}
	for rows.Next() {
		var id, pemStr string
		if rows.Scan(&id, &pemStr) != nil {
			continue
		}
		if pub, err := chain.ParsePublicPEM([]byte(pemStr)); err == nil {
			out[id] = pub
		}
	}
	return out, rows.Err()
}

// normalizeEvent applies defaults and limits the fields.
func normalizeEvent(ev AuditEvent) (AuditEvent, error) {
	if ev.EventID == "" {
		ev.EventID = uuid.NewString()
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now()
	}
	ev.OccurredAt = ev.OccurredAt.UTC().Truncate(time.Microsecond)
	if ev.Outcome == "" {
		ev.Outcome = "success"
	}
	if ev.Severity == "" {
		ev.Severity = "info"
		if ev.Outcome != "success" {
			ev.Severity = "warning"
		}
	}
	ev.Category, ev.Action = trunc(ev.Category, 32), trunc(ev.Action, 64)
	ev.Actor, ev.ActorRole, ev.AuthMethod = trunc(ev.Actor, 128), trunc(ev.ActorRole, 64), trunc(ev.AuthMethod, 32)
	ev.SourceIP, ev.UserAgent = trunc(ev.SourceIP, 64), trunc(ev.UserAgent, 255)
	ev.TargetType, ev.TargetID = trunc(ev.TargetType, 64), trunc(ev.TargetID, 255)
	ev.HTTPMethod, ev.HTTPPath, ev.RequestID = trunc(ev.HTTPMethod, 8), trunc(ev.HTTPPath, 255), trunc(ev.RequestID, 64)
	ev.Details = auditDetails(ev.Details)
	if ev.Category == "" || ev.Action == "" {
		return ev, errors.New("category ve action zorunlu")
	}
	return ev, nil
}

// Record appends an event to the chain synchronously (returns after the record is persistent).
func (s *AuditService) Record(ctx context.Context, ev AuditEvent) (AuditEvent, error) {
	out, err := s.recordBatch(ctx, []AuditEvent{ev})
	if err != nil {
		return ev, err
	}
	return out[0], nil
}

// recordBatch appends the events to the chain in order in a single transaction (a single commit).
func (s *AuditService) recordBatch(ctx context.Context, evs []AuditEvent) ([]AuditEvent, error) {
	db := s.db()
	if db == nil {
		return nil, ErrAuditUnavailable
	}
	if len(evs) == 0 {
		return nil, nil
	}
	signer, err := s.loadSigner(ctx, db)
	if err != nil {
		return nil, err
	}
	norm := make([]AuditEvent, len(evs))
	for i, ev := range evs {
		n, err := normalizeEvent(ev)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errAuditInvalid, err)
		}
		norm[i] = n
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, auditAdvisoryLock); err != nil {
		return nil, err
	}
	// Idempotent replay: records whose event id is already stored (written just before a crash, or by the disk spool replay) are skipped.
	ids := make([]string, len(norm))
	for i := range norm {
		ids[i] = norm[i].EventID
	}
	have := map[string]bool{}
	if rows, err := tx.QueryContext(ctx, `SELECT event_id FROM audit_events WHERE event_id = ANY($1)`, pq.Array(ids)); err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				have[id] = true
			}
		}
		rows.Close()
	} else {
		return nil, err
	}
	if len(have) > 0 {
		kept := make([]AuditEvent, 0, len(norm))
		for _, ev := range norm {
			if !have[ev.EventID] {
				kept = append(kept, ev)
			}
		}
		if len(kept) == 0 {
			return norm, nil
		}
		norm = kept
	}
	var lastSeq int64
	lastHash := chain.GenesisHash
	err = tx.QueryRowContext(ctx, `SELECT seq, row_hash FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&lastSeq, &lastHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	const cols = 23
	var sb strings.Builder
	args := make([]any, 0, len(norm)*cols)
	sb.WriteString(`INSERT INTO audit_events (seq, event_id, occurred_at, category, action, outcome, severity, actor, actor_role, auth_method,
		source_ip, user_agent, target_type, target_id, http_method, http_path, http_status, request_id, details, prev_hash, row_hash, signature, key_id) VALUES `)
	for i := range norm {
		ev := &norm[i]
		ev.Seq = lastSeq + 1
		ev.PrevHash = lastHash
		payload, err := auditPayload(*ev)
		if err != nil {
			return nil, err
		}
		ev.RowHash = chain.Hash(ev.PrevHash, payload)
		ev.Signature, ev.KeyID = signer.Sign(ev.RowHash), signer.KeyID
		lastSeq, lastHash = ev.Seq, ev.RowHash
		details, _ := json.Marshal(ev.Details)
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString("(")
		for c := 0; c < cols; c++ {
			if c > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("$" + strconv.Itoa(i*cols+c+1))
		}
		sb.WriteString(")")
		args = append(args, ev.Seq, ev.EventID, ev.OccurredAt, ev.Category, ev.Action, ev.Outcome, ev.Severity, ev.Actor, ev.ActorRole, ev.AuthMethod,
			ev.SourceIP, ev.UserAgent, ev.TargetType, ev.TargetID, ev.HTTPMethod, ev.HTTPPath, ev.HTTPStatus, ev.RequestID, string(details),
			ev.PrevHash, ev.RowHash, ev.Signature, ev.KeyID)
	}
	if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return norm, nil
}

// Start starts the asynchronous batch writer. Events added with Enqueue are written in bulk in a single
// commit within ~100 ms at the latest; so a slow network/disk does not delay user requests.
func (s *AuditService) Start(ctx context.Context) {
	s.mu.Lock()
	if s.queue != nil {
		s.mu.Unlock()
		return
	}
	s.queue = make(chan AuditEvent, 8192)
	q := s.queue
	s.mu.Unlock()
	go func() {
		for {
			var batch []AuditEvent
			select {
			case <-ctx.Done():
				// The queue is closed: from now on Enqueue writes the event synchronously (it does not leave it in a channel nobody reads and lose it).
				// Since sending is done under s.mu no new event can enter the channel after the lock is released; the remaining ones are drained.
				s.mu.Lock()
				if s.queue == q {
					s.queue = nil
				}
				s.mu.Unlock()
				// Try to write the remaining events.
				for {
					select {
					case ev := <-q:
						batch = append(batch, ev)
					default:
						if len(batch) > 0 {
							s.flushBatch(context.Background(), batch)
						}
						return
					}
				}
			case ev := <-q:
				batch = append(batch, ev)
			}
			timer := time.NewTimer(75 * time.Millisecond)
		collect:
			for len(batch) < 500 {
				select {
				case ev := <-q:
					batch = append(batch, ev)
				case <-timer.C:
					break collect
				}
			}
			timer.Stop()
			// A batch write racing with shutdown must not fail with a cancelled context (flushBatch sets its own 30 s limit).
			s.flushBatch(context.WithoutCancel(ctx), batch)
		}
	}()
}

func (s *AuditService) flushBatch(ctx context.Context, batch []AuditEvent) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := s.recordBatch(cctx, batch)
	switch {
	case err == nil:
		s.ackDisk(batch...)
		s.pending.Add(-int64(len(batch)))
	case auditRetryable(err):
		// Transient error (e.g. PostgreSQL failover): records are not dropped, they wait in the retry queue to be written; if the wait grows long an alarm is raised.
		log.Printf("[self-audit] %d records could not be written now, will retry: %v", len(batch), err)
		s.spoolEvents(batch) // pending drops when written from the queue
	default:
		// One of the records is invalid: let the valid ones be written, only the invalid one dropped.
		for _, ev := range batch {
			if _, e := s.recordBatch(cctx, []AuditEvent{ev}); e != nil {
				if auditRetryable(e) {
					s.spoolEvents([]AuditEvent{ev})
					continue
				}
				s.countDropped(1)
				s.ackDisk(ev)
				s.pending.Add(-1)
				log.Printf("[self-audit] could not write the record (%s.%s): %v", ev.Category, ev.Action, e)
				continue
			}
			s.ackDisk(ev)
			s.pending.Add(-1)
		}
	}
}

// Enqueue leaves the event to the batch writer (does not block). If the writer was not started or the queue is full
// the event is written synchronously.
func (s *AuditService) Enqueue(ev AuditEvent) {
	ev, ok := s.persist(ev) // write-ahead to the disk spool; false = size cap hit (dropped and counted)
	if !ok {
		return
	}
	// The non-blocking send is done under the lock: when the writer shuts down it sets the queue to nil and drains it; an event sent outside the lock
	// could fall into the channel after the drain and be lost.
	s.mu.Lock()
	if q := s.queue; q != nil {
		s.pending.Add(1)
		select {
		case q <- ev:
			s.mu.Unlock()
			return
		default:
			s.pending.Add(-1)
		}
	}
	s.mu.Unlock()
	s.RecordBestEffort(context.Background(), ev)
}

// Flush waits until all queued events are written.
func (s *AuditService) Flush(ctx context.Context) error {
	for s.pending.Load() > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return nil
}

// RecordBestEffort swallows the error but counts it and writes it to the log (does not block the user operation).
func (s *AuditService) RecordBestEffort(ctx context.Context, ev AuditEvent) {
	ev, ok := s.persist(ev)
	if !ok {
		return
	}
	_, err := s.Record(ctx, ev)
	if err == nil {
		s.ackDisk(ev)
		return
	}
	if auditRetryable(err) {
		// Transient error: the record is put in the retry queue (see spoolEvents); it stays on disk.
		s.pending.Add(1)
		s.spoolEvents([]AuditEvent{ev})
		log.Printf("[self-audit] record could not be written now, will retry (%s.%s): %v", ev.Category, ev.Action, err)
		return
	}
	s.ackDisk(ev)
	s.countDropped(1)
	log.Printf("[self-audit] could not write the record (%s.%s): %v", ev.Category, ev.Action, err)
}

// AuditFilter is the listing filter.
type AuditFilter struct {
	From, To   time.Time
	Categories []string
	Actions    []string
	Actors     []string
	Outcomes   []string
	Severities []string
	Q          string
	AfterSeq   int64
	Limit      int
	Offset     int
	Desc       bool
}

func (f AuditFilter) where() (string, []any) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if !f.From.IsZero() {
		add("occurred_at >= ?", f.From)
	}
	if !f.To.IsZero() {
		add("occurred_at < ?", f.To)
	}
	if f.AfterSeq > 0 {
		add("seq > ?", f.AfterSeq)
	}
	inList := func(col string, vals []string) {
		if len(vals) == 0 {
			return
		}
		ph := make([]string, len(vals))
		for i, v := range vals {
			args = append(args, v)
			ph[i] = "$" + strconv.Itoa(len(args))
		}
		conds = append(conds, col+" IN ("+strings.Join(ph, ",")+")")
	}
	inList("category", f.Categories)
	inList("action", f.Actions)
	inList("actor", f.Actors)
	inList("outcome", f.Outcomes)
	inList("severity", f.Severities)
	if q := strings.TrimSpace(f.Q); q != "" {
		args = append(args, "%"+strings.ReplaceAll(strings.ReplaceAll(q, "%", `\%`), "_", `\_`)+"%")
		p := "$" + strconv.Itoa(len(args))
		conds = append(conds, "(actor ILIKE "+p+" OR action ILIKE "+p+" OR target_id ILIKE "+p+" OR target_type ILIKE "+p+" OR http_path ILIKE "+p+" OR source_ip ILIKE "+p+" OR details::text ILIKE "+p+")")
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

const auditColumns = `seq, event_id, occurred_at, category, action, outcome, severity, actor, actor_role, auth_method, source_ip, user_agent,
	target_type, target_id, http_method, http_path, http_status, request_id, details, prev_hash, row_hash, signature, key_id`

func scanAudit(rows *sql.Rows) (AuditEvent, error) {
	var e AuditEvent
	var details []byte
	if err := rows.Scan(&e.Seq, &e.EventID, &e.OccurredAt, &e.Category, &e.Action, &e.Outcome, &e.Severity, &e.Actor, &e.ActorRole, &e.AuthMethod,
		&e.SourceIP, &e.UserAgent, &e.TargetType, &e.TargetID, &e.HTTPMethod, &e.HTTPPath, &e.HTTPStatus, &e.RequestID, &details,
		&e.PrevHash, &e.RowHash, &e.Signature, &e.KeyID); err != nil {
		return e, err
	}
	e.OccurredAt = e.OccurredAt.UTC()
	e.Details = map[string]any{}
	_ = json.Unmarshal(details, &e.Details)
	return e, nil
}

// List returns the records that match the filter and the total count.
func (s *AuditService) List(ctx context.Context, f AuditFilter) ([]AuditEvent, int64, error) {
	db := s.db()
	if db == nil {
		return nil, 0, ErrAuditUnavailable
	}
	where, args := f.where()
	var total int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM audit_events"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	order := auditListOrder(f)
	q := fmt.Sprintf("SELECT %s FROM audit_events%s ORDER BY seq %s LIMIT %d OFFSET %d", auditColumns, where, order, f.Limit, f.Offset)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []AuditEvent
	for rows.Next() {
		e, err := scanAudit(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// auditListOrder: the sort direction. By default newest first; a cursor-advancing read (AfterSeq != 0, not Desc) goes in ascending order.
// -1 means "from the start, ascending" (no filter is applied; where() filters only > 0): the export takes its first page ascending too, otherwise the first page would be the newest
// 1000 records and the cursor would move forward from there, skipping the old records (2.0.137 lab: 1,000 unique rows out of 6,654 records).
func auditListOrder(f AuditFilter) string {
	if !f.Desc && f.AfterSeq != 0 {
		return "ASC"
	}
	return "DESC"
}

// AuditVerifyResult is the result of chain verification.
type AuditVerifyResult struct {
	chain.Result
	FromSeq    int64     `json:"from_seq"`
	ToSeq      int64     `json:"to_seq"`
	Total      int64     `json:"total_events"`
	DurationMS int64     `json:"duration_ms"`
	KeyIDs     []string  `json:"key_ids"`
	VerifiedAt time.Time `json:"verified_at"`
	ReasonEN   string    `json:"reason_en,omitempty"` // English of the reason for the corruption (audit_chain_i18n.go)
}

// Verify verifies the chain (hash + signature) in the range [fromSeq, toSeq]. toSeq=0 -> to the end.
func (s *AuditService) Verify(ctx context.Context, fromSeq, toSeq int64) (AuditVerifyResult, error) {
	started := time.Now()
	out := AuditVerifyResult{FromSeq: fromSeq, ToSeq: toSeq}
	db := s.db()
	if db == nil {
		return out, ErrAuditUnavailable
	}
	keys, err := s.TrustedKeys(ctx)
	if err != nil {
		return out, err
	}
	for id := range keys {
		out.KeyIDs = append(out.KeyIDs, id)
	}
	if fromSeq < 1 {
		fromSeq = 1
	}
	out.FromSeq = fromSeq
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events`).Scan(&out.Total)
	startPrev := chain.GenesisHash
	if fromSeq > 1 {
		if err := db.QueryRowContext(ctx, `SELECT row_hash FROM audit_events WHERE seq = $1`, fromSeq-1).Scan(&startPrev); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				out.Result = chain.Result{OK: false, FirstBad: fromSeq - 1, Reason: "başlangıç öncesi kayıt bulunamadı (silinmiş olabilir)"}
				return out, nil
			}
			return out, err
		}
	}
	// Advance in pages of 5000: each page continues from the last hash of the previous one.
	cursor := fromSeq
	prev := startPrev
	agg := chain.Result{OK: true}
	for {
		q := fmt.Sprintf("SELECT %s FROM audit_events WHERE seq >= $1", auditColumns)
		args := []any{cursor}
		if toSeq > 0 {
			q += " AND seq <= $2"
			args = append(args, toSeq)
		}
		q += " ORDER BY seq ASC LIMIT 5000"
		rows, err := db.QueryContext(ctx, q, args...)
		if err != nil {
			return out, err
		}
		var links []chain.Link
		var lastSeq int64
		for rows.Next() {
			e, err := scanAudit(rows)
			if err != nil {
				rows.Close()
				return out, err
			}
			payload, err := auditPayload(e)
			if err != nil {
				rows.Close()
				return out, err
			}
			links = append(links, chain.Link{Seq: e.Seq, PrevHash: e.PrevHash, Payload: payload, Hash: e.RowHash, Signature: e.Signature, KeyID: e.KeyID})
			lastSeq = e.Seq
		}
		rows.Close()
		if len(links) == 0 {
			break
		}
		// Continuity between pages: the first link's seq must match the cursor.
		if links[0].Seq != cursor {
			agg = chain.Result{Checked: agg.Checked, OK: false, FirstBad: cursor, Reason: fmt.Sprintf("sıra boşluğu: %d bekleniyordu, %d bulundu (silinmiş kayıt olabilir)", cursor, links[0].Seq), Signatures: agg.Signatures}
			break
		}
		r := chain.Verify(links, prev, keys, true)
		agg.Checked += r.Checked
		agg.Signatures += r.Signatures
		agg.LastHash = r.LastHash
		if !r.OK {
			agg.OK, agg.FirstBad, agg.Reason = false, r.FirstBad, r.Reason
			break
		}
		prev = r.LastHash
		cursor = lastSeq + 1
		if len(links) < 5000 {
			break
		}
	}
	out.Result = agg
	out.DurationMS = time.Since(started).Milliseconds()
	out.VerifiedAt = time.Now().UTC()
	return out, nil
}

// AuditSummary is the summary shown on the dashboard.
type AuditSummary struct {
	Total       int64            `json:"total"`
	Last24h     int64            `json:"last_24h"`
	FirstAt     *time.Time       `json:"first_at"`
	LastAt      *time.Time       `json:"last_at"`
	ByCategory  map[string]int64 `json:"by_category"`
	FailedLogin int64            `json:"failed_logins_24h"`
	Denied      int64            `json:"denied_24h"`
	TopActors   []NameCount      `json:"top_actors"`
	HeadHash    string           `json:"head_hash"`
	HeadSeq     int64            `json:"head_seq"`
}

// NameCount is a name-count pair.
type NameCount struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// Summary computes the summary of the records.
func (s *AuditService) Summary(ctx context.Context) (AuditSummary, error) {
	out := AuditSummary{ByCategory: map[string]int64{}}
	db := s.db()
	if db == nil {
		return out, ErrAuditUnavailable
	}
	var first, last sql.NullTime
	if err := db.QueryRowContext(ctx, `SELECT count(*), min(occurred_at), max(occurred_at),
		count(*) FILTER (WHERE occurred_at > now() - interval '24 hours'),
		count(*) FILTER (WHERE category = 'auth' AND action = 'login_failed' AND occurred_at > now() - interval '24 hours'),
		count(*) FILTER (WHERE outcome = 'denied' AND occurred_at > now() - interval '24 hours')
		FROM audit_events`).Scan(&out.Total, &first, &last, &out.Last24h, &out.FailedLogin, &out.Denied); err != nil {
		return out, err
	}
	if first.Valid {
		t := first.Time.UTC()
		out.FirstAt = &t
	}
	if last.Valid {
		t := last.Time.UTC()
		out.LastAt = &t
	}
	if rows, err := db.QueryContext(ctx, `SELECT category, count(*) FROM audit_events GROUP BY category`); err == nil {
		for rows.Next() {
			var c string
			var n int64
			if rows.Scan(&c, &n) == nil {
				out.ByCategory[c] = n
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT actor, count(*) c FROM audit_events WHERE actor <> '' AND occurred_at > now() - interval '30 days' GROUP BY actor ORDER BY c DESC LIMIT 8`); err == nil {
		for rows.Next() {
			var n NameCount
			if rows.Scan(&n.Name, &n.Count) == nil {
				out.TopActors = append(out.TopActors, n)
			}
		}
		rows.Close()
	}
	_ = db.QueryRowContext(ctx, `SELECT seq, row_hash FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&out.HeadSeq, &out.HeadHash)
	return out, nil
}
