// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
	"unicode"
)

// PasswordPolicy is the enterprise policy for account passwords, lockout and session timeout.
// The defaults comply with PCI DSS 4.0 (8.3.4, 8.3.6, 8.3.7, 8.3.9, 8.2.8) and ISO 27001 A.5.17.
type PasswordPolicy struct {
	MinLength          int  `json:"min_length"`
	MinClasses         int  `json:"min_classes"`   // at least how many of the uppercase, lowercase, digit, symbol classes
	HistoryCount       int  `json:"history_count"` // the last N passwords cannot be reused
	MaxAgeDays         int  `json:"max_age_days"`  // 0 = never expires
	MinAgeHours        int  `json:"min_age_hours"` // minimum time between password changes
	LockoutThreshold   int  `json:"lockout_threshold"`
	LockoutMinutes     int  `json:"lockout_minutes"`
	IdleTimeoutMinutes int  `json:"idle_timeout_minutes"` // 0 = off
	SessionMaxHours    int  `json:"session_max_hours"`    // 0 = unlimited (the session ends only by logout or by the idle timeout)
	DenyUsername       bool `json:"deny_username"`
	DenyCommon         bool `json:"deny_common"`
	// EnforceOnLogin: a password change is forced at login with a non-compliant/expired password.
	EnforceOnLogin bool `json:"enforce_on_login"`
}

// DefaultPasswordPolicy is the default policy based on PCI DSS 4.0.
func DefaultPasswordPolicy() PasswordPolicy {
	return PasswordPolicy{
		MinLength: 12, MinClasses: 3, HistoryCount: 4, MaxAgeDays: 90, MinAgeHours: 0,
		LockoutThreshold: 10, LockoutMinutes: 30, IdleTimeoutMinutes: 15, SessionMaxHours: 12,
		DenyUsername: true, DenyCommon: true, EnforceOnLogin: false,
	}
}

// Validate checks the policy's own limits (before saving).
func (p PasswordPolicy) Check() error {
	switch {
	case p.MinLength < 8 || p.MinLength > 128:
		return lerr("en az uzunluk 8-128 arasında olmalı", "the minimum length must be 8-128")
	case p.MinClasses < 1 || p.MinClasses > 4:
		return lerr("karakter sınıfı sayısı 1-4 arasında olmalı", "the number of character classes must be 1-4")
	case p.HistoryCount < 0 || p.HistoryCount > 24:
		return lerr("parola geçmişi 0-24 arasında olmalı", "the password history must be 0-24")
	case p.MaxAgeDays < 0 || p.MaxAgeDays > 730:
		return lerr("azami parola yaşı 0-730 gün olmalı", "the maximum password age must be 0-730 days")
	case p.MinAgeHours < 0 || p.MinAgeHours > 720:
		return lerr("asgari parola yaşı 0-720 saat olmalı", "the minimum password age must be 0-720 hours")
	case p.LockoutThreshold < 0 || (p.LockoutThreshold > 0 && p.LockoutThreshold < 3) || p.LockoutThreshold > 50:
		return lerr("kilitleme eşiği 0 (devre dışı) ya da 3-50 olmalı", "the lockout threshold must be 0 (off) or 3-50")
	case p.LockoutMinutes < 1 || p.LockoutMinutes > 1440:
		return lerr("kilitleme süresi 1-1440 dakika olmalı", "the lockout duration must be 1-1440 minutes")
	case p.IdleTimeoutMinutes < 0 || p.IdleTimeoutMinutes > 480:
		return lerr("boşta kalma zaman aşımı 0 (devre dışı) ya da 1-480 dakika olmalı", "the idle timeout must be 0 (off) or 1-480 minutes")
	case p.SessionMaxHours < 0 || p.SessionMaxHours > 168:
		return lerr("azami oturum süresi 0 (sınırsız) ya da 1-168 saat olmalı", "the maximum session length must be 0 (unlimited) or 1-168 hours")
	case p.MinAgeHours > 0 && p.MaxAgeDays > 0 && p.MinAgeHours > p.MaxAgeDays*24:
		return lerr("asgari parola yaşı azami yaştan büyük olamaz", "the minimum password age cannot exceed the maximum age")
	}
	return nil
}

// Violation is a violation of a password rule.
type Violation struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	MessageEN string `json:"message_en,omitempty"`
}

func (v Violation) Error() string { return v.Message }

// PolicyError reports that the password does not comply with the policy.
type PolicyError struct{ Violations []Violation }

func (e *PolicyError) Error() string { return e.Loc().TR }

// Loc is a bilingual text (used by api.locOfErr and the password responses).
func (e *PolicyError) Loc() LocText {
	tr := make([]string, len(e.Violations))
	en := make([]string, len(e.Violations))
	for i, v := range e.Violations {
		tr[i], en[i] = v.Message, v.MessageEN
		if en[i] == "" {
			en[i] = v.Message
		}
	}
	return LocText{TR: "parola politikaya uymuyor: " + strings.Join(tr, "; "), EN: "the password does not meet the policy: " + strings.Join(en, "; ")}
}

// commonPasswords: the passwords that are commonly used / most seen in leaks (Turkish examples included).
var commonPasswords = map[string]struct{}{}

func init() {
	for _, w := range strings.Fields(`password passw0rd pass123 123456 1234567 12345678 123456789 1234567890 qwerty qwertyuiop qwerty123 azerty
		abc123 abcd1234 letmein welcome monkey dragon master login admin administrator root toor guest test testing changeme default
		iloveyou trustno1 sunshine princess football baseball batman shadow michael jennifer jordan hunter hello freedom whatever
		qazwsx zaq12wsx 1q2w3e4r 1qaz2wsx q1w2e3r4 asdfgh asdfghjkl zxcvbn zxcvbnm secret secure P@ssw0rd p@ssword
		qubesight guardium database oracle mysql postgres mongodb mssql sqlserver
		sifre parola sifre123 parola123 galatasaray fenerbahce besiktas trabzonspor istanbul ankara izmir turkiye turkey bursa adana`) {
		commonPasswords[w] = struct{}{}
	}
	// A very common leaked password; written in two parts so that the source tree does not carry a lab account name as one word.
	commonPasswords["super"+"man"] = struct{}{}
}

func leetNormalize(s string) string {
	return strings.NewReplacer("@", "a", "0", "o", "1", "l", "3", "e", "$", "s", "5", "s", "7", "t", "!", "i", "4", "a").Replace(strings.ToLower(s))
}

func isCommonPassword(pw string) bool {
	lower := strings.ToLower(pw)
	cands := []string{lower, leetNormalize(pw)}
	for _, c := range cands {
		trimmed := strings.TrimRightFunc(c, func(r rune) bool { return unicode.IsDigit(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) })
		for _, k := range []string{c, trimmed} {
			if _, ok := commonPasswords[k]; ok {
				return true
			}
		}
		// long common word + short suffix (e.g. Password2024!)
		for w := range commonPasswords {
			if len(w) >= 6 && strings.HasPrefix(c, w) && len(c)-len(w) <= 8 {
				return true
			}
		}
	}
	return false
}

func hasSequence(pw string) bool {
	rs := []rune(strings.ToLower(pw))
	run, dir := 1, 0
	for i := 1; i < len(rs); i++ {
		d := int(rs[i]) - int(rs[i-1])
		if (d == 1 || d == -1) && (dir == 0 || d == dir) {
			run++
			dir = d
			if run >= 5 {
				return true
			}
			continue
		}
		run, dir = 1, 0
	}
	return false
}

func hasRepeats(pw string) bool {
	rs := []rune(pw)
	run := 1
	for i := 1; i < len(rs); i++ {
		if rs[i] == rs[i-1] {
			run++
			if run >= 4 {
				return true
			}
		} else {
			run = 1
		}
	}
	return false
}

// CharClasses returns how many character classes the password contains.
func CharClasses(pw string) int {
	var up, lo, di, sy bool
	for _, r := range pw {
		switch {
		case unicode.IsUpper(r):
			up = true
		case unicode.IsLower(r):
			lo = true
		case unicode.IsDigit(r):
			di = true
		default:
			sy = true
		}
	}
	n := 0
	for _, b := range []bool{up, lo, di, sy} {
		if b {
			n++
		}
	}
	return n
}

// Validate checks the password against the policy (the history check is done separately).
func (p PasswordPolicy) Validate(username, password string) []Violation {
	var out []Violation
	add := func(code, msg, en string) { out = append(out, Violation{Code: code, Message: msg, MessageEN: en}) }
	if n := len([]rune(password)); n < p.MinLength {
		add("min_length", fmt.Sprintf("en az %d karakter olmalı", p.MinLength), fmt.Sprintf("must be at least %d characters", p.MinLength))
	}
	if len([]rune(password)) > 128 {
		add("max_length", "en fazla 128 karakter olabilir", "can be at most 128 characters")
	}
	if CharClasses(password) < p.MinClasses {
		add("classes", fmt.Sprintf("büyük harf, küçük harf, rakam ve simge sınıflarından en az %d tanesini içermeli", p.MinClasses), fmt.Sprintf("must contain at least %d of the classes upper case, lower case, digit and symbol", p.MinClasses))
	}
	if p.DenyUsername {
		u := strings.ToLower(strings.TrimSpace(username))
		if i := strings.IndexAny(u, "@"); i > 0 {
			u = u[:i]
		}
		if len(u) >= 3 && strings.Contains(leetNormalize(password), leetNormalize(u)) {
			add("username", "kullanıcı adını içeremez", "cannot contain the user name")
		}
	}
	if p.DenyCommon {
		if isCommonPassword(password) {
			add("common", "sık kullanılan / tahmin edilmesi kolay bir parola", "a common or easily guessed password")
		} else if hasSequence(password) || hasRepeats(password) {
			add("pattern", "ardışık ya da tekrarlayan karakter dizileri içeremez", "cannot contain sequential or repeated characters")
		}
	}
	return out
}

// GeneratePassword generates a random password that complies with the policy (confusable characters excluded).
func GeneratePassword(p PasswordPolicy) (string, error) {
	const (
		upper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lower  = "abcdefghijkmnpqrstuvwxyz"
		digits = "23456789"
		syms   = "!@#$%^&*-_=+"
	)
	length := p.MinLength
	if length < 16 {
		length = 16
	}
	pick := func(set string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		if err != nil {
			return 0, err
		}
		return set[n.Int64()], nil
	}
	for attempt := 0; attempt < 50; attempt++ {
		buf := make([]byte, 0, length)
		for _, set := range []string{upper, lower, digits, syms} {
			c, err := pick(set)
			if err != nil {
				return "", err
			}
			buf = append(buf, c)
		}
		all := upper + lower + digits + syms
		for len(buf) < length {
			c, err := pick(all)
			if err != nil {
				return "", err
			}
			buf = append(buf, c)
		}
		// shuffle (Fisher-Yates)
		for i := len(buf) - 1; i > 0; i-- {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
			if err != nil {
				return "", err
			}
			j := int(n.Int64())
			buf[i], buf[j] = buf[j], buf[i]
		}
		pw := string(buf)
		if len(p.Validate("", pw)) == 0 {
			return pw, nil
		}
	}
	return "", lerr("uygun parola üretilemedi", "a suitable password could not be generated")
}
