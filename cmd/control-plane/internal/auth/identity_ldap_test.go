// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/ldaptest"
)

const baseDN = "dc=example,dc=org"

func people() []ldaptest.Entry {
	person := func(uid, cn, pw string, extra map[string][]string) ldaptest.Entry {
		attrs := map[string][]string{"objectClass": {"person"}, "uid": {uid}, "cn": {cn}, "mail": {uid + "@example.org"}, "employeeID": {"E-" + uid}}
		for k, v := range extra {
			attrs[k] = v
		}
		return ldaptest.Entry{DN: "uid=" + uid + ",ou=people," + baseDN, Password: pw, Attrs: attrs}
	}
	group := func(cn string, members ...string) ldaptest.Entry {
		return ldaptest.Entry{DN: "cn=" + cn + ",ou=groups," + baseDN, Attrs: map[string][]string{"objectClass": {"groupOfNames"}, "cn": {cn}, "member": members}}
	}
	dn := func(uid string) string { return "uid=" + uid + ",ou=people," + baseDN }
	return []ldaptest.Entry{
		{DN: "cn=svc," + baseDN, Password: "svc-secret", Attrs: map[string][]string{"cn": {"svc"}}},
		{DN: baseDN, Attrs: map[string][]string{"dc": {"example"}}},
		person("alice", "Alice Admin", "Alice#Pass-2026", map[string][]string{"memberOf": {"cn=qs-admins,ou=groups," + baseDN}}),
		person("bob", "Bob Auditor", "Bob#Pass-2026", map[string][]string{"memberOf": {"cn=qs-auditors,ou=groups," + baseDN}}),
		person("carol", "Carol Both", "Carol#Pass-2026", map[string][]string{"memberOf": {"cn=qs-admins,ou=groups," + baseDN, "cn=qs-access,ou=groups," + baseDN}}),
		person("dave", "Dave Nobody", "Dave#Pass-2026", nil),
		person("erin", "Erin Grouped", "Erin#Pass-2026", nil), // no memberOf: via group search
		person("twin", "Twin One", "Twin#Pass-2026", nil),
		{DN: "uid=twin2,ou=people," + baseDN, Password: "x", Attrs: map[string][]string{"objectClass": {"person"}, "uid": {"twin"}, "cn": {"Twin Two"}}},
		group("qs-dba", dn("erin")),
	}
}

func ldapConfig(addr string) LDAPConfig {
	c := DefaultLDAPConfig()
	c.Enabled = true
	c.URL = "ldap://" + addr
	c.AllowCleartext = true
	c.BindDN = "cn=svc," + baseDN
	c.BindPassword = "svc-secret"
	c.BaseDN = baseDN
	c.GroupBaseDN = "ou=groups," + baseDN
	c.PersonRefAttr = "employeeID"
	c.GroupMappings = []GroupMapping{
		{DirectoryGroup: "qs-admins", Role: RoleAdmin},
		{DirectoryGroup: "cn=qs-auditors,ou=groups," + baseDN, Role: RoleAuditor},
		{DirectoryGroup: "qs-access", Role: RoleAccessManager},
		{DirectoryGroup: "qs-dba", Role: RoleDBA, Permissions: []string{"reports:export"}},
	}
	return c
}

func selfSigned(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ldap.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, string(pemBytes)
}

func TestLDAPAuthenticateResolvesGroupsAndEscapesInput(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false)
	cfg := ldapConfig(srv.Addr())

	res := cfg.Test()
	if !res.OK {
		t.Fatalf("bağlantı testi: %+v", res)
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "şifresiz") {
		t.Fatalf("düz metin uyarısı bekleniyordu: %v", res.Warnings)
	}

	id, err := cfg.Authenticate("alice", "Alice#Pass-2026")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	if id.Email != "alice@example.org" || id.DisplayName != "Alice Admin" || id.PersonRef != "E-alice" {
		t.Fatalf("profil: %+v", id)
	}
	hasGroup := false
	for _, g := range id.Groups {
		if g == "qs-admins" {
			hasGroup = true
		}
	}
	if !hasGroup {
		t.Fatalf("memberOf'tan CN çıkarılmalı: %v", id.Groups)
	}
	// A user without memberOf: group search (member={user_dn}).
	id, err = cfg.Authenticate("erin", "Erin#Pass-2026")
	if err != nil {
		t.Fatalf("erin: %v", err)
	}
	if role, _ := cfg.ResolveRole(id.Groups, DefaultSoDPolicy()); role != RoleDBA {
		t.Fatalf("grup aramasıyla rol çözülmeli: %v %v", role, id.Groups)
	}

	// Wrong password, non-existent user, ambiguous user.
	for _, c := range []struct{ user, pw string }{{"alice", "wrong"}, {"nobody", "x"}, {"twin", "Twin#Pass-2026"}} {
		if _, err := cfg.Authenticate(c.user, c.pw); !errors.Is(err, ErrLDAPInvalid) {
			t.Errorf("%q/%q: ErrLDAPInvalid beklenir: %v", c.user, c.pw, err)
		}
	}
	// An empty password/user is never sent to the server (the anonymous bind trap): neither a bind nor a search is made.
	binds, searches := len(srv.Binds()), len(srv.Searches())
	for _, c := range []struct{ user, pw string }{{"alice", ""}, {"", "x"}, {"   ", "x"}} {
		if _, err := cfg.Authenticate(c.user, c.pw); !errors.Is(err, ErrLDAPInvalid) {
			t.Errorf("%q/%q: ErrLDAPInvalid beklenir: %v", c.user, c.pw, err)
		}
	}
	if len(srv.Binds()) != binds || len(srv.Searches()) != searches {
		t.Fatal("boş kimlik bilgisiyle dizine istek gitmemeli")
	}
	// LDAP injection: special characters are escaped in the filter, no side effect.
	if _, err := cfg.Authenticate("*)(uid=*", "x"); !errors.Is(err, ErrLDAPInvalid) {
		t.Fatalf("enjeksiyon girişimi reddedilmeli: %v", err)
	}
	joined := strings.Join(srv.Searches(), "\n")
	if !strings.Contains(joined, `\2a\29\28uid=\2a`) && !strings.Contains(joined, `\2a\29\28uid\3d\2a`) {
		t.Fatalf("kullanıcı girdisi süzgeçte kaçırılmalı:\n%s", joined)
	}
}

func TestLDAPRoleMappingConflictPicksLeastPrivilege(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false)
	cfg := ldapConfig(srv.Addr())
	out := cfg.TestLogin("carol", "Carol#Pass-2026", DefaultSoDPolicy())
	if !out.OK || out.ResolvedRole != string(RoleAccessManager) || !out.Conflict || len(out.MatchedRoles) != 2 {
		t.Fatalf("admin+access_manager çakışması: %+v", out)
	}
	out = cfg.TestLogin("dave", "Dave#Pass-2026", DefaultSoDPolicy())
	if out.OK || out.Identity == nil || !strings.Contains(out.Error, "rol ile eşleşmedi") {
		t.Fatalf("eşleşmeyen kullanıcı reddedilmeli: %+v", out)
	}
	cfg.DefaultRole = string(RoleAuditor)
	out = cfg.TestLogin("dave", "Dave#Pass-2026", DefaultSoDPolicy())
	if !out.OK || out.ResolvedRole != string(RoleAuditor) {
		t.Fatalf("varsayılan rol: %+v", out)
	}
	if bad := cfg.TestLogin("alice", "nope", DefaultSoDPolicy()); bad.OK || bad.Error == "" {
		t.Fatalf("yanlış parola: %+v", bad)
	}
}

func TestLDAPConfigValidation(t *testing.T) {
	good := ldapConfig("127.0.0.1:389")
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	mut := map[string]func(*LDAPConfig){
		"url yok":               func(c *LDAPConfig) { c.URL = "" },
		"geçersiz şema":         func(c *LDAPConfig) { c.URL = "http://x" },
		"düz metin onaysız":     func(c *LDAPConfig) { c.AllowCleartext = false },
		"base dn yok":           func(c *LDAPConfig) { c.BaseDN = "" },
		"yer tutucu yok":        func(c *LDAPConfig) { c.UserFilter = "(uid=x)" },
		"geçersiz CA":           func(c *LDAPConfig) { c.CACertPEM = "bozuk" },
		"boş grup":              func(c *LDAPConfig) { c.GroupMappings = []GroupMapping{{Role: RoleAdmin}} },
		"geçersiz rol":          func(c *LDAPConfig) { c.GroupMappings = []GroupMapping{{DirectoryGroup: "g", Role: "root"}} },
		"yükselen varsayılan":   func(c *LDAPConfig) { c.DefaultRole = "admin" },
		"yükselen varsayılan 2": func(c *LDAPConfig) { c.DefaultRole = "access_manager" },
	}
	for name, f := range mut {
		c := ldapConfig("127.0.0.1:389")
		f(&c)
		if c.Validate() == nil {
			t.Errorf("%s: reddedilmeli", name)
		}
	}
	// With StartTLS or ldaps no cleartext confirmation is needed.
	c := ldapConfig("127.0.0.1:389")
	c.AllowCleartext, c.StartTLS = false, true
	if err := c.Validate(); err != nil {
		t.Fatalf("StartTLS: %v", err)
	}
	c.StartTLS, c.URL = false, "ldaps://ldap.example.org:636"
	if err := c.Validate(); err != nil {
		t.Fatalf("ldaps: %v", err)
	}
}

func TestLDAPTLSModes(t *testing.T) {
	cert, caPEM := selfSigned(t)
	tlsCfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}

	// ldaps:// (implicit TLS) + custom CA.
	srv := ldaptest.Start(t, people(), tlsCfg, true)
	cfg := ldapConfig(srv.Addr())
	cfg.URL, cfg.AllowCleartext, cfg.CACertPEM = "ldaps://"+srv.Addr(), false, caPEM
	if res := cfg.Test(); !res.OK || len(res.Warnings) != 0 {
		t.Fatalf("ldaps testi: %+v", res)
	}
	if _, err := cfg.Authenticate("alice", "Alice#Pass-2026"); err != nil {
		t.Fatalf("ldaps giriş: %v", err)
	}
	// If no CA is given the certificate cannot be verified -> the directory is unusable (an insecure certificate is not trusted silently).
	noCA := cfg
	noCA.CACertPEM = ""
	if _, err := noCA.Authenticate("alice", "Alice#Pass-2026"); !errors.Is(err, ErrLDAPUnavailable) {
		t.Fatalf("güvenilmeyen sertifika reddedilmeli: %v", err)
	}
	// If verification is explicitly turned off it works and gives a warning.
	skip := noCA
	skip.InsecureSkipVerify = true
	res := skip.Test()
	if !res.OK || len(res.Warnings) == 0 {
		t.Fatalf("insecure_skip_verify uyarısı: %+v", res)
	}

	// StartTLS.
	st := ldaptest.Start(t, people(), tlsCfg, false)
	c2 := ldapConfig(st.Addr())
	c2.AllowCleartext, c2.StartTLS, c2.CACertPEM = false, true, caPEM
	if _, err := c2.Authenticate("bob", "Bob#Pass-2026"); err != nil {
		t.Fatalf("StartTLS giriş: %v", err)
	}
}

func TestLDAPUnreachable(t *testing.T) {
	cfg := ldapConfig("127.0.0.1:1")
	cfg.TimeoutSeconds = 2
	if res := cfg.Test(); res.OK || len(res.Steps) < 2 || res.Steps[len(res.Steps)-1].Name != "connect" || res.Steps[len(res.Steps)-1].OK {
		t.Fatalf("bağlantı hatası adımı: %+v", res)
	}
	if _, err := cfg.Authenticate("alice", "x"); !errors.Is(err, ErrLDAPUnavailable) {
		t.Fatalf("erişilemeyen dizin: %v", err)
	}
	bad := ldapConfig("127.0.0.1:1")
	srv := ldaptest.Start(t, people(), nil, false)
	bad.URL, bad.BindPassword = "ldap://"+srv.Addr(), "yanlış-servis-parolası"
	if res := bad.Test(); res.OK || res.Steps[len(res.Steps)-1].Name != "service_bind" {
		t.Fatalf("servis hesabı hatası: %+v", res)
	}
}

func newLDAPStore(t *testing.T, srv *ldaptest.Server) *SessionStore {
	t.Helper()
	s := newPolicyStore(t, nil)
	cfg := ldapConfig(srv.Addr())
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if got := s.LDAPConfig(); got.BindPassword != "" || got.BindPasswordEnc == "" || strings.Contains(got.BindPasswordEnc, "svc-secret") {
		t.Fatalf("servis parolası şifreli saklanmalı: %+v", got)
	}
	return s
}

func TestStoreLDAPLoginProvisionsSyncsAndFallsBack(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false)
	s := newLDAPStore(t, srv)

	// JIT: the account is created at first login; the role comes from groups, the identity from the directory.
	sess, err := s.AuthenticateMeta("alice", "Alice#Pass-2026", LoginMeta{IP: "10.2.2.2"})
	if err != nil || sess.Role != RoleAdmin || sess.AuthMethod != "ldap" {
		t.Fatalf("alice: %+v %v", sess, err)
	}
	u, ok := s.GetUser("alice")
	if !ok || u.AuthSource != "ldap" || u.PasswordHash != "!ldap" || u.PersonRef != "E-alice" || u.Email != "alice@example.org" || u.CreatedBy != "ldap-jit" {
		t.Fatalf("JIT hesap: %+v", u)
	}
	// A directory account has no local password: with the special marker local verification never succeeds.
	if err := s.ChangeOwnPassword(u.ID, sess.Token, "x", "Yeni-Parola-9!xZ"); err == nil {
		t.Fatal("dizin hesabı yerelde parola değiştirememeli")
	}
	if _, err := s.ResetPassword(u.ID, ""); err == nil {
		t.Fatal("dizin hesabının parolası yerelde sıfırlanamamalı")
	}

	// Role sync: alice is moved to the auditor group in the directory -> the role drops at the next login.
	dir := people()
	for i := range dir {
		if strings.HasPrefix(dir[i].DN, "uid=alice") {
			dir[i].Attrs["memberOf"] = []string{"cn=qs-auditors,ou=groups," + baseDN}
		}
	}
	srv.SetEntries(dir)
	sess, err = s.Authenticate("alice", "Alice#Pass-2026")
	if err != nil || sess.Role != RoleAuditor {
		t.Fatalf("rol dizinden eşitlenmeli: %+v %v", sess, err)
	}

	// Permission mapping.
	if _, err := s.Authenticate("erin", "Erin#Pass-2026"); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.GetUser("erin"); e.Role != RoleDBA || len(e.Permissions) != 1 || e.Permissions[0] != "reports:export" {
		t.Fatalf("DBA izinleri: %+v", e)
	}

	// SoD conflict: the least privileged role is chosen.
	if cs, err := s.Authenticate("carol", "Carol#Pass-2026"); err != nil || cs.Role != RoleAccessManager {
		t.Fatalf("carol: %+v %v", cs, err)
	}

	// An unmatched directory user: the login is rejected, no account is created.
	if _, err := s.Authenticate("dave", "Dave#Pass-2026"); !errors.Is(err, ErrNoDirectoryRole) {
		t.Fatalf("dave: %v", err)
	}
	if _, ok := s.GetUser("dave"); ok {
		t.Fatal("rolsüz dizin kullanıcısı için hesap oluşmamalı")
	}
	// Wrong password.
	if _, err := s.Authenticate("bob", "yanlış"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("bob yanlış parola: %v", err)
	}
	// The local backup (break-glass) account can log in even while the directory is down; a directory account cannot.
	srv.Down = true
	if _, err := s.Authenticate("admin", "SecretAdminPass123!"); err != nil {
		t.Fatalf("yerel admin dizin kapalıyken girebilmeli: %v", err)
	}
	if _, err := s.Authenticate("alice", "Alice#Pass-2026"); !errors.Is(err, ErrDirectoryUnavailable) {
		t.Fatalf("dizin kapalıyken dizin hesabı: %v", err)
	}
	// Attempts made while the directory is down do not lock the account (not the user's fault).
	for i := 0; i < 15; i++ {
		_, _ = s.Authenticate("alice", "Alice#Pass-2026")
	}
	srv.Down = false
	if _, err := s.Authenticate("alice", "Alice#Pass-2026"); err != nil {
		t.Fatalf("dizin dönünce giriş: %v", err)
	}
	// A disabled directory account cannot log in even with the correct password.
	d := true
	_, _, _ = s.UpdateUser(u.ID, UserUpdate{Disabled: &d})
	if _, err := s.Authenticate("alice", "Alice#Pass-2026"); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("devre dışı dizin hesabı: %v", err)
	}
	// When LDAP is turned off directory accounts cannot log in, local accounts are not affected.
	cfg := s.LDAPConfig()
	cfg.Enabled = false
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate("bob", "Bob#Pass-2026"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("LDAP kapalıyken: %v", err)
	}
	if _, err := s.Authenticate("admin", "SecretAdminPass123!"); err != nil {
		t.Fatal(err)
	}
}

func TestStoreLDAPAutoProvisionOffRejectsUnknown(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false)
	s := newLDAPStore(t, srv)
	cfg := s.LDAPConfig()
	cfg.AutoProvision = false
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate("bob", "Bob#Pass-2026"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("otomatik hesap açma kapalıyken tanımsız dizin kullanıcısı: %v", err)
	}
}

func TestSaveLDAPConfigKeepsExistingBindPassword(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false)
	s := newLDAPStore(t, srv)
	cfg := s.LDAPConfig()
	enc := cfg.BindPasswordEnc
	cfg.BindPassword = "" // the UI sends the password empty: the existing one must be kept
	cfg.BaseDN = baseDN
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if got := s.LDAPConfig(); got.BindPasswordEnc != enc {
		t.Fatal("boş parola mevcut parolayı silmemeli")
	}
	if _, err := s.Authenticate("bob", "Bob#Pass-2026"); err != nil {
		t.Fatalf("saklanan şifreli parola ile servis bağlanması: %v", err)
	}
}

// While LDAP is enabled only admin and access_manager log in with a local password; everyone else logs in with a directory account.
func TestLDAPEnabledRestrictsLocalSignInToBreakGlassRoles(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false)
	s := newPolicyStore(t, nil) // yerel: admin, operator_user (analyst), viewer_user (auditor)
	const pw = "Tr0ub4dor&3-Kv7x"
	for _, spec := range []NewUserSpec{
		{Username: "accessmgr", Role: RoleAccessManager, Password: pw, CreatedBy: "test"},
		{Username: "dba.local", Role: RoleDBA, Password: pw, CreatedBy: "test"},
	} {
		if _, _, err := s.CreateManagedUser(spec); err != nil {
			t.Fatal(err)
		}
	}
	// While LDAP is off everyone logs in locally.
	analystSess, err := s.Authenticate("operator_user", "OpPass123!")
	if err != nil {
		t.Fatalf("LDAP kapalıyken yerel analyst girmeli: %v", err)
	}
	if _, err := s.Authenticate("dba.local", pw); err != nil {
		t.Fatal(err)
	}
	if s.LDAPEnforced() {
		t.Fatal("LDAP yapılandırılmadan kısıt geçerli olmamalı")
	}
	if got := s.LocalAccountsBlockedByLDAP(); len(got) != 3 || got[0] != "dba.local" || got[1] != "operator_user" || got[2] != "viewer_user" {
		t.Fatalf("etkinleştirilirse girişi kapanacak hesaplar: %v", got)
	}
	if n := s.CountBreakGlass(); n != 2 { // admin + accessmgr
		t.Fatalf("acil durum hesabı sayısı: %d", n)
	}

	// Enable LDAP: the open sessions of the accounts that are closed are ended too.
	if err := s.SaveLDAPConfig(ldapConfig(srv.Addr())); err != nil {
		t.Fatal(err)
	}
	if !s.LDAPEnforced() {
		t.Fatal("LDAP etkin ve geçerliyken kısıt geçerli olmalı")
	}
	if _, ok := s.ValidateToken(analystSess.Token); ok {
		t.Fatal("yerel girişi kapanan hesabın açık oturumu sonlandırılmalı")
	}

	// Local analyst/dba/auditor: even the correct password is rejected (ErrLocalLoginDisabled); a wrong password gives the generic error
	// (the fact that the account exists/is local does not leak to someone who does not know the password) and is counted as a failed attempt.
	for _, c := range []struct{ user, pass string }{{"operator_user", "OpPass123!"}, {"viewer_user", "ViewerPass123!"}, {"dba.local", pw}} {
		if _, err := s.Authenticate(c.user, c.pass); !errors.Is(err, ErrLocalLoginDisabled) {
			t.Fatalf("%s: LDAP etkinken yerel giriş reddedilmeli: %v", c.user, err)
		}
	}
	if _, err := s.Authenticate("operator_user", "yanlış-parola"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("yanlış parola genel hata vermeli: %v", err)
	}
	if u, _ := s.GetUser("operator_user"); u.FailedAttempts != 1 {
		t.Fatalf("yanlış parola başarısız deneme sayılmalı, doğru parola sayılmamalı: %d", u.FailedAttempts)
	}
	// Emergency accounts log in locally even while the directory is off.
	srv.Down = true
	for _, c := range []struct{ user, pass string }{{"admin", "SecretAdminPass123!"}, {"accessmgr", pw}} {
		if _, err := s.Authenticate(c.user, c.pass); err != nil {
			t.Fatalf("%s: yerel acil durum hesabı LDAP etkinken girebilmeli: %v", c.user, err)
		}
	}
	srv.Down = false

	// A directory account logs in (JIT); the restriction on creating local accounts/changing roles.
	if sess, err := s.Authenticate("bob", "Bob#Pass-2026"); err != nil || sess.Role != RoleAuditor || sess.AuthMethod != "ldap" {
		t.Fatalf("dizin hesabı: %+v %v", sess, err)
	}
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "yeni.analyst", Role: RoleAnalyst, Password: pw, CreatedBy: "test"}); !errors.Is(err, ErrLocalAccountBlockedByLDAP) {
		t.Fatalf("LDAP etkinken yerel analyst oluşturulamamalı: %v", err)
	}
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "accessmgr2", Role: RoleAccessManager, Password: pw, CreatedBy: "test"}); err != nil {
		t.Fatalf("LDAP etkinken yerel access_manager oluşturulabilmeli: %v", err)
	}
	mgr, _ := s.GetUser("accessmgr2")
	analyst := RoleAnalyst
	if _, _, err := s.UpdateUser(mgr.ID, UserUpdate{Role: &analyst}); !errors.Is(err, ErrLocalAccountBlockedByLDAP) {
		t.Fatalf("yerel acil durum hesabı LDAP etkinken analyst yapılamamalı: %v", err)
	}
	// A local record that collides with a directory user name does not shadow/elevate the directory login: the local record rule applies.
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "carol", Role: RoleAdmin, Password: pw, CreatedBy: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate("carol", "Carol#Pass-2026"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("yerel admin 'carol' dizin parolasıyla girmemeli: %v", err)
	}

	// When LDAP is turned off local accounts log in again.
	cfg := s.LDAPConfig()
	cfg.Enabled = false
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if s.LDAPEnforced() {
		t.Fatal("LDAP kapalıyken kısıt kalkmalı")
	}
	if _, err := s.Authenticate("operator_user", "OpPass123!"); err != nil {
		t.Fatalf("LDAP kapanınca yerel analyst yeniden girebilmeli: %v", err)
	}
}

// An invalid (failing validation) LDAP setting does not count as "enabled": the restriction does not come into force, nobody is left out.
func TestLDAPInvalidConfigDoesNotRestrictLocalSignIn(t *testing.T) {
	s := newPolicyStore(t, nil)
	if _, err := s.Authenticate("operator_user", "OpPass123!"); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultLDAPConfig()
	cfg.Enabled, cfg.URL, cfg.BaseDN = true, "ldap://ldap.invalid:389", "dc=x" // cleartext and no confirmation -> Validate gives an error
	if err := s.SaveSetting(settingLDAP, cfg); err != nil {                    // save bypassing validation (an old/broken record)
		t.Fatal(err)
	}
	if s.LDAPEnforced() {
		t.Fatal("geçersiz LDAP ayarı kısıt getirmemeli")
	}
	if _, err := s.Authenticate("operator_user", "OpPass123!"); err != nil {
		t.Fatalf("geçersiz LDAP ayarı yerel girişi kapatmamalı: %v", err)
	}
}
