// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The four ledgers below are the real bytes of buffer.db read from the running Vector 0.38.0 on the AWS host (2026-12-15) with a known number of events in the
// buffer: nothing, 1,500, 2,200 sent while Kafka was paused, and after Kafka was back and the buffer drained.
var (
	ledgerIdle    = []byte{0x87, 0xde, 2, 0, 0, 0, 0, 0, 2, 0, 2, 0, 0, 0, 0, 0, 0x86, 0xde, 2, 0, 0, 0, 0, 0}
	ledger1500    = []byte{0x63, 0xe4, 2, 0, 0, 0, 0, 0, 2, 0, 2, 0, 0, 0, 0, 0, 0x86, 0xde, 2, 0, 0, 0, 0, 0}
	ledger2200    = []byte{0x1f, 0xe7, 2, 0, 0, 0, 0, 0, 2, 0, 2, 0, 0, 0, 0, 0, 0x86, 0xde, 2, 0, 0, 0, 0, 0}
	ledgerDrained = []byte{0x1f, 0xe7, 2, 0, 0, 0, 0, 0, 2, 0, 2, 0, 0, 0, 0, 0, 0x1e, 0xe7, 2, 0, 0, 0, 0, 0}
)

func TestParseLedgerDecodesTheRealBytesToTheKnownCounts(t *testing.T) {
	for _, c := range []struct {
		name string
		b    []byte
		want uint64
	}{{"idle", ledgerIdle, 0}, {"1500 events", ledger1500, 1500}, {"2200 events", ledger2200, 2200}, {"drained", ledgerDrained, 0}} {
		l := ParseLedger(c.b)
		if n, ok := l.Pending(); !ok || n != c.want {
			t.Errorf("%s: pending %d known=%v, want %d", c.name, n, ok, c.want)
		}
	}
}

func TestParseLedgerRefusesWhatIsNotALedger(t *testing.T) {
	bad := append([]byte(nil), ledger1500...)
	copy(bad[16:], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f}) // last acknowledged id far above the next record id
	for name, b := range map[string][]byte{"empty": nil, "short": ledger1500[:20], "long": append(append([]byte(nil), ledger1500...), 0), "impossible": bad} {
		if l := ParseLedger(b); l.Known {
			t.Errorf("%s must not decode: %+v", name, l)
		}
	}
	if _, ok := (Ledger{}).Pending(); ok {
		t.Error("an unknown ledger has no pending count")
	}
}

func TestLedgerContinues(t *testing.T) {
	old := ParseLedger(ledger1500)
	if !ParseLedger(ledger2200).Continues(old) || !ParseLedger(ledger1500).Continues(old) {
		t.Error("the same buffer a moment later continues")
	}
	if (Ledger{WriterNext: 0, ReaderLast: 0, Known: true}).Continues(old) {
		t.Error("a buffer that starts again at zero is not the old buffer")
	}
	if (Ledger{}).Continues(old) || old.Continues(Ledger{}) {
		t.Error("an unknown ledger continues nothing")
	}
}

func TestParseBufferLog(t *testing.T) {
	log := strings.Join([]string{
		`2026-12-15T18:29:34.000000Z  INFO vector::app: Loading configs. paths=["/etc/vector/vector.yaml"]`,
		`2026-12-15T18:29:40.620849Z  INFO sink{component_kind="sink" component_id=redpanda_out component_type=kafka}: vector_buffers::variants::disk_v2: buffer_id="redpanda_out" buffer_dir="/var/lib/vector/buffer/v2/redpanda_out" buffered_events=3000 buffered_bytes=582000 pointer=1 max_size=2147483648`,
		`2026-12-15T18:29:40.700000Z  WARN librdkafka: librdkafka: CONFWARN [thrd:app]: Configuration property queue.buffering.max.messages is a producer property`,
	}, "\n")
	n, known, problems := ParseBufferLog(log)
	if !known || n != 3000 || len(problems) != 0 {
		t.Fatalf("found %d known=%v problems=%v", n, known, problems)
	}
	if _, known, _ := ParseBufferLog(`INFO vector::app: Vector has started. version="0.38.0"`); known {
		t.Error("Vector 0.38 prints no such line: not known")
	}
	warn := log + "\n" + `2026-12-15T18:29:40.900000Z  WARN sink{component_id=redpanda_out}: vector_buffers::variants::disk_v2::reader: Last written record was incomplete and was skipped`
	if _, _, p := ParseBufferLog(warn); len(p) != 0 {
		t.Fatalf("a warning is not a problem that takes the new Vector back: %v", p)
	}
	bad := log + "\n" + `2026-12-15T18:29:41.000000Z ERROR sink{component_id=redpanda_out}: vector_buffers::variants::disk_v2::reader: Error while reading a record: checksum mismatch`
	if _, _, p := ParseBufferLog(bad); len(p) != 1 || !strings.Contains(p[0], "checksum") {
		t.Fatalf("a buffer error line must be reported: %v", p)
	}
}

func TestCheckHandover(t *testing.T) {
	before := ParseLedger(ledger1500) // 1,500 pending
	cases := []struct {
		name        string
		f           Found
		wantProblem string
		wantChecked bool
	}{
		{"found exactly what was left", Found{Events: 1500, EventsKnown: true, Ledger: ParseLedger(ledger2200)}, "", true},
		{"found more (events Kafka had not acknowledged are read again)", Found{Events: 1507, EventsKnown: true}, "", true},
		{"found fewer", Found{Events: 1200, EventsKnown: true}, "found only 1200", true},
		{"found nothing", Found{Events: 0, EventsKnown: true}, "left 1500 events", true},
		{"ids went back: a new empty buffer", Found{Ledger: Ledger{WriterNext: 12, ReaderLast: 11, Known: true}}, "another buffer", true},
		{"the new Vector logged a buffer error", Found{Problems: []string{"ERROR vector_buffers: checksum"}}, "reported a problem", true},
		{"0.38 style: no count in the log, ledger continues", Found{Ledger: ParseLedger(ledger2200)}, "", true},
		{"nothing readable", Found{}, "", false},
	}
	for _, c := range cases {
		p, checked := CheckHandover(before, c.f)
		if (c.wantProblem == "") != (p == "") || !strings.Contains(p, c.wantProblem) || checked != c.wantChecked {
			t.Errorf("%s: problem %q checked=%v, want %q checked=%v", c.name, p, checked, c.wantProblem, c.wantChecked)
		}
	}
	if p, checked := CheckHandover(Ledger{}, Found{Events: 0, EventsKnown: true}); p != "" || checked {
		t.Errorf("an old ledger that could not be read makes no comparison: %q %v", p, checked)
	}
}

// ---- the runner with a node that can read the buffer of its stopped Vector ----

type handoverNode struct {
	*fakeNode
	before  Ledger
	found   Found
	stopErr error
	foundEr error
}

func (h *handoverNode) StopForSwap(context.Context) (Ledger, error) {
	h.log = append(h.log, "stop")
	return h.before, h.stopErr
}
func (h *handoverNode) BufferFound(context.Context) (Found, error) {
	h.log = append(h.log, "found")
	return h.found, h.foundEr
}

func newHandover() *handoverNode {
	return &handoverNode{fakeNode: newFake("n1"), before: ParseLedger(ledger1500), found: Found{Events: 1500, EventsKnown: true, Ledger: ParseLedger(ledger2200)}}
}

func TestRunNodeStopsTheOldVectorFirstAndProvesTheBufferWasTakenOver(t *testing.T) {
	h := newHandover()
	res := runner().RunNode(context.Background(), h)
	if res.Outcome != OutcomeUpgraded || !res.BufferChecked || res.BufferBefore != 1500 || res.BufferFound != 1500 {
		t.Fatalf("%+v", res)
	}
	if got := strings.Join(h.log, ","); got != "write,stop,recreate,found" {
		t.Fatalf("the old Vector must be stopped (and its buffer read) before the new one starts, and the new one asked afterwards: %s", got)
	}
}

func TestRunNodeRollsBackWhenTheNewVectorFindsFewerEventsThanTheOldOneLeft(t *testing.T) {
	h := newHandover()
	h.found = Found{Events: 40, EventsKnown: true, Ledger: ParseLedger(ledger2200)}
	res := runner().RunNode(context.Background(), h)
	if res.Outcome != OutcomeRolledBack || res.Err == nil || !strings.Contains(res.Err.Error(), "found only 40") {
		t.Fatalf("%+v", res)
	}
	if got := strings.Join(h.log, ","); got != "write,stop,recreate,found,restore,recreate" {
		t.Fatalf("the old definition must come back and start again on the same buffer: %s", got)
	}
	if h.compose != oldCompose {
		t.Fatal("the compose file must be the old one again, byte for byte")
	}
}

func TestRunNodeRollsBackWhenTheNewVectorStartedAnotherBuffer(t *testing.T) {
	h := newHandover()
	h.found = Found{Ledger: Ledger{WriterNext: 3, ReaderLast: 2, Known: true}}
	if res := runner().RunNode(context.Background(), h); res.Outcome != OutcomeRolledBack || !strings.Contains(res.Err.Error(), "another buffer") {
		t.Fatalf("%+v", res)
	}
}

func TestRunNodeReportsAnUnreadableLedgerAsNotCheckedAndGoesOn(t *testing.T) {
	h := newHandover()
	h.before, h.found = Ledger{}, Found{}
	res := runner().RunNode(context.Background(), h)
	if res.Outcome != OutcomeUpgraded || res.BufferChecked || res.BufferBefore != -1 {
		t.Fatalf("an unreadable ledger must not fail the swap and must not be reported as checked: %+v", res)
	}
}

func TestRunNodeRollsBackWhenTheOldVectorCannotBeStopped(t *testing.T) {
	h := newHandover()
	h.stopErr = errors.New("docker stop: timeout")
	res := runner().RunNode(context.Background(), h)
	if res.Outcome != OutcomeRolledBack {
		t.Fatalf("%+v", res)
	}
	if got := strings.Join(h.log, ","); got != "write,stop,restore,recreate" {
		t.Fatalf("a failed stop must not start the new definition: %s", got)
	}
}

func TestRunNodeWithoutHandoverKeepsTheOldSequence(t *testing.T) {
	f := newFake("n1")
	res := runner().RunNode(context.Background(), f)
	if res.Outcome != OutcomeUpgraded || res.BufferChecked || res.BufferBefore != -1 || res.BufferFound != -1 {
		t.Fatalf("%+v", res)
	}
	if got := strings.Join(f.log, ","); got != "write,recreate" {
		t.Fatal(got)
	}
}

func TestParseLedgerHexDecodesAnOdDumpAndRefusesAnythingElse(t *testing.T) {
	// `od -An -v -tx1 buffer.db` of the 1,500-event ledger (two lines of hex pairs, a leading space)
	l := ParseLedgerHex(" 63 e4 02 00 00 00 00 00 02 00 02 00 00 00 00 00\n 86 de 02 00 00 00 00 00\n")
	if n, ok := l.Pending(); !ok || n != 1500 {
		t.Fatalf("pending = %d, %v", n, ok)
	}
	for _, bad := range []string{"", "\n", "63 e4 02", "zz 00", strings.Repeat("00 ", 25)} {
		if ParseLedgerHex(bad).Known {
			t.Errorf("%q must be not known", bad)
		}
	}
}
