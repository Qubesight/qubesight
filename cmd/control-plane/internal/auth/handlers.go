// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/qubesight/control-plane/internal/locerr"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type AuthHandler struct {
	store   *SessionStore
	sso     *ssoRuntime
	edition func() string   // the login page's edition label (SetEditionSource)
	ipLimit *loginIPLimiter // SEC-05 #14: failed login limit per source IP
}

func NewAuthHandler(store *SessionStore) *AuthHandler {
	return &AuthHandler{store: store, sso: newSSORuntime(), ipLimit: newLoginIPLimiter()}
}

func (h *AuthHandler) limiter() *loginIPLimiter {
	if h.ipLimit == nil {
		h.ipLimit = newLoginIPLimiter()
	}
	return h.ipLimit
}

type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type LoginResponse struct {
	Token              string     `json:"token"`
	CSRFToken          string     `json:"csrf_token,omitempty"`
	ExpiresAt          time.Time  `json:"expires_at"`
	User               UserDTO    `json:"user"`
	MustChangePassword bool       `json:"must_change_password,omitempty"`
	IdleTimeoutMinutes int        `json:"idle_timeout_minutes,omitempty"`
	PasswordExpiresAt  *time.Time `json:"password_expires_at,omitempty"`
	// Two-step verification (EE-15): the method used if login was completed with the second step; the number of remaining codes if it was a recovery code; true if MFA enrolment is required.
	MFAMethod             string `json:"mfa_method,omitempty"`
	RecoveryCodesLeft     *int   `json:"recovery_codes_remaining,omitempty"`
	MFAEnrollmentRequired bool   `json:"mfa_enrollment_required,omitempty"`
}

// mfaOutcome is the extra information of a login completed with the second step.
type mfaOutcome struct {
	Factor            string
	RecoveryRemaining int
}

type UserDTO struct {
	ID          string   `json:"id"`
	Username    string   `json:"username"`
	Role        Role     `json:"role"`
	Permissions []string `json:"permissions,omitempty"`
	Groups      []string `json:"groups,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	AuthMethod  string   `json:"auth_method,omitempty"`
}

// loginFailure turns an authentication error into an HTTP response and a self-audit event.
func (h *AuthHandler) loginFailure(w http.ResponseWriter, r *http.Request, username string, err error) {
	method := "local"
	var mf *MFAFailure // second step failure: carries which account/method it is for (there is no user name in the request body)
	if errors.As(err, &mf) {
		username, method = mf.Username, mf.Method
	}
	ev := Event{Category: "auth", Action: "login_failed", Outcome: "failure", Severity: "warning", Actor: strings.TrimSpace(username),
		AuthMethod: method, IP: ClientIP(r), UserAgent: r.UserAgent(), RequestID: r.Header.Get("X-Request-ID"), Method: r.Method, Path: r.URL.Path}
	var locked *LockedError
	switch {
	case errors.Is(err, ErrMFAInvalidCode):
		ev.Status, ev.Details = http.StatusUnauthorized, map[string]any{"reason": "mfa_invalid_code"}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusUnauthorized, "mfa_invalid_code", "The verification code is incorrect or already used")
	case errors.Is(err, ErrMFAChallengeInvalid):
		ev.Status, ev.Details = http.StatusUnauthorized, map[string]any{"reason": "mfa_challenge_expired"}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusUnauthorized, "mfa_challenge_expired", "The verification session expired. Sign in again with your password.")
	case errors.Is(err, ErrMFAUnavailable):
		ev.Status, ev.Details = http.StatusServiceUnavailable, map[string]any{"reason": "mfa_unavailable"}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusServiceUnavailable, "mfa_unavailable", "Two-step verification is temporarily unavailable. Try again shortly.")
	case errors.As(err, &locked):
		secs := int(time.Until(locked.Until).Seconds()) + 1
		if secs < 1 {
			secs = 1
		}
		ev.Status, ev.Details = http.StatusLocked, map[string]any{"reason": "account_locked", "locked_until": locked.Until.UTC().Format(time.RFC3339)}
		emit(r.Context(), ev)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSONError(w, http.StatusLocked, "account_locked", "Account temporarily locked after repeated failed attempts. Try again later or contact an access manager.")
	case errors.Is(err, ErrAccountDisabled):
		ev.Status, ev.Details = http.StatusForbidden, map[string]any{"reason": "account_disabled"}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusForbidden, "account_disabled", "This account is disabled")
	case errors.Is(err, ErrLoginUnavailable):
		ev.Status, ev.Details = http.StatusServiceUnavailable, map[string]any{"reason": "login_unavailable", "error": err.Error()}
		emit(r.Context(), ev)
		w.Header().Set("Retry-After", "5")
		writeJSONError(w, http.StatusServiceUnavailable, "login_unavailable", "Sign-in is temporarily unavailable. Try again shortly.")
	case errors.Is(err, ErrDirectoryUnavailable):
		ev.AuthMethod, ev.Status, ev.Details = "ldap", http.StatusServiceUnavailable, map[string]any{"reason": "directory_unavailable"}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusServiceUnavailable, "directory_unavailable", "Directory service is unavailable")
	case errors.Is(err, ErrLocalLoginDisabled):
		ev.Status, ev.Details = http.StatusForbidden, map[string]any{"reason": "local_login_disabled"}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusForbidden, "local_login_disabled", "LDAP sign-in is required: while LDAP is enabled only the admin and access manager accounts can sign in with a local password. Sign in with your directory account.")
	case errors.Is(err, ErrNoDirectoryRole):
		ev.AuthMethod, ev.Status, ev.Details = "ldap", http.StatusForbidden, map[string]any{"reason": "no_role_mapped"}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusForbidden, "no_role_mapped", "Your directory account is not mapped to any QubeSight role")
	case errors.Is(err, ErrInvalidCredentials):
		ev.Status, ev.Details = http.StatusUnauthorized, map[string]any{"reason": "invalid_credentials"}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password")
	default:
		// An unrecognised (unrelated to credentials) error: it is not reported as a wrong password and is not counted; the user retries (2.0.115 N1).
		w.Header().Set("Retry-After", "5")
		ev.Status, ev.Details = http.StatusServiceUnavailable, map[string]any{"reason": "login_unavailable", "error": err.Error()}
		emit(r.Context(), ev)
		writeJSONError(w, http.StatusServiceUnavailable, "login_unavailable", "Sign-in is temporarily unavailable. Try again shortly.")
	}
}

func isSecureRequest(r *http.Request) bool {
	// The disposable CORE-04D stack intentionally serves HTTP on loopback.
	// A production process normally receives HTTPS directly or through a
	// trusted TLS terminator (X-Forwarded-Proto), but forcing Secure here from
	// ENVIRONMENT alone makes a real browser discard the cookie on that
	// explicitly disposable HTTP transport. Keep the exception opt-in and
	// scoped to a named CORE-04D harness profile; normal production deployments
	// retain the scheme/environment based Secure default.
	profile := strings.TrimSpace(os.Getenv("CORE04D_PROFILE"))
	if os.Getenv("CORE04D_DISPOSABLE_PROFILE") == "true" && (profile == "enabled" || profile == "disabled") {
		if value, ok := os.LookupEnv("AUTH_COOKIE_SECURE"); ok {
			return strings.EqualFold(strings.TrimSpace(value), "true")
		}
	}

	return r.TLS != nil ||
		strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") ||
		strings.EqualFold(os.Getenv("ENVIRONMENT"), "production") ||
		strings.EqualFold(os.Getenv("NODE_ENV"), "production") ||
		os.Getenv("REQUIRE_POSTGRES") == "true"
}

// csrfTokenForSession binds the readable double-submit value to the opaque
// session credential. A planted cookie or another session's token cannot pass.
// The session token is a cryptographically random secret and never recovered
// from this domain-separated HMAC.
func csrfTokenForSession(token string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("qubesight/csrf/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// loginBodyMax: the upper limit of the login request body.
const loginBodyMax = 16 << 10

func (h *AuthHandler) LoginHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}

	var req LoginRequest
	// The login endpoint is unauthenticated: if the body is read without limit a single client can fill the process memory (SEC-05 #7). A real login body
	// is a few hundred bytes.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, loginBodyMax)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "Invalid JSON payload")
		return
	}

	ip := ClientIP(r)
	if wait, blocked := h.limiter().blocked(ip); blocked { // SEC-05 #14: failed attempt limit per source IP
		secs := int(wait.Seconds()) + 1
		emit(r.Context(), Event{Category: "auth", Action: "login_failed", Outcome: "failure", Severity: "warning", Actor: strings.TrimSpace(req.Username),
			AuthMethod: "local", IP: ip, UserAgent: r.UserAgent(), RequestID: r.Header.Get("X-Request-ID"), Method: r.Method, Path: r.URL.Path,
			Status: http.StatusTooManyRequests, Details: map[string]any{"reason": "ip_rate_limited"}})
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSONError(w, http.StatusTooManyRequests, "too_many_attempts", "Too many failed sign-in attempts from this address. Try again later.")
		return
	}
	session, err := h.store.AuthenticateMeta(req.Username, req.Password, LoginMeta{IP: ip, UserAgent: r.UserAgent()})
	if err != nil {
		var mfaReq *MFARequiredError
		if errors.As(err, &mfaReq) { // password correct, second step awaited: NO session/cookie
			h.mfaRequiredResponse(w, mfaReq)
			return
		}
		if loginFailureCounts(err) {
			h.limiter().fail(ip)
		}
		h.loginFailure(w, r, req.Username, err)
		return
	}
	h.limiter().success(ip)
	h.writeLoginSuccess(w, r, session, nil)
}

// writeLoginSuccess writes the audit event for the opened session, sets the cookies and returns the response (password login and the second step use it in common).
func (h *AuthHandler) writeLoginSuccess(w http.ResponseWriter, r *http.Request, session *Session, mfa *mfaOutcome) {
	details := map[string]any{"must_change_password": session.MustChangePassword}
	if mfa != nil {
		details["mfa"] = mfa.Factor
	}
	emit(r.Context(), Event{Category: "auth", Action: "login_success", Outcome: "success", Actor: session.Username, ActorRole: string(session.Role),
		AuthMethod: session.AuthMethod, IP: ClientIP(r), UserAgent: r.UserAgent(), RequestID: r.Header.Get("X-Request-ID"), Method: r.Method, Path: r.URL.Path, Status: http.StatusOK,
		Details: details})

	csrfTok := csrfTokenForSession(session.Token)
	secure := isSecureRequest(r)

	// Set session cookie
	http.SetCookie(w, &http.Cookie{
		Name:     CookieSessionName,
		Value:    session.Token,
		Path:     "/",
		Expires:  session.ExpiresAt,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})

	// Set CSRF cookie (readable by JS to include in headers on mutations)
	if csrfTok != "" {
		http.SetCookie(w, &http.Cookie{
			Name:     CookieCSRFName,
			Value:    csrfTok,
			Path:     "/",
			Expires:  session.ExpiresAt,
			HttpOnly: false,
			SameSite: http.SameSiteLaxMode,
			Secure:   secure,
		})
	}

	pol := h.store.Policy()
	resp := LoginResponse{
		Token:     session.Token,
		CSRFToken: csrfTok,
		ExpiresAt: session.ExpiresAt,
		User: UserDTO{
			ID:          session.UserID,
			Username:    session.Username,
			Role:        session.Role,
			Permissions: session.Permissions,
			Groups:      session.Groups,
			AuthMethod:  session.AuthMethod,
		},
		MustChangePassword: session.MustChangePassword,
		IdleTimeoutMinutes: pol.IdleTimeoutMinutes,
	}
	if mfa != nil {
		resp.MFAMethod = mfa.Factor
		if mfa.Factor == "recovery" {
			n := mfa.RecoveryRemaining
			resp.RecoveryCodesLeft = &n
		}
	}
	resp.MFAEnrollmentRequired = h.store.mfaGateFresh(session)
	if u, ok := h.store.GetUser(session.Username); ok {
		resp.User.DisplayName = u.DisplayName
		if pol.MaxAgeDays > 0 && !u.PasswordChangedAt.IsZero() && u.AuthSource == "local" {
			exp := u.PasswordChangedAt.Add(time.Duration(pol.MaxAgeDays) * 24 * time.Hour)
			resp.PasswordExpiresAt = &exp
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// ChangePasswordHandler changes the session owner's own password with the policy check.
func (h *AuthHandler) ChangePasswordHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	sess, ok := SessionFromContext(r.Context())
	if !ok || sess == nil {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Not authenticated")
		return
	}
	var req changePasswordRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "Invalid JSON payload")
		return
	}
	ev := Event{Category: "account", Action: "password_changed", Outcome: "success", Actor: sess.Username, ActorRole: string(sess.Role), AuthMethod: sess.AuthMethod,
		IP: ClientIP(r), UserAgent: r.UserAgent(), RequestID: r.Header.Get("X-Request-ID"), Method: r.Method, Path: r.URL.Path, TargetType: "user", TargetID: sess.UserID,
		Details: map[string]any{"self_service": true}}
	if err := h.store.ChangeOwnPassword(sess.UserID, sess.Token, req.CurrentPassword, req.NewPassword); err != nil {
		ev.Action, ev.Outcome, ev.Severity, ev.Status = "password_change_failed", "failure", "warning", http.StatusBadRequest
		var pe *PolicyError
		if errors.As(err, &pe) {
			ev.Details["violations"] = pe.Violations
			emit(r.Context(), ev)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			body := map[string]any{"error": "password_policy", "message": pe.Error(), "message_en": pe.Loc().EN, "violations": pe.Violations}
			if b, jerr := json.Marshal(body); jerr == nil {
				locerr.Audit(http.StatusBadRequest, b)
			}
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		var locked *LockedError
		if errors.As(err, &locked) { // wrong current passwords are counted on the login lock (SEC-02 #1)
			secs := int(time.Until(locked.Until).Seconds()) + 1
			if secs < 1 {
				secs = 1
			}
			ev.Status, ev.Details["reason"] = http.StatusLocked, "account_locked"
			emit(r.Context(), ev)
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeJSONError(w, http.StatusLocked, "account_locked", "Account temporarily locked after repeated failed attempts. Try again later or contact an access manager.")
			return
		}
		ev.Details["reason"] = err.Error()
		emit(r.Context(), ev)
		writeJSONErrorFromErr(w, http.StatusBadRequest, "password_change_failed", err)
		return
	}
	ev.Status = http.StatusOK
	emit(r.Context(), ev)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// PasswordPolicyHandler gives the session owner the current password policy (the requirements) read-only. Every authenticated role can read it so that the password change
// screen can show the requirements beforehand; it contains no secret value.
func (h *AuthHandler) PasswordPolicyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	if _, ok := SessionFromContext(r.Context()); !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Not authenticated")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(h.store.Policy())
}

func (h *AuthHandler) LogoutHandler(w http.ResponseWriter, r *http.Request) {
	// POST only (SEC-02 #2): the CSRF check is done only on modifying methods; a logout by GET would let any site end the user's session with a top-level link
	// (the SameSite=Lax cookie is sent).
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	token := extractToken(r)
	if token != "" {
		if err := h.store.RevokeToken(token); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "revocation_failed", "Failed to revoke session")
			return
		}
		if sess, ok := SessionFromContext(r.Context()); ok && sess != nil {
			method := sess.AuthMethod
			if method == "" {
				method = "local"
			}
			emit(r.Context(), Event{Category: "auth", Action: "logout", Outcome: "success", Actor: sess.Username, ActorRole: string(sess.Role),
				AuthMethod: method, IP: ClientIP(r), UserAgent: r.UserAgent(), RequestID: r.Header.Get("X-Request-ID"), Method: r.Method, Path: r.URL.Path, Status: http.StatusOK})
			if method == "oidc" {
				setReauthCookie(w, r) // the provider session stays open: the next SSO login should ask for authentication again
			}
		}
	}

	secure := isSecureRequest(r)
	// Clear all authentication and CSRF cookies
	for _, cookieName := range []string{CookieSessionName, CookieCSRFName, CookieLegacyAuth} {
		http.SetCookie(w, &http.Cookie{
			Name:     cookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			Expires:  time.Unix(0, 0),
			HttpOnly: cookieName == CookieSessionName || cookieName == CookieLegacyAuth,
			SameSite: http.SameSiteLaxMode,
			Secure:   secure,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status": "ok",
	})
}

func (h *AuthHandler) MeHandler(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok || user == nil {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Not authenticated")
		return
	}

	dto := UserDTO{
		ID:          user.ID,
		Username:    user.Username,
		Role:        user.Role,
		Permissions: user.Permissions,
		Groups:      user.Groups,
	}
	out := map[string]any{}
	raw, _ := json.Marshal(dto)
	_ = json.Unmarshal(raw, &out)
	if sess, ok := SessionFromContext(r.Context()); ok && sess != nil {
		out["auth_method"] = sess.AuthMethod
		if h.store.MustChangePassword(sess) {
			out["must_change_password"] = true
		}
		out["idle_timeout_minutes"] = h.store.Policy().IdleTimeoutMinutes
		if h.store.mfaGateFresh(sess) {
			out["mfa_enrollment_required"] = true
		}
	}
	if u, ok := h.store.GetUser(user.Username); ok {
		if u.DisplayName != "" {
			out["display_name"] = u.DisplayName
		}
		// The account's own e-mail address (e.g. "send a test only to me" in a report delivery).
		if u.Email != "" {
			out["email"] = u.Email
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// loginFailureCounts: the failures counted on the source IP limit (wrong credentials, locked/disabled account). A server or directory
// failure is not counted: so that the user is not blocked because of a failure.
func loginFailureCounts(err error) bool {
	if errors.Is(err, ErrLoginUnavailable) || errors.Is(err, ErrDirectoryUnavailable) || errors.Is(err, ErrMFAUnavailable) {
		return false
	}
	// An (unrecognised) error outside the credential rejection class is not counted as an attempt: failures such as a primary change must not block the user.
	var locked *LockedError
	var mf *MFAFailure
	return errors.Is(err, ErrInvalidCredentials) || errors.As(err, &locked) || errors.As(err, &mf) || errors.Is(err, ErrAccountDisabled) ||
		errors.Is(err, ErrLocalLoginDisabled) || errors.Is(err, ErrNoDirectoryRole) || errors.Is(err, ErrMFAInvalidCode) || errors.Is(err, ErrMFAChallengeInvalid)
}
