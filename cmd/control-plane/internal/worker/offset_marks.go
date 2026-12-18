// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
	"github.com/segmentio/kafka-go"

	"github.com/qubesight/control-plane/internal/kafkaauth"
)

// "Already stored" marks (2.0.141): nothing is stored twice when a stored batch is delivered again.
//
// The worker reads with a consumer group, stores a batch in ClickHouse and only then acknowledges (commits) it to Kafka. Whatever makes the acknowledgement fail or
// never happen - the group rebalanced while the batch was in flight (a patch swaps the workers one node after the other), the coordinator was briefly unknown, the
// worker was stopped between the two - leaves the batch stored but not acknowledged, and the next reader of the partition (the other worker, or the same one after
// the rebalance) starts from the last ACKNOWLEDGED offset and stores the same messages again (AWS cluster runs of 2.0.141: 5,000 rows, then 883 rows, stored twice).
//
// The order of one batch is now: (1) under a per-partition advisory lock read the marks, drop the rows whose message is at or below the mark of its partition;
// (2) store the rest in ClickHouse; (3) write the new marks and release the lock; (4) acknowledge to Kafka. A mark is kept after the acknowledgement on purpose: the
// other worker may still hold unwritten messages below it (fetched before this worker acknowledged) and must skip them when it flushes.
// The decisions are the pure functions below (spansOf, judgeMarks, splitStored, planAdvance); the PostgreSQL part only carries them (pgOffsetMarks).
//
// What the mark means: "every message of this partition up to and including stored_to has been durably handled" (stored, quarantined, or dropped by the ingest
// policy), and stored_ts is the highest Kafka message time among them. It holds because a worker acknowledges a message only after handling it and a worker starts
// a partition at the last acknowledged offset, so what lies below the first message of a batch is handled already.
//
// A mark can cost at most a duplicate, never a row. A message is skipped only when ALL THREE hold, each independent of the others:
//  1. the Kafka cluster id read at flush time (one Metadata call per guarded flush, no cache) is the id the mark was written under. The id read at flush time can only
//     be as new as, or newer than, the cluster the messages were fetched from; a newer id finds no marks, so the batch is stored (at worst a duplicate). The Redpanda
//     replacement builds new brokers with empty data directories on the same addresses: offsets start again at 0 in a cluster with ANOTHER id;
//  2. the message offset is at or below stored_to;
//  3. the message time is known and at or below stored_ts. A redelivered message is the same message with the same time; a message of a re-created log is newer than
//     everything the old log handled. If any message at or below the mark of a partition fails this test (or the mark has no time) the mark of that partition is
//     treated as stale for the whole batch: nothing of it is skipped and the mark is overwritten.
//
// If the marks cannot be read (PostgreSQL down, the cluster id unknown or not answered in time, the table not there yet) the worker does what it did before: it stores
// the batch and logs it. A batch is never dropped for want of a mark.

// partKey is one partition of one topic.
type partKey struct {
	Topic string
	Part  int
}

// partSpan is what one batch holds of a partition: the highest offset, the highest high-water mark the broker reported with those messages and the highest
// message time (epoch milliseconds, 0 when no message carries one).
type partSpan struct {
	MaxOffset int64
	MaxHWM    int64
	MaxTS     int64
}

// markVal is a stored mark: handled up to offset To, the newest handled message has time TS (epoch milliseconds).
type markVal struct {
	To int64
	TS int64
}

// msgMillis is the Kafka message time in epoch milliseconds, 0 when the message has none.
func msgMillis(m kafka.Message) int64 {
	if m.Time.IsZero() {
		return 0
	}
	if ms := m.Time.UnixMilli(); ms > 0 {
		return ms
	}
	return 0
}

// spansOf summarises the messages of a batch per partition.
func spansOf(msgs []kafka.Message) map[partKey]partSpan {
	out := map[partKey]partSpan{}
	for _, m := range msgs {
		k := partKey{m.Topic, m.Partition}
		s, ok := out[k]
		if !ok {
			s = partSpan{MaxOffset: m.Offset, MaxHWM: m.HighWaterMark, MaxTS: msgMillis(m)}
		} else {
			if t := msgMillis(m); t > s.MaxTS {
				s.MaxTS = t
			}
			if m.Offset > s.MaxOffset {
				s.MaxOffset = m.Offset
			}
			if m.HighWaterMark > s.MaxHWM {
				s.MaxHWM = m.HighWaterMark
			}
		}
		out[k] = s
	}
	return out
}

// sortedKeys is the partitions of a span map in a fixed order (the lock order: two workers must take the same locks in the same order).
func sortedKeys(spans map[partKey]partSpan) []partKey {
	keys := make([]partKey, 0, len(spans))
	for k := range spans {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Topic != keys[j].Topic {
			return keys[i].Topic < keys[j].Topic
		}
		return keys[i].Part < keys[j].Part
	})
	return keys
}

// judgeMarks decides which of the marks read may be trusted for this batch. A mark is STALE for the batch when a message of the batch at or below its offset has
// no time, or the mark has none, or the message is NEWER than everything the mark says was handled: a message that was handled has a time at or below stored_ts,
// so this one belongs to another log (re-created: the offsets started again). A stale mark is not honoured (nothing of that partition is skipped) and planAdvance
// overwrites it.
//
// The log end the broker reported with the messages is NOT a test (it was one until the AWS run of 17 Dec): a batch that was fetched before the other worker
// stored past it carries an older log end than that worker's mark - which is exactly the redelivery this exists for. The test called that mark stale, stored the
// batch a second time (993 rows, collapsed later only by the table's merge) and wrote the mark back down.
func judgeMarks(msgs []kafka.Message, spans map[partKey]partSpan, marks map[partKey]markVal) (honor map[partKey]markVal, stale map[partKey]bool) {
	honor = map[partKey]markVal{}
	stale = map[partKey]bool{}
	for k, mv := range marks {
		if _, ok := spans[k]; !ok {
			continue
		}
		honor[k] = mv
	}
	for _, m := range msgs {
		k := partKey{m.Topic, m.Partition}
		mv, ok := honor[k]
		if !ok || m.Offset > mv.To {
			continue
		}
		if t := msgMillis(m); t <= 0 || mv.TS <= 0 || t > mv.TS {
			delete(honor, k)
			stale[k] = true
		}
	}
	return honor, stale
}

// storedRow reports that the mark of the row's partition covers the row's message. A row whose Kafka position is unknown is never covered.
func storedRow(r *RawLog, honor map[partKey]markVal) bool {
	if !r.kOK || r.kTopic == "" || r.kTime <= 0 {
		return false
	}
	wm, ok := honor[partKey{r.kTopic, r.kPart}]
	return ok && r.kOff <= wm.To && r.kTime <= wm.TS
}

// splitStored moves the rows whose messages are already stored behind the others (the order inside both groups is kept) and returns how many rows are still
// to be written: the first n of the batch. Nothing is copied when no row is covered.
func splitStored(batch []RawLog, honor map[partKey]markVal) int {
	if len(honor) == 0 {
		return len(batch)
	}
	first := -1
	for i := range batch {
		if storedRow(&batch[i], honor) {
			first = i
			break
		}
	}
	if first < 0 {
		return len(batch)
	}
	n := first
	var skipped []RawLog
	skipped = append(skipped, batch[first])
	for i := first + 1; i < len(batch); i++ {
		if storedRow(&batch[i], honor) {
			skipped = append(skipped, batch[i])
			continue
		}
		batch[n] = batch[i]
		n++
	}
	copy(batch[n:], skipped)
	return n
}

// markAdvance is one mark to write: the partition has been handled up to To. Reset overwrites a stale mark instead of keeping the higher value.
type markAdvance struct {
	Key   partKey
	To    int64
	TS    int64
	Reset bool
}

// planAdvance is the marks to write once the batch is stored: per partition the highest message offset of the batch (the covered messages too: they are
// acknowledged together with the rest), except where the mark already covers all of it.
func planAdvance(spans map[partKey]partSpan, honor map[partKey]markVal, stale map[partKey]bool) []markAdvance {
	var out []markAdvance
	for _, k := range sortedKeys(spans) {
		sp := spans[k]
		if stale[k] {
			out = append(out, markAdvance{Key: k, To: sp.MaxOffset, TS: sp.MaxTS, Reset: true})
			continue
		}
		if wm, ok := honor[k]; ok && sp.MaxOffset <= wm.To && sp.MaxTS <= wm.TS {
			continue
		}
		out = append(out, markAdvance{Key: k, To: sp.MaxOffset, TS: sp.MaxTS})
	}
	return out
}

// ---- storage seam ----

// errMarkLockBusy: another worker holds the partition's lock (it is storing a batch of the same partition right now). The caller waits and tries again; it must
// NOT store without the lock, that is the duplicate this exists to prevent.
var errMarkLockBusy = errors.New("another worker is storing a batch of the same partition")

// offsetMarkStore is where the marks live and the cluster identity they are keyed by.
type offsetMarkStore interface {
	// ClusterID is the id of the Kafka cluster the worker reads from, read NOW (one call per guarded flush, never cached); an error (or an empty id) means the
	// marks cannot be used for this batch.
	ClusterID(ctx context.Context) (string, error)
	// Begin takes the locks of the partitions (in the order given) and reads their marks. errMarkLockBusy: retry; any other error: the marks are not available.
	Begin(ctx context.Context, cluster string, keys []partKey) (markSession, error)
}

// markSession is the open locks of one batch.
type markSession interface {
	Marks() map[partKey]markVal
	// Advance writes the marks, ends the session and releases the locks.
	Advance(ctx context.Context, adv []markAdvance) error
	// Release ends the session without writing; safe to call again after Advance.
	Release()
}

// writeGuard carries the marks of one batch through flushBatch.
type writeGuard struct {
	store   offsetMarkStore
	cluster string
	sess    markSession
	spans   map[partKey]partSpan
	honor   map[partKey]markVal
	adv     []markAdvance
	skipped int
	done    bool
}

var markFallbackLogAt atomic.Int64

// logMarkFallback: the marks are not usable and the batch is stored as before; said at most once a minute.
func logMarkFallback(format string, args ...any) {
	last := markFallbackLogAt.Load()
	if time.Since(time.Unix(0, last)) < time.Minute || !markFallbackLogAt.CompareAndSwap(last, time.Now().UnixNano()) {
		return
	}
	log.Printf("[ingest] already-stored marks not usable, the batch is stored as before (a redelivered batch could be stored twice): "+format, args...)
}

// beginWriteGuard takes the partition locks of the batch and judges the marks. It returns (nil, nil) when the worker does not use marks or they cannot be used
// right now (the batch is then stored as before), and an error only when the caller must wait and try again (errMarkLockBusy).
func (w *IngestionWorker) beginWriteGuard(ctx context.Context, msgs []kafka.Message) (*writeGuard, error) {
	if w.offsetMarks == nil || w.reader == nil || len(msgs) == 0 || w.isolated || w.historical {
		return nil, nil
	}
	cluster, err := w.offsetMarks.ClusterID(ctx)
	if err != nil || cluster == "" {
		logMarkFallback("the Kafka cluster id is not known (%v)", err)
		return nil, nil
	}
	spans := spansOf(msgs)
	keys := sortedKeys(spans)
	sess, err := w.offsetMarks.Begin(ctx, cluster, keys)
	if err != nil {
		if errors.Is(err, errMarkLockBusy) {
			return nil, err
		}
		logMarkFallback("%v", err)
		return nil, nil
	}
	honor, stale := judgeMarks(msgs, spans, sess.Marks())
	if len(stale) > 0 {
		log.Printf("[ingest] a stored-offset mark does not match the messages of its partition (the messages are newer than the mark: the topic was re-created): it is not honoured and is overwritten: %v", staleList(stale))
	}
	return &writeGuard{store: w.offsetMarks, cluster: cluster, sess: sess, spans: spans, honor: honor, adv: planAdvance(spans, honor, stale)}, nil
}

func staleList(stale map[partKey]bool) []string {
	var out []string
	for k := range stale {
		out = append(out, fmt.Sprintf("%s/%d", k.Topic, k.Part))
	}
	sort.Strings(out)
	return out
}

// split drops the rows whose messages are already stored and returns the rows still to write.
func (g *writeGuard) split(batch []RawLog) int {
	n := splitStored(batch, g.honor)
	g.skipped = len(batch) - n
	if g.skipped > 0 {
		log.Printf("[ingest] %d of %d rows were stored before (their Kafka acknowledgement did not arrive, e.g. a rebalance during a patch): not stored again, acknowledged", g.skipped, len(batch))
	}
	return n
}

// release ends the session without writing marks (the batch is not stored here: held, dropped by policy, or failed).
func (g *writeGuard) release() {
	if g != nil && g.sess != nil {
		g.sess.Release()
	}
}

// advance writes the marks of a batch that is now stored, before the Kafka acknowledgement. A failure is logged and the batch goes on as before.
func (g *writeGuard) advance(ctx context.Context) {
	if g == nil || g.done {
		return
	}
	g.done = true
	if len(g.adv) == 0 {
		g.sess.Release()
		return
	}
	actx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := g.sess.Advance(actx, g.adv); err != nil {
		g.sess.Release()
		logMarkFallback("the marks of a stored batch could not be written (%v)", err)
	}
}

// ---- PostgreSQL ----

const (
	marksTable      = "ingest_offset_marks"
	marksConnWait   = 3 * time.Second // opening the connection: longer than this and PostgreSQL counts as down for this batch
	marksClusterCtx = 2 * time.Second // the cluster id call of one flush: longer than this and the guard is off for this batch
)

// marksLockWait: another worker stores a batch of the same partition: wait this long for its lock, then give the batch back to be tried again (tests shorten it).
var marksLockWait = "8s"

// pgOffsetMarks keeps the marks in the product's PostgreSQL (ConfigDB) and asks the brokers for the cluster id.
type pgOffsetMarks struct {
	brokers []string
	topics  []string
	mu      sync.Mutex
	client  *kafka.Client // reused for its connections only; the id is NEVER kept
	gcAt    atomic.Int64  // when the marks of other clusters were last cleaned up
}

func newPGOffsetMarks(brokers, topics []string) *pgOffsetMarks {
	return &pgOffsetMarks{brokers: brokers, topics: topics}
}

// ClusterID asks the brokers for the cluster id at every call (one Metadata call per guarded flush, about a millisecond on the cluster network) and keeps nothing:
// during the Redpanda replacement the brokers on the same addresses are a NEW cluster for a few minutes, and an id remembered from before would judge the new log's
// messages against the old log's marks. No fallback to an earlier id when the call fails: the caller then does not use marks for this batch.
func (p *pgOffsetMarks) ClusterID(ctx context.Context) (string, error) {
	c, err := p.kafkaClient()
	if err != nil {
		return "", err
	}
	mctx, cancel := context.WithTimeout(ctx, marksClusterCtx)
	defer cancel()
	res, err := c.Metadata(mctx, &kafka.MetadataRequest{Topics: p.topics})
	if err != nil {
		return "", err
	}
	if res.ClusterID == "" {
		return "", errors.New("the brokers returned an empty cluster id")
	}
	return res.ClusterID, nil
}

func (p *pgOffsetMarks) kafkaClient() (*kafka.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil {
		return p.client, nil
	}
	if len(p.brokers) == 0 {
		return nil, errors.New("no brokers")
	}
	tr, err := kafkaauth.Transport()
	if err != nil {
		return nil, err
	}
	p.client = &kafka.Client{Addr: kafka.TCP(p.brokers...), Timeout: marksClusterCtx, Transport: tr}
	return p.client, nil
}

// lockKey is the advisory-lock key of one partition of one cluster.
func lockKey(cluster string, k partKey) int64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "qs-ingest-marks|%s|%s|%d", cluster, k.Topic, k.Part)
	return int64(h.Sum64())
}

type pgMarkSession struct {
	owner   *pgOffsetMarks
	conn    *sql.Conn
	tx      *sql.Tx
	cluster string
	marks   map[partKey]markVal
	ended   bool
}

func (p *pgOffsetMarks) Begin(ctx context.Context, cluster string, keys []partKey) (markSession, error) {
	db := ConfigDB()
	if db == nil {
		return nil, errors.New("the settings database is not connected")
	}
	cctx, cancel := context.WithTimeout(ctx, marksConnWait)
	conn, err := db.Conn(cctx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("settings database: %w", err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("settings database: %w", err)
	}
	s := &pgMarkSession{owner: p, conn: conn, tx: tx, cluster: cluster, marks: map[partKey]markVal{}}
	fail := func(err error) (markSession, error) {
		s.Release()
		var pe *pq.Error
		if errors.As(err, &pe) && pe.Code == "55P03" { // lock_not_available: lock_timeout expired
			return nil, errMarkLockBusy
		}
		return nil, fmt.Errorf("settings database: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL lock_timeout = '"+marksLockWait+"'"); err != nil {
		return fail(err)
	}
	lockKeys := make([]int64, 0, len(keys))
	topics := make([]string, 0, len(keys))
	seen := map[string]bool{}
	for _, k := range keys { // keys come sorted: the same lock order in every worker
		lockKeys = append(lockKeys, lockKey(cluster, k))
		if !seen[k.Topic] {
			seen[k.Topic] = true
			topics = append(topics, k.Topic)
		}
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(k) FROM unnest($1::bigint[]) AS u(k)`, pq.Array(lockKeys)); err != nil {
		return fail(err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT topic, part, stored_to, stored_ts FROM `+marksTable+` WHERE cluster_id = $1 AND topic = ANY($2)`, cluster, pq.Array(topics))
	if err != nil {
		return fail(err)
	}
	want := map[partKey]bool{}
	for _, k := range keys {
		want[k] = true
	}
	for rows.Next() {
		var topic string
		var part int
		var to, ts int64
		if err := rows.Scan(&topic, &part, &to, &ts); err != nil {
			rows.Close()
			return fail(err)
		}
		if k := (partKey{topic, part}); want[k] {
			s.marks[k] = markVal{To: to, TS: ts}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fail(err)
	}
	rows.Close()
	return s, nil
}

func (s *pgMarkSession) Marks() map[partKey]markVal { return s.marks }

func (s *pgMarkSession) Advance(ctx context.Context, adv []markAdvance) error {
	if s.ended {
		return errors.New("the session has ended")
	}
	var topics, rtopics []string
	var parts, tos, tss, rparts, rtos, rtss []int64
	for _, a := range adv {
		if a.Reset {
			rtopics, rparts, rtos, rtss = append(rtopics, a.Key.Topic), append(rparts, int64(a.Key.Part)), append(rtos, a.To), append(rtss, a.TS)
			continue
		}
		topics, parts, tos, tss = append(topics, a.Key.Topic), append(parts, int64(a.Key.Part)), append(tos, a.To), append(tss, a.TS)
	}
	if len(topics) > 0 {
		if _, err := s.tx.ExecContext(ctx, `INSERT INTO `+marksTable+` (cluster_id, topic, part, stored_to, stored_ts, updated_at)
			SELECT $1, t, p::int, o, m, NOW() FROM unnest($2::text[], $3::bigint[], $4::bigint[], $5::bigint[]) AS u(t, p, o, m)
			ON CONFLICT (cluster_id, topic, part) DO UPDATE SET stored_to = GREATEST(`+marksTable+`.stored_to, EXCLUDED.stored_to),
				stored_ts = GREATEST(`+marksTable+`.stored_ts, EXCLUDED.stored_ts), updated_at = NOW()`,
			s.cluster, pq.Array(topics), pq.Array(parts), pq.Array(tos), pq.Array(tss)); err != nil {
			return err
		}
	}
	if len(rtopics) > 0 {
		if _, err := s.tx.ExecContext(ctx, `INSERT INTO `+marksTable+` (cluster_id, topic, part, stored_to, stored_ts, updated_at)
			SELECT $1, t, p::int, o, m, NOW() FROM unnest($2::text[], $3::bigint[], $4::bigint[], $5::bigint[]) AS u(t, p, o, m)
			ON CONFLICT (cluster_id, topic, part) DO UPDATE SET stored_to = EXCLUDED.stored_to, stored_ts = EXCLUDED.stored_ts, updated_at = NOW()`,
			s.cluster, pq.Array(rtopics), pq.Array(rparts), pq.Array(rtos), pq.Array(rtss)); err != nil {
			return err
		}
	}
	// Marks of a cluster that no longer exists (replaced brokers) are never matched again; they are removed about once an hour, a week after their last write.
	if last := s.owner.gcAt.Load(); time.Since(time.Unix(0, last)) > time.Hour && s.owner.gcAt.CompareAndSwap(last, time.Now().UnixNano()) {
		_, _ = s.tx.ExecContext(ctx, `DELETE FROM `+marksTable+` WHERE cluster_id <> $1 AND updated_at < NOW() - INTERVAL '7 days'`, s.cluster)
	}
	s.ended = true
	err := s.tx.Commit()
	s.conn.Close()
	return err
}

func (s *pgMarkSession) Release() {
	if s.ended {
		return
	}
	s.ended = true
	_ = s.tx.Rollback()
	s.conn.Close()
}
