// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"syscall"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// Request routing when the local model stops under a request (2.0.141, lab build 15: the server was killed by the container's memory limit while a question was running; the
// user got "dial tcp ...: connect: connection refused" and the route flipped between this node and its peer every 30-60 s).
//
// RULE: a request to THIS node's own assistant (endpoint Via "local", not an address from the settings or the environment) that fails before a single response byte arrived with
// "connection refused", "no route to host", "no such host" (the service name does not resolve while its container is replaced) or a reset / closed connection
//
//	1. marks the local endpoint unhealthy at once (markLocalDown; the choice is made again, and in a cluster the return to it is held back, see assistantCluster.observeLocal),
//	2. is sent ONCE more when another route exists: a healthy peer's assistant over the peer path whose server runs with a context at least as large as the one the request was
//	   sized for. The retry's own failure is returned as it is,
//	3. otherwise (no peer, or a Community install) answers with errLocalStopped: a clear two-language message with the node name, never the raw dial error (that goes to the log).
//
// A timeout is not a stopped server (a CPU model works on a prompt for minutes), and a request that was cancelled by the caller is not retried. Requests to a peer, to an address
// in the settings and to the environment's address are not touched (their failure handling is the earlier one: the next request chooses again). The closed-connection retry on
// the SAME server (llm.WithStaleRetry) runs below this one, so a reset that a fresh connection cures never reaches this rule.

// localStopped reports whether err is a request that failed before any response byte because the server behind the address is not there (see the rule above).
func localStopped(err error) bool {
	var ue *url.Error // only a failure of the request itself, never of reading a body that had begun
	if err == nil || !errors.As(err, &ue) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var de *net.DNSError
	return errors.As(err, &de) && de.IsNotFound
}

// connCut: the connection was cut while the answer was being read (the server stopped or was restarted mid-answer): the error of reading the body, not of sending the request (localStopped).
func connCut(err error) bool {
	return err != nil && (errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE))
}

// errLocalStopped is the message of a stopped local model (rule above, point 3).
func errLocalStopped(node string) error {
	name := "this node"
	nameTR := "bu düğümde"
	if node != "" {
		name, nameTR = nodeWordEN(node), node+" düğümünde"
	}
	return &locErr{
		tr:    fmt.Sprintf("yerel model %s durdu (büyük olasılıkla bu bağlam boyutunda bellek yetmedi); bağlamı küçültün ya da asistanın bellek sınırını yükseltin (Ayarlar → Asistan)", nameTR),
		en:    fmt.Sprintf("the local model stopped on %s (most likely out of memory at this context size); lower the context or raise the assistant's memory limit (Settings → Assistant)", name),
		cause: errAssistantUnavailable}
}

// routedLocal is the provider of the local model with the routing rule above. It wraps the provider of one chosen endpoint; ep is that endpoint.
type routedLocal struct {
	llm.Provider
	s  *AssistantService
	ep assistantEndpoint
}

// routeRetryMinRemaining: a request to this node's assistant that fails with its time almost used up (a late death) is not sent on to the peer by routedLocal: the peer would start with no
// time left. The error returns to the turn, which takes the peer over with a budget of its own (assistant_chat_plain.go, runPlain). A variable for tests.
var routeRetryMinRemaining = 45 * time.Second

func (r routedLocal) Chat(ctx context.Context, req llm.Request) (llm.Response, error) {
	started := time.Now()
	pieces := 0 // one streamed piece is one token for llama-server: the count a call that never finished is measured with
	if orig := req.OnText; orig != nil {
		req.OnText = func(d string) bool {
			if d != "" {
				pieces++
			}
			return orig(d)
		}
	}
	resp, err := r.Provider.Chat(ctx, req)
	if err == nil {
		r.s.noteOwnSpeed(resp.Timings, false) // this node's own server produced it (assistant_route_speed.go)
		return resp, nil
	}
	if r.ep.Via == "local" && (!errors.Is(ctx.Err(), context.Canceled) || budgetEnded(ctx)) {
		var he *llm.HTTPError
		// A refusal by the server (400, 500) says nothing about its speed. Neither does a connection that died with nothing written while the turn still had time (the server was restarted,
		// e.g. by a patch): lab build 23 counted such a call (EOF after 56 s, 0 tokens) as 0.01 tokens/s, and with no other measurement yet (the control plane had just restarted too) the node
		// sent every request to a slower peer for 10 minutes. The stopped-server path below handles it.
		died := pieces == 0 && ctx.Err() == nil && (localStopped(err) || connCut(err)) // connCut: the answer's body was cut (lab build 24: 'unexpected EOF' was still counted)
		if !errors.As(err, &he) && !died {
			r.s.noteTurnFailure(pieces, time.Since(started)) // budget / timeout / a connection that failed after the request went out: a measurement (assistant_route_speed.go)
		}
	}
	if ctx.Err() != nil || r.ep.Via != "local" || !localStopped(err) {
		return resp, err
	}
	s := r.s
	node := assistantSelfNode()
	log.Printf("[assistant] the request to this node's assistant failed before any response (%v); the local endpoint is marked unhealthy", err)
	s.markLocalDown()
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < routeRetryMinRemaining {
		return llm.Response{}, errLocalStopped(node)
	}
	if alt := s.endpoint(ctx); alt.Via == "peer" && s.peerCanTake(ctx, alt.Node, s.serverContext()) {
		log.Printf("[assistant] the request is sent once more to the assistant of node %s", alt.Node)
		resp, err := s.providerFor(ctx, alt).Chat(llm.WithRequestHeaders(ctx, peerAskerHeaders(ctx)), req)
		resp.Timings = nil // the peer's speed says nothing about this node's server
		return resp, peerStopOf(err)
	}
	return llm.Response{}, errLocalStopped(node)
}

// peerTimed wraps the provider of a PEER's assistant: the timings it returns are the peer's, never this node's, so they are removed (they would feed noteTimings / noteOwnSpeed and make
// a starved node look fast just because requests go to a fast peer).
type peerTimed struct{ llm.Provider }

func (p peerTimed) Chat(ctx context.Context, req llm.Request) (llm.Response, error) {
	// The peer lists this request with its asker (user name and kind, never text; ai_local_jobs.go) and tells back when its administrator stopped it.
	resp, err := p.Provider.Chat(llm.WithRequestHeaders(ctx, peerAskerHeaders(ctx)), req)
	resp.Timings = nil
	return resp, peerStopOf(err)
}
