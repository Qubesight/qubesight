// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/ldaptest"
)

// Built-in two-step verification (EE-15): flow tests with the in-memory store. The clock is fixed (mfaNow); code generation is RFC 6238 itself.

const mfaPass = "Tr0ub4dor&3-Kv7x"

var mfaMeta0 = LoginMeta{IP: "10.9.9.9", UserAgent: "mfa-test"}

// mfaClock fixes the verification clock and allows moving it forward.
type mfaClock struct{ t time.Time }

func useMFAClock(t *testing.T) *mfaClock {
	t.Helper()
	c := &mfaClock{t: time.Unix(1_800_000_010, 0)}
	old := mfaNow
	mfaNow = func() time.Time { return c.t }
	t.Cleanup(func() { mfaNow = old })
	return c
}

func (c *mfaClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newMFAUser(t *testing.T, s *SessionStore, name string, role Role) *User {
	t.Helper()
	u, _, err := s.CreateManagedUser(NewUserSpec{Username: name, Role: role, Password: mfaPass, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// newSettledMFAUser creates an account that has completed the mandatory password change at first login (so the "change password" gate does not intervene in HTTP tests).
func newSettledMFAUser(t *testing.T, s *SessionStore, name string, role Role) *User {
	t.Helper()
	u := newMFAUser(t, s, name, role)
	s.mutateUser(u.ID, func(x *User) { x.MustChangePassword = false })
	_ = s.exec(`UPDATE auth_users SET must_change_password = FALSE WHERE id = $1`, u.ID)
	return u
}

func codeNow(t *testing.T, secret string) string {
	t.Helper()
	c, err := TOTPCodeAt(secret, mfaNow())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// enrollMFA completes the enrolment (password -> secret key -> first code) and returns the secret key and the recovery codes. The clock is advanced one step:
// the code used at enrolment counts as "used", a new code is needed at the next login.
func enrollMFA(t *testing.T, s *SessionStore, clock *mfaClock, u *User) (string, []string) {
	t.Helper()
	return enrollMFAWith(t, s, clock, u, mfaPass)
}

func enrollMFAWith(t *testing.T, s *SessionStore, clock *mfaClock, u *User, password string) (string, []string) {
	t.Helper()
	start, err := s.BeginMFAEnrollment(u.ID, password, "", mfaMeta0)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	codes, _, err := s.ConfirmMFAEnrollment(u.ID, start.Token, codeNow(t, start.Secret), mfaMeta0)
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	clock.advance(30 * time.Second)
	return start.Secret, codes
}

func mfaChallengeFor(t *testing.T, s *SessionStore, username string) string {
	t.Helper()
	_, err := s.AuthenticateMeta(username, mfaPass, mfaMeta0)
	var req *MFARequiredError
	if !errors.As(err, &req) || !strings.HasPrefix(req.Token, "mc_") {
		t.Fatalf("ikinci adım bekleniyordu: %v", err)
	}
	return req.Token
}

func TestMFAUserWithoutMFASignsInAsBefore(t *testing.T) {
	s := newPolicyStore(t, nil)
	newMFAUser(t, s, "plain.user", RoleAnalyst)
	sess, err := s.AuthenticateMeta("plain.user", mfaPass, mfaMeta0)
	if err != nil || sess == nil {
		t.Fatalf("MFA'sız hesap eskisi gibi girmeli: %v", err)
	}
	if st, _ := s.MFAStatusFor(sess.UserID); !st.PolicyEnabled || st.Enrolled || st.Level != MFARequiredNone || st.EnrollmentNeeded {
		t.Fatalf("varsayılan durum: %+v", st)
	}
}

func TestMFALoginIsTwoStepAndOpensNoSessionBeforeTheSecondFactor(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "mfa.ali", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)

	sessionsBefore := func() int { s.mu.RLock(); defer s.mu.RUnlock(); return len(s.sessions) }
	n := sessionsBefore()
	sess, err := s.AuthenticateMeta("mfa.ali", mfaPass, mfaMeta0)
	var req *MFARequiredError
	if sess != nil || !errors.As(err, &req) {
		t.Fatalf("parola doğru ama oturum AÇILMAMALI, ikinci adım beklenmeli: %v %v", sess, err)
	}
	if sessionsBefore() != n {
		t.Fatal("ikinci adımdan önce hiçbir oturum açılmamalı")
	}
	if got, _ := s.GetUser("mfa.ali"); !got.LastLoginAt.IsZero() {
		t.Fatal("ikinci adım bitmeden son giriş zamanı yazılmamalı")
	}

	// wrong code: error + lock counter
	if _, err := s.VerifyMFAChallenge(req.Token, "000000", mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("yanlış kod: %v", err)
	}
	var mf *MFAFailure
	if _, err := s.VerifyMFAChallenge(req.Token, "111111", mfaMeta0); !errors.As(err, &mf) || mf.Username != "mfa.ali" || mf.Method != "local" {
		t.Fatalf("başarısızlık hangi hesap için olduğunu taşımalı: %v", err)
	}
	if got, _ := s.GetUser("mfa.ali"); got.FailedAttempts != 2 {
		t.Fatalf("yanlış kodlar kilit sayacına işlenmeli: %d", got.FailedAttempts)
	}

	res, err := s.VerifyMFAChallenge(req.Token, codeNow(t, secret), mfaMeta0)
	if err != nil || res.Session == nil || res.Factor != "totp" || res.Session.Username != "mfa.ali" || res.Session.AuthMethod != "local" {
		t.Fatalf("doğru kod oturum açmalı: %+v %v", res, err)
	}
	if got, _ := s.GetUser("mfa.ali"); got.FailedAttempts != 0 || got.LastLoginAt.IsZero() || got.LastLoginIP != mfaMeta0.IP {
		t.Fatalf("başarıdan sonra sayaç sıfırlanmalı, son giriş yazılmalı: %+v", got)
	}
	if _, ok := s.ValidateToken(res.Session.Token); !ok {
		t.Fatal("açılan oturum geçerli olmalı")
	}
}

func TestMFAChallengeIsSingleUse(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "once.only", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	tok := mfaChallengeFor(t, s, "once.only")
	if _, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); err != nil {
		t.Fatal(err)
	}
	clock.advance(30 * time.Second)
	if _, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("kullanılmış meydan okuma ikinci kez geçmemeli (yeni, geçerli kodla bile): %v", err)
	}
}

func TestMFATOTPCodeCannotBeReusedAcrossLogins(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "replay.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	code := codeNow(t, secret)
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "replay.me"), code, mfaMeta0); err != nil {
		t.Fatal(err)
	}
	// the same code (the same step) in another login, even with another challenge: rejected
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "replay.me"), code, mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("yeniden kullanılan kod reddedilmeli: %v", err)
	}
	// the previous step's code no longer passes either (even if it is within the window)
	prev, _ := TOTPCodeAt(secret, mfaNow().Add(-30*time.Second))
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "replay.me"), prev, mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("eski adımın kodu reddedilmeli: %v", err)
	}
	// the next step's code passes
	clock.advance(30 * time.Second)
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "replay.me"), codeNow(t, secret), mfaMeta0); err != nil {
		t.Fatalf("yeni adımın kodu geçmeli: %v", err)
	}
}

func TestMFAWrongCodesBurnTheChallengeAndLockTheAccount(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil) // default: 10 failed attempts -> lock
	u := newMFAUser(t, s, "brute.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)

	tok := mfaChallengeFor(t, s, "brute.me")
	for i := 0; i < mfaChallengeMaxAttempts; i++ {
		if _, err := s.VerifyMFAChallenge(tok, "000000", mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
			t.Fatalf("deneme %d: %v", i, err)
		}
	}
	// attempts used up: even with the CORRECT code this challenge is dead; the password must be entered again
	if _, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("tükenen meydan okuma doğru kodu bile kabul etmemeli: %v", err)
	}
	// a new password login gives a new challenge but the COUNTER HAS NOT BEEN RESET (the password step cannot clear the counter)
	tok2 := mfaChallengeFor(t, s, "brute.me")
	if got, _ := s.GetUser("brute.me"); got.FailedAttempts != mfaChallengeMaxAttempts {
		t.Fatalf("parola adımı MFA başarısızlık sayacını sıfırlamamalı: %d", got.FailedAttempts)
	}
	var lastErr error
	for i := 0; i < mfaChallengeMaxAttempts; i++ {
		_, lastErr = s.VerifyMFAChallenge(tok2, "000000", mfaMeta0)
	}
	var locked *LockedError
	if !errors.As(lastErr, &locked) {
		t.Fatalf("10. başarısızlıkta hesap kilitlenmeli: %v", lastErr)
	}
	if _, err := s.AuthenticateMeta("brute.me", mfaPass, mfaMeta0); !errors.As(err, &locked) {
		t.Fatalf("kilitli hesap doğru parolayla bile meydan okuma alamaz: %v", err)
	}
	if _, err := s.VerifyMFAChallenge(mfaChallengeForLocked(t, s), codeNow(t, secret), mfaMeta0); err == nil {
		t.Fatal("kilitli hesap hiçbir şeyle oturum açamaz")
	}
}

// mfaChallengeForLocked returns a hand-forged (non-existent) token belonging to a locked account: the lock invalidates the challenge too.
func mfaChallengeForLocked(t *testing.T, s *SessionStore) string {
	t.Helper()
	return "mc_" + strings.Repeat("a", 64)
}

func TestMFAFailuresAreLimitedEvenWhenPasswordLockoutIsOff(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold = 0 }) // password lock off
	u := newMFAUser(t, s, "no.lock", RoleAnalyst)
	enrollMFA(t, s, clock, u)
	var last error
	for round := 0; round < 3; round++ {
		tok := mfaChallengeFor(t, s, "no.lock")
		for i := 0; i < mfaChallengeMaxAttempts; i++ {
			_, last = s.VerifyMFAChallenge(tok, "000000", mfaMeta0)
		}
		if last != nil {
			var locked *LockedError
			if errors.As(last, &locked) {
				return // locked on the 10th failure: expected
			}
		}
	}
	t.Fatalf("parola kilidi kapalıyken bile altı haneli kod sınırsız denenememeli (son hata: %v)", last)
}

func TestMFARecoveryCodeIsSingleUse(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "lost.phone", RoleAnalyst)
	_, codes := enrollMFA(t, s, clock, u)
	if len(codes) != recoveryCodeCount {
		t.Fatalf("%d kurtarma kodu", len(codes))
	}
	typed := strings.ToLower(strings.ReplaceAll(codes[0], "-", " ")) // it passes even when written with lower case and spaces
	res, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "lost.phone"), typed, mfaMeta0)
	if err != nil || res.Factor != "recovery" || res.RecoveryRemaining != recoveryCodeCount-1 {
		t.Fatalf("kurtarma kodu girişi: %+v %v", res, err)
	}
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "lost.phone"), codes[0], mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("kullanılmış kurtarma kodu ikinci kez geçmemeli: %v", err)
	}
	if st, _ := s.MFAStatusFor(u.ID); st.RecoveryRemaining != recoveryCodeCount-1 {
		t.Fatalf("kalan kod sayısı: %d", st.RecoveryRemaining)
	}
	// another account's code does not pass on this account (the digest is bound to the account)
	other := newMFAUser(t, s, "other.user", RoleAnalyst)
	_, otherCodes := enrollMFA(t, s, clock, other)
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "lost.phone"), otherCodes[0], mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("başka hesabın kurtarma kodu geçmemeli: %v", err)
	}
	// the remaining codes work
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "lost.phone"), codes[1], mfaMeta0); err != nil {
		t.Fatalf("kalan kod çalışmalı: %v", err)
	}
}

func addSSOUser(s *SessionStore, name string, role Role) *User {
	u := &User{ID: "oidc-" + name, Username: name, Role: role, AuthSource: "oidc", PasswordHash: "!oidc", CreatedAt: time.Now()}
	s.mu.Lock()
	s.users[strings.ToLower(name)] = u
	s.mu.Unlock()
	return u
}

func TestMFAIsNotAppliedToSSOAccounts(t *testing.T) {
	s := newPolicyStore(t, nil)
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, nil); err != nil {
		t.Fatal(err)
	}
	u := addSSOUser(s, "sso.ali", RoleAdmin)
	st, err := s.MFAStatusFor(u.ID)
	if err != nil || !st.Exempt || st.ExemptReason != "sso" || st.RequiredForYou || st.EnrollmentNeeded || st.Enrolled {
		t.Fatalf("SSO hesabı muaf olmalı: %+v %v", st, err)
	}
	if _, err := s.BeginMFAEnrollment(u.ID, "x", "", mfaMeta0); !errors.Is(err, ErrMFANotApplicable) {
		t.Fatalf("SSO hesabı kayıt başlatamamalı: %v", err)
	}
	if _, err := s.ResetMFA(u.ID); !errors.Is(err, ErrMFANotApplicable) {
		t.Fatalf("SSO hesabı için sıfırlama anlamsız: %v", err)
	}
	// gate: both the session's method and the account's source count as an exemption
	for _, sess := range []*Session{{UserID: u.ID, AuthMethod: "oidc", Role: RoleAdmin}, {UserID: u.ID, AuthMethod: "local", Role: RoleAdmin}} {
		if s.mfaGateFresh(sess) {
			t.Fatalf("SSO hesabı/oturumu kapıya takılmamalı: %+v", sess)
		}
	}
	// no challenge is opened for an SSO account (exempt)
	if _, needed, err := s.mfaLoginChallenge(u, "oidc", nil, false, nil, mfaMeta0); needed || err != nil {
		t.Fatalf("SSO için ikinci adım istenmemeli: %v %v", needed, err)
	}
}

func TestMFAPolicyOffSkipsTheSecondStepAndHidesTheFeature(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "kill.switch", RoleAnalyst)
	enrollMFA(t, s, clock, u)
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: false, Required: MFARequiredNone}, nil); err != nil {
		t.Fatal(err)
	}
	if sess, err := s.AuthenticateMeta("kill.switch", mfaPass, mfaMeta0); err != nil || sess == nil {
		t.Fatalf("ilke kapalıyken ikinci adım sorulmamalı: %v", err)
	}
	if st, _ := s.MFAStatusFor(u.ID); st.PolicyEnabled {
		t.Fatalf("durum ilkenin kapalı olduğunu söylemeli: %+v", st)
	}
	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); !errors.Is(err, ErrMFADisabled) {
		t.Fatalf("ilke kapalıyken kayıt yapılamaz: %v", err)
	}
	// when it is turned on again the enrolled account still asks for the second step (the enrolment has not been deleted)
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredNone}, nil); err != nil {
		t.Fatal(err)
	}
	mfaChallengeFor(t, s, "kill.switch")
}

func TestMFAEnrollmentGateFollowsPolicyRoleAndEnrollment(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	admin, _ := s.GetUser("admin")
	analyst := newMFAUser(t, s, "gate.analyst", RoleAnalyst)
	adminSess := &Session{UserID: admin.ID, Username: "admin", AuthMethod: "local", Role: RoleAdmin}
	analystSess := &Session{UserID: analyst.ID, Username: "gate.analyst", AuthMethod: "local", Role: RoleAnalyst}
	s.mu.Lock()
	s.sessions["t-admin"], s.sessions["t-analyst"] = adminSess, analystSess
	s.mu.Unlock()

	if s.MFAEnrollmentRequired(adminSess) || s.MFAEnrollmentRequired(analystSess) {
		t.Fatal("varsayılan ilkede kimse zorlanmaz")
	}
	// admins: only admin/access_manager; if the administrator writing the policy has no MFA themselves it is REJECTED
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAdmins}, admin); !errors.Is(err, ErrMFAPolicyLocksOutActor) {
		t.Fatalf("yönetici kendini kilitleyen ilkeyi kaydedememeli: %v", err)
	}
	if s.MFAPolicy().Required != MFARequiredNone {
		t.Fatal("reddedilen ilke kaydedilmemeli")
	}
	enrollMFAWith(t, s, clock, admin, "SecretAdminPass123!")
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAdmins}, admin); err != nil {
		t.Fatalf("MFA'lı yönetici ilkeyi kaydedebilmeli: %v", err)
	}
	if got := s.MFAPolicy(); got.Required != MFARequiredAdmins || got.UpdatedBy != "admin" || got.UpdatedAt.IsZero() {
		t.Fatalf("ilke: %+v", got)
	}
	// admin is already enrolled: the gate is closed; the analyst is not required
	if s.MFAEnrollmentRequired(adminSess) || s.MFAEnrollmentRequired(analystSess) {
		t.Fatal("kayıtlı yönetici ve zorunlu olmayan analist kapıya takılmamalı")
	}
	// all: the analyst is required too and has no MFA -> the gate is OPEN and the policy record takes effect immediately (the cache is refreshed)
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, admin); err != nil {
		t.Fatal(err)
	}
	if !s.MFAEnrollmentRequired(analystSess) {
		t.Fatal("zorunlu ve MFA'sız analist kapıya takılmalı (açık oturum da)")
	}
	// when the analyst completes enrolment the gate closes
	enrollMFA(t, s, clock, analyst)
	if s.MFAEnrollmentRequired(analystSess) {
		t.Fatal("kayıttan sonra kapı kapanmalı")
	}
	// when the policy is turned off the gate is lifted
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: false, Required: MFARequiredAll}, nil); err != nil {
		t.Fatal(err)
	}
	if s.MFAEnrollmentRequired(adminSess) {
		t.Fatal("ilke kapalıyken kapı olmamalı")
	}
	// an unknown level is rejected
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: "everyone"}, nil); !errors.Is(err, ErrMFAPolicyInvalid) {
		t.Fatalf("bilinmeyen düzey: %v", err)
	}
}

func TestMFAAccessManagerIsCoveredByTheAdminsLevel(t *testing.T) {
	p := MFAPolicy{Enabled: true, Required: MFARequiredAdmins}
	for role, want := range map[Role]bool{RoleAdmin: true, RoleAccessManager: true, RoleAnalyst: false, RoleDBA: false, RoleAuditor: false} {
		if got := p.RequiredFor(&User{Role: role, AuthSource: "local"}); got != want {
			t.Errorf("%s: %v, beklenen %v", role, got, want)
		}
	}
	if (MFAPolicy{Enabled: false, Required: MFARequiredAll}).RequiredFor(&User{Role: RoleAdmin, AuthSource: "local"}) {
		t.Error("ilke kapalıyken hiçbir hesap zorunlu değil")
	}
	if p.RequiredFor(&User{Role: RoleAdmin, AuthSource: "oidc"}) || (MFAPolicy{Enabled: true, Required: MFARequiredAll}).RequiredFor(&User{Role: RoleAnalyst, AuthSource: "oidc"}) {
		t.Error("SSO hesapları her düzeyde muaf")
	}
	if p.RequiredFor(nil) {
		t.Error("nil hesap zorunlu sayılmamalı")
	}
}

func TestMFAEnrollmentNeedsThePasswordAndKeepsFailuresOnTheLockoutCounter(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold, p.LockoutMinutes = 3, 1 })
	u := newMFAUser(t, s, "enroll.pw", RoleAnalyst)
	for i := 0; i < 2; i++ {
		if _, err := s.BeginMFAEnrollment(u.ID, "yanlış", "", mfaMeta0); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("yanlış parola: %v", err)
		}
	}
	var locked *LockedError
	if _, err := s.BeginMFAEnrollment(u.ID, "yanlış", "", mfaMeta0); !errors.As(err, &locked) {
		t.Fatalf("üçüncü yanlış parola hesabı kilitlemeli (çalınmış oturum parolayı sınırsız deneyemez): %v", err)
	}
	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); !errors.As(err, &locked) {
		t.Fatalf("kilitliyken doğru parola da işlem yaptırmaz: %v", err)
	}
	_ = clock
	if err := s.UnlockUser(u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); err != nil {
		t.Fatalf("kilit açılınca kayıt başlar: %v", err)
	}
}

func TestMFAConfirmRejectsTamperedExpiredForeignAndRepeatedTokens(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	a := newMFAUser(t, s, "tok.a", RoleAnalyst)
	b := newMFAUser(t, s, "tok.b", RoleAnalyst)
	start, err := s.BeginMFAEnrollment(a.ID, mfaPass, "", mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if start.Secret == "" || !strings.HasPrefix(start.URI, "otpauth://totp/") || !strings.Contains(start.URI, start.Secret) || start.Replacing {
		t.Fatalf("başlangıç bilgisi: %+v", start)
	}
	code := codeNow(t, start.Secret)

	// wrong first code: an error but the LOCK COUNTER DOES NOT RUN (the user who generated the secret key is the user themselves)
	for i := 0; i < 5; i++ {
		if _, _, err := s.ConfirmMFAEnrollment(a.ID, start.Token, "000000", mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
			t.Fatalf("yanlış ilk kod: %v", err)
		}
	}
	if got, _ := s.GetUser("tok.a"); got.FailedAttempts != 0 {
		t.Fatalf("kayıtta yanlış kod hesabı kilitlememeli: %d", got.FailedAttempts)
	}
	// another account cannot confirm with this token
	if _, _, err := s.ConfirmMFAEnrollment(b.ID, start.Token, code, mfaMeta0); !errors.Is(err, ErrMFAEnrollmentInvalid) {
		t.Fatalf("belirteç başka hesaba ait: %v", err)
	}
	// tampered / forged / empty
	flipped := []byte(start.Token)
	flipped[len(flipped)/2] ^= 0x01
	for _, bad := range []string{string(flipped), "", "garbage", strings.Repeat("A", 2000)} {
		if _, _, err := s.ConfirmMFAEnrollment(a.ID, bad, code, mfaMeta0); !errors.Is(err, ErrMFAEnrollmentInvalid) {
			t.Fatalf("geçersiz belirteç reddedilmeli (%.12q): %v", bad, err)
		}
	}
	// expired
	old, _ := sealEnrollToken(enrollClaims{UID: a.ID, Secret: start.Secret, Exp: time.Now().Add(-time.Second).Unix()})
	if _, _, err := s.ConfirmMFAEnrollment(a.ID, old, code, mfaMeta0); !errors.Is(err, ErrMFAEnrollmentInvalid) {
		t.Fatalf("süresi dolmuş belirteç: %v", err)
	}
	// real token + correct code: passes once
	codes, replaced, err := s.ConfirmMFAEnrollment(a.ID, start.Token, code, mfaMeta0)
	if err != nil || replaced || len(codes) != recoveryCodeCount {
		t.Fatalf("onay: %v %v %d", err, replaced, len(codes))
	}
	if _, _, err := s.ConfirmMFAEnrollment(a.ID, start.Token, code, mfaMeta0); !errors.Is(err, ErrMFAEnrollmentInvalid) {
		t.Fatalf("aynı belirteç ikinci kez onaylanamaz (kayıt kuşağı değişti): %v", err)
	}
	_ = clock
}

func TestMFAReplaceDeviceNeedsACodeAndInvalidatesTheOldSecret(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "swap.phone", RoleAnalyst)
	oldSecret, oldCodes := enrollMFA(t, s, clock, u)

	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); !errors.Is(err, ErrMFACodeRequired) {
		t.Fatalf("MFA açıkken cihaz değiştirme kod ister: %v", err)
	}
	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "000000", mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("yanlış kod: %v", err)
	}
	clock.advance(30 * time.Second)
	start, err := s.BeginMFAEnrollment(u.ID, mfaPass, codeNow(t, oldSecret), mfaMeta0)
	if err != nil || !start.Replacing || start.Secret == oldSecret {
		t.Fatalf("cihaz değiştirme: %+v %v", start, err)
	}
	// until confirmed the old device keeps working
	clock.advance(30 * time.Second)
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "swap.phone"), codeNow(t, oldSecret), mfaMeta0); err != nil {
		t.Fatalf("onay gelene kadar eski cihaz geçerli: %v", err)
	}
	clock.advance(30 * time.Second)
	newCodes, replaced, err := s.ConfirmMFAEnrollment(u.ID, start.Token, codeNow(t, start.Secret), mfaMeta0)
	if err != nil || !replaced || len(newCodes) != recoveryCodeCount {
		t.Fatalf("onay: %v %v", err, replaced)
	}
	clock.advance(30 * time.Second)
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "swap.phone"), codeNow(t, oldSecret), mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("eski cihazın kodu artık geçmemeli: %v", err)
	}
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "swap.phone"), oldCodes[3], mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("eski kurtarma kodları geçersiz olmalı: %v", err)
	}
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "swap.phone"), codeNow(t, start.Secret), mfaMeta0); err != nil {
		t.Fatalf("yeni cihaz geçmeli: %v", err)
	}
}

func TestMFADisableNeedsPasswordAndCodeAndIsBlockedWhenRequired(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "off.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)

	if err := s.DisableMFA(u.ID, "yanlış", codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("yanlış parola: %v", err)
	}
	if err := s.DisableMFA(u.ID, mfaPass, "", mfaMeta0); !errors.Is(err, ErrMFACodeRequired) {
		t.Fatalf("kod yok: %v", err)
	}
	if err := s.DisableMFA(u.ID, mfaPass, "000000", mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("yanlış kod: %v", err)
	}
	// it cannot be disabled if the policy requires it (device change exists)
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DisableMFA(u.ID, mfaPass, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFARequiredForAccount) {
		t.Fatalf("zorunluyken kapatma: %v", err)
	}
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredNone}, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetUser("off.me"); got.FailedAttempts == 0 {
		t.Fatal("yanlış parola/kod denemeleri kilit sayacına işlenmeli")
	}
	if err := s.DisableMFA(u.ID, mfaPass, codeNow(t, secret), mfaMeta0); err != nil {
		t.Fatalf("kapatma: %v", err)
	}
	if st, _ := s.MFAStatusFor(u.ID); st.Enrolled || st.RecoveryRemaining != 0 {
		t.Fatalf("kapatınca kayıt ve kurtarma kodları silinmeli: %+v", st)
	}
	if err := s.DisableMFA(u.ID, mfaPass, "123456", mfaMeta0); !errors.Is(err, ErrMFANotEnrolled) {
		t.Fatalf("kayıtsız hesabı kapatma: %v", err)
	}
	if sess, err := s.AuthenticateMeta("off.me", mfaPass, mfaMeta0); err != nil || sess == nil {
		t.Fatalf("kapatılınca giriş yalnız parolayla: %v", err)
	}
}

func TestMFARegenerateRecoveryCodesInvalidatesTheOldOnes(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "regen.me", RoleAnalyst)
	secret, oldCodes := enrollMFA(t, s, clock, u)
	if _, err := s.RegenerateRecoveryCodes(u.ID, mfaPass, "", mfaMeta0); !errors.Is(err, ErrMFACodeRequired) {
		t.Fatalf("kod gerekli: %v", err)
	}
	newCodes, err := s.RegenerateRecoveryCodes(u.ID, mfaPass, codeNow(t, secret), mfaMeta0)
	if err != nil || len(newCodes) != recoveryCodeCount {
		t.Fatalf("yenileme: %v", err)
	}
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "regen.me"), oldCodes[0], mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("eski kod geçersiz olmalı: %v", err)
	}
	if _, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "regen.me"), newCodes[0], mfaMeta0); err != nil {
		t.Fatalf("yeni kod geçmeli: %v", err)
	}
	other := newMFAUser(t, s, "no.mfa", RoleAnalyst)
	if _, err := s.RegenerateRecoveryCodes(other.ID, mfaPass, "123456", mfaMeta0); !errors.Is(err, ErrMFANotEnrolled) {
		t.Fatalf("kayıtsız hesap: %v", err)
	}
}

func TestMFAResetByAdminRevokesSessionsAndClearsPendingSteps(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "reset.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	res, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "reset.me"), codeNow(t, secret), mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	pending := mfaChallengeFor(t, s, "reset.me")

	was, err := s.ResetMFA(u.ID)
	if err != nil || !was {
		t.Fatalf("sıfırlama: %v %v", was, err)
	}
	if _, ok := s.ValidateToken(res.Session.Token); ok {
		t.Fatal("sıfırlanan hesabın oturumları kapanmalı")
	}
	if _, err := s.VerifyMFAChallenge(pending, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("bekleyen ikinci adım silinmeli: %v", err)
	}
	if st, _ := s.MFAStatusFor(u.ID); st.Enrolled || st.RecoveryRemaining != 0 {
		t.Fatalf("durum: %+v", st)
	}
	if sess, err := s.AuthenticateMeta("reset.me", mfaPass, mfaMeta0); err != nil || sess == nil {
		t.Fatalf("sıfırlanınca yalnız parolayla girer: %v", err)
	}
	if was, err := s.ResetMFA(u.ID); err != nil || was {
		t.Fatalf("ikinci sıfırlama etkisiz olmalı: %v %v", was, err)
	}
	if _, err := s.ResetMFA("yok-boyle-bir-id"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bilinmeyen hesap: %v", err)
	}
}

func TestMFADisabledAccountCannotFinishTheSecondStep(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "gone.between", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	tok := mfaChallengeFor(t, s, "gone.between")
	dis := true
	if _, _, err := s.UpdateUser(u.ID, UserUpdate{Disabled: &dis}); err != nil {
		t.Fatal(err)
	}
	_, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0)
	if !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("devre dışı hesap ikinci adımı geçememeli: %v", err)
	}
	if _, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("meydan okuma tüketilmiş olmalı: %v", err)
	}
}

func TestMFAPasswordChangeRequirementSurvivesTheSecondStep(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "must.change", RoleAnalyst) // account created by the administrator: the password must be changed at first login
	secret, _ := enrollMFA(t, s, clock, u)
	res, err := s.VerifyMFAChallenge(mfaChallengeFor(t, s, "must.change"), codeNow(t, secret), mfaMeta0)
	if err != nil || !res.Session.MustChangePassword {
		t.Fatalf("parola adımında hesaplanan 'parola değişmeli' ikinci adımdan sonra da geçerli: %+v %v", res, err)
	}
}

func TestMFAUnknownOrForgedChallengesAreRejected(t *testing.T) {
	s := newPolicyStore(t, nil)
	for _, tok := range []string{"", "mc_", "mc_" + strings.Repeat("0", 64), strings.Repeat("a", 64), "mc_" + strings.Repeat("z", 500), "../../etc/passwd"} {
		if _, err := s.VerifyMFAChallenge(tok, "123456", mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
			t.Errorf("%.20q: %v", tok, err)
		}
	}
}

func TestMFAChallengeExpiresAndPerUserCapEvictsTheOldest(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "cap.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)

	var toks []string
	for i := 0; i < mfaChallengesPerUser+1; i++ {
		toks = append(toks, mfaChallengeFor(t, s, "cap.me"))
	}
	if _, err := s.VerifyMFAChallenge(toks[0], codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("en eski meydan okuma atılmış olmalı: %v", err)
	}
	// expiry: move the in-memory record's end time to the past
	s.mfa.mu.Lock()
	s.mfa.challenges[sha256Hex(toks[1])].expires = time.Now().Add(-time.Second)
	s.mfa.mu.Unlock()
	if _, err := s.VerifyMFAChallenge(toks[1], codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("süresi dolmuş meydan okuma: %v", err)
	}
	if _, err := s.VerifyMFAChallenge(toks[len(toks)-1], codeNow(t, secret), mfaMeta0); err != nil {
		t.Fatalf("en yeni meydan okuma geçerli: %v", err)
	}
}

func TestMFADeletingAUserDropsItsMFAState(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "delete.me", RoleAnalyst)
	enrollMFA(t, s, clock, u)
	tok := mfaChallengeFor(t, s, "delete.me")
	if _, err := s.DeleteUser(u.ID); err != nil {
		t.Fatal(err)
	}
	s.mfa.mu.Lock()
	_, hasState := s.mfa.state[u.ID]
	_, hasChallenge := s.mfa.challenges[sha256Hex(tok)]
	s.mfa.mu.Unlock()
	if hasState || hasChallenge {
		t.Fatal("silinen hesabın MFA durumu ve bekleyen ikinci adımları temizlenmeli")
	}
}

func TestMFAConcurrentVerificationLetsExactlyOneThrough(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "race.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)

	// (a) the same challenge + the same code, concurrent requests: exactly one passes
	tok := mfaChallengeFor(t, s, "race.me")
	code := codeNow(t, secret)
	var wins int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, err := s.VerifyMFAChallenge(tok, code, mfaMeta0); err == nil && res != nil {
				atomic.AddInt32(&wins, 1)
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("aynı meydan okuma %d kez tüketildi", wins)
	}

	// (b) the same code, different challenges (concurrent trial of a stolen code): exactly one passes. Reuse counts as a failure; the concurrent failures in (a)
	// may have locked the account, so the lock is lifted first.
	if err := s.UnlockUser(u.ID); err != nil {
		t.Fatal(err)
	}
	clock.advance(30 * time.Second)
	code = codeNow(t, secret)
	toks := make([]string, 0, mfaChallengesPerUser)
	for i := 0; i < mfaChallengesPerUser; i++ {
		toks = append(toks, mfaChallengeFor(t, s, "race.me"))
	}
	wins = 0
	for _, tk := range toks {
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func(tk string) {
				defer wg.Done()
				if res, err := s.VerifyMFAChallenge(tk, code, mfaMeta0); err == nil && res != nil {
					atomic.AddInt32(&wins, 1)
				}
			}(tk)
		}
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("aynı TOTP kodu %d kez kabul edildi", wins)
	}
}

func TestMFAStatusFor(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "status.me", RoleAnalyst)
	st, err := s.MFAStatusFor(u.ID)
	if err != nil || st.Enrolled || st.RecoveryRemaining != 0 || st.EnrolledAt != nil || len(st.Methods) != 1 || st.Methods[0] != "totp" {
		t.Fatalf("kayıtsız: %+v %v", st, err)
	}
	enrollMFA(t, s, clock, u)
	st, _ = s.MFAStatusFor(u.ID)
	if !st.Enrolled || st.RecoveryRemaining != recoveryCodeCount || st.EnrolledAt == nil {
		t.Fatalf("kayıtlı: %+v", st)
	}
	_ = s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, nil)
	st, _ = s.MFAStatusFor(u.ID)
	if !st.RequiredForYou || st.EnrollmentNeeded {
		t.Fatalf("zorunlu ama kayıtlı: %+v", st)
	}
	if _, err := s.MFAStatusFor("yok"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bilinmeyen hesap: %v", err)
	}
}

func TestMFAWithLDAPAccountCarriesGroupsAndVerifiesTheDirectoryPassword(t *testing.T) {
	clock := useMFAClock(t)
	srv := ldaptest.Start(t, people(), nil, false)
	s := newLDAPStore(t, srv)
	const alicePass = "Alice#Pass-2026"

	first, err := s.AuthenticateMeta("alice", alicePass, mfaMeta0) // JIT hesap
	if err != nil || first.AuthMethod != "ldap" {
		t.Fatalf("ilk giriş: %+v %v", first, err)
	}
	alice, _ := s.GetUser("alice")
	// enrolment: the password is verified again with the directory password
	if _, err := s.BeginMFAEnrollment(alice.ID, "yanlış", "", mfaMeta0); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("yanlış dizin parolası: %v", err)
	}
	start, err := s.BeginMFAEnrollment(alice.ID, alicePass, "", mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ConfirmMFAEnrollment(alice.ID, start.Token, codeNow(t, start.Secret), mfaMeta0); err != nil {
		t.Fatal(err)
	}
	clock.advance(30 * time.Second)

	if _, err := s.AuthenticateMeta("alice", "yanlış", mfaMeta0); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("yanlış parolada meydan okuma verilmemeli: %v", err)
	}
	_, err = s.AuthenticateMeta("alice", alicePass, mfaMeta0)
	var req *MFARequiredError
	if !errors.As(err, &req) {
		t.Fatalf("LDAP hesabı da ikinci adımı istemeli: %v", err)
	}
	res, err := s.VerifyMFAChallenge(req.Token, codeNow(t, start.Secret), mfaMeta0)
	if err != nil || res.Session.AuthMethod != "ldap" || res.Session.Role != RoleAdmin {
		t.Fatalf("LDAP oturumu: %+v %v", res, err)
	}
	// the groups that came from the directory in the password step are in the session after the second step too
	id, err := s.LDAPConfig().Authenticate("alice", alicePass)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string(nil), id.Groups...)
	got := append([]string(nil), res.Session.Groups...)
	sort.Strings(want)
	sort.Strings(got)
	if len(want) == 0 || strings.Join(want, "|") != strings.Join(got, "|") {
		t.Fatalf("gruplar: %v, beklenen %v", got, want)
	}
}
