// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.139 lab round 2: the built-in rule descriptions say "devre dışı/etkin" (disabled/enabled) instead of "kapalı/açık" (off/on) for the on-off state, and the stored old
// texts (if unmodified) are refreshed.
func TestBuiltinRuleTextsFollowTermStandard(t *testing.T) {
	bad := regexp.MustCompile(`(?i)kapalıysa|kapalıdır|kapalıyken|açıkken|varsayılan olarak kapalı|yedekleme kapatıldığında|kalp atışı açık`)
	for _, r := range builtinRules() {
		if m := bad.FindString(r.Description); m != "" {
			t.Errorf("%s description uses %q: %s", r.ID, m, r.Description)
		}
	}
	for _, k := range alertKindCatalog() {
		texts := []string{k.Desc.TR, k.Example.TR}
		for _, p := range k.Params {
			texts = append(texts, p.Label.TR, p.Hint.TR)
		}
		for _, s := range texts {
			if m := bad.FindString(s); m != "" {
				t.Errorf("kind %s uses %q: %s", k.Kind, m, s)
			}
		}
	}
	for id, olds := range builtinRuleOldDescriptions {
		cur, ok := builtinRuleByID()[id]
		if !ok {
			t.Errorf("old text for unknown built-in rule %s", id)
			continue
		}
		for _, old := range olds {
			if old == cur.Description {
				t.Errorf("%s: old text equals the current text", id)
			}
		}
	}
}

// 2.0.139 lab round 3 (D-TR1): the published old text of guardium-excessive-activity was not in the map, "Varsayılan olarak
// kapalıdır" (off by default) stayed on upgrade. In the published versions (testdata: from the v2.0.3-v2.0.138 tags) EVERY built-in rule whose description differs from today's must have
// that old text in builtinRuleOldDescriptions; otherwise the old text remains on an upgraded installation.
func TestBuiltinRuleOldTextsCoverReleasedTexts(t *testing.T) {
	released := loadReleasedRuleTexts(t)
	cur := builtinRuleByID()
	checked := 0
	for id, texts := range released {
		r, ok := cur[id]
		if !ok {
			continue // the rule is no longer built-in
		}
		for _, old := range texts {
			if old == r.Description {
				continue
			}
			checked++
			found := false
			for _, o := range builtinRuleOldDescriptions[id] {
				if o == old {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("built-in rule %s: released description is not in builtinRuleOldDescriptions, upgrade keeps it:\n%s", id, old)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no released description differs from the current one; the snapshot is not being read")
	}
	if _, ok := released["guardium-excessive-activity"]; !ok {
		t.Fatal("snapshot lacks guardium-excessive-activity")
	}
}

// Is the snapshot itself right: if git and version tags are available locally, the rule texts of v2.0.138 and of the newest v2.0.* tag must be
// in the testdata file (so that updating the file is not forgotten when a new version is tagged). If there are no tags (a shallow clone) it is skipped.
func TestBuiltinRuleReleasedTextsSnapshotMatchesTags(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	out, err := exec.Command("git", "tag", "-l", "v2.0.*").Output()
	if err != nil {
		t.Skipf("git tag: %v", err)
	}
	tags := strings.Fields(string(out))
	if len(tags) == 0 {
		t.Skip("no release tags in this clone")
	}
	sort.Slice(tags, func(i, j int) bool { return releaseTagLess(tags[i], tags[j]) })
	want := []string{tags[len(tags)-1]}
	for _, tg := range tags {
		if tg == "v2.0.138" && want[0] != tg {
			want = append(want, tg)
		}
	}
	released := loadReleasedRuleTexts(t)
	releasedNames := loadReleasedRuleFile(t, "testdata/builtin_rule_released_names.json")
	for _, tg := range want {
		src, err := exec.Command("git", "show", tg+":cmd/control-plane/internal/api/assurance_alert_rules.go").Output()
		if err != nil {
			t.Logf("%s: no rules file (%v)", tg, err)
			continue
		}
		texts := ruleDescriptionsFromSource(t, src)
		if len(texts) < 20 {
			t.Fatalf("%s: parsed only %d rule descriptions", tg, len(texts))
		}
		for id, d := range texts {
			found := false
			for _, s := range released[id] {
				if s == d {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s: description of %s is missing from testdata/builtin_rule_released_descriptions.json:\n%s", tg, id, d)
			}
		}
		for id, n := range ruleArgFromSource(t, src, 1) {
			found := false
			for _, s := range releasedNames[id] {
				if s == n {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s: name of %s is missing from testdata/builtin_rule_released_names.json: %q", tg, id, n)
			}
		}
	}
}

func loadReleasedRuleTexts(t *testing.T) map[string][]string {
	t.Helper()
	return loadReleasedRuleFile(t, "testdata/builtin_rule_released_descriptions.json")
}

func loadReleasedRuleFile(t *testing.T, path string) map[string][]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string][]string{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func releaseTagLess(a, b string) bool {
	pa, pb := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return len(pa) < len(pb)
}

// ruleDescriptionsFromSource: id -> description from the std("id", "name", "description", ...) calls in builtinRules (constant strings).
func ruleDescriptionsFromSource(t *testing.T, src []byte) map[string]string {
	t.Helper()
	return ruleArgFromSource(t, src, 2)
}

// ruleArgFromSource: id -> the constant string argument at index arg of the std(...) calls (1 = name, 2 = description).
func ruleArgFromSource(t *testing.T, src []byte, arg int) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "rules.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lit func(e ast.Expr) (string, bool)
	lit = func(e ast.Expr) (string, bool) {
		switch v := e.(type) {
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				s, err := strconv.Unquote(v.Value)
				return s, err == nil
			}
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				a, ok1 := lit(v.X)
				b, ok2 := lit(v.Y)
				return a + b, ok1 && ok2
			}
		case *ast.ParenExpr:
			return lit(v.X)
		}
		return "", false
	}
	out := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) < 3 {
			return true
		}
		if fn, ok := c.Fun.(*ast.Ident); !ok || fn.Name != "std" {
			return true
		}
		id, ok1 := lit(c.Args[0])
		d, ok2 := lit(c.Args[arg])
		if ok1 && ok2 {
			out[id] = d
		}
		return true
	})
	return out
}

// Every released built-in rule name that differs from today's name must be in builtinRuleOldNames, otherwise an upgraded install
// keeps the old name (rc3 RB1: "Self-audit kayıtları yazılamıyor").
func TestBuiltinRuleOldNamesCoverReleasedNames(t *testing.T) {
	released := loadReleasedRuleFile(t, "testdata/builtin_rule_released_names.json")
	renamedElsewhere := map[string]bool{"health-disk": true} // migrateBuiltinDiskRule
	cur := builtinRuleByID()
	checked := 0
	for id, names := range released {
		r, ok := cur[id]
		if !ok || renamedElsewhere[id] {
			continue
		}
		for _, old := range names {
			if old == r.Name {
				continue
			}
			checked++
			found := false
			for _, o := range builtinRuleOldNames[id] {
				found = found || o == old
			}
			if !found {
				t.Errorf("built-in rule %s: released name %q is not in builtinRuleOldNames, upgrade keeps it", id, old)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no released name differs from the current one; the snapshot is not being read")
	}
	for id, olds := range builtinRuleOldNames {
		r, ok := cur[id]
		if !ok {
			t.Errorf("old name for unknown built-in rule %s", id)
			continue
		}
		for _, o := range olds {
			if o == r.Name {
				t.Errorf("%s: old name equals the current name", id)
			}
		}
	}
}

// Upgrade: a built-in rule that still carries a released old name gets the current name; an edited name, and a name taken by
// another rule, stay; a second run changes nothing; a fresh install has the current names.
func TestRefreshBuiltinRuleNames(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := NewGuardiumManager(nil)
	gm.SetDB(pg)
	eng := &AlertEngine{gm: gm}
	ctx := context.Background()
	if err := eng.SeedBuiltinRules(ctx); err != nil {
		t.Fatal(err)
	}
	names := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		rows, err := pg.Query(`SELECT id, name FROM alert_rules WHERE built_in`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, n string
			if err := rows.Scan(&id, &n); err != nil {
				t.Fatal(err)
			}
			out[id] = n
		}
		return out
	}
	for id, n := range names() {
		if want := builtinRuleByID()[id].Name; n != want {
			t.Fatalf("fresh install: %s = %q, want %q", id, n, want)
		}
	}
	set := func(id, name string) {
		t.Helper()
		if _, err := pg.Exec(`UPDATE alert_rules SET name = $2 WHERE id = $1`, id, name); err != nil {
			t.Fatal(err)
		}
	}
	set("health-audit-write", "Self-audit kayıtları yazılamıyor")
	set("health-forwarding", "Self-audit syslog/SIEM akışı geride (bizim)") // edited by the customer
	set("health-backup-overdue", "Yedek gecikmiş ya da kapalı")
	// A custom rule already holds the new name of health-backup-overdue: that rename must not fail the seed.
	if _, err := pg.Exec(`INSERT INTO alert_rules (id, name, category, kind) VALUES ('rule-custom-1', 'Yedek gecikmiş ya da devre dışı', 'platform', 'health_backup_overdue')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := eng.SeedBuiltinRules(ctx); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		got := names()
		if got["health-audit-write"] != "Denetim kayıtları yazılamıyor" {
			t.Fatalf("run %d: old name not refreshed: %q", i, got["health-audit-write"])
		}
		if got["health-forwarding"] != "Self-audit syslog/SIEM akışı geride (bizim)" {
			t.Fatalf("run %d: edited name changed: %q", i, got["health-forwarding"])
		}
		if got["health-backup-overdue"] != "Yedek gecikmiş ya da kapalı" {
			t.Fatalf("run %d: name taken by another rule, must stay: %q", i, got["health-backup-overdue"])
		}
	}
	r, err := eng.GetRule(ctx, "health-audit-write")
	if err != nil {
		t.Fatal(err)
	}
	if r.Name != "Denetim kayıtları yazılamıyor" || r.NameEN != builtinRuleEN["health-audit-write"][0] {
		t.Fatalf("rule names = %q / %q", r.Name, r.NameEN)
	}
}
