// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/qubesight/control-plane/internal/secrets"
)

// Built-in two-step verification (EE-15): enrolment, verification, recovery codes, disabling, administrator reset and the two stages in login.

var (
	// ErrMFAInvalidCode: the second step code (TOTP or recovery) is wrong, expired or has been used before.
	ErrMFAInvalidCode = errors.New("invalid verification code")
	// ErrMFAChallengeInvalid: the second step session does not exist, has expired, has been used or has no attempts left: the password must be entered again.
	ErrMFAChallengeInvalid = errors.New("verification session expired or invalid")
	// ErrMFANotApplicable: SSO account: the second step is done at the identity provider.
	ErrMFANotApplicable = errors.New("two-step verification for this account is managed by your identity provider")
	// ErrMFADisabled: the administrator has turned off two-step verification.
	ErrMFADisabled = errors.New("two-step verification is turned off by the administrator")
	// ErrMFANotEnrolled: the account has no two-step verification.
	ErrMFANotEnrolled = errors.New("two-step verification is not enabled for this account")
	// ErrMFACodeRequired: since MFA is already on, this operation requires a valid code.
	ErrMFACodeRequired = errors.New("a verification code is required")
	// ErrMFAEnrollmentInvalid: the enrolment token is invalid, expired or belongs to another account.
	ErrMFAEnrollmentInvalid = errors.New("the enrollment session is invalid or expired: start again")
	// ErrMFARequiredForAccount: it cannot be disabled because the policy makes MFA mandatory for this account.
	ErrMFARequiredForAccount = errors.New("two-step verification is required for this account and cannot be turned off; use 'replace device' instead")
	// ErrMFAKeyNotConfigured: in production mode neither QUBESIGHT_MFA_KEY nor GUARDIUM_SECRET_KEY is defined. Secret keys and enrolment tokens would be sealed with the key in the source code that
	// everyone knows (a stolen session cookie could produce an enrolment token to change the device without a password and without a code); so a new enrolment is rejected.
	ErrMFAKeyNotConfigured = errors.New("two-step verification cannot be enrolled in production until GUARDIUM_SECRET_KEY (or QUBESIGHT_MFA_KEY) is set")
)

// mfaKeyEnv: an optional SEPARATE key that seals only the two-step verification data (the TOTP secret key, enrolment token, recovery code digests); if defined it replaces
// GUARDIUM_SECRET_KEY. Why separate: on an old installation that carries no GUARDIUM_SECRET_KEY at all (such as the laboratory stack) adding it later makes the LDAP/SMTP/Guardium passwords
// already sealed with that key undecryptable, and if the patch is rolled back the old version cannot read them; only MFA depends on this key (the worker does not need it,
// the old version ignores the variable). If its source or value changes later the enrolled MFA secret keys cannot be decrypted (login is rejected in the safe direction; a reset is needed).
const mfaKeyEnv = "QUBESIGHT_MFA_KEY"

// mfaKeyMinLen is the shortest length this key accepts: values such as an "x" defined by mistake do not count as a key (they are ignored, see mfaKeyValue).
const mfaKeyMinLen = 16

// mfaKeyValue is the value of the separate MFA key (leading/trailing spaces dropped); "" (treated as undefined) if it is not at least mfaKeyMinLen characters.
func mfaKeyValue() string {
	v := strings.TrimSpace(os.Getenv(mfaKeyEnv))
	if len(v) < mfaKeyMinLen {
		return ""
	}
	return v
}

// mfaKey is the 32-byte key that seals the MFA data: from QUBESIGHT_MFA_KEY if a valid one exists (independent of GUARDIUM_SECRET_KEY, domain-separated derivation), otherwise
// the server's general key (GUARDIUM_SECRET_KEY; if undefined, only in development mode, the key in the source code).
func mfaKey() []byte {
	if v := mfaKeyValue(); v != "" {
		sum := sha256.Sum256([]byte("qubesight/mfa/key/v1\x00" + v))
		return sum[:]
	}
	return secrets.SharedKey()
}

// mfaKeyUnsafe says that in production mode MFA would be sealed with the development key in the source code (neither QUBESIGHT_MFA_KEY nor GUARDIUM_SECRET_KEY exists). The installation
// script and compose make GUARDIUM_SECRET_KEY mandatory; this situation arises in a binary run by hand or in an old installation that carries this key at all. Production mode
// is determined by the same criterion as in the password/session code.
func mfaKeyUnsafe() bool {
	prod := strings.EqualFold(os.Getenv("ENVIRONMENT"), "production") || strings.EqualFold(os.Getenv("NODE_ENV"), "production") || os.Getenv("REQUIRE_POSTGRES") == "true"
	return prod && mfaKeyValue() == "" && secrets.DefaultKeyInUse()
}

// mfaEvent builds the audit event that carries the request information (IP, browser, request id) for an account's MFA operation: enrolment/device change/disabling are the
// most important records for tracing an account takeover.
func mfaEvent(u *User, action, outcome, severity string, meta LoginMeta, details map[string]any) Event {
	return Event{Category: "account", Action: action, Outcome: outcome, Severity: severity, Actor: u.Username, ActorRole: string(u.Role), AuthMethod: u.AuthSource,
		IP: meta.IP, UserAgent: meta.UserAgent, RequestID: meta.RequestID, TargetType: "user", TargetID: u.ID, Details: details}
}

const mfaEnrollTokenTTL = 10 * time.Minute

// MFAFailure adds which account/method it is for to a second step failure (for the audit record: there is no user name in the HTTP request). Unwrap gives the cause error.
type MFAFailure struct {
	Username string
	Method   string
	Err      error
}

func (e *MFAFailure) Error() string { return e.Err.Error() }
func (e *MFAFailure) Unwrap() error { return e.Err }

// MFARequiredError means the password is correct but the second step is awaited; the session has NOT been opened.
type MFARequiredError struct {
	Token     string
	ExpiresAt time.Time
}

func (e *MFARequiredError) Error() string { return "second factor required" }

// MFAStatus is the summary of an account's MFA state shown to the UI.
type MFAStatus struct {
	PolicyEnabled     bool       `json:"policy_enabled"`
	Level             string     `json:"required_level"`          // level of the policy: none | admins | all
	RequiredForYou    bool       `json:"required_for_you"`        // the policy makes it mandatory for this account
	EnrollmentNeeded  bool       `json:"enrollment_required"`     // mandatory and not yet enrolled (the gate is open)
	Exempt            bool       `json:"exempt"`                  // SSO account
	ExemptReason      string     `json:"exempt_reason,omitempty"` // "sso"
	Enrolled          bool       `json:"enrolled"`
	EnrolledAt        *time.Time `json:"enrolled_at,omitempty"`
	RecoveryRemaining int        `json:"recovery_codes_remaining"`
	Methods           []string   `json:"methods"`
}

// authoritativeUserByID fetches the account by id; if there is a database it is the source (so that a disable/delete/reset on another copy is not bypassed by a stale cache).
// Otherwise (nil, nil).
func (s *SessionStore) authoritativeUserByID(id string) (*User, error) { return s.lookupSSOUser(id) }

// mfaManagedUser validates the account for MFA management (enrolment, disable, renewal): it exists, is not disabled, is not SSO, the policy is on.
func (s *SessionStore) mfaManagedUser(userID string) (*User, error) {
	u, err := s.authoritativeUserByID(userID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, ErrNotFound
	}
	if u.Disabled {
		return nil, ErrAccountDisabled
	}
	if MFAExempt(u) {
		return nil, ErrMFANotApplicable
	}
	if !s.MFAPolicy().Enabled {
		return nil, ErrMFADisabled
	}
	return u, nil
}

// MFAStatusFor returns the account's MFA state (exempt for an SSO account, not an error).
func (s *SessionStore) MFAStatusFor(userID string) (MFAStatus, error) {
	u, err := s.authoritativeUserByID(userID)
	if err != nil {
		return MFAStatus{}, err
	}
	if u == nil {
		return MFAStatus{}, ErrNotFound
	}
	pol := s.MFAPolicy()
	st := MFAStatus{PolicyEnabled: pol.Enabled, Level: pol.Required, Methods: []string{"totp"}}
	if MFAExempt(u) {
		st.Exempt, st.ExemptReason = true, "sso"
		return st, nil
	}
	enrolled, err := s.mfaEnrolledNow(u)
	if err != nil {
		return MFAStatus{}, err
	}
	st.Enrolled = enrolled
	if enrolled {
		rec, err := s.mfaLoad(u.ID)
		if err != nil {
			return MFAStatus{}, err
		}
		if !rec.EnrolledAt.IsZero() {
			t := rec.EnrolledAt.UTC()
			st.EnrolledAt = &t
		}
		if st.RecoveryRemaining, err = s.mfaRecoveryRemaining(u.ID); err != nil {
			return MFAStatus{}, err
		}
	}
	st.RequiredForYou = pol.RequiredFor(u)
	st.EnrollmentNeeded = st.RequiredForYou && !enrolled
	return st, nil
}

// reauthenticate re-verifies the account's password for a sensitive MFA operation (local: bcrypt; LDAP: a directory bind). A wrong password is COUNTED like a password
// failure (the same lock counter): a stolen session cookie cannot try the password without limit.
func (s *SessionStore) reauthenticate(u *User, password string, meta LoginMeta) error {
	// The same rule as password login: verification is serialised per account, the lock state is re-read in the critical section (mfa_attempts.go).
	release := s.accounts.lock(u.ID)
	defer release()
	if cur := s.lookupUserByID(u.ID); cur != nil {
		u = cur
	}
	if u.IsLocked(time.Now()) {
		return &LockedError{Until: u.LockedUntil}
	}
	pol := s.Policy()
	switch u.AuthSource {
	case "ldap":
		cfg, ok := s.ldapActive()
		if !ok {
			return ErrDirectoryUnavailable
		}
		if _, err := cfg.Authenticate(u.Username, password); err != nil {
			if errors.Is(err, ErrLDAPUnavailable) {
				return ErrDirectoryUnavailable
			}
			return s.failureOutcome(u, s.recordPasswordFailure(u, pol), meta, "password")
		}
	default:
		if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
			return s.failureOutcome(u, s.recordPasswordFailure(u, pol), meta, "password")
		}
	}
	return nil
}

// ErrLocalPasswordRequired: the operation requires an account with a local password (an SSO/LDAP account has no local password).
var ErrLocalPasswordRequired = lerr("bu işlem yerel parolalı bir yönetici hesabı ister", "this action needs an administrator account with a local password")

// ReauthenticateLocal re-verifies the LOCAL password of the account in the session for a critical operation (adding/removing a cluster node, update, virtual IP, cluster setup).
// The same path as login and password change (SEC-02 R2): the account is read from the source (database), verification is serialised per account, it is not
// tried on a locked account (*LockedError), a wrong password is recorded on the lock counter shared by all nodes. Otherwise a stolen administrator session could have tried the password
// without hitting the lock with the in-memory limit counted separately on each node.
func (s *SessionStore) ReauthenticateLocal(userID, password string, meta LoginMeta) error {
	u, err := s.authoritativeUserByID(userID)
	if err != nil {
		return err
	}
	if u == nil || u.Disabled {
		return ErrInvalidCredentials
	}
	if u.AuthSource != "" && u.AuthSource != "local" {
		return ErrLocalPasswordRequired
	}
	return s.reauthenticate(u, password, meta)
}

// mfaLockoutParams is the lock threshold/duration for MFA failures: the same as in the password policy but at most mfaLockoutCap; if lockout is off in the policy (0) there is still
// a limit (a six-digit code cannot be tried without limit).
func mfaLockoutParams(pol PasswordPolicy) (threshold, minutes int) {
	threshold, minutes = pol.LockoutThreshold, pol.LockoutMinutes
	if threshold <= 0 || threshold > mfaLockoutCap {
		threshold = mfaLockoutCap // the policy allows up to 50; for a six-digit code at most mfaLockoutCap guesses per lockout
	}
	if minutes <= 0 {
		minutes = 30
	}
	return threshold, minutes
}

// verifySecondFactor verifies the code (TOTP or recovery code) against the account's MFA and consumes it if valid (the TOTP step advances / the recovery code is burned).
// ok=false shows that the code is wrong (not an error); err shows that verification could not be done (database/key).
func (s *SessionStore) verifySecondFactor(u *User, code string) (factor string, ok bool, err error) {
	rec, err := s.mfaLoad(u.ID)
	if err != nil {
		return "", false, err
	}
	if !rec.Enabled || rec.SecretEnc == "" {
		return "", false, nil
	}
	if norm, isTOTP := NormalizeTOTPCode(code); isTOTP {
		secret, derr := secrets.DecryptWith(mfaKey(), rec.SecretEnc)
		if derr != nil {
			return "", false, derr
		}
		step, matched := MatchTOTP(secret, norm, mfaNow(), rec.LastStep)
		if !matched {
			return "", false, nil
		}
		won, aerr := s.mfaAdvanceStep(u.ID, step)
		if aerr != nil {
			return "", false, aerr
		}
		return "totp", won, nil // won=false: the same code was used in another concurrent request (reuse)
	}
	if canon, isRecovery := NormalizeRecoveryCode(code); isRecovery {
		used, uerr := s.mfaUseRecoveryCode(u.ID, recoveryCodeHash(u.ID, canon))
		if uerr != nil {
			return "", false, uerr
		}
		return "recovery", used, nil
	}
	return "", false, nil
}

// requireSecondFactor requires verification of the existing MFA (ErrMFACodeRequired if the code is empty). The attempt is reserved on the account's shared lock counter BEFORE the code is evaluated
// (mfa_attempts.go): a wrong code stays counted, a correct code is given back. The factor used ("totp" | "recovery") is returned; a recovery code is burned once and
// gets an audit record (for device change/disable/code renewal a recovery code is also a valid verification; which one was used must not be lost).
func (s *SessionStore) requireSecondFactor(u *User, code string, meta LoginMeta) (string, error) {
	if strings.TrimSpace(code) == "" {
		return "", ErrMFACodeRequired
	}
	charge, err := s.mfaChargeAttempt(u)
	if err != nil {
		var locked *LockedError
		if errors.As(err, &locked) {
			return "", err
		}
		return "", s.mfaUnavailable(u, err)
	}
	factor, ok, verr := s.verifySecondFactor(u, code)
	if verr != nil {
		s.mfaRefundAttempt(u, charge)
		return "", s.mfaUnavailable(u, verr)
	}
	if !ok {
		return "", s.mfaFailureOutcome(u, charge, meta)
	}
	s.mfaRefundAttempt(u, charge) // a correct code is not counted as a failure
	if factor == "recovery" {
		remaining, _ := s.mfaRecoveryRemaining(u.ID)
		emit(context.Background(), mfaEvent(u, "mfa_recovery_code_used", "success", "warning", meta, map[string]any{"remaining": remaining, "purpose": "reauthentication"}))
	}
	return factor, nil
}

func (s *SessionStore) mfaUnavailable(u *User, cause error) error {
	emit(context.Background(), Event{Category: "auth", Action: "mfa_unavailable", Outcome: "failure", Severity: "high", Actor: u.Username, ActorRole: string(u.Role),
		Details: map[string]any{"error": cause.Error()}})
	return ErrMFAUnavailable
}

// ---- enrolment ----

// MFAEnrollStart is the information given to the UI at the start of the enrolment. The secret key is visible only here (and in the QR); the server keeps no state until the enrolment
// completes: Token is a record, sealed with the server key (AES-GCM), that binds the secret key to the account and to a time.
type MFAEnrollStart struct {
	Secret    string    `json:"secret"`
	URI       string    `json:"otpauth_uri"`
	Token     string    `json:"enroll_token"`
	ExpiresAt time.Time `json:"expires_at"`
	Replacing bool      `json:"replacing"`
	Issuer    string    `json:"issuer"`
	Account   string    `json:"account"`
}

type enrollClaims struct {
	UID    string `json:"u"`
	Secret string `json:"s"`
	Exp    int64  `json:"e"`
	Gen    int64  `json:"g"` // enrolment generation: the mfa_enrolled_at at the start (us; 0 if there is no enrolment)
}

func sealEnrollToken(c enrollClaims) (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return secrets.EncryptWith(mfaKey(), "qs-mfa-enroll\x00"+string(raw))
}

func openEnrollToken(tok string) (enrollClaims, error) {
	var c enrollClaims
	if len(tok) == 0 || len(tok) > 1024 {
		return c, ErrMFAEnrollmentInvalid
	}
	plain, err := secrets.DecryptWith(mfaKey(), tok)
	if err != nil || !strings.HasPrefix(plain, "qs-mfa-enroll\x00") {
		return c, ErrMFAEnrollmentInvalid
	}
	if json.Unmarshal([]byte(strings.TrimPrefix(plain, "qs-mfa-enroll\x00")), &c) != nil || c.UID == "" || c.Secret == "" {
		return enrollClaims{}, ErrMFAEnrollmentInvalid
	}
	if time.Now().Unix() > c.Exp {
		return enrollClaims{}, ErrMFAEnrollmentInvalid
	}
	return c, nil
}

// BeginMFAEnrollment starts the enrolment process: it re-verifies the password; if MFA is already on (device change) it additionally requires a valid code. It generates a new
// secret key but does NOT save it YET: the enrolment is completed with ConfirmMFAEnrollment when the first code is verified.
func (s *SessionStore) BeginMFAEnrollment(userID, password, code string, meta LoginMeta) (*MFAEnrollStart, error) {
	u, err := s.mfaManagedUser(userID)
	if err != nil {
		return nil, err
	}
	if mfaKeyUnsafe() {
		return nil, ErrMFAKeyNotConfigured
	}
	if err := s.reauthenticate(u, password, meta); err != nil {
		return nil, err
	}
	enrolled, err := s.mfaEnrolledNow(u)
	if err != nil {
		return nil, s.mfaUnavailable(u, err)
	}
	gen := int64(0)
	factor := ""
	if enrolled {
		if factor, err = s.requireSecondFactor(u, code, meta); err != nil {
			return nil, err
		}
		rec, err := s.mfaLoad(u.ID)
		if err != nil {
			return nil, s.mfaUnavailable(u, err)
		}
		if !rec.EnrolledAt.IsZero() {
			gen = rec.EnrolledAt.UnixMicro()
		}
	}
	secret, err := NewTOTPSecret()
	if err != nil {
		return nil, err
	}
	exp := time.Now().Add(mfaEnrollTokenTTL)
	tok, err := sealEnrollToken(enrollClaims{UID: u.ID, Secret: secret, Exp: exp.Unix(), Gen: gen})
	if err != nil {
		return nil, err
	}
	issuer := MFAIssuer()
	emit(context.Background(), mfaEvent(u, "mfa_enroll_started", "success", "info", meta, map[string]any{"replacing": enrolled, "factor": factor}))
	return &MFAEnrollStart{Secret: secret, URI: OTPAuthURI(issuer, u.Username, secret), Token: tok, ExpiresAt: exp, Replacing: enrolled, Issuer: issuer, Account: u.Username}, nil
}

// ConfirmMFAEnrollment verifies the first code and completes the enrolment and returns the new recovery codes (plain text, ONLY now). A wrong code does not lock the account:
// the party who generates the secret key is already the user themselves; a wrong code means merely mistyped.
func (s *SessionStore) ConfirmMFAEnrollment(userID, token, code string, meta LoginMeta) (codes []string, replaced bool, err error) {
	u, err := s.mfaManagedUser(userID)
	if err != nil {
		return nil, false, err
	}
	if mfaKeyUnsafe() {
		return nil, false, ErrMFAKeyNotConfigured
	}
	claims, err := openEnrollToken(token)
	if err != nil || claims.UID != u.ID {
		return nil, false, ErrMFAEnrollmentInvalid
	}
	step, ok := MatchTOTP(claims.Secret, code, mfaNow(), 0)
	if !ok {
		return nil, false, ErrMFAInvalidCode
	}
	enc, err := secrets.EncryptWith(mfaKey(), claims.Secret)
	if err != nil {
		return nil, false, err
	}
	codes, err = GenerateRecoveryCodes()
	if err != nil {
		return nil, false, err
	}
	hashes := make([]string, 0, len(codes))
	for _, c := range codes {
		canon, _ := NormalizeRecoveryCode(c)
		hashes = append(hashes, recoveryCodeHash(u.ID, canon))
	}
	gen := time.Time{}
	if claims.Gen != 0 {
		gen = time.UnixMicro(claims.Gen)
		replaced = true
	}
	if err := s.mfaWriteEnabled(u.ID, enc, step, gen, hashes); err != nil {
		if errors.Is(err, ErrMFAEnrollmentStale) {
			return nil, false, ErrMFAEnrollmentInvalid
		}
		return nil, false, err
	}
	s.invalidateMFAGate(u.ID)
	// If the device was CHANGED the account's other sessions are closed (there may be a lost/compromised device problem; as with a password change); at the first enrolment they stay open.
	revoked := false
	if replaced && meta.SessionToken != "" {
		s.revokeUserSessionsExcept(u.ID, meta.SessionToken)
		revoked = true
	}
	emit(context.Background(), mfaEvent(u, "mfa_enrolled", "success", "", meta, map[string]any{"method": "totp", "replaced": replaced, "other_sessions_revoked": revoked}))
	return codes, replaced, nil
}

// DisableMFA turns off the account's MFA: it requires the password + a valid code. If the policy makes MFA mandatory for this account it cannot be disabled (device change exists).
func (s *SessionStore) DisableMFA(userID, password, code string, meta LoginMeta) error {
	u, err := s.mfaManagedUser(userID)
	if err != nil {
		return err
	}
	if err := s.reauthenticate(u, password, meta); err != nil {
		return err
	}
	enrolled, err := s.mfaEnrolledNow(u)
	if err != nil {
		return s.mfaUnavailable(u, err)
	}
	if !enrolled {
		return ErrMFANotEnrolled
	}
	if s.MFAPolicy().RequiredFor(u) {
		return ErrMFARequiredForAccount
	}
	factor, err := s.requireSecondFactor(u, code, meta)
	if err != nil {
		return err
	}
	if err := s.mfaWriteDisabled(u.ID); err != nil {
		return err
	}
	s.invalidateMFAGate(u.ID)
	revoked := false
	if meta.SessionToken != "" {
		s.revokeUserSessionsExcept(u.ID, meta.SessionToken)
		revoked = true
	}
	emit(context.Background(), mfaEvent(u, "mfa_disabled", "success", "warning", meta, map[string]any{"self_service": true, "factor": factor, "other_sessions_revoked": revoked}))
	return nil
}

// RegenerateRecoveryCodes renews the recovery codes (the old ones become invalid): it requires the password + a valid code; it returns the new codes ONLY now.
func (s *SessionStore) RegenerateRecoveryCodes(userID, password, code string, meta LoginMeta) ([]string, error) {
	u, err := s.mfaManagedUser(userID)
	if err != nil {
		return nil, err
	}
	if err := s.reauthenticate(u, password, meta); err != nil {
		return nil, err
	}
	enrolled, err := s.mfaEnrolledNow(u)
	if err != nil {
		return nil, s.mfaUnavailable(u, err)
	}
	if !enrolled {
		return nil, ErrMFANotEnrolled
	}
	factor, err := s.requireSecondFactor(u, code, meta)
	if err != nil {
		return nil, err
	}
	codes, err := GenerateRecoveryCodes()
	if err != nil {
		return nil, err
	}
	hashes := make([]string, 0, len(codes))
	for _, c := range codes {
		canon, _ := NormalizeRecoveryCode(c)
		hashes = append(hashes, recoveryCodeHash(u.ID, canon))
	}
	if err := s.mfaReplaceRecovery(u.ID, hashes); err != nil {
		return nil, err
	}
	emit(context.Background(), mfaEvent(u, "mfa_recovery_codes_regenerated", "success", "", meta, map[string]any{"factor": factor}))
	return codes, nil
}

// ResetMFA is an authorised person resetting another account's MFA (when the device and codes are lost): the secret key/codes are deleted, all of the account's
// sessions are closed. If the account has no MFA it returns false (not an error; idempotent). The audit record is the caller's responsibility (it knows who reset it).
func (s *SessionStore) ResetMFA(userID string) (wasEnrolled bool, err error) {
	u, err := s.authoritativeUserByID(userID)
	if err != nil {
		return false, err
	}
	if u == nil {
		return false, ErrNotFound
	}
	if MFAExempt(u) {
		return false, ErrMFANotApplicable
	}
	enrolled, err := s.mfaEnrolledNow(u)
	if err != nil {
		return false, err
	}
	if !enrolled {
		s.mfaChallengesDelete(u.ID)
		return false, nil
	}
	if err := s.mfaWriteDisabled(u.ID); err != nil {
		return false, err
	}
	s.revokeUserSessionsExcept(u.ID, "")
	s.invalidateMFAGate(u.ID)
	return true, nil
}

// ---- the two stages of login ----

// mfaLoginChallenge opens a challenge if a second step is needed for the account whose password has been verified. If needed=false login continues as before.
// The decision is made by the SOURCE, not the cache (a stale "no MFA" cannot bypass the second step); if it cannot be read the login is rejected (in the safe direction).
func (s *SessionStore) mfaLoginChallenge(u *User, method string, groups []string, mustChange bool, policyOK *bool, meta LoginMeta) (*MFARequiredError, bool, error) {
	if MFAExempt(u) || !s.MFAPolicy().Enabled {
		return nil, false, nil
	}
	enrolled, err := s.mfaEnrolledNow(u)
	if err != nil {
		return nil, false, s.mfaUnavailable(u, err)
	}
	if !enrolled {
		return nil, false, nil
	}
	tok, exp, err := s.mfaChallengeCreate(mfaChallenge{UserID: u.ID, Method: method, Groups: groups, MustChange: mustChange, PolicyOK: policyOK, IP: meta.IP, UserAgent: meta.UserAgent})
	if err != nil {
		return nil, false, s.mfaUnavailable(u, err)
	}
	emit(context.Background(), Event{Category: "auth", Action: "mfa_challenge_issued", Outcome: "success", Severity: "info", Actor: u.Username, ActorRole: string(u.Role), AuthMethod: method, IP: meta.IP})
	return &MFARequiredError{Token: tok, ExpiresAt: exp}, true, nil
}

// MFALoginResult is returned when the second step completes successfully.
type MFALoginResult struct {
	Session           *Session
	Factor            string // totp | recovery
	RecoveryRemaining int
}

// VerifyMFAChallenge completes the second step: if the code is correct it opens the session. The challenge's attempt allowance and the account's shared lock counter are reserved atomically BEFORE the code
// is evaluated (mfa_attempts.go): hundreds of concurrent requests cannot evaluate more guesses than the attempt count. A wrong code stays counted
// (the account is locked at the threshold); a correct code resets the counter (completeLogin). The challenge is single use.
func (s *SessionStore) VerifyMFAChallenge(token, code string, meta LoginMeta) (*MFALoginResult, error) {
	ch, err := s.mfaChallengeReserve(token)
	if err != nil {
		return nil, ErrMFAUnavailable
	}
	if ch == nil {
		return nil, ErrMFAChallengeInvalid
	}
	u, err := s.authoritativeUserByID(ch.UserID)
	if err != nil {
		s.mfaChallengeRefund(token)
		return nil, ErrMFAUnavailable
	}
	if u == nil {
		_, _ = s.mfaChallengeConsume(token)
		return nil, ErrMFAChallengeInvalid
	}
	now := time.Now()
	fail := func(err error) error { return &MFAFailure{Username: u.Username, Method: ch.Method, Err: err} }
	if u.Disabled {
		_, _ = s.mfaChallengeConsume(token)
		emit(context.Background(), Event{Category: "auth", Action: "login_blocked_disabled", Outcome: "denied", Severity: "warning", Actor: u.Username, ActorRole: string(u.Role), AuthMethod: ch.Method, IP: meta.IP})
		return nil, fail(ErrAccountDisabled)
	}
	if u.IsLocked(now) {
		_, _ = s.mfaChallengeConsume(token)
		return nil, fail(&LockedError{Until: u.LockedUntil})
	}
	charge, cerr := s.mfaChargeAttempt(u)
	if cerr != nil {
		var locked *LockedError
		switch {
		case errors.As(cerr, &locked):
			_, _ = s.mfaChallengeConsume(token)
			return nil, fail(cerr)
		case errors.Is(cerr, ErrNotFound):
			_, _ = s.mfaChallengeConsume(token)
			return nil, ErrMFAChallengeInvalid
		}
		s.mfaChallengeRefund(token)
		return nil, fail(s.mfaUnavailable(u, cerr))
	}
	factor, ok, verr := s.verifySecondFactor(u, code)
	if verr != nil {
		s.mfaRefundAttempt(u, charge)
		s.mfaChallengeRefund(token)
		return nil, fail(s.mfaUnavailable(u, verr))
	}
	if !ok {
		// Even if the attempts run out the record is not deleted here: mfaChallengeReserve already rejects a new attempt, the record is cleaned when it expires. Deleting made
		// the consume (mfaChallengeConsume) of a request that was progressing concurrently with the correct code on the same challenge useless: none of them passed.
		return nil, fail(s.mfaFailureOutcome(u, charge, meta))
	}
	won, cerr := s.mfaChallengeConsume(token)
	if cerr != nil {
		s.mfaRefundAttempt(u, charge)
		return nil, ErrMFAUnavailable
	}
	if !won { // a concurrent other verification has already consumed this challenge
		s.mfaRefundAttempt(u, charge)
		return nil, ErrMFAChallengeInvalid
	}
	// Between the password step and this moment the account's "must change password" flag may have been set: the snapshot in the challenge CANNOT REMOVE it (it can only add).
	sess, err := s.completeLogin(u, ch.Method, ch.Groups, ch.MustChange || u.MustChangePassword, ch.PolicyOK, meta)
	if err != nil {
		return nil, err
	}
	res := &MFALoginResult{Session: sess, Factor: factor}
	if n, rerr := s.mfaRecoveryRemaining(u.ID); rerr == nil {
		res.RecoveryRemaining = n
	}
	if factor == "recovery" {
		emit(context.Background(), Event{Category: "auth", Action: "mfa_recovery_code_used", Outcome: "success", Severity: "warning", Actor: u.Username, ActorRole: string(u.Role), AuthMethod: ch.Method,
			IP: meta.IP, UserAgent: meta.UserAgent, RequestID: meta.RequestID, Details: map[string]any{"remaining": res.RecoveryRemaining, "purpose": "login"}})
	}
	return res, nil
}

// MFAEnabledSet gives the account id -> "is MFA enrolled" map from its SOURCE (administrator screens rely on this, not the stale cache). nil if it cannot be read.
func (s *SessionStore) MFAEnabledSet() map[string]bool {
	out := map[string]bool{}
	if db := s.getDB(); db != nil {
		rows, err := db.Query(`SELECT id, mfa_enabled FROM auth_users`)
		if err != nil {
			return nil
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var en bool
			if rows.Scan(&id, &en) == nil {
				out[id] = en
			}
		}
		if rows.Err() != nil {
			return nil
		}
		return out
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	for id := range s.mfa.state {
		out[id] = true
	}
	return out
}
