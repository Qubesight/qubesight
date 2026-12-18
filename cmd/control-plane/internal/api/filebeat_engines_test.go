// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The engine panel (2.0.116) must offer every engine of the Filebeat path, with a valid config for every variant.
func TestFilebeatEnginesCoverEveryEngineWithValidConfig(t *testing.T) {
	auth := filebeatKafkaAuth{Username: "qs-filebeat", Password: "secret", Mechanism: "SCRAM-SHA-256"}
	engines := filebeatEngines([]string{"10.0.0.5:9092"}, auth, true, false)
	var ids []string
	for _, e := range engines {
		ids = append(ids, e.ID)
		if e.Name == "" || !strings.HasPrefix(e.Guide, "integrations/") || !strings.HasSuffix(e.Guide, "/") || len(e.Methods) == 0 {
			t.Fatalf("engine %q incomplete: %+v", e.ID, e)
		}
		for _, m := range e.Methods {
			if len(m.Steps) < 3 || len(m.Steps) > 6 || len(m.Variants) == 0 {
				t.Fatalf("%s/%s: %d steps, %d variants", e.ID, m.ID, len(m.Steps), len(m.Variants))
			}
			for _, s := range m.Steps {
				if s.TR == "" || s.EN == "" {
					t.Fatalf("%s/%s: step without both languages: %+v", e.ID, m.ID, s)
				}
			}
			for _, va := range m.Variants {
				if va.Label.TR == "" || va.Label.EN == "" || strings.TrimSpace(va.Block) == "" || strings.Contains(va.Block, "\n  # - type") {
					t.Fatalf("%s/%s/%s: bad block %q", e.ID, m.ID, va.ID, va.Block)
				}
				if strings.Contains(va.YML, "secret") {
					t.Fatalf("%s/%s: password leaked", e.ID, va.ID)
				}
				var doc map[string]any
				if err := yaml.Unmarshal([]byte(va.YML), &doc); err != nil {
					t.Fatalf("%s/%s/%s: invalid YAML: %v\n%s", e.ID, m.ID, va.ID, err, va.YML)
				}
				if m.ID == "winlogbeat" {
					if doc["winlogbeat.event_logs"] == nil {
						t.Fatalf("winlogbeat file has no event_logs")
					}
					continue
				}
				if va.ID == "mssql-audit-export-windows" {
					continue // comment-only Windows note, not a runnable file
				}
				inputs, _ := doc["filebeat.inputs"].([]any)
				if len(inputs) != 1 || doc["output.kafka"] == nil {
					t.Fatalf("%s/%s/%s: want exactly one input and the Kafka output, got %d inputs", e.ID, m.ID, va.ID, len(inputs))
				}
				if id, _ := inputs[0].(map[string]any)["id"].(string); !strings.HasPrefix(va.ID, id) {
					t.Fatalf("%s: input id %q != variant id", va.ID, id)
				}
			}
		}
	}
	want := "postgresql,mysql,mssql,oracle,hana,clickhouse,mongodb,couchbase"
	if strings.Join(ids, ",") != want {
		t.Fatalf("engines %v, want %s", ids, want)
	}
}

// Every commented input of the shared file must be reachable from the panel (nothing offered in the file but missing on the screen).
func TestEveryCommentedInputHasAnEnginePanelVariant(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range filebeatEngines(nil, filebeatKafkaAuth{}, false, false) {
		for _, m := range e.Methods {
			for _, va := range m.Variants {
				seen[va.ID] = true
			}
		}
	}
	for _, l := range strings.Split(filebeatSelfManagedInputs, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(l), "#   id: "); ok && !seen[id] {
			t.Errorf("commented input %q has no engine panel variant", id)
		}
	}
}

func TestOracleTraditionalVariantShipsTheTraditionalFile(t *testing.T) {
	for _, e := range filebeatEngines(nil, filebeatKafkaAuth{}, false, false) {
		if e.ID != "oracle" {
			continue
		}
		vs := e.Methods[0].Variants
		if !strings.Contains(vs[0].Block, "/oracle-audit.jsonl") || !strings.Contains(vs[1].Block, "/oracle-audit-traditional.jsonl") || strings.Contains(vs[1].Block, "/oracle-audit.jsonl") || strings.Contains(vs[0].Block, "QS_ORA_MODE") || strings.Contains(vs[1].Block, "QS_ORA_MODE") {
			t.Fatalf("oracle variants: %q / %q", vs[0].Block, vs[1].Block)
		}
		return
	}
	t.Fatal("no oracle engine")
}

// Step titles (the first sentence of a step; the screen puts the rest behind the (i)) must stay short.
func TestFilebeatStepTitlesAreShort(t *testing.T) {
	first := regexp.MustCompile(`^(.+?[.!?])\s+\S`)
	labelled := regexp.MustCompile(`^[^\n:]{3,80}: /[^\n]+$`) // the screen renders these as a labelled copy field, not a title
	for _, cloudLB := range []bool{false, true} {
		for _, e := range filebeatEngines(nil, filebeatKafkaAuth{}, false, cloudLB) {
			for _, m := range e.Methods {
				for i, st := range m.Steps {
					for lang, text := range map[string]string{"tr": st.TR, "en": st.EN} {
						if labelled.MatchString(text) {
							continue
						}
						title := text
						if mm := first.FindStringSubmatch(text); mm != nil {
							title = mm[1]
						}
						if n := len([]rune(title)); n > 110 && !strings.Contains(text, "\n") {
							t.Errorf("%s/%s step %d (%s): title is %d characters: %q", e.ID, m.ID, i, lang, n, title)
						}
					}
				}
			}
		}
	}
}
