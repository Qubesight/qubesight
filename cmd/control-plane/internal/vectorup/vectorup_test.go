// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/caughtup"
)

const oldCompose = `services:
  redpanda:
    image: rp:1
  vector:
    restart: unless-stopped
    image: timberio/vector:0.38.0-alpine
    container_name: ${COMPOSE_PROJECT_NAME:-qubesight}_vector
    command: ["--config", "/etc/vector/vector.yaml", "--watch-config"]
    environment:
      # Kafka authentication
      - QS_KAFKA_SASL_ENABLED=${KAFKA_SASL_ENABLED:-false}
      - QS_VECTOR_BUFFER_BYTES=${VECTOR_BUFFER_BYTES:-2147483648}
    volumes:
      - ./pipeline/vector:/etc/vector:ro

  control-plane:
    image: qubesight/control-plane:1
`

func TestTargetMatchesTheLock(t *testing.T) {
	b, err := os.ReadFile("../../../../deploy/images.lock")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, "\t")
		if len(f) >= 6 && f[0] == TargetImage {
			found = true
			if f[5] != TargetVersion {
				t.Errorf("lock version %q, package %q", f[5], TargetVersion)
			}
		}
	}
	if !found {
		t.Fatalf("deploy/images.lock has no row %s", TargetImage)
	}
	if v, ok := ImageVersion(TargetImage); !ok || v != Target() {
		t.Errorf("TargetImage tag %v does not carry TargetVersion", v)
	}
}

func TestVersions(t *testing.T) {
	for in, want := range map[string]Version{"0.38.0": {0, 38, 0}, "v0.64.1": {0, 64, 1}, "0.38": {0, 38, 0}, "0.64.0-alpine": {0, 64, 0},
		"vector 0.38.0 (x86_64-unknown-linux-musl 57e2c6a 2024-01-01)": {0, 38, 0}} {
		if v, ok := ParseVersion(in); !ok || v != want {
			t.Errorf("ParseVersion(%q) = %v %v, want %v", in, v, ok, want)
		}
	}
	for _, bad := range []string{"", "latest", "x86_64", "1", "0.38.0.1"} {
		if _, ok := ParseVersion(bad); ok {
			t.Errorf("ParseVersion(%q) must fail", bad)
		}
	}
	if v, ok := ImageVersion("registry.example:5000/mirror/vector:0.38.0-alpine"); !ok || v.Minor != 38 {
		t.Errorf("registry with a port: %v %v", v, ok)
	}
	if _, ok := ImageVersion("timberio/vector@sha256:abc"); ok {
		t.Error("a digest has no version")
	}
	if ImageRepository("localhost/timberio/vector:0.38.0-alpine") != Repository {
		t.Error("a Podman-loaded image (localhost/ prefix) is the same repository")
	}
	if ImageRepository("docker.io/timberio/vector:0.38.0-alpine") != Repository || ImageRepository("timberio/vector@sha256:ab") != Repository {
		t.Error("repository")
	}
	if (Version{0, 56, 9}).NeedsInterpolationSwitch() || !(Version{0, 57, 0}).NeedsInterpolationSwitch() || !(Version{0, 64, 0}).NeedsInterpolationSwitch() {
		t.Error("interpolation switch boundary is 0.57")
	}
}

const metrics38 = `# HELP vector_buffer_events buffer_events
vector_buffer_events{component_id="redpanda_out",component_kind="sink",component_type="kafka",stage="0"} 1200
vector_buffer_events{component_id="other",stage="0"} 7
vector_buffer_events_total{component_id="redpanda_out"} 99
vector_build_info{version="0.38.0",arch="x86_64"} 1
`

const metrics64 = `vector_buffer_size_events{buffer_id="redpanda_out",component_id="redpanda_out",component_kind="sink",stage="0"} 0
vector_buffer_size_bytes{component_id="redpanda_out",stage="0"} 0
vector_build_info{version="0.64.0",arch="x86_64"} 1
`

// Real Vector 0.38 line set of an idle node that never received an event: the buffer exists (size limit) but has no depth series yet.
func TestBufferDepthOfAnIdleBufferIsZero(t *testing.T) {
	idle := `vector_buffer_max_byte_size{buffer_type="disk",component_id="redpanda_out",component_kind="sink",stage="0"} 5.36870912e+09
vector_buffer_send_duration_seconds_count{component_id="redpanda_out",stage="0"} 0
vector_buffer_max_byte_size{component_id="other_sink",stage="0"} 100
vector_build_info{version="0.38.0",arch="x86_64"} 1
`
	if d := BufferDepth(idle, SinkComponent); !d.Found || d.Events != 0 {
		t.Errorf("idle buffer: %+v", d)
	}
	if d := BufferDepth("vector_buffer_max_byte_size{component_id=\"other_sink\"} 1\n", SinkComponent); d.Found {
		t.Errorf("another component's buffer must not count: %+v", d)
	}
	if d := BufferDepth("vector_build_info{version=\"0.38.0\"} 1\n", SinkComponent); d.Found {
		t.Errorf("no buffer series at all must stay unreadable: %+v", d)
	}
}

func TestBufferDepthReadsBothMetricNames(t *testing.T) {
	if d := BufferDepth(metrics38, SinkComponent); !d.Found || d.Events != 1200 || d.Metric != "vector_buffer_events" {
		t.Errorf("0.38: %+v", d)
	}
	if d := BufferDepth(metrics64, SinkComponent); !d.Found || d.Events != 0 || d.Metric != "vector_buffer_size_events" {
		t.Errorf("0.64: %+v", d)
	}
	if d := BufferDepth("# nothing\nvector_buffer_events_total{component_id=\"redpanda_out\"} 5\n", SinkComponent); d.Found {
		t.Errorf("a counter with the same prefix must not be read as the depth: %+v", d)
	}
	two := `vector_buffer_events{component_id="redpanda_out",stage="0"} 3
vector_buffer_events{component_id="redpanda_out",stage="1"} 4
`
	if d := BufferDepth(two, SinkComponent); d.Events != 7 {
		t.Errorf("stages are summed: %+v", d)
	}
	if v, ok := BuildVersion(metrics38); !ok || v.Minor != 38 {
		t.Errorf("build info %v", v)
	}
}

func TestPatchComposeChangesOnlyImageAndEnvironment(t *testing.T) {
	st, err := InspectCompose(oldCompose)
	if err != nil || st.Image != "timberio/vector:0.38.0-alpine" || st.HasSwitch || !st.VersionOK || st.Done() {
		t.Fatalf("inspect: %+v %v", st, err)
	}
	out, changed, err := PatchCompose(oldCompose, TargetImage)
	if err != nil || !changed {
		t.Fatalf("patch: %v %v", changed, err)
	}
	was, now := strings.Split(oldCompose, "\n"), strings.Split(out, "\n")
	if len(now) != len(was)+2 {
		t.Fatalf("expected image replaced and two lines (comment + switch) added, got %d -> %d lines", len(was), len(now))
	}
	if !strings.Contains(out, "    image: "+TargetImage+"\n") || !strings.Contains(out, "      - "+SwitchVar+"=true\n") {
		t.Fatalf("patched compose:\n%s", out)
	}
	// every other line is untouched, in order
	var rest []string
	for _, l := range now {
		if l == "    image: "+TargetImage || strings.Contains(l, SwitchVar) || strings.Contains(l, "Vector 0.57 and later") {
			continue
		}
		rest = append(rest, l)
	}
	var wasRest []string
	for _, l := range was {
		if l != "    image: timberio/vector:0.38.0-alpine" {
			wasRest = append(wasRest, l)
		}
	}
	if !reflect.DeepEqual(rest, wasRest) {
		t.Fatalf("other lines changed:\n%v\n%v", rest, wasRest)
	}
	// idempotent
	again, changed, err := PatchCompose(out, TargetImage)
	if err != nil || changed || again != out {
		t.Fatalf("second patch changed something: %v %v", changed, err)
	}
	if st2, _ := InspectCompose(out); !st2.Done() {
		t.Errorf("patched compose is not Done: %+v", st2)
	}
	// CRLF files keep their line endings
	crlf := strings.ReplaceAll(oldCompose, "\n", "\r\n")
	if o, _, err := PatchCompose(crlf, TargetImage); err != nil || strings.Contains(strings.ReplaceAll(o, "\r\n", ""), "\n") {
		t.Errorf("CRLF: %v", err)
	}
}

func TestPatchComposeRefusesWhatItDoesNotUnderstand(t *testing.T) {
	cases := map[string]struct {
		in  string
		err error
	}{
		"no vector":     {"services:\n  redpanda:\n    image: x:1\n", ErrNoVectorService},
		"two vectors":   {oldCompose + "  vector:\n    image: timberio/vector:0.38.0-alpine\n", ErrManyVector},
		"own image":     {strings.Replace(oldCompose, "timberio/vector:0.38.0-alpine", "registry.example/own/vec:1", 1), ErrForeignImage},
		"variable":      {strings.Replace(oldCompose, "timberio/vector:0.38.0-alpine", "${VECTOR_IMAGE}", 1), ErrVariableImage},
		"digest":        {strings.Replace(oldCompose, "timberio/vector:0.38.0-alpine", "timberio/vector@sha256:abc", 1), ErrVariableImage},
		"no env":        {strings.Replace(oldCompose, "    environment:\n", "", 1), ErrNoEnvironment},
		"mixed env":     {strings.Replace(oldCompose, "      - QS_KAFKA_SASL_ENABLED=", "      QS_KAFKA_SASL_ENABLED: ", 1), ErrEnvironmentStyle}, // a pure mapping is understood (the cluster wizard writes one)
		"no image line": {strings.Replace(oldCompose, "    image: timberio/vector:0.38.0-alpine\n", "", 1), ErrNoImageLine},
	}
	for name, c := range cases {
		_, _, err := PatchCompose(c.in, TargetImage)
		if !errors.Is(err, c.err) && !(name == "no env" && errors.Is(err, ErrNoEnvironment)) {
			t.Errorf("%s: err = %v, want %v", name, err, c.err)
		}
	}
	// a service named vector_x or a comment line mentioning vector: does not count
	if _, err := InspectCompose("services:\n  vector_x:\n    image: timberio/vector:0.38.0-alpine\n"); !errors.Is(err, ErrNoVectorService) {
		t.Errorf("vector_x: %v", err)
	}
}

func TestDecideDrain(t *testing.T) {
	p := DrainPolicy{MaxWait: 10 * time.Minute, StallAfter: 2 * time.Minute}
	ok := func(events float64) Depth { return Depth{Found: true, Events: events} }
	cases := []struct {
		name string
		f    DrainFacts
		want DrainVerdict
		code string
	}{
		{"empty buffer", DrainFacts{Depth: ok(0), KafkaReachable: true}, DrainReady, ""},
		{"empty buffer, Kafka down: nothing to drain", DrainFacts{Depth: ok(0)}, DrainReady, ""},
		{"live traffic: 1-2 events in flight, one reading only: the rate is not measured yet", DrainFacts{Depth: ok(2), KafkaReachable: true, Waited: 5 * time.Second}, DrainWait, ""},
		{"live traffic: 1-2 events in flight count as empty once the rate is measured", DrainFacts{Depth: ok(2), KafkaReachable: true, Waited: 10 * time.Second,
			Window: window(rdg(0, 2, 100, 98), rdg(5, 2, 600, 598), rdg(10, 2, 1100, 1098))}, DrainReady, ""},
		{"floor edge at a low rate", DrainFacts{Depth: ok(100), KafkaReachable: true, Window: window(rdg(0, 100, 0, 0), rdg(5, 100, 50, 50), rdg(10, 100, 100, 100))}, DrainReady, ""},
		{"just above the floor at a low rate still waits", DrainFacts{Depth: ok(101), KafkaReachable: true, Waited: time.Minute, SinceProgress: 5 * time.Second,
			Window: window(rdg(0, 101, 0, 0), rdg(5, 101, 50, 50), rdg(10, 101, 100, 100))}, DrainWait, ""},
		{"draining", DrainFacts{Depth: ok(500), KafkaReachable: true, Waited: time.Minute, SinceProgress: 5 * time.Second}, DrainWait, ""},
		{"kafka down with events", DrainFacts{Depth: ok(500)}, DrainRefuse, DrainKafkaDown},
		{"too long", DrainFacts{Depth: ok(500), KafkaReachable: true, Waited: 10 * time.Minute}, DrainRefuse, DrainNotEmpty},
		{"stalled", DrainFacts{Depth: ok(500), KafkaReachable: true, Waited: 3 * time.Minute, SinceProgress: 2 * time.Minute}, DrainRefuse, DrainStalled},
		{"metrics unreadable", DrainFacts{DepthErr: errors.New("refused"), KafkaReachable: true}, DrainRefuse, DrainDepthUnreadable},
		{"no buffer series", DrainFacts{KafkaReachable: true}, DrainRefuse, DrainDepthUnreadable},
	}
	for _, c := range cases {
		if v, code := DecideDrain(c.f, p); v != c.want || code != c.code {
			t.Errorf("%s: %s/%s, want %s/%s", c.name, v, code, c.want, c.code)
		}
	}
	if v, _ := DecideDrain(DrainFacts{}, DrainPolicy{AcceptUnread: true}); v != DrainReady {
		t.Error("the administrator's explicit acceptance lets an unreadable depth pass")
	}
}

// rdg builds a reading of the buffer at second sec (a fake clock): events waiting, buffer received/sent counters.
func rdg(sec int, backlog, in, out int64) caughtup.Reading {
	return caughtup.Reading{At: time.Unix(0, 0).Add(time.Duration(sec) * time.Second), Backlog: backlog, In: in, Out: out}
}

func window(rs ...caughtup.Reading) []caughtup.Reading { return rs }

// The drain is relative to the measured intake (2.0.141, cluster test follow-up): the fixed "100 events" of the first version is a fifth of a second at 500 events/s
// and would refuse a node at 50,000 events/s although its buffer holds a second or two of data, and it accepted minutes of backlog at 1 event/s.
func TestDrainAllowanceFollowsTheIntakeRate(t *testing.T) {
	p := DrainPolicy{MaxWait: 10 * time.Minute, StallAfter: 2 * time.Minute}
	at := func(backlog int64, in0, per int64) DrainFacts {
		w := window(rdg(0, backlog, in0, in0-backlog), rdg(5, backlog, in0+5*per, in0+5*per-backlog), rdg(10, backlog, in0+10*per, in0+10*per-backlog))
		return DrainFacts{Depth: Depth{Found: true, Events: float64(backlog)}, KafkaReachable: true, Waited: 10 * time.Second, SinceProgress: 5 * time.Second, Window: w}
	}
	cases := []struct {
		name string
		f    DrainFacts
		want DrainVerdict
	}{
		{"50,000 events/s with a second and a half of data in the buffer is ready", at(75_000, 1_000_000, 50_000), DrainReady},
		{"50,000 events/s with 5 s of data waits", at(250_000, 1_000_000, 50_000), DrainWait},
		{"2 events/s with 5,000 events waiting (40 minutes of the feed) waits; the fixed rule passed 100 and refused nothing above it by rate", at(5_000, 1_000_000, 2), DrainWait},
		{"2 events/s with 90 events waiting (under the floor) is ready", at(90, 1_000_000, 2), DrainReady},
		{"a stuck buffer: events waiting, nothing sent, nothing arrived", DrainFacts{Depth: Depth{Found: true, Events: 60}, KafkaReachable: true, Waited: 10 * time.Second, SinceProgress: 10 * time.Second,
			Window: window(rdg(0, 60, 500, 440), rdg(5, 60, 500, 440), rdg(10, 60, 500, 440))}, DrainWait},
	}
	for _, c := range cases {
		if v, code := DecideDrain(c.f, p); v != c.want {
			t.Errorf("%s: %s/%s, want %s", c.name, v, code, c.want)
		}
	}
	// and a stuck buffer is finally refused as stalled, not left waiting for ever
	stuck := DrainFacts{Depth: Depth{Found: true, Events: 60}, KafkaReachable: true, Waited: 3 * time.Minute, SinceProgress: 2 * time.Minute,
		Window: window(rdg(0, 60, 500, 440), rdg(5, 60, 500, 440), rdg(10, 60, 500, 440))}
	if v, code := DecideDrain(stuck, p); v != DrainRefuse || code != DrainStalled {
		t.Errorf("stuck buffer: %s/%s", v, code)
	}
}

func TestBufferDepthReadsTheCounters(t *testing.T) {
	m := `vector_buffer_size_events{component_id="redpanda_out",stage="0"} 12
vector_buffer_received_events_total{component_id="redpanda_out",stage="0"} 5000
vector_buffer_sent_events_total{component_id="redpanda_out",stage="0"} 4988
vector_buffer_received_events_total{component_id="other",stage="0"} 9
`
	d := BufferDepth(m, SinkComponent)
	if !d.Found || d.Events != 12 || !d.CountersFound || d.Received != 5000 || d.Sent != 4988 {
		t.Fatalf("depth: %+v", d)
	}
	if r := d.Reading(time.Unix(7, 0)); r.Backlog != 12 || r.In != 5000 || r.Out != 4988 {
		t.Errorf("reading: %+v", r)
	}
	// without the counters the reading says "unknown", not zero
	d = BufferDepth(`vector_buffer_events{component_id="redpanda_out"} 3`+"\n", SinkComponent)
	if r := d.Reading(time.Unix(7, 0)); !d.Found || d.CountersFound || r.In >= 0 || r.Out >= 0 {
		t.Errorf("no counters: %+v %+v", d, r)
	}
}

func TestPlanClusterOrdersNonHoldersFirstAndHolderLast(t *testing.T) {
	cur := ComposeState{Image: TargetImage, Version: Target(), VersionOK: true, HasSwitch: true}
	old := ComposeState{Image: "timberio/vector:0.38.0-alpine", Version: Version{0, 38, 0}, VersionOK: true}
	mk := func(name string, holder bool, c ComposeState) NodeFacts {
		return NodeFacts{Name: name, Reachable: true, Compose: c, ImagePresent: true, ConfigOK: true, Holder: holder, Fit: true}
	}
	p := PlanCluster([]NodeFacts{mk("c", false, old), mk("a", true, old), mk("b", false, old), mk("d", false, cur)}, true, false)
	if !p.OK || !reflect.DeepEqual(p.Order, []string{"b", "c", "a"}) || !reflect.DeepEqual(p.Done, []string{"d"}) || !p.Gap {
		t.Fatalf("plan: %+v", p)
	}
	// no holder, two holders, a node that cannot take the address, an unreachable node: all block, nothing is changed
	for name, nodes := range map[string][]NodeFacts{
		"no holder":   {mk("a", false, old), mk("b", false, old)},
		"two":         {mk("a", true, old), mk("b", true, old)},
		"not fit":     {mk("a", true, old), func() NodeFacts { n := mk("b", false, old); n.Fit = false; return n }()},
		"unreachable": {mk("a", true, old), func() NodeFacts { n := mk("b", false, old); n.Reachable = false; return n }()},
	} {
		if p := PlanCluster(nodes, true, false); p.OK {
			t.Errorf("%s: must block: %+v", name, p)
		}
	}
	// a cloud cluster (no virtual IP): by name, no holder logic
	if p := PlanCluster([]NodeFacts{mk("b", false, old), mk("a", false, old)}, false, false); !p.OK || !reflect.DeepEqual(p.Order, []string{"a", "b"}) || p.Gap {
		t.Errorf("no VIP: %+v", p)
	}
	// a lone node needs the confirmation of the short gap
	one := []NodeFacts{mk("only", false, old)}
	if p := PlanCluster(one, true, false); p.OK || p.Blocks[0].Code != BlockConfirmGap || !p.Single {
		t.Errorf("single without confirmation: %+v", p)
	}
	if p := PlanCluster(one, true, true); !p.OK {
		t.Errorf("single with confirmation: %+v", p)
	}
}

func TestPlanNode(t *testing.T) {
	old := ComposeState{Image: "timberio/vector:0.38.0-alpine", Version: Version{0, 38, 0}, VersionOK: true}
	if p := PlanNode(NodeFacts{Name: "n", Reachable: true, Compose: old, ImageSource: true, ConfigOK: true}); !p.Needed || !p.DeliverImage || len(p.Blocks) != 0 {
		t.Errorf("deliver: %+v", p)
	}
	if p := PlanNode(NodeFacts{Name: "n", Reachable: true, Compose: old}); len(p.Blocks) != 1 || p.Blocks[0].Code != BlockNoImage {
		t.Errorf("no image: %+v", p)
	}
	if p := PlanNode(NodeFacts{Name: "n", Reachable: true, Compose: old, ImagePresent: true, ConfigOut: "E103"}); len(p.Blocks) != 1 || p.Blocks[0].Code != BlockConfigInvalid {
		t.Errorf("config: %+v", p)
	}
	newer := ComposeState{Image: "timberio/vector:0.70.0-alpine", Version: Version{0, 70, 0}, VersionOK: true, HasSwitch: true}
	if p := PlanNode(NodeFacts{Name: "n", Reachable: true, Compose: newer}); len(p.Blocks) != 0 || p.Needed {
		t.Errorf("a newer version than the target is not Done()? %+v", p)
	}
}

// ---- runner with a fake node ----

type fakeNode struct {
	name       string
	compose    string
	backup     string
	images     map[string]bool
	valid      bool
	depths     []float64 // depth per poll; the last value repeats
	polls      int
	kafka      bool
	recreateOK []bool // per call; the last repeats
	recreates  int
	healthOK   bool // health of the NEW compose (after the swap); the old Vector is always healthy
	fit        bool
	log        []string
	running    Version
	delivered  int
}

func (f *fakeNode) Name() string                                { return f.name }
func (f *fakeNode) ReadCompose(context.Context) (string, error) { return f.compose, nil }
func (f *fakeNode) WriteCompose(_ context.Context, c string) error {
	f.backup, f.compose = f.compose, c
	f.log = append(f.log, "write")
	return nil
}
func (f *fakeNode) RestoreCompose(context.Context) error {
	f.compose = f.backup
	f.log = append(f.log, "restore")
	return nil
}
func (f *fakeNode) HasImage(_ context.Context, ref string) (bool, error) { return f.images[ref], nil }
func (f *fakeNode) DeliverImage(_ context.Context, ref string) error {
	f.images[ref] = true
	f.delivered++
	return nil
}
func (f *fakeNode) ValidateConfig(context.Context, string) (bool, string, error) {
	if f.valid {
		return true, "", nil
	}
	return false, "error[E103]: unhandled fallible assignment", nil
}
func (f *fakeNode) BufferDepth(context.Context) (Depth, error) {
	i := f.polls
	if i >= len(f.depths) {
		i = len(f.depths) - 1
	}
	f.polls++
	return Depth{Found: true, Events: f.depths[i]}, nil
}
func (f *fakeNode) KafkaReachable(context.Context) (bool, error) { return f.kafka, nil }
func (f *fakeNode) Recreate(context.Context) error {
	i := f.recreates
	if i >= len(f.recreateOK) {
		i = len(f.recreateOK) - 1
	}
	f.recreates++
	f.log = append(f.log, "recreate")
	if !f.recreateOK[i] {
		return errors.New("compose up failed")
	}
	st, _ := InspectCompose(f.compose)
	f.running = st.Version
	return nil
}
func (f *fakeNode) Health(context.Context) (Health, error) {
	st, _ := InspectCompose(f.compose)
	isNew := !st.Version.Less(Target())
	if isNew && !f.healthOK {
		return Health{RunningOK: true, Running: f.running}, nil // started but not listening
	}
	return Health{RunningOK: true, Running: f.running, PortOpen: true, ConfigLoaded: true}, nil
}
func (f *fakeNode) Fit(context.Context) (bool, error) { return f.fit, nil }
func (f *fakeNode) Logf(format string, a ...any)      {}

func newFake(name string) *fakeNode {
	return &fakeNode{name: name, compose: oldCompose, images: map[string]bool{TargetImage: true}, valid: true, depths: []float64{0}, kafka: true,
		recreateOK: []bool{true}, healthOK: true, fit: true, running: Version{0, 38, 0}}
}

func runner() Runner {
	return Runner{Sleep: func(context.Context, time.Duration) error { return nil }, VerifyWait: 6 * time.Second, FitWait: 10 * time.Second,
		Drain: DrainPolicy{MaxWait: time.Minute, Poll: 5 * time.Second, StallAfter: 20 * time.Second}}
}

func TestRunNodeHappyPathWaitsForTheBufferThenSwaps(t *testing.T) {
	f := newFake("n1")
	f.depths = []float64{900, 400, 0}
	res := runner().RunNode(context.Background(), f)
	if res.Outcome != OutcomeUpgraded || res.Err != nil {
		t.Fatalf("%+v", res)
	}
	if f.polls != 3 {
		t.Errorf("polls = %d, want 3 (drain until empty)", f.polls)
	}
	if !reflect.DeepEqual(f.log, []string{"write", "recreate"}) {
		t.Errorf("log %v: the compose is written only after the buffer is empty", f.log)
	}
	if st, _ := InspectCompose(f.compose); !st.Done() {
		t.Errorf("compose after the run: %+v", st)
	}
}

func TestRunNodeRefusesWithoutTouchingTheNode(t *testing.T) {
	cases := map[string]struct {
		mut  func(f *fakeNode)
		code string
	}{
		"invalid config": {func(f *fakeNode) { f.valid = false }, BlockConfigInvalid},
		"kafka down":     {func(f *fakeNode) { f.depths = []float64{500}; f.kafka = false }, DrainKafkaDown},
		"buffer never empty": {func(f *fakeNode) {
			f.depths = []float64{500, 490, 480, 470, 460, 450, 440, 430, 420, 410, 400, 390, 380, 370}
		}, DrainNotEmpty},
		"stalled": {func(f *fakeNode) { f.depths = []float64{500} }, DrainStalled},
		"custom compose": {func(f *fakeNode) {
			f.compose = strings.Replace(oldCompose, "timberio/vector:0.38.0-alpine", "own/vec:1", 1)
		}, BlockCompose},
	}
	for name, c := range cases {
		f := newFake("n1")
		c.mut(f)
		before := f.compose
		res := runner().RunNode(context.Background(), f)
		if res.Outcome != OutcomeRefused || res.Block == nil || res.Block.Code != c.code {
			t.Errorf("%s: %+v", name, res)
		}
		if f.compose != before || f.recreates != 0 || len(f.log) != 0 {
			t.Errorf("%s: the node was touched: %v", name, f.log)
		}
	}
}

func TestRunNodeDeliversAMissingImageAndRefusesWhenItCannot(t *testing.T) {
	f := newFake("n1")
	f.images = map[string]bool{}
	if res := runner().RunNode(context.Background(), f); res.Outcome != OutcomeUpgraded || f.delivered != 1 {
		t.Errorf("%+v delivered=%d", res, f.delivered)
	}
}

func TestRunNodeRollsBackWhenTheNewVectorIsNotHealthy(t *testing.T) {
	f := newFake("n1")
	f.healthOK = false
	before := f.compose
	res := runner().RunNode(context.Background(), f)
	if res.Outcome != OutcomeRolledBack || res.Err == nil {
		t.Fatalf("%+v", res)
	}
	if f.compose != before || !reflect.DeepEqual(f.log, []string{"write", "recreate", "restore", "recreate"}) {
		t.Errorf("rollback: %v, compose restored=%v", f.log, f.compose == before)
	}
	// the rollback itself fails: the outcome says an administrator is needed
	g := newFake("n2")
	g.recreateOK = []bool{false, false}
	if res := runner().RunNode(context.Background(), g); res.Outcome != OutcomeFailed {
		t.Errorf("rollback failure: %+v", res)
	}
}

func TestRunNodeUnchangedWhenAlreadyOnTarget(t *testing.T) {
	f := newFake("n1")
	patched, _, _ := PatchCompose(oldCompose, TargetImage)
	f.compose = patched
	f.running = Target()
	if res := runner().RunNode(context.Background(), f); res.Outcome != OutcomeUnchanged || len(f.log) != 0 {
		t.Errorf("%+v %v", res, f.log)
	}
	// edited file, container never recreated: swap
	g := newFake("n2")
	g.compose = patched
	if res := runner().RunNode(context.Background(), g); res.Outcome != OutcomeUpgraded || g.recreates != 1 {
		t.Errorf("stale container: %+v", res)
	}
}

func TestRunClusterStopsAtTheFirstFailureAndNeverHasTwoNodesDown(t *testing.T) {
	old := ComposeState{Image: "timberio/vector:0.38.0-alpine", Version: Version{0, 38, 0}, VersionOK: true}
	a, b, c := newFake("a"), newFake("b"), newFake("c")
	facts := func() []NodeFacts {
		var out []NodeFacts
		for _, n := range []*fakeNode{a, b, c} {
			out = append(out, NodeFacts{Name: n.name, Reachable: true, Compose: old, ImagePresent: true, ConfigOK: true, Holder: n.name == "a", Fit: true})
		}
		return out
	}
	plan := PlanCluster(facts(), true, false)
	if !reflect.DeepEqual(plan.Order, []string{"b", "c", "a"}) {
		t.Fatalf("order %v", plan.Order)
	}
	// b succeeds, c fails its verification and is rolled back: a (the holder) is never touched
	c.healthOK = false
	res := runner().RunCluster(context.Background(), plan, map[string]Executor{"a": a, "b": b, "c": c})
	if len(res) != 2 || res[0].Outcome != OutcomeUpgraded || res[1].Outcome != OutcomeRolledBack {
		t.Fatalf("%+v", res)
	}
	if a.recreates != 0 || a.compose != oldCompose {
		t.Error("the holder must not be touched after a failure")
	}
	// a node that does not become fit after its upgrade stops the run before the next node
	a2, b2 := newFake("a"), newFake("b")
	b2.fit = false
	plan = PlanCluster([]NodeFacts{
		{Name: "a", Reachable: true, Compose: old, ImagePresent: true, ConfigOK: true, Holder: true, Fit: true},
		{Name: "b", Reachable: true, Compose: old, ImagePresent: true, ConfigOK: true, Fit: true}}, true, false)
	res = runner().RunCluster(context.Background(), plan, map[string]Executor{"a": a2, "b": b2})
	if len(res) != 2 || res[1].Block == nil || res[1].Block.Code != BlockPeerUpgraded || a2.recreates != 0 {
		t.Fatalf("%+v", res)
	}
	// a blocked plan runs nothing
	if r := runner().RunCluster(context.Background(), ClusterPlan{OK: false, Order: []string{"a"}}, map[string]Executor{"a": a2}); len(r) != 0 {
		t.Error("a blocked plan must run nothing")
	}
}

// The cluster wizard renders the environment of the vector service as a mapping ("KEY: value"), the single-server install file as a list.
const mapStyleCompose = `services:
  vector:
    image: timberio/vector:0.38.0-alpine
    restart: unless-stopped
    command: ["--config", "/etc/vector/vector.yaml", "--watch-config"]
    environment:
      QS_KAFKA_BOOTSTRAP: "192.0.2.1:9092,192.0.2.2:9092"
      QS_KAFKA_TLS_ENABLED: "true"
    env_file: [./vector.env]
    ports:
      - "0.0.0.0:5140:5140"
  control-plane:
    image: qubesight/control-plane:1
`

func TestMapStyleEnvironmentIsUnderstoodAndPatchedInTheSameStyle(t *testing.T) {
	st, err := InspectCompose(mapStyleCompose)
	if err != nil || st.Version != (Version{0, 38, 0}) || st.HasSwitch {
		t.Fatalf("%+v %v", st, err)
	}
	out, changed, err := PatchCompose(mapStyleCompose, TargetImage)
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if !strings.Contains(out, "      "+SwitchVar+": \"true\"\n") || strings.Contains(out, "- "+SwitchVar) {
		t.Errorf("the switch must be written as a mapping entry:\n%s", out)
	}
	if st, err := InspectCompose(out); err != nil || !st.Done() {
		t.Errorf("patched file not done: %+v %v", st, err)
	}
	if !strings.Contains(out, "control-plane:\n    image: qubesight/control-plane:1") || !strings.Contains(out, `QS_KAFKA_BOOTSTRAP: "192.0.2.1:9092,192.0.2.2:9092"`) {
		t.Error("only the vector service may change")
	}
	env, err := ComposeEnv(out, func(string) (string, bool) { return "", false })
	if err != nil || env["QS_KAFKA_BOOTSTRAP"] != "192.0.2.1:9092,192.0.2.2:9092" || env[SwitchVar] != "true" {
		t.Errorf("%v %v", env, err)
	}
	// a mix of both styles is not understood
	mixed := strings.Replace(mapStyleCompose, "      QS_KAFKA_TLS_ENABLED: \"true\"\n", "      - QS_KAFKA_TLS_ENABLED=true\n", 1)
	if _, err := InspectCompose(mixed); err == nil {
		t.Error("mixed styles must be refused")
	}
}

func TestRunClusterWithCallsBackPerNodeAndStopsWhenItFails(t *testing.T) {
	old := ComposeState{Image: "timberio/vector:0.38.0-alpine", Version: Version{0, 38, 0}, VersionOK: true}
	a, b := newFake("a"), newFake("b")
	plan := PlanCluster([]NodeFacts{
		{Name: "a", Reachable: true, Compose: old, ImagePresent: true, ConfigOK: true, Holder: true, Fit: true},
		{Name: "b", Reachable: true, Compose: old, ImagePresent: true, ConfigOK: true, Fit: true}}, true, false)
	var seen []string
	res := runner().RunClusterWith(context.Background(), plan, map[string]Executor{"a": a, "b": b}, func(_ context.Context, r NodeResult) error {
		seen = append(seen, r.Node)
		return nil
	})
	if len(res) != 2 || !reflect.DeepEqual(seen, []string{"b", "a"}) {
		t.Fatalf("%+v %v", res, seen)
	}
	a2, b2 := newFake("a"), newFake("b")
	res = runner().RunClusterWith(context.Background(), plan, map[string]Executor{"a": a2, "b": b2}, func(context.Context, NodeResult) error { return errors.New("record failed") })
	if len(res) != 1 || res[0].Outcome != OutcomeFailed || a2.recreates != 0 {
		t.Fatalf("a failing record must stop before the holder: %+v", res)
	}
}

// the real line of Vector 0.38 carries rust_version before version; reading the first `version="` gave 1.77.0
func TestBuildVersionIgnoresRustVersion(t *testing.T) {
	real := `vector_build_info{arch="x86_64",debug="false",host="db83b65f4ea9",qs_cfg="e932bb8575c7d031",revision="ea0ec6f 2024-05-07",rust_version="1.77",version="0.38.0"} 1 1797320538279`
	if v, ok := BuildVersion(real); !ok || v != (Version{0, 38, 0}) {
		t.Errorf("real line: %v %v", v, ok)
	}
	if v, ok := BuildVersion(metrics38); !ok || v != (Version{0, 38, 0}) {
		t.Errorf("metrics38: %v %v", v, ok)
	}
	if v, ok := BuildVersion(metrics64); !ok || v != Target() {
		t.Errorf("metrics64: %v %v", v, ok)
	}
	if _, ok := BuildVersion(`vector_build_info{rust_version="1.77"} 1`); ok {
		t.Error("rust_version alone must not be read as the version")
	}
}

// ---- D10: the configuration of the release is installed before the new image validates it ----

// stalePreparer is a fake node whose configuration on disk is the previous release's rendering: `vector validate` of the new image rejects it until
// PrepareConfig has installed the current one.
type stalePreparer struct {
	*fakeNode
	stale      bool
	prepareErr error
	prepared   int
}

func (s *stalePreparer) PrepareConfig(context.Context) (bool, error) {
	s.prepared++
	s.log = append(s.log, "prepare")
	if s.prepareErr != nil {
		return false, s.prepareErr
	}
	changed := s.stale
	s.stale = false
	return changed, nil
}

func (s *stalePreparer) ValidateConfig(ctx context.Context, img string) (bool, string, error) {
	s.log = append(s.log, "validate")
	if s.stale {
		return false, "error[E103]: unhandled fallible assignment (the 2.0.140 rendering)", nil
	}
	return s.fakeNode.ValidateConfig(ctx, img)
}

func TestRunNodeInstallsTheCurrentConfigurationBeforeValidating(t *testing.T) {
	f := &stalePreparer{fakeNode: newFake("n1"), stale: true}
	res := runner().RunNode(context.Background(), f)
	if res.Outcome != OutcomeUpgraded || res.Err != nil {
		t.Fatalf("the stale configuration must be replaced, then accepted: %+v", res)
	}
	if want := []string{"prepare", "validate", "write", "recreate"}; !reflect.DeepEqual(f.log, want) {
		t.Fatalf("order %v, want %v: prepare must come before validate and before any change of the node", f.log, want)
	}
}

func TestRunNodeRefusesWithAClearBlockWhenTheConfigurationCannotBeRendered(t *testing.T) {
	f := &stalePreparer{fakeNode: newFake("n1"), stale: true, prepareErr: errors.New("database is not reachable")}
	before := f.compose
	res := runner().RunNode(context.Background(), f)
	if res.Outcome != OutcomeRefused || res.Block == nil || res.Block.Code != BlockConfigNotRendered || !strings.Contains(res.Block.Detail, "database is not reachable") {
		t.Fatalf("%+v", res)
	}
	if f.compose != before || f.recreates != 0 || !reflect.DeepEqual(f.log, []string{"prepare"}) {
		t.Fatalf("a refusal at prepare must stop before validate and leave the node untouched: %v", f.log)
	}
}

func TestRunNodeDoesNotPrepareWhenAlreadyOnTarget(t *testing.T) {
	f := &stalePreparer{fakeNode: newFake("n1")}
	patched, _, _ := PatchCompose(oldCompose, TargetImage)
	f.compose, f.running = patched, Target()
	if res := runner().RunNode(context.Background(), f); res.Outcome != OutcomeUnchanged || f.prepared != 0 {
		t.Fatalf("%+v prepared=%d: a node that is already current must not be written", res, f.prepared)
	}
}

func TestRunNodeWithoutAPreparerValidatesTheFileAsItIs(t *testing.T) {
	f := newFake("n1") // an executor that does not implement ConfigPreparer (the single server before this fix) keeps the old behaviour
	f.valid = false
	if res := runner().RunNode(context.Background(), f); res.Block == nil || res.Block.Code != BlockConfigInvalid {
		t.Fatalf("%+v", res)
	}
}

// 2.0.141 lab cluster run: a compose file that names the target over a container that runs an older Vector is behind (the decision uses what RUNS).

type imagerNode struct {
	*fakeNode
	image string
	err   error
}

func (i *imagerNode) RunningImage(context.Context) (string, error) { return i.image, i.err }

func TestRunningBehind(t *testing.T) {
	for ref, want := range map[string]bool{
		"timberio/vector:0.38.0-alpine":    true,
		"docker.io/timberio/vector:0.38.0": true,
		"timberio/vector:0.64.0-alpine":    false,
		"timberio/vector:0.70.0-alpine":    false,
		"":                                 false, // not known: the file decides
		"running":                          false,
		"own/vec:0.1.0":                    false, // another repository is not ours to judge
		"timberio/vector@sha256:" + strings.Repeat("a", 64): false,
	} {
		if got := RunningBehind(ref); got != want {
			t.Errorf("RunningBehind(%q) = %v, want %v", ref, got, want)
		}
	}
}

func TestPlanNodeTreatsAFileThatNamesTheTargetOverAnOldContainerAsBehind(t *testing.T) {
	patched, _, _ := PatchCompose(oldCompose, TargetImage)
	st, err := InspectCompose(patched)
	if err != nil || !st.Done() {
		t.Fatalf("setup: %+v %v", st, err)
	}
	f := NodeFacts{Name: "n1", Reachable: true, Compose: st, ImagePresent: true, ConfigOK: true, Fit: true}
	if p := PlanNode(f); p.Needed || len(p.Blocks) != 0 {
		t.Fatalf("with nothing read from the container the file decides: %+v", p)
	}
	f.RunningImage = "timberio/vector:0.38.0-alpine"
	if p := PlanNode(f); !p.Needed {
		t.Fatalf("a container that runs 0.38 must be planned although the file names 0.64: %+v", p)
	}
	f.RunningImage = TargetImage
	if p := PlanNode(f); p.Needed {
		t.Fatalf("a container on the target is current: %+v", p)
	}
	plan := PlanCluster([]NodeFacts{{Name: "a", Reachable: true, Compose: st, ImagePresent: true, ConfigOK: true, Fit: true, RunningImage: "timberio/vector:0.38.0-alpine"},
		{Name: "b", Reachable: true, Compose: st, ImagePresent: true, ConfigOK: true, Fit: true, RunningImage: TargetImage}}, false, false)
	if !reflect.DeepEqual(plan.Order, []string{"a"}) || !reflect.DeepEqual(plan.Done, []string{"b"}) {
		t.Errorf("order %v done %v", plan.Order, plan.Done)
	}
}

func TestRunNodeAsksTheContainerWhenTheFileAlreadyNamesTheTarget(t *testing.T) {
	patched, _, _ := PatchCompose(oldCompose, TargetImage)
	// the process reports the target through Health (a stale answer), but the container was created from the old image: the container decides
	f := newFake("n1")
	f.compose = patched
	f.running = Target()
	n := &imagerNode{fakeNode: f, image: "timberio/vector:0.38.0-alpine"}
	if res := runner().RunNode(context.Background(), n); res.Outcome != OutcomeUpgraded || f.recreates != 1 {
		t.Errorf("old container: %+v", res)
	}
	// the container runs the target: nothing to do
	g := newFake("n2")
	g.compose = patched
	g.running = Target()
	if res := runner().RunNode(context.Background(), &imagerNode{fakeNode: g, image: TargetImage}); res.Outcome != OutcomeUnchanged || len(g.log) != 0 {
		t.Errorf("current container: %+v %v", res, g.log)
	}
	// the container cannot be read: today's behaviour (the process's own report)
	h := newFake("n3")
	h.compose = patched
	h.running = Version{0, 38, 0}
	if res := runner().RunNode(context.Background(), &imagerNode{fakeNode: h, err: errors.New("no container")}); res.Outcome != OutcomeUpgraded {
		t.Errorf("unreadable container, old process: %+v", res)
	}
	k := newFake("n4")
	k.compose = patched
	k.running = Target()
	if res := runner().RunNode(context.Background(), &imagerNode{fakeNode: k}); res.Outcome != OutcomeUnchanged {
		t.Errorf("unreadable container, current process: %+v", res)
	}
}
