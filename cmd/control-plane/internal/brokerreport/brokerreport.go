// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package brokerreport keeps the Redpanda cluster property enable_metrics_reporter false on an existing installation (2.0.141).
//
// Every Redpanda broker ships with the property set to true: the broker that leads the controller group then sends a usage report once a day to
// metrics_reporter_url (default https://m.rp.vectorized.io/v2): cluster id, topic and partition counts, broker versions, core counts, uptime, disk sizes,
// and the boolean and enum cluster settings (Redpanda 26.x also the host name, domain name and FQDNs of the broker). Installations made before 2.0.141 never
// turned it off; new installations do it in kafka-auth.sh. Sources: docs/plans/REDPANDA_UPGRADE_2_0_141.md, section "Usage report".
//
// The property is cluster-wide and takes effect without a restart ("Requires restart: No"), so one successful write through any broker is enough.
// The write goes through the admin API of a broker: rpk inside the broker container sends GET /v1/cluster_config?include_defaults=true and
// PUT /v1/cluster_config with {"upsert":{"enable_metrics_reporter":"false"},"remove":[]} (rpk of v23.2.29 and v26.2.2, src/go/rpk), using the superuser
// credentials and TLS settings the container already carries. The control plane and the worker hold only the read-only Kafka user and cannot make this call
// once the admin API asks for credentials, so the callers run rpk in the broker container: the update service through Docker, and the control plane of a
// wizard-built cluster through the cluster's SSH identity. This package holds what both share: the decision, the state and the log-once rule. Nothing but this
// one property is ever read or written.
package brokerreport

import (
	"context"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Property is the only cluster property this package touches.
const Property = "enable_metrics_reporter"

// States published to the operator (broker_usage_report.state in the update service's /v1/state).
const (
	StateUnknown     = "unknown"     // not checked yet
	StateOff         = "off"         // the property is false: the broker sends no usage report
	StateAbsent      = "absent"      // this broker version has no such property (nothing to send, nothing to change)
	StateUnreachable = "unreachable" // no healthy broker container, or rpk did not answer; retried
	StateError       = "error"       // an unexpected answer, or the write did not take; retried, see detail
)

// Waits between rounds.
const (
	Every    = 24 * time.Hour // after a round that reached a decision
	Retry    = 5 * time.Minute
	RetryErr = time.Hour // a reply that is not understood or a write that did not take
)

// ReadArgv and SetArgv are the fixed commands run inside the broker container.
var (
	ReadArgv = []string{"rpk", "cluster", "config", "get", Property}
	SetArgv  = []string{"rpk", "cluster", "config", "set", Property, "false"}
)

// Runner runs argv inside the broker container and returns its stdout; a failed command returns an error that carries its stderr.
type Runner func(ctx context.Context, argv ...string) (string, error)

// Outcome is the result of one round.
type Outcome struct {
	State   string
	Detail  string // short reason for unreachable / error
	Changed bool   // this round switched the property from true to false
	Next    time.Duration
}

// Ensure reads the property and, only when it is true, sets it to false and reads it back.
func Ensure(ctx context.Context, run Runner) Outcome {
	cur, st, detail := read(ctx, run)
	switch st {
	case StateAbsent:
		return Outcome{State: st, Next: Every}
	case StateUnreachable:
		return Outcome{State: st, Detail: detail, Next: Retry}
	case StateError:
		return Outcome{State: st, Detail: detail, Next: RetryErr}
	}
	if cur == "false" {
		return Outcome{State: StateOff, Next: Every}
	}
	if _, err := run(ctx, SetArgv...); err != nil {
		return Outcome{State: StateError, Detail: "writing " + Property + " failed: " + firstLine(err.Error()), Next: RetryErr}
	}
	after, st, detail := read(ctx, run)
	if st != "" {
		return Outcome{State: StateError, Detail: "read back after writing failed: " + detail, Next: RetryErr}
	}
	if after != "false" {
		return Outcome{State: StateError, Detail: Property + " is still " + after + " after writing it", Next: RetryErr}
	}
	return Outcome{State: StateOff, Changed: true, Next: Every}
}

// read runs `rpk cluster config get` and returns the value ("true" / "false"), or a non-empty state when no decision can be made.
func read(ctx context.Context, run Runner) (val, state, detail string) {
	out, err := run(ctx, ReadArgv...)
	if err != nil {
		msg := firstLine(err.Error())
		low := strings.ToLower(msg)
		// Redpanda without the property (rpk: "property ... not found" / "unknown property"): nothing to send, nothing to change.
		if strings.Contains(low, "not found") || strings.Contains(low, "unknown property") {
			return "", StateAbsent, ""
		}
		return "", StateUnreachable, msg
	}
	v := strings.TrimSpace(out)
	if v != "true" && v != "false" {
		return "", StateError, "unexpected answer of rpk: " + clip(firstLine(v), 80)
	}
	return v, "", ""
}

// View is what is published.
type View struct {
	State     string `json:"state"`
	Changed   bool   `json:"changed,omitempty"`    // this installation switched it off (it was on)
	ChangedAt string `json:"changed_at,omitempty"` // RFC 3339, UTC
	CheckedAt string `json:"checked_at,omitempty"` // RFC 3339, UTC
	Detail    string `json:"detail,omitempty"`     // short, redacted reason for unreachable / error
}

// Tracker holds the published state and applies the log-once rule: a state is logged on entering it, not every round.
type Tracker struct {
	Logf func(format string, args ...any) // default log.Printf
	// Prefix starts every log line, e.g. "[updater] redpanda:" .
	Prefix string

	mu       sync.Mutex
	view     View
	lastNote string
}

// View returns a copy of the current state (State "unknown" before the first round).
func (t *Tracker) View() View {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.view.State == "" {
		return View{State: StateUnknown}
	}
	return t.view
}

// Record publishes the outcome of a round and logs one English line when the state changed, or when this round switched the property off.
func (t *Tracker) Record(o Outcome, now time.Time) {
	t.mu.Lock()
	prev := t.view
	v := View{State: o.State, Detail: clip(redact(o.Detail), 200), CheckedAt: now.UTC().Format(time.RFC3339)}
	if o.Changed {
		v.Changed, v.ChangedAt = true, v.CheckedAt
	} else if prev.Changed {
		v.Changed, v.ChangedAt = true, prev.ChangedAt
	}
	t.view = v
	note := o.State
	if o.State == StateUnreachable || o.State == StateError {
		note = o.State + ":" + o.Detail
	}
	logIt := note != t.lastNote
	if o.State == StateOff && !o.Changed {
		logIt = false // already off: nothing happened, nothing to say
	}
	if o.Changed {
		logIt = true
	}
	t.lastNote = note
	logf, prefix := t.Logf, t.Prefix
	t.mu.Unlock()
	if !logIt {
		return
	}
	if logf == nil {
		logf = log.Printf
	}
	switch {
	case o.Changed:
		logf("%s cluster property %s was true (a daily usage report to Redpanda Data); set it to false", prefix, Property)
	case o.State == StateAbsent:
		logf("%s this broker version has no cluster property %s; nothing to switch off", prefix, Property)
	default:
		logf("%s could not make sure %s is false (%s): %s; will retry", prefix, Property, o.State, v.Detail)
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

var secretRe = regexp.MustCompile(`(?i)(password|passwd|secret|token|RPK_PASS|authorization)(["']?\s*[:=]\s*)\S+`)

func redact(s string) string { return secretRe.ReplaceAllString(s, "${1}${2}[redacted]") }
