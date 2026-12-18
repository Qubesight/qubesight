// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"strings"
)

// invRuleAssessment is the assessment built by code from the evidence alone when the model's assessment cannot be obtained (the local model gave a half answer in both tries and it could not be parsed):
// it invents no new number or judgement; it derives the decision and the reason from the signals in the evidence and always leaves the confidence
// low. English if lang is "en", otherwise Turkish.
func invRuleAssessment(ev invEvidence, lang string) invAssessment {
	en := lang == "en"
	tx := func(tr, e string) string {
		if en {
			return e
		}
		return tr
	}
	out := invAssessment{Verdict: "needs_more_info", Confidence: "low"}
	add := func(text string, ids ...string) {
		out.Findings = append(out.Findings, struct {
			Text     string   `json:"text"`
			Evidence []string `json:"evidence"`
		}{Text: text, Evidence: ids})
	}
	st := ev.Stats
	var parts []string
	if en {
		parts = append(parts, fmt.Sprintf("%s (%s failed)", enCount(st.WindowEvents, "event", "events"), nEN(int64(st.WindowFailed))))
	} else {
		parts = append(parts, fmt.Sprintf("%s olay (%s başarısız)", nTR(int64(st.WindowEvents)), nTR(int64(st.WindowFailed))))
	}
	if st.OffHours {
		parts = append(parts, tx("mesai dışı", "outside business hours"))
	}
	if st.NewClient != nil && *st.NewClient {
		parts = append(parts, tx("yeni istemci", "new client"))
	}
	if st.NewProgram != nil && *st.NewProgram {
		parts = append(parts, tx("yeni uygulama", "new application"))
	}
	if st.NewDatabase != nil && *st.NewDatabase {
		parts = append(parts, tx("yeni veritabanı", "new database"))
	}
	if lg := ev.Logins; lg != nil {
		if lg.Failed > 0 {
			add(fmt.Sprintf(tx("Penceredeki başarısız giriş: %d, başarılı giriş: %d.", "Failed logins in the window: %d, successful logins: %d."), lg.Failed, lg.Succeeded), "L")
		}
		if lg.SuccessAfterFailure {
			out.Verdict = "suspicious"
			add(tx("Başarısız girişlerden sonra aynı hesap ya da istemciden başarılı giriş var.", "A successful login follows the failed ones from the same account or client."), "L")
		}
	}
	if len(ev.Signals) > 0 {
		if out.Verdict == "needs_more_info" {
			out.Verdict = "suspicious"
		}
		s := ev.Signals[0]
		add(fmt.Sprintf(tx("%d tehdit sinyali var; en yüksek: %s (%s).", "%d threat signals; first: %s (%s)."), len(ev.Signals), s.Kind, s.Severity), s.ID)
	}
	if len(ev.Sensitive) > 0 {
		ids := make([]string, 0, len(ev.Sensitive))
		for _, x := range ev.Sensitive[:min(len(ev.Sensitive), 6)] {
			ids = append(ids, x.ID)
		}
		add(fmt.Sprintf(tx("%d hassas nesneye erişim var.", "%d sensitive objects were accessed."), len(ev.Sensitive)), ids...)
	}
	if len(ev.Changes) > 0 {
		add(fmt.Sprintf(tx("%d değişiklik kaydı eşleşti.", "%d change records matched."), len(ev.Changes)), ev.Changes[0].ID)
	}
	if ev.Focal != nil && len(out.Findings) == 0 {
		add(tx("Odak olay kanıtta E1 olarak listelenir.", "The focal event is listed as E1 in the evidence."), "E1")
	}
	out.Summary = tx("Kural tabanlı özet: ", "Rule-based summary: ") + strings.Join(parts, ", ") + "."
	out.NextSteps = []string{tx("Kanıt tablosundaki olayları ve sinyalleri gözden geçirin.", "Review the events and signals in the evidence tables."),
		tx("Gerekirse modelden değerlendirmeyi yeniden isteyin.", "If needed, ask the model for the assessment again.")}
	if len(out.Findings) > 3 {
		out.Findings = out.Findings[:3]
	}
	return out
}
