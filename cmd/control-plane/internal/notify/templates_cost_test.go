// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"strings"
	"testing"
	"time"
)

// SEC-05 #6: nested loops that produce no output are rejected without being executed (execution cannot be stopped).
func TestTemplateCostIsBoundedBeforeExecution(t *testing.T) {
	nest := func(n int) string {
		return "{{range .Fields}}" + strings.Repeat("{{range $.Fields}}", n-1) + "x" + strings.Repeat("{{end}}", n)
	}
	for name, src := range map[string]string{
		"derin":      nest(20),
		"dört":       nest(4),
		"sabit sayı": "{{range 2000000000}}{{end}}",
		"define":     `{{define "a"}}{{template "a"}}{{end}}{{template "a"}}`,
		"template":   `{{template "x"}}`,
	} {
		start := time.Now()
		_, err := execText("mail_subject", src, newTemplateData(SampleNotification()), 1<<14)
		if err == nil || time.Since(start) > time.Second {
			t.Fatalf("%s: reddedilmeli ve hızlı dönmeli (err=%v, %s)", name, err, time.Since(start))
		}
		if _, err := execHTML("mail_html", src, newTemplateData(SampleNotification()), 1<<14); err == nil {
			t.Fatalf("%s (html): reddedilmeli", name)
		}
	}
	for name, src := range map[string]string{
		"düz":   "{{.Title}}",
		"bir":   "{{range .Fields}}{{.Name}}={{.Value}};{{end}}",
		"üç":    nest(3),
		"sabit": "{{range 3}}a{{end}}",
		"koşul": "{{if .Resolved}}{{range .Fields}}{{.Value}}{{end}}{{else}}x{{end}}",
	} {
		if _, err := execText("mail_text", src, newTemplateData(SampleNotification()), 1<<14); err != nil {
			t.Fatalf("%s: kabul edilmeli: %v", name, err)
		}
	}
}
