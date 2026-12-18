// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/guardiumtpl"
)

// The documented FULL LEEF template (docs/GUARDIUM_LIVE.md; source internal/guardiumtpl) is filled with sample values as Guardium does, the reserved keys written by the listener
// are added and it is passed through the REAL Vector's parse_raw transform: every Guardium variable lands in its own column, nothing escapes into additional_info (two exceptions: the S-TAP's SenderIP value goes to additional_info.senderip because the sender_ip column is the address of the unit that sent the trap;
// receiptTimeMills goes to additional_info.receipttimemills because the event table has no column for it) and no forged-field/duplicate-key flag is put on the event.
// If there is no docker/Vector image the test is skipped (like scripts/vector-test.sh and the other Vector tests).

// vrlString produces a VRL and YAML double-quoted string. JSON escaping is used but HTML escaping is OFF: there are no escape sequences such as > in VRL ("compressed_uid_chain=root>oracle").
func vrlString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimRight(b.String(), "\n")
}

// withListenerBlock adds the reserved keys the listener writes right after the LEEF header (the 5th '|').
func withListenerBlock(line, sender, utc string) string {
	parts := strings.SplitN(line, "|", 6)
	if len(parts) != 6 {
		panic("başlık beklenen biçimde değil: " + line)
	}
	block := fmt.Sprintf("qsSenderIP=%s|qsTimeSource=devtime|qsTimeUtc=%s|qsTimeOffsetMin=180|qsEventKind=event|", sender, utc)
	return strings.Join(parts[:5], "|") + "|" + block + parts[5]
}

func fullTemplateVectorTest(t *testing.T, name string, withDelayed bool, ctx guardiumtpl.Ctx) string {
	t.Helper()
	line, err := guardiumtpl.Instantiate(guardiumtpl.Template(withDelayed), ctx)
	if err != nil {
		t.Fatal(err)
	}
	utc := ctx.Now.UTC().Format("2006-01-02 15:04:05")
	line = withListenerBlock(line, "192.0.2.8", utc)

	want := guardiumtpl.Expected(ctx)
	if !withDelayed {
		for _, v := range guardiumtpl.Vars {
			if v.Delayed {
				want[v.Column] = "" // not in the delayed template: the column is empty
			}
		}
	}
	cols := make([]string, 0, len(want))
	for c := range want {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	var src strings.Builder
	for _, c := range cols {
		fmt.Fprintf(&src, "              assert_eq!(.%s, %s)\n", c, vrlString(want[c]))
	}
	// event time: the devTime the listener converted to UTC; the S-TAP SenderIP does not replace the unit address but is not lost; no other key falls into extra_fields
	fmt.Fprintf(&src, "              assert_eq!(.sql_timestamp, %s)\n", vrlString(utc))
	fmt.Fprintf(&src, "              assert_eq!(.time, %s)\n", vrlString(utc))
	fmt.Fprintf(&src, "              assert_eq!(.sender_ip, %s)\n", vrlString("192.0.2.8"))
	fmt.Fprintf(&src, "              assert_eq!(parse_json!(.extra_fields), {\"senderip\": %s, \"receipttimemills\": %s})\n", vrlString(guardiumtpl.Sample("SenderIP", ctx)), vrlString(guardiumtpl.Sample("receiptTimeMills", ctx)))
	fmt.Fprintf(&src, "              assert_eq!(.product, \"Guardium\")\n")
	fmt.Fprintf(&src, "              assert_eq!(.is_parsed, true)\n")
	fmt.Fprintf(&src, "              assert_eq!(.raw_payload, %s)\n", vrlString(line))

	return fmt.Sprintf(`tests:
  - name: %s
    inputs:
      - insert_at: parse_raw
        type: log
        log_fields:
          message: %s
    outputs:
      - extract_from: parse_raw
        conditions:
          - type: vrl
            source: |
%s`, name, vrlString(line), src.String())
}

func TestVectorFullGuardiumTemplateLandsInEveryColumn(t *testing.T) {
	docker := requireVectorDocker(t)
	cfg, err := renderVectorConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := guardiumtpl.Ctx{Now: time.Date(2026, 10, 19, 22, 10, 5, 0, time.UTC), Marker: "qs_full_template"}
	yaml := fullTemplateVectorTest(t, "full_template_without_delayed_variables", false, ctx) +
		strings.TrimPrefix(fullTemplateVectorTest(t, "full_template_with_delayed_variables", true, ctx), "tests:\n")

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vector.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	testsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(testsDir, "full_template.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(cctx, docker, "run", "--rm", "-e", "VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true", "-v", dir+":/w:ro", "-v", testsDir+":/t:ro", vectorTestImage(), "test", "/w/vector.yaml", "/t/full_template.yaml").CombinedOutput()
	if err != nil || strings.Contains(string(out), "failed") || !strings.Contains(string(out), "full_template_with_delayed_variables ... passed") || !strings.Contains(string(out), "full_template_without_delayed_variables ... passed") {
		t.Fatalf("tam şablon Vector testi başarısız: %v\n%s", err, out)
	}
}
