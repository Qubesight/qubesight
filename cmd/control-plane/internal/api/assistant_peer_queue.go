// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// The queue of a request that came from another node (2.0.141, lab build 19). Lab: a plain question routed from node 2 to node 1 waited 180 s behind node 1's Investigate summary: node 1's assistant
// passed the request straight to llama-server, whose single slot was busy, so node 2 saw only a silent connection and charged the whole wait to the plain budget ("too slow on this server", 0 tokens).
//
// Now the peer path takes its place in this node's own local queue (the same queue the node's own AI jobs and chat turns use: FIFO, background work yields). A STREAMED request that has to wait is
// answered at once with the response head and server-sent comment lines that tell the caller where it stands:
//
//	: qs-queue wait <position> <waiting_for> <waited_s>     (every chatQueueEventEvery, while waiting)
//	: qs-queue done                                           (the model took the request)
//
// The calling node (llm.Request.OnQueue, assistant_chat_queue.go remoteQueue) stops its time budget for that time, shows "waiting for the local model" and bounds the wait. A request that finds the slot
// free is forwarded as before (no comment, the real status line). A comment is ignored by every SSE reader, so an older caller is not affected; an older node (no queue) never sends one. A request that is
// not streamed (the question pipeline's JSON plan, the tool loop) waits in the queue silently: the caller's own budget runs, as before.

// servePeerInfer queues and forwards one POST /v1/chat/completions of another node.
func (s *AssistantService) servePeerInfer(w http.ResponseWriter, r *http.Request, raw []byte, rest string) {
	jc := newJobCtl()
	// A local answer for another node can take longer than the server's write deadline (10 min; lab build 22: an Investigate chat asked through node 2 was cut at ~800 s with a 503 although the
	// asking node's budget, taken from this node's speeds, was longer). As for a local chat turn (assistant_chat.go) the deadline is lifted for this request: it ends by the caller's own budget
	// (the connection closes and r.Context() is cancelled), the queue's bounds or an administrator's stop.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	committed := false
	if bytes.Contains(raw, []byte(`"stream":true`)) {
		fl := http.NewResponseController(w)
		jc.onQueue = func(q queueInfo) {
			if !committed {
				h := w.Header()
				h.Set("Content-Type", "text/event-stream")
				h.Set("Cache-Control", "no-cache")
				w.WriteHeader(http.StatusOK)
				committed = true
			}
			if q.Done {
				fmt.Fprint(w, llm.QueueMarker+" done\n\n")
			} else {
				fmt.Fprintf(w, "%s wait %d %s %d\n\n", llm.QueueMarker, q.Position, q.WaitingFor, int(q.Waited.Seconds()))
			}
			_ = fl.Flush()
		}
	}
	ctx := withJobMeta(withLocalHolder(withJobCtl(r.Context(), jc), "peer"), peerMetaFrom(r.Header.Get))
	_, err := s.localInfer(ctx, func(ictx context.Context) (llm.Response, error) {
		s.forwardPeer(ictx, w, r, bytes.NewReader(raw), rest, committed)
		return llm.Response{}, nil
	})
	if err == nil {
		return
	}
	var stop *adminStopErr
	if committed && !errors.As(err, &stop) {
		if r.Context().Err() == nil {
			panic(http.ErrAbortHandler) // the head says 200: only a broken stream tells the caller this one failed
		}
		return
	}
	switch {
	case errors.As(err, &stop): // an administrator removed the request from this node's queue: the asking node's turn ends with the fixed text
		writePeerStopped(w, stop.By, committed)
	case errors.Is(err, errQueueFull):
		writeJSONErrorLoc(w, http.StatusTooManyRequests, errQueueFull.Loc2())
	case r.Context().Err() != nil:
		return
	default:
		writeJSONErrorLoc(w, http.StatusBadGateway, L("bu düğümün asistanına ulaşılamadı", "this node's assistant is unreachable"))
	}
}
