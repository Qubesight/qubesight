// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

// fakeMarkStore is the marks table and the partition lock in memory: one session at a time, like the advisory locks that serialise two workers.
type fakeMarkStore struct {
	lock       sync.Mutex // held from Begin to Advance/Release
	mu         sync.Mutex
	cluster    string
	clusterErr error
	clusterFn  func() (string, error) // when set, answers every ClusterID call (an id that changes, a call that fails)
	beginErr   error
	marks      map[string]map[partKey]markVal
	begins     int
	advances   [][]markAdvance
}

func newFakeMarks(cluster string) *fakeMarkStore {
	return &fakeMarkStore{cluster: cluster, marks: map[string]map[partKey]markVal{}}
}

// markTime is the Kafka message time of offset off in these tests: later offsets are later messages.
func markTime(off int64) time.Time { return time.UnixMilli(1_800_000_000_000 + off*10) }

// set records a mark as the worker would have: handled up to `to`, the newest handled message is the one at offset `to`.
func (f *fakeMarkStore) set(cluster string, k partKey, to int64) {
	f.setTS(cluster, k, to, markTime(to).UnixMilli())
}

func (f *fakeMarkStore) setTS(cluster string, k partKey, to, ts int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.marks[cluster] == nil {
		f.marks[cluster] = map[partKey]markVal{}
	}
	f.marks[cluster][k] = markVal{To: to, TS: ts}
}

func (f *fakeMarkStore) getVal(cluster string, k partKey) (markVal, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.marks[cluster][k]
	return v, ok
}

func (f *fakeMarkStore) get(cluster string, k partKey) (int64, bool) {
	v, ok := f.getVal(cluster, k)
	return v.To, ok
}

func (f *fakeMarkStore) ClusterID(ctx context.Context) (string, error) {
	if f.clusterFn != nil {
		return f.clusterFn()
	}
	return f.cluster, f.clusterErr
}

func (f *fakeMarkStore) Begin(ctx context.Context, cluster string, keys []partKey) (markSession, error) {
	f.mu.Lock()
	f.begins++
	err := f.beginErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	f.lock.Lock()
	s := &fakeMarkSession{f: f, cluster: cluster, marks: map[partKey]markVal{}}
	for _, k := range keys {
		if v, ok := f.getVal(cluster, k); ok {
			s.marks[k] = v
		}
	}
	return s, nil
}

type fakeMarkSession struct {
	f       *fakeMarkStore
	cluster string
	marks   map[partKey]markVal
	ended   bool
}

func (s *fakeMarkSession) Marks() map[partKey]markVal { return s.marks }

func (s *fakeMarkSession) Advance(ctx context.Context, adv []markAdvance) error {
	if s.ended {
		return errors.New("ended")
	}
	s.f.mu.Lock()
	s.f.advances = append(s.f.advances, adv)
	s.f.mu.Unlock()
	for _, a := range adv {
		cur, ok := s.f.getVal(s.cluster, a.Key)
		if a.Reset || !ok {
			s.f.setTS(s.cluster, a.Key, a.To, a.TS) // overwrite
			continue
		}
		s.f.setTS(s.cluster, a.Key, max(cur.To, a.To), max(cur.TS, a.TS)) // GREATEST of both, as the SQL does
	}
	s.Release()
	return nil
}

func (s *fakeMarkSession) Release() {
	if s.ended {
		return
	}
	s.ended = true
	s.f.lock.Unlock()
}

const markTestPayload = `{"sql_timestamp":"2026-09-15 10:00:00","db_user":"alice","sql_query":"SELECT %d","verb":"SELECT"}`

func markMsg(part int, off int64) kafka.Message {
	return kafka.Message{Topic: "raw", Partition: part, Offset: off, Time: markTime(off), Value: []byte(fmt.Sprintf(markTestPayload, off))}
}

func fastCommitRetries(t *testing.T) {
	old := commitRetryWaits
	commitRetryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { commitRetryWaits = old })
}

// runMarkWorker reads msgs with a worker that has the marks and stops after its first successful acknowledgement (or the timeout).
func runMarkWorker(store offsetMarkStore, ch *mockCHConn, msgs []kafka.Message, commitErr error, timeout time.Duration) *flakyCommitReader {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	reader := &flakyCommitReader{onOK: cancel}
	reader.messages = msgs
	reader.commitErr = commitErr
	w := &IngestionWorker{reader: reader, chConn: ch, BatchSize: len(msgs), FlushInterval: time.Hour, offsetMarks: store}
	w.Start(ctx)
	return reader
}

// The defect of the AWS cluster runs: a batch is stored, its acknowledgement is refused (the group rebalanced), the next owner of the partition is handed the same
// offsets. It stores nothing and acknowledges.
func TestRedeliveredStoredBatchIsNotStoredAgain(t *testing.T) {
	fastCommitRetries(t)
	store := newFakeMarks("rp-A")
	ch := &mockCHConn{dynamicFail: true}
	msgs := []kafka.Message{markMsg(0, 100), markMsg(0, 101), markMsg(0, 102)}

	// worker 1: stores the batch, every acknowledgement is refused
	runMarkWorker(store, ch, msgs, errors.New("[22] Illegal Generation"), 400*time.Millisecond)
	if ch.persistedRows != 3 {
		t.Fatalf("worker 1 stored %d rows, want 3 (and not again on its own retries)", ch.persistedRows)
	}
	if v, ok := store.get("rp-A", partKey{"raw", 0}); !ok || v != 102 {
		t.Fatalf("mark = %d (%v), want 102", v, ok)
	}

	// worker 2: the new owner starts at the last acknowledged offset and is handed the same messages
	r2 := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 3 {
		t.Fatalf("rows after the redelivery = %d, want 3 (nothing stored twice)", ch.persistedRows)
	}
	if len(r2.committed) != 3 {
		t.Fatalf("the new owner acknowledged %d messages, want 3", len(r2.committed))
	}
}

// The batch is stored, the process stops before it could acknowledge (no acknowledgement at all): the restarted worker does not store it again.
func TestWorkerStoppedBetweenWriteAndCommitDoesNotRepeat(t *testing.T) {
	fastCommitRetries(t)
	store := newFakeMarks("rp-A")
	ch := &mockCHConn{dynamicFail: true}
	msgs := []kafka.Message{markMsg(0, 10), markMsg(0, 11)}
	runMarkWorker(store, ch, msgs, errors.New("closed"), 150*time.Millisecond)
	runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 2 {
		t.Fatalf("rows = %d, want 2", ch.persistedRows)
	}
}

// Re-read = the old tail + new messages: only the new ones are stored; everything is acknowledged; the mark moves on.
func TestPartialOverlapStoresOnlyTheNewMessages(t *testing.T) {
	store := newFakeMarks("rp-A")
	store.set("rp-A", partKey{"raw", 0}, 101) // 100 and 101 are stored
	ch := &mockCHConn{dynamicFail: true}
	msgs := []kafka.Message{markMsg(0, 100), markMsg(0, 101), markMsg(0, 102), markMsg(0, 103)}
	r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 2 {
		t.Fatalf("rows = %d, want 2 (offsets 102 and 103)", ch.persistedRows)
	}
	if len(r.committed) != 4 {
		t.Fatalf("acknowledged %d, want all 4", len(r.committed))
	}
	if v, _ := store.get("rp-A", partKey{"raw", 0}); v != 103 {
		t.Fatalf("mark = %d, want 103", v)
	}
}

// PostgreSQL (the marks) unavailable at write time: the batch is stored and acknowledged as before, nothing is lost and nothing is skipped.
func TestMarksUnavailableStoresAsBefore(t *testing.T) {
	for name, mk := range map[string]func() *fakeMarkStore{
		"begin fails": func() *fakeMarkStore {
			f := newFakeMarks("rp-A")
			f.beginErr = errors.New("connection refused")
			return f
		},
		"no cluster id": func() *fakeMarkStore { f := newFakeMarks(""); return f },
		"cluster error": func() *fakeMarkStore {
			f := newFakeMarks("rp-A")
			f.clusterErr = errors.New("metadata timeout")
			return f
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := mk()
			store.set("rp-A", partKey{"raw", 0}, 1000) // a mark that WOULD cover everything: it must not be used when the store is down
			store.set("", partKey{"raw", 0}, 1000)
			ch := &mockCHConn{dynamicFail: true}
			msgs := []kafka.Message{markMsg(0, 5), markMsg(0, 6)}
			r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
			if ch.persistedRows != 2 || len(r.committed) != 2 {
				t.Fatalf("stored %d, acknowledged %d; want 2 and 2", ch.persistedRows, len(r.committed))
			}
		})
	}
}

// Writing the marks fails after the rows are stored: the batch is acknowledged anyway (as before).
type failAdvanceStore struct{ *fakeMarkStore }

func (f failAdvanceStore) Begin(ctx context.Context, cluster string, keys []partKey) (markSession, error) {
	s, err := f.fakeMarkStore.Begin(ctx, cluster, keys)
	if err != nil {
		return nil, err
	}
	return failAdvanceSession{s}, nil
}

type failAdvanceSession struct{ markSession }

func (failAdvanceSession) Advance(ctx context.Context, adv []markAdvance) error {
	return errors.New("connection lost")
}

func TestMarkWriteFailureStillAcknowledges(t *testing.T) {
	store := failAdvanceStore{newFakeMarks("rp-A")}
	ch := &mockCHConn{dynamicFail: true}
	r := runMarkWorker(store, ch, []kafka.Message{markMsg(0, 1), markMsg(0, 2)}, nil, 2*time.Second)
	if ch.persistedRows != 2 || len(r.committed) != 2 {
		t.Fatalf("stored %d, acknowledged %d; want 2 and 2", ch.persistedRows, len(r.committed))
	}
	// the lock is free again (a leak would block the next Begin forever)
	done := make(chan struct{})
	go func() {
		s, _ := store.Begin(context.Background(), "rp-A", nil)
		s.Release()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the partition lock was not released after a failed mark write")
	}
}

// A topic that was re-created: offsets start again at 0 and a mark of the old log must not make the worker skip new data.
func TestRecreatedTopicIsNotSkipped(t *testing.T) {
	t.Run("another cluster id", func(t *testing.T) {
		store := newFakeMarks("rp-NEW")
		store.set("rp-OLD", partKey{"raw", 0}, 5000)
		ch := &mockCHConn{dynamicFail: true}
		msgs := []kafka.Message{markMsg(0, 0), markMsg(0, 1), markMsg(0, 2)}
		r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
		if ch.persistedRows != 3 || len(r.committed) != 3 {
			t.Fatalf("stored %d, acknowledged %d; want 3 and 3", ch.persistedRows, len(r.committed))
		}
		if v, _ := store.get("rp-NEW", partKey{"raw", 0}); v != 2 {
			t.Fatalf("new cluster's mark = %d, want 2", v)
		}
		if v, _ := store.get("rp-OLD", partKey{"raw", 0}); v != 5000 {
			t.Fatalf("the old cluster's mark was changed: %d", v)
		}
	})
	// The same cluster id and a new, short log: the time of its messages decides (they are newer than everything the old log handled), not the log end.
	t.Run("same cluster id, a new short log", func(t *testing.T) {
		store := newFakeMarks("rp-A")
		store.set("rp-A", partKey{"raw", 0}, 5000)
		ch := &mockCHConn{dynamicFail: true}
		msgs := []kafka.Message{markMsg(0, 0), markMsg(0, 1), markMsg(0, 2)}
		for i := range msgs {
			msgs[i].HighWaterMark = 3 // the broker's log end of the new, short log
			msgs[i].Time = markTime(6000 + int64(i))
		}
		r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
		if ch.persistedRows != 3 || len(r.committed) != 3 {
			t.Fatalf("stored %d, acknowledged %d; want 3 and 3", ch.persistedRows, len(r.committed))
		}
		if v, _ := store.get("rp-A", partKey{"raw", 0}); v != 2 {
			t.Fatalf("the stale mark was not overwritten: %d, want 2", v)
		}
	})
}

// A line re-sent from the unrecognised-logs queue (or any re-send) is a NEW Kafka message with a new offset: the marks never cover it.
func TestResentLineIsNotSkipped(t *testing.T) {
	store := newFakeMarks("rp-A")
	store.set("rp-A", partKey{"raw", 0}, 150)
	ch := &mockCHConn{dynamicFail: true}
	r := runMarkWorker(store, ch, []kafka.Message{markMsg(0, 151), markMsg(0, 152)}, nil, 2*time.Second)
	if ch.persistedRows != 2 || len(r.committed) != 2 {
		t.Fatalf("stored %d, acknowledged %d; want 2 and 2", ch.persistedRows, len(r.committed))
	}
}

// Two partitions in one batch, interleaved: each is judged against its own mark; the order of the rows that are stored is kept.
func TestInterleavedPartitionsAreJudgedSeparately(t *testing.T) {
	store := newFakeMarks("rp-A")
	store.set("rp-A", partKey{"raw", 0}, 10)
	store.set("rp-A", partKey{"raw", 1}, 2)
	ch := &mockCHConn{dynamicFail: true}
	msgs := []kafka.Message{markMsg(0, 9), markMsg(1, 1), markMsg(0, 11), markMsg(1, 3), markMsg(0, 10), markMsg(1, 4), markMsg(2, 7)}
	r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 4 { // p0:11, p1:3, p1:4, p2:7
		t.Fatalf("rows = %d, want 4", ch.persistedRows)
	}
	if len(r.committed) != 7 {
		t.Fatalf("acknowledged %d, want 7", len(r.committed))
	}
	for k, want := range map[partKey]int64{{"raw", 0}: 11, {"raw", 1}: 4, {"raw", 2}: 7} {
		if v, _ := store.get("rp-A", k); v != want {
			t.Errorf("mark %v = %d, want %d", k, v, want)
		}
	}
}

// Another worker holds the lock of a partition: the batch is NOT stored without it; it is kept and tried again.
func TestLockBusyDoesNotStoreWithoutTheLock(t *testing.T) {
	store := newFakeMarks("rp-A")
	store.beginErr = errMarkLockBusy
	ch := &mockCHConn{dynamicFail: true}
	runMarkWorker(store, ch, []kafka.Message{markMsg(0, 1), markMsg(0, 2)}, nil, 300*time.Millisecond)
	if ch.persistedRows != 0 {
		t.Fatalf("stored %d rows without the partition lock", ch.persistedRows)
	}
}

// Two workers are handed the same uncommitted messages at the same time (a rebalance: both fetched them): together they store each row once.
func TestTwoWorkersWithTheSameMessagesStoreOnce(t *testing.T) {
	store := newFakeMarks("rp-A")
	msgs := []kafka.Message{}
	for i := int64(0); i < 40; i++ {
		msgs = append(msgs, markMsg(int(i%2), i))
	}
	ch1, ch2 := &mockCHConn{dynamicFail: true}, &mockCHConn{dynamicFail: true}
	var wg sync.WaitGroup
	for _, ch := range []*mockCHConn{ch1, ch2} {
		wg.Add(1)
		go func(ch *mockCHConn) {
			defer wg.Done()
			runMarkWorker(store, ch, msgs, nil, 3*time.Second)
		}(ch)
	}
	wg.Wait()
	if got := ch1.persistedRows + ch2.persistedRows; got != 40 {
		t.Fatalf("rows stored by both workers = %d, want 40 (%d + %d)", got, ch1.persistedRows, ch2.persistedRows)
	}
}

// A worker without marks (tests, benchmark, the other sources) behaves exactly as before.
func TestNoMarkStoreIsTheOldBehaviour(t *testing.T) {
	ch := &mockCHConn{dynamicFail: true}
	r := runMarkWorker(nil, ch, []kafka.Message{markMsg(0, 1), markMsg(0, 2)}, nil, 2*time.Second)
	if ch.persistedRows != 2 || len(r.committed) != 2 {
		t.Fatalf("stored %d, acknowledged %d; want 2 and 2", ch.persistedRows, len(r.committed))
	}
}

// ---- the decision functions ----

func TestJudgeMarks(t *testing.T) {
	msg := func(part int, off int64, hwm int64, tm int64) kafka.Message {
		m := kafka.Message{Topic: "raw", Partition: part, Offset: off, HighWaterMark: hwm}
		if tm > 0 {
			m.Time = time.UnixMilli(tm)
		}
		return m
	}
	msgs := []kafka.Message{
		msg(0, 100, 500, 1000), msg(0, 120, 500, 1100), // honoured: offsets and times within the mark
		msg(1, 3, 4, 900),  // an older log end than the mark (fetched before the other worker stored past it): honoured, the log end is no test
		msg(2, 9, 0, 0),    // zero time at or below the mark: stale
		msg(3, 5, 0, 5000), // newer than the mark's time although the offset is covered: stale (re-created log)
		msg(4, 50, 0, 100), // offset above the mark: nothing to judge, honoured
		msg(5, 5, 0, 800),  // the mark has no time: stale
		msg(6, 5, 0, 800),  // no mark
	}
	spans := spansOf(msgs)
	marks := map[partKey]markVal{
		{"raw", 0}: {To: 110, TS: 1100}, {"raw", 1}: {To: 5000, TS: 9000}, {"raw", 2}: {To: 9, TS: 9000}, {"raw", 3}: {To: 9, TS: 1000},
		{"raw", 4}: {To: 10, TS: 50}, {"raw", 5}: {To: 9, TS: 0}, {"other", 0}: {To: 1, TS: 1},
	}
	honor, stale := judgeMarks(msgs, spans, marks)
	if len(honor) != 3 || honor[partKey{"raw", 0}].To != 110 || honor[partKey{"raw", 1}].To != 5000 || honor[partKey{"raw", 4}].To != 10 {
		t.Fatalf("honor = %v", honor)
	}
	for _, p := range []int{2, 3, 5} {
		if !stale[partKey{"raw", p}] {
			t.Errorf("partition %d should be stale (stale = %v)", p, stale)
		}
	}
	if len(stale) != 3 {
		t.Fatalf("stale = %v", stale)
	}
}

func TestSplitStoredKeepsTheOrderAndIgnoresUnknownPositions(t *testing.T) {
	mk := func(topic string, part int, off int64, known bool) RawLog {
		return RawLog{kTopic: topic, kPart: part, kOff: off, kTime: 100 + off, kOK: known, SqlQuery: fmt.Sprintf("%s/%d/%d", topic, part, off)}
	}
	batch := []RawLog{mk("t", 0, 1, true), mk("t", 0, 5, true), mk("t", 1, 1, true), mk("t", 0, 3, true), mk("x", 0, 1, false), mk("t", 1, 9, true)}
	n := splitStored(batch, map[partKey]markVal{{"t", 0}: {To: 3, TS: 103}, {"t", 1}: {To: 1, TS: 101}})
	if n != 3 {
		t.Fatalf("n = %d, want 3", n)
	}
	want := []string{"t/0/5", "x/0/1", "t/1/9", "t/0/1", "t/1/1", "t/0/3"}
	for i, w := range want {
		if batch[i].SqlQuery != w {
			t.Fatalf("batch[%d] = %s, want %s (all: %v)", i, batch[i].SqlQuery, w, queries(batch))
		}
	}
	// nothing covered: nothing moves
	b2 := []RawLog{mk("t", 0, 9, true)}
	if n := splitStored(b2, map[partKey]markVal{{"t", 0}: {To: 3, TS: 103}}); n != 1 {
		t.Fatalf("n = %d, want 1", n)
	}
	if n := splitStored(b2, nil); n != 1 {
		t.Fatalf("n = %d, want 1", n)
	}
	// a row without a message time, or a mark without one, is never covered
	b3 := []RawLog{{kTopic: "t", kPart: 0, kOff: 1, kOK: true}, mk("t", 0, 2, true)}
	if n := splitStored(b3, map[partKey]markVal{{"t", 0}: {To: 9, TS: 0}}); n != 2 {
		t.Fatalf("n = %d, want 2 (stored_ts 0 never skips)", n)
	}
	if n := splitStored(b3, map[partKey]markVal{{"t", 0}: {To: 9, TS: 999}}); n != 1 {
		t.Fatalf("n = %d, want 1 (only the row without a time is kept)", n)
	}
}

func queries(b []RawLog) []string {
	var out []string
	for _, r := range b {
		out = append(out, r.SqlQuery)
	}
	return out
}

func TestPlanAdvance(t *testing.T) {
	spans := map[partKey]partSpan{{"raw", 0}: {MaxOffset: 110, MaxTS: 50}, {"raw", 1}: {MaxOffset: 4, MaxTS: 40}, {"raw", 2}: {MaxOffset: 8, MaxTS: 80}, {"raw", 3}: {MaxOffset: 6, MaxTS: 60}}
	honor := map[partKey]markVal{{"raw", 0}: {To: 110, TS: 50}, {"raw", 2}: {To: 3, TS: 30}}
	stale := map[partKey]bool{{"raw", 3}: true}
	got := planAdvance(spans, honor, stale)
	want := []markAdvance{{Key: partKey{"raw", 1}, To: 4, TS: 40}, {Key: partKey{"raw", 2}, To: 8, TS: 80}, {Key: partKey{"raw", 3}, To: 6, TS: 60, Reset: true}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// ---- the three conditions: cluster id read at flush time, offset, message time ----

// The cluster id changes between two flushes with no time passing (the Redpanda replacement: new brokers on the same addresses). The second batch is the new log's
// offsets 0..; an id remembered from the first flush would judge them against the old marks and skip them.
func TestClusterIDIsReadAtEveryFlush(t *testing.T) {
	store := newFakeMarks("")
	id := "rp-OLD"
	store.clusterFn = func() (string, error) { return id, nil }
	ch := &mockCHConn{dynamicFail: true}
	old := []kafka.Message{markMsg(0, 100), markMsg(0, 101), markMsg(0, 102)}
	runMarkWorker(store, ch, old, nil, 2*time.Second)
	if ch.persistedRows != 3 {
		t.Fatalf("first flush stored %d rows, want 3", ch.persistedRows)
	}
	id = "rp-NEW" // the log of the new cluster starts again at 0; its messages are as old in offset as the old marks and NOT newer in time here, only the id tells
	fresh := []kafka.Message{markMsg(0, 100), markMsg(0, 101), markMsg(0, 102)}
	r := runMarkWorker(store, ch, fresh, nil, 2*time.Second)
	if ch.persistedRows != 6 || len(r.committed) != 3 {
		t.Fatalf("stored %d rows (want 6), acknowledged %d (want 3): the new cluster's messages were skipped", ch.persistedRows, len(r.committed))
	}
	if _, ok := store.get("rp-NEW", partKey{"raw", 0}); !ok {
		t.Fatal("the new cluster has no mark")
	}
}

// The metadata call fails after it once succeeded: no earlier id is reused, the guard is off for the batch and the rows are stored (marks that would cover them
// are not used).
func TestClusterIDFailureAfterSuccessSwitchesTheGuardOff(t *testing.T) {
	store := newFakeMarks("")
	calls := 0
	store.clusterFn = func() (string, error) {
		calls++
		if calls == 1 {
			return "rp-A", nil
		}
		return "", errors.New("metadata timeout")
	}
	ch := &mockCHConn{dynamicFail: true}
	msgs := []kafka.Message{markMsg(0, 1), markMsg(0, 2)}
	runMarkWorker(store, ch, msgs, nil, 2*time.Second) // marks 2 under rp-A
	r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 4 || len(r.committed) != 2 {
		t.Fatalf("stored %d rows (want 4: guard off, as before), acknowledged %d (want 2)", ch.persistedRows, len(r.committed))
	}
}

// A re-created log under the SAME cluster id that is already longer than the old mark (log end above it): its messages are newer than everything the old log
// handled, so nothing is skipped and the mark is reset.
func TestRecreatedLogLongerThanTheMarkIsNotSkipped(t *testing.T) {
	store := newFakeMarks("rp-A")
	store.setTS("rp-A", partKey{"raw", 0}, 3000, markTime(3000).UnixMilli()) // the old log handled up to offset 3000
	ch := &mockCHConn{dynamicFail: true}
	var msgs []kafka.Message
	for off := int64(0); off < 5; off++ { // offsets 0..4 of the new log, written LATER than anything the old log held
		m := markMsg(0, off)
		m.Time = markTime(3000).Add(time.Hour + time.Duration(off)*time.Millisecond)
		m.HighWaterMark = 10000 // the new log is already past the old mark: the log-end test cannot tell
		msgs = append(msgs, m)
	}
	r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 5 || len(r.committed) != 5 {
		t.Fatalf("stored %d rows (want 5), acknowledged %d (want 5)", ch.persistedRows, len(r.committed))
	}
	v, _ := store.getVal("rp-A", partKey{"raw", 0})
	if v.To != 4 || v.TS != msgs[4].Time.UnixMilli() {
		t.Fatalf("mark = %+v, want it reset to offset 4 at the newest message time", v)
	}
}

// If one message at or below the mark is newer than the mark, the whole partition of the batch is stored (never some skipped and some stored).
func TestOneNewerMessageMakesTheWholePartitionStale(t *testing.T) {
	store := newFakeMarks("rp-A")
	store.set("rp-A", partKey{"raw", 0}, 10)
	ch := &mockCHConn{dynamicFail: true}
	msgs := []kafka.Message{markMsg(0, 8), markMsg(0, 9), markMsg(0, 10)}
	msgs[2].Time = markTime(10).Add(time.Minute)
	runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 3 {
		t.Fatalf("stored %d rows, want 3", ch.persistedRows)
	}
}

// A real redelivery (same offsets, same times) is still skipped, and a partial overlap still stores only the new messages.
func TestRealRedeliveryIsStillSkippedWithTimes(t *testing.T) {
	store := newFakeMarks("rp-A")
	ch := &mockCHConn{dynamicFail: true}
	msgs := []kafka.Message{markMsg(0, 100), markMsg(0, 101), markMsg(0, 102)}
	runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 3 || len(r.committed) != 3 {
		t.Fatalf("stored %d rows (want 3), acknowledged %d (want 3)", ch.persistedRows, len(r.committed))
	}
	more := []kafka.Message{markMsg(0, 101), markMsg(0, 102), markMsg(0, 103), markMsg(0, 104)}
	r = runMarkWorker(store, ch, more, nil, 2*time.Second)
	if ch.persistedRows != 5 || len(r.committed) != 4 {
		t.Fatalf("stored %d rows (want 5: only 103 and 104 are new), acknowledged %d (want 4)", ch.persistedRows, len(r.committed))
	}
}

// A message without a time, or a mark without a time, is never skipped.
func TestZeroTimeIsNeverSkipped(t *testing.T) {
	t.Run("message without time", func(t *testing.T) {
		store := newFakeMarks("rp-A")
		store.set("rp-A", partKey{"raw", 0}, 10)
		ch := &mockCHConn{dynamicFail: true}
		msgs := []kafka.Message{markMsg(0, 9), markMsg(0, 10)}
		for i := range msgs {
			msgs[i].Time = time.Time{}
		}
		runMarkWorker(store, ch, msgs, nil, 2*time.Second)
		if ch.persistedRows != 2 {
			t.Fatalf("stored %d rows, want 2", ch.persistedRows)
		}
	})
	t.Run("mark without time", func(t *testing.T) {
		store := newFakeMarks("rp-A")
		store.setTS("rp-A", partKey{"raw", 0}, 10, 0)
		ch := &mockCHConn{dynamicFail: true}
		runMarkWorker(store, ch, []kafka.Message{markMsg(0, 9), markMsg(0, 10)}, nil, 2*time.Second)
		if ch.persistedRows != 2 {
			t.Fatalf("stored %d rows, want 2", ch.persistedRows)
		}
	})
}

// AWS run of 17 Dec, first patch: worker A fetched a batch and lost the partition; worker B started at the acknowledged offset, stored A's messages and more, and
// wrote its mark. A's batch carries the log end of the moment it was fetched, which is BELOW B's mark. A must skip its batch (it was stored by B), not call the
// mark stale and store it again.
func TestBatchFetchedBeforeTheOtherWorkerStoredPastItIsSkipped(t *testing.T) {
	fastCommitRetries(t)
	store := newFakeMarks("rp-A")
	store.set("rp-A", partKey{"raw", 0}, 4999) // B handled up to 4999
	ch := &mockCHConn{dynamicFail: true}
	msgs := []kafka.Message{markMsg(0, 10), markMsg(0, 11), markMsg(0, 12)}
	for i := range msgs {
		msgs[i].HighWaterMark = 13 // the log end when A fetched them
	}
	r := runMarkWorker(store, ch, msgs, nil, 2*time.Second)
	if ch.persistedRows != 0 || len(r.committed) != 3 {
		t.Fatalf("stored %d, acknowledged %d; want 0 and 3", ch.persistedRows, len(r.committed))
	}
	if v, _ := store.get("rp-A", partKey{"raw", 0}); v != 4999 {
		t.Fatalf("the other worker's mark was moved back: %d, want 4999", v)
	}
}
