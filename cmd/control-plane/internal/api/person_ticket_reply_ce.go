// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/auth"
)

// Community build: the public ticket-reply links (GET .../person-tickets/reply/preview, POST .../person-tickets/reply and the wrong-method answers)
// behave exactly as in an unlicensed official build: the same method, media-type, size, field and rate-limit checks run first (405 / 415 / 400 /
// 429 with the neutral reply headers), and every request that gets past them answers the one "not accepted" body, because no ticket exists. The
// values below are the Enterprise ones (ee/persontickets); the equivalence test pins the behaviour (TestEquivPersonTicketReplyLinks).

const (
	ceReplyBodyMax     = 32 << 10
	ceReplyMaxChars    = 4000
	ceReplyMaxTaskChar = 120
	ceReplyChoice      = "expected"
)

// ceReplyLimiter: sliding-window limiter (n requests per window and key), memory only, bounded key count (same behaviour as the Enterprise one).
type ceReplyLimiter struct {
	mu     sync.Mutex
	window time.Duration
	max    int
	hits   map[string][]time.Time
}

func newCEReplyLimiter(max int, window time.Duration) *ceReplyLimiter {
	return &ceReplyLimiter{window: window, max: max, hits: map[string][]time.Time{}}
}

func (l *ceReplyLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cut := now.Add(-l.window)
	if len(l.hits) >= 20000 {
		for k, v := range l.hits {
			if len(v) == 0 || !v[len(v)-1].After(cut) {
				delete(l.hits, k)
			}
		}
		if len(l.hits) >= 20000 {
			if _, ok := l.hits[key]; !ok {
				return false
			}
		}
	}
	h := l.hits[key]
	i := 0
	for i < len(h) && !h[i].After(cut) {
		i++
	}
	h = append(h[i:], now)
	l.hits[key] = h
	return len(h) <= l.max
}

var (
	ceReplyIPAny     = newCEReplyLimiter(60, time.Minute)
	ceReplyIPPost    = newCEReplyLimiter(10, 10*time.Minute)
	ceReplyTokenAny  = newCEReplyLimiter(20, time.Minute)
	ceReplyTokenPost = newCEReplyLimiter(10, 10*time.Minute)
)

func ceReplyWrite(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func ceReplyLimits(w http.ResponseWriter, r *http.Request, token string, post bool) bool {
	ip := auth.ClientIP(r)
	sum := sha256.Sum256([]byte(token))
	key := hex.EncodeToString(sum[:])
	tooMany := func() bool {
		w.Header().Set("Retry-After", "60")
		ceReplyWrite(w, http.StatusTooManyRequests, map[string]any{"accepted": false, "error": "rate_limited"})
		return false
	}
	if !ceReplyIPAny.allow(ip) || !ceReplyTokenAny.allow(key) {
		return tooMany()
	}
	if post && (!ceReplyIPPost.allow(ip) || !ceReplyTokenPost.allow(key)) {
		return tooMany()
	}
	return true
}

func ceReplyMethod(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	ceReplyWrite(w, http.StatusMethodNotAllowed, map[string]any{"accepted": false, "error": "method_not_allowed"})
}

// ceReplyPreview: GET /api/v1/person-tickets/reply/preview.
func ceReplyPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		ceReplyMethod(w, "GET")
		return
	}
	token := r.URL.Query().Get("token")
	if len(token) > 200 {
		token = token[:200]
	}
	if !ceReplyLimits(w, r, token, false) {
		return
	}
	ceReplyWrite(w, http.StatusOK, map[string]any{"accepted": false})
}

// ceReplySubmit: POST /api/v1/person-tickets/reply (and, registered for the other methods, the neutral 405).
func ceReplySubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		ceReplyMethod(w, "POST")
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		ceReplyWrite(w, http.StatusUnsupportedMediaType, map[string]any{"accepted": false, "error": "unsupported_media_type"})
		return
	}
	var body struct {
		Token  string `json:"token"`
		Text   string `json:"text"`
		Choice string `json:"choice"`
		Task   string `json:"task"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, ceReplyBodyMax)).Decode(&body); err != nil {
		ceReplyWrite(w, http.StatusBadRequest, map[string]any{"accepted": false, "error": "bad_request"})
		return
	}
	if len(body.Token) > 200 {
		body.Token = body.Token[:200]
	}
	if !ceReplyLimits(w, r, body.Token, true) {
		return
	}
	choice := strings.TrimSpace(body.Choice)
	if choice != "" && choice != ceReplyChoice {
		ceReplyWrite(w, http.StatusBadRequest, map[string]any{"accepted": false, "error": "bad_choice"})
		return
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(body.Task)); n > ceReplyMaxTaskChar || strings.ContainsAny(body.Task, "\r\n") {
		ceReplyWrite(w, http.StatusBadRequest, map[string]any{"accepted": false, "error": "bad_task"})
		return
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(body.Text)); (n == 0 && choice == "") || n > ceReplyMaxChars {
		ceReplyWrite(w, http.StatusBadRequest, map[string]any{"accepted": false, "error": "bad_text"})
		return
	}
	ceReplyWrite(w, http.StatusOK, map[string]any{"accepted": false})
}

// ceRegisterReplyMethods: the wrong-method registrations of the reply path (without them GET .../person-tickets/{id} would catch it).
func (a *Assurance) ceRegisterReplyMethods(mux *http.ServeMux) {
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		mux.HandleFunc(m+" /api/v1/person-tickets/reply", ceReplySubmit)
	}
}
