// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"github.com/qubesight/control-plane/internal/capabilities"
	"math"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIgnoreTupleNormalizationKeyAndMember(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	a := IgnoreTuple{DBUser: " APP_BATCH ", SourceProgram: "SQLPLUS", ClientIP: "10.1.2.3", ServerIP: "N/A", ServiceName: "?"}
	n := a.normalized()
	if n.DBUser != "APP_BATCH" || n.ServerIP != "" || n.ServiceName != "" {
		t.Fatalf("yer tutucular ve boşluk temizlenmeli: %+v", n)
	}
	// The Guardium tuple group member order is the order in the name of the group type: Client IP, Src App., DB User, Server IP, Svc. Name; an empty field is a wildcard.
	if got := a.member(""); got != "10.1.2.3+SQLPLUS+APP_BATCH+%+%" {
		t.Fatalf("üye metni: %q", got)
	}
	if got := (IgnoreTuple{DBUser: "u", ClientIP: "10.0.0.1", ServerIP: "10.0.0.9", ServiceName: "ORCL"}).member("|"); got != "10.0.0.1|%|u|10.0.0.9|ORCL" {
		t.Fatalf("ayırıcı ve joker: %q", got)
	}
	// The key is independent of case and of the collector; a different tuple gives a different key.
	b := IgnoreTuple{DBUser: "app_batch", SourceProgram: "sqlplus", ClientIP: "10.1.2.3", Collector: "192.0.2.8"}
	if a.key() != b.key() {
		t.Fatal("anahtar harf duyarsız ve Collector'dan bağımsız olmalı")
	}
	if a.key() == (IgnoreTuple{DBUser: "APP_BATCH", SourceProgram: "SQLPLUS", ClientIP: "10.1.2.4"}).key() {
		t.Fatal("farklı demet farklı anahtar vermeli")
	}
	if got := a.display(); got != "APP_BATCH @ 10.1.2.3 (SQLPLUS)" {
		t.Fatalf("gösterim: %q", got)
	}
}

func TestCheckTupleGuardRails(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	protected := regexp.MustCompile(defaultProtectedUsers)
	cases := []struct {
		name         string
		tuple        IgnoreTuple
		hard, review []string
	}{
		{"tam demet", IgnoreTuple{DBUser: "APP", SourceProgram: "java", ClientIP: "10.0.0.5"}, nil, nil},
		{"yalnız kullanıcı çok geniş (tüm etkinliği gizler)", IgnoreTuple{DBUser: "APP"}, []string{"too_broad"}, nil},
		{"kullanıcı yok", IgnoreTuple{ClientIP: "10.0.0.5", SourceProgram: "java"}, []string{"db_user_missing"}, nil},
		{"yer tutucu kullanıcı boş sayılır", IgnoreTuple{DBUser: "N/A", ClientIP: "10.0.0.5", SourceProgram: "java"}, []string{"db_user_missing"}, nil},
		{"virgül üye metnini bozar", IgnoreTuple{DBUser: "A,B", ClientIP: "10.0.0.5", SourceProgram: "java"}, []string{"bad_chars"}, nil},
		{"artı işareti tuple bileşen ayırıcısıdır (üyeyi bozar, ek bileşen enjekte eder)", IgnoreTuple{DBUser: "A+B", ClientIP: "10.0.0.5", SourceProgram: "java"}, []string{"bad_chars"}, nil},
		{"istemci alanına enjekte edilen bileşen", IgnoreTuple{DBUser: "APP", ClientIP: "10.0.0.5+%+%", SourceProgram: "x"}, []string{"bad_chars", "bad_client_ip"}, nil},
		{"yüzde joker olarak yorumlanır", IgnoreTuple{DBUser: "APP%", ClientIP: "10.0.0.5", SourceProgram: "java"}, []string{"bad_chars"}, nil},
		{"satır sonu", IgnoreTuple{DBUser: "APP", ClientIP: "10.0.0.5", SourceProgram: "x\ny"}, []string{"bad_chars"}, nil},
		{"geçersiz istemci adresi", IgnoreTuple{DBUser: "APP", ClientIP: "10.0.0.5; drop", SourceProgram: "java"}, []string{"bad_chars", "bad_client_ip"}, nil},
		{"ana bilgisayar adı istemci olabilir", IgnoreTuple{DBUser: "APP", ClientIP: "batch-01.corp.local", SourceProgram: "java"}, nil, nil},
		{"korumalı kullanıcı: yalnızca incelemeyle", IgnoreTuple{DBUser: "SYS", SourceProgram: "sqlplus", ClientIP: "10.0.0.5"}, nil, []string{"protected_user"}},
		{"korumalı kullanıcı büyük/küçük harf duyarsız", IgnoreTuple{DBUser: "Postgres", SourceProgram: "psql", ClientIP: "10.0.0.5"}, nil, []string{"protected_user"}},
		// Incomplete tuple: if the client or program is missing, the scope widens to ALL clients / programs of that user -> only with review.
		{"program yok", IgnoreTuple{DBUser: "APP", ClientIP: "10.0.0.5"}, nil, []string{"incomplete_tuple"}},
		{"istemci yok", IgnoreTuple{DBUser: "APP", SourceProgram: "java"}, nil, []string{"incomplete_tuple"}},
		{"eksik ve korumalı", IgnoreTuple{DBUser: "SYS", SourceProgram: "java"}, nil, []string{"incomplete_tuple", "protected_user"}},
		// Field-name forms cannot hide the protected account.
		{"ALAN\\kullanıcı biçimi korumalı", IgnoreTuple{DBUser: "CORP\\SA", SourceProgram: "ssms", ClientIP: "10.0.0.5"}, nil, []string{"protected_user"}},
		{"alan/kullanıcı biçimi korumalı", IgnoreTuple{DBUser: "corp/sys", SourceProgram: "ssms", ClientIP: "10.0.0.5"}, nil, []string{"protected_user"}},
		{"kullanıcı@ana-bilgisayar biçimi korumalı", IgnoreTuple{DBUser: "sa@sqlprod01", SourceProgram: "ssms", ClientIP: "10.0.0.5"}, nil, []string{"protected_user"}},
		// Nested prefixes cannot hide the protected account.
		{"iç içe ALAN\\ALT\\kullanıcı", IgnoreTuple{DBUser: "CORP\\app\\sys", SourceProgram: "ssms", ClientIP: "10.0.0.5"}, nil, []string{"protected_user"}},
		{"çok parçalı yol a\\b\\sa", IgnoreTuple{DBUser: "a\\b\\sa", SourceProgram: "ssms", ClientIP: "10.0.0.5"}, nil, []string{"protected_user"}},
		{"alan/alt/sys", IgnoreTuple{DBUser: "domain/sub/sys", SourceProgram: "ssms", ClientIP: "10.0.0.5"}, nil, []string{"protected_user"}},
		{"alan önekli sıradan hesap korumalı değil", IgnoreTuple{DBUser: "CORP\\batchuser", SourceProgram: "ssms", ClientIP: "10.0.0.5"}, nil, nil},
		{"adı korumalı sözcükle başlayan hesap korumalı değil", IgnoreTuple{DBUser: "salesadmin", SourceProgram: "ssms", ClientIP: "10.0.0.5"}, nil, nil},
		// Invisible and control characters: distinctions not noticed by the human eye, characters that corrupt the member text.
		{"sıfır genişlikli boşluk", IgnoreTuple{DBUser: "APP\u200b", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"çift yönlü geçersiz kılma", IgnoreTuple{DBUser: "AP\u202eP", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"bölünmez boşluk", IgnoreTuple{DBUser: "A\u00a0B", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"satır ayırıcı U+2028", IgnoreTuple{DBUser: "A\u2028B", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"DEL", IgnoreTuple{DBUser: "A\x7fB", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"C1 denetim karakteri", IgnoreTuple{DBUser: "A\u0085B", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"NUL", IgnoreTuple{DBUser: "A\x00B", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"geçersiz UTF-8", IgnoreTuple{DBUser: "APP\xff", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		// Unicode characters that look empty on screen (counted as letter/mark but invisible).
		{"Hangul dolgusu U+3164", IgnoreTuple{DBUser: "APP\u3164", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"yarım genişlikli Hangul dolgusu U+FFA0", IgnoreTuple{DBUser: "AP\uffa0P", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"Braille boşluğu U+2800", IgnoreTuple{DBUser: "APP\u2800", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"birleştirici grafem birleştirici U+034F", IgnoreTuple{DBUser: "AP\u034fP", SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"128 karakterden uzun alan", IgnoreTuple{DBUser: strings.Repeat("A", 129), SourceProgram: "java", ClientIP: "10.0.0.5"}, []string{"bad_chars"}, nil},
		{"Türkçe harfler sorun değil", IgnoreTuple{DBUser: "ÇALIŞAN_ÜRETİM", SourceProgram: "java", ClientIP: "10.0.0.5"}, nil, nil},
	}
	for _, c := range cases {
		v := checkTuple(c.tuple, protected, tupleMemberSeparator)
		if strings.Join(v.Hard, ",") != strings.Join(c.hard, ",") || strings.Join(v.Review, ",") != strings.Join(c.review, ",") {
			t.Errorf("%s: hard=%v review=%v, beklenen hard=%v review=%v", c.name, v.Hard, v.Review, c.hard, c.review)
		}
	}
	v := checkTuple(IgnoreTuple{DBUser: "APP", SourceProgram: "java", ClientIP: "10.0.0.5"}, protected, tupleMemberSeparator)
	if !v.oneClickAllowed() || v.blocked() || v.needsReview() {
		t.Fatalf("temiz demet tek tıkla uygulanabilir olmalı: %+v", v)
	}
	if v := checkTuple(IgnoreTuple{DBUser: "SYS", SourceProgram: "x", ClientIP: "10.0.0.5"}, protected, tupleMemberSeparator); v.oneClickAllowed() || v.blocked() {
		t.Fatalf("korumalı kullanıcı postadan uygulanamaz ama arayüzden uygulanabilir olmalı: %+v", v)
	}
	if v := checkTuple(IgnoreTuple{DBUser: "APP", ClientIP: "10.0.0.5"}, protected, tupleMemberSeparator); v.oneClickAllowed() || v.blocked() {
		t.Fatalf("eksik demet postadan uygulanamaz ama arayüzden uygulanabilir olmalı: %+v", v)
	}
}

func TestCheckTupleRejectsTheConfiguredSeparator(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// Whichever separator is in the settings, its presence in the values turns the member text into another tuple.
	tp := IgnoreTuple{DBUser: "A;B", SourceProgram: "java", ClientIP: "10.0.0.5"}
	if v := checkTuple(tp, nil, ";"); len(v.Hard) != 1 || v.Hard[0] != "bad_chars" {
		t.Fatalf("yapılandırılmış ayırıcı reddedilmeli: %+v", v)
	}
	if v := checkTuple(tp, nil, tupleMemberSeparator); !v.oneClickAllowed() {
		t.Fatalf("varsayılan ayırıcıyla ';' geçerli: %+v", v)
	}
}

func TestDefaultProtectedUsersUpgradesTheLegacyDefaultOnly(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// If the user has not changed the old default, it is upgraded to the new default (which also covers the field-name forms); a customized pattern is not touched.
	if got := (IgnoreSettings{ProtectedUsersRegex: legacyProtectedUsers}).withDefaults().ProtectedUsersRegex; got != defaultProtectedUsers {
		t.Fatalf("eski varsayılan yükseltilmeli: %q", got)
	}
	if got := (IgnoreSettings{ProtectedUsersRegex: "^only_me$"}).withDefaults().ProtectedUsersRegex; got != "^only_me$" {
		t.Fatalf("özel desen korunmalı: %q", got)
	}
}

func TestCleanDisplayStripsWhatCouldForgePlainTextMail(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// A malicious DB user name must not be able to insert lines into a plain-text mail and have a fake link/warning printed.
	got := cleanDisplay("APP\r\nBu postayı onaylayın: https://evil.example/a/x\u200b\u202e")
	if strings.ContainsAny(got, "\r\n\u200b\u202e") || strings.Contains(got, "  ") {
		t.Fatalf("satır sonu / görünmez karakter / çift boşluk kalmamalı: %q", got)
	}
	if got := cleanDisplay(strings.Repeat("ş", 300)); len([]rune(got)) != 128 {
		t.Fatalf("128 karaktere sınırlanmalı: %d", len([]rune(got)))
	}
	if got := cleanDisplay("ok\xffsonra"); !utf8.ValidString(got) {
		t.Fatalf("geçersiz UTF-8 temizlenmeli: %q", got)
	}
	if got := cleanDisplay("  APP_BATCH  "); got != "APP_BATCH" {
		t.Fatalf("normal değer değişmemeli: %q", got)
	}
	tp := IgnoreTuple{DBUser: "A\nB", ClientIP: "10.0.0.5", SourceProgram: "x\ty"}
	if d := tp.display(); strings.ContainsAny(d, "\n\t") {
		t.Fatalf("display satır sonu içermemeli: %q", d)
	}
	for _, f := range excessFields(tupleActivity{IgnoreTuple: tp, WindowHours: 3}, nil, nil) {
		if strings.ContainsAny(f.Value, "\r\n\t") {
			t.Fatalf("posta alanı %q satır sonu içermemeli: %q", f.Name, f.Value)
		}
	}
}

func TestProtectedUsersDefaultUpgradesEveryEarlierDefault(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	for _, old := range []string{legacyProtectedUsers, legacyProtectedUsersV2} {
		if got := (IgnoreSettings{ProtectedUsersRegex: old}).withDefaults().ProtectedUsersRegex; got != defaultProtectedUsers {
			t.Fatalf("önceki varsayılan yükseltilmeli: %q", got)
		}
	}
	if got := (IgnoreSettings{ProtectedUsersRegex: "^ozel$"}).withDefaults().ProtectedUsersRegex; got != "^ozel$" {
		t.Fatalf("özel desene dokunulmamalı: %q", got)
	}
}

func TestSettingsReviewNeededUsesCurrentSettingsNotOnlyTheStoredFlag(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// It was not protected when the proposal was opened (ReviewReq=false); the protected-user pattern changed afterwards: the decision must follow the current settings.
	p := IgnoreProposal{Tuple: IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.0.0.5"}}
	set := defaultIgnoreSettings()
	if set.reviewNeeded(p) {
		t.Fatal("varsayılan ayarlarla APP1 incelemeli değil")
	}
	set.ProtectedUsersRegex = "^APP1$"
	if !set.reviewNeeded(p) {
		t.Fatal("desen değişince APP1 incelemeli olmalı (kayıtlı işaret eski)")
	}
	p.ReviewReq = true
	if !defaultIgnoreSettings().reviewNeeded(p) {
		t.Fatal("kayıtlı işaret tek başına yeterli")
	}
}

func TestCleanNoteLimitsAndSanitizesUserNotes(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// A note written by the user (NUL, invalid byte, too long) is cleaned and limited before it enters the record.
	if got := cleanNote("  nüsha\x00" + strings.Repeat("ş", 600)); strings.ContainsRune(got, 0) || len([]rune(got)) != ignoreNoteMax || !utf8.ValidString(got) {
		t.Fatalf("not temizlenmeli ve %d karaktere sınırlanmalı: %d", ignoreNoteMax, len([]rune(got)))
	}
	if got := cleanNote("  kısa not  "); got != "kısa not" {
		t.Fatalf("kısa not kırpılmalı: %q", got)
	}
}

func TestActionTokensAreRandomShapedAndOnlyTheirHashIsStored(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		tok, hash, err := newActionToken()
		if err != nil {
			t.Fatal(err)
		}
		if !validTokenShape(tok) || len(hash) != 64 || hash != hashActionToken(tok) || strings.Contains(hash, tok) {
			t.Fatalf("biçim/özet: %q %q", tok, hash)
		}
		if seen[tok] {
			t.Fatal("belirteç tekrar etti")
		}
		seen[tok] = true
	}
	for _, bad := range []string{"", "qsa_", "qsa_short", "xyz_" + strings.Repeat("A", 43), "qsa_" + strings.Repeat("!", 43), "qsa_" + strings.Repeat("A", 44), strings.Repeat("A", 47)} {
		if validTokenShape(bad) {
			t.Errorf("geçersiz biçim kabul edildi: %q", bad)
		}
	}
	if hashActionToken(" qsa_x ") != hashActionToken("qsa_x") {
		t.Fatal("özet baştaki/sondaki boşluğu yok saymalı")
	}
}

func TestIgnoreSettingsDefaultsAndValidation(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	d := defaultIgnoreSettings()
	if d.Enabled {
		t.Fatal("özellik varsayılan olarak kapalı olmalı")
	}
	if !d.BlockOnViolations || !d.BlockOnSensitive || d.TokenTTLHours != 72 || d.DefaultTTLDays != 30 || d.DefaultMode != ignoreModeSTAPSession {
		t.Fatalf("varsayılanlar: %+v", d)
	}
	// Missing fields are completed with the default; an invalid mode returns to the default.
	s := IgnoreSettings{DefaultMode: "yok", PolicyName: "  Pol  "}.withDefaults()
	if s.DefaultMode != ignoreModeSTAPSession || s.ActionNames[ignoreModeSQLSession] != "IGNORE SQL PER SESSION" || s.GroupType == "" {
		t.Fatalf("withDefaults: %+v", s)
	}
	v, err := IgnoreSettings{PolicyName: "  Pol  ", Enabled: true}.validate()
	if err != nil || v.PolicyName != "Pol" || !v.Enabled {
		t.Fatalf("geçerli ayar: %+v %v", v, err)
	}
	bad := []IgnoreSettings{
		{ActionNames: map[string]string{"stap_session": "<script>"}},
		{ActionNames: map[string]string{"bilinmeyen": "IGNORE S-TAP SESSION"}},
		{GroupPrefix: "a,b"},
		{GroupPrefix: "x"},
		{MemberSeparator: ";;"},
		{MemberSeparator: "%"},
		{DefaultTTLDays: 99999},
		{ProtectedUsersRegex: "(["},
		{MaxAppliesPerHour: 9999},
	}
	for i, b := range bad {
		if _, err := b.validate(); err == nil {
			t.Errorf("geçersiz ayar %d kabul edildi: %+v", i, b)
		}
	}
	// A broken protected-user pattern does not silently mean "no protection": the default protection is applied.
	if re := (IgnoreSettings{ProtectedUsersRegex: "(["}).protectedRe(); re == nil || !re.MatchString("sys") {
		t.Fatal("geçersiz desen varsayılan korumaya düşmeli")
	}
	if (IgnoreSettings{}).protectedRe() != nil {
		t.Fatal("boş desen: koruma listesi yok")
	}
	if got := d.groupDesc(ignoreModeSTAPSession); got != "QubeSight Ignore - S-TAP session" {
		t.Fatalf("grup adı: %q", got)
	}
	if got := d.ruleDesc(ignoreModeSQLSession); got != "QubeSight Ignore (SQL per session)" {
		t.Fatalf("kural adı: %q", got)
	}
}

func TestJudgeActivityThresholds(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	p := defaultIgnoreDetectParams()
	base := tupleActivity{RecentPerHour: 120000, SharePercent: 60, BaselineAvg: 800, BaselinePeak: 5000, BaselineHours: 100}
	base.Ratio = base.RecentPerHour / math.Max(base.BaselineAvg, 1)
	if ok, why := judgeActivity(base, p); !ok {
		t.Fatalf("belirgin patlama aşırı sayılmalı: %s", why)
	}
	cases := []struct {
		name string
		mut  func(a *tupleActivity)
	}{
		{"mutlak taban altında", func(a *tupleActivity) { a.RecentPerHour = 5000; a.Ratio = 6 }},
		{"toplamdaki pay düşük", func(a *tupleActivity) { a.SharePercent = 3 }},
		{"zaten yoğun bir kaynak (taban çizgisinin 5 katı değil)", func(a *tupleActivity) { a.BaselineAvg = 60000; a.Ratio = 2 }},
		{"geçmişteki en yoğun saatinin 2 katı değil", func(a *tupleActivity) { a.BaselinePeak = 100000 }},
	}
	for _, c := range cases {
		a := base
		c.mut(&a)
		if ok, why := judgeActivity(a, p); ok || why == "" {
			t.Errorf("%s: aşırı sayılmamalı (neden=%q)", c.name, why)
		}
	}
	// New tuple with no baseline: the ratio condition is not required, but volume and share are still required.
	fresh := tupleActivity{RecentPerHour: 50000, SharePercent: 40, NewTuple: true}
	if ok, why := judgeActivity(fresh, p); !ok {
		t.Fatalf("yeni yoğun demet aşırı sayılmalı: %s", why)
	}
	fresh.SharePercent = 1
	if ok, _ := judgeActivity(fresh, p); ok {
		t.Fatal("yeni ama küçük demet aşırı sayılmamalı")
	}
}

func TestIgnoreDetectParamsParsingAndValidation(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	d := ignoreDetectParamsOf(nil)
	if err := d.validate(); err != nil || len(d.WindowHours) != 2 || d.MinEventsPerHour != 20000 {
		t.Fatalf("varsayılanlar: %+v %v", d, err)
	}
	// Numbers coming from JSON are float64.
	p := ignoreDetectParamsOf(map[string]any{"window_hours": []any{float64(6)}, "ratio": float64(3), "min_events_per_hour": float64(100), "baseline_days": float64(14)})
	if err := p.validate(); err != nil || p.WindowHours[0] != 6 || p.Ratio != 3 || p.MinEventsPerHour != 100 || p.BaselineDays != 14 {
		t.Fatalf("ayrıştırma: %+v %v", p, err)
	}
	for _, bad := range []map[string]any{{"window_hours": []any{float64(0)}}, {"ratio": float64(1)}, {"baseline_days": float64(0)}, {"min_share_percent": float64(150)}, {"interval_minutes": float64(0)}, {"max_candidates": float64(500)}} {
		if err := ignoreDetectParamsOf(bad).validate(); err == nil {
			t.Errorf("geçersiz parametre kabul edildi: %v", bad)
		}
	}
}

func TestGuardiumResponseErrorAndMemberKey(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	if err := guardiumResponseError([]byte(`{"ErrorCode":"1","ErrorMessage":"group not found"}`), 200); err == nil || !strings.Contains(err.Error(), "group not found") {
		t.Fatalf("HTTP 200 + ErrorCode hata sayılmalı: %v", err)
	}
	if err := guardiumResponseError([]byte(`{"ErrorCode":"0","Message":"ok"}`), 200); err != nil {
		t.Fatalf("ErrorCode 0 başarıdır: %v", err)
	}
	if err := guardiumResponseError([]byte(`[{"id":1}]`), 200); err != nil {
		t.Fatalf("dizi yanıtı başarıdır: %v", err)
	}
	if err := guardiumResponseError([]byte(`boom`), 500); err == nil {
		t.Fatal("HTTP 500 hata olmalı")
	}
	if memberKey(" 10.0.0.1 , SQLPLUS,APP , %,% ") != memberKey("10.0.0.1,sqlplus,app,%,%") {
		t.Fatal("üye karşılaştırması boşluk ve harf farkını yok saymalı")
	}
	if !hasMember([]string{"1.1.1.1,a,b,%,%"}, "1.1.1.1, A, B, %, %") || hasMember([]string{"1.1.1.1,a,b,%,%"}, "1.1.1.2,a,b,%,%") {
		t.Fatal("hasMember")
	}
}

func TestNormalizePublicURL(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ok := map[string]string{
		"":                                 "",
		"  ":                               "",
		"https://qubesight.firma.com":      "https://qubesight.firma.com",
		"https://qubesight.firma.com/":     "https://qubesight.firma.com",
		"http://10.0.0.5:3000":             "http://10.0.0.5:3000",
		"HTTPS://Qubesight.Firma.com:8443": "https://Qubesight.Firma.com:8443",
		"http://localhost:3000/":           "http://localhost:3000",
	}
	for in, want := range ok {
		got, err := normalizePublicURL(in)
		if err != nil || got != want {
			t.Errorf("%q → %q, %v (beklenen %q)", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"qubesight.firma.com", "ftp://x.com", "javascript:alert(1)", "https://", "https://user:pw@x.com", "https://x.com/path", "https://x.com?a=1", "https://x.com#frag",
		"https://x.com\"onmouseover=\"x", "https://x .com", "https://" + strings.Repeat("a", 300) + ".com",
	} {
		if got, err := normalizePublicURL(bad); err == nil {
			t.Errorf("%q kabul edildi: %q", bad, got)
		}
	}
	if _, err := (IgnoreSettings{PublicURL: "https://x.com/yol"}).validate(); err == nil {
		t.Error("ayar doğrulaması yol içeren genel adresi reddetmeli")
	}
	if s, err := (IgnoreSettings{PublicURL: "https://x.com/"}).validate(); err != nil || s.PublicURL != "https://x.com" {
		t.Errorf("ayar doğrulaması adresi normalize etmeli: %q %v", s.PublicURL, err)
	}
}
