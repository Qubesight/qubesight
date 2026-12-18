// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import (
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/caughtup"
)

// ---- drain: when may the old Vector be replaced ----

// BufferPolicy is the caught-up rule for the Kafka output buffer of Vector (internal/caughtup): the buffer may hold up to 2 seconds of the measured intake
// (at least 100 events, at most 200,000), must be moving and must not be growing.
//
// What the allowance means for the lossless promise. The events in the buffer when the old container stops are the only copy of what syslog senders (TCP, TLS)
// delivered: they get no application-level acknowledgement and cannot resend. The new Vector continues from the same disk buffer, and that is no longer an
// inference from the vendor source: it was run on a real host in both directions (AWS 2026-12-15, docs/testing/2.0.141/aws-vectorloss/): 3,000 events in the
// buffer of Vector 0.38.0 were found by 0.64.0 (its startup log says buffered_events=3000) and all 3,000 were stored after Kafka came back, and the same the other
// way round (0.64.0 -> 0.38.0, the rollback). The step does not rely on that: it stops the old Vector on its own, reads the ledger of the stopped buffer (the number
// of events it leaves is exact, see ledger.go) and requires the new Vector to find at least that many; otherwise the old definition is put back (RunNode,
// BufferHandover). So the allowance is not a loss budget any more; what it limits is how much the new Vector has to read at start. What the step cannot make
// lossless is outside the buffer (see the text of infraupg.ConfirmText("vector:gap")): a sender that keeps one connection open, a program on the server itself that
// uses the published port, and the seconds in which nobody listens. Filebeat -> Kafka does not pass Vector and is not affected; it also retransmits what Kafka did
// not acknowledge.
var BufferPolicy = caughtup.Policy{Seconds: 2, Floor: 100, Ceiling: 200_000, Readings: 3, MinSpan: 4 * time.Second}

// DrainPolicy bounds the wait for the Kafka output buffer to empty.
type DrainPolicy struct {
	MaxWait      time.Duration // give up after this long (default 10 min)
	Poll         time.Duration // interval between two depth reads (default 5 s)
	StallAfter   time.Duration // give up early when the depth has not gone down for this long (default 2 min)
	AcceptUnread bool          // the administrator accepted to continue although the depth cannot be read (explicit confirmation)
	// Caught: the rule for "empty enough" (default BufferPolicy). A node that is still receiving never shows exactly 0: the buffer metric counts the events
	// between "taken from the source" and "acknowledged by Kafka", which is 1-2 events at 100 events/s and grows with the rate; the exporter publishes it every
	// 15 s, so waiting for a literal 0 under live traffic ran into MaxWait and refused the step (AWS cluster test, 2.0.141). The fixed number that replaced the
	// literal 0 (100 events) was tuned at 100-200 events/s and is replaced by the rate-relative rule.
	Caught caughtup.Policy
}

func (p DrainPolicy) withDefaults() DrainPolicy {
	if p.MaxWait <= 0 {
		p.MaxWait = 10 * time.Minute
	}
	if p.Poll <= 0 {
		p.Poll = 5 * time.Second
	}
	if p.StallAfter <= 0 {
		p.StallAfter = 2 * time.Minute
	}
	if p.Caught == (caughtup.Policy{}) {
		p.Caught = BufferPolicy
	}
	return p
}

// DrainFacts are the observations of one poll.
type DrainFacts struct {
	Depth          Depth
	DepthErr       error         // the metrics endpoint did not answer
	KafkaReachable bool          // the Kafka brokers answer from this node
	Waited         time.Duration // time spent waiting so far
	SinceProgress  time.Duration // time since the depth last went down (or since the wait started)
	// Window: the newest readings of the buffer, oldest first, the last one being Depth (the rule needs two of them to measure the intake rate when the buffer
	// holds events). Empty: only Depth is known, and a non-empty buffer is then "still collecting".
	Window []caughtup.Reading
}

// DrainVerdict is the answer of DecideDrain.
type DrainVerdict string

const (
	DrainReady  DrainVerdict = "ready"  // the buffer is empty: replace Vector now
	DrainWait   DrainVerdict = "wait"   // events are still being written to Kafka: poll again
	DrainRefuse DrainVerdict = "refuse" // do not replace Vector
)

// Drain refusal codes (the API layer turns them into Turkish and English texts).
const (
	DrainKafkaDown       = "kafka_down"
	DrainNotEmpty        = "buffer_not_empty"
	DrainStalled         = "buffer_stalled"
	DrainDepthUnreadable = "depth_unreadable"
)

// DecideDrain: the old Vector is replaced only when its Kafka output buffer is caught up under BufferPolicy (internal/caughtup): empty, or a few seconds of the
// measured intake, moving and not growing. Events that are still in the buffer when the container stops are read by the new Vector from the same disk buffer
// (the on-disk format is the same in the sources of 0.38 and 0.64; see BufferPolicy: this is a reading of the source, to be proven on the lab), so the small
// buffer is a second line of defence, not the only one: it bounds what a buffer the new version could not read would cost. Kafka down: the buffer cannot
// drain, the node keeps its old Vector and the administrator is told why. Senders are never refused by this decision: the old Vector keeps listening on its
// port until the very moment of the swap.
func DecideDrain(f DrainFacts, p DrainPolicy) (DrainVerdict, string) {
	p = p.withDefaults()
	if f.DepthErr != nil || !f.Depth.Found {
		if p.AcceptUnread {
			return DrainReady, ""
		}
		return DrainRefuse, DrainDepthUnreadable
	}
	w := f.Window
	if len(w) == 0 || w[len(w)-1].Backlog != int64(f.Depth.Events+0.5) {
		w = append(append([]caughtup.Reading(nil), w...), f.Depth.Reading(time.Time{}))
	}
	if caughtup.Judge(w, p.Caught).Caught {
		return DrainReady, ""
	}
	if !f.KafkaReachable {
		return DrainRefuse, DrainKafkaDown
	}
	if f.Waited >= p.MaxWait {
		return DrainRefuse, DrainNotEmpty
	}
	if f.SinceProgress >= p.StallAfter {
		return DrainRefuse, DrainStalled
	}
	return DrainWait, ""
}

// ---- one node ----

// Block codes: reasons the upgrade of a node does not start (nothing is changed).
const (
	BlockUnreachable   = "unreachable"
	BlockCompose       = "compose_not_understood" // Detail: the error text
	BlockDowngrade     = "newer_than_target"
	BlockConfigInvalid = "config_invalid" // vector validate of the new image rejected the configuration on disk
	BlockNoImage       = "no_image"       // the new image is neither on the node nor deliverable
	// BlockConfigNotRendered: the configuration of this release could not be rendered or installed (the node keeps the one it has; Detail: the error text).
	BlockConfigNotRendered = "config_not_rendered"
	BlockConfirmGap        = "confirm_gap" // a lone node stops listening for a few seconds
	BlockNoHolder          = "no_holder"
	BlockManyHolders       = "many_holders"
	BlockNotFit            = "not_fit"
	BlockPeerUpgraded      = "peer_not_ready" // a node of the previous step is not healthy yet
)

// Block is one reason an upgrade does not start.
type Block struct {
	Node   string `json:"node,omitempty"`
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// NodeFacts are observations of one node (all facts, no decisions).
type NodeFacts struct {
	Name         string
	Reachable    bool
	Compose      ComposeState
	ComposeErr   error
	ImagePresent bool // the target image is on the node
	ImageSource  bool // the target image can be delivered to the node (bundle, registry by digest, or a peer)
	ConfigOK     bool // `vector validate` with the target image accepted the configuration on this node
	ConfigOut    string
	Holder       bool // the virtual IP address is on this node (cluster with a VIP)
	Fit          bool // the node accepts log intake and its gateway answers (it can take the virtual IP)
	// RunningImage is the image reference of the Vector container that RUNS on the node (docker/podman inspect of the container, not the text of a file): "" when the
	// container does not exist or could not be inspected, and the decision then rests on the compose file as before. A compose file that already names the target
	// while the container still runs an older Vector (the file was copied over, a re-render command was followed, a run stopped between the write and the recreate)
	// is NOT current: the node is behind.
	RunningImage string
}

// RunningBehind says whether the image a Vector container runs is an older Vector than the target (same repository, tag with a version number). An empty, foreign or
// unparsable reference is "not known to be behind": the caller then judges by the compose file.
func RunningBehind(ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" || ImageRepository(ref) != Repository {
		return false
	}
	v, ok := ImageVersion(ref)
	return ok && v.Less(Target())
}

// NodePlan is the verdict for one node.
type NodePlan struct {
	Node         string
	Needed       bool // false: already on the target
	DeliverImage bool // the image has to be delivered before anything else
	Blocks       []Block
}

// PlanNode decides one node from its facts.
func PlanNode(f NodeFacts) NodePlan {
	p := NodePlan{Node: f.Name}
	block := func(code, detail string) {
		p.Blocks = append(p.Blocks, Block{Node: f.Name, Code: code, Detail: detail})
	}
	if !f.Reachable {
		block(BlockUnreachable, "")
		return p
	}
	if f.ComposeErr != nil {
		block(BlockCompose, f.ComposeErr.Error())
		return p
	}
	if f.Compose.Done() && !RunningBehind(f.RunningImage) {
		return p // nothing to do: the file names the target and the container (when it could be read) runs it
	}
	if f.Compose.VersionOK && Target().Less(f.Compose.Version) {
		block(BlockDowngrade, f.Compose.Version.String())
		return p
	}
	p.Needed = true
	if !f.ImagePresent {
		if f.ImageSource {
			p.DeliverImage = true
		} else {
			block(BlockNoImage, TargetImage)
		}
	}
	if f.ImagePresent && !f.ConfigOK { // without the image the check runs after the delivery (the runner asks again)
		block(BlockConfigInvalid, f.ConfigOut)
	}
	return p
}

// ---- cluster ----

// ClusterPlan is the verdict for all full nodes.
type ClusterPlan struct {
	OK     bool
	Order  []string // nodes to upgrade, in this order: nodes without the virtual IP first (by name), the holder last
	Done   []string // nodes already on the target
	Gap    bool     // the holder is recreated in this run: the address moves to a peer that already runs the new Vector
	Single bool     // one node only: nobody to fail over to; the stop is a gap of a few seconds that needs confirmation
	Blocks []Block
	Nodes  map[string]NodePlan
}

// PlanCluster decides from the facts of every full node. vipDefined: the cluster has a virtual IP (a cloud cluster behind a load balancer has none:
// every node is a plain node then and goes by name). confirmGap: the administrator accepted the short interruption of a lone node.
func PlanCluster(nodes []NodeFacts, vipDefined, confirmGap bool) ClusterPlan {
	p := ClusterPlan{OK: true, Order: []string{}, Done: []string{}, Nodes: map[string]NodePlan{}}
	p.Single = len(nodes) == 1
	holders, reachable := 0, 0
	var todo []NodeFacts
	for _, n := range nodes {
		np := PlanNode(n)
		p.Nodes[n.Name] = np
		p.Blocks = append(p.Blocks, np.Blocks...)
		if !n.Reachable {
			continue
		}
		reachable++
		if n.Holder {
			holders++
		}
		if len(np.Blocks) == 0 && !np.Needed {
			p.Done = append(p.Done, n.Name)
			continue
		}
		todo = append(todo, n)
		// a lone node has no peer: "fit" is not asked of it; with peers every node must be able to take the address when its peer stops
		if vipDefined && !p.Single && !n.Fit {
			p.Blocks = append(p.Blocks, Block{Node: n.Name, Code: BlockNotFit})
		}
	}
	if vipDefined && !p.Single && reachable == len(nodes) {
		switch {
		case holders == 0:
			p.Blocks = append(p.Blocks, Block{Code: BlockNoHolder})
		case holders > 1:
			p.Blocks = append(p.Blocks, Block{Code: BlockManyHolders})
		}
	}
	if p.Single && len(todo) == 1 && !confirmGap {
		p.Blocks = append(p.Blocks, Block{Node: todo[0].Name, Code: BlockConfirmGap})
	}
	nonHolders, holderNames := []string{}, []string{}
	for _, n := range todo {
		if vipDefined && n.Holder {
			holderNames = append(holderNames, n.Name)
			p.Gap = true
		} else {
			nonHolders = append(nonHolders, n.Name)
		}
	}
	sort.Strings(nonHolders)
	sort.Strings(holderNames)
	p.Order = append(nonHolders, holderNames...)
	sort.Strings(p.Done)
	p.OK = len(p.Blocks) == 0
	return p
}
