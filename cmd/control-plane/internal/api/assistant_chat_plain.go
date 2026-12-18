// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The plain answer of Ask AI on the built-in local model (2.0.141). A question the question pipeline cannot take (errAskNoFilter: nothing in it to filter on: "What does this product do?",
// "Explain what a privileged user is") does not need the tool catalog. Lab, 9 B Q4: sending the full tool-loop prompt first took 427 s for such a question (305 s of it prompt processing, 4,284
// tokens, no tool called). So the local engine answers it with one short request: a few lines about the product, the language, the honest limit (this path cannot look at the user's data), no tool
// definitions, no schema, a modest answer budget. The guarded tool loop stays for the Investigate chat only (assistant_chat_guards.go).

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/llm"
)

const (
	// chatPlainMaxTokens: the plain answer's budget (a few short paragraphs; on a CPU every token is seconds).
	chatPlainMaxTokens = 300
	// chatPlainRepeatPenalty: the sampling nudge the local server gets for this request only (a starved 9 B model degenerated into a repeated list).
	chatPlainRepeatPenalty = 1.1
	// chatPlainHistoryMessages / chatPlainMessageChars: how much of the conversation the plain request carries (the last messages, each clipped).
	chatPlainHistoryMessages = 4
	chatPlainMessageChars    = 1200
)

// chatPlainBudget is the wall-clock budget of a plain answer (a var so a test can shorten it). On a starved node (0.38 tok/s) a plain answer took 1,226 s; past the budget the stream is cut and what was
// written so far is shown with a line that says why.
var chatPlainBudget = 180 * time.Second

// chatPlainDataPlaceholder replaces an earlier computed data answer in the history the plain request sees (lab build 16: the model imitated the format of such an answer and invented numbers).
const chatPlainDataPlaceholder = "(An earlier answer with computed figures was shown to the user; its figures are not repeated here.)"

// chatPlainSystem: what the plain request tells the model. The product lines come from the external engine's system prompt (chatSystemPrompt, first paragraph); the rest says honestly what this
// request cannot do. %s is the answer language.
const chatPlainSystem = `You are the assistant built into QubeSight, a data activity monitoring (DAM/DDR) console. QubeSight collects the audit logs of databases and shows who ran what, when and from where, failed logins, detections, alerts and reports.
Answer in %s. Be brief and plain: a few short sentences.
This request has no access to the user's data. You cannot look up users, counts, times, SQL statements, alerts or reports here, and you must never invent any of them.
If the question needs data from the logs, or asks to create or change something, say so honestly: this kind of question cannot be answered from here. Suggest asking it as a data question (for example "How many events were there in the last hour?" or "Who ran DROP TABLE last week?"), or using an external large model for multi-step investigations.
General questions about databases, security terms and what QubeSight does you may answer from general knowledge.
Never state counts, user names, dates or lines such as "Filters applied" about the customer's data, and never imitate an earlier data answer: if the question needs such facts, say that it needs a data question.`

// chatPlainRequest is the one request of a plain answer: the short system text and the last messages of the conversation (it ends with the user's question).
func chatPlainRequest(lang string, history []chatMessage) llm.Request {
	msgs := chatToLLM(history)
	if len(msgs) > chatPlainHistoryMessages {
		msgs = msgs[len(msgs)-chatPlainHistoryMessages:]
	}
	for len(msgs) > 1 && msgs[0].Role != "user" {
		msgs = msgs[1:]
	}
	out := make([]llm.Message, len(msgs))
	// A question about the answer just above (summarise, explain) keeps that answer as it was shown: the model needs its figures (lab build 20: with only a placeholder it had nothing to summarise).
	keepPrev := len(msgs) > 1 && msgs[len(msgs)-1].Role == "user" && plainRefersToPrevious(msgs[len(msgs)-1].Content)
	prevIdx := -1
	if keepPrev {
		for i := len(msgs) - 2; i >= 0; i-- {
			if msgs[i].Role == "assistant" {
				prevIdx = i
				break
			}
		}
	}
	system := strings.Replace(chatPlainSystem, "%s", chatLanguage(lang), 1)
	for i, m := range msgs {
		if m.Role == "assistant" && plainLooksLikeDataAnswer(m.Content) {
			if i == prevIdx {
				m.Content = plainAnswerBody(m.Content) // the figures of the answer the question is about
				system += "\n" + chatPlainPrevNote
			} else {
				m.Content = chatPlainDataPlaceholder // its numbers and filters are not shown to the model
			}
		}
		if utf8.RuneCountInString(m.Content) > chatPlainMessageChars {
			m.Content = string([]rune(m.Content)[:chatPlainMessageChars])
		}
		out[i] = m
	}
	return llm.Request{System: system, Messages: out, Temperature: 0.2, MaxTokens: chatPlainMaxTokens, RepeatPenalty: chatPlainRepeatPenalty}
}

// plainGate refuses a plain request whose prompt and answer budget cannot fit the server's context (nil = fits or unknown).
func (a *Assurance) plainGate(ctx context.Context, have int, req llm.Request) *errLocalContext {
	if have <= 0 {
		return nil
	}
	n, measured := chatRequestTokens(req), false
	if a.Assistant != nil {
		n, measured = a.Assistant.promptTokens(ctx, req.System, req)
	}
	return localContextCheckN(have, n, measured, req.MaxTokens, 0)
}

var errPlainEmpty = errL("yerel model cevap yazmadı", "the local model wrote no answer")

// Taking a plain turn over on a peer (2.0.141, D1c; lab: two questions through the starved node 2 each took 192 s and returned only "too slow": the process was killed at ~175 s, the retry on
// node 1 had 5 s of the 180 left). A plain attempt on THIS node's own assistant that ends by its budget, whose connection died, or that was still waiting with nothing written when the node was
// judged too slow, is run ONCE more on a healthy peer (assistant_route_failover.go) with a budget of its own: the time of the first attempt is gone, the peer's is fresh, but the plain part of a
// turn never exceeds chatPlainTurnCeiling (300 s): the peer gets min(chatPlainBudget, max(chatPlainPeerMin, ceiling - time already spent)) = 120 s after a full first budget, 180 s after an early
// death. The answer shown is the peer's. When both fail the text says which nodes were tried.
var (
	chatPlainTurnCeiling = 300 * time.Second
	chatPlainPeerMin     = 90 * time.Second
	// chatPlainMovePoll: how often a waiting first attempt looks at the routing decision.
	chatPlainMovePoll = 5 * time.Second
)

// errPlainMoved: the first attempt was cancelled because the routing decision turned to "prefer a peer" while it was still waiting for its first token.
var errPlainMoved = errors.New("the node was judged too slow while the question waited")

// plainPeerBudget is the peer attempt's budget after spent of the turn's plain time has gone (see above).
func plainPeerBudget(spent time.Duration) time.Duration {
	return min(chatPlainBudget, max(chatPlainPeerMin, chatPlainTurnCeiling-spent))
}

// plainTry is the outcome of one plain attempt.
type plainTry struct {
	resp    llm.Response
	err     error
	written string // what the stream had written when the attempt ended
	budget  bool   // ended by its wall-clock budget
	moved   bool   // cancelled by the routing decision while nothing was written (errPlainMoved)
}

// plainTry runs the plain request once on prov (the assistant of node, "" = unknown) with its own budget. move (optional): polled every chatPlainMovePoll while nothing has been written; when it says true the attempt is cancelled.
func (ag *chatAgent) plainTry(ctx context.Context, prov llm.Provider, node string, history []chatMessage, budget time.Duration, move func() bool) plainTry {
	bctx, bcancel := withPausableTimeout(ctx, budget) // the clock does not run while the call waits in the local queue (assistant_chat_queue.go)
	defer bcancel()
	pctx, cancel := context.WithCancelCause(bctx)
	defer cancel(nil)
	req := chatPlainRequest(ag.lang, history)
	// A wait in a PEER's queue (assistant_peer_queue.go) is reported by the peer: the budget stops for it like for a wait in this node's own queue.
	if jc := jobCtlOf(ctx); jc != nil {
		var finish func()
		req.OnQueue, finish = jc.remoteQueue(cancel, node)
		defer finish()
	}
	var written strings.Builder
	var wrote atomic.Int64
	req.OnText = func(d string) bool {
		written.WriteString(d)
		wrote.Add(int64(len(d)))
		_, repeated := cutRepetition(written.String())
		return !repeated
	}
	if move != nil {
		go func() {
			tk := time.NewTicker(chatPlainMovePoll)
			defer tk.Stop()
			for {
				select {
				case <-pctx.Done():
					return
				case <-tk.C:
					if wrote.Load() == 0 && move() {
						cancel(errPlainMoved)
						return
					}
				}
			}
		}()
	}
	resp, err := prov.Chat(pctx, req)
	t := plainTry{resp: resp, err: err, written: written.String()}
	if err != nil && ctx.Err() == nil {
		t.moved = errors.Is(context.Cause(pctx), errPlainMoved)
		t.budget = !t.moved && budgetEnded(bctx)
		// The bounded wait in a queue (this node's or a peer's) ended: that text is the error, whatever else happened in the same instant (the routing poll's "moved" cancel can fire at the very
		// tick the wait runs out, lab build 22: the turn was then taken over by another node and ended as "too slow").
		if qe := jobCtlOf(ctx).queueWaitErr(); qe != nil {
			t.err, t.moved, t.budget = qe, false, false
		}
	}
	return t
}

// plainNoFailover: errors that a peer would meet in the same way (a refusal of the request itself, the administrator's wait limit, the rule-based request) or that are no failure of the node.
func plainNoFailover(err error) bool {
	var lc *errLocalContext
	var stop *adminStopErr // an administrator stopped the turn: no other node takes it over
	return errors.As(err, &lc) || errors.As(err, &stop) || errors.Is(err, errLocalLimit) || errors.Is(err, errRuleNow) || errors.Is(err, errPlainEmpty) || strings.Contains(err.Error(), "rejected the request")
}

// plainNodeLabel: the node name for a text, "this node" when the name is unknown.
func plainNodeLabel(n string) string {
	if n == "" {
		return "this node"
	}
	return n
}

// runPlain answers the turn with the plain request. before is what the direct attempt already used (it is part of this turn). The answer is bounded: a wall-clock budget (the stream is cut and what was
// written is shown, never an error and never an empty answer), a repetition guard on the stream, and a guard that discards a text that imitates a computed answer (assistant_chat_plain_guard.go). On a
// cluster node a failed or too slow first attempt is taken over by a healthy peer (see above).
func (ag *chatAgent) runPlain(ctx context.Context, prov llm.Provider, history []chatMessage, before chatAnswer) (chatAnswer, error) {
	started := time.Now()
	ans := chatAnswer{LLM: llmUse{Source: "local", Model: ag.model}, Reports: []chatReportLink{}, Usage: before.Usage}
	// "Summarise the numbers above" about a short computed answer: the answer itself is the summary, no model call (assistant_chat_plain_prev.go).
	if text, ok := plainSummaryFromPrevious(ag.lang, history); ok {
		ag.plainOutcome = "previous_answer"
		ans.Text = text
		return ans, nil
	}
	ag.emit(chatEvent{Type: "status", Data: map[string]any{"phase": "writing", "step": 3}})
	fo := ag.failover
	firstNode, onLocal := "", false
	var move func() bool
	if fo != nil && fo.start != nil {
		if firstNode, onLocal = fo.start(ctx); onLocal {
			move = fo.move
		}
	}
	t := ag.plainTry(ctx, prov, firstNode, history, chatPlainBudget, move)
	var tried []string
	// A wait in a node's queue that ran out ends the turn with the queue text: no other node takes it over.
	queueEnded := jobCtlOf(ctx).queueWaitErr() != nil
	if t.err != nil && ctx.Err() == nil && !queueEnded && onLocal && fo.peer != nil && (t.budget || t.moved || !plainNoFailover(t.err)) {
		if pprov, pnode, ok := fo.peer(ctx, firstNode); ok {
			why := "error"
			switch {
			case t.moved:
				why = "moved"
			case t.budget:
				why = "budget"
			}
			ag.plainFailoverNode, ag.plainFailoverWhy = pnode, why
			tried = []string{plainNodeLabel(firstNode), pnode}
			log.Printf("[assistant] a plain answer on node %s ended (%s, %v after the start); it is taken over by the assistant of node %s", plainNodeLabel(firstNode), why, time.Since(started).Round(time.Second), pnode)
			ag.emit(chatEvent{Type: "status", Data: map[string]any{"phase": "writing", "step": 3, "peer": pnode}})
			t2 := ag.plainTry(ctx, pprov, pnode, history, plainPeerBudget(time.Since(started)), nil)
			switch {
			case t2.err == nil:
				t = t2
			case ctx.Err() != nil:
				return ans, t2.err
			case jobCtlOf(ctx).queueWaitErr() != nil: // the peer's queue wait ran out: its text, not "too slow"
				ag.plainOutcome = "queue_timeout"
				return ans, t2.err
			case t.budget || t2.budget || t.moved:
				// Both ended without a finished answer: what the peer wrote, else what the first node wrote, with the fixed line that names both nodes.
				if strings.TrimSpace(t2.written) != "" || strings.TrimSpace(t.written) == "" {
					t = t2
				}
				t.budget = true
			default:
				return ans, errPlainBothFailed(tried, t.err, t2.err)
			}
		}
	}
	resp, err := t.resp, t.err
	text := stripPlainMeta(strings.TrimSpace(resp.Text))
	slow := false
	if err != nil {
		if _, to := jobCtlOf(ctx).queueStats(); to != "" && !t.budget {
			ag.plainOutcome = "queue_timeout" // the wait for the model's turn ended; the question never started (not a budget)
		}
		if ctx.Err() != nil || !t.budget {
			return ans, err
		}
		// The budget ran out: what the stream had written is the answer (the fixed line alone if nothing was).
		slow, text = true, stripPlainMeta(strings.TrimSpace(t.written))
	} else {
		ans.Usage.Steps++
		ans.Usage.InputTokens += resp.InputTokens
		ans.Usage.OutputTokens += resp.OutputTokens
	}
	if cut, repeated := cutRepetition(text); repeated {
		text, ag.plainOutcome = cut, "repetition"
	}
	switch {
	case plainImitatesPipeline(text):
		text, ag.plainOutcome = plainNeedsDataQuestion(ag.lang), "pipeline_marker"
	case slow:
		ag.plainOutcome = "budget"
		waited, _ := jobCtlOf(ctx).queueStats()
		line := plainTooSlowOn(ag.lang, firstNode, onLocal, chatPlainBudget, waited)
		if len(tried) > 1 {
			line = plainTooSlowTried(ag.lang, tried)
		}
		if text == "" {
			text = line
		} else {
			text += " …\n\n(" + line + ")"
		}
	case text == "":
		return ans, errPlainEmpty
	case err == nil && resp.Truncated:
		if ag.lang == "en" {
			text += " …\n\n(The answer was cut at its length limit.)"
		} else {
			text += " …\n\n(Cevap uzunluk sınırında kesildi.)"
		}
	}
	ans.Text = text
	ans.Usage.MS += time.Since(started).Milliseconds()
	return ans, nil
}
