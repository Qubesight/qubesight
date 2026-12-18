// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import (
	"net"
	"net/mail"
	"strings"
	"unicode/utf8"
)

// ValidationError is a bilingual validation error to be shown to the user.
type ValidationError struct {
	Field string
	TR    string
	EN    string
}

func (e *ValidationError) Error() string { return e.TR }

func verr(field, tr, en string) error { return &ValidationError{Field: field, TR: tr, EN: en} }

// Field length limits.
const (
	maxName = 255
	maxMail = 320
	maxNote = 2000
)

// ValidMail validates a plain e-mail address (a single address, without a display name).
func ValidMail(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxMail || strings.ContainsAny(s, " \t\r\n<>,;\"") {
		return false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s {
		return false
	}
	at := strings.LastIndex(s, "@")
	return at > 0 && strings.Contains(s[at+1:], ".")
}

// Normalize trims and validates the record. Rule: the account name is required; for a person (and an IP-scoped shared) record a name or e-mail is required; for a service and a shared account without IP both may be empty
// (the owner team can be written); if there is a client IP it must be a valid IP; the e-mails must be valid.
func Normalize(a *Account) error {
	a.DBUser = strings.TrimSpace(a.DBUser)
	a.Server = strings.TrimSpace(a.Server)
	a.DBType = strings.ToLower(strings.TrimSpace(a.DBType))
	a.ClientIP = strings.TrimSpace(a.ClientIP)
	a.Name = strings.TrimSpace(a.Name)
	a.Mail = strings.TrimSpace(a.Mail)
	a.Department = strings.TrimSpace(a.Department)
	a.ManagerName = strings.TrimSpace(a.ManagerName)
	a.ManagerMail = strings.TrimSpace(a.ManagerMail)
	a.Note = strings.TrimSpace(a.Note)
	a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
	a.Source = strings.ToLower(strings.TrimSpace(a.Source))
	if a.Kind == "" {
		a.Kind = KindPerson
	}
	if a.Source == "" {
		a.Source = SourceManual
	}
	switch a.Kind {
	case KindPerson, KindService, KindShared:
	default:
		return verr("kind", "tür person, service ya da shared olmalı", "kind must be person, service or shared")
	}
	switch a.Source {
	case SourceManual, SourceCSV, SourceLDAP, SourceDB:
	default:
		return verr("source", "kaynak manual, csv, ldap ya da db olmalı", "source must be manual, csv, ldap or db")
	}
	if a.DBUser == "" {
		return verr("db_user", "hesap adı zorunlu", "the account name is required")
	}
	for _, f := range []struct{ field, v string }{{"db_user", a.DBUser}, {"server", a.Server}, {"db_type", a.DBType}, {"name", a.Name}, {"department", a.Department}, {"manager_name", a.ManagerName}} {
		if utf8.RuneCountInString(f.v) > maxName || strings.ContainsAny(f.v, "\r\n\x00") {
			return verr(f.field, "alan çok uzun ya da satır sonu içeriyor", "the field is too long or contains a line break")
		}
	}
	if utf8.RuneCountInString(a.Note) > maxNote {
		return verr("note", "not çok uzun", "the note is too long")
	}
	if a.ClientIP != "" {
		ip := net.ParseIP(a.ClientIP)
		if ip == nil {
			return verr("client_ip", "istemci IP'si geçerli değil", "the client IP is not valid")
		}
		a.ClientIP = ip.String()
	}
	if a.Mail != "" && !ValidMail(a.Mail) {
		return verr("mail", "e-posta adresi geçerli değil", "the mail address is not valid")
	}
	if a.ManagerMail != "" && !ValidMail(a.ManagerMail) {
		return verr("manager_mail", "yönetici e-posta adresi geçerli değil", "the manager mail address is not valid")
	}
	if a.Kind == KindPerson || (a.Kind == KindShared && a.ClientIP != "") {
		if a.Name == "" && a.Mail == "" {
			return verr("name", "kişi adı ya da e-posta zorunlu", "a person name or a mail address is required")
		}
	}
	return nil
}
