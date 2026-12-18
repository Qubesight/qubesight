// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"syscall"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/secrets"
)

// LDAPConfig is the authentication settings of the corporate directory (Active Directory / OpenLDAP / FreeIPA).
// The service account password is stored encrypted with AES-GCM (BindPasswordEnc); it is never returned to the API.
type LDAPConfig struct {
	Enabled            bool           `json:"enabled"`
	URL                string         `json:"url"` // ldap://host:389 | ldaps://host:636
	StartTLS           bool           `json:"start_tls"`
	AllowCleartext     bool           `json:"allow_cleartext"` // explicit confirmation for LDAP without TLS (not recommended)
	InsecureSkipVerify bool           `json:"insecure_skip_verify"`
	CACertPEM          string         `json:"ca_cert_pem"`
	BindDN             string         `json:"bind_dn"`
	BindPassword       string         `json:"bind_password,omitempty"` // only at login
	BindPasswordEnc    string         `json:"bind_password_enc,omitempty"`
	BaseDN             string         `json:"base_dn"`
	UserFilter         string         `json:"user_filter"` // {username} yer tutucusu
	UsernameAttr       string         `json:"username_attr"`
	EmailAttr          string         `json:"email_attr"`
	DisplayNameAttr    string         `json:"display_name_attr"`
	PersonRefAttr      string         `json:"person_ref_attr"` // attribute that links the same person (employeeID etc.)
	GroupBaseDN        string         `json:"group_base_dn"`
	GroupFilter        string         `json:"group_filter"`   // {user_dn} {username}
	MemberOfAttr       string         `json:"member_of_attr"` // AD: memberOf
	GroupMappings      []GroupMapping `json:"group_mappings"`
	// UserMappings gives a directory user a role directly, without a group (user name = the UsernameAttr value). It comes before the group mapping and the default
	// role; it can be defined before the user logs in for the first time.
	UserMappings  []UserMapping `json:"user_mappings"`
	DefaultRole   string        `json:"default_role"` // if there is no match; empty = login is rejected
	AutoProvision bool          `json:"auto_provision"`
	// LocalFallback is no longer used: while LDAP is enabled the local login rule is fixed (only admin and access_manager log in with a local password,
	// see BreakGlassRole). The field is kept for saved old settings and API compatibility.
	LocalFallback  bool `json:"local_fallback"`
	TimeoutSeconds int  `json:"timeout_seconds"`
}

// DefaultLDAPConfig returns the safe defaults.
func DefaultLDAPConfig() LDAPConfig {
	return LDAPConfig{
		UserFilter:      "(&(objectClass=person)(|(uid={username})(sAMAccountName={username})(userPrincipalName={username})(mail={username})))",
		UsernameAttr:    "uid",
		EmailAttr:       "mail",
		DisplayNameAttr: "cn",
		PersonRefAttr:   "",
		GroupFilter:     "(|(member={user_dn})(uniqueMember={user_dn})(memberUid={username}))",
		MemberOfAttr:    "memberOf",
		AutoProvision:   true,
		LocalFallback:   true,
		TimeoutSeconds:  8,
	}
}

// Validate checks the settings before saving.
func (c LDAPConfig) Validate() error {
	if strings.TrimSpace(c.URL) == "" {
		return lerr("LDAP URL zorunlu (ldaps://host:636)", "the LDAP URL is required (ldaps://host:636)")
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "ldap" && u.Scheme != "ldaps") || u.Host == "" {
		return lerr("LDAP URL ldap:// ya da ldaps:// ile başlamalı", "the LDAP URL must start with ldap:// or ldaps://")
	}
	if u.Scheme == "ldap" && !c.StartTLS && !c.AllowCleartext {
		return lerr("düz metin LDAP parolaları ağda açık gönderir: ldaps:// ya da StartTLS kullanın (ya da allow_cleartext ile açıkça onaylayın)",
			"plain LDAP sends passwords in clear text on the network: use ldaps:// or StartTLS (or confirm explicitly with allow_cleartext)")
	}
	if strings.TrimSpace(c.BaseDN) == "" {
		return lerr("arama kökü (base DN) zorunlu", "the search base (base DN) is required")
	}
	if !strings.Contains(c.UserFilter, "{username}") {
		return lerr("kullanıcı filtresi {username} yer tutucusunu içermeli", "the user filter must contain the {username} placeholder")
	}
	if c.CACertPEM != "" {
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(c.CACertPEM)) {
			return lerr("CA sertifikası (PEM) çözümlenemedi", "the CA certificate (PEM) could not be parsed")
		}
	}
	for _, m := range c.GroupMappings {
		if strings.TrimSpace(m.DirectoryGroup) == "" {
			return lerr("grup eşlemesinde dizin grubu boş olamaz", "the directory group of a group mapping cannot be empty")
		}
		switch NormalizeRole(m.Role) {
		case RoleAdmin, RoleAnalyst, RoleDBA, RoleAuditor, RoleAccessManager:
		default:
			return lerrf("grup eşlemesinde geçersiz rol: %q", "invalid role in a group mapping: %q", m.Role)
		}
	}
	if err := validateUserMappings(c.UserMappings); err != nil {
		return err
	}
	if c.DefaultRole != "" {
		switch NormalizeRole(Role(c.DefaultRole)) {
		case RoleAnalyst, RoleDBA, RoleAuditor:
		default:
			return lerr("varsayılan rol analyst, dba ya da auditor olmalı (yetki yükselmesi olmaz)", "the default role must be analyst, dba or auditor (no privilege escalation)")
		}
	}
	return nil
}

// Cleartext says whether the connection is unencrypted (ldap:// and StartTLS off): user passwords go over the network in the clear.
func (c LDAPConfig) Cleartext() bool {
	return strings.TrimSpace(c.URL) != "" && strings.EqualFold(schemeOf(c.URL), "ldap") && !c.StartTLS
}

// Transport is the transport type: "ldaps" (implicit TLS), "starttls" (ldap:// + StartTLS), "cleartext" (unencrypted) or "" if there is no URL.
func (c LDAPConfig) Transport() string {
	switch {
	case strings.TrimSpace(c.URL) == "":
		return ""
	case schemeOf(c.URL) == "ldaps":
		return "ldaps"
	case c.StartTLS:
		return "starttls"
	}
	return "cleartext"
}

// schemeOf returns the URL scheme ("ldap", "ldaps"; empty if it cannot be parsed).
func schemeOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Scheme)
}

func (c LDAPConfig) timeout() time.Duration {
	if c.TimeoutSeconds <= 0 {
		return 8 * time.Second
	}
	return time.Duration(c.TimeoutSeconds) * time.Second
}

// bindPassword decrypts the encrypted-stored service account password.
func (c LDAPConfig) bindPassword() (string, error) {
	if c.BindPassword != "" {
		return c.BindPassword, nil
	}
	if c.BindPasswordEnc == "" {
		return "", nil
	}
	return secrets.Decrypt(c.BindPasswordEnc)
}

// LDAPIdentity is the user resolved from the directory.
type LDAPIdentity struct {
	DN          string   `json:"dn"`
	Username    string   `json:"username"`
	Email       string   `json:"email"`
	DisplayName string   `json:"display_name"`
	PersonRef   string   `json:"person_ref"`
	Groups      []string `json:"groups"`
}

var (
	// ErrLDAPInvalid: the user was not found or the password is wrong.
	ErrLDAPInvalid = errors.New("ldap: invalid credentials")
	// ErrLDAPNotFound / ErrLDAPAmbiguous: detailed forms of ErrLDAPInvalid in LookupPerson (errors.Is(err, ErrLDAPInvalid) is still true):
	// the account is not in the directory / it matched more than one entry.
	ErrLDAPNotFound  = fmt.Errorf("%w: no such user", ErrLDAPInvalid)
	ErrLDAPAmbiguous = fmt.Errorf("%w: more than one entry matched", ErrLDAPInvalid)
	// ErrLDAPUnavailable: the directory could not be reached / a configuration error.
	ErrLDAPUnavailable = errors.New("ldap: directory unavailable")
)

// ldapStartTLSOID is the OID of the StartTLS extended operation (RFC 4511 section 4.14).
const ldapStartTLSOID = "1.3.6.1.4.1.1466.20037"

// tlsConfig is the ONE TLS configuration used both by the connection test and by the real login: the server name is the name or IP in the URL
// (Go checks the certificate's IP SAN for an IP and the DNS SAN for a name), if a CA is given only that CA is trusted (otherwise the system roots).
// Verification is turned off only if the user explicitly chooses insecure_skip_verify (visible in the test as a warning, in the Assurance findings and in the audit record).
func (c LDAPConfig) tlsConfig(host string) (*tls.Config, error) {
	cfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: c.InsecureSkipVerify} //nolint:gosec // yalnız açık seçimle
	if strings.TrimSpace(c.CACertPEM) != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(c.CACertPEM)) {
			return nil, &ldapError{tr: "CA sertifikası (PEM) çözümlenemedi", en: "the CA certificate (PEM) could not be parsed", kind: ErrLDAPUnavailable}
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// ldapError is the bilingual text of a directory error; class checks such as errors.Is(err, ErrLDAPUnavailable) and the inner error (x509 etc.) are preserved.
type ldapError struct {
	tr, en string
	kind   error // ErrLDAPUnavailable | ErrLDAPInvalid
	cause  error
}

func (e *ldapError) Error() string   { return e.tr }
func (e *ldapError) Loc() LocText    { return LocText{TR: e.tr, EN: e.en} }
func (e *ldapError) Unwrap() []error { return []error{e.kind, e.cause} }

func unavailable(cause error, tr, en string, args ...any) error {
	return &ldapError{tr: fmt.Sprintf(tr, args...), en: fmt.Sprintf(en, args...), kind: ErrLDAPUnavailable, cause: cause}
}

// tlsFailure turns a TLS handshake error into a clear message the administrator can fix (wrong/missing CA, name mismatch, expired
// certificate, a port that does not speak TLS). The connection is closed in every case; it does not fall back to cleartext.
func tlsFailure(mode, host string, err error) error {
	// On macOS the system verifier (when no CA is given) returns an untyped "certificate is not trusted" error: it means the same.
	if e, ok := asErr[x509.UnknownAuthorityError](err); ok || strings.Contains(err.Error(), "certificate is not trusted") {
		issuer := ""
		if e.Cert != nil {
			issuer = e.Cert.Issuer.String()
		} else if v, ok := asErr[*tls.CertificateVerificationError](err); ok && len(v.UnverifiedCertificates) > 0 {
			issuer = v.UnverifiedCertificates[0].Issuer.String()
		}
		return unavailable(err, "%s: sunucu sertifikası güvenilen bir CA tarafından imzalanmamış (sertifikayı veren: %q). Dizin sunucusunun sertifikasını imzalayan CA'nın PEM'ini \"CA sertifikası (PEM)\" alanına yapıştırın; boşsa yalnız sistem kök sertifikalarına güvenilir. (%v)",
			"%s: the server certificate is not signed by a trusted CA (issuer: %q). Paste the PEM of the CA that signed the directory server certificate into the \"CA certificate (PEM)\" field; when it is empty only the system roots are trusted. (%v)",
			mode, issuer, err)
	}
	if e, ok := asErr[x509.HostnameError](err); ok {
		return unavailable(err, "%s: sertifika bu adres için verilmemiş: URL'deki %q sertifikanın adlarıyla (SAN: %s) eşleşmiyor. URL'ye sertifikadaki bir adı yazın ya da dizin sunucusuna bu ad/IP için SAN içeren bir sertifika verin. (%v)",
			"%s: the certificate was not issued for this address: %q in the URL does not match the certificate names (SAN: %s). Use a name from the certificate in the URL, or give the directory server a certificate with a SAN for this name/IP. (%v)",
			mode, host, certNames(e.Certificate), err)
	}
	if e, ok := asErr[x509.CertificateInvalidError](err); ok {
		if e.Reason == x509.Expired && e.Cert != nil {
			return unavailable(err, "%s: sunucu sertifikasının süresi dolmuş ya da henüz geçerli değil (geçerlilik %s – %s). (%v)",
				"%s: the server certificate has expired or is not yet valid (validity %s – %s). (%v)",
				mode, e.Cert.NotBefore.UTC().Format(time.RFC3339), e.Cert.NotAfter.UTC().Format(time.RFC3339), err)
		}
		if e.Reason == x509.NotAuthorizedToSign {
			return unavailable(err, "%s: sertifika zinciri doğrulanamadı: zincirdeki bir sertifika CA olarak işaretli değil (basicConstraints CA:TRUE yok) ya da \"CA sertifikası (PEM)\" alanındaki CA bu sunucu sertifikasını imzalayan CA değil. Doğru CA'yı ekleyin; CA'yı kendiniz ürettiyseniz v3 uzantılarıyla (CA:TRUE, keyCertSign) üretin. (%v)",
				"%s: the certificate chain could not be verified: a certificate in the chain is not marked as a CA (no basicConstraints CA:TRUE), or the CA in the \"CA certificate (PEM)\" field is not the CA that signed this server certificate. Add the right CA; if you created the CA yourself, create it with v3 extensions (CA:TRUE, keyCertSign). (%v)",
				mode, err)
		}
		return unavailable(err, "%s: sunucu sertifikası geçersiz (%v)", "%s: the server certificate is invalid (%v)", mode, err)
	}
	if _, ok := asErr[tls.RecordHeaderError](err); ok {
		return unavailable(err, "%s: sunucu bu portta TLS konuşmuyor. ldaps:// için genellikle 636 portu kullanılır; 389 portunda ldap:// + StartTLS seçin. (%v)",
			"%s: the server does not speak TLS on this port. ldaps:// normally uses port 636; on port 389 use ldap:// + StartTLS. (%v)", mode, err)
	}
	// A plain LDAP port mostly answers a TLS ClientHello by closing the connection (EOF / connection reset).
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return unavailable(err, "%s: sunucu TLS el sıkışmasını kapattı; bu port TLS konuşmuyor olabilir (ldaps:// için genellikle 636 portu kullanılır; 389 portunda ldap:// + StartTLS seçin) ya da sunucuda TLS yapılandırılmamış. (%v)",
			"%s: the server closed the TLS handshake; this port may not speak TLS (ldaps:// normally uses port 636; on port 389 use ldap:// + StartTLS), or TLS is not configured on the server. (%v)", mode, err)
	}
	return unavailable(err, "%s: TLS el sıkışması başarısız: %v", "%s: TLS handshake failed: %v", mode, err)
}

// asErr looks for type T in the error chain. crypto/x509 and crypto/tls return these errors (HostnameError, UnknownAuthorityError,
// CertificateInvalidError, RecordHeaderError) as values.
func asErr[T error](err error) (T, bool) {
	var v T
	ok := errors.As(err, &v)
	return v, ok
}

func certNames(cert *x509.Certificate) string {
	if cert == nil {
		return "-"
	}
	var out []string
	out = append(out, cert.DNSNames...)
	for _, ip := range cert.IPAddresses {
		out = append(out, "IP "+ip.String())
	}
	if len(out) == 0 {
		return "yok/none (CN=" + cert.Subject.CommonName + ")"
	}
	return strings.Join(out, ", ")
}

// startTLS sends the StartTLS extended operation over a plain connection and waits for its response. If the server does not support or rejects it
// it returns an error; the caller CLOSES the connection (it never falls back to cleartext). The operation is done here and not left to go-ldap: so that the handshake
// is bound to the timeout and the x509 error is preserved with its type (for a clear error message).
func startTLS(conn net.Conn) error {
	req := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "LDAP Request")
	req.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, int64(1), "MessageID"))
	ext := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationExtendedRequest, nil, "Start TLS")
	ext.AppendChild(ber.NewString(ber.ClassContext, ber.TypePrimitive, 0, ldapStartTLSOID, "TLS Extended Command"))
	req.AppendChild(ext)
	if _, err := conn.Write(req.Bytes()); err != nil {
		return err
	}
	resp, err := ber.ReadPacket(conn)
	if err != nil {
		return err
	}
	if len(resp.Children) < 2 {
		return lerr("geçersiz StartTLS yanıtı", "invalid StartTLS response")
	}
	if id, _ := resp.Children[0].Value.(int64); id != 1 || resp.Children[1].Tag != ldap.ApplicationExtendedResponse {
		// E.g. a "Notice of Disconnection" with message id 0: the server did not accept the operation.
		if lerr := ldap.GetLDAPError(resp); lerr != nil {
			return lerr
		}
		return lerr("beklenmeyen StartTLS yanıtı", "unexpected StartTLS response")
	}
	return ldap.GetLDAPError(resp)
}

// dial connects to the directory. ldaps:// uses implicit TLS, ldap:// + StartTLS uses explicit TLS; in both the certificate is verified with the same tlsConfig.
// The TCP connection, the TLS handshake and the StartTLS response are bound to a timeout (a server that does not answer does not leave the login hanging).
func (c LDAPConfig) dial() (*ldap.Conn, error) {
	u, err := url.Parse(c.URL)
	if err != nil || u.Hostname() == "" {
		return nil, unavailable(err, "LDAP URL çözümlenemedi: %q", "the LDAP URL could not be parsed: %q", c.URL)
	}
	scheme, host, port := strings.ToLower(u.Scheme), u.Hostname(), u.Port()
	if port == "" {
		port = map[string]string{"ldaps": "636"}[scheme]
		if port == "" {
			port = "389"
		}
	}
	tlsCfg, err := c.tlsConfig(host)
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(host, port)
	raw, err := (&net.Dialer{Timeout: c.timeout()}).Dial("tcp", addr)
	if err != nil {
		return nil, unavailable(err, "%s adresine bağlanılamadı: %v", "could not connect to %s: %v", addr, err)
	}
	_ = raw.SetDeadline(time.Now().Add(c.timeout()))
	var nc net.Conn = raw
	isTLS := false
	switch {
	case scheme == "ldaps":
		tc := tls.Client(raw, tlsCfg)
		if err := tc.Handshake(); err != nil {
			raw.Close()
			return nil, tlsFailure("LDAPS", host, err)
		}
		nc, isTLS = tc, true
	case c.StartTLS:
		if err := startTLS(raw); err != nil {
			raw.Close()
			return nil, unavailable(err, "StartTLS: dizin sunucusu StartTLS'i desteklemiyor ya da reddetti (%v). Bağlantı kapatıldı, düz metne DÜŞÜLMEDİ: dizinde StartTLS'i açın ya da ldaps:// kullanın.",
				"StartTLS: the directory server does not support or refused StartTLS (%v). The connection was closed and did NOT fall back to cleartext: enable StartTLS on the directory or use ldaps://.", err)
		}
		tc := tls.Client(raw, tlsCfg)
		if err := tc.Handshake(); err != nil {
			raw.Close()
			return nil, tlsFailure("StartTLS", host, err)
		}
		nc, isTLS = tc, true
	}
	_ = raw.SetDeadline(time.Time{})
	conn := ldap.NewConn(nc, isTLS)
	conn.Start()
	conn.SetTimeout(c.timeout())
	return conn, nil
}

// tlsSummary is a short summary of the established TLS connection (shown in the connection test): the version, the name of the server certificate, its issuer and its expiry.
func tlsSummary(conn *ldap.Conn) (tr, en string, expiresIn time.Duration, ok bool) {
	st, isTLS := conn.TLSConnectionState()
	if !isTLS || len(st.PeerCertificates) == 0 {
		return "", "", 0, false
	}
	leaf := st.PeerCertificates[0]
	ver := map[uint16]string{tls.VersionTLS12: "TLS 1.2", tls.VersionTLS13: "TLS 1.3"}[st.Version]
	if ver == "" {
		ver = fmt.Sprintf("TLS 0x%04x", st.Version)
	}
	tr = fmt.Sprintf("%s; sertifika: %s (SAN: %s), veren: %s, geçerlilik sonu: %s", ver, leaf.Subject.String(), certNames(leaf), leaf.Issuer.String(), humantime.Date(leaf.NotAfter.UTC(), "tr"))
	en = fmt.Sprintf("%s; certificate: %s (SAN: %s), issuer: %s, valid until: %s", ver, leaf.Subject.String(), certNames(leaf), leaf.Issuer.String(), humantime.Date(leaf.NotAfter.UTC(), "en"))
	return tr, en, time.Until(leaf.NotAfter), true
}

func (c LDAPConfig) serviceBind(conn *ldap.Conn) error {
	if c.BindDN == "" {
		return nil // anonim arama
	}
	pw, err := c.bindPassword()
	if err != nil {
		return unavailable(err, "servis hesabı parolası çözülemedi", "the service account password could not be decrypted")
	}
	if err := conn.Bind(c.BindDN, pw); err != nil {
		return unavailable(err, "servis hesabı bağlanamadı: %v", "the service account could not bind: %v", err)
	}
	return nil
}

func (c LDAPConfig) userAttrs() []string {
	attrs := []string{"dn", "cn"}
	for _, a := range []string{c.UsernameAttr, c.EmailAttr, c.DisplayNameAttr, c.PersonRefAttr, c.MemberOfAttr} {
		if a != "" {
			attrs = append(attrs, a)
		}
	}
	return attrs
}

func (c LDAPConfig) findUser(conn *ldap.Conn, username string) (*ldap.Entry, error) {
	filter := strings.ReplaceAll(c.UserFilter, "{username}", ldap.EscapeFilter(username))
	res, err := conn.Search(ldap.NewSearchRequest(c.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, int(c.timeout().Seconds()), false, filter, c.userAttrs(), nil))
	if err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
			return nil, ErrLDAPInvalid // more than one match: ambiguous user
		}
		return nil, unavailable(err, "kullanıcı araması: %v", "user search: %v", err)
	}
	if len(res.Entries) != 1 {
		return nil, ErrLDAPInvalid // none or ambiguous (more than one match)
	}
	return res.Entries[0], nil
}

func (c LDAPConfig) identity(conn *ldap.Conn, e *ldap.Entry, username string) *LDAPIdentity {
	id := &LDAPIdentity{DN: e.DN, Username: username}
	if c.UsernameAttr != "" {
		if v := e.GetAttributeValue(c.UsernameAttr); v != "" {
			id.Username = v
		}
	}
	if c.EmailAttr != "" {
		id.Email = e.GetAttributeValue(c.EmailAttr)
	}
	if c.DisplayNameAttr != "" {
		id.DisplayName = e.GetAttributeValue(c.DisplayNameAttr)
	}
	if c.PersonRefAttr != "" {
		id.PersonRef = e.GetAttributeValue(c.PersonRefAttr)
	}
	groups := map[string]struct{}{}
	add := func(g string) {
		if g = strings.TrimSpace(g); g != "" {
			groups[g] = struct{}{}
		}
	}
	if c.MemberOfAttr != "" {
		for _, g := range e.GetAttributeValues(c.MemberOfAttr) {
			add(g)
			add(cnOf(g))
		}
	}
	if c.GroupFilter != "" {
		base := c.GroupBaseDN
		if base == "" {
			base = c.BaseDN
		}
		f := strings.NewReplacer("{user_dn}", ldap.EscapeFilter(e.DN), "{username}", ldap.EscapeFilter(username)).Replace(c.GroupFilter)
		if res, err := conn.Search(ldap.NewSearchRequest(base, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 500, int(c.timeout().Seconds()), false, f, []string{"cn"}, nil)); err == nil {
			for _, ge := range res.Entries {
				add(ge.DN)
				add(ge.GetAttributeValue("cn"))
			}
		}
	}
	for g := range groups {
		id.Groups = append(id.Groups, g)
	}
	sortStrings(id.Groups)
	return id
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// cnOf extracts the CN value from a DN of the form "CN=Admins,OU=Groups,DC=x".
func cnOf(dn string) string {
	parts := strings.SplitN(dn, ",", 2)
	if len(parts) == 0 {
		return ""
	}
	kv := strings.SplitN(parts[0], "=", 2)
	if len(kv) == 2 && strings.EqualFold(strings.TrimSpace(kv[0]), "cn") {
		return strings.TrimSpace(kv[1])
	}
	return ""
}

// Authenticate searches for the user in the directory, verifies by binding with their own password and returns their groups.
func (c LDAPConfig) Authenticate(username, password string) (*LDAPIdentity, error) {
	username = strings.TrimSpace(username)
	// A simple bind with an empty password can count as an "anonymous bind" and succeed: it is strictly rejected.
	if username == "" || password == "" {
		return nil, ErrLDAPInvalid
	}
	conn, err := c.dial()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := c.serviceBind(conn); err != nil {
		return nil, err
	}
	entry, err := c.findUser(conn, username)
	if err != nil {
		return nil, err
	}
	if err := conn.Bind(entry.DN, password); err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
			return nil, ErrLDAPInvalid
		}
		return nil, fmt.Errorf("%w: %v", ErrLDAPUnavailable, err)
	}
	// Go back to the service account for the group query (the user's rights may not be enough to read the directory).
	if c.BindDN != "" {
		if err := c.serviceBind(conn); err != nil {
			return nil, err
		}
	}
	return c.identity(conn, entry, username), nil
}

// MapRoles applies the groups to the configured mappings; it returns the matching mappings.
func (c LDAPConfig) MapRoles(groups []string) []GroupMapping {
	return matchGroupMappings(c.GroupMappings, groups)
}

// matchGroupMappings returns the mappings that match the user's groups (case-insensitive; if the mapping is written as "CN=Name,OU=..."
// the bare "Name" in the user also matches). LDAP and SSO use the same rule.
func matchGroupMappings(mappings []GroupMapping, groups []string) []GroupMapping {
	have := map[string]struct{}{}
	for _, g := range groups {
		have[strings.ToLower(strings.TrimSpace(g))] = struct{}{}
	}
	var out []GroupMapping
	for _, m := range mappings {
		key := strings.ToLower(strings.TrimSpace(m.DirectoryGroup))
		if _, ok := have[key]; ok {
			out = append(out, m)
			continue
		}
		if cn := strings.ToLower(cnOf(m.DirectoryGroup)); cn != "" {
			if _, ok := have[cn]; ok {
				out = append(out, m)
			}
		}
	}
	return out
}

// LDAPTestStep is a step of the connection test.
type LDAPTestStep struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	// DetailEN is the English of Detail (when the UI is in English mode); for a raw Go error both are the same.
	DetailEN string `json:"detail_en,omitempty"`
	TookMS   int64  `json:"took_ms"`
}

// LDAPTestResult is the result of the connection test.
type LDAPTestResult struct {
	OK       bool           `json:"ok"`
	Steps    []LDAPTestStep `json:"steps"`
	Warnings []string       `json:"warnings"`
	// WarningsEN are the English counterparts in the same order as Warnings (when the UI is in English mode).
	WarningsEN []string `json:"warnings_en,omitempty"`
}

// Test connects to the directory and tries binding with the service account and searching the root.
func (c LDAPConfig) Test() LDAPTestResult {
	res := LDAPTestResult{}
	// step: fn returns the Turkish detail and (if any) its English; if the error is bilingual (ldapError) both texts are carried.
	step := func(name string, fn func() (string, string, error)) bool {
		start := time.Now()
		detail, detailEN, err := fn()
		s := LDAPTestStep{Name: name, OK: err == nil, Detail: detail, DetailEN: detailEN, TookMS: time.Since(start).Milliseconds()}
		if err != nil {
			t := AsLocText(err)
			s.Detail, s.DetailEN = t.TR, t.EN
		}
		if s.DetailEN == s.Detail {
			s.DetailEN = ""
		}
		res.Steps = append(res.Steps, s)
		return err == nil
	}
	warn := func(tr, en string) {
		res.Warnings = append(res.Warnings, tr)
		res.WarningsEN = append(res.WarningsEN, en)
	}
	if err := c.Validate(); err != nil {
		t := AsLocText(err)
		res.Steps = append(res.Steps, LDAPTestStep{Name: "config", OK: false, Detail: t.TR, DetailEN: t.EN})
		return res
	}
	res.Steps = append(res.Steps, LDAPTestStep{Name: "config", OK: true, Detail: "ayarlar geçerli", DetailEN: "settings are valid"})
	if c.Cleartext() {
		warn("taşıma şifresiz: kullanıcı parolaları ağda açık gider. ldaps:// (636) ya da ldap:// + StartTLS kullanın ve dizin sunucusunun sertifikasını imzalayan CA'yı ekleyin",
			"unencrypted transport: user passwords travel in clear text on the network. Use ldaps:// (636) or ldap:// + StartTLS and add the CA that signed the directory server certificate")
	}
	if c.InsecureSkipVerify && !c.Cleartext() {
		warn("sunucu sertifikası doğrulanmıyor (insecure_skip_verify): ortadaki adam saldırısına açık; CA sertifikasını (PEM) ekleyip doğrulamayı açın",
			"the server certificate is not verified (insecure_skip_verify): open to man-in-the-middle attacks; add the CA certificate (PEM) and turn verification back on")
	}
	var conn *ldap.Conn
	if !step("connect", func() (string, string, error) {
		var err error
		conn, err = c.dial()
		if err != nil {
			return "", "", err
		}
		if tr, en, left, ok := tlsSummary(conn); ok {
			mode := map[string]string{"ldaps": "LDAPS", "starttls": "StartTLS"}[c.Transport()]
			if left < 30*24*time.Hour {
				warn(fmt.Sprintf("dizin sunucusu sertifikasının süresi %d gün içinde doluyor", int(left.Hours()/24)),
					fmt.Sprintf("the directory server certificate expires in %d days", int(left.Hours()/24)))
			}
			return "şifreli bağlantı kuruldu (" + mode + ", " + tr + ")", "encrypted connection established (" + mode + ", " + en + ")", nil
		}
		return "bağlantı kuruldu (şifresiz)", "connected (unencrypted)", nil
	}) {
		return res
	}
	defer conn.Close()
	if !step("service_bind", func() (string, string, error) {
		if err := c.serviceBind(conn); err != nil {
			return "", "", err
		}
		if c.BindDN == "" {
			return "anonim arama", "anonymous search", nil
		}
		return "servis hesabı bağlandı: " + c.BindDN, "service account bound: " + c.BindDN, nil
	}) {
		return res
	}
	ok := step("search_base", func() (string, string, error) {
		r, err := conn.Search(ldap.NewSearchRequest(c.BaseDN, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, int(c.timeout().Seconds()), false, "(objectClass=*)", []string{"dn"}, nil))
		if err != nil {
			return "", "", unavailable(err, "kök dizin aranamadı: %v", "the base DN could not be searched: %v", err)
		}
		return fmt.Sprintf("kök dizin erişilebilir (%d kayıt)", len(r.Entries)), fmt.Sprintf("base DN reachable (%d entries)", len(r.Entries)), nil
	})
	res.OK = ok
	return res
}

// LDAPLoginTest tests a user's login without opening a session and shows the group->role resolution.
type LDAPLoginTest struct {
	OK           bool          `json:"ok"`
	Error        string        `json:"error,omitempty"`
	ErrorEN      string        `json:"error_en,omitempty"`
	Identity     *LDAPIdentity `json:"identity,omitempty"`
	MatchedRoles []string      `json:"matched_roles"`
	ResolvedRole string        `json:"resolved_role,omitempty"`
	Conflict     bool          `json:"sod_conflict"`
	// UserMapped: the role came from a user-specific mapping (group mappings and the default role were not applied).
	UserMapped bool `json:"user_mapped"`
}

// TestLogin tests the full verification flow (it creates no session/account).
func (c LDAPConfig) TestLogin(username, password string, sod SoDPolicy) LDAPLoginTest {
	out := LDAPLoginTest{MatchedRoles: []string{}}
	if err := c.Validate(); err != nil {
		t := AsLocText(err)
		out.Error, out.ErrorEN = t.TR, t.EN
		return out
	}
	id, err := c.Authenticate(username, password)
	if err != nil {
		t := AsLocText(err)
		out.Error, out.ErrorEN = t.TR, t.EN
		if out.ErrorEN == out.Error {
			out.ErrorEN = ""
		}
		return out
	}
	out.Identity = id
	role, conflict := c.ResolveRoleFor(id.Username, id.Groups, sod)
	if m, ok := c.UserMappingFor(id.Username); ok {
		out.MatchedRoles = append(out.MatchedRoles, string(NormalizeRole(m.Role)))
		out.UserMapped = true
	}
	for _, m := range c.MapRoles(id.Groups) {
		out.MatchedRoles = append(out.MatchedRoles, string(NormalizeRole(m.Role)))
	}
	out.ResolvedRole, out.Conflict = string(role), conflict
	out.OK = role != ""
	if !out.OK {
		out.Error = "kullanıcı doğrulandı ancak kullanıcı eşlemesi yok ve hiçbir grup rol ile eşleşmedi (varsayılan rol tanımlı değil): giriş reddedilir"
		out.ErrorEN = "the user was authenticated but has no user mapping and no group matched a role (no default role): sign-in is refused"
	}
	return out
}

// ResolveRole resolves the role from group mappings. If conflicting roles (separation of duties) match, the least privileged role is chosen.
func (c LDAPConfig) ResolveRole(groups []string, sod SoDPolicy) (Role, bool) {
	return resolveDirectoryRole(c.GroupMappings, c.DefaultRole, groups, sod)
}

// resolveDirectoryRole resolves the role from directory/SSO group mappings: if nothing matches the default role (if empty, no role); if conflicting roles
// (separation of duties) match, the least privileged one is chosen. The second return value is whether there was a conflict.
func resolveDirectoryRole(mappings []GroupMapping, defaultRole string, groups []string, sod SoDPolicy) (Role, bool) {
	matched := matchGroupMappings(mappings, groups)
	if len(matched) == 0 {
		if defaultRole != "" {
			return NormalizeRole(Role(defaultRole)), false
		}
		return "", false
	}
	roles := make([]Role, len(matched))
	for i, m := range matched {
		roles[i] = m.Role
	}
	return sod.ResolveRoleConflict(roles)
}

// LDAPPerson is the person information of a directory user (for Account directory "Suggest from LDAP"; 2.0.119). An empty field means it is not in the directory.
type LDAPPerson struct {
	Username    string `json:"username"`
	Name        string `json:"name"`
	Mail        string `json:"mail"`
	Department  string `json:"department"`
	ManagerName string `json:"manager_name"`
	ManagerMail string `json:"manager_mail"`
}

// departmentAttrs: the attributes tried in order for the department (AD: department; OpenLDAP/FreeIPA: departmentNumber, ou).
var departmentAttrs = []string{"department", "departmentNumber", "ou"}

func (c LDAPConfig) personAttrs() []string {
	return append(append(c.userAttrs(), "manager"), departmentAttrs...)
}

// personFromEntry extracts the person fields from the found entry (the manager's DN is resolved separately; see LookupPerson).
func (c LDAPConfig) personFromEntry(e *ldap.Entry, username string) (p LDAPPerson, managerDN string) {
	p.Username = username
	if c.UsernameAttr != "" {
		if v := e.GetAttributeValue(c.UsernameAttr); v != "" {
			p.Username = v
		}
	}
	attr := c.DisplayNameAttr
	if attr == "" {
		attr = "cn"
	}
	p.Name = e.GetAttributeValue(attr)
	if p.Name == "" {
		p.Name = e.GetAttributeValue("cn")
	}
	mailAttr := c.EmailAttr
	if mailAttr == "" {
		mailAttr = "mail"
	}
	p.Mail = strings.TrimSpace(e.GetAttributeValue(mailAttr))
	for _, a := range departmentAttrs {
		if v := strings.TrimSpace(e.GetAttributeValue(a)); v != "" {
			p.Department = v
			break
		}
	}
	return p, strings.TrimSpace(e.GetAttributeValue("manager"))
}

// LookupPerson searches for the account name in the directory (with the service account, without the user's password) and returns the name, e-mail, department and the manager's name/e-mail.
// If not found or more than one match it returns ErrLDAPInvalid, if the directory cannot be reached ErrLDAPUnavailable (wrapped). It writes nothing.
func (c LDAPConfig) LookupPerson(username string) (*LDAPPerson, error) {
	username = strings.TrimSpace(username)
	if username == "" || len(username) > 255 {
		return nil, ErrLDAPInvalid
	}
	conn, err := c.dial()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := c.serviceBind(conn); err != nil {
		return nil, err
	}
	filter := strings.ReplaceAll(c.UserFilter, "{username}", ldap.EscapeFilter(username))
	res, err := conn.Search(ldap.NewSearchRequest(c.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, int(c.timeout().Seconds()), false, filter, c.personAttrs(), nil))
	if err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
			return nil, ErrLDAPAmbiguous
		}
		return nil, unavailable(err, "kullanıcı araması: %v", "user search: %v", err)
	}
	switch {
	case len(res.Entries) == 0:
		return nil, ErrLDAPNotFound
	case len(res.Entries) > 1:
		return nil, ErrLDAPAmbiguous
	}
	p, mgrDN := c.personFromEntry(res.Entries[0], username)
	if mgrDN != "" {
		// The manager entry is read directly by DN (base scope); if it cannot be read the manager fields stay empty, the suggestion is still returned.
		if mr, err := conn.Search(ldap.NewSearchRequest(mgrDN, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, int(c.timeout().Seconds()), false, "(objectClass=*)", c.personAttrs(), nil)); err == nil && len(mr.Entries) == 1 {
			mp, _ := c.personFromEntry(mr.Entries[0], "")
			p.ManagerName, p.ManagerMail = mp.Name, mp.Mail
		} else {
			p.ManagerName = cnOf(mgrDN)
		}
	}
	return &p, nil
}
