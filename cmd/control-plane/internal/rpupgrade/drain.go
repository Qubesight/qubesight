// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package rpupgrade

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Sample is one reading of the worker's consumer group.
type Sample struct {
	At    time.Time
	Group Group
}

// DrainRule says when the pipeline counts as drained.
type DrainRule struct {
	// Expect: every topic partition the worker consumes (from rpk topic list). Each must be seen in every sample.
	Expect []TopicInfo
	// Ignore: topics that have no committed offset because nothing was ever written (verified separately by the executor); never ignored silently.
	Ignore map[string]bool
	// Samples: how many consecutive samples must agree; Span: the first and last of them must be at least this far apart (longer than the worker's
	// flush interval is not needed: the proof is "lag 0 and the log end did not move", not "time passed").
	Samples int
	Span    time.Duration
	// GrowthRuns: when the log end of the expected partitions has grown in this many consecutive readings, the drain stops with ErrStillWriting instead of waiting for a lag
	// that cannot reach 0 (a sender still reaches a broker after intake was closed). 0 turns the check off. The quiet gate before the drain already proved silence for a
	// while, so growth that goes on over several readings is a writer, not an event that was in flight.
	GrowthRuns int
}

// DefaultDrainRule: three agreeing samples at least 20 s apart; growth over four readings in a row (44 s at the default poll) is a sender that still writes.
func DefaultDrainRule(expect []TopicInfo) DrainRule {
	return DrainRule{Expect: expect, Samples: 3, Span: 20 * time.Second, GrowthRuns: 4}
}

// ErrStillWriting: after intake was closed the log end of the topics kept growing, so a sender still writes to a broker (a path the closed door does not cover, e.g. a broker
// that advertises its node address instead of the virtual IP, or a sender on a broker node). It is a failure before the commit point: nothing was lost, the job rolls back.
var ErrStillWriting = errors.New("senders are still writing")

// StillWritingError carries what was seen.
type StillWritingError struct {
	Runs  int    // consecutive readings in which the log end grew
	From  int64  // total log end of the expected partitions at the first of them
	To    int64  // and at the last
	Where string // a partition that grew
}

func (e *StillWritingError) Error() string {
	return fmt.Sprintf("senders are still writing after intake was closed: the log end of %s kept growing over %d readings in a row (%d -> %d events in total), so the drain can never finish; a sender reaches a broker without passing the closed door", e.Where, e.Runs, e.From, e.To)
}

func (e *StillWritingError) Is(target error) bool { return target == ErrStillWriting }

// stillWriting looks at the tail of the samples: the total log end of the expected partitions grew in each of the last rule.GrowthRuns intervals.
func stillWriting(samples []Sample, rule DrainRule) error {
	if rule.GrowthRuns <= 0 || len(samples) < rule.GrowthRuns+1 {
		return nil
	}
	skip := func(t string) bool { return rule.Ignore[t] }
	expected := map[string]bool{}
	for _, t := range rule.Expect {
		if !skip(t.Name) {
			expected[t.Name] = true
		}
	}
	total := func(s Sample) (int64, string, bool) {
		var sum int64
		where := ""
		for _, r := range s.Group.Rows {
			if expected[r.Topic] && r.LogEnd >= 0 {
				sum += r.LogEnd
				if where == "" {
					where = fmt.Sprintf("%s/%d", r.Topic, r.Partition)
				}
			}
		}
		return sum, where, len(s.Group.Rows) > 0
	}
	win := samples[len(samples)-rule.GrowthRuns-1:]
	first, where, ok := total(win[0])
	if !ok {
		return nil
	}
	prev := first
	for _, s := range win[1:] {
		cur, _, ok := total(s)
		if !ok || cur <= prev {
			return nil
		}
		prev = cur
	}
	// name a partition that moved between the first and last reading
	end := map[string]int64{}
	for _, r := range win[0].Group.Rows {
		end[fmt.Sprintf("%s/%d", r.Topic, r.Partition)] = r.LogEnd
	}
	for _, r := range win[len(win)-1].Group.Rows {
		k := fmt.Sprintf("%s/%d", r.Topic, r.Partition)
		if expected[r.Topic] && r.LogEnd > end[k] {
			where = k
			break
		}
	}
	return &StillWritingError{Runs: rule.GrowthRuns, From: first, To: prev, Where: where}
}

// Drained is the no-loss proof of the replace path. It holds when, over the last Samples samples spanning at least Span: for every expected partition
// the group has a committed offset, committed == log end offset, lag 0, and the log end offset is the same in every sample (no producer wrote
// meanwhile). Anything unreadable, missing or moving is "not yet": the reason says what.
func Drained(samples []Sample, rule DrainRule) (bool, string) {
	if rule.Samples < 2 {
		rule.Samples = 2
	}
	if len(samples) < rule.Samples {
		return false, fmt.Sprintf("need %d samples, have %d", rule.Samples, len(samples))
	}
	win := samples[len(samples)-rule.Samples:]
	if span := win[len(win)-1].At.Sub(win[0].At); span < rule.Span {
		return false, fmt.Sprintf("samples span %s, need %s", span.Round(time.Second), rule.Span)
	}
	type key struct {
		topic string
		part  int
	}
	var want []key
	for _, t := range rule.Expect {
		if rule.Ignore[t.Name] {
			continue
		}
		for p := 0; p < t.Partitions; p++ {
			want = append(want, key{t.Name, p})
		}
	}
	if len(want) == 0 {
		return false, "no partitions to prove"
	}
	var moving, missing, behind []string
	var firstEnd map[key]int64
	for i, s := range win {
		if s.Group.State != "Stable" && s.Group.State != "Empty" {
			return false, "group state " + s.Group.State
		}
		have := map[key]GroupPartition{}
		for _, r := range s.Group.Rows {
			have[key{r.Topic, r.Partition}] = r
		}
		if i == 0 {
			firstEnd = map[key]int64{}
		}
		for _, k := range want {
			r, ok := have[k]
			// a partition nothing was ever written to (log end 0) has nothing to lose and the group never committed on it: rpk prints its row as
			// "0 0 0 -" (lag "-"), which read as no commit / lag -1 and kept the drain waiting its full 30 minutes on every install that has no Filebeat
			// traffic (found on AWS: the filebeat-db-logs topic of a syslog-only install)
			if ok && r.LogEnd == 0 && r.CurrentOffset <= 0 && r.Lag <= 0 {
				if i == 0 {
					firstEnd[k] = 0
				} else if firstEnd[k] != 0 {
					moving = append(moving, fmt.Sprintf("%s/%d", k.topic, k.part))
				}
				continue
			}
			if !ok || r.CurrentOffset < 0 || r.LogEnd < 0 {
				missing = append(missing, fmt.Sprintf("%s/%d", k.topic, k.part))
				continue
			}
			if r.Lag != 0 || r.CurrentOffset != r.LogEnd {
				behind = append(behind, fmt.Sprintf("%s/%d lag %d", k.topic, k.part, r.LogEnd-r.CurrentOffset))
			}
			if i == 0 {
				firstEnd[k] = r.LogEnd
			} else if firstEnd[k] != r.LogEnd {
				moving = append(moving, fmt.Sprintf("%s/%d", k.topic, k.part))
			}
		}
	}
	switch {
	case len(missing) > 0:
		return false, "no committed offset: " + uniqJoin(missing)
	case len(behind) > 0:
		return false, "behind: " + uniqJoin(behind)
	case len(moving) > 0:
		return false, "log end moving: " + uniqJoin(moving)
	}
	return true, ""
}

func uniqJoin(xs []string) string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	if len(out) > 6 {
		out = append(out[:6], fmt.Sprintf("… (%d more)", len(out)-6))
	}
	return strings.Join(out, ", ")
}
