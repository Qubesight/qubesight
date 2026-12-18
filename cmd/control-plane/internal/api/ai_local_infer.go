// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Local model inference (2.0.124): for the embedded local model (llama-server, single slot, slow on CPU) there is NO TOTAL TIME LIMIT. Inference
// stops only (1) if the user gives up, (2) if the local server is not running (the health watcher gets no answer repeatedly), (3) if the administrator
// set an upper limit (Settings > Assistant "Local model wait limit"; unlimited by default) or (4) if the user says "show the rule-based result now".
// External providers keep their own time limits.
//
// Since the local slot is single, there is a PRIORITY QUEUE on this node: a user request (interactive) starts before a background job (sensitive data
// review, briefing, automatic evaluation, compliance summary, preparing an alarm explanation in advance). 2.0.139: a RUNNING background
// inference is cut when an interactive request joins the queue (context cancellation -> the HTTP request to the model server closes, llama-server
// abandons the generation) and the same request re-enters the queue with background priority; the user does not wait for the background job to finish. The queue is per node (each node uses its own assistant; if it goes to the peer's assistant, llama-server
// keeps the rest in its own queue).

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

const (
	localQueueMax          = 24                // maximum waiting inferences (above that: rejected with a clear message)
	localWatchEvery        = 15 * time.Second  // health watcher interval
	localWatchFails        = 4                 // consecutive unanswered probes (~1 min) -> "local model is not running"
	localWatchProbeTimeout = 5 * time.Second   // if inference eats the CPU the health endpoint answers late
	localIdleSleep         = 900 * time.Second // if llama-server stays idle this long it unloads the model from memory (--sleep-idle-seconds)
	localWakeShow          = 25 * time.Second  // the "model is being woken up" stage is shown for this long
	localWaitSettingKey    = "assistant_local_wait_minutes"
)

var (
	errLocalDown  = &locErr{tr: "yerel model çalışmıyor (sağlık denetimi yanıt vermedi)", en: "the local model is not running (the health check did not answer)", cause: errAssistantUnavailable}
	errLocalLimit = &locErr{tr: "yerel model bekleme sınırı doldu (Ayarlar → Asistan)", en: "the local model wait limit was reached (Settings → Assistant)", cause: errAssistantUnavailable}
	errRuleNow    = &locErr{tr: "kural tabanlı sonuç istendi", en: "the rule-based result was requested", cause: errAssistantUnavailable}
	errQueueFull  = &locErr{tr: "yerel model kuyruğu dolu; birkaç dakika sonra yeniden deneyin", en: "the local model queue is full; try again in a few minutes", cause: errAssistantUnavailable}
	// errPreempted: the background inference was cut to make room for a user request (localInfer re-queues it; it is returned to the caller only
	// if the retry limit is exceeded).
	errPreempted = &locErr{tr: "arka plan işi bir kullanıcı isteği için ertelendi", en: "the background job was set aside for a user request", cause: errAssistantUnavailable}
)

// localPreemptRetries: a background inference is cut and re-queued at most this many times; after that errPreempted is returned and the job is retried
// in its own loop (next round).
const localPreemptRetries = 50

// ---- context: priority and job control ----

type aiBackgroundKey struct{}

// withBackground puts the local inference in the context at background priority.
func withBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, aiBackgroundKey{}, true)
}

func isBackground(ctx context.Context) bool { return ctx.Value(aiBackgroundKey{}) != nil }

type jobCtlKey struct{}

type localHolderKey struct{}

// withLocalHolder labels the inference calls of a request (the AI job kind, "chat") so that a call that waits behind it can say what it waits for.
func withLocalHolder(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, localHolderKey{}, kind)
}

// holderClassOf maps the label of a running call to what the waiting user is told: summary (an AI job: investigate summary, alert explanation, ...), question (a chat/ask turn), background.
func holderClassOf(ctx context.Context) string {
	kind, _ := ctx.Value(localHolderKey{}).(string)
	switch kind {
	case "chat", "ask":
		return "question"
	case "peer": // an inference request that came from another node (assistant_peer_queue.go)
		return "request"
	case "":
		if isBackground(ctx) {
			return "background"
		}
		return "request"
	}
	return "summary"
}

// jobCtl is the local inference state of a running AI job (queue position, stage) and the user's "rule-based now" request.
type jobCtl struct {
	mu      sync.Mutex
	phase   string // "" | queued | waking | warming | running
	ticket  *lqTicket
	q       *localQueue
	runFrom time.Time
	ruleCh  chan struct{}
	ruleOn  bool
	waitPos func() int // the person's place in their own queue (before entering the local queue)
	// preWarm (R11-2): set when the job is created while the local model's prompt warm-up is running; until the job has a phase of its own it
	// reports "warming" instead of "running" (the question will wait for the warm-up). Cleared by the first phase the job sets itself.
	preWarm func() bool
	// D5 (assistant_chat_queue.go): a chat turn's view of its wait for the slot. queueMax bounds one wait (0 = unbounded, as for every other job); onQueue is called from the waiting call
	// itself with where it stands; budgets are the turn's own clocks, stopped while the call waits.
	queueMax         time.Duration
	onQueue          func(queueInfo)
	budgets          []*pausableBudget
	inQueue          bool
	queueFrom        time.Time
	queueWaited      time.Duration
	queueTimedOutFor string
	queueErr         error // the errChatQueueWait of that bounded wait: the text the turn ends with (never failed over, see runPlain)
	admin            bool  // the turn's user is an administrator: the queue texts point to the Running AI jobs screen (errChatQueueWait)
}

// markPreWarm: the job was created while the model warm-up runs (see preWarm).
func (j *jobCtl) markPreWarm(f func() bool) {
	j.mu.Lock()
	j.preWarm = f
	j.mu.Unlock()
}

func (j *jobCtl) setWaitPos(f func() int) {
	j.mu.Lock()
	j.waitPos = f
	j.mu.Unlock()
}

func newJobCtl() *jobCtl { return &jobCtl{ruleCh: make(chan struct{})} }

func withJobCtl(ctx context.Context, j *jobCtl) context.Context {
	return context.WithValue(ctx, jobCtlKey{}, j)
}

func jobCtlOf(ctx context.Context) *jobCtl {
	j, _ := ctx.Value(jobCtlKey{}).(*jobCtl)
	return j
}

func (j *jobCtl) setPhase(phase string) {
	if j == nil {
		return
	}
	j.mu.Lock()
	j.phase = phase
	j.preWarm = nil
	if phase == "running" || phase == "waking" {
		if j.runFrom.IsZero() {
			j.runFrom = time.Now()
		}
		j.ticket, j.q, j.waitPos = nil, nil, nil
	}
	j.mu.Unlock()
}

// ruleNow marks that the user wants the rule-based result (once).
func (j *jobCtl) ruleNow() {
	if j == nil {
		return
	}
	j.mu.Lock()
	if !j.ruleOn {
		j.ruleOn = true
		close(j.ruleCh)
	}
	j.mu.Unlock()
}

func (j *jobCtl) ruleRequested() bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.ruleOn
}

// jobLocal is the snapshot written to the job state.
type jobLocal struct {
	Phase    string
	Position int // position in the queue (1 = next); only queued
	RunSecs  int // since it started running (s)
	Local    bool
}

func (j *jobCtl) snapshot() jobLocal {
	if j == nil {
		return jobLocal{}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	out := jobLocal{Phase: j.phase, Local: j.phase != ""}
	if j.phase == "" && j.preWarm != nil && j.preWarm() {
		out.Phase, out.Local = "warming", true
	}
	if j.phase == "queued" && j.q != nil && j.ticket != nil {
		out.Position = j.q.position(j.ticket)
		// The slot is held by the prompt warm-up (after a provider switch, a restart, a new day): the question waits for it, and says so (R10-2).
		// This wins over "waking": the warm-up is what is being waited for, and it takes about a minute.
		if j.q.isWarmup() || (j.preWarm != nil && j.preWarm()) {
			out.Phase, out.Position = "warming", 0
		} else if j.q.isWaking() {
			// A queued job that is waiting while the model is being woken (warm-up call) shows "waking up", not "queued" (L9).
			out.Phase, out.Position = "waking", 0
		}
	} else if j.phase == "queued" && j.waitPos != nil {
		out.Position = j.waitPos()
	}
	// R11-1: after "Show the rule-based result now" the model wait is over for this job (the queue ticket and the model call are given up on the
	// request), so the job says the rule-based result is being prepared, whatever the queue or the warm-up behind it are doing.
	if j.ruleOn && out.Phase != "" {
		out.Phase, out.Position = "rule", 0
	}
	if !j.runFrom.IsZero() && (j.phase == "running" || j.phase == "waking") {
		out.RunSecs = int(time.Since(j.runFrom).Seconds())
	}
	return out
}

// ---- priority queue ----

type lqTicket struct {
	job     *localJob
	bg      bool
	seq     uint64
	ch      chan struct{}
	granted bool
}

type localQueue struct {
	mu      sync.Mutex
	busy    bool
	seq     uint64
	wait    []*lqTicket
	jobs    []*localJob // the registry (ai_local_jobs.go): every call that holds or waits for the slot
	lastUse time.Time
	warmup  bool // the slot is held by the prompt warm-up (assistant_warm.go), not by a user's question
	waking  bool // the model sleeping while idle is being woken for inference (including the warm-up call at page open)

	// Cut (2.0.139): if the job holding the slot is a background job, runBg; when inference starts localInfer registers runStop (context cancellation).
	runBg     bool
	runStop   func()
	holder    string // what the running call is (holderClass), "" = unknown
	preempted uint64 // number of background inferences cut on this node (status screen and tests)
}

// preemptLocked: cuts the background inference if a background job holds the slot and an interactive request is waiting. Called while holding q.mu.
func (q *localQueue) preemptLocked() {
	if !q.busy || !q.runBg || q.runStop == nil {
		return
	}
	for _, t := range q.wait {
		if !t.bg {
			stop := q.runStop
			q.runStop = nil // bir kez
			q.preempted++
			stop()
			return
		}
	}
}

// setRunning: localInfer calls it when starting inference (if bg, the cut function is registered; if a user request is waiting at that moment, it is cut immediately).
func (q *localQueue) setRunning(bg bool, stop func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.runBg = bg
	if bg {
		q.runStop = stop
		q.preemptLocked()
	} else {
		q.runStop = nil
	}
}

// setHolder: localInfer says what the call that now runs is (see holderClassOf).
func (q *localQueue) setHolder(h string) {
	q.mu.Lock()
	q.holder = h
	q.mu.Unlock()
}

// holderClass: what the slot is held for now, for the waiting turn's text: warmup | waking | the running call's class | request.
func (q *localQueue) holderClass() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.warmup:
		return "warmup"
	case q.holder != "": // the call that runs (it is "waking" the model only for its first seconds)
		return q.holder
	case q.waking:
		return "waking"
	case q.runBg:
		return "background"
	}
	return "request"
}

func (q *localQueue) preemptCount() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.preempted
}

func (q *localQueue) setWaking(v bool) {
	q.mu.Lock()
	q.waking = v
	q.mu.Unlock()
}

func (q *localQueue) setWarmup(v bool) {
	q.mu.Lock()
	q.warmup = v
	q.mu.Unlock()
}

func (q *localQueue) isWarmup() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.warmup
}

func (q *localQueue) isWaking() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.waking
}

func (q *localQueue) less(a, b *lqTicket) bool {
	if a.bg != b.bg {
		return !a.bg
	}
	return a.seq < b.seq
}

// position: the position among the waiting (1 = next).
func (q *localQueue) position(t *lqTicket) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 1
	for _, o := range q.wait {
		if o != t && q.less(o, t) {
			n++
		}
	}
	return n
}

func (q *localQueue) waiting() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.wait)
}

func (q *localQueue) full() bool { return q.waiting() >= localQueueMax }

// acquire takes the slot: immediately if free, otherwise in order by priority. The returned function releases the slot.
func (q *localQueue) acquire(ctx context.Context, bg bool, jc *jobCtl) (func(), error) {
	rel, _, err := q.acquireJob(ctx, bg, jc)
	return rel, err
}

// acquireJob is acquire that also returns the registry entry of the call (ai_local_jobs.go).
func (q *localQueue) acquireJob(ctx context.Context, bg bool, jc *jobCtl) (func(), *localJob, error) {
	job := newLocalJob(ctx, bg)
	q.mu.Lock()
	if !q.busy && len(q.wait) == 0 {
		q.busy, q.runBg, q.runStop = true, bg, nil
		job.startedAt = time.Now()
		q.jobEnterLocked(job)
		q.mu.Unlock()
		return func() { q.releaseJob(job) }, job, nil
	}
	if len(q.wait) >= localQueueMax {
		q.mu.Unlock()
		return nil, nil, errQueueFull
	}
	q.seq++
	t := &lqTicket{bg: bg, seq: q.seq, ch: make(chan struct{}), job: job}
	job.ticket = t
	q.wait = append(q.wait, t)
	q.jobEnterLocked(job)
	if !bg {
		q.preemptLocked() // a running background inference, if any, is cut; when the slot is released this request takes it first
	}
	q.mu.Unlock()
	if jc != nil {
		jc.mu.Lock()
		jc.phase, jc.ticket, jc.q = "queued", t, q
		jc.mu.Unlock()
	}
	var ruleCh <-chan struct{}
	var tick, limit <-chan time.Time
	var started time.Time
	if jc != nil {
		ruleCh = jc.ruleCh
		started = time.Now()
		jc.queueEnter()
		defer jc.queueLeave()
		if jc.onQueue != nil {
			tk := time.NewTicker(chatQueueEventEvery)
			defer tk.Stop()
			tick = tk.C
			defer func() { jc.onQueue(queueInfo{Done: true, Waited: time.Since(started)}) }()
		}
		if jc.queueMax > 0 {
			lt := time.NewTimer(jc.queueMax)
			defer lt.Stop()
			limit = lt.C
		}
	}
	report := func() {
		if jc == nil || jc.onQueue == nil {
			return
		}
		node := ""
		if assistantClusterMode() {
			node = assistantSelfNode()
		}
		jc.onQueue(queueInfo{Position: q.position(t), WaitingFor: q.holderClass(), Waited: time.Since(started), Max: jc.queueMax, Node: node})
	}
	report()
	var cause error
wait:
	for {
		select {
		case <-t.ch:
			return func() { q.releaseJob(job) }, job, nil
		case <-ctx.Done():
			cause = ctx.Err()
			break wait
		case <-ruleCh: // "rule-based now" while waiting in the queue
			cause = errRuleNow
			break wait
		case <-job.stopCh: // an administrator removed the job from the queue (ai_local_jobs.go stopJob)
			q.mu.Lock()
			by := job.stopBy
			q.mu.Unlock()
			cause = newAdminStop(by)
			break wait
		case <-limit: // the bounded wait of a chat turn is over
			what := q.holderClass()
			node := ""
			if assistantClusterMode() {
				node = assistantSelfNode()
			}
			cause = errChatQueueWait(time.Since(started), what, node, q.position(t), jc.admin)
			jc.mu.Lock()
			jc.queueTimedOutFor, jc.queueErr = what, cause
			jc.mu.Unlock()
			break wait
		case <-tick:
			report()
		}
	}
	q.mu.Lock()
	if t.granted { // the slot was given at exactly this moment: give it back
		q.mu.Unlock()
		q.releaseJob(job)
		return nil, nil, cause
	}
	for i, o := range q.wait {
		if o == t {
			q.wait = append(q.wait[:i], q.wait[i+1:]...)
			break
		}
	}
	q.jobDropLocked(job)
	q.mu.Unlock()
	return nil, nil, cause
}

func (q *localQueue) release() { q.releaseJob(nil) }

// releaseJob frees the slot (job: the registry entry of the call that held it, removed in the same step so that the list never shows two running jobs) and hands it to the next in line.
func (q *localQueue) releaseJob(job *localJob) {
	q.mu.Lock()
	q.jobDropLocked(job)
	q.busy, q.runBg, q.runStop, q.holder = false, false, nil, ""
	q.lastUse = time.Now()
	if len(q.wait) > 0 {
		best := 0
		for i := 1; i < len(q.wait); i++ {
			if q.less(q.wait[i], q.wait[best]) {
				best = i
			}
		}
		t := q.wait[best]
		q.wait = append(q.wait[:best], q.wait[best+1:]...)
		t.granted, q.busy, q.runBg = true, true, t.bg
		if t.job != nil {
			t.job.startedAt = time.Now()
		}
		close(t.ch)
	}
	q.mu.Unlock()
}

// ---- wait limit setting ----

// localWaitChoices: the allowed values (minutes; 0 = unlimited).
var localWaitChoices = []int{0, 10, 30, 60}

func validLocalWait(m int) bool {
	for _, c := range localWaitChoices {
		if c == m {
			return true
		}
	}
	return false
}

// localWaitMinutes gives the saved upper limit (minutes); 0 (unlimited) if absent/invalid. 15 s cache.
func (s *AssistantService) localWaitMinutes(ctx context.Context) int {
	s.lw.mu.Lock()
	if time.Since(s.lw.at) < 15*time.Second {
		m := s.lw.min
		s.lw.mu.Unlock()
		return m
	}
	s.lw.mu.Unlock()
	m := 0
	if db := s.db(); db != nil {
		var raw string
		err := db.QueryRowContext(ctx, `SELECT value::text FROM system_settings WHERE key = $1`, localWaitSettingKey).Scan(&raw)
		if err == nil {
			if v, perr := strconv.Atoi(trimQuotes(raw)); perr == nil && validLocalWait(v) {
				m = v
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			s.lw.mu.Lock()
			m = s.lw.min // could not be read: keep the previous one
			s.lw.mu.Unlock()
		}
	}
	s.lw.mu.Lock()
	s.lw.min, s.lw.at = m, time.Now()
	s.lw.mu.Unlock()
	return m
}

func trimQuotes(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func (s *AssistantService) setLocalWaitMinutes(ctx context.Context, m int) error {
	db := s.db()
	if db == nil {
		return errNoDB
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, to_jsonb($2::int), NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, localWaitSettingKey, m); err != nil {
		return err
	}
	s.lw.mu.Lock()
	s.lw.min, s.lw.at = m, time.Now()
	s.lw.mu.Unlock()
	return nil
}

type localWaitState struct {
	mu  sync.Mutex
	min int
	at  time.Time
}

// ---- inference ----

// localInfer queues a local model call and runs it without a total time limit; it is stopped only for the reasons above.
// If a background call is cut for a user request (errPreempted), the same call re-enters the queue (at most localPreemptRetries times).
func (s *AssistantService) localInfer(ctx context.Context, run func(ctx context.Context) (llm.Response, error)) (llm.Response, error) {
	if !isBackground(ctx) {
		return s.localInferOnce(ctx, run)
	}
	for attempt := 0; ; attempt++ {
		resp, err := s.localInferOnce(ctx, run)
		if !errors.Is(err, errPreempted) || ctx.Err() != nil || attempt >= localPreemptRetries {
			return resp, err
		}
	}
}

func (s *AssistantService) localInferOnce(ctx context.Context, run func(ctx context.Context) (llm.Response, error)) (llm.Response, error) {
	jc := jobCtlOf(ctx)
	if jc.ruleRequested() {
		return llm.Response{}, errRuleNow
	}
	release, job, err := s.lq.acquireJob(ctx, isBackground(ctx), jc)
	if err != nil {
		return llm.Response{}, err
	}
	defer release()
	s.noteHot(chatPrefixKeyOf(ctx)) // which prompt prefix the slot holds from now on ("" for any job that is not a chat turn)
	if isWarmup(ctx) {
		s.lq.setWarmup(true)
		defer s.lq.setWarmup(false)
	}

	ictx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	s.lq.bindRun(job, func(err error) { cancel(err) }) // the administrator's stop cancels the model request (ai_local_jobs.go)
	{
		s.lq.mu.Lock()
		idle := s.lq.lastUse.IsZero() || time.Since(s.lq.lastUse) > localIdleSleep
		s.lq.mu.Unlock()
		if idle { // even if it is a warm-up call, waiting jobs show "waking"
			s.lq.setWaking(true)
			wt := time.AfterFunc(localWakeShow, func() { s.lq.setWaking(false) })
			defer func() { wt.Stop(); s.lq.setWaking(false) }()
		}
	}
	if jc != nil {
		if jc.ruleRequested() {
			return llm.Response{}, errRuleNow
		}
		s.lq.mu.Lock()
		idle := s.lq.lastUse.IsZero() || time.Since(s.lq.lastUse) > localIdleSleep
		s.lq.mu.Unlock()
		if idle {
			jc.setPhase("waking")
			t := time.AfterFunc(localWakeShow, func() { jc.setPhase("running") })
			defer t.Stop()
		} else {
			jc.setPhase("running")
		}
		go func() {
			select {
			case <-jc.ruleCh:
				cancel(errRuleNow)
			case <-ictx.Done():
			}
		}()
	}
	if m := s.localWaitMinutes(ctx); m > 0 {
		unit := s.waitUnit
		if unit <= 0 {
			unit = time.Minute
		}
		t := time.AfterFunc(time.Duration(m)*unit, func() { cancel(errLocalLimit) })
		defer t.Stop()
	}
	ep := s.endpoint(ctx)
	if ep.Via == "peer" {
		s.lq.setRoute(job, ep.Node)
	}
	key := s.loadSettings(ctx).Key
	go s.watchLocal(ictx, cancel, ep, key)
	s.lq.setRunning(isBackground(ctx), func() { cancel(errPreempted) })
	s.lq.setHolder(holderClassOf(ctx))

	resp, err := run(ictx)
	if err != nil && ctx.Err() == nil {
		if c := context.Cause(ictx); c != nil && !errors.Is(c, context.Canceled) {
			return resp, c
		}
	}
	return resp, err
}

// watchLocal probes the local server's health endpoint during inference; if no answer comes localWatchFails times in a row it cuts the inference.
// A 503 ("model loading") response shows the server is alive: not counted.
func (s *AssistantService) watchLocal(ctx context.Context, cancel context.CancelCauseFunc, ep assistantEndpoint, key string) {
	every, fails := s.watchEvery, s.watchFails
	if every <= 0 {
		every = localWatchEvery
	}
	if fails <= 0 {
		fails = localWatchFails
	}
	probe := s.watchProbe
	if probe == nil {
		probe = localHealthAlive
	}
	bad := 0
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
		if probe(ctx, ep.Base, ep.Client, key) {
			bad = 0
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if bad++; bad >= fails {
			cancel(errLocalDown)
			return
		}
	}
}

// localHealthAlive: the server is alive if it gives any HTTP response (200 ready, 503 loading).
func localHealthAlive(ctx context.Context, base string, c *http.Client, key string) bool {
	cctx, cancel := context.WithTimeout(ctx, localWatchProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return true // the address could not be built: the watcher does not decide
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

// queuedLocal ties the calls that go directly to the local provider (those that skip completeWith) to the priority queue and the health watcher.
type queuedLocal struct {
	llm.Provider
	s *AssistantService
}

func (q queuedLocal) Chat(ctx context.Context, req llm.Request) (llm.Response, error) {
	return q.s.localInfer(ctx, func(ictx context.Context) (llm.Response, error) { return q.Provider.Chat(ictx, req) })
}
