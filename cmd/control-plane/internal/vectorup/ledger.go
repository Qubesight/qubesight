// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

// The disk buffer of the Kafka output keeps four counters in the 24-byte file <data_dir>/buffer/v2/<component id>/buffer.db (lib/vector-buffers disk_v2
// ledger, shared memory-mapped, so the file is live while Vector runs): the id the writer will give the next record (u64, little endian, offset 0), the data
// file ids of the writer and the reader (two u16, offsets 8 and 10) and the id of the last record the reader has acknowledged (u64, offset 16). The number of
// events that were written but not yet acknowledged by Kafka is therefore writer_next - reader_last - 1.
//
// This is an internal format of Vector, not an interface. It was read on a real host (2026-12-15, AWS) against known counts, with Vector 0.38.0 and 0.64.0:
// 0, 1,500, 2,200 and 0 events in the buffer decoded as exactly 0, 1,500, 2,200 and 0 (docs/testing/2.0.141/aws-vectorloss/). The decoder is therefore strict: a file
// that is not 24 bytes, or whose numbers are impossible, is "not known" and the check built on it is skipped and said so, never guessed.

// LedgerFile is the path of the ledger inside the Vector container.
const LedgerFile = "/var/lib/vector/buffer/v2/" + SinkComponent + "/buffer.db"

// Ledger is the position of the disk buffer. Known is false when the file could not be read or does not look like a ledger.
type Ledger struct {
	WriterNext uint64
	ReaderLast uint64
	Known      bool
}

// ParseLedger decodes the 24 bytes of buffer.db.
func ParseLedger(b []byte) Ledger {
	if len(b) != 24 {
		return Ledger{}
	}
	l := Ledger{WriterNext: binary.LittleEndian.Uint64(b[0:8]), ReaderLast: binary.LittleEndian.Uint64(b[16:24]), Known: true}
	// next record id is always at least one past the last acknowledged one; a gap of more than 2^40 events is not a buffer (the limit is bytes, 2 GiB by default)
	if l.WriterNext < l.ReaderLast+1 || l.WriterNext-l.ReaderLast-1 > 1<<40 {
		return Ledger{}
	}
	return l
}

// ParseLedgerHex decodes the 24 bytes of buffer.db from `od -An -v -tx1` output (hex byte pairs separated by white space). A node reached over a text-only
// remote (ssh) cannot carry the binary file through its output, so it hexdumps it; anything that is not exactly 24 bytes of hex is "not known", as in ParseLedger.
func ParseLedgerHex(s string) Ledger {
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		return Ledger{}
	}
	return ParseLedger(b)
}

// Pending is the number of events in the buffer that Kafka has not acknowledged.
func (l Ledger) Pending() (uint64, bool) {
	if !l.Known {
		return 0, false
	}
	return l.WriterNext - l.ReaderLast - 1, true
}

// Continues reports whether l can be the same buffer as prev a moment later: ids only ever go up. A new, empty buffer directory starts again at zero, which is
// what "the new Vector did not take over the old buffer" looks like.
func (l Ledger) Continues(prev Ledger) bool {
	return l.Known && prev.Known && l.WriterNext >= prev.WriterNext && l.ReaderLast >= prev.ReaderLast
}

// Found is what a started Vector says about the buffer it took over.
type Found struct {
	Events      int64    // events the new Vector reports to have found in the buffer ("buffered_events=N" of its startup log; Vector 0.64 and later)
	EventsKnown bool     // false: the startup log has no such line (0.38) or it was not in the part of the log that was read
	Ledger      Ledger   // the ledger file as the running Vector has it
	Problems    []string // log lines of the buffer component that name an error (corrupt data, skipped records, failed read)
}

var (
	bufferedEventsRe = regexp.MustCompile(`buffer_id="` + SinkComponent + `"[^\n]*?buffered_events=(\d+)`)
	// ERROR level only: a warning from the buffer component (for example about a record that was cut by a kill) is not a reason to take the new Vector back, the old one
	// would read the same file; it is an error that says the buffer could not be read
	bufferProblemRe = regexp.MustCompile(`\bERROR\b.*vector_buffers`)
)

// ParseBufferLog reads the startup log of a Vector: the number of events it found in the Kafka output buffer, and the ERROR lines of the buffer component. The last "buffered_events" line wins (a container that was restarted by Docker keeps the earlier ones in the same log).
func ParseBufferLog(log string) (events int64, known bool, problems []string) {
	for _, m := range bufferedEventsRe.FindAllStringSubmatch(log, -1) {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			events, known = n, true
		}
	}
	for _, line := range strings.Split(log, "\n") {
		if bufferProblemRe.MatchString(line) && !strings.Contains(line, "buffered_events=") && len(problems) < 3 {
			if len(line) > 300 {
				line = line[:300]
			}
			problems = append(problems, strings.TrimSpace(line))
		}
	}
	return events, known, problems
}

// BufferHandover is implemented by an Executor that can stop the old Vector on its own and read the buffer position of the stopped container, and afterwards
// ask the new Vector what it found. The runner then proves that the new Vector took over the old buffer (the events that were in it are not left behind)
// instead of relying on the format being compatible: the first measurement of this on a real host is the reason (AWS 2026-12-15).
type BufferHandover interface {
	// StopForSwap stops the vector container gracefully (the compose stop grace period) and returns the ledger read from the STOPPED container: nothing can
	// change it any more, so its pending count is exactly what the next Vector has to read. An error means the container could not be stopped. A ledger that
	// cannot be read is Ledger{} (Known false), not an error: the swap goes on and the check is reported as not made.
	StopForSwap(ctx context.Context) (Ledger, error)
	// BufferFound reads what the running (new) Vector found: its startup log and the ledger file as it is now.
	BufferFound(ctx context.Context) (Found, error)
}

// CheckHandover decides whether the new Vector took over the buffer the old one left. before is the ledger of the stopped old container. It returns a
// problem text (empty = fine) and whether the comparison could be made at all.
func CheckHandover(before Ledger, f Found) (problem string, checked bool) {
	if len(f.Problems) > 0 {
		return "the new Vector reported a problem with the disk buffer: " + f.Problems[0], true
	}
	pend, ok := before.Pending()
	if !ok {
		return "", false
	}
	if f.Ledger.Known && !f.Ledger.Continues(before) {
		return "the new Vector works on another buffer than the one the old Vector left (record ids went back: " +
			strconv.FormatUint(before.WriterNext, 10) + "/" + strconv.FormatUint(before.ReaderLast, 10) + " before, " +
			strconv.FormatUint(f.Ledger.WriterNext, 10) + "/" + strconv.FormatUint(f.Ledger.ReaderLast, 10) + " now)", true
	}
	if f.EventsKnown {
		// at-least-once: more than the old ledger said is fine (events Kafka had not acknowledged are read again; the worker keys rows by a unique id), fewer is not
		if f.Events < int64(pend) {
			return "the old Vector left " + strconv.FormatUint(pend, 10) + " events in the disk buffer and the new Vector found only " + strconv.FormatInt(f.Events, 10), true
		}
		return "", true
	}
	return "", f.Ledger.Known
}
