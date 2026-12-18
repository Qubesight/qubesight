// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"fmt"
	"html"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
)

// Severities (the QubeSight alarm scale).
const (
	SeverityInfo     = "info"
	SeverityLow      = "low"
	SeverityMedium   = "medium"
	SeverityHigh     = "high"
	SeverityCritical = "critical"
)

// SeverityRank is for comparing severities.
func SeverityRank(s string) int {
	switch strings.ToLower(s) {
	case SeverityCritical:
		return 4
	case SeverityHigh:
		return 3
	case SeverityMedium:
		return 2
	case SeverityLow:
		return 1
	}
	return 0
}

// SyslogSeverity converts the QubeSight severity to a syslog severity.
func SyslogSeverity(s string) int {
	switch strings.ToLower(s) {
	case SeverityCritical:
		return SevCritical
	case SeverityHigh:
		return SevError
	case SeverityMedium:
		return SevWarning
	case SeverityLow:
		return SevNotice
	}
	return SevInfo
}

// CEFSeverity converts to the 0-10 scale.
func CEFSeverity(s string) int {
	switch strings.ToLower(s) {
	case SeverityCritical:
		return 10
	case SeverityHigh:
		return 8
	case SeverityMedium:
		return 5
	case SeverityLow:
		return 3
	}
	return 1
}

// Notification languages (Alarms and Notifications -> Notification -> Notification language). Turkish is the default.
const (
	LangTR = "tr"
	LangEN = "en"
)

// NormalizeLang reduces the language value to "tr" or "en"; an unknown value is Turkish.
func NormalizeLang(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), LangEN) {
		return LangEN
	}
	return LangTR
}

// DefaultLangEnv is the product language chosen by the installation (the web wizard's language or install.sh --language; it reaches the container from .env).
const DefaultLangEnv = "QUBESIGHT_DEFAULT_LANGUAGE"

// DefaultLang is the language chosen by the installation: "tr", "en", or "" if there is no choice (old installation). While the notification language setting has never been saved this language
// is used (2.0.108; previously every new installation started with Turkish notifications).
func DefaultLang() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(DefaultLangEnv))) {
	case LangEN:
		return LangEN
	case LangTR:
		return LangTR
	}
	return ""
}

// Field is a field shown in the notification. NameEN/ValueEN are its English (if empty the Turkish is used; for fields whose value is language-independent
// ValueEN stays empty).
type Field struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	NameEN  string `json:"name_en,omitempty"`
	ValueEN string `json:"value_en,omitempty"`
}

// Action kinds (Action.Kind).
const (
	ActionIgnore  = "ignore"  // "ignore this activity" (opens a confirmation page; the change is confirmed there)
	ActionDismiss = "dismiss" // "keep monitoring" (rejects the suggestion)
	ActionReview  = "review"  // review in QubeSight (requires a session)
)

// Action is an action suggestion the notification carries (e.g. "ignore this activity"). Only Ref (the linked object) is stored in the queue; the link (URL)
// is produced at send time, channel-specific and single-use. Actions with an empty URL are not shown on any channel.
type Action struct {
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	LabelEN string `json:"label_en,omitempty"`
	Style   string `json:"style,omitempty"` // primary | secondary | danger | link
	Ref     string `json:"ref,omitempty"`   // linked object (e.g. the ignore suggestion ID); the mobile app calls the authenticated API with it
	URL     string `json:"url,omitempty"`
}

// Notification is a channel-independent notification; each adapter converts it to its own format.
type Notification struct {
	Kind      string    `json:"kind"` // alert | resolve | test | report | audit
	Severity  string    `json:"severity"`
	Title     string    `json:"title"`
	Summary   string    `json:"summary"`
	Fields    []Field   `json:"fields"`
	Link      string    `json:"link,omitempty"`
	DedupKey  string    `json:"dedup_key,omitempty"`
	Time      time.Time `json:"time"`
	Test      bool      `json:"test,omitempty"`
	RuleID    string    `json:"rule_id,omitempty"`
	AlertID   int64     `json:"alert_id,omitempty"`
	MsgID     string    `json:"msg_id,omitempty"`
	RawSQL    string    `json:"raw_sql,omitempty"` // filled only if the channel has include_sql
	Resolved  bool      `json:"resolved,omitempty"`
	Hostname  string    `json:"hostname,omitempty"`
	Reference string    `json:"reference,omitempty"`
	Actions   []Action  `json:"actions,omitempty"`
	// TitleEN / SummaryEN are the English title and summary (if empty the Turkish is used).
	TitleEN   string `json:"title_en,omitempty"`
	SummaryEN string `json:"summary_en,omitempty"`
	// Lang is the language used at send time (written at send time; empty in the queued record, the record carries both languages).
	Lang string `json:"lang,omitempty"`
}

func orText(en, tr string) string {
	if strings.TrimSpace(en) != "" {
		return en
	}
	return tr
}

// Localize makes the notification ready to be shown in the given language: if English is selected the title, summary, field and action texts are replaced with their English
// (a text with no English stays Turkish). The language is chosen at send time: a record waiting in the queue also goes in the new language when the setting changes.
func (n Notification) Localize(lang string) Notification {
	n.Lang = NormalizeLang(lang)
	if n.Lang != LangEN {
		return n
	}
	n.Title, n.Summary = orText(n.TitleEN, n.Title), orText(n.SummaryEN, n.Summary)
	if len(n.Fields) > 0 {
		fields := make([]Field, len(n.Fields))
		for i, f := range n.Fields {
			f.Name, f.Value = orText(f.NameEN, f.Name), orText(f.ValueEN, f.Value)
			fields[i] = f
		}
		n.Fields = fields
	}
	if len(n.Actions) > 0 {
		acts := make([]Action, len(n.Actions))
		for i, a := range n.Actions {
			a.Label = orText(a.LabelEN, a.Label)
			acts[i] = a
		}
		n.Actions = acts
	}
	return n
}

func (n Notification) english() bool { return n.Lang == LangEN }

// humanLang is the humantime language of the notification ("en" or "tr").
func (n Notification) humanLang() string {
	if n.english() {
		return "en"
	}
	return "tr"
}

// LiveActions are the actions that have a link (URL).
func (n Notification) LiveActions() []Action {
	var out []Action
	for _, a := range n.Actions {
		if strings.TrimSpace(a.URL) != "" && strings.TrimSpace(a.Label) != "" {
			out = append(out, a)
		}
	}
	return out
}

// testTag adds the "[TEST] " prefix to test notifications; if the title already carries this prefix (a simulated alarm) it does not repeat it.
func (n Notification) testTag() string {
	if n.Test && !strings.HasPrefix(n.Title, "[TEST]") {
		return "[TEST] "
	}
	return ""
}

// PlainText is the plain text body.
func (n Notification) PlainText() string {
	var b strings.Builder
	b.WriteString(n.testTag())
	b.WriteString(fmt.Sprintf("%s — %s\n", strings.ToUpper(n.Severity), n.Title))
	if n.Summary != "" {
		b.WriteString("\n" + n.Summary + "\n")
	}
	if len(n.Fields) > 0 {
		b.WriteString("\n")
		for _, f := range n.Fields {
			b.WriteString(fmt.Sprintf("%s: %s\n", f.Name, f.Value))
		}
	}
	if n.RawSQL != "" {
		b.WriteString("\nSQL:\n" + n.RawSQL + "\n")
	}
	if acts := n.LiveActions(); len(acts) > 0 {
		b.WriteString("\n")
		for _, a := range acts {
			b.WriteString(fmt.Sprintf("%s: %s\n", a.Label, a.URL))
		}
	}
	if n.Link != "" {
		b.WriteString("\n" + n.Link + "\n")
	}
	if !n.Time.IsZero() {
		b.WriteString("\n" + humantime.DateTimeSec(n.Time.UTC(), n.humanLang()) + " UTC\n")
	}
	return b.String()
}

func sevColor(s string) string {
	switch strings.ToLower(s) {
	case SeverityCritical:
		return "#b91c1c"
	case SeverityHigh:
		return "#ea580c"
	case SeverityMedium:
		return "#d97706"
	case SeverityLow:
		return "#2563eb"
	}
	return "#64748b"
}

// MailSQLMaxChars is the upper limit of the SQL text the alarm stores (same as api: alertSQLMaxChars); a text of this length counts as truncated.
const MailSQLMaxChars = 8000

// sevTint is the light background color of the severity (the e-mail header band).
func sevTint(s string) string {
	switch strings.ToLower(s) {
	case SeverityCritical:
		return "#fef2f2"
	case SeverityHigh:
		return "#fff7ed"
	case SeverityMedium:
		return "#fffbeb"
	case SeverityLow:
		return "#eff6ff"
	}
	return "#f8fafc"
}

// sevLabel is the readable name of the severity.
func sevLabel(s string, en bool) string {
	tr := map[string]string{SeverityCritical: "Kritik", SeverityHigh: "Yüksek", SeverityMedium: "Orta", SeverityLow: "Düşük", "info": "Bilgi"}
	eng := map[string]string{SeverityCritical: "Critical", SeverityHigh: "High", SeverityMedium: "Medium", SeverityLow: "Low", "info": "Info"}
	k := strings.ToLower(strings.TrimSpace(s))
	if en {
		if v, ok := eng[k]; ok {
			return v
		}
	} else if v, ok := tr[k]; ok {
		return v
	}
	return s
}

// mailCategoryLabel is the readable name of the alarm category code (the code stays in syslog/SIEM; only the e-mail view).
func mailCategoryLabel(code string, en bool) string {
	tr := map[string]string{"data_activity": "Veri hareketi", "authentication": "Kimlik doğrulama", "source_health": "Kaynak sağlığı", "platform": "Platform", "integrity": "Bütünlük", "policy": "Politika"}
	eng := map[string]string{"data_activity": "Data activity", "authentication": "Authentication", "source_health": "Source health", "platform": "Platform", "integrity": "Integrity", "policy": "Policy"}
	if en {
		if v, ok := eng[code]; ok {
			return v
		}
	} else if v, ok := tr[code]; ok {
		return v
	}
	return code
}

// Fields highlighted in the e-mail (the key facts card) and list fields shown as labels (chips); with their Turkish and English names.
var (
	mailKeyFields  = map[string]bool{"Nesne": true, "Object": true, "İşlem": true, "Operation": true, "İşlemler": true, "Operations": true, "Kullanıcı": true, "User": true, "Kullanıcılar": true, "Users": true, "Varlık": true, "Asset": true, "Hassasiyet": true, "Sensitivity": true, "Kapsam": true, "Scope": true}
	mailChipFields = map[string]bool{"Grup": true, "Group": true, "Kapsam": true, "Scope": true, "Düzenleme": true, "Regulation": true, "Regulations": true}
	mailCatFields  = map[string]bool{"Kategori": true, "Category": true}
	mailSensFields = map[string]bool{"Hassasiyet": true, "Sensitivity": true}
)

func mailChip(text, fg, bg, border string) string {
	return fmt.Sprintf(`<span style="display:inline-block;margin:0 4px 4px 0;padding:2px 8px;border-radius:999px;font-size:12px;line-height:18px;color:%s;background:%s;border:1px solid %s;white-space:nowrap">%s</span>`,
		fg, bg, border, html.EscapeString(text))
}

// mailValue is the e-mail view of a field value: list fields as labels, sensitivity as level label + classes, category as readable name.
func (n Notification) mailValue(f Field) string {
	v := strings.TrimSpace(f.Value)
	switch {
	case mailChipFields[f.Name]:
		var b strings.Builder
		for _, part := range strings.Split(v, ", ") {
			if p := strings.TrimSpace(part); p != "" {
				b.WriteString(mailChip(p, "#3730a3", "#eef2ff", "#c7d2fe"))
			}
		}
		return b.String()
	case mailSensFields[f.Name]:
		parts := strings.Fields(v)
		if len(parts) > 0 {
			lvl := strings.ToLower(parts[0])
			if _, ok := map[string]bool{SeverityCritical: true, SeverityHigh: true, SeverityMedium: true, SeverityLow: true}[lvl]; ok {
				var b strings.Builder
				b.WriteString(mailChip(sevLabel(lvl, n.english()), "#ffffff", sevColor(lvl), sevColor(lvl)))
				for _, l := range parts[1:] {
					for _, x := range strings.Split(l, "/") {
						if x = strings.TrimSpace(x); x != "" {
							b.WriteString(mailChip(x, "#0f172a", "#f1f5f9", "#cbd5e1"))
						}
					}
				}
				return b.String()
			}
		}
	case mailCatFields[f.Name]:
		return html.EscapeString(mailCategoryLabel(v, n.english()))
	}
	return html.EscapeString(v)
}

// HTML is the e-mail body: a header band colored by severity, highlighted key facts, details, SQL, actions and a footer.
// All values are escaped; the layout is built with tables and inline styles (e-mail clients do not support external CSS or most modern layouts).
func (n Notification) HTML() string {
	en := n.english()
	tx := func(tr, eng string) string {
		if en {
			return eng
		}
		return tr
	}
	color, tint := sevColor(n.Severity), sevTint(n.Severity)
	var b strings.Builder
	b.WriteString(`<div style="margin:0;padding:24px 12px;background:#f1f5f9;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Arial,sans-serif;color:#0f172a">`)
	b.WriteString(`<table width="100%" cellpadding="0" cellspacing="0" style="max-width:640px;margin:0 auto;border-collapse:separate;background:#ffffff;border:1px solid #e2e8f0;border-radius:12px;overflow:hidden">`)

	// Header band
	b.WriteString(fmt.Sprintf(`<tr><td style="background:%s;border-top:5px solid %s;padding:18px 22px 16px">`, tint, color))
	b.WriteString(fmt.Sprintf(`<div style="font-size:12px;letter-spacing:.04em;color:#64748b;margin-bottom:10px"><b style="color:#4338ca">QubeSight</b> · %s</div>`, html.EscapeString(tx("Güvenlik bildirimi", "Security notification"))))
	status, stFg, stBg := tx("ALARM", "ALERT"), color, "#ffffff"
	if n.Resolved {
		status, stFg, stBg = tx("ÇÖZÜLDÜ", "RESOLVED"), "#ffffff", "#15803d"
	}
	b.WriteString(fmt.Sprintf(`<span style="display:inline-block;padding:3px 10px;border-radius:999px;font-size:12px;font-weight:700;color:#ffffff;background:%s">%s</span> `, color, html.EscapeString(strings.ToUpper(sevLabel(n.Severity, en)))))
	b.WriteString(fmt.Sprintf(`<span style="display:inline-block;padding:2px 10px;border-radius:999px;font-size:12px;font-weight:700;color:%s;background:%s;border:1px solid %s">%s</span>`, stFg, stBg, color, html.EscapeString(status)))
	if n.Test {
		b.WriteString(` <span style="display:inline-block;padding:2px 10px;border-radius:999px;font-size:12px;font-weight:700;color:#475569;background:#e2e8f0">` + tx("SINAMA BİLDİRİMİ", "TEST NOTIFICATION") + `</span>`)
	}
	b.WriteString(fmt.Sprintf(`<div style="font-size:20px;line-height:27px;font-weight:700;margin:12px 0 6px;color:#0f172a;word-break:break-word">%s</div>`, html.EscapeString(n.Title)))
	if n.Summary != "" {
		b.WriteString(fmt.Sprintf(`<div style="font-size:14px;line-height:21px;color:#334155">%s</div>`, html.EscapeString(n.Summary)))
	}
	b.WriteString(`</td></tr>`)

	// Key facts (highlighted fields) and details
	var key, rest []Field
	for _, f := range n.Fields {
		if strings.TrimSpace(f.Value) == "" {
			continue
		}
		if mailKeyFields[f.Name] {
			key = append(key, f)
		} else {
			rest = append(rest, f)
		}
	}
	if len(key) > 0 {
		b.WriteString(`<tr><td style="padding:18px 22px 4px">`)
		b.WriteString(`<table width="100%" cellpadding="0" cellspacing="0" style="border-collapse:separate;border:1px solid #e2e8f0;border-radius:10px;background:#f8fafc">`)
		for i, f := range key {
			border := "border-top:1px solid #e2e8f0;"
			if i == 0 {
				border = ""
			}
			b.WriteString(fmt.Sprintf(`<tr><td style="%spadding:10px 14px;width:34%%;font-size:12px;color:#64748b;vertical-align:top;text-transform:uppercase;letter-spacing:.03em">%s</td><td style="%spadding:10px 14px;font-size:14px;font-weight:600;color:#0f172a;word-break:break-word">%s</td></tr>`,
				border, html.EscapeString(f.Name), border, n.mailValue(f)))
		}
		b.WriteString(`</table></td></tr>`)
	}
	if len(rest) > 0 {
		b.WriteString(fmt.Sprintf(`<tr><td style="padding:16px 22px 4px"><div style="font-size:13px;font-weight:700;color:#334155;margin-bottom:6px">%s</div>`, html.EscapeString(tx("Ayrıntılar", "Details"))))
		b.WriteString(`<table width="100%" cellpadding="0" cellspacing="0" style="border-collapse:collapse;font-size:13px">`)
		for i, f := range rest {
			bg := "#ffffff"
			if i%2 == 1 {
				bg = "#f8fafc"
			}
			b.WriteString(fmt.Sprintf(`<tr style="background:%s"><td style="padding:7px 10px;width:34%%;color:#64748b;vertical-align:top">%s</td><td style="padding:7px 10px;color:#0f172a;word-break:break-word">%s</td></tr>`,
				bg, html.EscapeString(f.Name), n.mailValue(f)))
		}
		b.WriteString(`</table></td></tr>`)
	}
	if n.RawSQL != "" {
		title := tx("Çalışan SQL", "Executed SQL")
		if len([]rune(n.RawSQL)) >= MailSQLMaxChars {
			title += fmt.Sprintf(tx(" (ilk %d karakter)", " (first %d characters)"), MailSQLMaxChars)
		}
		b.WriteString(fmt.Sprintf(`<tr><td style="padding:16px 22px 4px"><div style="font-size:13px;font-weight:700;color:#334155;margin-bottom:6px">%s</div>`, html.EscapeString(title)))
		// Line breaks as <br> and indentation as &nbsp; instead of <pre> + white-space:pre-wrap: Outlook (Windows) does not recognize pre-wrap and would let a long SQL
		// line overflow the e-mail sideways without wrapping at all. This way every client wraps at the spaces; the plain-text part carries the SQL unchanged.
		b.WriteString(`<table width="100%" cellpadding="0" cellspacing="0" style="border-collapse:separate"><tr><td bgcolor="#0f172a" style="background:#0f172a;padding:12px 14px;border-radius:8px">`)
		b.WriteString(fmt.Sprintf(`<div style="margin:0;color:#e2e8f0;font-size:12px;line-height:18px;word-break:break-word;font-family:SFMono-Regular,Menlo,Consolas,'Courier New',monospace">%s</div></td></tr></table></td></tr>`, sqlHTML(n.RawSQL)))
	}
	if acts := n.LiveActions(); len(acts) > 0 {
		// Buttons are table cells: most e-mail clients preserve the padding/background on an <a> only this way.
		b.WriteString(`<tr><td style="padding:16px 22px 0"><table role="presentation" style="border-collapse:separate;border-spacing:0 0;margin:0"><tr>`)
		for _, a := range acts {
			bg, fg, border := "#2563eb", "#ffffff", "#2563eb"
			switch a.Style {
			case "secondary":
				bg, fg, border = "#ffffff", "#0f172a", "#cbd5e1"
			case "danger":
				bg, fg, border = "#b91c1c", "#ffffff", "#b91c1c"
			case "link":
				bg, fg, border = "#ffffff", "#2563eb", "#ffffff"
			}
			b.WriteString(fmt.Sprintf(`<td style="padding:0 8px 8px 0"><a href="%s" style="display:inline-block;padding:10px 18px;border-radius:8px;background:%s;color:%s;border:1px solid %s;text-decoration:none;font-weight:600;font-size:14px">%s</a></td>`,
				html.EscapeString(a.URL), bg, fg, border, html.EscapeString(a.Label)))
		}
		b.WriteString(`</tr></table></td></tr>`)
	}
	if n.Link != "" {
		b.WriteString(fmt.Sprintf(`<tr><td style="padding:16px 22px 0"><a href="%s" style="display:inline-block;padding:10px 18px;border-radius:8px;background:#4338ca;color:#ffffff;border:1px solid #4338ca;text-decoration:none;font-weight:600;font-size:14px">%s →</a>`,
			html.EscapeString(n.Link), html.EscapeString(tx("QubeSight'ta incele", "Open in QubeSight"))))
		b.WriteString(fmt.Sprintf(`<div style="font-size:11px;color:#94a3b8;margin-top:6px;word-break:break-all">%s</div></td></tr>`, html.EscapeString(n.Link)))
	}

	// Alt bilgi
	var meta []string
	if n.AlertID > 0 {
		meta = append(meta, fmt.Sprintf("%s #%d", tx("Alarm", "Alert"), n.AlertID))
	}
	if n.RuleID != "" {
		meta = append(meta, tx("Kural", "Rule")+": "+n.RuleID)
	}
	if !n.Time.IsZero() {
		meta = append(meta, humantime.DateTimeSec(n.Time.UTC(), n.humanLang())+" UTC")
	}
	if n.Hostname != "" {
		meta = append(meta, n.Hostname)
	}
	b.WriteString(`<tr><td style="padding:18px 22px 20px">`)
	b.WriteString(`<div style="border-top:1px solid #e2e8f0;padding-top:12px;font-size:12px;line-height:18px;color:#64748b">`)
	if len(meta) > 0 {
		b.WriteString(html.EscapeString(strings.Join(meta, " · ")) + `<br>`)
	}
	b.WriteString(html.EscapeString(tx("Bu ileti QubeSight tarafından otomatik gönderildi. Alarm ayrıntıları ve geçmişi Güvence Merkezi → Alarmlar ve Bildirim'dedir.",
		"This message was sent automatically by QubeSight. Alert details and history are in Assurance Center → Alerts & Notifications.")))
	b.WriteString(`</div></td></tr>`)
	b.WriteString(`</table></div>`)
	return b.String()
}

// Subject, e-posta konusudur.
func (n Notification) Subject() string {
	prefix := n.testTag()
	if n.Resolved {
		if n.english() {
			prefix += "[RESOLVED] "
		} else {
			prefix += "[ÇÖZÜLDÜ] "
		}
	}
	return fmt.Sprintf("%s[%s] %s", prefix, strings.ToUpper(n.Severity), n.Title)
}

// ToSyslog converts the notification to a syslog message. The text, title, values AND the SD/CEF keys are written in the notification language (2.0.107):
// in the Turkish (default) language the keys come from the field's Turkish name as before (Kullanici, Islem, Istemci_IP...; existing SIEM parsers
// do not break); if the notification language is English, from the English name (User, Operation, Client_IP...). A field with no English name keeps its Turkish name.
// A language change is a key change on the SIEM side: docs/testing/2.0.107/notify-syslog-keys-en.md.
// The fixed keys (severity, kind, rule, alert_id, test) are language-independent.
func (n Notification) ToSyslog(enterpriseID string) SyslogMessage {
	if n.english() {
		n = n.Localize(LangEN)
	}
	if enterpriseID == "" {
		enterpriseID = "qubesight@32473"
	}
	params := map[string]string{"severity": n.Severity, "kind": n.Kind}
	if n.RuleID != "" {
		params["rule"] = n.RuleID
	}
	if n.AlertID != 0 {
		params["alert_id"] = fmt.Sprint(n.AlertID)
	}
	names := make([]string, 0, len(n.Fields))
	byName := map[string]string{}
	for _, f := range n.Fields {
		byName[f.Name] = f.Value
		names = append(names, f.Name)
	}
	sort.Strings(names)
	ext := map[string]string{}
	for _, name := range names {
		params[name] = byName[name]
		ext[cefKey(name)] = byName[name]
	}
	if n.Test {
		params["test"] = "true"
	}
	msgID := n.MsgID
	if msgID == "" {
		msgID = "ALERT"
		if n.RuleID != "" {
			msgID = strings.ToUpper(strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(n.RuleID))
		}
	}
	text := n.Title
	if n.Summary != "" {
		text += " — " + n.Summary
	}
	return SyslogMessage{
		Severity: SyslogSeverity(n.Severity), Timestamp: n.Time, MsgID: msgID,
		SD: map[string]map[string]string{enterpriseID: params}, Text: text,
		CEFSignature: msgID, CEFName: n.Title, CEFSeverity: CEFSeverity(n.Severity), CEFExt: ext,
	}
}

// cefKeyFold: Turkish letters are converted to their ASCII counterparts (İşlem -> Islem); they used to be dropped and the keys came out broken like "lem", "Yrtme".
var cefKeyFold = strings.NewReplacer("İ", "I", "ı", "i", "Ş", "S", "ş", "s", "Ğ", "G", "ğ", "g", "Ü", "U", "ü", "u", "Ö", "O", "ö", "o", "Ç", "C", "ç", "c")

func cefKey(name string) string {
	var b strings.Builder
	for _, r := range cefKeyFold.Replace(name) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "cs1"
	}
	return b.String()
}

// sqlHTML converts the SQL text to HTML preserving its format without using <pre>: it is escaped, a tab becomes 4 spaces, leading indentation and
// consecutive spaces are kept with &nbsp; (single spaces stay so that the client can wrap there), line breaks become <br>.
func sqlHTML(sql string) string {
	sql = strings.ReplaceAll(strings.ReplaceAll(sql, "\r\n", "\n"), "\t", "    ")
	lines := strings.Split(sql, "\n")
	for i, ln := range lines {
		esc := html.EscapeString(ln)
		var o strings.Builder
		prevSpace := true // leading whitespace on the line is also preserved
		for _, r := range esc {
			if r == ' ' {
				if prevSpace {
					o.WriteString("&nbsp;")
				} else {
					o.WriteByte(' ')
				}
				prevSpace = true
				continue
			}
			prevSpace = false
			o.WriteRune(r)
		}
		lines[i] = o.String()
	}
	return strings.Join(lines, "<br>")
}
