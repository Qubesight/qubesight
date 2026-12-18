// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"time"
)

// The DR checks' detail text is generated here and shown as is: short sentences (at most 12 words), one fact each, no " - " chain,
// in both languages. Replica names, endpoints and probe output are left out of the word count (they come from the probe, not from us).
func TestDRCheckDetailsAreShortSentences(t *testing.T) {
	s := &DRService{}
	ago := time.Now().Add(-3 * time.Hour)
	m := 42.5
	for _, scope := range []string{"", "full", "log_restore", "metadata"} {
		for _, h := range []*BackupHeadline{nil, {RPOTargetMin: 60, RTOTargetMin: 30}, {LastSuccessAt: &ago, ClickHouseLast: &ago, Offsite: true, RPOTargetMin: 60, RTOTargetMin: 30, MeasuredRTOMin: &m, MeasuredRTOScope: scope}} {
			for _, tol := range []string{"none", "partial", "full"} {
				r := &DRReadiness{ZoneTolerance: tol, Backup: h, Topology: TopologyConfig{Replicas: []Replica{{}}}}
				s.answers(r)
				s.checks(r)
				texts := []Loc{r.AnswerZone}
				for _, c := range r.Checks {
					texts = append(texts, c.Detail)
				}
				for _, l := range texts {
					for lang, txt := range map[string]string{"tr": l.TR, "en": l.EN} {
						if strings.Contains(txt, "·") {
							t.Errorf("%s: dot chain in %q", lang, txt)
						}
						for _, sentence := range strings.Split(txt, ". ") {
							if n := len(strings.Fields(sentence)); n > 12 {
								t.Errorf("%s (tolerance %s, scope %q): %d-word sentence %q", lang, tol, scope, n, sentence)
							}
						}
					}
				}
			}
		}
	}
}

// Turkish DR sentences use the decimal comma ("0,1 dk"), English the decimal point.
func TestDRRTOShortDecimalSeparator(t *testing.T) {
	v := 0.1
	for _, scope := range []string{"full", "log_restore", "metadata"} {
		tr, en := drRTOShort(&BackupHeadline{MeasuredRTOMin: &v, MeasuredRTOScope: scope, RTOTargetMin: 60})
		if !strings.Contains(tr, "0,1 dk") || strings.Contains(tr, "0.1") || !strings.Contains(en, "0.1 min") {
			t.Fatalf("%s: %q / %q", scope, tr, en)
		}
	}
}
