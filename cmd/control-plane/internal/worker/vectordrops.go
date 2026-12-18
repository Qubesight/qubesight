// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Events that Vector dropped and could NOT write to Kafka = log loss (2.0.102). Vector's own metrics (vector.yaml: qs_internal_metrics -> qs_metrics_out,
// :9598 on the container network) are read at every policy refresh (30 s); the increase in events unintentionally dropped by a sink or its buffer
// is added to pipeline_drop_counts as kind = "vector_loss", rule = component ID (e.g. redpanda_out). The Pipeline -> Flow screen shows this separately as
// "loss", and the health_component alarm (Platform component, critical) opens if there was loss in the last 24 hours.
//
// In a lossless configuration (disk buffer + indefinite Kafka retry) this counter must stay zero; if it rises a persistent Kafka error (e.g. message
// size, permission) has rejected the event. The counter resets when Vector restarts: if a drop is seen the whole of the new value counts as an increase.

// DropKindVectorLoss: events Vector could not write to Kafka and dropped (pipeline_drop_counts.kind).
const DropKindVectorLoss = "vector_loss"

type vectorDropState struct {
	mu      sync.Mutex
	seen    bool
	uptime  float64
	last    map[string]float64
	lastErr string
}

var vecDrops = vectorDropState{last: map[string]float64{}}

// vectorMetricsURL: VECTOR_METRICS_URL; if absent 9598 on the host of VECTOR_SYSLOG_ADDR (the Vector on the same container network).
func vectorMetricsURL() string {
	if u := strings.TrimSpace(os.Getenv("VECTOR_METRICS_URL")); u != "" {
		return u
	}
	host := "vector"
	if a := strings.TrimSpace(os.Getenv("VECTOR_SYSLOG_ADDR")); a != "" {
		if h, _, err := net.SplitHostPort(a); err == nil && h != "" {
			host = h
		}
	}
	return "http://" + net.JoinHostPort(host, "9598") + "/metrics"
}

// vectorLossSample is the counters of unintentionally dropped events in the metrics text (component ID -> total) and Vector's uptime.
type vectorLossSample struct {
	Uptime float64
	Lost   map[string]float64
}

// parseVectorLoss reads the Prometheus text format. Counted: of the component_discarded_events_total and buffer_discarded_events_total lines, those with
// intentional="false" (or an unlabelled buffer line) that belong to an output (component_kind="sink"). What transforms drop deliberately
// (filter, ignore rule; intentional="true") is not loss and is not counted.
func parseVectorLoss(r io.Reader) (vectorLossSample, error) {
	out := vectorLossSample{Lost: map[string]float64{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, labels, value, ok := splitPromLine(line)
		if !ok {
			continue
		}
		switch name {
		case "vector_uptime_seconds":
			out.Uptime = value
		case "vector_component_discarded_events_total", "vector_buffer_discarded_events_total":
			if labels["component_kind"] != "sink" {
				continue
			}
			if in, has := labels["intentional"]; has && in != "false" {
				continue
			}
			id := labels["component_id"]
			if id == "" {
				id = "?"
			}
			out.Lost[id] += value
		}
	}
	return out, sc.Err()
}

// splitPromLine: `ad{a="b",c="d"} 12 1700000000000` -> ad, etiketler, 12.
func splitPromLine(line string) (string, map[string]string, float64, bool) {
	labels := map[string]string{}
	name := line
	rest := ""
	if i := strings.IndexByte(line, '{'); i >= 0 {
		j := strings.LastIndexByte(line, '}')
		if j < i {
			return "", nil, 0, false
		}
		name = line[:i]
		for _, kv := range splitLabels(line[i+1 : j]) {
			if k, v, ok := strings.Cut(kv, "="); ok {
				labels[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
			}
		}
		rest = strings.TrimSpace(line[j+1:])
	} else {
		f := strings.Fields(line)
		if len(f) < 2 {
			return "", nil, 0, false
		}
		name, rest = f[0], strings.Join(f[1:], " ")
	}
	f := strings.Fields(rest)
	if len(f) == 0 {
		return "", nil, 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return "", nil, 0, false
	}
	return name, labels, v, true
}

// splitLabels separates the labels without splitting at commas inside quotes.
func splitLabels(s string) []string {
	var out []string
	var b strings.Builder
	inQ, esc := false, false
	for _, r := range s {
		switch {
		case esc:
			esc = false
		case r == '\\':
			esc = true
		case r == '"':
			inQ = !inQ
		case r == ',' && !inQ:
			out = append(out, b.String())
			b.Reset()
			continue
		}
		b.WriteRune(r)
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

// vectorLossDelta computes the new losses relative to the previous reading. If Vector has just started at the first reading (uptime < 5 min) the whole of the current value
// is counted; if it has been running for a long time it is taken as the baseline (the previous worker has already counted those losses). If the uptime or a counter
// goes backwards Vector has restarted: the whole of the new value is the increase.
func (st *vectorDropState) delta(s vectorLossSample) map[string]float64 {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := map[string]float64{}
	restarted := st.seen && s.Uptime > 0 && s.Uptime+1 < st.uptime
	first := !st.seen
	for id, v := range s.Lost {
		prev, had := st.last[id]
		switch {
		case first:
			if s.Uptime > 0 && s.Uptime < 300 && v > 0 {
				out[id] = v
			}
		case restarted || (had && v < prev):
			if v > 0 {
				out[id] = v
			}
		case !had:
			if v > 0 {
				out[id] = v
			}
		case v > prev:
			out[id] = v - prev
		}
	}
	if restarted {
		st.last = map[string]float64{}
	}
	for id, v := range s.Lost {
		st.last[id] = v
	}
	st.uptime = s.Uptime
	st.seen = true
	return out
}

var vectorMetricsClient = &http.Client{Timeout: 4 * time.Second}

// scrapeVectorLoss reads the local Vector's metrics and adds the new losses to the counter. If the metrics cannot be read (old configuration: no qs_metrics_out,
// Vector down) only the first error and a changed error are logged; the event stream is not affected.
func scrapeVectorLoss(ctx context.Context) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, vectorMetricsURL(), nil)
	if err != nil {
		return
	}
	resp, err := vectorMetricsClient.Do(req)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("HTTP %d", resp.StatusCode)
		resp.Body.Close()
	}
	if err != nil {
		vecDrops.mu.Lock()
		msg := err.Error()
		changed := msg != vecDrops.lastErr
		vecDrops.lastErr = msg
		vecDrops.mu.Unlock()
		if changed {
			log.Printf("[vector-loss] could not read the Vector metrics (%s): %v", vectorMetricsURL(), err)
		}
		return
	}
	defer resp.Body.Close()
	s, err := parseVectorLoss(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		log.Printf("[vector-loss] could not read the metrics text: %v", err)
		return
	}
	vecDrops.mu.Lock()
	vecDrops.lastErr = ""
	vecDrops.mu.Unlock()
	for id, n := range vecDrops.delta(s) {
		if c := int64(n); c > 0 {
			log.Printf("[vector-loss] WARNING: Vector dropped %d events without being able to write them to Kafka (component %s): log loss", c, id)
			countDrop(DropKindVectorLoss, id, c)
		}
	}
}
