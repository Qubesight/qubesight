// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

// Notification templates (Settings -> Notifications -> Notification templates): the subject, the HTML and plain-text body of the alarm e-mail, and the MSG part of the outgoing
// syslog message can be changed by the administrator with a Go template. An empty template means the built-in view.
//
// Security and robustness:
//   - The HTML body is processed with html/template: every value is escaped according to its context (SQL in field values, a user name, etc. cannot
//     inject HTML). The built-in body can be embedded safely with .DefaultHTML.
//   - A template sees only the data and functions in this file; there is no file, network or environment variable access.
//   - The output size is limited; if a template errors or produces empty output that part is sent in the built-in form -- an alarm is not lost
//     because of a template error (the error shows up in the send record and in validation at save time).
//   - The syslog header (PRI, time, host, application, MSGID) and SD stay standard; the template produces only the MSG, and the output is reduced to a single line.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	htmltpl "html/template"
	"sort"
	"strings"
	texttpl "text/template"
	"text/template/parse"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/humantime"
)

// Template size limits.
const (
	TemplateMaxSource = 64 << 10 // source text of a single template
	maxSubjectOut     = 400
	maxTextOut        = 256 << 10
	maxHTMLOut        = 512 << 10
	maxSyslogOut      = 16 << 10
	// templateValidateBudget: the time allowed for trying with sample notifications at save time; a template that exceeds it (e.g. large nested loops) is rejected.
	templateValidateBudget = 2 * time.Second
)

// Template part names (error and preview keys).
const (
	TplMailSubject = "mail_subject"
	TplMailHTML    = "mail_html"
	TplMailText    = "mail_text"
	TplSyslog      = "syslog"
)

// TemplateSet is the customized notification templates; an empty field means the built-in form.
type TemplateSet struct {
	MailSubject string `json:"mail_subject"`
	MailHTML    string `json:"mail_html"`
	MailText    string `json:"mail_text"`
	Syslog      string `json:"syslog"`
	// SyslogNoSD writes "-" instead of the structured data (SD) in the syslog line (for receivers that parse only the MSG).
	SyslogNoSD bool `json:"syslog_no_sd"`
}

// Normalize trims leading/trailing whitespace of the templates (a template consisting only of whitespace is empty, i.e. counts as built-in).
func (t TemplateSet) Normalize() TemplateSet {
	t.MailSubject = strings.TrimSpace(t.MailSubject)
	t.MailHTML = strings.TrimSpace(t.MailHTML)
	t.MailText = strings.TrimSpace(t.MailText)
	t.Syslog = strings.TrimSpace(t.Syslog)
	return t
}

// HasMail / HasSyslog: is there at least one custom template for the channel.
func (t TemplateSet) HasMail() bool {
	return t.MailSubject != "" || t.MailHTML != "" || t.MailText != ""
}
func (t TemplateSet) HasSyslog() bool { return t.Syslog != "" || t.SyslogNoSD }

// TemplateField is a field that appears in the template. Key is the field's language-independent (Turkish) name; Name/Value are in the send language.
type TemplateField struct {
	Key   string
	Name  string
	Value string
}

// TemplateData is the data the templates see. The detailed variable list is in TemplateVariables (the UI and the API documentation read it from there).
type TemplateData struct {
	Kind           string
	Severity       string
	SeverityLabel  string
	Status         string
	Title          string
	Summary        string
	Fields         []TemplateField
	SQL            string
	RuleID         string
	AlertID        int64
	MsgID          string
	Time           time.Time
	TimeUTC        string
	Link           string
	Actions        []Action
	Lang           string
	English        bool
	Test           bool
	Resolved       bool
	Hostname       string
	Reference      string
	SyslogSeverity int
	CEFSeverity    int
	// DefaultSyslog is the built-in syslog MSG (text or CEF body depending on the channel format); it is set only in the syslog template.
	DefaultSyslog string

	loc Notification
}

func newTemplateData(n Notification) TemplateData {
	loc := n.Localize(n.Lang)
	d := TemplateData{
		Kind: n.Kind, Severity: strings.ToLower(n.Severity), SeverityLabel: sevLabel(n.Severity, loc.english()),
		Title: loc.Title, Summary: loc.Summary, SQL: n.RawSQL, RuleID: n.RuleID, AlertID: n.AlertID, MsgID: n.MsgID,
		Time: n.Time.UTC(), Link: n.Link, Actions: loc.LiveActions(), Lang: loc.Lang, English: loc.english(), Test: n.Test,
		Resolved: n.Resolved, Hostname: n.Hostname, Reference: n.Reference,
		SyslogSeverity: SyslogSeverity(n.Severity), CEFSeverity: CEFSeverity(n.Severity), loc: loc,
	}
	if d.Lang == "" {
		d.Lang = LangTR
	}
	// The title of a simulated alarm starts with "[TEST] "; since the template also writes the status with {{.Status}}, the prefix is taken from the title and
	// the notification is treated as a test (so that the subject does not read "[TEST] ... [TEST] ..." twice).
	if rest, ok := strings.CutPrefix(d.Title, "[TEST] "); ok {
		d.Title, d.Test = rest, true
	}
	if !n.Time.IsZero() {
		d.TimeUTC = humantime.DateTimeSec(n.Time.UTC(), loc.humanLang()) + " UTC"
	}
	d.Fields = make([]TemplateField, len(loc.Fields))
	for i, f := range loc.Fields {
		d.Fields[i] = TemplateField{Key: n.Fields[i].Name, Name: f.Name, Value: f.Value}
	}
	en := d.English
	switch {
	case d.Test:
		d.Status = "TEST"
	case n.Resolved:
		d.Status = map[bool]string{false: "ÇÖZÜLDÜ", true: "RESOLVED"}[en]
	case n.Kind == "audit":
		d.Status = map[bool]string{false: "DENETİM", true: "AUDIT"}[en]
	case n.Kind == "report":
		d.Status = map[bool]string{false: "RAPOR", true: "REPORT"}[en]
	default:
		d.Status = map[bool]string{false: "ALARM", true: "ALERT"}[en]
	}
	return d
}

// Field is the value of the field given by name (the language-independent Turkish key or the name in the send language; case-insensitive); empty if absent.
func (d TemplateData) Field(name string) string {
	for _, f := range d.Fields {
		if strings.EqualFold(f.Key, name) || strings.EqualFold(f.Name, name) {
			return f.Value
		}
	}
	return ""
}

// HasField: does the field exist and is it non-empty.
func (d TemplateData) HasField(name string) bool { return strings.TrimSpace(d.Field(name)) != "" }

// KV gives the fields as key="value" pairs (key: the letters/digits-only form of the name in the send language -- IstemciIP in Turkish,
// ClientIP in English; " and \ are escaped). In Turkish sends the keys are the same as before 2.0.107.
func (d TemplateData) KV() string {
	parts := make([]string, 0, len(d.Fields))
	for _, f := range d.Fields {
		parts = append(parts, cefKey(f.Name)+`="`+strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(oneLine(f.Value))+`"`)
	}
	return strings.Join(parts, " ")
}

// CEFExt gives the fields as a CEF extension (key=value, CEF-escaped).
func (d TemplateData) CEFExt() string {
	keys := make([]string, 0, len(d.Fields))
	vals := map[string]string{}
	for _, f := range d.Fields {
		k := cefKey(f.Name) // name in the send language (in Turkish the same as before)
		if _, dup := vals[k]; !dup {
			keys = append(keys, k)
		}
		vals[k] = f.Value
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+cefEscapeExt(vals[k]))
	}
	return strings.Join(parts, " ")
}

// JSON gives the essence of the notification as single-line JSON (for SIEMs that expect JSON). The "fields" keys are the names in the send
// language ("İstemci IP" in Turkish, "Client IP" in English).
func (d TemplateData) JSON() string {
	fields := map[string]string{}
	for _, f := range d.Fields {
		fields[f.Name] = f.Value
	}
	m := map[string]any{"status": d.Status, "severity": d.Severity, "title": d.Title, "summary": d.Summary, "rule_id": d.RuleID,
		"alert_id": d.AlertID, "time": d.Time.Format(time.RFC3339), "fields": fields, "kind": d.Kind, "test": d.Test, "resolved": d.Resolved}
	if d.SQL != "" {
		m["sql"] = d.SQL
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// DefaultSubject / DefaultText / DefaultHTML: the built-in e-mail parts (a template can wrap them: "[ACME] {{.DefaultSubject}}").
func (d TemplateData) DefaultSubject() string     { return d.loc.Subject() }
func (d TemplateData) DefaultText() string        { return d.loc.PlainText() }
func (d TemplateData) DefaultHTML() htmltpl.HTML  { return htmltpl.HTML(d.loc.HTML()) }   //nolint:gosec // yerleşik gövde kendi değerlerini kaçışlar
func (d TemplateData) SQLHTML() htmltpl.HTML      { return htmltpl.HTML(sqlHTML(d.SQL)) } //nolint:gosec // sqlHTML kaçışlar
func (d TemplateData) SeverityColor() htmltpl.CSS { return htmltpl.CSS(sevColor(d.Severity)) }
func (d TemplateData) SeverityTint() htmltpl.CSS  { return htmltpl.CSS(sevTint(d.Severity)) }

var templateFuncs = map[string]any{
	"upper":    strings.ToUpper,
	"lower":    strings.ToLower,
	"trim":     strings.TrimSpace,
	"contains": strings.Contains,
	"replace":  func(old, repl, s string) string { return strings.ReplaceAll(s, old, repl) },
	"default": func(def string, s string) string {
		if strings.TrimSpace(s) == "" {
			return def
		}
		return s
	},
	"trunc": func(n int, s string) string {
		if n <= 0 || utf8.RuneCountInString(s) <= n {
			return s
		}
		return string([]rune(s)[:n]) + "…"
	},
	"join":    func(sep string, xs []string) string { return strings.Join(xs, sep) },
	"oneline": oneLine,
	"cef":     cefEscapeExt,
	"cefh":    cefEscapeHeader,
	"sd":      sdEscape,
	"leef": func(s string) string {
		return strings.NewReplacer("\t", " ", "\r", " ", "\n", " ", "|", "/").Replace(s)
	},
	"json": func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(b)
	},
	"date": func(layout string, t time.Time) string { return t.UTC().Format(layout) },
}

// TemplateError is the error of a template part.
type TemplateError struct {
	Part string `json:"part"`
	Msg  string `json:"error"`
}

func (e *TemplateError) Error() string { return e.Part + ": " + e.Msg }

var errTemplateTooLarge = errors.New("şablon çıktısı sınırı aştı")

type limitBuf struct {
	bytes.Buffer
	limit int
}

func (w *limitBuf) Write(p []byte) (int, error) {
	if w.Len()+len(p) > w.limit {
		return 0, errTemplateTooLarge
	}
	return w.Buffer.Write(p)
}

func checkSource(part, src string) error {
	if len(src) > TemplateMaxSource {
		return &TemplateError{Part: part, Msg: fmt.Sprintf("şablon en fazla %d KB olabilir", TemplateMaxSource>>10)}
	}
	return nil
}

// funcsFor are the language-specific functions: in Turkish upper/lower apply the Turkish letter rule (Bilgi -> BİLGİ, IŞIK -> ışık).
func funcsFor(lang string) map[string]any {
	if lang == LangEN {
		return templateFuncs
	}
	m := make(map[string]any, len(templateFuncs))
	for k, v := range templateFuncs {
		m[k] = v
	}
	m["upper"] = func(s string) string { return strings.ToUpperSpecial(unicode.TurkishCase, s) }
	m["lower"] = func(s string) string { return strings.ToLowerSpecial(unicode.TurkishCase, s) }
	return m
}

// Template execution has no time limit and cannot be stopped (text/template does not support cancellation); an output limit is also useless against a loop that produces no output.
// So the cost is bounded from the structure before execution (SEC-05 #6): at most maxTemplateRangeDepth nested ranges, a range over a constant number at most
// maxTemplateRangeCount rounds, no {{define}}/{{template}}/{{block}} (recursion). A sample notification has at most a few dozen fields: 3 levels is already
// hundreds of thousands of steps; real templates make do with 1-2 levels.
const (
	maxTemplateRangeDepth = 3
	maxTemplateRangeCount = 1000
)

func checkTemplateCost(part string, tree *parse.Tree, assoc int) error {
	bad := func(msg string) error { return &TemplateError{Part: part, Msg: msg} }
	if assoc > 1 {
		return bad("{{define}} ve {{block}} kullanılamaz")
	}
	if tree == nil || tree.Root == nil {
		return nil
	}
	var walk func(n parse.Node, depth int) error
	walkList := func(l *parse.ListNode, depth int) error {
		if l == nil {
			return nil
		}
		for _, c := range l.Nodes {
			if err := walk(c, depth); err != nil {
				return err
			}
		}
		return nil
	}
	walk = func(n parse.Node, depth int) error {
		switch x := n.(type) {
		case *parse.ListNode:
			return walkList(x, depth)
		case *parse.TemplateNode:
			return bad("{{template}} kullanılamaz")
		case *parse.RangeNode:
			if depth+1 > maxTemplateRangeDepth {
				return bad(fmt.Sprintf("en çok %d iç içe {{range}} kullanılabilir", maxTemplateRangeDepth))
			}
			if x.Pipe != nil {
				for _, c := range x.Pipe.Cmds {
					for _, a := range c.Args {
						if num, ok := a.(*parse.NumberNode); ok && (!num.IsInt || num.Int64 > maxTemplateRangeCount || num.Int64 < 0) {
							return bad(fmt.Sprintf("sabit sayıyla {{range}} en çok %d tur olabilir", maxTemplateRangeCount))
						}
					}
				}
			}
			if err := walkList(x.List, depth+1); err != nil {
				return err
			}
			return walkList(x.ElseList, depth)
		case *parse.IfNode:
			if err := walkList(x.List, depth); err != nil {
				return err
			}
			return walkList(x.ElseList, depth)
		case *parse.WithNode:
			if err := walkList(x.List, depth); err != nil {
				return err
			}
			return walkList(x.ElseList, depth)
		}
		return nil
	}
	return walk(tree.Root, 0)
}

func execText(part, src string, data TemplateData, limit int) (string, error) {
	if err := checkSource(part, src); err != nil {
		return "", err
	}
	t, err := texttpl.New(part).Funcs(funcsFor(data.Lang)).Parse(src)
	if err != nil {
		return "", &TemplateError{Part: part, Msg: err.Error()}
	}
	if err := checkTemplateCost(part, t.Tree, len(t.Templates())); err != nil {
		return "", err
	}
	w := &limitBuf{limit: limit}
	if err := t.Execute(w, data); err != nil {
		return "", &TemplateError{Part: part, Msg: err.Error()}
	}
	return w.String(), nil
}

func execHTML(part, src string, data TemplateData, limit int) (string, error) {
	if err := checkSource(part, src); err != nil {
		return "", err
	}
	t, err := htmltpl.New(part).Funcs(funcsFor(data.Lang)).Parse(src)
	if err != nil {
		return "", &TemplateError{Part: part, Msg: err.Error()}
	}
	if err := checkTemplateCost(part, t.Tree, len(t.Templates())); err != nil {
		return "", err
	}
	w := &limitBuf{limit: limit}
	if err := t.Execute(w, data); err != nil {
		return "", &TemplateError{Part: part, Msg: err.Error()}
	}
	return w.String(), nil
}

// MailParts are the subject and bodies of the e-mail to be sent; Errors are the errors of the parts that fell back to the built-in form.
type MailParts struct {
	Subject string
	Text    string
	HTML    string
	Errors  []error
}

// RenderMail produces the e-mail with the templates. n is an unlocalized notification (Lang is set); a faulty/empty part is filled with the built-in form.
func (t TemplateSet) RenderMail(n Notification) MailParts {
	loc := n.Localize(n.Lang)
	out := MailParts{Subject: loc.Subject(), Text: loc.PlainText(), HTML: loc.HTML()}
	if !t.HasMail() {
		return out
	}
	d := newTemplateData(n)
	if t.MailSubject != "" {
		s, err := execText(TplMailSubject, t.MailSubject, d, maxSubjectOut*4)
		s = strings.TrimSpace(oneLine(s))
		if err == nil && s == "" {
			err = &TemplateError{Part: TplMailSubject, Msg: "şablon boş konu üretti"}
		}
		if err != nil {
			out.Errors = append(out.Errors, err)
		} else {
			if utf8.RuneCountInString(s) > maxSubjectOut {
				s = string([]rune(s)[:maxSubjectOut])
			}
			out.Subject = s
		}
	}
	if t.MailHTML != "" {
		s, err := execHTML(TplMailHTML, t.MailHTML, d, maxHTMLOut)
		if err == nil && strings.TrimSpace(s) == "" {
			err = &TemplateError{Part: TplMailHTML, Msg: "şablon boş gövde üretti"}
		}
		if err != nil {
			out.Errors = append(out.Errors, err)
		} else {
			out.HTML = s
		}
	}
	if t.MailText != "" {
		s, err := execText(TplMailText, t.MailText, d, maxTextOut)
		if err == nil && strings.TrimSpace(s) == "" {
			err = &TemplateError{Part: TplMailText, Msg: "şablon boş metin üretti"}
		}
		if err != nil {
			out.Errors = append(out.Errors, err)
		} else {
			out.Text = s
		}
	}
	return out
}

// RenderSyslog produces the notification's syslog message: if there is a template the MSG comes from it (if faulty/empty the built-in MSG stays and the error is returned).
func (t TemplateSet) RenderSyslog(n Notification, cfg SyslogConfig) (SyslogMessage, error) {
	m := n.ToSyslog("")
	m.NoSD = t.SyslogNoSD
	if t.Syslog == "" {
		return m, nil
	}
	d := newTemplateData(n)
	d.DefaultSyslog = SyslogBody(cfg, m)
	s, err := execText(TplSyslog, t.Syslog, d, maxSyslogOut)
	s = strings.TrimSpace(oneLine(s))
	if err == nil && s == "" {
		err = &TemplateError{Part: TplSyslog, Msg: "şablon boş mesaj üretti"}
	}
	if err != nil {
		m.NoSD = false // fell back to the built-in form: the SD goes in its built-in form too
		return m, err
	}
	m.Body = s
	return m, nil
}

// Validate tries the templates with sample notifications (alarm, resolved, test, audit; Turkish and English; rfc5424 and cef). A parse or
// execution error, empty output, exceeding the limit or exceeding the time (templateValidateBudget) is returned as an error.
func (t TemplateSet) Validate() []TemplateError {
	t = t.Normalize()
	var pre []TemplateError
	for _, part := range []string{TplMailSubject, TplMailHTML, TplMailText, TplSyslog} {
		src := map[string]string{TplMailSubject: t.MailSubject, TplMailHTML: t.MailHTML, TplMailText: t.MailText, TplSyslog: t.Syslog}[part]
		if err := checkSource(part, src); err != nil {
			pre = append(pre, *err.(*TemplateError))
		}
	}
	if len(pre) > 0 {
		return pre
	}
	result := make(chan []TemplateError, 1)
	go func() {
		var errs []TemplateError
		seen := map[string]bool{}
		add := func(err error) {
			var te *TemplateError
			if errors.As(err, &te) && !seen[te.Part] {
				seen[te.Part] = true
				errs = append(errs, *te)
			}
		}
		for _, n := range SampleNotifications() {
			for _, lang := range []string{LangTR, LangEN} {
				n.Lang = lang
				for _, e := range t.RenderMail(n).Errors {
					add(e)
				}
				for _, cfg := range []SyslogConfig{{Format: "rfc5424"}, {Format: "cef"}} {
					if _, err := t.RenderSyslog(n, cfg); err != nil {
						add(err)
					}
				}
			}
		}
		sort.Slice(errs, func(i, j int) bool { return errs[i].Part < errs[j].Part })
		result <- errs
	}()
	select {
	case errs := <-result:
		return errs
	case <-time.After(templateValidateBudget):
		return []TemplateError{{Part: "all", Msg: fmt.Sprintf("şablonlar örnek bildirimlerde %s içinde bitmedi (iç içe döngüleri azaltın)", templateValidateBudget)}}
	}
}

// SampleNotification is a realistic sensitive-data alarm for preview and validation (including SQL).
func SampleNotification() Notification {
	return Notification{
		Kind: "alert", Severity: SeverityHigh, RuleID: "sensitive-update", AlertID: 197933, MsgID: "OBJECT_OP",
		Time:      time.Date(2026, 11, 9, 13, 15, 2, 0, time.UTC),
		Title:     "Hassas nesnede UPDATE: PAGILA.public.customer",
		TitleEN:   "UPDATE on a sensitive object: PAGILA.public.customer",
		Summary:   "1 kullanıcı PAGILA.public.customer nesnesinde 1 kez UPDATE yürüttü (PII).",
		SummaryEN: "1 user ran UPDATE 1 time on PAGILA.public.customer (PII).",
		RawSQL:    "UPDATE public.customer c SET email = lower(c.email) WHERE c.customer_id = 42",
		Fields: []Field{
			{Name: "Nesne", NameEN: "Object", Value: "PAGILA.public.customer"},
			{Name: "İşlem", NameEN: "Operation", Value: "UPDATE"},
			{Name: "Hassasiyet", NameEN: "Sensitivity", Value: "high PII"},
			{Name: "Kullanıcılar", NameEN: "Users", Value: "POSTGRES (SUPER USER) (1)"},
			{Name: "Varlık", NameEN: "Asset", Value: "192.0.2.128 (POSTGRESQL)"},
			{Name: "Kapsam", NameEN: "Scope", Value: "Sınıf – Kişisel veri (PII), Düzenleme – KVKK", ValueEN: "Class – Personal data (PII), Regulation – KVKK"},
			{Name: "Kural", NameEN: "Rule", Value: "Hassas tabloda UPDATE", ValueEN: "UPDATE on a sensitive table"},
			{Name: "Kategori", NameEN: "Category", Value: "data_activity"},
			{Name: "Yürütme", NameEN: "Executions", Value: "1"},
			{Name: "İstemci IP", NameEN: "Client IP", Value: "192.0.2.128"},
			{Name: "Düzenleme", NameEN: "Regulation", Value: "KVKK Md.12, GDPR Art.32", ValueEN: "KVKK Art.12, GDPR Art.32"},
		},
	}
}

// SampleNotifications are the samples tried in validation: alarm, resolved, test and audit event (few fields, no SQL).
func SampleNotifications() []Notification {
	a := SampleNotification()
	r := SampleNotification()
	r.Resolved = true
	r.RawSQL = ""
	tst := SampleNotification()
	tst.Test, tst.Kind = true, "test"
	au := Notification{Kind: "audit", Severity: SeverityInfo, MsgID: "AUTH_LOGIN", Time: a.Time, Title: "Oturum açıldı", TitleEN: "Signed in",
		Fields: []Field{{Name: "Kullanıcı", NameEN: "User", Value: "admin"}, {Name: "Sonuç", NameEN: "Result", Value: "success"}}}
	return []Notification{a, r, tst, au}
}

// TemplateVariable is the documentation of a variable or function usable in templates (the help list in the UI).
type TemplateVariable struct {
	Name    string `json:"name"`
	Desc    string `json:"desc"`
	DescEN  string `json:"desc_en"`
	Example string `json:"example,omitempty"`
}

// TemplateVariables are the template variables and functions.
func TemplateVariables() []TemplateVariable {
	return []TemplateVariable{
		{"{{.Title}}", "Başlık (gönderim dilinde)", "Title (in the notification language)", ""},
		{"{{.Summary}}", "Özet cümlesi", "Summary sentence", ""},
		{"{{.Severity}} / {{.SeverityLabel}}", "Önem: critical|high|medium|low|info / okunur ad (Yüksek)", "Severity: critical|high|medium|low|info / display name (High)", ""},
		{"{{.Status}}", "ALARM, ÇÖZÜLDÜ, TEST, DENETİM (İngilizcede ALERT, RESOLVED, TEST, AUDIT)", "ALERT, RESOLVED, TEST, AUDIT (Turkish when the language is Turkish)", ""},
		{"{{.Field \"Nesne\"}}", "Alan değeri; ad Türkçe anahtar ya da gönderim dilindeki ad olabilir (Nesne, İşlem, Kullanıcılar, Varlık, Hassasiyet, Kapsam, Grup, Düzenleme, İstemci IP…)", "Field value; the name may be the Turkish key or the name in the notification language (Object, Operation, Users, Asset, Sensitivity, Scope…)", ""},
		{"{{.Field \"Rapor alarmı\"}} {{.Field \"Rapor\"}} {{.Field \"Koşul\"}} {{.Field \"Zaman aralığı\"}} {{.Field \"Satır sayısı\"}} {{.Field \"Satır 1\"}}", "Rapor alarmı (Alarmlar → Rapor alarmları) alanları: alarm adı, rapor, koşul, değerlendirilen aralık, satır sayısı ve ilk satırlar (Satır 1, Satır 2…). \"Raporu aç\" düğmesi {{range .Actions}} içinde gelir (kind open_report)", "Report alert (Alerts → Report alerts) fields: alert name, report, condition, evaluated window, row count and the first rows (Row 1, Row 2…). The \"Open report\" button comes in {{range .Actions}} (kind open_report); names may be the Turkish key or the English name", ""},
		{"{{range .Fields}}{{.Name}}: {{.Value}}{{end}}", "Bütün alanlar (Key: dilden bağımsız ad)", "All fields (Key: language-independent name)", ""},
		{"{{.SQL}} / {{.SQLHTML}}", "Çalışan SQL (kanal ya da kural SQL eklemeye izin veriyorsa; yoksa boş) / e-posta için biçimli hali", "Executed SQL (when the channel or rule includes SQL; otherwise empty) / formatted for email", ""},
		{"{{.RuleID}} {{.AlertID}} {{.MsgID}}", "Kural kimliği, alarm numarası, olay türü", "Rule id, alert number, event type", ""},
		{"{{.TimeUTC}} / {{date \"2006-01-02 15:04\" .Time}}", "Olay zamanı (UTC)", "Event time (UTC)", ""},
		{"{{.Link}} / {{range .Actions}}{{.Label}} {{.URL}}{{end}}", "QubeSight bağlantısı ve eylem düğmeleri (varsa)", "QubeSight link and action buttons (if any)", ""},
		{"{{.Test}} {{.Resolved}} {{.English}} {{.Kind}}", "Sınama mı, çözüldü mü, dil İngilizce mi, tür (alert|test|audit)", "Is test, is resolved, is English, kind (alert|test|audit)", ""},
		{"{{.DefaultSubject}} {{.DefaultHTML}} {{.DefaultText}}", "Yerleşik e-posta parçaları (sarmak için)", "Built-in email parts (to wrap them)", "[ACME] {{.DefaultSubject}}"},
		{"{{.SeverityColor}} {{.SeverityTint}}", "Önem rengi (HTML stilinde)", "Severity colour (for HTML styles)", ""},
		{"{{.DefaultSyslog}}", "Yerleşik syslog mesajı (kanal biçimine göre metin ya da CEF)", "Built-in syslog message (text or CEF, by channel format)", ""},
		{"{{.KV}} {{.CEFExt}} {{.JSON}}", "Alanlar anahtar=\"değer\" / CEF uzantısı / tek satır JSON; anahtarlar bildirim dilindeki addan (Türkçe: IstemciIP, İngilizce: ClientIP)", "Fields as key=\"value\" / CEF extension / one-line JSON; keys come from the name in the notification language (English: ClientIP, Turkish: IstemciIP)", ""},
		{"{{.SyslogSeverity}} {{.CEFSeverity}}", "Syslog (0–7) ve CEF (0–10) önem sayısı", "Syslog (0–7) and CEF (0–10) severity number", ""},
		{"upper lower trim trunc default replace contains join", "Metin işlevleri: {{trunc 80 .Title}}, {{default \"-\" (.Field \"Grup\")}}", "Text functions: {{trunc 80 .Title}}, {{default \"-\" (.Field \"Group\")}}", ""},
		{"cef cefh sd leef json oneline date", "Kaçışlama: CEF uzantısı/başlığı, RFC 5424 SD, LEEF, JSON; tek satır; tarih", "Escaping: CEF extension/header, RFC 5424 SD, LEEF, JSON; single line; date", ""},
	}
}
