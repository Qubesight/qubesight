// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"github.com/qubesight/control-plane/internal/locerr"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/qubesight/control-plane/internal/secrets"
)

const (
	HeaderInternalToken = "X-Internal-Token"
	HeaderAPIKey        = "X-API-Key"
	HeaderCSRFToken     = "X-CSRF-Token"
	CookieSessionName   = "qubesight_session"
	CookieCSRFName      = "qubesight_csrf"
	CookieLegacyAuth    = "auth_token"
)

func getInternalServiceToken() string {
	tok := os.Getenv("INTERNAL_API_TOKEN")
	if tok == "" {
		tok = os.Getenv("WORKER_SHARED_SECRET")
	}
	if tok == "" {
		if passFile := os.Getenv("INTERNAL_API_TOKEN_FILE"); passFile != "" {
			if data, err := os.ReadFile(passFile); err == nil {
				tok = strings.TrimSpace(string(data))
			}
		}
	}
	if tok == "" {
		secretDir := os.Getenv("SECRETS_DIR")
		if secretDir == "" {
			secretDir = "./secrets"
		}
		if data, err := os.ReadFile(filepath.Join(secretDir, "internal_service_token")); err == nil {
			tok = strings.TrimSpace(string(data))
		}
	}
	return tok
}

// GetInternalServiceToken returns the configured internal service token for cross-service calls.
func GetInternalServiceToken() string {
	return getInternalServiceToken()
}

// AssistantPeerPrefix: the path on which one control-plane in the cluster reaches the local language model (llama-server) of a peer node through the peer's front door
// (api/assistant_cluster.go). There is no session; the handler requires the cluster's assistant API key (Bearer, constant time) and serves only the four llama
// paths and the public model file (Gemma GGUF) from this node's own assistant.
const AssistantPeerPrefix = "/api/v1/assistant/peer/"

// IsPublicEndpoint returns true for endpoints that do not require authentication.
func IsPublicEndpoint(path string) bool {
	if strings.HasPrefix(path, AssistantPeerPrefix) && !strings.Contains(path, "..") {
		return true
	}
	switch path {
	case "/healthz", "/ready", "/readyz", "/api/v1/auth/login":
		return true
	// Second step of two-step verification (EE-15): there is no session yet; the credential is a single-use, 5-minute, attempt-limited token + code.
	case "/api/v1/auth/mfa/verify":
		return true
	// SSO (EE-14): the status query of the login page and the browser redirects (to the provider and back) work without a session. The return does nothing without a single-use
	// state + browser binding cookie + PKCE + nonce.
	case "/api/v1/auth/sso/status", SSOAuthorizePath, SSOCallbackPath:
		return true
	// Login page information: the installation's version (the card's label) and WHERE the first passwords are (e.g. AWS Secrets Manager); it contains no password, secret name or
	// account information (first_login.go).
	case "/api/v1/auth/login-info":
		return true
	// The preview of a mail link says only "sign in" (or invalid/expired) without a session; the proposal detail and approval require a session.
	case "/api/v1/actions/preview":
		return true
	// Person ticket reply link (2.0.119, decision D1): the ONLY narrow exception to the "no action without identity" rule. The token is bound to a single ticket and a single recipient,
	// time-limited and rate-limited; only the reply text is accepted (length-limited, stored as plain text), configuration does not change, the preview shows nothing beyond
	// what is already in the mail; it is turned off from the ticket settings. The method check is in the handler (GET preview, POST reply). The bodies belong to WP-B;
	// until then the paths return 404. No other person-tickets path is open (public_person_ticket_test.go).
	case "/api/v1/person-tickets/reply/preview", "/api/v1/person-tickets/reply":
		return true
	// The installation's root certificate (not secret): downloaded before login to be added to the browser/operating system as a trusted root.
	case "/api/v1/tls/ca.crt":
		return true
	default:
		return false
	}
}

// WorkerAuthMiddleware protects worker HTTP endpoints from direct unauthenticated access.
// Probes (/healthz, /ready, /readyz) are permitted without authentication.
// All other endpoints require a valid internal service token via X-Internal-Token or Bearer header.
func WorkerAuthMiddleware(next http.Handler) http.Handler {
	internalToken := getInternalServiceToken()
	validInternalToken := func(candidate string) bool {
		if internalToken == "" || candidate == "" || len(candidate) != len(internalToken) {
			return false
		}
		return subtle.ConstantTimeCompare([]byte(candidate), []byte(internalToken)) == 1
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/healthz" || path == "/ready" || path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}

		tok := r.Header.Get(HeaderInternalToken)
		if tok == "" {
			authHdr := r.Header.Get("Authorization")
			if strings.HasPrefix(authHdr, "Bearer ") {
				tok = strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
			}
		}

		if !validInternalToken(tok) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Valid internal service token required for direct worker access")
			return
		}

		next.ServeHTTP(w, r)
	})
}

// AuthMiddleware provides unified authentication, authorization, CSRF validation, and service identity verification.
func AuthMiddleware(store *SessionStore) func(http.Handler) http.Handler {
	internalToken := getInternalServiceToken()
	validInternalToken := func(candidate string) bool {
		if internalToken == "" || candidate == "" || len(candidate) != len(internalToken) {
			return false
		}
		return subtle.ConstantTimeCompare([]byte(candidate), []byte(internalToken)) == 1
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path

			// 0. Production Security Invariant: auth bypass flags are strictly prohibited
			isProd := strings.EqualFold(os.Getenv("ENVIRONMENT"), "production") ||
				strings.EqualFold(os.Getenv("NODE_ENV"), "production") ||
				os.Getenv("REQUIRE_POSTGRES") == "true"
			if isProd {
				if os.Getenv("AUTH_DISABLED") == "true" || os.Getenv("DEV_MODE") == "true" || os.Getenv("BYPASS_AUTH") == "true" {
					writeJSONError(w, http.StatusInternalServerError, "security_violation", "Auth bypass flags strictly prohibited in production mode")
					return
				}
			}

			// 1. Whitelisted Public Routes
			if IsPublicEndpoint(path) {
				// Sign-in has no session CSRF token yet. Reject cross-site browser
				// submissions and simple content types that could establish the
				// attacker's session in the victim's browser. SSO callbacks retain
				// their separate state/PKCE/browser-binding checks.
				if r.Method == http.MethodPost && (path == "/api/v1/auth/login" || path == "/api/v1/auth/mfa/verify") {
					mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
					if r.Header.Get("Sec-Fetch-Site") == "cross-site" || (r.Header.Get("Origin") != "" && mediaType != "application/json") {
						writeJSONError(w, http.StatusForbidden, "csrf_invalid", "Cross-site sign-in submission rejected")
						return
					}
				}
				next.ServeHTTP(w, r)
				return
			}

			// 2. Internal Service Routes (/api/v1/internal/*)
			// Worker calls require valid internal service token; direct unauthenticated or regular user calls are rejected.
			if strings.HasPrefix(path, "/api/v1/internal/") {
				reqInternalTok := r.Header.Get(HeaderInternalToken)
				if reqInternalTok == "" {
					authHdr := r.Header.Get("Authorization")
					if strings.HasPrefix(authHdr, "Bearer ") {
						reqInternalTok = strings.TrimPrefix(authHdr, "Bearer ")
					}
				}

				if !validInternalToken(reqInternalTok) {
					writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Valid internal service token required")
					return
				}

				// Allow internal service call
				next.ServeHTTP(w, r)
				return
			}

			// 3. Protected API Routes
			token, isCookie := extractTokenWithSource(r)

			// A service credential is valid only on the explicitly namespaced
			// internal API. It must never become an administrator session on
			// user-facing routes.
			if validInternalToken(token) {
				writeJSONError(w, http.StatusForbidden, "forbidden", "Internal service credentials cannot access user APIs")
				return
			}

			// Sanitize: strip internal token header sent by external client on non-internal routes
			r.Header.Del(HeaderInternalToken)

			if token == "" {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
				return
			}

			var session *Session
			if IsAPIKeyToken(token) && !isCookie {
				// Personal API key (migration 068): only on the allowed endpoints (MCP) and with the owner's current account.
				if !APIKeyPathAllowed(path) {
					writeJSONError(w, http.StatusUnauthorized, "unauthorized", "API keys are accepted only on the MCP endpoint")
					return
				}
				sess, err := store.ValidateAPIKey(token, ClientIP(r))
				if err != nil {
					writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Invalid, expired or revoked API key")
					return
				}
				session = sess
			} else {
				sess, verr := store.ValidateTokenErr(token)
				if errors.Is(verr, ErrSessionStoreUnavailable) {
					// The session could not be verified from the database (the primary is changing): 401 is not returned as invalid, the client retries without dropping its session.
					w.Header().Set("Retry-After", "5")
					writeJSONError(w, http.StatusServiceUnavailable, "service_unavailable", "Temporarily unavailable while the database fails over. Retry shortly.")
					return
				}
				if sess == nil {
					writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Invalid or expired session")
					return
				}
				session = sess
			}

			canonicalRole := NormalizeRole(session.Role)

			// Self-audit: the outcome of the authenticated request (denied ones included) is reported to the hook.
			// The mark (auditMark) is set here: the handler's context derives from it, and the hook reads the same request (r).
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			w = rec
			r = r.WithContext(ContextWithAuditMark(r.Context()))
			defer func() { callRequestHook(r, session, rec.status) }()

			// 4. CSRF Validation for cookie-authenticated mutating requests (POST, PUT, DELETE, PATCH)
			// Include logout: it also changes authenticated state.
			if isCookie && isMutationMethod(r.Method) {
				csrfHdr := r.Header.Get(HeaderCSRFToken)
				if csrfHdr == "" {
					csrfHdr = r.Header.Get("X-XSRF-Token")
				}
				csrfCookie, cErr := r.Cookie(CookieCSRFName)
				if csrfHdr == "" || cErr != nil || csrfCookie.Value == "" ||
					subtle.ConstantTimeCompare([]byte(csrfHdr), []byte(csrfCookie.Value)) != 1 ||
					subtle.ConstantTimeCompare([]byte(csrfHdr), []byte(csrfTokenForSession(token))) != 1 {
					writeJSONError(w, http.StatusForbidden, "csrf_invalid", "CSRF token missing or invalid for cookie-authenticated mutation")
					return
				}
			}

			// 4b. If a password change is mandatory, only the password change / session info / logout endpoints are open. If two-step verification ENROLLMENT is mandatory
			// (the policy makes MFA mandatory for this account and the account has none), only the MFA enrollment endpoints + me/logout/password endpoints are open. If both apply,
			// the union of the two sets is open: the user must be able to complete both, in any order.
			mustChange := store.MustChangePassword(session)
			mfaGate := store.MFAEnrollmentRequired(session)
			if mustChange || mfaGate {
				pwOK := path == "/api/v1/auth/change-password" || path == "/api/v1/auth/password-policy" || path == "/api/v1/auth/me" || path == "/api/v1/auth/logout"
				if !((mustChange && pwOK) || (mfaGate && MFAGateAllowedPath(path))) {
					if mustChange {
						writeJSONError(w, http.StatusForbidden, "password_change_required", "Password change required before continuing")
					} else {
						writeJSONError(w, http.StatusForbidden, "mfa_enrollment_required", "Two-step verification must be set up before continuing")
					}
					return
				}
			}

			// 5-6. Role / separation-of-duties decision: the middleware and the role matrix proof use the same function (Decide).
			decisionPath := path
			if path == "/api/v1/system/reports/execute" && r.URL.Query().Get("export") == "true" {
				decisionPath = "/api/v1/system/reports/export"
			}
			if d := Decide(canonicalRole, session.Permissions, r.Method, decisionPath, store.SoD()); !d.Allowed {
				writeJSONDenied(w, http.StatusForbidden, d)
				return
			}

			// Inject session & user context
			ctx := ContextWithSession(r.Context(), session)
			ctx = ContextWithUser(ctx, &User{
				ID:          session.UserID,
				Username:    session.Username,
				Role:        canonicalRole,
				Permissions: session.Permissions,
				Groups:      session.Groups,
			})

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireRole enforces that only users with one of the specified roles can access the route.
func RequireRole(roles ...Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, ok := UserFromContext(r.Context())
			if !ok || user == nil {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
				return
			}
			userRole := NormalizeRole(user.Role)
			for _, role := range roles {
				if NormalizeRole(role) == userRole {
					next.ServeHTTP(w, r)
					return
				}
			}
			writeJSONError(w, http.StatusForbidden, "forbidden", "Insufficient role privileges")
		})
	}
}

func extractTokenWithSource(r *http.Request) (token string, isCookie bool) {
	// 1. Bearer token in Authorization header
	authHdr := r.Header.Get("Authorization")
	if strings.HasPrefix(authHdr, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer ")), false
	}

	// 2. X-API-Key header
	if key := r.Header.Get(HeaderAPIKey); key != "" {
		return strings.TrimSpace(key), false
	}

	// 3. X-Internal-Token header
	if internalTok := r.Header.Get(HeaderInternalToken); internalTok != "" {
		return strings.TrimSpace(internalTok), false
	}

	// 4. qubesight_session cookie
	if cookie, err := r.Cookie(CookieSessionName); err == nil && cookie.Value != "" {
		return strings.TrimSpace(cookie.Value), true
	}

	// 5. Legacy auth_token cookie
	if cookie, err := r.Cookie(CookieLegacyAuth); err == nil && cookie.Value != "" {
		return strings.TrimSpace(cookie.Value), true
	}

	return "", false
}

func extractToken(r *http.Request) string {
	tok, _ := extractTokenWithSource(r)
	return tok
}

func isMutationMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
		return true
	default:
		return false
	}
}

func writeJSONError(w http.ResponseWriter, statusCode int, errCode, message string) {
	tr, _ := TextTR(message)
	writeJSONErrorLoc(w, statusCode, errCode, tr, message)
}

// writeJSONDenied: role/separation-of-duties denial. "message" as before (old clients); "message_tr" and "message_en" are also written so that it reads in both languages (2.0.132).
func writeJSONDenied(w http.ResponseWriter, statusCode int, d Decision) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	body := map[string]string{"error": d.Code, "message": secrets.RedactString(d.Message)}
	if d.MessageTR != "" {
		body["message_tr"] = secrets.RedactString(d.MessageTR)
	}
	if d.MessageEN != "" {
		body["message_en"] = secrets.RedactString(d.MessageEN)
	}
	if bb, err := json.Marshal(body); err == nil {
		locerr.Audit(statusCode, bb)
	}
	_ = json.NewEncoder(w).Encode(body)
}
