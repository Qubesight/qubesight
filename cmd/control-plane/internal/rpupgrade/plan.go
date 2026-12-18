// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package rpupgrade

import (
	"fmt"
	"sort"
	"strings"
)

// Mode is how the brokers are upgraded.
type Mode string

const (
	// ModeReplace: drain the pipeline, stop every broker, start the target version on fresh volumes (the old volumes are kept), re-create users,
	// ACLs and topics with kafka-auth.sh, reopen. Used when the target is more than one feature release ahead: a rolling upgrade would have to walk
	// every intermediate feature release (23.2 -> 26.2 is nine images and nine irreversible data-format hops) and a 23.2 and a 26.2 broker can never
	// be in one cluster. Ingest acceptance at the edge is down for the duration (minutes); nothing is lost (docs/plans/REDPANDA_UPGRADE_2_0_141.md).
	ModeReplace Mode = "replace"
	// ModeRolling: the vendor's rolling upgrade, one broker at a time, no downtime. Only for a patch release or one feature release ahead.
	ModeRolling Mode = "rolling"
)

// ChooseMode: rolling for the same line or one feature release ahead, replace for anything further.
func ChooseMode(from, to Version) (Mode, error) {
	hops, err := Hops(from, to)
	if err != nil {
		return "", err
	}
	if len(hops) > 1 {
		return ModeReplace, nil
	}
	return ModeRolling, nil
}

// Node is what the executor learned about one broker (all fields are facts read from the node, none is a decision).
type Node struct {
	Name           string
	BrokerID       int // the --node-id the broker runs with
	Witness        bool
	Reachable      bool   // SSH / agent works
	Running        bool   // the redpanda container is running
	Image          string // the image reference the container runs
	HasTargetImage bool   // the target image is present on the node
	Gen            int    // generation recorded in the cluster definition (clusternode.SpecNode.SvcGen["redpanda"]: 0/1 legacy, 2 current)
}

// Facts are the inputs of PlanUpgrade.
type Facts struct {
	Nodes []Node
	// Target: the image reference the brokers must run. TargetGen: the generation value that marks a node as current.
	Target    string
	TargetGen int
	// ClusterHealthy: "rpk cluster health" reported Healthy: true (read from a running broker); GroupKnown: the worker's consumer group could be read.
	ClusterHealthy bool
	GroupKnown     bool
	// ConfirmDowntime: the administrator accepted that intake at the edge is down while the brokers are replaced (ModeReplace only).
	ConfirmDowntime bool
}

// Block codes (the API layer turns them into Turkish and English texts).
const (
	BlockNoNodes        = "no_nodes"
	BlockBadTarget      = "bad_target"
	BlockUnreachable    = "unreachable"
	BlockNotRunning     = "not_running"
	BlockUnhealthy      = "cluster_unhealthy"
	BlockNoGroup        = "group_unreadable"
	BlockNoImage        = "no_image"
	BlockConfirm        = "confirm_downtime"
	BlockMixed          = "mixed_generations"
	BlockTargetNotNewer = "target_not_newer"
	BlockBadVersion     = "bad_version"
)

// Block is one reason the upgrade refuses to start (nothing has been changed on any node).
type Block struct {
	Node   string `json:"node,omitempty"`
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// StepKind names one step of the executor contract. Every step is idempotent: running it again after it already happened changes nothing, so a run
// that died in the middle of a step is resumed by repeating that step.
type StepKind string

const (
	KindDeliverImage   StepKind = "deliver-image"   // copy the target image to Node from ImageDonor (docker save | load); offline nodes get it this way
	KindCaptureShape   StepKind = "capture-shape"   // read topic partitions/replicas and the user list of the OLD cluster (rpk topic list, rpk security user list)
	KindQuiesceInput   StepKind = "quiesce-input"   // revoke the external producer write ACL (qs-filebeat) and stop Vector gracefully
	KindDrain          StepKind = "drain"           // wait until the worker has consumed everything and the log end offsets are stable (Drained)
	KindStopWorker     StepKind = "stop-worker"     // after the drain proof: stop the worker (it commits nothing more)
	KindStopBroker     StepKind = "stop-broker"     // stop the redpanda container of Node
	KindRetireVolume   StepKind = "retire-volume"   // rename the broker data volume of Node (kept until the administrator confirms; never deleted here)
	KindSetGen         StepKind = "set-gen"         // record the node's generation in the cluster definition and re-render its redpanda definition
	KindStartBroker    StepKind = "start-broker"    // start the target image on an empty volume; Root: founding broker (RenderInput.RootBroker)
	KindWaitCluster    StepKind = "wait-cluster"    // every broker is a member and rpk cluster health says Healthy: true
	KindBootstrap      StepKind = "bootstrap"       // kafka-auth.sh with QS_KAFKA_TOPIC_SHAPE: users, ACLs, topics, cluster settings
	KindVerifyAuth     StepKind = "verify-auth"     // authenticated produce and consume as each service user; the unauthenticated and the wrong-user paths are refused
	KindStartWorker    StepKind = "start-worker"    // start the worker (consumer group re-joins; it reads the fresh topics from the start)
	KindResumeInput    StepKind = "resume-input"    // start Vector (its disk buffer flushes to the new brokers); the external producer ACL exists again from bootstrap
	KindVerifyFlow     StepKind = "verify-flow"     // a marker event travels edge -> broker -> worker -> ClickHouse
	KindUnretireVolume StepKind = "unretire-volume" // rollback: give the old data volume its name back
	KindRestoreInput   StepKind = "restore-input"   // rollback: re-grant the external producer ACL on the old cluster and start Vector
	KindWaitFinalize   StepKind = "wait-finalize"   // rolling mode: the cluster's active version equals the new version
)

// Step is one entry of the ordered plan.
type Step struct {
	ID   string   `json:"id"`
	Kind StepKind `json:"kind"`
	Node string   `json:"node,omitempty"`
	// Root: StartBroker of the founding broker (no seeds). Donor: DeliverImage source node.
	Root  bool   `json:"root,omitempty"`
	Donor string `json:"donor,omitempty"`
	// Shape: set by the runner on KindBootstrap: the QS_KAFKA_TOPIC_SHAPE value (TopicShape) captured from the old cluster.
	Shape string `json:"shape,omitempty"`
	// Back: SetGen of a rollback: record the LEGACY generation again (the node then renders the old image).
	Back bool `json:"back,omitempty"`
}

func step(kind StepKind, node string) Step {
	id := string(kind)
	if node != "" {
		id += ":" + node
	}
	return Step{ID: id, Kind: kind, Node: node}
}

// Plan is the verdict of the preflight.
type Plan struct {
	OK     bool    `json:"ok"`
	Mode   Mode    `json:"mode,omitempty"`
	Done   bool    `json:"done"` // every broker already runs the target generation: nothing to do
	Steps  []Step  `json:"steps,omitempty"`
	Blocks []Block `json:"blocks,omitempty"`
	// Root: the founding broker of the new cluster (the lowest broker id); Order: node names in broker id order.
	Root  string   `json:"root,omitempty"`
	Order []string `json:"order,omitempty"`
	// Hops: the feature releases a rolling path would have walked (for the explanation shown to the administrator).
	Hops []string `json:"hops,omitempty"`
}

// PlanUpgrade decides from the facts. It never partly plans: any block gives OK=false and no steps.
func PlanUpgrade(f Facts) Plan {
	p := Plan{OK: true}
	block := func(node, code, detail string) {
		p.OK = false
		p.Blocks = append(p.Blocks, Block{Node: node, Code: code, Detail: detail})
	}
	nodes := append([]Node(nil), f.Nodes...)
	if len(nodes) == 0 {
		block("", BlockNoNodes, "")
		return p
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].BrokerID < nodes[j].BrokerID })
	for _, n := range nodes {
		p.Order = append(p.Order, n.Name)
	}
	p.Root = nodes[0].Name

	target, err := ImageVersion(f.Target)
	if err != nil {
		block("", BlockBadTarget, err.Error())
		return p
	}
	current, legacy := 0, 0
	for _, n := range nodes {
		if n.Gen >= f.TargetGen {
			current++
		} else {
			legacy++
		}
	}
	if legacy == 0 {
		p.Done = true // already on the target generation: no steps, no blocks
		return p
	}
	if current > 0 {
		// A legacy and a current broker never form one cluster; this state exists only inside an interrupted run, which is resumed with its saved
		// plan (Runner), not planned again.
		block("", BlockMixed, fmt.Sprintf("%d current, %d legacy", current, legacy))
	}
	var oldest, newest Version
	for i, n := range nodes {
		if !n.Reachable {
			block(n.Name, BlockUnreachable, "")
			continue
		}
		if !n.Running {
			block(n.Name, BlockNotRunning, "")
		}
		v, err := ImageVersion(n.Image)
		if err != nil {
			block(n.Name, BlockBadVersion, err.Error())
			continue
		}
		if i == 0 || less(v, oldest) {
			oldest = v
		}
		if i == 0 || less(newest, v) {
			newest = v
		}
	}
	if !f.ClusterHealthy {
		block("", BlockUnhealthy, "")
	}
	if !f.GroupKnown {
		block("", BlockNoGroup, "")
	}
	if !p.OK {
		return p
	}
	if !less(newest, target) {
		block("", BlockTargetNotNewer, newest.String()+" -> "+target.String())
		return p
	}
	hops, err := Hops(oldest, target)
	if err != nil {
		block("", BlockBadVersion, err.Error())
		return p
	}
	p.Hops = hops
	mode, err := ChooseMode(oldest, target)
	if err != nil {
		block("", BlockBadVersion, err.Error())
		return p
	}
	p.Mode = mode

	// image delivery first, before anything is stopped: every node needs the target image; it comes from a node that has it.
	donor := ""
	for _, n := range nodes {
		if n.HasTargetImage {
			donor = n.Name
			break
		}
	}
	var deliver []Step
	for _, n := range nodes {
		if n.HasTargetImage {
			continue
		}
		if donor == "" {
			block(n.Name, BlockNoImage, "")
			continue
		}
		s := step(KindDeliverImage, n.Name)
		s.Donor = donor
		deliver = append(deliver, s)
	}
	if mode == ModeReplace && !f.ConfirmDowntime {
		block("", BlockConfirm, "")
	}
	if !p.OK {
		p.Steps = nil
		return p
	}
	p.Steps = append(p.Steps, deliver...)
	if mode == ModeRolling {
		p.Steps = append(p.Steps, rollingSteps(nodes)...)
	} else {
		p.Steps = append(p.Steps, replaceSteps(nodes)...)
	}
	return p
}

func less(a, b Version) bool {
	if a.Major != b.Major {
		return a.Major < b.Major
	}
	if a.Minor != b.Minor {
		return a.Minor < b.Minor
	}
	return a.Patch < b.Patch
}

// replaceSteps: the ordered steps of ModeReplace. nodes are in broker id order; the first one founds the new cluster.
func replaceSteps(nodes []Node) []Step {
	var s []Step
	s = append(s, step(KindCaptureShape, ""), step(KindQuiesceInput, ""), step(KindDrain, ""), step(KindStopWorker, ""))
	for _, n := range nodes {
		s = append(s, step(KindStopBroker, n.Name))
	}
	for _, n := range nodes {
		s = append(s, step(KindRetireVolume, n.Name))
	}
	for _, n := range nodes {
		s = append(s, step(KindSetGen, n.Name))
	}
	// Root first and alone: the founding broker forms the cluster; the others join it (their seed is the root) and are waited for as a group.
	for i, n := range nodes {
		st := step(KindStartBroker, n.Name)
		st.Root = i == 0
		s = append(s, st)
	}
	s = append(s, step(KindWaitCluster, ""), step(KindBootstrap, ""), step(KindVerifyAuth, ""), step(KindStartWorker, ""), step(KindResumeInput, ""), step(KindVerifyFlow, ""))
	return s
}

// rollingSteps: the vendor's rolling upgrade: one broker at a time (stop, record the generation, start on the SAME volume, wait healthy), then wait for
// the cluster version to finalize. Not used by 2.0.141 (23.2 -> 26.2 is a replace); kept decided and tested for a later patch or one-hop upgrade, and
// must be proven on the lab before it is used.
func rollingSteps(nodes []Node) []Step {
	var s []Step
	for _, n := range nodes {
		st := step(KindStartBroker, n.Name)
		s = append(s, step(KindStopBroker, n.Name), step(KindSetGen, n.Name), st, step(KindWaitCluster, ""))
	}
	return append(s, step(KindWaitFinalize, ""))
}

// RollbackSteps are the steps that put the OLD cluster back, valid while the old volumes are still kept and input was not resumed on the new cluster.
// started: the nodes whose new broker was started. It returns false when rollback is no longer possible (input already resumed on the new cluster:
// events were produced to it, going back would lose them).
func RollbackSteps(plan Plan, done map[string]bool) ([]Step, bool) {
	if plan.Mode != ModeReplace {
		return nil, false
	}
	if done[string(KindResumeInput)] {
		return nil, false
	}
	var s []Step
	for _, name := range plan.Order {
		if done[stepID(KindStartBroker, name)] || done[stepID(KindSetGen, name)] {
			s = append(s, step(KindStopBroker, name))
		}
	}
	for _, name := range plan.Order {
		if done[stepID(KindRetireVolume, name)] {
			s = append(s, step(KindUnretireVolume, name))
		}
	}
	for _, name := range plan.Order {
		if done[stepID(KindSetGen, name)] {
			rb := step(KindSetGen, name)
			rb.ID, rb.Back = "rollback-"+rb.ID, true
			s = append(s, rb)
		}
	}
	for _, name := range plan.Order {
		if done[stepID(KindStopBroker, name)] || done[stepID(KindStartBroker, name)] {
			rb := step(KindStartBroker, name) // old image, original seeds, on the way back: the senders' ports stay as the original definition has them
			rb.Back = true
			s = append(s, rb)
		}
	}
	s = append(s, step(KindWaitCluster, ""), step(KindRestoreInput, ""), step(KindStartWorker, ""))
	return s, true
}

func stepID(k StepKind, node string) string { return step(k, node).ID }

// Describe is a one-line English summary for logs.
func (p Plan) Describe() string {
	if p.Done {
		return "all brokers already run the target generation"
	}
	if !p.OK {
		var c []string
		for _, b := range p.Blocks {
			c = append(c, b.Code)
		}
		return "blocked: " + strings.Join(c, ", ")
	}
	count := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	return fmt.Sprintf("%s upgrade of %s, %s, root %s", p.Mode, count(len(p.Order), "broker", "brokers"), count(len(p.Steps), "step", "steps"), p.Root)
}
