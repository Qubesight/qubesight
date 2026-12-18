// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Assistant chat sessions (2.0.98, migration 072): chats on the Assistant page are stored on the server; the user's past sessions are listed
// on the left, when one is opened its whole history is visible and the chat continues where it stopped (the model gets the earlier turns as context in a limited form).
//
// Privacy: only the owner sees, opens and deletes sessions; queries are always filtered by the user (an administrator or auditor cannot read someone else's
// chat through these endpoints; the questions are visible in the audit log). Deletion is permanent (session + messages); it does not touch the audit rows.
//
// Audit: assistant_session_create (when a session is opened with the first question), assistant_chat_question (every question: the session, the masked question text),
// assistant_session_delete. The turn itself is written with the existing assistant_chat record (provider, model, tools, tokens) and the session id.
//
// Approval tokens are not stored: the proposal card's token goes to the client only in the stream; the saved message holds the proposal's id and summary.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/sensitive"
)

const (
	assistantSessionListMax = 200
	assistantHistoryTurns   = 20 // the most messages given to the model as context (user + assistant)
	assistantHistoryCharMax = 4000
	assistantTitleMax       = 80
	assistantAuditQMax      = 1000
)

type assistantSession struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Messages  int       `json:"messages"`
}

type assistantStoredMessage struct {
	ID        int64           `json:"id"`
	Role      string          `json:"role"`
	Content   string          `json:"content"`
	Meta      json.RawMessage `json:"meta"`
	CreatedAt time.Time       `json:"created_at"`
}

var (
	errSessionNotFound = errors.New("session not found")
	errDBUnavailable   = errors.New("database unavailable")
)

func newSessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// sessionTitle: a short title from the first question (single line, at most assistantTitleMax runes).
func sessionTitle(q string) string {
	q = strings.Join(strings.Fields(q), " ")
	if utf8.RuneCountInString(q) <= assistantTitleMax {
		return q
	}
	r := []rune(q)
	return strings.TrimSpace(string(r[:assistantTitleMax-1])) + "…"
}

var auditDigitsRe = regexp.MustCompile(`\d{6,}`)

// maskQuoted: turns the values in quotes into '?'. There must be no letter/digit before the opening quote, nor after the closing one: a Turkish suffix apostrophe
// ("PRODDB1'de", "ahmet'in") is not counted as a quote.
func maskQuoted(q string) string {
	rs := []rune(q)
	isWord := func(i int) bool { return i >= 0 && i < len(rs) && (unicode.IsLetter(rs[i]) || unicode.IsDigit(rs[i])) }
	var b strings.Builder
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		if (c == '\'' || c == '"') && !isWord(i-1) {
			end := -1
			for j := i + 1; j < len(rs) && rs[j] != '\n'; j++ {
				if rs[j] == c && !isWord(j+1) {
					end = j
					break
				}
			}
			if end > i+1 {
				b.WriteRune(c)
				b.WriteRune('?')
				b.WriteRune(c)
				i = end
				continue
			}
		}
		b.WriteRune(c)
	}
	return b.String()
}

// auditQuestionText: the question text in the audit record. The same approach as the AI path's value masking (sqlmask): values in quotes become '?';
// also long digit runs (ID/card/phone) and e-mail addresses are masked; the text is shortened. The question sentence itself stays readable.
func auditQuestionText(q string) string {
	q = maskQuoted(q)
	q = sensitive.ReplaceEmails(q, "?@?") // %40 / @ spelling too (2.0.139 D1)
	q = auditDigitsRe.ReplaceAllString(q, "#")
	return trunc(q, assistantAuditQMax)
}

func (a *Assurance) sessionDB() *sql.DB {
	if a == nil || a.GM == nil {
		return nil
	}
	return a.GM.getDB()
}

func (a *Assurance) listSessions(ctx context.Context, username string) ([]assistantSession, error) {
	db := a.sessionDB()
	if db == nil {
		return nil, errDBUnavailable
	}
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.title, s.created_at, s.updated_at, (SELECT COUNT(*) FROM assistant_messages m WHERE m.session_id = s.id)
		FROM assistant_sessions s WHERE s.username = $1 ORDER BY s.updated_at DESC LIMIT $2`, username, assistantSessionListMax)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []assistantSession{}
	for rows.Next() {
		var s assistantSession
		if err := rows.Scan(&s.ID, &s.Title, &s.CreatedAt, &s.UpdatedAt, &s.Messages); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (a *Assurance) getSession(ctx context.Context, username, id string) (*assistantSession, []assistantStoredMessage, error) {
	db := a.sessionDB()
	if db == nil {
		return nil, nil, errDBUnavailable
	}
	var s assistantSession
	err := db.QueryRowContext(ctx, `SELECT id, title, created_at, updated_at FROM assistant_sessions WHERE id = $1 AND username = $2`, id, username).
		Scan(&s.ID, &s.Title, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, errSessionNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, role, content, meta, created_at FROM assistant_messages WHERE session_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	msgs := []assistantStoredMessage{}
	for rows.Next() {
		var m assistantStoredMessage
		var meta []byte
		if err := rows.Scan(&m.ID, &m.Role, &m.Content, &meta, &m.CreatedAt); err != nil {
			return nil, nil, err
		}
		m.Meta = json.RawMessage(meta)
		msgs = append(msgs, m)
	}
	s.Messages = len(msgs)
	return &s, msgs, rows.Err()
}

func (a *Assurance) createSession(ctx context.Context, userID, username, title string) (*assistantSession, error) {
	db := a.sessionDB()
	if db == nil {
		return nil, errDBUnavailable
	}
	id, err := newSessionID()
	if err != nil {
		return nil, err
	}
	s := &assistantSession{ID: id, Title: title}
	if err := db.QueryRowContext(ctx, `INSERT INTO assistant_sessions (id, user_id, username, title) VALUES ($1,$2,$3,$4) RETURNING created_at, updated_at`,
		id, userID, username, title).Scan(&s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, err
	}
	return s, nil
}

// deleteSession: deletes permanently (messages CASCADE). Returns the number of deleted messages and the title.
func (a *Assurance) deleteSession(ctx context.Context, username, id string) (string, int, error) {
	db := a.sessionDB()
	if db == nil {
		return "", 0, errDBUnavailable
	}
	var title string
	var n int
	err := db.QueryRowContext(ctx, `WITH d AS (DELETE FROM assistant_sessions WHERE id = $1 AND username = $2 RETURNING id, title)
		SELECT d.title, (SELECT COUNT(*) FROM assistant_messages m WHERE m.session_id = d.id) FROM d`, id, username).Scan(&title, &n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, errSessionNotFound
	}
	return title, n, err
}

func (a *Assurance) appendSessionMessage(ctx context.Context, sessionID, role, content string, meta any) error {
	db := a.sessionDB()
	if db == nil {
		return errDBUnavailable
	}
	mb := []byte("{}")
	if meta != nil {
		if b, err := json.Marshal(meta); err == nil {
			mb = b
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO assistant_messages (session_id, role, content, meta) VALUES ($1,$2,$3,$4)`, sessionID, role, content, string(mb)); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `UPDATE assistant_sessions SET updated_at = NOW() WHERE id = $1`, sessionID)
	return err
}

// sessionHistory: the earlier turns sent to the model (text only; the question of an unanswered/failed turn is dropped), at most assistantHistoryTurns messages,
// each limited to assistantHistoryCharMax characters; it starts with a user message and goes user/assistant in order.
func sessionHistory(msgs []assistantStoredMessage) []chatMessage {
	var out []chatMessage
	for _, m := range msgs {
		c := strings.TrimSpace(m.Content)
		switch m.Role {
		case "user":
			if len(out) > 0 && out[len(out)-1].Role == "user" {
				out = out[:len(out)-1] // the previous question was left unanswered
			}
			if c != "" {
				out = append(out, chatMessage{Role: "user", Content: trunc(c, assistantHistoryCharMax)})
			}
		case "assistant":
			if c != "" && len(out) > 0 && out[len(out)-1].Role == "user" {
				out = append(out, chatMessage{Role: "assistant", Content: trunc(c, assistantHistoryCharMax)})
			} else if len(out) > 0 && out[len(out)-1].Role == "user" {
				out = out[:len(out)-1]
			}
		}
	}
	if len(out) > 0 && out[len(out)-1].Role == "user" {
		out = out[:len(out)-1]
	}
	if len(out) > assistantHistoryTurns {
		out = out[len(out)-assistantHistoryTurns:]
	}
	for len(out) > 0 && out[0].Role != "user" {
		out = out[1:]
	}
	return out
}

// sessionAssistantMeta: the meta field of a saved assistant message (the UI redraws the history). It carries no token.
type sessionStep struct {
	ID     string          `json:"id"`
	Tool   string          `json:"tool"`
	Args   map[string]any  `json:"args,omitempty"`
	OK     bool            `json:"ok"`
	MS     int64           `json:"ms,omitempty"`
	Error  string          `json:"error,omitempty"`
	Report *chatReportLink `json:"report,omitempty"`
}

type sessionProposal struct {
	ProposalID int64  `json:"proposal_id"`
	Tool       string `json:"tool"`
	Summary    any    `json:"summary"`
	ExpiresAt  string `json:"expires_at,omitempty"`
}

type sessionAssistantMeta struct {
	Answer    *chatAnswer       `json:"answer,omitempty"`
	Steps     []sessionStep     `json:"steps,omitempty"`
	Proposals []sessionProposal `json:"proposals,omitempty"`
	Error     *Loc              `json:"error,omitempty"`
}

// RegisterAssistantSessionRoutes: GET /api/v1/assistant/sessions, GET/DELETE /api/v1/assistant/sessions/{id}. A chat turn is sent with
// POST /api/v1/analysis/chat (session_id: "new" or a session id).
func (a *Assurance) RegisterAssistantSessionRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	mux.HandleFunc("GET /api/v1/assistant/sessions", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		list, err := a.listSessions(r.Context(), u.Username)
		if err != nil {
			writeSessionErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
	}))
	mux.HandleFunc("GET /api/v1/assistant/sessions/{id}", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		s, msgs, err := a.getSession(r.Context(), u.Username, r.PathValue("id"))
		if err != nil {
			writeSessionErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"session": s, "messages": msgs})
	}))
	mux.HandleFunc("DELETE /api/v1/assistant/sessions/{id}", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		id := r.PathValue("id")
		title, n, err := a.deleteSession(r.Context(), u.Username, id)
		if err != nil {
			if errors.Is(err, errSessionNotFound) {
				a.auditReq(r, AuditCatAccess, "assistant_session_delete", "failure", "assistant_session", id, map[string]any{"error": "not_found"})
			}
			writeSessionErr(w, err)
			return
		}
		a.auditReq(r, AuditCatAccess, "assistant_session_delete", "success", "assistant_session", id, map[string]any{"title": auditQuestionText(title), "messages": n})
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	}))
}

func writeSessionErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errSessionNotFound):
		writeJSONErrorLoc(w, http.StatusNotFound, L("sohbet bulunamadı", "conversation not found"))
	case errors.Is(err, errDBUnavailable):
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("veritabanı kullanılamıyor", "database unavailable"))
	default:
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("sohbet geçmişi okunamadı: "+trunc(err.Error(), 200), "conversation history could not be read: "+trunc(err.Error(), 200)))
	}
}

// sessionRecorder collects the tool steps and proposal summaries to be recorded from the stream events (no token is taken).
type sessionRecorder struct {
	mu        sync.Mutex
	steps     []sessionStep
	proposals []sessionProposal
}

func (sr *sessionRecorder) wrap(next func(chatEvent)) func(chatEvent) {
	return func(ev chatEvent) {
		sr.observe(ev)
		next(ev)
	}
}

func (sr *sessionRecorder) observe(ev chatEvent) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	switch ev.Type {
	case "tool_start":
		d, _ := ev.Data.(map[string]any)
		st := sessionStep{}
		st.ID, _ = d["id"].(string)
		st.Tool, _ = d["tool"].(string)
		if args, ok := d["args"].(map[string]string); ok {
			st.Args = map[string]any{}
			for k, v := range args {
				st.Args[k] = v
			}
		}
		sr.steps = append(sr.steps, st)
	case "tool_end":
		d, _ := ev.Data.(map[string]any)
		id, _ := d["id"].(string)
		i := -1
		for j := range sr.steps {
			if sr.steps[j].ID == id {
				i = j
			}
		}
		if i < 0 {
			st := sessionStep{ID: id}
			st.Tool, _ = d["tool"].(string)
			sr.steps = append(sr.steps, st)
			i = len(sr.steps) - 1
		}
		sr.steps[i].OK, _ = d["ok"].(bool)
		sr.steps[i].MS, _ = d["ms"].(int64)
		sr.steps[i].Error, _ = d["error"].(string)
		if rl, ok := d["report"].(*chatReportLink); ok {
			sr.steps[i].Report = rl
		}
	case "proposal":
		if p, ok := ev.Data.(*aiProposal); ok && p != nil {
			sr.proposals = append(sr.proposals, sessionProposal{ProposalID: p.ID, Tool: p.Tool, Summary: p.Summary, ExpiresAt: p.ExpiresAt.UTC().Format(time.RFC3339)})
		}
	}
}

func (sr *sessionRecorder) meta() sessionAssistantMeta {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	return sessionAssistantMeta{Steps: append([]sessionStep(nil), sr.steps...), Proposals: append([]sessionProposal(nil), sr.proposals...)}
}
