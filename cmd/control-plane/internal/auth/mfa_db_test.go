// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/testutil"
)

// MFA on a real PostgreSQL: the control-plane runs in several copies (the old/new copy during a patch). The reuse protection, single use and the
// "does it have MFA" decision must be correct ACROSS COPIES; a copy's stale memory cache must not bypass the second step.

func TestMFAMigrationAndRuntimeDDLDescribeTheSameSchema(t *testing.T) {
	db := testutil.Postgres(t) // migration 024 applied
	snapshot := func() string {
		var out []string
		for _, q := range []string{
			`SELECT table_name || '.' || column_name || ':' || data_type || ':' || is_nullable FROM information_schema.columns
			   WHERE table_name IN ('auth_mfa_recovery_codes', 'auth_mfa_challenges') OR (table_name = 'auth_users' AND column_name LIKE 'mfa_%') ORDER BY 1`,
			`SELECT indexname FROM pg_indexes WHERE tablename IN ('auth_mfa_recovery_codes', 'auth_mfa_challenges') ORDER BY 1`,
		} {
			rows, err := db.Query(q)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var c string
				_ = rows.Scan(&c)
				out = append(out, c)
			}
			rows.Close()
		}
		return strings.Join(out, ",")
	}
	before := snapshot()
	for _, want := range []string{"auth_users.mfa_enrolled_at", "auth_users.mfa_last_step", "auth_mfa_recovery_codes.code_hash", "auth_mfa_challenges.id_hash", "idx_auth_mfa_challenges_expires"} {
		if !strings.Contains(before, want) {
			t.Fatalf("migration 024 %q üretmeli: %s", want, before)
		}
	}
	if _, err := db.Exec(mfaDDL); err != nil { // the runtime DDL is idempotent and produces the same schema
		t.Fatal(err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("çalışma zamanı DDL'i migration ile aynı şemayı üretmeli:\n%s\n%s", before, after)
	}
}

func newMFAReplicas(t *testing.T) (a, b *SessionStore, db *sql.DB, clock *mfaClock) {
	t.Helper()
	clock = useMFAClock(t)
	db = testutil.Postgres(t)
	a, b = newDBStore(t, db), newDBStore(t, db)
	return
}

func TestMFAAcrossReplicasStaleCacheCannotSkipTheSecondStep(t *testing.T) {
	a, b, _, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "rep.user", RoleAnalyst)

	// B takes the account into its cache (logs in while there is no MFA)
	if sess, err := b.AuthenticateMeta("rep.user", mfaPass, mfaMeta0); err != nil || sess == nil {
		t.Fatalf("MFA'sız giriş: %v", err)
	}
	if cached, _ := b.GetUser("rep.user"); cached.MFAEnabled {
		t.Fatal("ön koşul: B'nin önbelleğinde MFA yok")
	}
	// enrolment completes on A; B's cache is STALE
	secret, codes := enrollMFA(t, a, clock, u)
	if cached, _ := b.GetUser("rep.user"); cached.MFAEnabled {
		t.Fatal("ön koşul: B'nin önbelleği bayat kalmalı")
	}
	// login on B: the second step is REQUIRED (the decision is by the database, not the cache)
	tok := mfaChallengeFor(t, b, "rep.user")
	if cached, _ := b.GetUser("rep.user"); !cached.MFAEnabled {
		t.Fatal("B önbelleği veritabanından düzelmeli")
	}
	// the challenge was opened on B, verified on A (copy change during a patch)
	code := codeNow(t, secret)
	res, err := a.VerifyMFAChallenge(tok, code, mfaMeta0)
	if err != nil || res.Factor != "totp" {
		t.Fatalf("başka kopyada doğrulama: %v", err)
	}
	// the same code is rejected on B (the reuse protection is in the database)
	if _, err := b.VerifyMFAChallenge(mfaChallengeFor(t, b, "rep.user"), code, mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("kopyalar arası yeniden kullanım: %v", err)
	}
	// the recovery code was burned on A -> it does not pass on B
	if _, err := a.VerifyMFAChallenge(mfaChallengeFor(t, a, "rep.user"), codes[0], mfaMeta0); err != nil {
		t.Fatal(err)
	}
	if _, err := b.VerifyMFAChallenge(mfaChallengeFor(t, b, "rep.user"), codes[0], mfaMeta0); !errors.Is(err, ErrMFAInvalidCode) {
		t.Fatalf("kopyalar arası kurtarma kodu tek kullanım: %v", err)
	}
	// disabled on A -> B's stale cache (still "enrolled") no longer asks for the second step
	clock.advance(30 * time.Second)
	if err := a.DisableMFA(u.ID, mfaPass, codeNow(t, secret), mfaMeta0); err != nil {
		t.Fatal(err)
	}
	if sess, err := b.AuthenticateMeta("rep.user", mfaPass, mfaMeta0); err != nil || sess == nil {
		t.Fatalf("devre dışı bırakıldıktan sonra yalnız parola yeter: %v", err)
	}
}

func TestMFAGateUsesTheDatabaseNotAStaleCache(t *testing.T) {
	a, b, _, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "gate.rep", RoleAnalyst)
	if _, err := b.AuthenticateMeta("gate.rep", mfaPass, mfaMeta0); err != nil { // B takes it into its cache
		t.Fatal(err)
	}
	enrollMFA(t, a, clock, u)
	if err := a.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, nil); err != nil {
		t.Fatal(err)
	}
	b.settings.mu.Lock() // skip B's policy cache (10 s TTL); the aim is to test the staleness of the user cache
	b.settings.m = nil
	b.settings.mu.Unlock()
	sess := &Session{UserID: u.ID, Username: "gate.rep", AuthMethod: "local", Role: RoleAnalyst}
	if b.mfaGateFresh(sess) {
		t.Fatal("kayıtlı hesap, B'nin bayat önbelleğiyle kayıt kapısına takılmamalı")
	}
}

func TestMFAChallengeAndReplayAcrossReplicasLetExactlyOneThrough(t *testing.T) {
	a, b, _, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "race.rep", RoleAnalyst)
	secret, _ := enrollMFA(t, a, clock, u)

	// the same challenge + the same code, concurrently from two copies
	tok := mfaChallengeFor(t, a, "race.rep")
	code := codeNow(t, secret)
	var wins int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := a
			if i%2 == 1 {
				s = b
			}
			if res, err := s.VerifyMFAChallenge(tok, code, mfaMeta0); err == nil && res != nil {
				atomic.AddInt32(&wins, 1)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("aynı meydan okuma %d kez tüketildi", wins)
	}

	// the same code, different challenges, two copies: exactly one
	if err := a.UnlockUser(u.ID); err != nil {
		t.Fatal(err)
	}
	clock.advance(30 * time.Second)
	code = codeNow(t, secret)
	var toks []string
	for i := 0; i < mfaChallengesPerUser; i++ {
		toks = append(toks, mfaChallengeFor(t, a, "race.rep"))
	}
	wins = 0
	for i, tk := range toks {
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func(tk string, flip int) {
				defer wg.Done()
				s := a
				if flip%2 == 1 {
					s = b
				}
				if res, err := s.VerifyMFAChallenge(tk, code, mfaMeta0); err == nil && res != nil {
					atomic.AddInt32(&wins, 1)
				}
			}(tk, i+j)
		}
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("aynı TOTP kodu kopyalar arasında %d kez kabul edildi", wins)
	}
}

func TestMFARecoveryCodeUsedConcurrentlyBurnsOnce(t *testing.T) {
	a, b, _, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "rec.race", RoleAnalyst)
	_, codes := enrollMFA(t, a, clock, u)
	var toks []string
	for i := 0; i < mfaChallengesPerUser; i++ {
		toks = append(toks, mfaChallengeFor(t, a, "rec.race"))
	}
	var wins int32
	var wg sync.WaitGroup
	for i, tk := range toks {
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func(tk string, flip int) {
				defer wg.Done()
				s := a
				if flip%2 == 1 {
					s = b
				}
				if res, err := s.VerifyMFAChallenge(tk, codes[2], mfaMeta0); err == nil && res != nil {
					atomic.AddInt32(&wins, 1)
				}
			}(tk, i+j)
		}
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("aynı kurtarma kodu %d kez kabul edildi", wins)
	}
}

func TestMFAEnrollmentGenerationGuardWorksOnPostgres(t *testing.T) {
	a, _, _, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "gen.guard", RoleAnalyst)

	// two enrolment starts; only one can be confirmed (the second no longer fits the current enrolment generation)
	s1, err := a.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := a.BeginMFAEnrollment(u.ID, mfaPass, "", mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.ConfirmMFAEnrollment(u.ID, s1.Token, codeNow(t, s1.Secret), mfaMeta0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.ConfirmMFAEnrollment(u.ID, s2.Token, codeNow(t, s2.Secret), mfaMeta0); !errors.Is(err, ErrMFAEnrollmentInvalid) {
		t.Fatalf("eski kuşağın belirteci onaylanamaz: %v", err)
	}
	// device change: generation equality must hold across the database timestamp round trip (us)
	clock.advance(30 * time.Second)
	swap, err := a.BeginMFAEnrollment(u.ID, mfaPass, codeNow(t, s1.Secret), mfaMeta0)
	if err != nil || !swap.Replacing {
		t.Fatalf("cihaz değiştirme başlangıcı: %v", err)
	}
	clock.advance(30 * time.Second)
	if _, replaced, err := a.ConfirmMFAEnrollment(u.ID, swap.Token, codeNow(t, swap.Secret), mfaMeta0); err != nil || !replaced {
		t.Fatalf("cihaz değiştirme onayı (zaman damgası eşitliği): %v replaced=%v", err, replaced)
	}
	if _, _, err := a.ConfirmMFAEnrollment(u.ID, swap.Token, codeNow(t, swap.Secret), mfaMeta0); !errors.Is(err, ErrMFAEnrollmentInvalid) {
		t.Fatalf("aynı cihaz değiştirme belirteci ikinci kez onaylanamaz: %v", err)
	}
}

func TestMFAPersistsOnlyEncryptedSecretAndHashedCodes(t *testing.T) {
	a, _, db, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "enc.check", RoleAnalyst)
	secret, codes := enrollMFA(t, a, clock, u)
	tok := mfaChallengeFor(t, a, "enc.check")

	var enc string
	if err := db.QueryRow(`SELECT mfa_secret_enc FROM auth_users WHERE id = $1`, u.ID).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if enc == "" || strings.Contains(enc, secret) {
		t.Fatalf("gizli anahtar düz metin saklanmamalı: %q", enc)
	}
	if plain, err := secrets.Decrypt(enc); err != nil || plain != secret {
		t.Fatalf("şifre çözümü: %v", err)
	}
	rows, err := db.Query(`SELECT code_hash FROM auth_mfa_recovery_codes WHERE user_id = $1`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var h string
		_ = rows.Scan(&h)
		n++
		canon := ""
		for _, c := range codes {
			canon, _ = NormalizeRecoveryCode(c)
			if h == canon || strings.Contains(h, canon) {
				t.Fatalf("kurtarma kodu düz metin saklanmamalı: %s", h)
			}
		}
		if len(strings.TrimSpace(h)) != 64 {
			t.Fatalf("özet uzunluğu: %d", len(h))
		}
	}
	rows.Close()
	if n != recoveryCodeCount {
		t.Fatalf("%d satır", n)
	}
	var idHash string
	if err := db.QueryRow(`SELECT id_hash FROM auth_mfa_challenges WHERE user_id = $1`, u.ID).Scan(&idHash); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(idHash) == tok || strings.Contains(tok, strings.TrimSpace(idHash)) || strings.TrimSpace(idHash) != sha256Hex(tok) {
		t.Fatal("meydan okuma belirteci düz metin saklanmamalı (yalnız SHA-256 özeti)")
	}
}

func TestMFAUserDeletionCascadesToRecoveryCodesAndChallenges(t *testing.T) {
	a, _, db, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "cascade.me", RoleAnalyst)
	enrollMFA(t, a, clock, u)
	mfaChallengeFor(t, a, "cascade.me")
	if _, err := a.DeleteUser(u.ID); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`SELECT COUNT(*) FROM auth_mfa_recovery_codes WHERE user_id = $1`, `SELECT COUNT(*) FROM auth_mfa_challenges WHERE user_id = $1`} {
		var n int
		if err := db.QueryRow(q, u.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s → %d (%v)", q, n, err)
		}
	}
}

func TestMFAResetOnOneReplicaKillsPendingChallengesOnTheOther(t *testing.T) {
	a, b, _, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "reset.rep", RoleAnalyst)
	secret, _ := enrollMFA(t, a, clock, u)
	pending := mfaChallengeFor(t, b, "reset.rep")
	if was, err := a.ResetMFA(u.ID); err != nil || !was {
		t.Fatalf("sıfırlama: %v %v", was, err)
	}
	if _, err := b.VerifyMFAChallenge(pending, codeNow(t, secret), mfaMeta0); !errors.Is(err, ErrMFAChallengeInvalid) {
		t.Fatalf("bekleyen ikinci adım silinmeli: %v", err)
	}
}

// If the database cannot be read login fails in the SAFE direction: the second step is not skipped and a session is not opened.
func TestMFAFailsClosedWhenTheEnrollmentStateCannotBeRead(t *testing.T) {
	a, _, db, clock := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "closed.user", RoleAnalyst)
	enrollMFA(t, a, clock, u)
	if _, err := db.Exec(`ALTER TABLE auth_users RENAME COLUMN mfa_enabled TO mfa_enabled_broken`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`ALTER TABLE auth_users RENAME COLUMN mfa_enabled_broken TO mfa_enabled`)
	// Since login reads the account from the source (SEC-02 #0) a broken column now fails the account read too: ErrLoginUnavailable is also the safe direction.
	sess, err := a.AuthenticateMeta("closed.user", mfaPass, mfaMeta0)
	if sess != nil || !(errors.Is(err, ErrMFAUnavailable) || errors.Is(err, ErrLoginUnavailable)) {
		t.Fatalf("durum okunamıyorsa oturum açılmamalı (ErrMFAUnavailable/ErrLoginUnavailable bekleniyordu): %v %v", sess, err)
	}
}

// On a database where 024 has not yet been applied (the new columns are absent) login does not break: since no one can be enrolled the second step is not asked.
func TestMFALoginKeepsWorkingBeforeMigration024(t *testing.T) {
	a, _, db, _ := newMFAReplicas(t)
	newSettledMFAUser(t, a, "pre.mig", RoleAnalyst)
	for _, q := range []string{`ALTER TABLE auth_users DROP COLUMN mfa_enrolled_at`, `ALTER TABLE auth_users DROP COLUMN mfa_last_step`, `DROP TABLE auth_mfa_challenges`, `DROP TABLE auth_mfa_recovery_codes`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if sess, err := a.AuthenticateMeta("pre.mig", mfaPass, mfaMeta0); err != nil || sess == nil {
		t.Fatalf("migrasyon öncesi veritabanında giriş çalışmalı: %v", err)
	}
	u, _ := a.GetUser("pre.mig")
	if st, err := a.MFAStatusFor(u.ID); err != nil || st.Enrolled {
		t.Fatalf("durum: %+v %v", st, err)
	}
}
