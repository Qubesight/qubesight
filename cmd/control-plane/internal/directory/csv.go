// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"strings"
)

// CSV limits.
const (
	MaxCSVRows  = 5000
	MaxCSVBytes = 4 << 20
)

// CSVHeader is the column order of the export and the template.
var CSVHeader = []string{"account", "server", "db_type", "client_ip", "name", "mail", "department", "manager_name", "manager_mail", "kind", "note"}

// csvAliases: header name -> field (lowercase, insensitive to whitespace/underscore/dash).
var csvAliases = map[string]string{
	"account": "db_user", "dbuser": "db_user", "user": "db_user", "dbaccount": "db_user", "hesap": "db_user", "hesapadi": "db_user", "dbusername": "db_user",
	// People list identities (2.0.121): the registry number and the user name; each becomes a separate account row (matches a DB user or an OS user).
	"employeenumber": "employee_no", "employeeno": "employee_no", "employeeid": "employee_no", "empno": "employee_no", "empid": "employee_no", "staffid": "employee_no",
	"sicil": "employee_no", "sicilno": "employee_no", "sicilnumarasi": "employee_no", "personelno": "employee_no", "personelnumarasi": "employee_no", "sicilnumara": "employee_no",
	"username": "username", "kullanici": "username", "kullaniciadi": "username", "samaccountname": "username", "uid": "username", "login": "username", "userid": "username", "osuser": "username",
	"server": "server", "host": "server", "sunucu": "server",
	"dbtype": "db_type", "type": "db_type", "engine": "db_type", "tur": "db_type", "veritabanituru": "db_type",
	"clientip": "client_ip", "ip": "client_ip", "istemciip": "client_ip",
	"name": "name", "person": "name", "personname": "name", "fullname": "name", "displayname": "name", "kisi": "name", "adsoyad": "name",
	"firstname": "first_name", "givenname": "first_name", "first": "first_name", "ad": "first_name", "adi": "first_name", "isim": "first_name",
	"lastname": "last_name", "surname": "last_name", "familyname": "last_name", "soyad": "last_name", "soyadi": "last_name",
	"mail": "mail", "email": "mail", "eposta": "mail", "epostaadresi": "mail", "emailaddress": "mail", "mailadresi": "mail",
	"department": "department", "dept": "department", "bolum": "department", "departman": "department", "birim": "department", "mudurluk": "department",
	"managername": "manager_name", "yoneticiadi": "manager_name",
	"manager": "manager_ref", "yonetici": "manager_ref", "amir": "manager_ref", "managerid": "manager_ref", "manageremployeeid": "manager_ref", "managernumber": "manager_ref",
	"yoneticisicil": "manager_ref", "yoneticisicilno": "manager_ref", "amirsicil": "manager_ref",
	"managermail": "manager_mail", "manageremail": "manager_mail", "yoneticimail": "manager_mail", "yoneticieposta": "manager_mail",
	"kind": "kind", "accounttype": "kind", "accountkind": "kind", "hesaptipi": "kind",
	"note": "note", "notes": "note", "not": "note", "comment": "note",
}

// PeopleTemplateCSV is the people list template (downloadable): the registry number and user name are separate columns; the manager can be a registry number or an e-mail.
const PeopleTemplateCSV = "employee_number;username;first_name;last_name;mail;department;manager\n" +
	"u1042;johndoe;Ayşe;YÄ±lmaz;ayse.yilmaz@example.com;Finance;u0100\n" +
	"u0100;mkaya;Mehmet;Kaya;mehmet.kaya@example.com;Finance;\n"

func headerKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.NewReplacer(" ", "", "_", "", "-", "", "ı", "i", "ş", "s", "ğ", "g", "ü", "u", "ö", "o", "ç", "c").Replace(s)
}

// CSVRow is a parsed row: if Err is set the row is invalid (Account may be partial).
type CSVRow struct {
	Line    int // row number in the file (header 1)
	Account Account
	Err     *ValidationError
	// ManagerRef: the raw value in the manager column (registry number, user name or e-mail); resolveManagers matches it with the people in the file.
	ManagerRef string
}

// resolveManagers resolves the manager reference: if it contains '@' it is an e-mail; otherwise the name and e-mail of the person who has that registry number/user name in the file are taken
// (if not found the value is written as the manager name). An explicitly given manager name/e-mail is not overwritten.
func resolveManagers(rows []CSVRow) {
	people := map[string]Account{}
	for _, r := range rows {
		if r.Err == nil {
			people[strings.ToLower(r.Account.DBUser)] = r.Account
		}
	}
	for i := range rows {
		r := &rows[i]
		ref := strings.TrimSpace(r.ManagerRef)
		if r.Err != nil || ref == "" {
			continue
		}
		a := &r.Account
		if strings.Contains(ref, "@") {
			if a.ManagerMail == "" && ValidMail(ref) {
				a.ManagerMail = ref
			}
			continue
		}
		if m, ok := people[strings.ToLower(ref)]; ok {
			if a.ManagerName == "" {
				a.ManagerName = m.Name
			}
			if a.ManagerMail == "" {
				a.ManagerMail = m.Mail
			}
			continue
		}
		if a.ManagerName == "" {
			a.ManagerName = ref
		}
	}
}

// ParseCSV parses the account directory CSV: the UTF-8 BOM is dropped, the delimiter comma/semicolon/tab is chosen from the header line, quoted fields
// (with a delimiter, double quote, line break inside) are supported. Row errors are written to the row and parsing continues; a file-level error (no header,
// no account column, too large) returns error. The source is marked "csv".
func ParseCSV(data []byte) ([]CSVRow, error) {
	if len(data) > MaxCSVBytes {
		return nil, verr("", "dosya çok büyük (en çok 4 MB)", "the file is too large (4 MB at most)")
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, verr("", "dosya boş", "the file is empty")
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = detectDelimiter(data)
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	head, err := r.Read()
	if err != nil {
		return nil, verr("", "başlık satırı okunamadı", "the header row could not be read")
	}
	idx := map[string]int{}
	for i, h := range head {
		if f, ok := csvAliases[headerKey(h)]; ok {
			if _, dup := idx[f]; !dup {
				idx[f] = i
			}
		}
	}
	_, hasUser := idx["db_user"]
	_, hasEmp := idx["employee_no"]
	_, hasUN := idx["username"]
	if !hasUser && !hasEmp && !hasUN {
		return nil, verr("", "başlıkta hesap, sicil ya da kullanıcı adı sütunu yok", "the header has no account, employee number or username column")
	}
	var rows []CSVRow
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		line, _ := r.FieldPos(0)
		if err != nil {
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				line = pe.StartLine
			}
			rows = append(rows, CSVRow{Line: line, Err: &ValidationError{TR: "satır okunamadı (tırnak hatası)", EN: "the row could not be read (quote error)"}})
			if len(rows) > MaxCSVRows {
				return nil, tooManyRows()
			}
			continue
		}
		if blank(rec) {
			continue
		}
		get := func(f string) string {
			if i, ok := idx[f]; ok && i < len(rec) {
				return unprefix(rec[i])
			}
			return ""
		}
		rows = append(rows, recordRows(line, SourceCSV, get)...)
		if len(rows) > MaxCSVRows {
			return nil, tooManyRows()
		}
	}
	resolveManagers(rows)
	if len(rows) == 0 {
		return nil, verr("", "dosyada veri satırı yok", "the file has no data rows")
	}
	return rows, nil
}

func tooManyRows() error {
	return verr("", "en çok 5000 satır alınır", "at most 5000 rows are accepted")
}

func blank(rec []string) bool {
	for _, f := range rec {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}

func detectDelimiter(data []byte) rune {
	line := data
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		line = data[:i]
	}
	best, n := ',', 0
	for _, d := range []rune{',', ';', '\t'} {
		if c := bytes.Count(line, []byte(string(d))); c > n {
			best, n = d, c
		}
	}
	return best
}

// WriteCSV writes the records in the export format (UTF-8 with BOM: so that Excel opens Turkish characters correctly). Against formula injection
// an apostrophe is put in front of cells that start with '=', '+', '-', '@'.
func WriteCSV(w io.Writer, accounts []Account) error {
	if _, err := w.Write([]byte("\xef\xbb\xbf")); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(CSVHeader); err != nil {
		return err
	}
	for _, a := range accounts {
		rec := []string{a.DBUser, a.Server, a.DBType, a.ClientIP, a.Name, a.Mail, a.Department, a.ManagerName, a.ManagerMail, a.Kind, a.Note}
		for i := range rec {
			rec[i] = csvSafe(rec[i])
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// unprefix undoes the apostrophe that WriteCSV added (so that a file that is exported and imported again stays the same).
func unprefix(s string) string {
	if len(s) > 1 && s[0] == '\'' && strings.ContainsRune("=+-@\t\r", rune(s[1])) {
		return s[1:]
	}
	return s
}

// recordRows builds the account rows from a record (a CSV row or a database result row): each identity (account, registry number, user name) is a separate row
// pointing to the same person. get gives the value from the field name (db_user, employee_no, username, name, first_name, ...).
func recordRows(line int, src string, get func(f string) string) []CSVRow {
	var rows []CSVRow
	base := Account{Server: get("server"), DBType: get("db_type"), ClientIP: get("client_ip"), Name: get("name"), Mail: get("mail"),
		Department: get("department"), ManagerName: get("manager_name"), ManagerMail: get("manager_mail"), Kind: get("kind"), Note: get("note"), Source: src}
	if base.Name == "" {
		base.Name = strings.TrimSpace(get("first_name") + " " + get("last_name"))
	}
	ref := get("manager_ref")
	// Each identity (account, registry number, user name) is a separate row pointing to the same person; the same value once.
	var ids []string
	seenID := map[string]bool{}
	for _, f := range []string{"db_user", "employee_no", "username"} {
		if v := strings.TrimSpace(get(f)); v != "" && !seenID[strings.ToLower(v)] {
			seenID[strings.ToLower(v)] = true
			ids = append(ids, v)
		}
	}
	if len(ids) == 0 {
		ids = []string{""} // account name missing: Normalize gives a row error
	}
	for _, id := range ids {
		a := base
		a.DBUser = id
		row := CSVRow{Line: line, ManagerRef: ref}
		if err := Normalize(&a); err != nil {
			var ve *ValidationError
			if errors.As(err, &ve) {
				row.Err = ve
			}
		}
		row.Account = a
		rows = append(rows, row)
	}
	return rows
}
