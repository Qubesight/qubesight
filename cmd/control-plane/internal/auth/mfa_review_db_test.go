// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"sync/atomic"
	"testing"
	"time"
)

// Findings of the EE-15 review verified on a real PostgreSQL: the attempt limit across copies, the death of a session closed on another copy, the policy/gate decision not
// loosening in a temporary database failure.

func TestMFAGuessBudgetHoldsAcrossReplicasOnRealPostgres(t *testing.T) {
	a, b, db, clock := newMFAReplicas(t)
	evals := countTOTPEvals(t)
	u := newSettledMFAUser(t, a, "pg.race", RoleAnalyst)
	secret, _ := enrollMFA(t, a, clock, u)
	toks := []string{mfaChallengeFor(t, a, u.Username), mfaChallengeFor(t, b, u.Username), mfaChallengeFor(t, a, u.Username)}
	bad := wrongTOTP(t, secret, clock)

	atomic.StoreInt64(evals, 0)
	mfaBurst(240, func(i int) {
		st := a
		if i%2 == 1 {
			st = b
		}
		_, _ = st.VerifyMFAChallenge(toks[i%3], bad, mfaMeta0)
	})
	if got := atomic.LoadInt64(evals); got != mfaLockoutCap {
		t.Fatalf("iki kopya + üç meydan okumada değerlendirilen tahmin %d, tam %d olmalı", got, mfaLockoutCap)
	}
	var failed int
	var lockedUntil sql.NullTime
	if err := db.QueryRow(`SELECT failed_attempts, locked_until FROM auth_users WHERE id = $1`, u.ID).Scan(&failed, &lockedUntil); err != nil {
		t.Fatal(err)
	}
	if failed != mfaLockoutCap || !lockedUntil.Valid || !lockedUntil.Time.After(time.Now()) {
		t.Fatalf("veritabanındaki sayaç ve kilit: failed=%d locked_until=%v", failed, lockedUntil)
	}
}

// Found in a `go test -race` run (left over from EE-14): lookupSSOUser and authoritativeUserByName put the record in the cache and THEN copied it without a lock; when at the same time another
// request wrote the record (wrong attempt counter/last failed time) under the lock a data race occurred. This test can fail only with `-race`.
func TestCachedUserIsNeverReadUnlockedWhileAnotherRequestMutatesIt(t *testing.T) {
	a, _, _, _ := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "pg.cache.race", RoleAnalyst)
	// Four goroutines read by id, four by name (each read path is tested on its own); four write under the lock until all have finished: the readers are not released before they finish so that
	// the writers interleave with the reads.
	const readers = 8
	var readersDone int32
	mfaBurst(readers+4, func(i int) {
		if i >= readers {
			for atomic.LoadInt32(&readersDone) < readers {
				a.mutateUser(u.ID, func(x *User) { x.LastFailedAt = time.Now() })
			}
			return
		}
		defer atomic.AddInt32(&readersDone, 1)
		for k := 0; k < 60; k++ {
			var err error
			if i%2 == 0 {
				_, err = a.lookupSSOUser(u.ID)
			} else {
				_, err = a.authoritativeUserByName(u.Username)
			}
			if err != nil {
				t.Error(err)
				return
			}
		}
	})
}

func TestMFARefundOnRealPostgresRestoresTheCounterAndOnlyItsOwnLock(t *testing.T) {
	a, _, db, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "pg.refund", RoleAnalyst)
	secret, _ := enrollMFA(t, a, clock, u)
	state := func() (int, bool) {
		var n int
		var lu sql.NullTime
		if err := db.QueryRow(`SELECT failed_attempts, locked_until FROM auth_users WHERE id = $1`, u.ID).Scan(&n, &lu); err != nil {
			t.Fatal(err)
		}
		return n, lu.Valid && lu.Time.After(time.Now())
	}
	if _, err := db.Exec(`UPDATE auth_users SET failed_attempts = $2 WHERE id = $1`, u.ID, mfaLockoutCap-1); err != nil {
		t.Fatal(err)
	}
	// the threshold is reached with EXACTLY THIS correct attempt: the reservation sets a lock, the correct code gives it back and removes the lock (only the one it set itself)
	if _, err := a.RegenerateRecoveryCodes(u.ID, mfaPass, codeNow(t, secret), mfaMeta0); err != nil {
		t.Fatal(err)
	}
	if n, locked := state(); n != mfaLockoutCap-1 || locked {
		t.Fatalf("doğru kod sonrası: failed=%d kilitli=%v", n, locked)
	}
	// a wrong code locks at the same point
	clock.advance(30 * time.Second)
	if _, err := a.RegenerateRecoveryCodes(u.ID, mfaPass, wrongTOTP(t, secret, clock), mfaMeta0); err == nil {
		t.Fatal("yanlış kod hata vermeli")
	}
	if n, locked := state(); n != mfaLockoutCap || !locked {
		t.Fatalf("yanlış kod sonrası: failed=%d kilitli=%v", n, locked)
	}
}

func TestRevokedSessionDiesOnTheOtherReplica(t *testing.T) {
	a, b, _, _ := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "pg.sess", RoleAnalyst)
	sess, err := a.AuthenticateMeta(u.Username, mfaPass, mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.ValidateToken(sess.Token); !ok { // B takes the session from the database into its memory
		t.Fatal("ön koşul: oturum B'de geçerli")
	}
	old := sessionPersistInterval
	sessionPersistInterval = 0
	t.Cleanup(func() { sessionPersistInterval = old })

	a.revokeUserSessionsExcept(u.ID, "") // closed on A (password reset, MFA reset, disabling...)
	if _, ok := b.ValidateToken(sess.Token); ok {
		t.Fatal("B'nin bellek önbelleğindeki oturum, başka kopyada kapatıldığı halde yaşıyor")
	}
	if _, ok := b.ValidateToken(sess.Token); ok {
		t.Fatal("kapatılan oturum bir daha açılmamalı")
	}
	// a session that was not closed is not affected
	other, err := a.AuthenticateMeta(u.Username, mfaPass, mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.ValidateToken(other.Token); !ok {
		t.Fatal("canlı oturum B'de geçerli kalmalı")
	}
	if _, ok := b.ValidateToken(other.Token); !ok {
		t.Fatal("canlı oturum her denetimde geçerli kalmalı")
	}
}

func TestSettingsAndTheMFAGateSurviveATransientDatabaseFailure(t *testing.T) {
	clock := useMFAClock(t)
	a, _, db, _ := newMFAReplicas(t)
	s := a
	custom := DefaultPasswordPolicy()
	custom.MinLength = 14
	if err := s.SavePolicy(custom); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, nil); err != nil {
		t.Fatal(err)
	}
	enrolled := newSettledMFAUser(t, s, "gate.enrolled", RoleAnalyst)
	enrollMFA(t, s, clock, enrolled)
	plain := newSettledMFAUser(t, s, "gate.plain", RoleAnalyst)
	late := newSettledMFAUser(t, s, "gate.late", RoleAnalyst)

	sessEnrolled, err := s.CreateSessionForUser(enrolled, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	sessPlain, err := s.CreateSessionForUser(plain, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if s.MFAEnrollmentRequired(sessEnrolled) || !s.MFAEnrollmentRequired(sessPlain) {
		t.Fatal("ön koşul: kayıtlı hesap geçer, kayıtsız hesap kapıda")
	}
	sessLate, err := s.CreateSessionForUser(late, time.Hour, "") // there is NO gate decision yet
	if err != nil {
		t.Fatal(err)
	}

	// caches age; the database goes down
	s.settings.mu.Lock()
	for k, e := range s.settings.m {
		e.at = time.Now().Add(-time.Hour)
		s.settings.m[k] = e
	}
	s.settings.mu.Unlock()
	s.mu.Lock()
	sessEnrolled.mfaGateAt, sessPlain.mfaGateAt = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
	s.mu.Unlock()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if got := s.MFAPolicy(); got.Required != MFARequiredAll || !got.Enabled {
		t.Fatalf("okunamayan MFA ilkesi varsayılana (zorunluluk yok) düşmemeli, son bilinen değer sürmeli: %+v", got)
	}
	if got := s.Policy(); got.MinLength != 14 {
		t.Fatalf("okunamayan parola ilkesi varsayılana düşmemeli: %+v", got)
	}
	if s.MFAEnrollmentRequired(sessEnrolled) {
		t.Fatal("kayıtlı hesabın önceki kararı (geçer) arıza sırasında sürmeli")
	}
	if !s.MFAEnrollmentRequired(sessPlain) {
		t.Fatal("kayıtsız hesap arızadan yararlanıp kapıdan geçmemeli")
	}
	if !s.MFAEnrollmentRequired(sessLate) {
		t.Fatal("henüz kararı olmayan yeni oturum arıza sırasında güvenli yönde kapalı başlamalı")
	}
	// a read error for a setting not known at all is NOT CACHED as "none"
	if _, ok := s.loadSettingRaw("never_loaded"); ok {
		t.Fatal("hiç yüklenmemiş ayar arıza sırasında bulunmuş sayılmamalı")
	}
	s.settings.mu.Lock()
	_, cached := s.settings.m["never_loaded"]
	s.settings.mu.Unlock()
	if cached {
		t.Fatal("okunamayan ayar 'yok' diye önbelleğe alınmamalı")
	}
}
