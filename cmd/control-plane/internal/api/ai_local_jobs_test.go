// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/llm"
)

// startWaiter queues one acquire in the background and returns its result channel; it returns when the job is visible in the registry.
type waiterResult struct {
	release func()
	err     error
}

func startWaiter(t *testing.T, q *localQueue, ctx context.Context, bg bool) <-chan waiterResult {
	t.Helper()
	n := len(q.snapshotJobs("", false))
	out := make(chan waiterResult, 1)
	go func() {
		rel, _, err := q.acquireJob(ctx, bg, nil)
		out <- waiterResult{rel, err}
	}()
	waitCond(t, func() bool { return len(q.snapshotJobs("", false)) == n+1 })
	return out
}

func metaCtx(kind, user string) context.Context {
	return withJobMeta(context.Background(), localJobMeta{Kind: kind, User: user})
}

// Lifecycle: a job is listed from the moment it enters the queue until it ends; the running one first, the waiting ones in the order the queue serves them; a stop of a WAITING job
// removes it at once, the ones behind it move up (FIFO positions), and its call gets the administrator's fixed text.
func TestJobRegistryLifecycleAndPositionsAfterARemoval(t *testing.T) {
	q := &localQueue{}
	rel1, job1, err := q.acquireJob(metaCtx(jobKindQuestion, "ana"), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v := q.snapshotJobs("node-1", true); len(v) != 1 || v[0].State != "running" || v[0].Kind != jobKindQuestion || v[0].User != "ana" || v[0].Node != "node-1" || v[0].StartedAt == nil {
		t.Fatalf("running job: %+v", v)
	}
	w2 := startWaiter(t, q, metaCtx(jobKindInvestigate, "bob"), false)
	w3 := startWaiter(t, q, metaCtx(jobKindAlertExplain, "cem"), false)
	w4 := startWaiter(t, q, metaCtx(jobKindBriefing, ""), true)
	v := q.snapshotJobs("", true)
	if len(v) != 4 || v[0].State != "running" {
		t.Fatalf("%+v", v)
	}
	wantOrder := []string{"bob", "cem", ""}
	for i, want := range wantOrder {
		j := v[i+1]
		if j.State != "waiting" || j.Position != i+1 || j.Ahead != i+1 || j.User != want {
			t.Fatalf("waiting %d: %+v", i, j)
		}
	}
	if !v[3].Background || v[3].User != "" || v[3].Kind != jobKindBriefing {
		t.Fatalf("a background job has no user: %+v", v[3])
	}
	// stop the first waiting job (bob)
	res, view := q.stopJob(v[1].ID, "root", "")
	if res != stopWaiting || view.User != "bob" {
		t.Fatalf("stop waiting: %v %+v", res, view)
	}
	r2 := <-w2
	var se *adminStopErr
	if !errors.As(r2.err, &se) || se.By != "root" || r2.release != nil {
		t.Fatalf("the stopped call must end with the administrator's text: %v", r2.err)
	}
	if got := locOfErr(r2.err); got.EN != "stopped by an administrator (root)" || !strings.Contains(got.TR, "(root)") || !errors.Is(r2.err, errAssistantUnavailable) {
		t.Fatalf("text %+v", got)
	}
	v = q.snapshotJobs("", true)
	if len(v) != 3 || v[1].User != "cem" || v[1].Position != 1 || v[2].Kind != jobKindBriefing || v[2].Position != 2 {
		t.Fatalf("after the removal cem moves up: %+v", v)
	}
	// a stop of a job that is gone
	if res, _ := q.stopJob(view.ID, "root", ""); res != stopNotFound {
		t.Fatalf("second stop: %v", res)
	}
	// the end of the running job hands the slot over; the list never shows two running jobs
	rel1()
	_ = job1
	r3 := <-w3
	if r3.err != nil {
		t.Fatal(r3.err)
	}
	v = q.snapshotJobs("", true)
	if len(v) != 2 || v[0].User != "cem" || v[0].State != "running" || v[1].State != "waiting" {
		t.Fatalf("%+v", v)
	}
	r3.release()
	r4 := <-w4
	if r4.err != nil {
		t.Fatal(r4.err)
	}
	r4.release()
	if v := q.snapshotJobs("", true); len(v) != 0 {
		t.Fatalf("the registry must be empty at the end: %+v", v)
	}
}

// A waiting job that gives up on its own (its context ends) also leaves the registry.
func TestJobRegistryDropsAWaitingJobWhoseCallerLeft(t *testing.T) {
	q := &localQueue{}
	rel, _, _ := q.acquireJob(context.Background(), false, nil)
	defer rel()
	ctx, cancel := context.WithCancel(metaCtx(jobKindQuestion, "ana"))
	w := startWaiter(t, q, ctx, false)
	cancel()
	if r := <-w; r.err == nil {
		t.Fatal("expected the context error")
	}
	if v := q.snapshotJobs("", false); len(v) != 1 {
		t.Fatalf("%+v", v)
	}
}

// Stop while RUNNING: the context of the model request is cancelled (the upstream HTTP request closes), the call returns the administrator's text, never a cancel or timeout text, and the slot is free.
func TestStopRunningJobCancelsTheModelRequestAndReturnsTheFixedText(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	ctx := withJobMeta(withJobCtl(context.Background(), newJobCtl()), localJobMeta{Kind: jobKindInvestigate, User: "ana", Label: "u-17"})
	errc := make(chan error, 1)
	go func() { _, _, err := s.completeWith(ctx, chatReq(), nil, true); errc <- err }()
	waitCond(t, func() bool { return f.inflight.Load() == 1 })
	v := s.lq.snapshotJobs("n1", false)
	if len(v) != 1 || v[0].State != "running" || v[0].Kind != jobKindInvestigate || v[0].Label != "u-17" || v[0].User != "ana" || !v[0].Stoppable {
		t.Fatalf("%+v", v)
	}
	if res, _ := s.stopLocalJob(v[0].ID, "root"); res != stopRunning {
		t.Fatalf("stop: %v", res)
	}
	select {
	case err := <-errc:
		var se *adminStopErr
		if !errors.As(err, &se) || se.By != "root" {
			t.Fatalf("got %v", err)
		}
		if got := locOfErr(err); got.EN != "stopped by an administrator (root)" {
			t.Fatalf("text %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stopped call did not return")
	}
	waitCond(t, func() bool { return f.upCancel.Load() == 1 }) // the request to the model server was really closed
	waitCond(t, func() bool { return len(s.lq.snapshotJobs("", false)) == 0 && s.lq.idle() })
}

// A stop that arrives before the running call has registered how it is cancelled is carried out as soon as it does (no lost stop).
func TestStopBetweenGrantAndBindIsNotLost(t *testing.T) {
	q := &localQueue{}
	rel, job, _ := q.acquireJob(metaCtx(jobKindInvestigate, "ana"), false, nil)
	defer rel()
	if res, _ := q.stopJob(job.id, "root", ""); res != stopRunning {
		t.Fatal(res)
	}
	got := make(chan error, 1)
	q.bindRun(job, func(err error) { got <- err })
	select {
	case err := <-got:
		var se *adminStopErr
		if !errors.As(err, &se) || se.By != "root" {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("the stop was lost")
	}
}

// The product's own upkeep of the model is listed but cannot be stopped: a cut model check would record a false "failed" verdict, a cut warm-up starts again within a minute.
func TestMaintenanceJobsAreListedButNotStoppable(t *testing.T) {
	for _, kind := range []string{jobKindWarmup, jobKindChatWarm, jobKindModelCheck, jobKindSpeedProbe} {
		q := &localQueue{}
		rel, ok := q.tryAcquireAs(true, kind)
		if !ok {
			t.Fatal("slot")
		}
		v := q.snapshotJobs("", false)
		if len(v) != 1 || v[0].Stoppable || v[0].NoStop != "maintenance" {
			t.Fatalf("%s: %+v", kind, v)
		}
		if res, _ := q.stopJob(v[0].ID, "root", ""); res != stopNotAllowed {
			t.Fatalf("%s: %v", kind, res)
		}
		if v := q.snapshotJobs("", false); len(v) != 1 {
			t.Fatalf("%s: the job must stay: %+v", kind, v)
		}
		rel()
	}
	// the kind of a warm-up call comes from the code that marks it
	if m := resolveJobMeta(withWarmup(context.Background())); m.Kind != jobKindWarmup {
		t.Fatalf("%+v", m)
	}
	if m := resolveJobMeta(withBackgroundJob(context.Background(), jobKindModelCheck)); m.Kind != jobKindModelCheck {
		t.Fatalf("%+v", m)
	}
	if m := resolveJobMeta(withBackground(context.Background())); m.Kind != jobKindBackground {
		t.Fatalf("%+v", m)
	}
	if m := resolveJobMeta(withLocalHolder(context.Background(), "chat")); m.Kind != jobKindQuestion {
		t.Fatalf("%+v", m)
	}
}

// The question text of a turn is only the audit log's masked, shortened form; the list leaves it out unless the caller asks for the administrator view.
func TestListCarriesNoQuestionTextUnlessTheAdministratorViewIsAsked(t *testing.T) {
	q := &localQueue{}
	text := trunc(auditQuestionText("show 'secret-value' for ali@example.com 12345678901"), jobsTextMax)
	rel, _, _ := q.acquireJob(withJobMeta(context.Background(), localJobMeta{Kind: jobKindQuestion, User: "ana", Text: text}), false, nil)
	defer rel()
	if v := q.snapshotJobs("", false); v[0].Text != "" {
		t.Fatalf("leaked: %+v", v[0])
	}
	adm := q.snapshotJobs("", true)[0]
	if adm.Text == "" || strings.Contains(adm.Text, "secret-value") || strings.Contains(adm.Text, "ali@example.com") || strings.Contains(adm.Text, "12345678901") || len([]rune(adm.Text)) > jobsTextMax {
		t.Fatalf("the administrator view must carry only the masked text: %q", adm.Text)
	}
	b, _ := json.Marshal(q.snapshotJobs("", false))
	if strings.Contains(string(b), "secret") {
		t.Fatalf("%s", b)
	}
}

// ---- who asked, across nodes ----

func peerPostAs(s *AssistantService, body string, hdr map[string]string) (*httptest.ResponseRecorder, chan struct{}) {
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/peer/v1/chat/completions", bytes.NewReader([]byte(body)))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	go func() {
		defer close(done)
		s.servePeerInfer(rec, r, []byte(body), "/v1/chat/completions")
	}()
	return rec, done
}

// A request from another node is listed with the asking node, the user and the kind the asker reported; an older node that sends nothing is "a request from another node" without names.
func TestPeerRequestIsListedWithTheAskingNodeAndUser(t *testing.T) {
	fastQueueEvents(t)
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	release := holdSlot(t, s, "investigate")
	defer release()
	qctx := withJobMeta(context.Background(), localJobMeta{Kind: jobKindQuestion, User: "ayşe öz"})
	t.Setenv("QUBESIGHT_NODE_NAME", "node-2")
	hdr := peerAskerHeaders(qctx)
	_, done1 := peerPostAs(s, `{"stream":true,"messages":[]}`, hdr)
	waitCond(t, func() bool { return s.lq.waiting() == 1 })
	_, done2 := peerPostAs(s, `{"messages":[]}`, nil) // an older node
	waitCond(t, func() bool { return s.lq.waiting() == 2 })
	v := s.lq.snapshotJobs("node-1", true)
	if len(v) != 3 {
		t.Fatalf("%+v", v)
	}
	a, b := v[1], v[2]
	if a.Kind != jobKindPeer || a.FromNode != "node-2" || a.User != "ayşe öz" || a.Via != jobKindQuestion || a.Text != "" || !a.Stoppable {
		t.Fatalf("peer request: %+v", a)
	}
	if b.Kind != jobKindPeer || b.FromNode != "" || b.User != "" || b.Via != "" {
		t.Fatalf("a request of an older node carries no names: %+v", b)
	}
	// stopping the waiting streamed request ends the asker's stream with the stop line
	res, _ := s.stopLocalJob(a.ID, "root")
	if res != stopWaiting {
		t.Fatal(res)
	}
	<-done1
	// (a streamed request that waited had the head written, so the stop is a comment line)
	res, _ = s.stopLocalJob(b.ID, "root")
	if res != stopWaiting {
		t.Fatal(res)
	}
	<-done2
}

// A waiting request of a peer that is stopped: the streamed request gets the stop line (and the asker's turn ends with the fixed text); the plain one a 409 the asker reads as the same stop.
func TestPeerRequestStoppedWhileWaitingTellsTheAskingNode(t *testing.T) {
	fastQueueEvents(t)
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	release := holdSlot(t, s, "investigate")
	defer release()
	recS, doneS := peerPostAs(s, `{"stream":true,"messages":[]}`, nil)
	waitCond(t, func() bool { return s.lq.waiting() == 1 })
	recP, doneP := peerPostAs(s, `{"messages":[]}`, nil)
	waitCond(t, func() bool { return s.lq.waiting() == 2 })
	for _, j := range s.lq.snapshotJobs("", false)[1:] {
		if res, _ := s.stopLocalJob(j.ID, "root"); res != stopWaiting {
			t.Fatal(res)
		}
	}
	<-doneS
	<-doneP
	if body := recS.Body.String(); recS.Code != 200 || !strings.Contains(body, ": qs-queue stopped root") {
		t.Fatalf("streamed: %d %q", recS.Code, body)
	}
	if recP.Code != http.StatusConflict || !strings.Contains(recP.Body.String(), peerStopPrefix+"root") {
		t.Fatalf("plain: %d %q", recP.Code, recP.Body.String())
	}
	if f.chatHits.Load() != 0 {
		t.Fatal("a stopped request must never reach the model")
	}
	// what the asking node does with both answers
	var se *adminStopErr
	if err := peerStopOf(&llm.StoppedError{By: "root"}); !errors.As(err, &se) || se.By != "root" {
		t.Fatal(err)
	}
	if err := peerStopOf(&llm.HTTPError{Status: 409, Body: peerStopPrefix + "root"}); !errors.As(err, &se) || se.By != "root" {
		t.Fatal(err)
	}
	other := &llm.HTTPError{Status: 409, Body: "conflict"}
	if peerStopOf(other) != error(other) {
		t.Fatal("another 409 must stay as it is")
	}
}

// A stop while the peer request RUNS: the answer is cut and the stream says why; the model request is closed.
func TestPeerRequestStoppedWhileRunningTellsTheAskingNode(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	rec, done := peerPostAs(s, `{"stream":true,"messages":[]}`, nil)
	waitCond(t, func() bool { return f.inflight.Load() == 1 })
	v := s.lq.snapshotJobs("", false)
	if len(v) != 1 || v[0].Kind != jobKindPeer || v[0].State != "running" {
		t.Fatalf("%+v", v)
	}
	if res, _ := s.stopLocalJob(v[0].ID, "root"); res != stopRunning {
		t.Fatal(res)
	}
	<-done
	// the model had not answered yet, so the head was not written: a 409 the asker reads as the same stop (had it begun to stream, the stop line ends the stream)
	if body := rec.Body.String(); rec.Code != http.StatusConflict || !strings.Contains(body, peerStopPrefix+"root") {
		t.Fatalf("%d %q", rec.Code, body)
	}
	waitCond(t, func() bool { return f.upCancel.Load() == 1 })
}

// The headers are ASCII-safe and bounded; a hostile value cannot carry control characters.
func TestPeerAskerHeadersAreSafe(t *testing.T) {
	t.Setenv("QUBESIGHT_NODE_NAME", "node-2")
	h := peerAskerHeaders(withJobMeta(context.Background(), localJobMeta{Kind: jobKindInvestigate, User: "a\r\nX-Evil: 1" + strings.Repeat("z", 200)}))
	for k, v := range h {
		if strings.ContainsAny(v, "\r\n ") || len(v) > 400 {
			t.Fatalf("%s=%q", k, v)
		}
	}
	m := peerMetaFrom(func(k string) string { return h[k] })
	if m.Node != "node-2" || m.Via != jobKindInvestigate || strings.ContainsAny(m.User, "\r\n") || len([]rune(m.User)) > 64 {
		t.Fatalf("%+v", m)
	}
}

// ---- the administrator API ----

func jobsMux(t *testing.T, s *AssistantService) (*http.ServeMux, func() map[string]map[string]any) {
	t.Helper()
	a := &Assurance{Audit: NewAuditService(func() *sql.DB { return nil }), Assistant: s}
	events := make(chan AuditEvent, 64)
	a.Audit.queue = events
	audit := func() map[string]map[string]any {
		out := map[string]map[string]any{}
		for {
			select {
			case e := <-events:
				out[e.Action+"/"+e.Outcome] = e.Details
			default:
				return out
			}
		}
	}
	mux := http.NewServeMux()
	a.registerAssistantJobRoutes(mux, capabilities.DefaultRegistry())
	return mux, audit
}

func jobsDo(mux *http.ServeMux, u *auth.User, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r = r.WithContext(auth.ContextWithUser(r.Context(), u))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	return rec
}

func TestJobsAPIIsAdministratorOnlyAndStopIsAudited(t *testing.T) {
	s := NewAssistantService(nil)
	mux, audit := jobsMux(t, s)
	root := &auth.User{ID: "1", Username: "root", Role: auth.RoleAdmin}
	rel, _, _ := s.lq.acquireJob(withJobMeta(context.Background(), localJobMeta{Kind: jobKindQuestion, User: "ana", Text: "açık alarmlar ?"}), false, nil)
	defer rel()
	w := startWaiter(t, &s.lq, withJobMeta(context.Background(), localJobMeta{Kind: jobKindInvestigate, User: "bob", Label: "u-9"}), false)
	list := s.lq.snapshotJobs("", false)
	waitID := list[1].ID

	for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleAuditor, auth.RoleDBA, auth.RoleAccessManager} {
		u := &auth.User{ID: "2", Username: "x", Role: role}
		for _, c := range [][3]string{{"GET", "/api/v1/admin/assistant/jobs", ""}, {"POST", "/api/v1/admin/assistant/jobs/" + waitID + "/stop", "{}"}} {
			if rec := jobsDo(mux, u, c[0], c[1], c[2]); rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s as %s: %d %s", c[0], c[1], role, rec.Code, rec.Body.String())
			}
		}
	}
	if len(s.lq.snapshotJobs("", false)) != 2 {
		t.Fatal("a refused stop must change nothing")
	}
	rec := jobsDo(mux, root, "GET", "/api/v1/admin/assistant/jobs", "")
	var got AssistantJobsResponse
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Nodes) != 1 || len(got.Nodes[0].Jobs) != 2 || !got.Nodes[0].Self || !got.Nodes[0].Reachable ||
		got.Nodes[0].Jobs[0].Text != "açık alarmlar ?" || got.Engine != "local" || got.QueueMax != localQueueMax {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rec := jobsDo(mux, root, "POST", "/api/v1/admin/assistant/jobs/lj_nope/stop", "{}"); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
	rec = jobsDo(mux, root, "POST", "/api/v1/admin/assistant/jobs/"+waitID+"/stop", `{}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"result":"waiting"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if r := <-w; r.err == nil {
		t.Fatal("the stopped call must fail")
	}
	d := audit()["assistant_job_stopped/success"]
	if d["kind"] != jobKindInvestigate || d["job_user"] != "bob" || d["state"] != "waiting" || d["job_id"] != waitID || d["waited_seconds"] == nil || d["running_seconds"] == nil || d["label"] != "u-9" {
		t.Fatalf("audit: %v", d)
	}
	for k, v := range d {
		if str, ok := v.(string); ok && strings.Contains(str, "alarmlar") {
			t.Fatalf("the audit record must not carry a question text: %s=%q", k, str)
		}
	}
	// a maintenance step cannot be stopped: 409, and nothing is audited
	rel()
	rel3, _ := s.lq.tryAcquireAs(true, jobKindModelCheck)
	defer rel3()
	mc := s.lq.snapshotJobs("", false)[0]
	if rec := jobsDo(mux, root, "POST", "/api/v1/admin/assistant/jobs/"+mc.ID+"/stop", "{}"); rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if len(audit()) != 0 {
		t.Fatal("a refused stop is not a stop")
	}
}

// Stop on another node: the request goes to the node that holds the job (with the administrator's name), the list of a cluster shows every node and marks an unreachable one.
func TestJobsAPIClusterListAndStopForwardedToTheHoldingNode(t *testing.T) {
	// node 1 (the holder)
	n1 := NewAssistantService(nil)
	n1.settings, n1.loadedAt = assistantSettings{Key: "k"}, time.Now().Add(time.Hour)
	t.Setenv("QUBESIGHT_NODE_NAME", "node-1")
	rel, _, _ := n1.lq.acquireJob(withJobMeta(context.Background(), localJobMeta{Kind: jobKindQuestion, User: "ana"}), false, nil)
	defer rel()
	w := startWaiter(t, &n1.lq, withJobMeta(context.Background(), localJobMeta{Kind: jobKindSensReview}), true)
	peerMux := http.NewServeMux()
	peerMux.HandleFunc(AssistantPeerPrefix, n1.handlePeer)
	srv := httptest.NewServer(peerMux)
	defer srv.Close()

	// node 2 (the one the administrator talks to)
	n2 := NewAssistantService(nil)
	n2.settings, n2.loadedAt = assistantSettings{Key: "k"}, time.Now().Add(time.Hour)
	n2.jobsHTTP = srv.Client()
	n2.jobsPeersHook = func(context.Context) []jobsPeer {
		return []jobsPeer{{Name: "node-1", Base: srv.URL + strings.TrimSuffix(AssistantPeerPrefix, "/")}, {Name: "node-3", Base: "http://127.0.0.1:1" + strings.TrimSuffix(AssistantPeerPrefix, "/")}}
	}
	old := assistantJobsPeerTimeout
	assistantJobsPeerTimeout = 500 * time.Millisecond
	defer func() { assistantJobsPeerTimeout = old }()
	t.Setenv("QUBESIGHT_NODE_NAME", "node-2")
	mux, audit := jobsMux(t, n2)
	root := &auth.User{ID: "1", Username: "root", Role: auth.RoleAdmin}

	rec := jobsDo(mux, root, "GET", "/api/v1/admin/assistant/jobs?cluster=1", "")
	var got AssistantJobsResponse
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Nodes) != 3 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got.Nodes[0].Node != "node-2" || !got.Nodes[0].Self || len(got.Nodes[0].Jobs) != 0 {
		t.Fatalf("self: %+v", got.Nodes[0])
	}
	if n := got.Nodes[1]; n.Node != "node-1" || !n.Reachable || len(n.Jobs) != 2 || n.Jobs[0].Node != "node-1" || n.Jobs[1].Kind != jobKindSensReview {
		t.Fatalf("node-1: %+v", n)
	}
	if n := got.Nodes[2]; n.Node != "node-3" || n.Reachable || n.Error == "" || n.ErrorEN == "" || n.Jobs == nil {
		t.Fatalf("an unreachable node is shown as unreachable, not hidden: %+v", n)
	}
	// without cluster=1 only this node
	rec = jobsDo(mux, root, "GET", "/api/v1/admin/assistant/jobs", "")
	got = AssistantJobsResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got.Nodes) != 1 {
		t.Fatalf("%+v", got)
	}
	// the stop goes to node 1
	id := got2ID(t, mux, root, "node-1", jobKindSensReview)
	rec = jobsDo(mux, root, "POST", "/api/v1/admin/assistant/jobs/"+id+"/stop", `{"node":"node-1"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"result":"waiting"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var se *adminStopErr
	if r := <-w; !errors.As(r.err, &se) || se.By != "root" {
		t.Fatalf("node 1's call must end with the administrator's name: %v", r.err)
	}
	if d := audit()["assistant_job_stopped/success"]; d["node"] != "node-1" || d["kind"] != jobKindSensReview {
		t.Fatalf("audit: %v", d)
	}
	if rec := jobsDo(mux, root, "POST", "/api/v1/admin/assistant/jobs/"+id+"/stop", `{"node":"node-1"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("the job is gone: %d", rec.Code)
	}
	if rec := jobsDo(mux, root, "POST", "/api/v1/admin/assistant/jobs/x/stop", `{"node":"node-3"}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("an unreachable node: %d", rec.Code)
	}
	if rec := jobsDo(mux, root, "POST", "/api/v1/admin/assistant/jobs/x/stop", `{"node":"node-9"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown node: %d", rec.Code)
	}
	// the peer path needs the key
	r := httptest.NewRequest("GET", "/api/v1/assistant/peer/jobs", nil)
	rr := httptest.NewRecorder()
	peerMux.ServeHTTP(rr, r)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("the node-to-node list without the key: %d", rr.Code)
	}
}

func got2ID(t *testing.T, mux *http.ServeMux, u *auth.User, node, kind string) string {
	t.Helper()
	rec := jobsDo(mux, u, "GET", "/api/v1/admin/assistant/jobs?cluster=1", "")
	var got AssistantJobsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	for _, n := range got.Nodes {
		for _, j := range n.Jobs {
			if n.Node == node && j.Kind == kind {
				return j.ID
			}
		}
	}
	t.Fatalf("no %s job on %s: %s", kind, node, rec.Body.String())
	return ""
}

// End to end across two nodes: node B streams an answer to node A's turn; B's administrator stops it mid-answer; A's call returns the administrator's stop (not a broken connection, not a timeout),
// and a stop of a request that is still waiting in B's queue does the same.
func TestStopOnThePeerEndsTheAskingNodesCallWithTheFixedText(t *testing.T) {
	fastQueueEvents(t)
	started := make(chan struct{}, 4)
	llama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"abc\"}}]}\n\n")
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer llama.Close()
	b := NewAssistantService(nil)
	b.envURL = llama.URL
	b.settings, b.loadedAt = assistantSettings{Key: "k"}, time.Now().Add(time.Hour)
	peerMux := http.NewServeMux()
	peerMux.HandleFunc(AssistantPeerPrefix, b.handlePeer)
	srv := httptest.NewServer(peerMux)
	defer srv.Close()
	t.Setenv("QUBESIGHT_NODE_NAME", "node-2")
	prov, err := llm.New(llm.Config{Kind: llm.Custom, BaseURL: srv.URL + strings.TrimSuffix(AssistantPeerPrefix, "/") + "/v1", APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(ctx context.Context) error {
		var got strings.Builder
		_, err := peerTimed{prov}.Chat(ctx, llm.Request{Messages: []llm.Message{{Role: "user", Content: "q"}}, OnText: func(d string) bool { got.WriteString(d); return true }})
		return err
	}
	var se *adminStopErr

	// 1. stopped while it runs (the answer had begun)
	errc := make(chan error, 1)
	go func() {
		errc <- ask(withJobMeta(context.Background(), localJobMeta{Kind: jobKindQuestion, User: "ayşe"}))
	}()
	<-started
	v := b.lq.snapshotJobs("node-1", false)
	if len(v) != 1 || v[0].FromNode != "node-2" || v[0].User != "ayşe" || v[0].Via != jobKindQuestion || v[0].State != "running" {
		t.Fatalf("node B lists the request with its asker: %+v", v)
	}
	if res, _ := b.stopLocalJob(v[0].ID, "root"); res != stopRunning {
		t.Fatal(res)
	}
	select {
	case err := <-errc:
		if !errors.As(err, &se) || se.By != "root" || !errors.Is(err, errAssistantUnavailable) {
			t.Fatalf("the asking node must see the stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the asking node did not return")
	}

	// 2. stopped while it waits in B's queue
	release := holdSlot(t, b, "investigate")
	defer release()
	go func() { errc <- ask(context.Background()) }()
	waitCond(t, func() bool { return b.lq.waiting() == 1 })
	w := b.lq.snapshotJobs("", false)[1]
	if w.State != "waiting" || w.FromNode != "node-2" {
		t.Fatalf("%+v", w)
	}
	if res, _ := b.stopLocalJob(w.ID, "root"); res != stopWaiting {
		t.Fatal(res)
	}
	select {
	case err := <-errc:
		if !errors.As(err, &se) || se.By != "root" {
			t.Fatalf("%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the asking node did not return")
	}
}
