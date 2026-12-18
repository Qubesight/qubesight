// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/noisefp"
)

// Guardium activity ignore proposals (EE-13): the data model of the "shall we ignore the excessive activity that fills the disk?" question.
//
// The identity of an activity is a **tuple**: DB user + source (client) IP + source program (+ optional server IP and service name).
// In Guardium this is a member of a tuple group of the "Client IP/Src App./DB User/Server IP/Svc. Name" type; the ignored tuples are collected in a single group
// and a single Access rule ("... In Group" -> IGNORE ...) at the top of the policy ignores them.

// Ignore levels (Guardium rule action).
const (
	ignoreModeSTAPSession = "stap_session" // IGNORE S-TAP SESSION: the S-TAP never sends the rest of the session to the collector (biggest saving; S-TAP traffic only)
	ignoreModeSQLSession  = "sql_session"  // IGNORE SQL PER SESSION: the collector sees the session but does not record the SQL statements
)

type ignoreModeInfo struct {
	Mode          string
	Label         Loc
	DefaultAction string
	Suffix        string // used in group and rule names
}

var ignoreModes = []ignoreModeInfo{
	{ignoreModeSTAPSession, L("Oturum seviyesi: S-TAP oturumunu hiç gönderme", "Session level: S-TAP stops sending the session"), "IGNORE S-TAP SESSION", "S-TAP session"},
	{ignoreModeSQLSession, L("SQL seviyesi: oturum görünür, SQL'ler kaydedilmez", "SQL level: session stays visible, SQL is not logged"), "IGNORE SQL PER SESSION", "SQL per session"},
}

func ignoreModeOf(mode string) (ignoreModeInfo, bool) {
	for _, m := range ignoreModes {
		if m.Mode == mode {
			return m, true
		}
	}
	return ignoreModeInfo{}, false
}

// Proposal statuses.
const (
	ignoreStatusPending  = "pending"
	ignoreStatusApplying = "applying"
	ignoreStatusApplied  = "applied"
	ignoreStatusDeclined = "declined"
	ignoreStatusClosed   = "closed" // became invalid without a decision (activity returned to normal, the tuple was ignored some other way)
	ignoreStatusFailed   = "failed"
)

// Ignore entry statuses.
const (
	ignoreRuleApplying     = "applying" // being written to Guardium (the record is opened BEFORE the first write: a revertible trace remains even if there is a crash)
	ignoreRuleActive       = "active"
	ignoreRuleReverted     = "reverted"
	ignoreRuleExpired      = "expired"
	ignoreRuleRevertFailed = "revert_failed" // may still be present in Guardium; retried
	ignoreRuleFailed       = "failed"        // the write failed and Guardium was returned to its old state
)

// Action-link actions (one per token).
const (
	ignoreActionIgnore  = "ignore"
	ignoreActionDismiss = "dismiss"
)

// Decision channels (decided_via).
const (
	ignoreViaMail   = "mail"
	ignoreViaUI     = "ui"
	ignoreViaMobile = "mobile"
	ignoreViaSystem = "system"
)

// IgnoreTuple is the identity of an activity source. An empty ServerIP/ServiceName means wildcard (%) in Guardium.
type IgnoreTuple struct {
	DBUser        string `json:"db_user"`
	SourceProgram string `json:"source_program"`
	ClientIP      string `json:"client_ip"`
	ServerIP      string `json:"server_ip,omitempty"`
	ServiceName   string `json:"service_name,omitempty"`
	// Collector is for information only (not part of the identity): the collector the tuple's activity came from.
	Collector string `json:"collector,omitempty"`
}

// ignorePlaceholder: values Guardium writes in place of an empty value.
var ignorePlaceholders = map[string]bool{"": true, "n/a": true, "na": true, "null": true, "none": true, "?": true, "unknown": true}

func cleanTupleField(v string) string {
	v = strings.TrimSpace(v)
	if ignorePlaceholders[strings.ToLower(v)] {
		return ""
	}
	return v
}

// normalized cleans the fields (whitespace, placeholder).
func (t IgnoreTuple) normalized() IgnoreTuple {
	return IgnoreTuple{
		DBUser: cleanTupleField(t.DBUser), SourceProgram: cleanTupleField(t.SourceProgram), ClientIP: cleanTupleField(t.ClientIP),
		ServerIP: cleanTupleField(t.ServerIP), ServiceName: cleanTupleField(t.ServiceName), Collector: strings.TrimSpace(t.Collector),
	}
}

// key is the stable identity of the tuple (case-insensitive; Collector not included).
func (t IgnoreTuple) key() string {
	n := t.normalized()
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join([]string{n.DBUser, n.SourceProgram, n.ClientIP, n.ServerIP, n.ServiceName}, "\x1f"))))
	return hex.EncodeToString(sum[:])
}

// tupleMemberSeparator: the Guardium REST tuple member separates its 5 components with a plus (+) sign (real CM: "must have 5 components, each separated by a plus (+) sign").
const tupleMemberSeparator = "+"

// member is the Guardium tuple group member text. The field order is the order in the name of the group type: Client IP, Src App., DB User, Server IP, Svc. Name.
func (t IgnoreTuple) member(sep string) string {
	if sep == "" {
		sep = tupleMemberSeparator
	}
	n := t.normalized()
	wild := func(v string) string {
		if v == "" {
			return "%"
		}
		return v
	}
	return strings.Join([]string{wild(n.ClientIP), wild(n.SourceProgram), wild(n.DBUser), wild(n.ServerIP), wild(n.ServiceName)}, sep)
}

// cleanDisplay cleans a value coming from a DB client before it is put into mail/notification/audit text: control and invisible format characters are dropped, all kinds of whitespace collapse to a single
// space, and the length is limited to 128 characters. (Otherwise a malicious DB user name could insert lines into a plain-text mail and have a fake link/warning printed.)
func cleanDisplay(v string) string {
	if !utf8.ValidString(v) {
		v = strings.ToValidUTF8(v, "?")
	}
	var b strings.Builder
	lastSpace := false
	n := 0
	for _, r := range v {
		switch {
		case unicode.IsSpace(r):
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
				n++
			}
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.In(r, unicode.Zl, unicode.Zp):
			continue
		}
		lastSpace = false
		b.WriteRune(r)
		if n++; n >= 128 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// display is the short human-readable form (used in notification, mail and audit texts: values are cleaned with cleanDisplay).
func (t IgnoreTuple) display() string {
	n := t.normalized()
	s := cleanDisplay(n.DBUser)
	if n.ClientIP != "" {
		s += " @ " + cleanDisplay(n.ClientIP)
	}
	if n.SourceProgram != "" {
		s += " (" + cleanDisplay(n.SourceProgram) + ")"
	}
	if n.ServerIP != "" || n.ServiceName != "" {
		s += " → " + strings.Trim(cleanDisplay(n.ServerIP)+" "+cleanDisplay(n.ServiceName), " ")
	}
	return s
}

// ignoreVerdict is the assessment of whether a tuple can be ignored.
type ignoreVerdict struct {
	// Hard: cannot be applied by any route (the tuple is invalid or too broad).
	Hard []string `json:"hard"`
	// Review: cannot be applied with one click from the mail; it can be applied only in QubeSight (with a session, explicit approval).
	Review []string `json:"review"`
}

func (v ignoreVerdict) blocked() bool         { return len(v.Hard) > 0 }
func (v ignoreVerdict) needsReview() bool     { return len(v.Review) > 0 }
func (v ignoreVerdict) oneClickAllowed() bool { return len(v.Hard) == 0 && len(v.Review) == 0 }

var tupleHostRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.\-]{0,126}$`)

// badTupleChars reports whether a tuple field contains characters that cannot be written to Guardium safely: wildcard (%), separators (+ , and the separator in the settings), all kinds of
// whitespace and control characters (CR/LF, NUL, DEL, C1, U+2028/2029), invisible format characters (zero width, bidirectional marks) and invalid UTF-8. These either make the tuple
// broader than intended (wildcard), or split the member text and turn it into another tuple, or create a distinction that is not noticed by the human eye.
func badTupleChars(f, sep string) bool {
	if !utf8.ValidString(f) {
		return true
	}
	for _, r := range f {
		switch {
		case r == '%' || r == '+' || r == ',' || r == utf8.RuneError || strings.ContainsRune(sep, r):
			return true
		case unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || unicode.In(r, unicode.Zl, unicode.Zp):
			return true
		case invisibleLookalikes[r]:
			return true
		}
	}
	return false
}

// invisibleLookalikes: characters that look empty on screen although Unicode counts them as a "letter" or "mark" (Hangul fillers, Braille blank, combining grapheme joiner):
// they create distinctions not noticed by the human eye.
var invisibleLookalikes = map[rune]bool{0x115F: true, 0x1160: true, 0x3164: true, 0xFFA0: true, 0x2800: true, 0x034F: true, 0x17B4: true, 0x17B5: true}

// checkTuple runs the tuple through the safety brakes. protected: protected DB users (regex; none if empty); sep: the member separator from the settings.
func checkTuple(t IgnoreTuple, protected *regexp.Regexp, sep string) ignoreVerdict {
	var v ignoreVerdict
	n := t.normalized()
	if n.DBUser == "" {
		v.Hard = append(v.Hard, "db_user_missing")
	}
	if n.ClientIP == "" && n.SourceProgram == "" {
		// A DB user alone is not a tuple: it would make ALL of that user's activity invisible.
		v.Hard = append(v.Hard, "too_broad")
	} else if n.ClientIP == "" || n.SourceProgram == "" {
		// The client IP or the source program is missing: the tuple would cover all clients / all programs of that user. Not applied with one click from the mail; only in QubeSight with explicit approval.
		v.Review = append(v.Review, "incomplete_tuple")
	}
	for _, f := range []string{n.DBUser, n.SourceProgram, n.ClientIP, n.ServerIP, n.ServiceName} {
		if len(f) > 128 || badTupleChars(f, sep) {
			v.Hard = append(v.Hard, "bad_chars")
			break
		}
	}
	if n.ClientIP != "" && net.ParseIP(n.ClientIP) == nil && !tupleHostRe.MatchString(n.ClientIP) {
		v.Hard = append(v.Hard, "bad_client_ip")
	}
	if protected != nil && n.DBUser != "" && protected.MatchString(n.DBUser) {
		v.Review = append(v.Review, "protected_user")
	}
	if n.DBUser == "rdsadmin" || n.DBUser == "RDSSEC" || n.DBUser == "azuresu" {
		// A user managed by Amazon RDS/Aurora (rdsadmin; RDSSEC on Oracle): some audits require its activity to be recorded. It becomes a proposal, and even in automatic mode it is not
		// applied on its own (qsReviewReasons); the customer decides (the built-in aws_rdsadmin rule is also off by default).
		v.Review = append(v.Review, "aws_managed_user")
	}
	return v
}

// ---- token ----

const actionTokenPrefix = "qsa_"

// newActionToken produces a 256-bit random action token and its SHA-256 digest. Only the digest is stored.
func newActionToken() (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", "", err
	}
	token = actionTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	return token, hashActionToken(token), nil
}

func hashActionToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// validTokenShape checks the format of the token (without going to the database).
func validTokenShape(token string) bool {
	if !strings.HasPrefix(token, actionTokenPrefix) || len(token) != len(actionTokenPrefix)+43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(token[len(actionTokenPrefix):])
	return err == nil
}

func newIgnoreID(prefix string) string {
	raw := make([]byte, 10)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("%s%d", prefix, time.Now().UnixNano())
	}
	return prefix + hex.EncodeToString(raw)
}

// ---- ayarlar ----

// IgnoreSettings are the settings of the ignore feature (single row, JSON).
type IgnoreSettings struct {
	// Enabled is the global switch: when off, proposals are produced but are applied neither from the mail nor from the UI.
	Enabled bool `json:"enabled"`
	// PolicyName is the Guardium policy the ignore rule is written to (the installed policy).
	PolicyName  string `json:"policy_name"`
	DefaultMode string `json:"default_mode"`
	// ActionNames: ignore level -> Guardium rule action name.
	ActionNames map[string]string `json:"action_names"`
	GroupPrefix string            `json:"group_prefix"`
	// GroupType / GroupApplication / MemberSeparator are the format of the tuple group written to Guardium (the pre-check verifies it).
	GroupType        string `json:"group_type"`
	GroupApplication string `json:"group_application"`
	MemberSeparator  string `json:"member_separator"`
	DefaultTTLDays   int    `json:"default_ttl_days"` // 0: unlimited
	TokenTTLHours    int    `json:"token_ttl_hours"`
	SnoozeDays       int    `json:"snooze_days"`
	// ProtectedUsersRegex: no mail button is offered for matching DB users ("review required").
	ProtectedUsersRegex string `json:"protected_users_regex"`
	BlockOnViolations   bool   `json:"block_on_violations"`
	BlockOnSensitive    bool   `json:"block_on_sensitive"`
	MaxAppliesPerHour   int    `json:"max_applies_per_hour"`
	// RequireLogin: the mail link is not enough, signing in is also required.
	RequireLogin bool `json:"require_login"`
	// PublicURL is the base of the mail links (e.g. https://qubesight.company.com). If empty, the QUBESIGHT_PUBLIC_URL environment variable is used; if neither exists, no action button is offered in the mail.
	PublicURL string `json:"public_url"`
	// GraceHours: after an ignore is applied the tuple is not proposed again for this long (activity may continue until open sessions end).
	GraceHours int `json:"grace_hours"`

	// ---- QubeSight side: "Summarize" (noise_qs_*.go) ----
	// QSDisabled: the QubeSight target is off (proposals can be applied only to Guardium). Default on: nothing is summarized without approval.
	QSDisabled bool `json:"qs_disabled"`
	// QSTrigger: approval (default; burst -> proposal + notification -> approval) | auto (on a burst the QubeSight summarize rule is opened automatically for a limited time,
	// a notification is sent, and it closes when the burst ends or the time expires). Automatic mode never touches Guardium.
	QSTrigger string `json:"qs_trigger"`
	// QSKeepPerMinute: rows written in full per pattern per minute (per worker); the rest is folded into the summary row.
	QSKeepPerMinute int `json:"qs_keep_per_minute"`
	// QSDefaultTTLHours: default duration of an approved / manually opened summarize rule (hours; 0 = unlimited).
	QSDefaultTTLHours int `json:"qs_default_ttl_hours"`
	// QSAutoTTLMinutes: maximum duration of an automatically opened rule; QSQuietMinutes: the automatic rule closes if no burst is seen for this many minutes.
	QSAutoTTLMinutes int `json:"qs_auto_ttl_minutes"`
	QSQuietMinutes   int `json:"qs_quiet_minutes"`
	// Sudden-burst detector (minute scale): it counts as a burst if, over the last BurstSustainMinutes full minutes, the average per-minute event count of the tuple exceeds BurstMinPerMinute and
	// BurstRatio times the baseline (average per active hour over the last 7 days / 60). BurstDisabled: the detector is off.
	BurstDisabled       bool    `json:"burst_disabled"`
	BurstMinPerMinute   int     `json:"burst_min_per_minute"`
	BurstRatio          float64 `json:"burst_ratio"`
	BurstSustainMinutes int     `json:"burst_sustain_minutes"`
	// DefaultTargets: the proposed targets of a new proposal (guardium, qubesight); if empty, guardium when a Guardium integration exists, otherwise qubesight.
	DefaultTargets []string `json:"default_targets,omitempty"`
}

// defaultProtectedUsers: privileged accounts; the forms DOMAIN\user, domain/user, nested prefixes (a\b\sa, domain/sub/sys) and user@host are also counted as the same account.
const defaultProtectedUsers = noisefp.DefaultProtectedUsers

// Previous defaults: if they are still in the settings unchanged (the user has not modified them) they are upgraded to the new default; a customized pattern is not touched.
const (
	legacyProtectedUsers   = `(?i)^(sys|system|sysdba|sysoper|sysman|dbsnmp|root|postgres|sa|admin|administrator|dba|guardium|gdmmonitor)$`
	legacyProtectedUsersV2 = `(?i)^([^\\@/]*[\\/])?(sys|system|sysdba|sysoper|sysman|dbsnmp|root|postgres|sa|admin|administrator|dba|guardium|gdmmonitor)(@.*)?$`
)

func defaultIgnoreSettings() IgnoreSettings {
	return IgnoreSettings{
		Enabled: false, DefaultMode: ignoreModeSTAPSession,
		ActionNames: map[string]string{ignoreModeSTAPSession: "IGNORE S-TAP SESSION", ignoreModeSQLSession: "IGNORE SQL PER SESSION"},
		GroupPrefix: "QubeSight Ignore", GroupType: "Client IP/Src App./DB User/Server IP/Svc. Name", GroupApplication: "Public", MemberSeparator: tupleMemberSeparator,
		DefaultTTLDays: 30, TokenTTLHours: 72, SnoozeDays: 7, ProtectedUsersRegex: defaultProtectedUsers,
		BlockOnViolations: true, BlockOnSensitive: true, MaxAppliesPerHour: 6, GraceHours: 6,
		QSTrigger: qsTriggerApproval, QSKeepPerMinute: 20, QSDefaultTTLHours: 24 * 7, QSAutoTTLMinutes: 60, QSQuietMinutes: 10,
		BurstMinPerMinute: 3000, BurstRatio: 10, BurstSustainMinutes: 2,
	}
}

// withDefaults fills missing/invalid fields with the default.
func (s IgnoreSettings) withDefaults() IgnoreSettings {
	d := defaultIgnoreSettings()
	if _, ok := ignoreModeOf(s.DefaultMode); !ok {
		s.DefaultMode = d.DefaultMode
	}
	if s.ActionNames == nil {
		s.ActionNames = map[string]string{}
	}
	for k, v := range d.ActionNames {
		if strings.TrimSpace(s.ActionNames[k]) == "" {
			s.ActionNames[k] = v
		}
	}
	if strings.TrimSpace(s.GroupPrefix) == "" {
		s.GroupPrefix = d.GroupPrefix
	}
	if strings.TrimSpace(s.GroupType) == "" {
		s.GroupType = d.GroupType
	}
	if strings.TrimSpace(s.GroupApplication) == "" {
		s.GroupApplication = d.GroupApplication
	}
	if s.MemberSeparator == "" {
		s.MemberSeparator = d.MemberSeparator
	}
	if s.TokenTTLHours <= 0 {
		s.TokenTTLHours = d.TokenTTLHours
	}
	if s.SnoozeDays <= 0 {
		s.SnoozeDays = d.SnoozeDays
	}
	if s.MaxAppliesPerHour <= 0 {
		s.MaxAppliesPerHour = d.MaxAppliesPerHour
	}
	if s.GraceHours <= 0 {
		s.GraceHours = d.GraceHours
	}
	if s.DefaultTTLDays < 0 {
		s.DefaultTTLDays = d.DefaultTTLDays
	}
	if s.ProtectedUsersRegex == legacyProtectedUsers || s.ProtectedUsersRegex == legacyProtectedUsersV2 {
		s.ProtectedUsersRegex = defaultProtectedUsers
	}
	if s.QSTrigger != qsTriggerAuto {
		s.QSTrigger = qsTriggerApproval
	}
	if s.QSKeepPerMinute <= 0 {
		s.QSKeepPerMinute = d.QSKeepPerMinute
	}
	if s.QSDefaultTTLHours < 0 {
		s.QSDefaultTTLHours = d.QSDefaultTTLHours
	}
	if s.QSAutoTTLMinutes <= 0 {
		s.QSAutoTTLMinutes = d.QSAutoTTLMinutes
	}
	if s.QSQuietMinutes <= 0 {
		s.QSQuietMinutes = d.QSQuietMinutes
	}
	if s.BurstMinPerMinute <= 0 {
		s.BurstMinPerMinute = d.BurstMinPerMinute
	}
	if s.BurstRatio <= 0 {
		s.BurstRatio = d.BurstRatio
	}
	if s.BurstSustainMinutes <= 0 {
		s.BurstSustainMinutes = d.BurstSustainMinutes
	}
	s.DefaultTargets = normalizeTargetList(s.DefaultTargets)
	return s
}

var actionNameRe = regexp.MustCompile(`^[A-Za-z0-9 ()\-_./]{3,80}$`)

// validate validates the settings to be saved (and completes them with the default).
func (s IgnoreSettings) validate() (IgnoreSettings, error) {
	s = s.withDefaults()
	s.PolicyName = strings.TrimSpace(s.PolicyName)
	if len(s.PolicyName) > 255 {
		return s, errors.New("politika adı çok uzun")
	}
	for mode, a := range s.ActionNames {
		if _, ok := ignoreModeOf(mode); !ok {
			return s, fmt.Errorf("bilinmeyen ignore düzeyi: %q", mode)
		}
		if !actionNameRe.MatchString(strings.TrimSpace(a)) {
			return s, fmt.Errorf("Guardium eylem adı geçersiz (%s): %q", mode, a)
		}
		s.ActionNames[mode] = strings.TrimSpace(a)
	}
	s.GroupPrefix = strings.TrimSpace(s.GroupPrefix)
	if len(s.GroupPrefix) < 3 || len(s.GroupPrefix) > 80 || strings.ContainsAny(s.GroupPrefix, "\r\n\t\x00,%") {
		return s, errors.New("grup adı öneki 3-80 karakter olmalı ve , % ya da denetim karakteri içermemeli")
	}
	if len(s.MemberSeparator) != 1 || strings.ContainsAny(s.MemberSeparator, "\r\n\t\x00%") {
		return s, errors.New("üye ayırıcı tek bir karakter olmalı")
	}
	if s.DefaultTTLDays > 3650 || s.TokenTTLHours > 24*30 || s.SnoozeDays > 365 || s.MaxAppliesPerHour > 120 || s.GraceHours > 24*14 {
		return s, errors.New("süre/sınır değerlerinden biri izin verilen en büyük değeri aşıyor")
	}
	if len(s.ProtectedUsersRegex) > 500 {
		return s, errors.New("korumalı kullanıcı deseni en çok 500 karakter olabilir")
	}
	if s.ProtectedUsersRegex != "" {
		if _, err := regexp.Compile(s.ProtectedUsersRegex); err != nil {
			return s, fmt.Errorf("korumalı kullanıcı deseni geçersiz: %w", err)
		}
	}
	switch {
	case s.QSKeepPerMinute < 1 || s.QSKeepPerMinute > 10000:
		return s, errors.New("dakikada tam yazılan satır 1-10000 olmalı")
	case s.QSDefaultTTLHours > 24*90:
		return s, errors.New("özetleme kuralının varsayılan süresi en çok 90 gün olabilir")
	case s.QSAutoTTLMinutes < 5 || s.QSAutoTTLMinutes > 24*60:
		return s, errors.New("otomatik kuralın süresi 5-1440 dakika olmalı")
	case s.QSQuietMinutes < 2 || s.QSQuietMinutes > 240:
		return s, errors.New("patlama bitti sayılması için sessizlik süresi 2-240 dakika olmalı")
	case s.BurstMinPerMinute < 60 || s.BurstMinPerMinute > 50_000_000:
		return s, errors.New("patlama eşiği dakikada 60 ile 50 milyon olay arasında olmalı")
	case s.BurstRatio < 2 || s.BurstRatio > 10000:
		return s, errors.New("taban çizgisine oran 2-10000 olmalı")
	case s.BurstSustainMinutes < 1 || s.BurstSustainMinutes > 30:
		return s, errors.New("patlamanın sürmesi gereken süre 1-30 dakika olmalı")
	}
	pu, err := normalizePublicURL(s.PublicURL)
	if err != nil {
		return s, err
	}
	s.PublicURL = pu
	return s, nil
}

// normalizePublicURL validates the public address: only http(s)://host[:port]; it cannot have a path, query, fragment or user info (used as the link base).
func normalizePublicURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || len(raw) > 200 {
		return "", errors.New("genel adres http:// ya da https:// ile başlayan yalın bir adres olmalı (örn. https://qubesight.firma.com); yol, sorgu ve kullanıcı bilgisi içeremez")
	}
	if strings.ContainsAny(raw, " \t\r\n\x00<>\"'") {
		return "", errors.New("genel adres geçersiz karakter içeriyor")
	}
	return u.Scheme + "://" + u.Host, nil
}

func (s IgnoreSettings) protectedRe() *regexp.Regexp {
	if s.ProtectedUsersRegex == "" {
		return nil
	}
	re, err := regexp.Compile(s.ProtectedUsersRegex)
	if err != nil {
		// An invalid pattern must not silently mean "no protection": the default protection is applied.
		return regexp.MustCompile(defaultProtectedUsers)
	}
	return re
}

// reviewNeeded: is the proposal counted as "review required" under the current settings? It is the union of the saved flag (the state at the moment the proposal was opened) and the check recomputed against the current settings:
// the protected-user pattern may have changed since.
func (s IgnoreSettings) reviewNeeded(p IgnoreProposal) bool {
	return p.ReviewReq || checkTuple(p.Tuple, s.protectedRe(), s.MemberSeparator).needsReview()
}

// groupDesc / ruleDesc are the group and rule descriptions of this level in Guardium.
func (s IgnoreSettings) groupDesc(mode string) string {
	info, _ := ignoreModeOf(mode)
	return fmt.Sprintf("%s - %s", s.GroupPrefix, info.Suffix)
}

// sessionGroupDesc: the tuple group of the rule in the session-level policy. A session rule is bound only to a group of the "Tuples" type
// (2.0.75 lab: update_rule "Group <QubeSight Ignore - S-TAP session> is not of type Tuples", error 2304); so the group of the normal policy
// ("Client IP/Src App./DB User/Server IP/Svc. Name") is kept under a separate name, and the two types cannot share the same name.
func (s IgnoreSettings) sessionGroupDesc(mode string) string {
	return s.groupDesc(mode) + " (session policy)"
}

// sessionActionNames: the ignore actions in the rule of the session-level policy. A Guardium session rule has no IGNORE S-TAP SESSION or IGNORE SQL PER SESSION
// (2.0.76 lab, error 5036: the valid actions are ALERT ..., DISCARD SESSION, IGNORE REQUEST, IGNORE RESPONSES PER SESSION, IGNORE SESSION, LOG ...);
// the session-rule equivalent of dropping an S-TAP session is IGNORE SESSION (ignoring the request and the rest of the session). The "session visible, SQL
// not recorded" level has no equivalent in a session rule: that level is not offered in a session-level policy.
var sessionActionNames = map[string]string{ignoreModeSTAPSession: "IGNORE SESSION"}

// actionFor: the rule action of this level that fits the policy type; ok=false: the level does not exist in this policy type.
func (s IgnoreSettings) actionFor(mode string, sessionPolicy bool) (string, bool) {
	if !sessionPolicy {
		a := s.ActionNames[mode]
		return a, a != ""
	}
	a, ok := sessionActionNames[mode]
	return a, ok
}

// groupDescFor: the group name according to the level of the policy.
func (s IgnoreSettings) groupDescFor(mode string, sessionPolicy bool) string {
	if sessionPolicy {
		return s.sessionGroupDesc(mode)
	}
	return s.groupDesc(mode)
}

func (s IgnoreSettings) ruleDesc(mode string) string {
	info, _ := ignoreModeOf(mode)
	return fmt.Sprintf("%s (%s)", s.GroupPrefix, info.Suffix)
}

// ---- records ----

// IgnoreProposal is an ignore proposal.
type IgnoreProposal struct {
	ID            string         `json:"id"`
	AlertID       *int64         `json:"alert_id,omitempty"`
	Fingerprint   string         `json:"fingerprint"`
	Status        string         `json:"status"`
	ReviewReq     bool           `json:"review_required"`
	ReviewReasons []string       `json:"review_reasons"`
	Tuple         IgnoreTuple    `json:"tuple"`
	TupleKey      string         `json:"tuple_key"`
	Evidence      map[string]any `json:"evidence"`
	Mode          string         `json:"mode"`
	Source        string         `json:"source"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	Attempts      int            `json:"attempts"`
	LastError     string         `json:"last_error,omitempty"`
	DecidedBy     string         `json:"decided_by,omitempty"`
	DecidedVia    string         `json:"decided_via,omitempty"`
	DecidedAt     *time.Time     `json:"decided_at,omitempty"`
	DecisionNote  string         `json:"decision_note,omitempty"`
	// DecisionNoteEN: English of a system-written note (derived on read; empty for people's own notes and unknown texts).
	DecisionNoteEN string     `json:"decision_note_en,omitempty"`
	SnoozeUntil    *time.Time `json:"snooze_until,omitempty"`
	RuleID         *int64     `json:"rule_id,omitempty"`
	DetectorRule   string     `json:"detector_rule,omitempty"`
}

// IgnoreRule is an active (or reverted) ignore entry that QubeSight wrote to Guardium.
type IgnoreRule struct {
	ID         int64       `json:"id"`
	ProposalID string      `json:"proposal_id,omitempty"`
	Tuple      IgnoreTuple `json:"tuple"`
	TupleKey   string      `json:"tuple_key"`
	Member     string      `json:"member"`
	Mode       string      `json:"mode"`
	ActionName string      `json:"action_name"`
	PolicyName string      `json:"policy_name"`
	GroupDesc  string      `json:"group_desc"`
	RuleDesc   string      `json:"rule_desc"`
	Status     string      `json:"status"`
	CreatedBy  string      `json:"created_by"`
	CreatedVia string      `json:"created_via"`
	CreatedAt  time.Time   `json:"created_at"`
	ExpiresAt  *time.Time  `json:"expires_at,omitempty"`
	RevertedBy string      `json:"reverted_by,omitempty"`
	RevertedAt *time.Time  `json:"reverted_at,omitempty"`
	RevertNote string      `json:"revert_note,omitempty"`
	LastError  string      `json:"last_error,omitempty"`
	ApplyLog   []string    `json:"apply_log,omitempty"`
	// Reverting: the revert is in progress (revert_failed + marker); not an error.
	Reverting bool `json:"reverting,omitempty"`
}

// ignoreToken is the record of an action link (not the token itself).
type ignoreToken struct {
	ID         string
	ProposalID string
	Action     string
	Channel    string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	UsedAt     *time.Time
	RevokedAt  *time.Time
	FailCount  int
}

// ignoreActor identifies the party that made the decision (for audit).
type ignoreActor struct {
	Name  string // user name or "mail-bağlantısı:<token id>"
	Role  string
	Via   string
	IP    string
	Agent string
}
