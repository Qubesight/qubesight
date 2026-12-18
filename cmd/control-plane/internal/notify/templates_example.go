// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

// ExampleTemplates are the starter templates the "Load example" button in Settings -> Notifications -> Notification templates brings. Each one
// shows how a variable is used; the tests check that they pass validation (documentation = code).
func ExampleTemplates() TemplateSet {
	return TemplateSet{
		MailSubject: exampleMailSubject,
		MailHTML:    exampleMailHTML,
		MailText:    exampleMailText,
		Syslog:      exampleSyslog,
	}
}

const exampleMailSubject = `[{{.Status}}] [{{upper .SeverityLabel}}] {{.Title}}`

const exampleMailHTML = `<div style="font-family:Arial,Helvetica,sans-serif;background:#f4f6f8;padding:16px">
<table width="100%" cellpadding="0" cellspacing="0" style="max-width:640px;margin:0 auto;background:#ffffff;border:1px solid #dde3ea">
  <tr><td bgcolor="{{.SeverityColor}}" style="background:{{.SeverityColor}};color:#ffffff;padding:12px 18px;font-size:13px;font-weight:bold">
    {{.Status}} · {{upper .SeverityLabel}}
  </td></tr>
  <tr><td style="padding:16px 18px 4px;font-size:18px;font-weight:bold;color:#111827">{{.Title}}</td></tr>
  {{if .Summary}}<tr><td style="padding:0 18px 12px;font-size:14px;color:#374151">{{.Summary}}</td></tr>{{end}}
  <tr><td style="padding:0 18px 12px">
    <table width="100%" cellpadding="0" cellspacing="0" style="border-collapse:collapse;font-size:13px">
      {{range .Fields}}<tr>
        <td style="padding:6px 8px;border-bottom:1px solid #eef1f4;color:#6b7280;width:35%;vertical-align:top">{{.Name}}</td>
        <td style="padding:6px 8px;border-bottom:1px solid #eef1f4;color:#111827">{{.Value}}</td>
      </tr>{{end}}
    </table>
  </td></tr>
  {{if .SQL}}<tr><td style="padding:0 18px 12px">
    <div style="font-size:13px;font-weight:bold;color:#374151;margin-bottom:4px">{{if .English}}Executed SQL{{else}}Çalışan SQL{{end}}</div>
    <table width="100%" cellpadding="0" cellspacing="0"><tr><td bgcolor="#111827" style="background:#111827;padding:10px 12px">
      <div style="font-family:Consolas,'Courier New',monospace;font-size:12px;line-height:18px;color:#e5e7eb">{{.SQLHTML}}</div>
    </td></tr></table>
  </td></tr>{{end}}
  {{range .Actions}}<tr><td style="padding:0 18px 8px"><a href="{{.URL}}" style="color:#1d4ed8;font-weight:bold">{{.Label}}</a></td></tr>{{end}}
  {{if .Link}}<tr><td style="padding:0 18px 12px"><a href="{{.Link}}" style="color:#1d4ed8">{{if .English}}Open in QubeSight{{else}}QubeSight'ta incele{{end}}</a></td></tr>{{end}}
  <tr><td style="padding:10px 18px;border-top:1px solid #eef1f4;font-size:11px;color:#9ca3af">
    {{if .AlertID}}#{{.AlertID}} · {{end}}{{.RuleID}} · {{.TimeUTC}}
  </td></tr>
</table>
</div>`

const exampleMailText = `[{{.Status}}] {{upper .SeverityLabel}} — {{.Title}}
{{if .Summary}}
{{.Summary}}
{{end}}
{{range .Fields}}{{.Name}}: {{.Value}}
{{end}}{{if .SQL}}
SQL:
{{.SQL}}
{{end}}{{range .Actions}}
{{.Label}}: {{.URL}}{{end}}{{if .Link}}
{{.Link}}{{end}}

{{if .AlertID}}#{{.AlertID}} · {{end}}{{.RuleID}} · {{.TimeUTC}}`

const exampleSyslog = `status={{.Status}} severity={{.Severity}} rule={{.RuleID}}{{if .AlertID}} alert={{.AlertID}}{{end}} title="{{oneline .Title}}" {{.KV}}{{if .SQL}} sql="{{replace "\"" "\\\"" (oneline .SQL)}}"{{end}}`
