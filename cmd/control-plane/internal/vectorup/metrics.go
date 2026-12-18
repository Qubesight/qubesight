// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import (
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/caughtup"
)

// SinkComponent is the Kafka output whose disk buffer holds the events not yet written to Kafka (pipeline/vector/vector.yaml).
const SinkComponent = "redpanda_out"

// Depth is the number of events waiting in the disk buffer of a component, read from the Prometheus text of Vector's exporter (:9598/metrics).
type Depth struct {
	Found  bool    // at least one buffer series of the component was present
	Events float64 // events in all buffer stages of the component
	Metric string  // the metric name that was read
	// Counters: the cumulative counters of the buffer (events received by it, events it sent on), read for the rate of the intake. CountersFound is false when
	// the exporter did not publish them (the rule then uses its floor and cannot tell a stuck buffer from a slow one).
	CountersFound  bool
	Received, Sent float64
}

// Reading turns the depth into a reading of the shared caught-up rule (internal/caughtup).
func (d Depth) Reading(at time.Time) caughtup.Reading {
	r := caughtup.Reading{At: at, Backlog: int64(d.Events + 0.5), In: -1, Out: -1}
	if d.CountersFound {
		r.In, r.Out = int64(d.Received), int64(d.Sent)
	}
	return r
}

// bufferEventMetrics: Vector 0.38 exports vector_buffer_events; 0.53 added vector_buffer_size_events and 0.58 removed the old name (vendor upgrade guides).
// Both are read, the newer name first, so the same parser serves the node before and after the swap.
var bufferEventMetrics = []string{"vector_buffer_size_events", "vector_buffer_events"}

// BufferDepth reads the event depth of a component's buffer from the metrics text.
func BufferDepth(metrics, component string) Depth {
	for _, name := range bufferEventMetrics {
		d := Depth{Metric: name}
		for _, line := range strings.Split(metrics, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, name) {
				continue
			}
			rest := line[len(name):]
			if !strings.HasPrefix(rest, "{") && !strings.HasPrefix(rest, " ") {
				continue // another metric with this prefix (vector_buffer_events_total ...)
			}
			labels := ""
			if strings.HasPrefix(rest, "{") {
				end := strings.Index(rest, "}")
				if end < 0 {
					continue
				}
				labels, rest = rest[1:end], rest[end+1:]
			}
			if !labelHas(labels, "component_id", component) {
				continue
			}
			f := strings.Fields(rest)
			if len(f) == 0 {
				continue
			}
			v, err := strconv.ParseFloat(f[0], 64)
			if err != nil || v < 0 {
				continue
			}
			d.Found = true
			d.Events += v
		}
		if d.Found {
			d.Received, d.Sent, d.CountersFound = bufferCounters(metrics, component)
			return d
		}
	}
	// A buffer that never held an event has no depth series yet: Vector 0.38 exports vector_buffer_events only after the first change (found on a fresh 2.0.140 install
	// that had received nothing: only vector_buffer_max_byte_size of redpanda_out was there, and the update refused with "buffer depth unreadable"). The buffer itself is
	// reported by its size limit; an idle buffer is empty, and a disk buffer survives the restart in any case.
	for _, name := range bufferExistsMetrics {
		for _, line := range strings.Split(metrics, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, name+"{") {
				continue
			}
			end := strings.Index(line, "}")
			if end > 0 && labelHas(line[len(name)+1:end], "component_id", component) {
				return Depth{Found: true, Metric: name}
			}
		}
	}
	return Depth{}
}

// bufferExistsMetrics: series that exist as soon as the buffer is built, before it has held anything.
var bufferExistsMetrics = []string{"vector_buffer_max_byte_size", "vector_buffer_max_size_bytes", "vector_buffer_max_event_size", "vector_buffer_max_size_events"}

// bufferCounters reads vector_buffer_received_events_total and vector_buffer_sent_events_total of the component (both present in 0.38 and in 0.64; stages summed).
func bufferCounters(metrics, component string) (received, sent float64, ok bool) {
	recv, okR := metricSum(metrics, "vector_buffer_received_events_total", component)
	snt, okS := metricSum(metrics, "vector_buffer_sent_events_total", component)
	return recv, snt, okR && okS
}

func metricSum(metrics, name, component string) (float64, bool) {
	var sum float64
	found := false
	for _, line := range strings.Split(metrics, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, name) {
			continue
		}
		rest := line[len(name):]
		if !strings.HasPrefix(rest, "{") && !strings.HasPrefix(rest, " ") {
			continue
		}
		labels := ""
		if strings.HasPrefix(rest, "{") {
			end := strings.Index(rest, "}")
			if end < 0 {
				continue
			}
			labels, rest = rest[1:end], rest[end+1:]
		}
		if !labelHas(labels, "component_id", component) {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(f[0], 64)
		if err != nil || v < 0 {
			continue
		}
		found = true
		sum += v
	}
	return sum, found
}

func labelHas(labels, key, want string) bool {
	return strings.Contains(","+labels+",", ","+key+`="`+want+`",`)
}

// BuildVersion reads the version Vector reports of itself (vector_build_info{version="0.38.0",...}).
func BuildVersion(metrics string) (Version, bool) {
	for _, line := range strings.Split(metrics, "\n") {
		if !strings.HasPrefix(line, "vector_build_info{") {
			continue
		}
		// the label is "version", not "rust_version": a plain substring search matched rust_version="1.77" first (real Vector 0.38 line:
		// ...,rust_version="1.77",version="0.38.0"), so the screen showed Vector as 1.77.0 and a verify step would have passed on any Vector
		i := strings.Index(line, `,version="`)
		if i < 0 {
			i = strings.Index(line, `{version="`)
		}
		if i < 0 {
			continue
		}
		rest := line[i+len(`,version="`):]
		if j := strings.IndexByte(rest, '"'); j >= 0 {
			return ParseVersion(rest[:j])
		}
	}
	return Version{}, false
}
