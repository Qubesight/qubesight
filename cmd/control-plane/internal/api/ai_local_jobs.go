// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The registry of the local model's jobs (2.0.141). Every call that asks for this node's single local model slot (ai_local_infer.go acquire / tryAcquire) is one entry from the moment it enters the
// queue until it ends: who asked, what kind of job, since when, and its place. The list is what the administrator screen "Running AI jobs" shows (assistant_jobs_http.go); an entry can be stopped
// there: a waiting one leaves the queue, a running one has the context of its model request cancelled (the HTTP request to the model server closes, llama-server abandons the generation), and the
// call returns adminStopErr, whose fixed text ("stopped by an administrator (NAME)") is what the user's turn ends with.
//
// What a stop does to each caller (the error wraps errAssistantUnavailable, so every flow that already copes with "the model did not answer" takes its own existing path; none of them re-queues at once):
//
//	question / investigate chat   the turn ends with the fixed text (chatErrorLoc); the plain path does NOT take the turn over on a peer (plainNoFailover)
//	ask, investigate, alert explanation, ticket assessment, sensitive explain, org preview   the AI job ends as failed with the text, or shows its rule-based result with the text as the note
//	alert explanation prefill     the alarm is put on the prefill's own failure wait (explainPrefillFailWait) and the next round goes on
//	briefing                      the template briefing is used, its note carries the text; the next scheduled briefing asks the model again
//	compliance summary            the rule-based summary is used, its note says the assistant was unavailable
//	sensitive review judge        the batch waits with the judge's own back-off (30 s, growing) and is retried; after sensAIMaxAttempts such stops it is marked failed and the run goes on
//	request from another node     the stop is sent back over the peer stream (": qs-queue stopped NAME") or as a 409 answer; the asking node's turn ends with the same fixed text
//	warm-up, model check, speed probe, chat prefix warm-up   shown, NOT stoppable (see jobStoppable): a cut check would record a false "failed" verdict, a cut warm-up is started again within a minute

import (
	"context"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/qubesight/control-plane/internal/auth"
)

// Job kinds (machine keys; the UI shows its own TR/EN names for them).
const (
	jobKindQuestion        = "question"         // a chat turn (assistant page, Investigate chat uses jobKindInvestigateChat)
	jobKindInvestigateChat = "investigate_chat" // a chat turn about one person (Investigate)
	jobKindAsk             = "ask"              // "Ask" plan / create with AI
	jobKindInvestigate     = "investigate"      // Investigate summary
	jobKindAlertExplain    = "alert_explain"    // an alarm explanation a user asked for
	jobKindTicketAssess    = "ticket_assess"    // ticket / person ticket assessment
	jobKindSensExplain     = "sens_explain"     // sensitive data explanation
	jobKindOrgPreview      = "org_preview"      // organisation instructions preview
	jobKindAlertPrefill    = "alert_prefill"    // alarm explanation prepared in advance (background)
	jobKindBriefing        = "briefing"         // daily briefing text (background)
	jobKindCompliance      = "compliance"       // compliance report summary (background)
	jobKindSensReview      = "sensitive_review" // sensitive data AI judge (background)
	jobKindWarmup          = "warmup"           // prompt warm-up after a start, a switch, a new day
	jobKindChatWarm        = "chat_prefix_warm" // chat prompt-prefix warm-up (lowest priority)
	jobKindModelCheck      = "model_check"      // the fitness check of a model
	jobKindSpeedProbe      = "speed_probe"      // the short re-measurement of this node's speed
	jobKindPeer            = "peer"             // a request that came from another node (the real kind is in Via)
	jobKindBackground      = "background"       // any other background call
	jobKindOther           = "other"
)

// jobMaintenance: kinds that are the product's own upkeep of the model; they are listed but cannot be stopped (jobStoppable).
func jobMaintenance(kind string) bool {
	switch kind {
	case jobKindWarmup, jobKindChatWarm, jobKindModelCheck, jobKindSpeedProbe:
		return true
	}
	return false
}

// localJobMeta is what a caller tells the registry about its call (withJobMeta). Everything in it is safe to show to an administrator: Text is already the masked, shortened question
// (auditQuestionText, the form the audit log keeps), Label a subject such as an alarm number or a person's name of an Investigate summary - never a prompt.
type localJobMeta struct {
	Kind  string
	Label string
	User  string
	Text  string
	Node  string // for a request that came from another node: the asking node ("" = an older node that sent nothing)
	Via   string // for a request that came from another node: the kind the asking node says it is
}

type localJobMetaKey struct{}

// withJobMeta describes the local model calls made under ctx. It replaces the description of an outer context.
func withJobMeta(ctx context.Context, m localJobMeta) context.Context {
	return context.WithValue(ctx, localJobMetaKey{}, m)
}

func jobMetaOf(ctx context.Context) localJobMeta {
	m, _ := ctx.Value(localJobMetaKey{}).(localJobMeta)
	return m
}

// withBackgroundJob: background priority plus the kind of the background job.
func withBackgroundJob(ctx context.Context, kind string) context.Context {
	m := jobMetaOf(ctx)
	m.Kind = kind
	return withJobMeta(withBackground(ctx), m)
}

// resolveJobMeta fills the kind when the caller gave none: from the labels the code already carries (withWarmup, withLocalHolder, withBackground).
func resolveJobMeta(ctx context.Context) localJobMeta {
	m := jobMetaOf(ctx)
	if m.Kind != "" {
		return m
	}
	kind, _ := ctx.Value(localHolderKey{}).(string)
	switch {
	case isWarmup(ctx):
		m.Kind = jobKindWarmup
	case kind == "chat":
		m.Kind = jobKindQuestion
	case kind == "ask":
		m.Kind = jobKindAsk
	case kind == "peer":
		m.Kind = jobKindPeer
	case kind != "":
		m.Kind = kind
	case isBackground(ctx):
		m.Kind = jobKindBackground
	default:
		m.Kind = jobKindOther
	}
	return m
}

// localJob is one entry of the registry. Its fields are guarded by the mutex of its queue.
type localJob struct {
	id        string
	meta      localJobMeta
	bg        bool
	queuedAt  time.Time
	startedAt time.Time // zero while it waits
	ticket    *lqTicket
	stopCh    chan struct{} // closed when the job is stopped while it waits
	stopBy    string        // set by stop (an administrator's user name)
	cancelRun func(error)   // cancels the model request of a running job
	routedTo  string        // the node whose assistant the running call went to, when it is not this one
}

func newLocalJob(ctx context.Context, bg bool) *localJob {
	return &localJob{id: "lj_" + randHex(6), meta: resolveJobMeta(ctx), bg: bg, queuedAt: time.Now(), stopCh: make(chan struct{})}
}

func (j *localJob) running() bool { return !j.startedAt.IsZero() }

// jobStoppable: whether the administrator may stop the job and, when not, why (a short code the UI turns into a hint).
func jobStoppable(meta localJobMeta) (bool, string) {
	if jobMaintenance(meta.Kind) {
		return false, "maintenance"
	}
	return true, ""
}

// ---- the stop error ----

// adminStopErr: the job was stopped by an administrator. It wraps errAssistantUnavailable, so each caller's existing "the model did not answer" path handles it; Loc is the fixed text.
type adminStopErr struct{ By string }

func (e *adminStopErr) Error() string { return e.Loc().TR }

func (e *adminStopErr) Unwrap() error { return errAssistantUnavailable }

func (e *adminStopErr) Loc() auth.LocText {
	by := orStr(e.By, "?")
	return auth.LocText{TR: "bir yönetici (" + by + ") tarafından durduruldu", EN: "stopped by an administrator (" + by + ")"}
}

func newAdminStop(by string) error { return &adminStopErr{By: by} }

// stopCauseOf: the administrator's stop when ctx was cancelled by one.
func stopCauseOf(ctx context.Context) *adminStopErr {
	var se *adminStopErr
	if c := context.Cause(ctx); c != nil {
		if as, ok := c.(*adminStopErr); ok {
			se = as
		}
	}
	return se
}

// ---- the registry on the queue ----

// jobEnterLocked adds the job to the registry; q.mu is held.
func (q *localQueue) jobEnterLocked(j *localJob) { q.jobs = append(q.jobs, j) }

// jobDropLocked removes the job from the registry; q.mu is held. Idempotent.
func (q *localQueue) jobDropLocked(j *localJob) {
	if j == nil {
		return
	}
	for i, o := range q.jobs {
		if o == j {
			q.jobs = append(q.jobs[:i], q.jobs[i+1:]...)
			return
		}
	}
}

// bindRun: the running job says how its model request is cancelled. A stop that arrived between the grant of the slot and now is carried out at once.
func (q *localQueue) bindRun(j *localJob, cancel func(error)) {
	if j == nil {
		return
	}
	q.mu.Lock()
	j.cancelRun = cancel
	by := j.stopBy
	q.mu.Unlock()
	if by != "" {
		cancel(newAdminStop(by))
	}
}

// setRoute: the running call goes to the assistant of another node.
func (q *localQueue) setRoute(j *localJob, node string) {
	if j == nil {
		return
	}
	q.mu.Lock()
	j.routedTo = node
	q.mu.Unlock()
}

// LocalJobView is one entry of the list (GET /api/v1/admin/assistant/jobs).
type LocalJobView struct {
	ID         string     `json:"id"`
	Node       string     `json:"node,omitempty"`
	Kind       string     `json:"kind"`
	Via        string     `json:"via,omitempty"` // a request from another node: the kind the asking node reported
	State      string     `json:"state"`         // running | waiting
	Phase      string     `json:"phase,omitempty"`
	Position   int        `json:"position,omitempty"` // waiting only: 1 = next
	Ahead      int        `json:"ahead,omitempty"`    // waiting only: the jobs in front of it, the running one included
	User       string     `json:"user,omitempty"`     // "" = the system itself
	FromNode   string     `json:"from_node,omitempty"`
	Label      string     `json:"label,omitempty"`
	Text       string     `json:"text,omitempty"` // the masked beginning of a question (administrator view only)
	Background bool       `json:"background"`
	RoutedTo   string     `json:"routed_to,omitempty"`
	QueuedAt   time.Time  `json:"queued_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	WaitedSec  int        `json:"waited_seconds"`
	RunSec     int        `json:"running_seconds,omitempty"`
	Stoppable  bool       `json:"stoppable"`
	NoStop     string     `json:"no_stop_reason,omitempty"` // maintenance
}

// jobsText is the longest masked question text the list carries.
const jobsTextMax = 60

func (q *localQueue) viewLocked(j *localJob, node string, now time.Time, withText bool) LocalJobView {
	st, why := jobStoppable(j.meta)
	v := LocalJobView{ID: j.id, Node: node, Kind: j.meta.Kind, Via: j.meta.Via, User: j.meta.User, FromNode: j.meta.Node, Label: j.meta.Label, Background: j.bg,
		RoutedTo: j.routedTo, QueuedAt: j.queuedAt, Stoppable: st, NoStop: why}
	if withText {
		v.Text = j.meta.Text
	}
	if j.running() {
		t := j.startedAt
		v.State, v.StartedAt, v.RunSec = "running", &t, int(now.Sub(t).Seconds())
		v.WaitedSec = int(t.Sub(j.queuedAt).Seconds())
		if q.waking {
			v.Phase = "waking" // the model is being woken for this call
		}
	} else {
		v.State, v.WaitedSec = "waiting", int(now.Sub(j.queuedAt).Seconds())
	}
	return v
}

// snapshotJobs lists the jobs of this node: the running one first, then the waiting ones in the order the queue will serve them. withText: the administrator view.
func (q *localQueue) snapshotJobs(node string, withText bool) []LocalJobView {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	var run, wait []*localJob
	for _, j := range q.jobs {
		if j.running() {
			run = append(run, j)
		} else {
			wait = append(wait, j)
		}
	}
	// the same order the queue serves: interactive before background, then first come
	for i := 1; i < len(wait); i++ {
		for k := i; k > 0 && q.lessJob(wait[k], wait[k-1]); k-- {
			wait[k], wait[k-1] = wait[k-1], wait[k]
		}
	}
	out := make([]LocalJobView, 0, len(q.jobs))
	for _, j := range run {
		out = append(out, q.viewLocked(j, node, now, withText))
	}
	for i, j := range wait {
		v := q.viewLocked(j, node, now, withText)
		v.Position, v.Ahead = i+1, len(run)+i
		out = append(out, v)
	}
	return out
}

func (q *localQueue) lessJob(a, b *localJob) bool {
	if a.ticket == nil || b.ticket == nil {
		return a.queuedAt.Before(b.queuedAt)
	}
	return q.less(a.ticket, b.ticket)
}

// stopResult is what a stop did.
type stopResult int

const (
	stopNotFound stopResult = iota
	stopNotAllowed
	stopWaiting // removed from the queue
	stopRunning // the model request is being cancelled
)

// stopJob stops the job with this id on this node; by is the administrator. The returned view is the job as it was (for the audit record).
func (q *localQueue) stopJob(id, by, node string) (stopResult, LocalJobView) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var j *localJob
	for _, o := range q.jobs {
		if o.id == id {
			j = o
			break
		}
	}
	if j == nil {
		return stopNotFound, LocalJobView{}
	}
	v := q.viewLocked(j, node, time.Now(), false)
	if ok, _ := jobStoppable(j.meta); !ok {
		return stopNotAllowed, v
	}
	if j.stopBy != "" {
		return stopRunning, v // already being stopped
	}
	j.stopBy = by
	if !j.running() && j.ticket != nil && !j.ticket.granted {
		for i, t := range q.wait {
			if t == j.ticket {
				q.wait = append(q.wait[:i], q.wait[i+1:]...)
				break
			}
		}
		q.jobDropLocked(j)
		close(j.stopCh)
		return stopWaiting, v
	}
	if j.cancelRun != nil {
		go j.cancelRun(newAdminStop(by))
	}
	return stopRunning, v
}

// ---- who asked, for the peer path ----

// Headers a node adds to a request it sends to another node's assistant, so that the other node can list the request with its asker (the privacy rule is the list's: user name and kind, never text).
const (
	peerHdrUser = "X-QS-Asker-User"
	peerHdrKind = "X-QS-Asker-Kind"
	peerHdrNode = "X-QS-Asker-Node"
)

func hdrSafe(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	return s
}

// peerAskerHeaders: the headers of a request this node sends to a peer's assistant, from the description of the calling job.
func peerAskerHeaders(ctx context.Context) map[string]string {
	m := resolveJobMeta(ctx)
	h := map[string]string{peerHdrNode: url.PathEscape(hdrSafe(assistantSelfNode(), 64)), peerHdrKind: url.PathEscape(hdrSafe(m.Kind, 40))}
	if m.User != "" {
		h[peerHdrUser] = url.PathEscape(hdrSafe(m.User, 64))
	}
	return h
}

// peerMetaFrom reads the asker's headers of a request that came from another node.
func peerMetaFrom(get func(string) string) localJobMeta {
	un := func(s string) string {
		if v, err := url.PathUnescape(s); err == nil {
			return hdrSafe(v, 64)
		}
		return ""
	}
	return localJobMeta{Kind: jobKindPeer, User: un(get(peerHdrUser)), Node: un(get(peerHdrNode)), Via: un(get(peerHdrKind))}
}
