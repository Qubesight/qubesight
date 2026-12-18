// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/secrets"
)

// Findings of the EE-15 independent security review: the attempt limit holding under concurrency, a pending login dying on a password change, audit trails,
// session revocation, the development key. Each test is written so that it will FAIL in the version where the fix is reverted.

// countTOTPEvals counts the TOTP guesses evaluated: on the verification path mfaNow is called only while the code is being compared.
func countTOTPEvals(t *testing.T) *int64 {
	t.Helper()
	var n int64
	base := mfaNow
	mfaNow = func() time.Time { atomic.AddInt64(&n, 1); return base() }
	t.Cleanup(func() { mfaNow = base })
	return &n
}

// wrongTOTP picks a six-digit code that is NOT VALID in the current window (+/-1 step) for the enrolled secret key.
func wrongTOTP(t *testing.T, secret string, clock *mfaClock) string {
	t.Helper()
	valid := map[string]bool{}
	for _, d := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
		c, err := TOTPCodeAt(secret, clock.t.Add(d))
		if err != nil {
			t.Fatal(err)
		}
		valid[c] = true
	}
	for i := 0; ; i++ {
		c := fmt.Sprintf("%06d", i)
		if !valid[c] {
			return c
		}
	}
}

// mfaBurst starts n calls at the same time (it holds them at the start line and releases them).
func mfaBurst(n int, fn func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			fn(i)
		}(i)
	}
	close(start)
	wg.Wait()
}

func TestMFAGuessBudgetPerChallengeHoldsUnderConcurrency(t *testing.T) {
	clock := useMFAClock(t)
	evals := countTOTPEvals(t)
	for round := 0; round < 8; round++ {
		s := newPolicyStore(t, nil)
		u := newMFAUser(t, s, fmt.Sprintf("race.one.%d", round), RoleAnalyst)
		secret, _ := enrollMFA(t, s, clock, u)
		tok := mfaChallengeFor(t, s, u.Username)
		bad := wrongTOTP(t, secret, clock)

		atomic.StoreInt64(evals, 0)
		mfaBurst(300, func(int) { _, _ = s.VerifyMFAChallenge(tok, bad, mfaMeta0) })
		got := atomic.LoadInt64(evals)
		if got != mfaChallengeMaxAttempts {
			t.Fatalf("tur %d: bir meydan okumada değerlendirilen tahmin %d, tam %d olmalı (eşzamanlı 300 istek)", round, got, mfaChallengeMaxAttempts)
		}
		if after, _ := s.GetUser(u.Username); after.FailedAttempts != mfaChallengeMaxAttempts {
			t.Fatalf("tur %d: hesap sayacı değerlendirilen tahmin sayısına eşit olmalı: %d", round, after.FailedAttempts)
		}
		// attempts used up: even a correct code does not pass with this challenge
		clock.advance(30 * time.Second)
		if _, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
			t.Fatalf("tur %d: tükenmiş meydan okuma: %v", round, err)
		}
	}
}

func TestMFAGuessBudgetPerAccountHoldsAcrossChallengesUnderConcurrency(t *testing.T) {
	clock := useMFAClock(t)
	evals := countTOTPEvals(t)
	for round := 0; round < 6; round++ {
		s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold = 50 }) // even if the policy allows 50 the limit for the second step is 10
		u := newMFAUser(t, s, fmt.Sprintf("race.acct.%d", round), RoleAnalyst)
		secret, _ := enrollMFA(t, s, clock, u)
		toks := []string{mfaChallengeFor(t, s, u.Username), mfaChallengeFor(t, s, u.Username), mfaChallengeFor(t, s, u.Username)}
		bad := wrongTOTP(t, secret, clock)

		atomic.StoreInt64(evals, 0)
		mfaBurst(300, func(i int) { _, _ = s.VerifyMFAChallenge(toks[i%3], bad, mfaMeta0) })
		if got := atomic.LoadInt64(evals); got != mfaLockoutCap {
			t.Fatalf("tur %d: üç meydan okumada toplam değerlendirilen tahmin %d, tam %d olmalı", round, got, mfaLockoutCap)
		}
		after, _ := s.GetUser(u.Username)
		if !after.IsLocked(time.Now()) {
			t.Fatalf("tur %d: eşik aşılınca hesap kilitli olmalı: %+v", round, after)
		}
		clock.advance(30 * time.Second)
		var locked *LockedError
		if _, err := s.AuthenticateMeta(u.Username, mfaPass, mfaMeta0); !errors.As(err, &locked) {
			t.Fatalf("tur %d: kilitliyken doğru parola bile yeni giriş açmamalı: %v", round, err)
		}
		for _, tok := range toks { // the challenges left over cannot open a session with the correct code either
			if res, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); err == nil || res != nil {
				t.Fatalf("tur %d: kilitliyken doğru kod oturum açmamalı", round)
			}
		}
	}
}

func TestMFAReauthGuessBudgetHoldsUnderConcurrency(t *testing.T) {
	clock := useMFAClock(t)
	evals := countTOTPEvals(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "race.reauth", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	bad := wrongTOTP(t, secret, clock)

	atomic.StoreInt64(evals, 0)
	// someone who knows the password and has a session is guessing codes (the device change/disable/code renewal endpoints)
	mfaBurst(60, func(int) { _, _ = s.RegenerateRecoveryCodes(u.ID, mfaPass, bad, mfaMeta0) })
	if got := atomic.LoadInt64(evals); got != mfaLockoutCap {
		t.Fatalf("yeniden doğrulama uçlarında değerlendirilen tahmin %d, tam %d olmalı", got, mfaLockoutCap)
	}
	if after, _ := s.GetUser(u.Username); !after.IsLocked(time.Now()) {
		t.Fatal("eşik aşılınca hesap kilitli olmalı")
	}
}

func TestMFALockoutThresholdIsCappedForTheSecondStep(t *testing.T) {
	for _, tc := range []struct{ in, want int }{{0, 10}, {3, 3}, {10, 10}, {11, 10}, {50, 10}} {
		got, mins := mfaLockoutParams(PasswordPolicy{LockoutThreshold: tc.in, LockoutMinutes: 0})
		if got != tc.want || mins != 30 {
			t.Errorf("eşik %d → %d (beklenen %d), süre %d", tc.in, got, tc.want, mins)
		}
	}
}

func TestMFACorrectCodeRefundsTheReservedAttempt(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "refund.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	counter := func() (int, bool) { x, _ := s.GetUser(u.Username); return x.FailedAttempts, x.IsLocked(time.Now()) }

	s.mutateUser(u.ID, func(x *User) { x.FailedAttempts = 4 })
	codes, err := s.RegenerateRecoveryCodes(u.ID, mfaPass, codeNow(t, secret), mfaMeta0)
	if err != nil || len(codes) != recoveryCodeCount {
		t.Fatalf("doğru kod: %v", err)
	}
	if n, locked := counter(); n != 4 || locked {
		t.Fatalf("doğru kod sayacı değiştirmemeli (4 olmalı): %d kilitli=%v", n, locked)
	}

	// the threshold is reached with EXACTLY THIS correct attempt: a success is not a lock
	clock.advance(30 * time.Second)
	s.mutateUser(u.ID, func(x *User) { x.FailedAttempts = mfaLockoutCap - 1 })
	if _, err := s.RegenerateRecoveryCodes(u.ID, mfaPass, codeNow(t, secret), mfaMeta0); err != nil {
		t.Fatalf("eşikteki doğru kod: %v", err)
	}
	if n, locked := counter(); n != mfaLockoutCap-1 || locked {
		t.Fatalf("doğru kod hesabı kilitlememeli: %d kilitli=%v", n, locked)
	}

	// at the same point a WRONG code locks and the lock gets an audit record
	var events []Event
	var mu sync.Mutex
	SetAuditSink(func(_ context.Context, e Event) { mu.Lock(); events = append(events, e); mu.Unlock() })
	t.Cleanup(func() { SetAuditSink(nil) })
	var locked *LockedError
	if _, err := s.RegenerateRecoveryCodes(u.ID, mfaPass, wrongTOTP(t, secret, clock), mfaMeta0); !errors.As(err, &locked) {
		t.Fatalf("eşikteki yanlış kod hesabı kilitlemeli: %v", err)
	}
	if n, isLocked := counter(); n != mfaLockoutCap || !isLocked {
		t.Fatalf("kilit: %d kilitli=%v", n, isLocked)
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, e := range events {
		found = found || (e.Action == "account_locked" && e.Details["factor"] == "second_step")
	}
	if !found {
		t.Fatalf("account_locked olayı yok: %+v", events)
	}
}

func TestMFAServerFaultDoesNotBurnAttempts(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "fault.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	tok := mfaChallengeFor(t, s, u.Username)

	t.Setenv("GUARDIUM_SECRET_KEY", "a-different-server-key") // the secret key cannot be decrypted: verification CANNOT BE DONE (not the user's fault)
	for i := 0; i < mfaChallengeMaxAttempts+3; i++ {
		if _, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAUnavailable) {
			t.Fatalf("anahtar uyuşmazlığı: %v", err)
		}
	}
	if after, _ := s.GetUser(u.Username); after.FailedAttempts != 0 || after.IsLocked(time.Now()) {
		t.Fatalf("sunucu arızası hesabın sayacına işlenmemeli: %+v", after)
	}
	t.Setenv("GUARDIUM_SECRET_KEY", "") // the failure is fixed: the SAME challenge is still valid and the attempts have not been spent
	if res, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); err != nil || res.Session == nil {
		t.Fatalf("arıza geçince aynı meydan okuma çalışmalı: %v", err)
	}
}

func TestMFAPasswordChangeKillsAPendingChallenge(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "reset.me", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)

	// the attacker knows the password and opened the second step challenge; the administrator resets the password
	tok := mfaChallengeFor(t, s, u.Username)
	if _, err := s.ResetPassword(u.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("parola sıfırlanınca bekleyen meydan okuma ölmeli: %v", err)
	}

	// when the user changes their own password too
	u2 := newSettledMFAUser(t, s, "change.me", RoleAnalyst)
	secret2, _ := enrollMFA(t, s, clock, u2)
	tok2 := mfaChallengeFor(t, s, u2.Username)
	if err := s.ChangeOwnPassword(u2.ID, "", mfaPass, "Another-Passw0rd!x9"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyMFAChallenge(tok2, codeNow(t, secret2), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("parola değişince bekleyen meydan okuma ölmeli: %v", err)
	}
}

func TestMFAChallengeCannotClearAMustChangeFlagSetMeanwhile(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newSettledMFAUser(t, s, "must.change", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	tok := mfaChallengeFor(t, s, u.Username) // there was NO "change password" flag in the password step

	s.mutateUser(u.ID, func(x *User) { x.MustChangePassword = true }) // the administrator set the flag in between
	_ = s.exec(`UPDATE auth_users SET must_change_password = TRUE WHERE id = $1`, u.ID)
	res, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Session.MustChangePassword {
		t.Fatal("meydan okuma, sonradan konan 'parolayı değiştir' bayrağını silememeli")
	}
}

func TestMFAEnrolmentIsRefusedInProductionWithTheSourceCodeKey(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "devkey.user", RoleAnalyst)

	t.Setenv("ENVIRONMENT", "production")
	t.Setenv("GUARDIUM_SECRET_KEY", "")
	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); !errors.Is(err, ErrMFAKeyNotConfigured) {
		t.Fatalf("üretimde geliştirme anahtarıyla kayıt reddedilmeli: %v", err)
	}
	if after, _ := s.GetUser(u.Username); after.FailedAttempts != 0 {
		t.Fatal("reddedilen kayıt parola denemesi sayılmamalı")
	}
	// if a real server key exists it works in production too
	t.Setenv("GUARDIUM_SECRET_KEY", "a-real-random-server-key-for-production-0123456789")
	start, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0)
	if err != nil {
		t.Fatalf("gerçek anahtarla üretim: %v", err)
	}
	// the confirmation step applies the same rule (if the key has been removed)
	t.Setenv("GUARDIUM_SECRET_KEY", "")
	if _, _, err := s.ConfirmMFAEnrollment(u.ID, start.Token, codeNow(t, start.Secret), mfaMeta0); !errors.Is(err, ErrMFAKeyNotConfigured) {
		t.Fatalf("onay da reddedilmeli: %v", err)
	}
	// in development mode (not production) it works as before
	t.Setenv("ENVIRONMENT", "")
	_ = clock
	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); err != nil {
		t.Fatalf("geliştirme kipi: %v", err)
	}
}

// QUBESIGHT_MFA_KEY: in an old installation that carries no GUARDIUM_SECRET_KEY at all (the laboratory stack) MFA in production is turned on without touching the LDAP/SMTP/Guardium passwords
// sealed with that key. A finding after the review: without this, when a patch was installed the first MFA enrolment would be rejected as "no key".
func TestMFADedicatedKeyEnablesEnrolmentInProductionWithoutTheSharedKey(t *testing.T) {
	clock := useMFAClock(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "labkey.user", RoleAnalyst)

	t.Setenv("ENVIRONMENT", "production")
	t.Setenv("GUARDIUM_SECRET_KEY", "")
	t.Setenv(mfaKeyEnv, "lab-mfa-key-0123456789abcdef")
	secret, _ := enrollMFA(t, s, clock, u)

	// the secret key is sealed with a SEPARATE key: the development key in the source code (a public key) cannot open it
	rec, err := s.mfaLoad(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := secrets.DecryptWith(mfaKey(), rec.SecretEnc); err != nil || got != secret {
		t.Fatalf("MFA gizli anahtarı MFA anahtarıyla açılmalı: %v", err)
	}
	if _, err := secrets.Decrypt(rec.SecretEnc); err == nil {
		t.Fatal("MFA gizli anahtarı genel anahtarla (geliştirme anahtarı) açılmamalı")
	}

	// login works end to end
	tok := mfaChallengeFor(t, s, u.Username)
	if res, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); err != nil || res.Session == nil {
		t.Fatalf("ayrı anahtarla giriş: %v", err)
	}

	// the enrolment token is sealed with the same key: it cannot be opened with another key (a forged token cannot be produced)
	u2 := newMFAUser(t, s, "labkey.user2", RoleAnalyst)
	start, err := s.BeginMFAEnrollment(u2.ID, mfaPass, "", mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(mfaKeyEnv, "another-mfa-key-0123456789")
	if _, _, err := s.ConfirmMFAEnrollment(u2.ID, start.Token, codeNow(t, start.Secret), mfaMeta0); !errors.Is(err, ErrMFAEnrollmentInvalid) {
		t.Fatalf("başka anahtarla açılan kayıt belirteci reddedilmeli: %v", err)
	}

	// if the key changes later verification fails in the safe direction (it is not counted as the user's fault, no attempt is burned)
	clock.advance(30 * time.Second)
	t.Setenv(mfaKeyEnv, "lab-mfa-key-0123456789abcdef")
	tok = mfaChallengeFor(t, s, u.Username)
	t.Setenv(mfaKeyEnv, "another-mfa-key-0123456789")
	if _, err := s.VerifyMFAChallenge(tok, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAUnavailable) {
		t.Fatalf("anahtar değişince doğrulama yapılamamalı: %v", err)
	}
	if after, _ := s.GetUser(u.Username); after.FailedAttempts != 0 {
		t.Fatal("anahtar sorunu hesabın sayacına işlenmemeli")
	}
}

func TestMFADedicatedKeyRules(t *testing.T) {
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "keyrules.user", RoleAnalyst)
	t.Setenv("ENVIRONMENT", "production")
	t.Setenv("GUARDIUM_SECRET_KEY", "")

	// a value that is too short or consists only of spaces does not count as a key (an "x" defined by mistake)
	for _, v := range []string{"x", "fifteen-chars-1", strings.Repeat(" ", 20)} {
		t.Setenv(mfaKeyEnv, v)
		if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); !errors.Is(err, ErrMFAKeyNotConfigured) {
			t.Fatalf("%q anahtar sayılmamalı: %v", v, err)
		}
	}
	// exactly 16 characters is valid; leading/trailing spaces are dropped; the derivation is fixed (if it changes all the enrolled MFA secret keys become undecryptable)
	t.Setenv(mfaKeyEnv, "  sixteen-chars-ok  ")
	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); err != nil {
		t.Fatalf("16 karakterlik anahtar: %v", err)
	}
	want := sha256.Sum256([]byte("qubesight/mfa/key/v1\x00sixteen-chars-ok"))
	if !bytes.Equal(mfaKey(), want[:]) {
		t.Fatal("MFA anahtarı türetmesi değişmemeli")
	}

	// while it is defined a change of GUARDIUM_SECRET_KEY does not affect the MFA key (and vice versa: general encryption is not affected by the MFA key)
	t.Setenv("GUARDIUM_SECRET_KEY", "shared-key-0123456789")
	a := mfaKey()
	enc, err := secrets.Encrypt("ldap-bind-password")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GUARDIUM_SECRET_KEY", "other-shared-key-0123456789")
	if !bytes.Equal(a, mfaKey()) {
		t.Fatal("MFA anahtarı tanımlıyken GUARDIUM_SECRET_KEY değişimi MFA anahtarını etkilememeli")
	}
	t.Setenv("GUARDIUM_SECRET_KEY", "shared-key-0123456789")
	t.Setenv(mfaKeyEnv, "lab-mfa-key-0123456789abcdef")
	if got, err := secrets.Decrypt(enc); err != nil || got != "ldap-bind-password" {
		t.Fatalf("MFA anahtarı genel şifrelemeyi (LDAP/SMTP/Guardium parolaları) etkilememeli: %v", err)
	}

	// if undefined the general key is used (the previous behaviour); if GUARDIUM_SECRET_KEY exists in production the enrolment is already open
	t.Setenv(mfaKeyEnv, "")
	if !bytes.Equal(mfaKey(), secrets.SharedKey()) {
		t.Fatal("MFA anahtarı tanımsızsa genel anahtar kullanılmalı")
	}
	if _, err := s.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0); err != nil {
		t.Fatalf("üretimde GUARDIUM_SECRET_KEY ile kayıt: %v", err)
	}
}

func TestRecoveryCodeHashFollowsTheMFAKey(t *testing.T) {
	t.Setenv("GUARDIUM_SECRET_KEY", "key-one")
	t.Setenv(mfaKeyEnv, "")
	shared := recoveryCodeHash("user-1", "ABCDEFGHJK")
	t.Setenv(mfaKeyEnv, "lab-mfa-key-0123456789abcdef")
	dedicated := recoveryCodeHash("user-1", "ABCDEFGHJK")
	if shared == dedicated {
		t.Fatal("kurtarma özeti ayrı MFA anahtarına bağlı olmalı")
	}
	t.Setenv("GUARDIUM_SECRET_KEY", "key-two")
	if dedicated != recoveryCodeHash("user-1", "ABCDEFGHJK") {
		t.Fatal("MFA anahtarı tanımlıyken kurtarma özeti GUARDIUM_SECRET_KEY'e bağlı olmamalı")
	}
	t.Setenv(mfaKeyEnv, "another-mfa-key-0123456789")
	if dedicated == recoveryCodeHash("user-1", "ABCDEFGHJK") {
		t.Fatal("MFA anahtarı değişince kurtarma özeti değişmeli (anahtarsız çevrimdışı deneme olmasın)")
	}
}

func TestMFAAuditEventsCarryRequestContextAndTheFactorUsed(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "audit.me", RoleAnalyst)
	tok := e.signIn("audit.me", mfaPass, "")
	secret, codes := e.enrollHTTP(tok, mfaPass)

	for _, a := range []string{"mfa_enroll_started", "mfa_enrolled"} {
		ev := e.event(a)
		if ev == nil || ev.IP != "10.5.5.5" || ev.UserAgent != "mfa-http-test" || ev.RequestID == "" || ev.Actor != "audit.me" || ev.TargetType != "user" {
			t.Fatalf("%s olayı istek bağlamını taşımalı: %+v", a, ev)
		}
	}
	// device change, verified in the first step with a recovery code: the event says which factor was used
	e.clock.advance(30 * time.Second)
	rec, begin := e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/begin", tok, map[string]string{"password": mfaPass, "code": codes[0]})
	if rec.Code != http.StatusOK {
		t.Fatalf("cihaz değiştirme başlangıcı: %d %s", rec.Code, rec.Body.String())
	}
	if ev := e.event("mfa_recovery_code_used"); ev == nil || ev.Details["purpose"] != "reauthentication" || ev.Severity != "warning" || ev.IP != "10.5.5.5" {
		t.Fatalf("yeniden doğrulamada kullanılan kurtarma kodu denetlenmeli: %+v", ev)
	}
	if ev := e.event("mfa_enroll_started"); ev == nil || ev.Details["replacing"] != true || ev.Details["factor"] != "recovery" {
		t.Fatalf("mfa_enroll_started etkeni belirtmeli: %+v", ev)
	}
	_ = begin

	// disable: with TOTP; the event with the factor and request context
	e.clock.advance(30 * time.Second)
	if rec, _ := e.do(http.MethodPost, "/api/v1/auth/mfa/disable", tok, map[string]string{"password": mfaPass, "code": codeNow(t, secret)}); rec.Code != http.StatusOK {
		t.Fatalf("kapatma: %d %s", rec.Code, rec.Body.String())
	}
	if ev := e.event("mfa_disabled"); ev == nil || ev.Details["factor"] != "totp" || ev.RequestID == "" || ev.UserAgent != "mfa-http-test" {
		t.Fatalf("mfa_disabled olayı etken ve istek bağlamını taşımalı: %+v", ev)
	}
}

func TestMFADeviceChangeAndDisableRevokeTheOtherSessions(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "multi.session", RoleAnalyst)
	mine := e.signIn("multi.session", mfaPass, "")
	other1 := e.signIn("multi.session", mfaPass, "")
	alive := func(tok string) bool {
		rec, _ := e.do(http.MethodGet, "/api/v1/dummy", tok, nil)
		return rec.Code == http.StatusOK
	}

	// the first enrolment does not close other sessions
	secret, _ := e.enrollHTTP(mine, mfaPass)
	if !alive(mine) || !alive(other1) {
		t.Fatal("ilk kayıt oturumları kapatmamalı")
	}
	// device change: the session performing the operation stays open, the others close
	e.clock.advance(30 * time.Second)
	other2 := e.signIn("multi.session", mfaPass, codeNow(t, secret))
	e.clock.advance(30 * time.Second)
	rec, begin := e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/begin", mine, map[string]string{"password": mfaPass, "code": codeNow(t, secret)})
	if rec.Code != http.StatusOK {
		t.Fatalf("cihaz değiştirme başlangıcı: %d %s", rec.Code, rec.Body.String())
	}
	newSecret := begin["secret"].(string)
	e.clock.advance(30 * time.Second)
	rec, _ = e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/confirm", mine, map[string]string{"enroll_token": begin["enroll_token"].(string), "code": codeNow(t, newSecret)})
	if rec.Code != http.StatusOK {
		t.Fatalf("cihaz değiştirme onayı: %d %s", rec.Code, rec.Body.String())
	}
	if !alive(mine) {
		t.Fatal("işlemi yapan oturum açık kalmalı")
	}
	if alive(other1) || alive(other2) {
		t.Fatal("cihaz değişince diğer oturumlar kapanmalı (eski cihazdaki saldırganın oturumu dahil)")
	}
	if ev := e.event("mfa_enrolled"); ev == nil || ev.Details["other_sessions_revoked"] != true {
		t.Fatalf("olay iptali belirtmeli: %+v", ev)
	}

	// disable: the same rule
	e.clock.advance(30 * time.Second)
	other3 := e.signIn("multi.session", mfaPass, codeNow(t, newSecret))
	e.clock.advance(30 * time.Second)
	if rec, _ := e.do(http.MethodPost, "/api/v1/auth/mfa/disable", mine, map[string]string{"password": mfaPass, "code": codeNow(t, newSecret)}); rec.Code != http.StatusOK {
		t.Fatalf("kapatma: %d %s", rec.Code, rec.Body.String())
	}
	if !alive(mine) || alive(other3) {
		t.Fatal("kapatınca işlemi yapan oturum açık, diğerleri kapalı olmalı")
	}
}

func TestSSOAdminCanSaveARequiredMFAPolicy(t *testing.T) {
	s := newPolicyStore(t, nil)
	admin := newSettledMFAUser(t, s, "sso.admin", RoleAdmin)
	s.mutateUser(admin.ID, func(x *User) { x.AuthSource = "oidc" }) // SSO account: its MFA is at the identity provider, it cannot enrol in QubeSight

	// the user the middleware puts in the context carries identity/role, it does NOT carry the authentication source
	ctxActor := &User{ID: admin.ID, Username: admin.Username, Role: RoleAdmin}
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAdmins}, ctxActor); err != nil {
		t.Fatalf("SSO yöneticisi muaftır, 'kendini kilitler' sayılmamalı: %v", err)
	}
	if got := s.MFAPolicy(); got.Required != MFARequiredAdmins {
		t.Fatalf("ilke kaydedilmeli: %+v", got)
	}
	// the rule applies as it is to a local administrator without MFA
	local := newSettledMFAUser(t, s, "local.admin", RoleAdmin)
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAdmins}, &User{ID: local.ID, Username: local.Username, Role: RoleAdmin}); !errors.Is(err, ErrMFAPolicyLocksOutActor) {
		t.Fatalf("yerel, kayıtsız yönetici kendini kilitleyemez: %v", err)
	}
}

func TestMFAWrongPasswordStillBurnsNothingOnTheSecondFactorBudget(t *testing.T) {
	// when the password is wrong the code is not evaluated and a second step attempt is not reserved (a wrong password goes to its own counter)
	clock := useMFAClock(t)
	evals := countTOTPEvals(t)
	s := newPolicyStore(t, nil)
	u := newMFAUser(t, s, "pw.first", RoleAnalyst)
	secret, _ := enrollMFA(t, s, clock, u)
	atomic.StoreInt64(evals, 0)
	if _, err := s.RegenerateRecoveryCodes(u.ID, "yanlış-parola", wrongTOTP(t, secret, clock), mfaMeta0); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("yanlış parola: %v", err)
	}
	if n := atomic.LoadInt64(evals); n != 0 {
		t.Fatalf("parola yanlışken kod değerlendirilmemeli: %d", n)
	}
	if after, _ := s.GetUser(u.Username); after.FailedAttempts != 1 {
		t.Fatalf("yanlış parola bir başarısızlık sayılmalı: %d", after.FailedAttempts)
	}
}

// The password step had the same window too ("check, then count"): hundreds of concurrent wrong passwords would be evaluated before the first failure was recorded.
func TestPasswordGuessBudgetHoldsUnderConcurrency(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold = 5; p.LockoutMinutes = 30 })
	u := newMFAUser(t, s, "pw.race", RoleAnalyst)
	var invalid, locked, other int64
	mfaBurst(120, func(int) {
		_, err := s.AuthenticateMeta(u.Username, "yanlış-parola-123!", mfaMeta0)
		var le *LockedError
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			atomic.AddInt64(&invalid, 1)
		case errors.As(err, &le):
			atomic.AddInt64(&locked, 1)
		default:
			atomic.AddInt64(&other, 1)
		}
	})
	// threshold 5: the first 4 evaluations are "invalid", the 5th locks the account (returns "locked"), the rest get "locked" without being evaluated
	if invalid != 4 || locked != 116 || other != 0 {
		t.Fatalf("eşzamanlı 120 yanlış parola: geçersiz=%d kilitli=%d diğer=%d (beklenen 4 / 116 / 0)", invalid, locked, other)
	}
	if after, _ := s.GetUser(u.Username); after.FailedAttempts != 5 || !after.IsLocked(time.Now()) {
		t.Fatalf("sayaç ve kilit: %+v", after)
	}
}

// Serialisation must not block correct logins and must not inflate the counter: many CORRECT sessions entering the same account at the same time (automation) must not get locked.
func TestParallelCorrectLoginsNeverLockTheAccount(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold = 3; p.LockoutMinutes = 30 })
	newSettledMFAUser(t, s, "svc.account", RoleAnalyst)
	var ok, bad int64
	mfaBurst(24, func(int) {
		if sess, err := s.AuthenticateMeta("svc.account", mfaPass, mfaMeta0); err == nil && sess != nil {
			atomic.AddInt64(&ok, 1)
		} else {
			atomic.AddInt64(&bad, 1)
		}
	})
	if ok != 24 || bad != 0 {
		t.Fatalf("24 eşzamanlı doğru giriş: başarılı=%d başarısız=%d", ok, bad)
	}
	if after, _ := s.GetUser("svc.account"); after.FailedAttempts != 0 || after.IsLocked(time.Now()) {
		t.Fatalf("doğru girişler sayacı değiştirmemeli: %+v", after)
	}
}

func TestPasswordFailureStillRecordsLastFailedAndLocksAtTheThreshold(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold = 3; p.LockoutMinutes = 1 })
	u := newMFAUser(t, s, "pw.seq", RoleAnalyst)
	var events []Event
	var mu sync.Mutex
	SetAuditSink(func(_ context.Context, e Event) { mu.Lock(); events = append(events, e); mu.Unlock() })
	t.Cleanup(func() { SetAuditSink(nil) })
	for i := 0; i < 2; i++ {
		if _, err := s.AuthenticateMeta(u.Username, "yanlış", mfaMeta0); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("deneme %d: %v", i+1, err)
		}
	}
	if got, _ := s.GetUser(u.Username); got.LastFailedAt.IsZero() || got.FailedAttempts != 2 {
		t.Fatalf("son başarısız deneme zamanı ve sayaç: %+v", got)
	}
	var locked *LockedError
	if _, err := s.AuthenticateMeta(u.Username, "yanlış", mfaMeta0); !errors.As(err, &locked) {
		t.Fatalf("eşikteki deneme kilitlemeli: %v", err)
	}
	if _, err := s.AuthenticateMeta(u.Username, mfaPass, mfaMeta0); !errors.As(err, &locked) {
		t.Fatalf("kilitliyken doğru parola da reddedilmeli: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, e := range events {
		if e.Action == "account_locked" && e.Details["factor"] == "password" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("tam bir account_locked olayı beklenirdi: %d", n)
	}
}
