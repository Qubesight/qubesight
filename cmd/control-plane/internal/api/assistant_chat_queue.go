// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// Honest waiting of a chat turn on the local model (2.0.141, D5). Lab 2026-12-17: an Investigate chat question that arrived while the Investigate summary held the local slot showed only
// "thinking" for 13 minutes; the turn's own budget had been running since the question arrived, so most of it was spent in the queue, and nothing bounded the wait. Now:
//
//   - a local chat turn carries a jobCtl (the same state an AI job has), so the queue can tell it where it stands;
//   - while the turn waits for the slot the stream carries status events {phase: "queued", position, waiting_for, waited_s, max_wait_s} (waiting_for: summary | question | background |
//     warmup | request, what holds the slot) and the UI shows "Waiting for ..." instead of "thinking";
//   - the turn's own budgets (the loop's and a plain answer's) do not run while it waits: they start when it leaves the queue (pausableBudget);
//   - the wait itself is bounded by chatLocalQueueWait (5 minutes, per wait): then the turn ends with a clear text in both languages saying the question waited for another request and
//     never started (errChatQueueWait), not with a budget message;
//   - the audit record carries queue_wait_s, run_s and, when it happened, queue_timeout / queue_waiting_for.

// chatLocalQueueWait bounds how long one local chat model call waits for the slot (a var so that tests can shorten it). 5 minutes: longer than the typical model call of a healthy node and
// shorter than the time a user waits before giving up on a silent screen.
var chatLocalQueueWait = 5 * time.Minute

// chatQueueEventEvery: how often a waiting turn repeats its queue status (position, waited time).
var chatQueueEventEvery = 2 * time.Second

// queueInfo is what a waiting call reports.
type queueInfo struct {
	Position   int
	WaitingFor string // summary | question | background | warmup | waking | request
	Waited     time.Duration
	Max        time.Duration // 0 = unbounded
	Node       string        // the node whose queue the call waits in (cluster only; "" on a single server)
	Done       bool          // the wait is over (the call got the slot, or gave up)
}

// nodeWordEN is "node X" for an English text, X alone when the name already starts with "node" ("node-1" is not "node node-1").
func nodeWordEN(name string) string {
	if len(name) >= 4 && strings.EqualFold(name[:4], "node") {
		return name
	}
	return "node " + name
}

// errChatQueueWait: the bounded wait ended. The text names what held the slot, on which node (node "" on a single server), how many jobs were in front of the question (ahead, the running one included; 0 =
// unknown) and says the question did not start. For an administrator (admin) it adds where the queue can be seen and cut (2.0.141: System and Cluster -> Running AI jobs).
func errChatQueueWait(waited time.Duration, waitingFor, node string, ahead int, admin bool) error {
	trFor, enFor := fmt.Sprintf("%d dakika", max(1, int((waited+30*time.Second)/time.Minute))), ""
	if mins := max(1, int((waited+30*time.Second)/time.Minute)); mins == 1 {
		enFor = "1 minute"
	} else {
		enFor = fmt.Sprintf("%d minutes", mins)
	}
	if waited < 90*time.Second { // a short bound (an administrator's or a test's): seconds
		s := max(1, int(waited.Round(time.Second).Seconds()))
		trFor, enFor = fmt.Sprintf("%d saniye", s), fmt.Sprintf("%d seconds", s)
		if s == 1 {
			enFor = "1 second"
		}
	}
	var trWhat, enWhat string
	switch waitingFor {
	case "summary":
		trWhat, enWhat = "bir yapay zekâ özeti/açıklaması", "an AI summary or explanation"
	case "question":
		trWhat, enWhat = "başka bir soru", "another question"
	case "background":
		trWhat, enWhat = "bir arka plan işi", "a background job"
	case "warmup", "waking":
		trWhat, enWhat = "modelin ısınması", "the model warm-up"
	default:
		trWhat, enWhat = "başka bir yerel model isteği", "another local model request"
	}
	trAhead, enAhead := "", ""
	if ahead > 0 {
		trAhead = fmt.Sprintf(", önünde %d iş vardı", ahead)
		enAhead = fmt.Sprintf(", with %d %s ahead of it", ahead, map[bool]string{true: "job", false: "jobs"}[ahead == 1])
	}
	trAdmin, enAdmin := "", ""
	if admin {
		trAdmin = " (yönetici: Sistem ve Küme → Çalışan yapay zeka işleri ekranından sırayı görebilir, işi durdurabilirsiniz)"
		enAdmin = " (administrator: see and cut the queue under System and Cluster → Running AI jobs)"
	}
	if node != "" { // a cluster: the node whose model was busy (the peer the turn was routed to, or this node)
		return &locErr{
			tr:    fmt.Sprintf("sorunuz %s boyunca %s düğümünde sırada bekledi%s (modeli %s ile meşguldü) ve hiç başlayamadı; o iş bitince yeniden sorun%s", trFor, node, trAhead, trWhat, trAdmin),
			en:    fmt.Sprintf("your question waited %s in the queue on %s%s, whose model was busy with %s, and never started; ask again when that has finished%s", enFor, nodeWordEN(node), enAhead, enWhat, enAdmin),
			cause: errAssistantUnavailable}
	}
	return &locErr{
		tr:    fmt.Sprintf("sorunuz %s boyunca %s için sırada bekledi%s ve hiç başlayamadı; o iş bitince yeniden sorun%s", trFor, trWhat, trAhead, trAdmin),
		en:    fmt.Sprintf("your question waited %s in the queue for %s%s and never started; ask again when that has finished%s", enFor, enWhat, enAhead, enAdmin),
		cause: errAssistantUnavailable}
}

// ---- the turn's budget does not run while the turn waits in the queue ----

// errBudgetOver is the cause of a pausableBudget that ran out; it is a context.DeadlineExceeded for errors.Is, so the code that tells "the budget ended" from "the user left" is the same
// for a plain timeout and for this one.
type budgetOverErr struct{}

func (budgetOverErr) Error() string        { return "turn budget over" }
func (budgetOverErr) Is(target error) bool { return target == context.DeadlineExceeded }
func (budgetOverErr) Timeout() bool        { return true }
func (budgetOverErr) Temporary() bool      { return true }

var errBudgetOver error = budgetOverErr{}

// pausableBudget is context.WithTimeout that stops counting while the jobCtl of the context says the call waits in the local queue.
type pausableBudget struct {
	mu        sync.Mutex
	cancel    context.CancelCauseFunc
	timer     *time.Timer
	remaining time.Duration
	since     time.Time
	paused    bool
	done      bool
}

func (b *pausableBudget) arm() {
	b.since = time.Now()
	b.timer = time.AfterFunc(b.remaining, func() { b.cancel(errBudgetOver) })
}

func (b *pausableBudget) pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done || b.paused {
		return
	}
	b.paused = true
	b.timer.Stop()
	b.remaining = max(b.remaining-time.Since(b.since), time.Millisecond)
}

func (b *pausableBudget) resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done || !b.paused {
		return
	}
	b.paused = false
	b.arm()
}

// deadline is the time the budget would end at if it ran from now on (what a caller that looks at ctx.Deadline() sees: the time left, e.g. routedLocal's retry rule).
func (b *pausableBudget) deadline() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paused {
		return time.Now().Add(b.remaining)
	}
	return b.since.Add(b.remaining)
}

// budgetCtx is the context of a pausableBudget: Deadline reports the projected end.
type budgetCtx struct {
	context.Context
	b *pausableBudget
}

func (c budgetCtx) Deadline() (time.Time, bool) { return c.b.deadline(), true }

func (b *pausableBudget) stop() {
	b.mu.Lock()
	b.done = true
	if b.timer != nil {
		b.timer.Stop()
	}
	b.mu.Unlock()
}

// withPausableTimeout is context.WithTimeout(parent, d) whose clock stops while the call waits in the local queue (when parent carries a jobCtl; otherwise it is an ordinary timeout). When the
// budget runs out the context is cancelled with the cause errBudgetOver (context.Cause(ctx) satisfies errors.Is(.., context.DeadlineExceeded)).
func withPausableTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	b := &pausableBudget{cancel: cancel, remaining: d}
	b.mu.Lock()
	b.arm()
	b.mu.Unlock()
	jc := jobCtlOf(parent)
	if jc != nil {
		jc.addBudget(b)
	}
	return budgetCtx{Context: ctx, b: b}, func() {
		b.stop()
		if jc != nil {
			jc.dropBudget(b)
		}
		cancel(context.Canceled)
	}
}

// budgetEnded: the context ended because its budget (a timeout or a pausableBudget) ran out, not because the caller left.
func budgetEnded(ctx context.Context) bool {
	return ctx.Err() != nil && errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}

func (j *jobCtl) addBudget(b *pausableBudget) {
	j.mu.Lock()
	j.budgets = append(j.budgets, b)
	waiting := j.inQueue
	j.mu.Unlock()
	if waiting {
		b.pause()
	}
}

func (j *jobCtl) dropBudget(b *pausableBudget) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i, o := range j.budgets {
		if o == b {
			j.budgets = append(j.budgets[:i], j.budgets[i+1:]...)
			return
		}
	}
}

// queueEnter / queueLeave: the call starts / ends a wait for the slot: the budgets stop / run again and the time is added up (queueWaited).
func (j *jobCtl) queueEnter() {
	j.mu.Lock()
	j.inQueue, j.queueFrom = true, time.Now()
	bs := append([]*pausableBudget(nil), j.budgets...)
	j.mu.Unlock()
	for _, b := range bs {
		b.pause()
	}
}

func (j *jobCtl) queueLeave() {
	j.mu.Lock()
	if j.inQueue {
		j.queueWaited += time.Since(j.queueFrom)
	}
	j.inQueue = false
	bs := append([]*pausableBudget(nil), j.budgets...)
	j.mu.Unlock()
	for _, b := range bs {
		b.resume()
	}
}

// queueStats: the total time this job waited for the slot and what it waited for when its last wait was cut by the bound (the audit record).
func (j *jobCtl) queueStats() (waited time.Duration, timedOutFor string) {
	if j == nil {
		return 0, ""
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	w := j.queueWaited
	if j.inQueue {
		w += time.Since(j.queueFrom)
	}
	return w, j.queueTimedOutFor
}

// queueWaitErr: the text of the bounded wait that ended (errChatQueueWait), nil when no wait of this turn ran out. A turn whose wait ran out ends with this text: it is not taken over by another
// node (the question never started; a node that was avoided as too slow must not get it either).
func (j *jobCtl) queueWaitErr() error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.queueErr
}

// remoteQueue is the other half of the queue (2.0.141, lab build 19): a request that went to a PEER node waits there, in that node's queue (assistant_peer_queue.go), and the peer reports the wait
// as comment lines in the response stream (llm.Request.OnQueue). note is the hook for those reports: the first "waiting" report stops this turn's budgets exactly as a wait in this node's own queue does
// (queueEnter), shows "waiting for the local model" to the user and starts the bound of the wait (queueMax, 5 minutes): when it ends the request is cancelled with errChatQueueWait and queue_timeout
// is recorded (the text names node, the peer whose model was busy). "done" (the model took the request) or finish (the request ended) gives the budgets back and adds the time to queue_wait_s. cancel cancels the request's context.
func (j *jobCtl) remoteQueue(cancel context.CancelCauseFunc, node string) (note func(llm.QueueNote), finish func()) {
	var mu sync.Mutex
	var from time.Time
	var timer *time.Timer
	var what string
	pos := 0 // the place the peer reported last (jobs ahead, for the text of the bounded wait)
	waiting := false
	leave := func() { // mu held
		if !waiting {
			return
		}
		waiting = false
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		j.queueLeave()
		if j.onQueue != nil {
			j.onQueue(queueInfo{Done: true, Waited: time.Since(from)})
		}
	}
	note = func(n llm.QueueNote) {
		mu.Lock()
		defer mu.Unlock()
		if !n.Waiting {
			leave()
			return
		}
		what, pos = n.WaitingFor, n.Position
		if !waiting {
			waiting, from = true, time.Now()
			j.queueEnter()
			if j.queueMax > 0 {
				timer = time.AfterFunc(j.queueMax, func() {
					mu.Lock()
					defer mu.Unlock()
					if !waiting {
						return
					}
					qe := errChatQueueWait(time.Since(from), what, node, pos, j.admin)
					j.mu.Lock()
					j.queueTimedOutFor, j.queueErr = what, qe
					j.mu.Unlock()
					cancel(qe)
				})
			}
		}
		if j.onQueue != nil {
			j.onQueue(queueInfo{Position: n.Position, WaitingFor: n.WaitingFor, Waited: time.Since(from), Max: j.queueMax, Node: node})
		}
	}
	finish = func() {
		mu.Lock()
		leave()
		mu.Unlock()
	}
	return note, finish
}
