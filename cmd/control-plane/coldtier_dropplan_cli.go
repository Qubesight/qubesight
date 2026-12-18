// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/api"
)

// Hot-month drop PLAN (dry run): drops nothing, runs the last check right before the DROP (peer replica sync, HotDropAllowed, live access to the locked store and
// each daily object being visible at its pinned version). Exit 0: the month can be dropped now; 1: refused; 2: usage error.
//
//	control-plane -cold-drop-plan [--text] YYYYMM
//
// The output is JSON (the old fields month/allowed/reason/took_ms/dropped are kept; reason_en and checks were added): checks lists ALL guards, not only the first
// refusal, each with its verdict (pass | refuse | not_evaluated) in both languages, so an operator sees every reason at once. --text prints the same information
// readably, every line in Turkish and in English (the product's user-facing texts are bilingual).
func runColdDropPlan(args []string) int {
	log.SetOutput(os.Stderr)
	fs := flag.NewFlagSet("cold-drop-plan", flag.ContinueOnError)
	text := fs.Bool("text", false, "okunur çıktı (Türkçe + İngilizce) / human-readable output (Turkish + English)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || !regexp.MustCompile(`^\d{6}$`).MatchString(fs.Arg(0)) {
		fmt.Fprintln(os.Stderr, "kullanım: -cold-drop-plan [--text] YYYYMM (örn. 202504); hiçbir şey düşürülmez / usage: -cold-drop-plan [--text] YYYYMM (e.g. 202504); nothing is dropped")
		return 2
	}
	a, closeAll, err := disasterServices()
	if err != nil {
		log.Print(err)
		return 1
	}
	defer closeAll()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t0 := time.Now()
	res := a.ColdTier.DropPlanReport(ctx, fs.Arg(0))
	took := time.Since(t0).Milliseconds()
	if *text {
		fmt.Print(formatDropPlan(res, took))
	} else {
		_ = json.NewEncoder(os.Stdout).Encode(dropPlanJSON(res, took))
	}
	if !res.Allowed {
		return 1
	}
	return 0
}

// dropPlanJSON: the fields of the old output + reason_en + checks.
func dropPlanJSON(res api.DropPlanResult, tookMS int64) map[string]any {
	return map[string]any{"month": res.Month, "allowed": res.Allowed, "reason": res.Reason, "reason_en": res.ReasonEN, "checks": res.Checks,
		"took_ms": tookMS, "dropped": false}
}

// formatDropPlan: one line per guard (verdict, name); refusal reasons and notes follow in Turkish and English sub-lines.
func formatDropPlan(res api.DropPlanResult, tookMS int64) string {
	var b strings.Builder
	verdict := map[string][2]string{"pass": {"GEÇTİ", "PASS"}, "refuse": {"RET", "REFUSE"}, "not_evaluated": {"DEĞERLENDİRİLMEDİ", "NOT EVALUATED"}}
	if res.Allowed {
		fmt.Fprintf(&b, "%s ayı: düşürülebilir (hiçbir şey düşürülmedi) / month %s: can be dropped (nothing was dropped)\n", res.Month, res.Month)
	} else {
		fmt.Fprintf(&b, "%s ayı: DÜŞÜRÜLEMEZ (hiçbir şey düşürülmedi) / month %s: CANNOT be dropped (nothing was dropped)\n", res.Month, res.Month)
	}
	for _, c := range res.Checks {
		v := verdict[c.Verdict]
		fmt.Fprintf(&b, "  [%s / %s] %s / %s\n", v[0], v[1], c.Name, c.NameEN)
		if c.Reason != "" {
			fmt.Fprintf(&b, "      TR: %s\n      EN: %s\n", c.Reason, c.ReasonEN)
		}
		if c.Note != "" {
			fmt.Fprintf(&b, "      TR: %s\n", c.Note)
			if c.NoteEN != "" {
				fmt.Fprintf(&b, "      EN: %s\n", c.NoteEN)
			}
		}
	}
	fmt.Fprintf(&b, "süre / took: %d ms\n", tookMS)
	return b.String()
}
