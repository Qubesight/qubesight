// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestPasswordPolicyValidate(t *testing.T) {
	p := DefaultPasswordPolicy()
	cases := []struct {
		name, user, pw string
		want           string // expected violation code ("" = valid)
	}{
		{"kısa", "u", "Ab1!xyz", "min_length"},
		{"tek sınıf", "u", "abcdefghijklmnop", "classes"},
		{"yaygın parola", "u", "Password12345!", "common"},
		{"leet yaygın", "u", "P@ssw0rd!!2024", "common"},
		{"Türkçe yaygın", "u", "Galatasaray1905!", "common"},
		{"kullanıcı adı", "alex.smith", "Alex.Smith-Kv7x!", "username"},
		{"tekrar", "u", "Aaaaa1111bbbb!zQ", "pattern"},
		{"ardışık", "u", "Qabcde-12345Zx!", "pattern"},
		{"geçerli", "u", "Tr0ub4dor&3-Kv7x", ""},
		{"geçerli uzun", "someone", "kuyruk-bardak-9-Mavi!", ""},
	}
	for _, c := range cases {
		v := p.Validate(c.user, c.pw)
		if c.want == "" {
			if len(v) != 0 {
				t.Errorf("%s: geçerli olmalı, ihlaller: %v", c.name, v)
			}
			continue
		}
		found := false
		for _, x := range v {
			if x.Code == c.want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: %q ihlali bekleniyordu, alınan: %v", c.name, c.want, v)
		}
	}
}

func TestPasswordPolicyCheckBounds(t *testing.T) {
	good := DefaultPasswordPolicy()
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	bad := []func(*PasswordPolicy){
		func(p *PasswordPolicy) { p.MinLength = 4 },
		func(p *PasswordPolicy) { p.MinClasses = 5 },
		func(p *PasswordPolicy) { p.HistoryCount = 99 },
		func(p *PasswordPolicy) { p.LockoutThreshold = 1 },
		func(p *PasswordPolicy) { p.LockoutMinutes = 0 },
		func(p *PasswordPolicy) { p.IdleTimeoutMinutes = 9999 },
		func(p *PasswordPolicy) { p.SessionMaxHours = -1 },
		func(p *PasswordPolicy) { p.SessionMaxHours = 169 },
		func(p *PasswordPolicy) { p.MinAgeHours, p.MaxAgeDays = 24*100, 30 },
	}
	for i, mut := range bad {
		p := DefaultPasswordPolicy()
		mut(&p)
		if p.Check() == nil {
			t.Errorf("sınır ihlali %d reddedilmeli: %+v", i, p)
		}
	}
}

func TestGeneratePasswordSatisfiesPolicy(t *testing.T) {
	p := DefaultPasswordPolicy()
	seen := map[string]bool{}
	for i := 0; i < 60; i++ {
		pw, err := GeneratePassword(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(pw) < 16 || len(p.Validate("x", pw)) != 0 {
			t.Fatalf("üretilen parola politikaya uymuyor: %q %v", pw, p.Validate("x", pw))
		}
		if seen[pw] {
			t.Fatal("tekrarlanan parola üretildi")
		}
		seen[pw] = true
	}
}

func TestSoDResolveRoleConflict(t *testing.T) {
	sod := DefaultSoDPolicy()
	if !sod.Conflicting(RoleAdmin, RoleAccessManager) || !sod.Conflicting(RoleAccessManager, RoleAdmin) {
		t.Fatal("admin ↔ access_manager çakışmalı")
	}
	if sod.Conflicting(RoleAdmin, RoleAnalyst) || sod.Conflicting(RoleAdmin, RoleAdmin) {
		t.Fatal("admin ↔ analyst çakışmamalı")
	}
	role, conflict := sod.ResolveRoleConflict([]Role{RoleAdmin, RoleAccessManager})
	if !conflict || role != RoleAccessManager {
		t.Fatalf("çakışmada en az yetkili rol seçilmeli: %s %v", role, conflict)
	}
	role, conflict = sod.ResolveRoleConflict([]Role{RoleAdmin, RoleAuditor})
	if !conflict || role != RoleAuditor {
		t.Fatalf("admin+auditor → auditor: %s %v", role, conflict)
	}
	role, conflict = sod.ResolveRoleConflict([]Role{RoleDBA, RoleAnalyst})
	if conflict || role != RoleDBA {
		t.Fatalf("çakışma yok, ilk eşleşme korunmalı: %s %v", role, conflict)
	}
	pairs := sod.ConflictsIn([]Role{RoleAdmin, RoleAuditor, RoleAccessManager})
	if len(pairs) != 3 {
		t.Fatalf("üç çakışan çift beklenir: %v", pairs)
	}
}

func TestDecideMatrix(t *testing.T) {
	enforced := DefaultSoDPolicy()
	enforced.Enforce = true
	open := DefaultSoDPolicy()
	post, get, put := http.MethodPost, http.MethodGet, http.MethodPut
	cases := []struct {
		name   string
		role   Role
		perms  []string
		method string
		path   string
		sod    SoDPolicy
		want   bool
	}{
		{"admin hesap oluşturur (SoD kapalı)", RoleAdmin, nil, post, "/api/v1/assurance/users", open, true},
		{"admin hesap oluşturamaz (SoD açık)", RoleAdmin, nil, post, "/api/v1/assurance/users", enforced, false},
		{"admin oturum kapatamaz (SoD açık)", RoleAdmin, nil, http.MethodDelete, "/api/v1/assurance/sessions/abc", enforced, false},
		{"admin hesapları listeler (SoD açık)", RoleAdmin, nil, get, "/api/v1/assurance/users", enforced, true},
		{"access_manager hesap oluşturur", RoleAccessManager, nil, post, "/api/v1/assurance/users", enforced, true},
		{"access_manager hesap oluşturur (SoD kapalı)", RoleAccessManager, nil, post, "/api/v1/assurance/users", open, true},
		{"access_manager kimlik ayarlarını okur", RoleAccessManager, nil, get, "/api/v1/assurance/identity/sod", enforced, true},
		{"access_manager kural yazamaz", RoleAccessManager, nil, put, "/api/v1/assurance/alert-rules/x", enforced, false},
		{"access_manager sorgu yapamaz", RoleAccessManager, nil, get, "/api/v1/analytics/dash", enforced, false},
		{"access_manager rapor dışa aktaramaz", RoleAccessManager, nil, post, "/api/v1/system/reports/export", enforced, false},
		{"access_manager kendi parolasını değiştirir", RoleAccessManager, nil, post, "/api/v1/auth/change-password", enforced, true},
		{"access_manager denetim olaylarını okur", RoleAccessManager, nil, get, "/api/v1/assurance/audit/events", enforced, true},
		{"access_manager denetim dışa aktaramaz", RoleAccessManager, nil, get, "/api/v1/assurance/audit/export", enforced, false},
		{"access_manager parola politikasını okur", RoleAccessManager, nil, get, "/api/v1/auth/password-policy", enforced, true},
		{"access_manager saat dilimini okur", RoleAccessManager, nil, get, "/api/v1/system/time-zone", enforced, true},
		{"access_manager saat dilimini değiştiremez", RoleAccessManager, nil, put, "/api/v1/system/time-zone", enforced, false},
		{"analyst hesap oluşturamaz", RoleAnalyst, nil, post, "/api/v1/assurance/users", open, false},
		{"dba hesap oluşturamaz", RoleDBA, nil, post, "/api/v1/assurance/users", open, false},
		{"auditor hesap oluşturamaz", RoleAuditor, nil, post, "/api/v1/assurance/users", open, false},
		{"auditor yazamaz", RoleAuditor, nil, post, "/api/v1/guardium/anything", open, false},
		{"auditor parola değiştirebilir", RoleAuditor, nil, post, "/api/v1/auth/change-password", open, true},
		{"auditor okur", RoleAuditor, nil, get, "/api/v1/analytics/dash", open, true},
		{"auditor mindmap okur", RoleAuditor, nil, get, "/api/v1/analytics/mindmap/events", open, true},
		{"analyst mindmap okur", RoleAnalyst, nil, get, "/api/v1/analytics/mindmap/user", open, true},
		{"access_manager mindmap göremez (kişi sorgu geçmişi)", RoleAccessManager, nil, get, "/api/v1/analytics/mindmap/user", enforced, false},
		{"access_manager mindmap kişi listesini göremez", RoleAccessManager, nil, get, "/api/v1/analytics/mindmap/users", open, false},
		{"auditor rapor çalıştırır (salt okuma)", RoleAuditor, nil, post, "/api/v1/system/reports/execute", open, true},
		{"auditor Guardium raporu çalıştırır (salt okuma)", RoleAuditor, nil, post, "/api/v1/guardium/reports/execute", open, true},
		{"auditor rapor şablonu kaydedemez", RoleAuditor, nil, post, "/api/v1/system/reports", open, false},
		{"auditor dışa aktarma izni olmadan dışa aktaramaz", RoleAuditor, nil, post, "/api/v1/guardium/reports/export/prepare", open, false},
		{"access_manager rapor çalıştıramaz", RoleAccessManager, nil, post, "/api/v1/system/reports/execute", open, false},
		{"admin lisans yazar", RoleAdmin, nil, post, "/api/v1/license", open, true},
		{"analyst lisans yazamaz", RoleAnalyst, nil, post, "/api/v1/license", open, false},
		{"analyst restore izinsiz", RoleAnalyst, nil, post, "/api/v1/guardium/restore/start", open, false},
		{"analyst restore izinli", RoleAnalyst, []string{"restore:trigger"}, post, "/api/v1/guardium/restore/start", open, true},
		{"analyst dışa aktarma izinsiz", RoleAnalyst, nil, post, "/api/v1/system/reports/export", open, false},
		{"admin yönetici uçları", RoleAdmin, nil, get, "/api/v1/admin/x", open, true},
		{"dba yönetici uçları", RoleDBA, nil, get, "/api/v1/admin/x", open, false},
		{"auditor ham log izleyemez", RoleAuditor, nil, get, "/api/v1/system/logs/stream", open, false},
		{"eski rol takma adı (viewer) salt okunur", RoleViewer, nil, post, "/api/v1/x", open, false},
	}
	for _, c := range cases {
		d := Decide(c.role, c.perms, c.method, c.path, c.sod)
		if d.Allowed != c.want {
			t.Errorf("%s: izin=%v beklenen=%v (%s)", c.name, d.Allowed, c.want, d.Message)
		}
	}
}

func newPolicyStore(t *testing.T, mut func(*PasswordPolicy)) *SessionStore {
	t.Helper()
	s := setupTestStore(t)
	p := DefaultPasswordPolicy()
	if mut != nil {
		mut(&p)
	}
	if err := s.SavePolicy(p); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLockoutAfterRepeatedFailuresAndUnlock(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold, p.LockoutMinutes = 3, 1 })
	u, _, err := s.CreateManagedUser(NewUserSpec{Username: "lock.me", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.Authenticate("lock.me", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("deneme %d: genel hata beklenir: %v", i, err)
		}
	}
	var locked *LockedError
	if _, err := s.Authenticate("lock.me", "wrong"); !errors.As(err, &locked) || !locked.Until.After(time.Now()) {
		t.Fatalf("eşikte kilitlenmeli: %v", err)
	}
	// Even the correct password is not accepted while locked.
	if _, err := s.Authenticate("lock.me", "Tr0ub4dor&3-Kv7x"); !errors.As(err, &locked) {
		t.Fatalf("kilitliyken doğru parola reddedilmeli: %v", err)
	}
	if err := s.UnlockUser(u.ID); err != nil {
		t.Fatal(err)
	}
	sess, err := s.Authenticate("lock.me", "Tr0ub4dor&3-Kv7x")
	if err != nil {
		t.Fatalf("kilit açıldıktan sonra giriş: %v", err)
	}
	if got, _ := s.GetUser("lock.me"); got.FailedAttempts != 0 || got.LastLoginAt.IsZero() || sess.ID == "" {
		t.Fatalf("sayaç sıfırlanmalı, son giriş yazılmalı: %+v", got)
	}
	// A successful login resets the counter: two errors + success + two errors does not lock.
	_, _ = s.Authenticate("lock.me", "x")
	_, _ = s.Authenticate("lock.me", "x")
	if _, err := s.Authenticate("lock.me", "Tr0ub4dor&3-Kv7x"); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Authenticate("lock.me", "x")
	if _, err := s.Authenticate("lock.me", "x"); errors.As(err, &locked) {
		t.Fatal("başarılı girişten sonra sayaç sıfırlanmalıydı")
	}
	// A non-existent user creates no counter/lock.
	if _, err := s.Authenticate("ghost", "x"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("olmayan kullanıcı: %v", err)
	}
}

func TestLockoutDisabledWhenThresholdZero(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold = 0 })
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "free.user", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		_, _ = s.Authenticate("free.user", "bad")
	}
	if _, err := s.Authenticate("free.user", "Tr0ub4dor&3-Kv7x"); err != nil {
		t.Fatalf("kilitleme kapalıyken giriş: %v", err)
	}
}

func TestDisabledAccountBlockedAfterCorrectPassword(t *testing.T) {
	s := newPolicyStore(t, nil)
	u, _, err := s.CreateManagedUser(NewUserSpec{Username: "off.user", Role: RoleDBA, Password: "Tr0ub4dor&3-Kv7x"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.Authenticate("off.user", "Tr0ub4dor&3-Kv7x")
	if err != nil {
		t.Fatal(err)
	}
	disabled := true
	if _, _, err := s.UpdateUser(u.ID, UserUpdate{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ValidateToken(sess.Token); ok {
		t.Fatal("hesap devre dışı bırakılınca açık oturumlar kapanmalı")
	}
	if _, err := s.Authenticate("off.user", "Tr0ub4dor&3-Kv7x"); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("doğru parola + devre dışı: %v", err)
	}
	// A wrong password does not leak that the account exists/is disabled.
	if _, err := s.Authenticate("off.user", "nope"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("yanlış parola genel hata vermeli: %v", err)
	}
}

func TestTemporaryPasswordForcesChangeAndHistory(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.HistoryCount = 3 })
	u, temp, err := s.CreateManagedUser(NewUserSpec{Username: "new.hire", Role: RoleAnalyst, CreatedBy: "iam"})
	if err != nil || temp == "" {
		t.Fatalf("geçici parola üretilmeli: %v", err)
	}
	if !u.MustChangePassword {
		t.Fatal("yeni hesap parola değiştirmek zorunda")
	}
	sess1, err := s.AuthenticateMeta("new.hire", temp, LoginMeta{IP: "10.1.1.1", UserAgent: "UA/1"})
	if err != nil || !sess1.MustChangePassword || sess1.IP != "10.1.1.1" {
		t.Fatalf("giriş: %+v %v", sess1, err)
	}
	sess2, _ := s.AuthenticateMeta("new.hire", temp, LoginMeta{IP: "10.1.1.2"})

	// A weak password, one containing the user name and a past password are rejected.
	var pe *PolicyError
	if err := s.ChangeOwnPassword(u.ID, sess1.Token, temp, "short"); !errors.As(err, &pe) {
		t.Fatalf("zayıf parola reddedilmeli: %v", err)
	}
	if err := s.ChangeOwnPassword(u.ID, sess1.Token, temp, temp); !errors.As(err, &pe) {
		t.Fatalf("aynı parola reddedilmeli: %v", err)
	}
	if err := s.ChangeOwnPassword(u.ID, sess1.Token, "yanlış-mevcut", "Kv7x-Maviler-bardak-9"); err == nil {
		t.Fatal("mevcut parola yanlışken değişiklik reddedilmeli")
	}
	if err := s.ChangeOwnPassword(u.ID, sess1.Token, temp, "Kv7x-Maviler-bardak-9"); err != nil {
		t.Fatalf("geçerli değişiklik: %v", err)
	}
	if s.MustChangePassword(sess1) {
		t.Fatal("değişiklikten sonra zorunluluk kalkmalı")
	}
	if _, ok := s.ValidateToken(sess2.Token); ok {
		t.Fatal("parola değişince diğer oturumlar kapanmalı")
	}
	if _, ok := s.ValidateToken(sess1.Token); !ok {
		t.Fatal("değişikliği yapan oturum açık kalmalı")
	}
	// History: the last 3 passwords (temp, P1) cannot be reused; new passwords in order.
	pw := []string{"Kv7x-Maviler-bardak-9", "Zr4m-Sarilar-kalem-7!", "Qw8n-Yesiller-defter-3#", "Lp2s-Kirmizi-silgi-5$"}
	cur := pw[0]
	for _, next := range pw[1:] {
		if err := s.ChangeOwnPassword(u.ID, sess1.Token, cur, next); err != nil {
			t.Fatalf("%s → %s: %v", cur, next, err)
		}
		cur = next
	}
	// pw[1] is still in the last 3 (pw[1], pw[2] and the current pw[3]): it cannot be used; pw[0] is now free.
	if err := s.ChangeOwnPassword(u.ID, sess1.Token, cur, pw[1]); !errors.As(err, &pe) || pe.Violations[0].Code != "history" {
		t.Fatalf("geçmiş parola reddedilmeli: %v", err)
	}
	if err := s.ChangeOwnPassword(u.ID, sess1.Token, cur, pw[0]); err != nil {
		t.Fatalf("geçmiş penceresi dışındaki parola serbest olmalı: %v", err)
	}
	if got, _ := s.GetUser("new.hire"); got.PasswordChangedAt.IsZero() || got.MustChangePassword {
		t.Fatalf("hesap durumu: %+v", got)
	}
}

func TestMinPasswordAge(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.MinAgeHours = 24 })
	u, _, err := s.CreateManagedUser(NewUserSpec{Username: "age.user", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x"})
	if err != nil {
		t.Fatal(err)
	}
	sess, _ := s.Authenticate("age.user", "Tr0ub4dor&3-Kv7x")
	// The first (mandatory) change is not blocked by the minimum age.
	if err := s.ChangeOwnPassword(u.ID, sess.Token, "Tr0ub4dor&3-Kv7x", "Kv7x-Maviler-bardak-9"); err != nil {
		t.Fatalf("zorunlu ilk değişiklik: %v", err)
	}
	var pe *PolicyError
	if err := s.ChangeOwnPassword(u.ID, sess.Token, "Kv7x-Maviler-bardak-9", "Zr4m-Sarilar-kalem-7!"); !errors.As(err, &pe) || pe.Violations[0].Code != "min_age" {
		t.Fatalf("asgari yaş: %v", err)
	}
}

func TestPasswordExpiryAndEnforceOnLogin(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.MaxAgeDays = 30 })
	u, _, err := s.CreateManagedUser(NewUserSpec{Username: "old.pw", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x"})
	if err != nil {
		t.Fatal(err)
	}
	s.mutateUser(u.ID, func(x *User) { x.PasswordChangedAt, x.MustChangePassword = time.Now().Add(-45*24*time.Hour), false })
	sess, err := s.Authenticate("old.pw", "Tr0ub4dor&3-Kv7x")
	if err != nil || !sess.MustChangePassword {
		t.Fatalf("süresi dolan parola değişiklik istemeli: %+v %v", sess, err)
	}
	// An old (age unknown) account: the period is not applied; a weak password is enforced only with enforce_on_login.
	admin, err := s.Authenticate("admin", "SecretAdminPass123!")
	if err != nil || admin.MustChangePassword {
		t.Fatalf("yaşı bilinmeyen eski hesap bloklanmamalı: %+v %v", admin, err)
	}
	if got, _ := s.GetUser("admin"); got.PasswordPolicyOK == nil || *got.PasswordPolicyOK {
		t.Fatalf("kullanıcı adını içeren parola uyumsuz işaretlenmeli: %+v", got.PasswordPolicyOK)
	}
	p := s.Policy()
	p.EnforceOnLogin = true
	if err := s.SavePolicy(p); err != nil {
		t.Fatal(err)
	}
	admin, err = s.Authenticate("admin", "SecretAdminPass123!")
	if err != nil || !admin.MustChangePassword {
		t.Fatalf("enforce_on_login açıkken uyumsuz parola değişiklik istemeli: %+v %v", admin, err)
	}
}

func TestIdleTimeoutAndAbsoluteLifetime(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.IdleTimeoutMinutes, p.SessionMaxHours = 5, 2 })
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "idle.user", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x"}); err != nil {
		t.Fatal(err)
	}
	sess, _ := s.Authenticate("idle.user", "Tr0ub4dor&3-Kv7x")
	if _, ok := s.ValidateToken(sess.Token); !ok {
		t.Fatal("taze oturum geçerli olmalı")
	}
	s.mu.Lock()
	sess.LastSeen = time.Now().Add(-6 * time.Minute)
	s.mu.Unlock()
	if _, ok := s.ValidateToken(sess.Token); ok {
		t.Fatal("boşta kalma süresi aşılınca oturum kapanmalı")
	}
	sess, _ = s.Authenticate("idle.user", "Tr0ub4dor&3-Kv7x")
	s.mu.Lock()
	sess.CreatedAt = time.Now().Add(-3 * time.Hour)
	sess.ExpiresAt = time.Now().Add(time.Hour)
	s.mu.Unlock()
	if _, ok := s.ValidateToken(sess.Token); ok {
		t.Fatal("azami oturum ömrü aşılınca oturum kapanmalı")
	}
	// Activity extends the period.
	sess, _ = s.Authenticate("idle.user", "Tr0ub4dor&3-Kv7x")
	for i := 0; i < 3; i++ {
		s.mu.Lock()
		sess.LastSeen = time.Now().Add(-4 * time.Minute)
		s.mu.Unlock()
		if _, ok := s.ValidateToken(sess.Token); !ok {
			t.Fatalf("etkin oturum açık kalmalı (tur %d)", i)
		}
	}
}

// The "unlimited" choice in Settings -> General: when idle timeout is 0 and maximum lifetime is 0 the session is closed neither by idling nor by age;
// the cookie/session lifetime is not cut by the default 24 hours either.
func TestUnlimitedIdleAndSessionLifetime(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.IdleTimeoutMinutes, p.SessionMaxHours = 0, 0 })
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "long.user", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x"}); err != nil {
		t.Fatal(err)
	}
	sess, err := s.Authenticate("long.user", "Tr0ub4dor&3-Kv7x")
	if err != nil {
		t.Fatal(err)
	}
	if sess.ExpiresAt.Before(time.Now().Add(365 * 24 * time.Hour)) {
		t.Fatalf("sınırsız oturum varsayılan ömürle kısılmamalı: %v", sess.ExpiresAt)
	}
	s.mu.Lock()
	sess.CreatedAt = time.Now().Add(-30 * 24 * time.Hour)
	sess.LastSeen = time.Now().Add(-10 * 24 * time.Hour)
	s.mu.Unlock()
	if _, ok := s.ValidateToken(sess.Token); !ok {
		t.Fatal("boşta kalma ve azami süre sınırsızken oturum açık kalmalı")
	}
}

func TestSessionListingRevocationAndRoleChange(t *testing.T) {
	s := newPolicyStore(t, nil)
	u, _, _ := s.CreateManagedUser(NewUserSpec{Username: "ses.user", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x"})
	a, _ := s.AuthenticateMeta("ses.user", "Tr0ub4dor&3-Kv7x", LoginMeta{IP: "10.0.0.5", UserAgent: "Mozilla/5.0"})
	b, _ := s.AuthenticateMeta("ses.user", "Tr0ub4dor&3-Kv7x", LoginMeta{IP: "10.0.0.6", UserAgent: "curl/8"})
	list := s.ListSessions()
	found := 0
	for _, si := range list {
		if si.Username == "ses.user" {
			found++
			if si.ID == a.Token || si.ID == b.Token {
				t.Fatal("oturum kimliği token olmamalı")
			}
			if si.IP == "" || si.UserAgent == "" || si.AuthMethod != "local" {
				t.Fatalf("oturum ayrıntıları eksik: %+v", si)
			}
		}
	}
	if found != 2 {
		t.Fatalf("iki oturum beklenir: %d", found)
	}
	if user, err := s.RevokeSessionByID(a.ID); err != nil || user != "ses.user" {
		t.Fatalf("oturum kapatma: %v %s", err, user)
	}
	if _, ok := s.ValidateToken(a.Token); ok {
		t.Fatal("kapatılan oturum geçersiz olmalı")
	}
	// A role change is reflected in an open session immediately.
	role := RoleAuditor
	if _, _, err := s.UpdateUser(u.ID, UserUpdate{Role: &role}); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.ValidateToken(b.Token); !ok || got.Role != RoleAuditor {
		t.Fatalf("rol değişikliği oturuma yansımalı: %+v", got)
	}
	if _, err := s.RevokeSessionByID("yok"); err == nil {
		t.Fatal("olmayan oturum hata vermeli")
	}
}

func TestCreateManagedUserValidation(t *testing.T) {
	s := newPolicyStore(t, nil)
	bad := []NewUserSpec{
		{Username: "x", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x"},
		{Username: "bad name!", Role: RoleAnalyst},
		{Username: "okname", Role: "superuser"},
		{Username: "weakpw", Role: RoleAnalyst, Password: "12345678"},
		{Username: "Admin", Role: RoleAnalyst}, // collides with the bootstrap admin (case-insensitive)
	}
	for i, spec := range bad {
		if _, _, err := s.CreateManagedUser(spec); err == nil {
			t.Errorf("geçersiz istek %d kabul edildi: %+v", i, spec)
		}
	}
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "dup.user", Role: RoleAnalyst}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "DUP.user", Role: RoleAnalyst}); err == nil {
		t.Fatal("aynı kullanıcı adı (harf duyarsız) reddedilmeli")
	}
}

func TestResetPasswordRevokesSessionsAndForcesChange(t *testing.T) {
	s := newPolicyStore(t, nil)
	u, _, _ := s.CreateManagedUser(NewUserSpec{Username: "reset.me", Role: RoleDBA, Password: "Tr0ub4dor&3-Kv7x"})
	old, _ := s.Authenticate("reset.me", "Tr0ub4dor&3-Kv7x")
	generated, err := s.ResetPassword(u.ID, "")
	if err != nil || generated == "" {
		t.Fatalf("sıfırlama: %v", err)
	}
	if _, ok := s.ValidateToken(old.Token); ok {
		t.Fatal("sıfırlamada oturumlar kapanmalı")
	}
	if _, err := s.Authenticate("reset.me", "Tr0ub4dor&3-Kv7x"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("eski parola geçersiz olmalı")
	}
	sess, err := s.Authenticate("reset.me", generated)
	if err != nil || !sess.MustChangePassword {
		t.Fatalf("üretilen parola ile giriş ve zorunlu değişiklik: %+v %v", sess, err)
	}
	var pe *PolicyError
	if _, err := s.ResetPassword(u.ID, "weak"); !errors.As(err, &pe) {
		t.Fatalf("zayıf parola ile sıfırlama reddedilmeli: %v", err)
	}
	if _, err := s.ResetPassword("yok", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("olmayan hesap: %v", err)
	}
}

func TestDeleteUserAndCountActive(t *testing.T) {
	s := newPolicyStore(t, nil)
	if s.CountActive(RoleAdmin) != 1 {
		t.Fatalf("bootstrap admin sayılmalı: %d", s.CountActive(RoleAdmin))
	}
	u, _, _ := s.CreateManagedUser(NewUserSpec{Username: "iam.one", Role: RoleAccessManager})
	if s.CountActive(RoleAccessManager) != 1 {
		t.Fatal("access_manager sayılmalı")
	}
	d := true
	_, _, _ = s.UpdateUser(u.ID, UserUpdate{Disabled: &d})
	if s.CountActive(RoleAccessManager) != 0 {
		t.Fatal("devre dışı hesap sayılmamalı")
	}
	if _, err := s.DeleteUser(u.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.GetUserByID(u.ID); ok {
		t.Fatal("silinen hesap bulunmamalı")
	}
	if _, err := s.DeleteUser(u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ikinci silme: %v", err)
	}
	for _, usr := range s.ListUsers() {
		if usr.PasswordHash != "" {
			t.Fatal("liste parola özeti sızdırmamalı")
		}
	}
	if !strings.EqualFold(s.ListUsers()[0].Username, "admin") {
		t.Fatalf("liste sıralı olmalı: %v", s.ListUsers()[0].Username)
	}
}
