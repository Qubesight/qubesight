// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"encoding/json"
	"errors"
	"github.com/qubesight/control-plane/internal/locerr"
	"net/http"
	"strconv"
	"time"
)

// HTTP endpoints of the built-in two-step verification (EE-15).
//
//	POST /api/v1/auth/mfa/verify          (public; single-use mfa_token + code) -> opens the session
//	GET  /api/v1/auth/mfa/status          (session)
//	POST /api/v1/auth/mfa/enroll/begin    (session; password, + code if MFA is already on) -> secret key + otpauth address + enrolment token
//	POST /api/v1/auth/mfa/enroll/confirm  (session; enrolment token + first code) -> recovery codes (ONLY once)
//	POST /api/v1/auth/mfa/disable         (session; password + code)
//	POST /api/v1/auth/mfa/recovery-codes  (session; password + code) -> new recovery codes (ONLY once)
//
// On the session endpoints user input errors (wrong password/code) return 400, NOT 401: the UI's common request layer ends the session and sends to the login
// page on every 401; yet the user has merely mistyped.

type mfaVerifyRequest struct {
	MFAToken string `json:"mfa_token"`
	Code     string `json:"code"`
}

// MFAVerifyHandler completes the second step of a login that passed the password step: if the code is correct the session is opened (cookies/response same as login).
func (h *AuthHandler) MFAVerifyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	var req mfaVerifyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "Invalid JSON payload")
		return
	}
	res, err := h.store.VerifyMFAChallenge(req.MFAToken, req.Code, mfaMeta(r))
	if err != nil {
		h.loginFailure(w, r, "", err)
		return
	}
	h.writeLoginSuccess(w, r, res.Session, &mfaOutcome{Factor: res.Factor, RecoveryRemaining: res.RecoveryRemaining})
}

// mfaRequiredResponse is the response for a login whose password is correct but that awaits the second step: 401 + a single-use token; NO session/cookie. (If it were 2xx
// an old client that took this response for a successful login would count it as "logged in" without a session.)
func (h *AuthHandler) mfaRequiredResponse(w http.ResponseWriter, e *MFARequiredError) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	secs := int(time.Until(e.ExpiresAt).Seconds())
	if secs < 1 {
		secs = 1
	}
	const en = "A verification code from your authenticator app is required to finish signing in"
	tr, _ := TextTR(en)
	body := map[string]any{
		"error": "mfa_required", "message": en, "message_en": en, "message_tr": tr,
		"mfa_token": e.Token, "expires_in": secs, "methods": []string{"totp", "recovery"},
	}
	if b, err := json.Marshal(body); err == nil {
		locerr.Audit(http.StatusUnauthorized, b)
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (h *AuthHandler) mfaSession(w http.ResponseWriter, r *http.Request) (*Session, bool) {
	sess, ok := SessionFromContext(r.Context())
	if !ok || sess == nil {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Not authenticated")
		return nil, false
	}
	return sess, true
}

func mfaMeta(r *http.Request) LoginMeta {
	return LoginMeta{IP: ClientIP(r), UserAgent: r.UserAgent(), RequestID: r.Header.Get("X-Request-ID")}
}

// mfaSessionMeta adds the token of the session performing the operation to mfaMeta for session MFA operations.
func mfaSessionMeta(r *http.Request, sess *Session) LoginMeta {
	m := mfaMeta(r)
	m.SessionToken = sess.Token
	return m
}

func writeMFAJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// mfaError turns the errors of MFA operations into an HTTP response and writes failed attempts to self-audit.
func (h *AuthHandler) mfaError(w http.ResponseWriter, r *http.Request, sess *Session, action string, err error) {
	ev := Event{Category: "account", Action: action + "_failed", Outcome: "failure", Severity: "warning", Actor: sess.Username, ActorRole: string(sess.Role), AuthMethod: sess.AuthMethod,
		IP: ClientIP(r), UserAgent: r.UserAgent(), RequestID: r.Header.Get("X-Request-ID"), Method: r.Method, Path: r.URL.Path, TargetType: "user", TargetID: sess.UserID}
	var locked *LockedError
	status, code, msg := http.StatusInternalServerError, "internal_error", "Internal error"
	switch {
	case errors.As(err, &locked):
		secs := int(time.Until(locked.Until).Seconds()) + 1
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		status, code, msg = http.StatusLocked, "account_locked", "Account temporarily locked after repeated failed attempts. Try again later or contact an access manager."
		ev.Details = map[string]any{"reason": "account_locked"}
	case errors.Is(err, ErrInvalidCredentials):
		status, code, msg = http.StatusBadRequest, "invalid_password", "The password is incorrect"
		ev.Details = map[string]any{"reason": "invalid_password"}
	case errors.Is(err, ErrMFAInvalidCode):
		status, code, msg = http.StatusBadRequest, "mfa_invalid_code", "The verification code is incorrect or already used"
		ev.Details = map[string]any{"reason": "mfa_invalid_code"}
	case errors.Is(err, ErrMFACodeRequired):
		status, code, msg = http.StatusBadRequest, "mfa_code_required", err.Error()
	case errors.Is(err, ErrMFAEnrollmentInvalid):
		status, code, msg = http.StatusBadRequest, "mfa_enrollment_invalid", err.Error()
	case errors.Is(err, ErrMFANotApplicable):
		status, code, msg = http.StatusForbidden, "mfa_not_applicable", err.Error()
	case errors.Is(err, ErrMFADisabled):
		status, code, msg = http.StatusForbidden, "mfa_disabled", err.Error()
	case errors.Is(err, ErrAccountDisabled):
		status, code, msg = http.StatusForbidden, "account_disabled", "This account is disabled"
	case errors.Is(err, ErrMFANotEnrolled):
		status, code, msg = http.StatusConflict, "mfa_not_enrolled", err.Error()
	case errors.Is(err, ErrMFARequiredForAccount):
		status, code, msg = http.StatusConflict, "mfa_required_for_account", err.Error()
	case errors.Is(err, ErrDirectoryUnavailable):
		status, code, msg = http.StatusServiceUnavailable, "directory_unavailable", "Directory service is unavailable"
	case errors.Is(err, ErrMFAUnavailable):
		status, code, msg = http.StatusServiceUnavailable, "mfa_unavailable", err.Error()
	case errors.Is(err, ErrMFAKeyNotConfigured):
		status, code, msg = http.StatusServiceUnavailable, "mfa_key_not_configured", err.Error()
	case errors.Is(err, ErrNotFound):
		status, code, msg = http.StatusNotFound, "not_found", "Account not found"
	default:
		ev.Details = map[string]any{"reason": "internal_error"}
	}
	ev.Status = status
	if ev.Details == nil {
		ev.Details = map[string]any{"reason": code}
	}
	emit(r.Context(), ev)
	writeJSONErrorFromErr(w, status, code, errors.New(msg))
}

// MFAStatusHandler, oturum sahibinin MFA durumunu verir.
func (h *AuthHandler) MFAStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	st, err := h.store.MFAStatusFor(sess.UserID)
	if err != nil {
		h.mfaError(w, r, sess, "mfa_status", err)
		return
	}
	writeMFAJSON(w, http.StatusOK, st)
}

type mfaPasswordCodeRequest struct {
	Password string `json:"password"`
	Code     string `json:"code"`
}

// MFAEnrollBeginHandler starts the enrolment process (password; + code if MFA is already on).
func (h *AuthHandler) MFAEnrollBeginHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	var req mfaPasswordCodeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "Invalid JSON payload")
		return
	}
	start, err := h.store.BeginMFAEnrollment(sess.UserID, req.Password, req.Code, mfaSessionMeta(r, sess))
	if err != nil {
		h.mfaError(w, r, sess, "mfa_enroll_begin", err)
		return
	}
	writeMFAJSON(w, http.StatusOK, start)
}

type mfaConfirmRequest struct {
	EnrollToken string `json:"enroll_token"`
	Code        string `json:"code"`
}

// MFAEnrollConfirmHandler verifies the first code and completes the enrolment; it returns the recovery codes ONLY in this response.
func (h *AuthHandler) MFAEnrollConfirmHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	var req mfaConfirmRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "Invalid JSON payload")
		return
	}
	codes, replaced, err := h.store.ConfirmMFAEnrollment(sess.UserID, req.EnrollToken, req.Code, mfaSessionMeta(r, sess))
	if err != nil {
		h.mfaError(w, r, sess, "mfa_enroll", err)
		return
	}
	writeMFAJSON(w, http.StatusOK, map[string]any{"enrolled": true, "replaced": replaced, "recovery_codes": codes})
}

// MFADisableHandler turns off the session owner's MFA (password + code).
func (h *AuthHandler) MFADisableHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	var req mfaPasswordCodeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "Invalid JSON payload")
		return
	}
	if err := h.store.DisableMFA(sess.UserID, req.Password, req.Code, mfaSessionMeta(r, sess)); err != nil {
		h.mfaError(w, r, sess, "mfa_disable", err)
		return
	}
	writeMFAJSON(w, http.StatusOK, map[string]any{"enrolled": false})
}

// MFARecoveryCodesHandler renews the recovery codes (password + code); it returns the new codes ONLY in this response.
func (h *AuthHandler) MFARecoveryCodesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	var req mfaPasswordCodeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "Invalid JSON payload")
		return
	}
	codes, err := h.store.RegenerateRecoveryCodes(sess.UserID, req.Password, req.Code, mfaSessionMeta(r, sess))
	if err != nil {
		h.mfaError(w, r, sess, "mfa_recovery_codes", err)
		return
	}
	writeMFAJSON(w, http.StatusOK, map[string]any{"recovery_codes": codes})
}
