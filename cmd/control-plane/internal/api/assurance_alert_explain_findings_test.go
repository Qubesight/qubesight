// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Files whose evaluators emit health findings (alerts of the platform family). A file that defines evalHealth* but is missing here fails the test.
var healthFindingFiles = []string{
	"assurance_health.go", "health_host.go", "health_node_down_ee.go", "health_history_shared.go", "health_scan_shared.go", "install_health_state.go",
	"masking_health.go", "storage_lifecycle.go", "coldtier.go", "coldtier_archdisk.go", "login_heartbeat.go", "update_channel.go", "vector_loss.go",
	"source_heartbeat_shared.go", "license_end.go",
}

var fingerprintLit = regexp.MustCompile(`Fingerprint: *(?:fmt\.Sprintf\()?"([a-z_0-9-]+)(?:\|([a-z_0-9-]+))?`)

func TestEveryHealthFindingKeyHasAnExplanationDecision(t *testing.T) {
	listed := map[string]bool{}
	for _, f := range healthFindingFiles {
		listed[f] = true
	}
	all, _ := filepath.Glob("*.go")
	for _, f := range all {
		if strings.HasSuffix(f, "_test.go") || listed[f] {
			continue
		}
		b, _ := os.ReadFile(f)
		if strings.Contains(string(b), "func evalHealth") {
			t.Errorf("%s defines a health evaluator but is not in healthFindingFiles: add it so its finding keys are checked", f)
		}
	}
	seen := 0
	for _, f := range healthFindingFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) && strings.HasSuffix(f, "_ee.go") {
				continue // Enterprise file: not present in the Community source tree
			}
			t.Fatalf("%s: %v", f, err)
		}
		for _, m := range fingerprintLit.FindAllStringSubmatch(string(b), -1) {
			seen++
			keys := []string{m[1]}
			if m[2] != "" {
				keys = []string{m[1] + "|" + m[2], m[1]}
			}
			ok := false
			for _, k := range keys {
				_, spec := explainFindingTemplates[k]
				_, fam := explainFindingFamily[k]
				if spec && fam {
					t.Errorf("%s: %q is declared twice (own template and family)", f, k)
				}
				ok = ok || spec || fam
			}
			if !ok {
				t.Errorf("%s: finding key %q has no explanation decision: add it to explainFindingTemplates (own text) or explainFindingFamily (family text checked)", f, keys[0])
			}
		}
	}
	if seen < 40 {
		t.Fatalf("only %d fingerprints found: the scan is broken", seen)
	}
	for k, tpl := range explainFindingTemplates {
		if tpl.WhyTR == "" || tpl.WhyEN == "" || len(tpl.StepsTR) != 3 || len(tpl.StepsEN) != 3 {
			t.Errorf("%s: template must have TR+EN reason and 3 steps each", k)
		}
		for i := range tpl.StepsTR {
			if tpl.StepsTR[i] == "" || tpl.StepsEN[i] == "" {
				t.Errorf("%s: empty step %d", k, i)
			}
		}
	}
	for k, kind := range explainFindingFamily {
		if _, ok := explainTemplates[kind]; !ok && kind != "generic" {
			t.Errorf("%s: family %q has no template", k, kind)
		}
	}
}

// R12-2: the explanation of host_monitor and ch_mem_limit (emitted by the memory rule) must not carry the "memory ran out" family text.
func TestMemoryRuleFindingsHaveTheirOwnExplanation(t *testing.T) {
	fam := explainTemplates["health_host_memory"]
	for _, fp := range []string{"host_monitor|node-1", "ch_mem_limit|node-1"} {
		for _, lang := range []string{"tr", "en"} {
			al := testAlert(map[string]any{"node": "node-1"})
			al.Fingerprint = fp
			e := alertTemplateExplain("health_host_memory", al, lang)
			famWhy, famSteps := fam.WhyTR, strings.Join(fam.StepsTR, "|")
			if lang == "en" {
				famWhy, famSteps = fam.WhyEN, strings.Join(fam.StepsEN, "|")
			}
			if e.WhyItMatters == famWhy || strings.Join(e.NextSteps, "|") == famSteps {
				t.Errorf("%s/%s: still carries the memory family text", fp, lang)
			}
		}
	}
	al := testAlert(map[string]any{"node": "node-1", "used_percent": 95.0, "minutes": 10.0})
	al.Fingerprint = "host_mem|node-1"
	if e := alertTemplateExplain("health_host_memory", al, "en"); e.WhyItMatters != fam.WhyEN {
		t.Error("a real memory finding must keep the family text")
	}
	al.Fingerprint = "host_monitor|node-1"
	if e := alertTemplateExplain("health_host_memory", al, "en"); !strings.Contains(e.WhyItMatters, "not watched") || !strings.Contains(strings.Join(e.NextSteps, " "), "recreate") {
		t.Errorf("host_monitor text: %q %v", e.WhyItMatters, e.NextSteps)
	}
	al.Fingerprint = "ch_mem_limit|node-1"
	if e := alertTemplateExplain("health_host_memory", al, "tr"); !strings.Contains(strings.Join(e.NextSteps, " "), "--resize-clickhouse") {
		t.Errorf("ch_mem_limit steps: %v", e.NextSteps)
	}
}

// 2.0.140: ch_mem_limit also fires when ClickHouse's own ceiling is above 80 % of its container limit (it does not see the limit: ClickHouse 24.3 on Docker 29 /
// cgroup v2). The explanation must describe both cases in plain words and give the same remedy.
func TestChMemLimitExplanationCoversTheCeilingAboveContainerLimitCase(t *testing.T) {
	for lang, want := range map[string][]string{
		"tr": {"çok küçük", "konteyner sınırı", "kapatır", "veri kaybolmaz"},
		"en": {"far below", "container limit", "kills", "no data is lost"},
	} {
		al := testAlert(map[string]any{"node": "node-1"})
		al.Fingerprint = "ch_mem_limit|node-1"
		e := alertTemplateExplain("health_host_memory", al, lang)
		for _, w := range want {
			if !strings.Contains(e.WhyItMatters, w) {
				t.Errorf("%s: explanation lacks %q: %s", lang, w, e.WhyItMatters)
			}
		}
		if !strings.Contains(strings.Join(e.NextSteps, " "), "./install.sh --resize-clickhouse") {
			t.Errorf("%s: remedy missing: %v", lang, e.NextSteps)
		}
	}
}
