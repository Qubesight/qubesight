// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

func TestParseAssistantGateReadsTheWrapperGeneration(t *testing.T) {
	cases := []struct {
		in      string
		state   string
		wrapper int
	}{
		{"state=running mem_kb=16000000 cpus=8 wrapper=2\n", "running", 2},
		{"state=waiting_model mem_kb=16000000 cpus=8 wrapper=2", "waiting_model", 2},
		{"state=disabled_resources mem_kb=8000000 cpus=2 wrapper=2", "disabled_resources", 2},
		// The state line of the 2.0.140 script has no wrapper field.
		{"state=running mem_kb=16000000 cpus=8\n", "running", 0},
		{"state=waiting_model mem_kb=16000000 cpus=8\n", "waiting_model", 0},
		{"state=running wrapper=banana", "running", 0},
		{"wrapper=2", "", 2},
		{"", "", 0},
	}
	for _, c := range cases {
		g := parseAssistantGate(c.in)
		if g.State != c.state || g.Wrapper != c.wrapper {
			t.Errorf("%q: got state=%q wrapper=%d, want %q %d", c.in, g.State, g.Wrapper, c.state, c.wrapper)
		}
	}
}

func TestAssistantDefinitionOf(t *testing.T) {
	cur := assistantGate{State: "running", Wrapper: assistantWrapperCurrent}
	old := assistantGate{State: "running"}
	cases := []struct {
		name    string
		svc     bool
		have    bool
		g       assistantGate
		want    string
		blocked bool
	}{
		{"no service on this node", false, true, old, assistantDefNone, false},
		{"service, no state file yet", true, false, assistantGate{}, assistantDefUnknown, false},
		{"service, unreadable state file", true, true, assistantGate{}, assistantDefUnknown, false},
		{"current script, running", true, true, cur, assistantDefCurrent, false},
		{"current script, waiting for a model", true, true, assistantGate{State: "waiting_model", Wrapper: 2}, assistantDefCurrent, false},
		{"current script, too small a node", true, true, assistantGate{State: "disabled_resources", Wrapper: 2}, assistantDefCurrent, false},
		{"a later generation is not outdated", true, true, assistantGate{State: "running", Wrapper: 3}, assistantDefCurrent, false},
		{"2.0.140 script, running", true, true, old, assistantDefOutdated, true},
		{"2.0.140 script, waiting for the legacy file", true, true, assistantGate{State: "waiting_model"}, assistantDefOutdated, true},
	}
	for _, c := range cases {
		if got := assistantDefinitionOf(c.svc, c.have, c.g); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// newDefService is a model service that has an assistant service of its own (no external address): the DNS lookup of the service name is replaced by svcProbe.
func newDefService(t testing.TB) *AssistantService {
	t.Helper()
	s := newModelDirService(t)
	s.envURL = ""
	s.svcProbe = func(context.Context) bool { return true }
	return s
}

// writeGate puts the state file of the assistant service into the models volume.
func writeGate(t testing.TB, s *AssistantService, line string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, assistantStateFile), []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDefinitionOfTheLocalService(t *testing.T) {
	s := newDefService(t)
	ctx := context.Background()
	up := true
	s.svcProbe = func(context.Context) bool { return up }

	if d := s.definition(ctx); d.State != assistantDefUnknown || d.Required != assistantWrapperCurrent || d.Action != "" {
		t.Fatalf("service without a state file: %+v", d)
	}
	writeGate(t, s, "state=running mem_kb=16000000 cpus=8")
	d := s.definition(ctx)
	if d.State != assistantDefOutdated || d.Wrapper != 0 || d.Action != "update_assistant" {
		t.Fatalf("2.0.140 script: %+v", d)
	}
	writeGate(t, s, "state=running mem_kb=16000000 cpus=8 wrapper=2")
	if d := s.definition(ctx); d.State != assistantDefCurrent || d.Wrapper != 2 || d.Action != "" {
		t.Fatalf("2.0.141 script: %+v", d)
	}
	// A stale state file of a removed service (profile switched off) says nothing: the name does not resolve.
	writeGate(t, s, "state=running mem_kb=16000000 cpus=8")
	up = false
	if d := s.definition(ctx); d.State != assistantDefNone {
		t.Fatalf("no service: %+v", d)
	}
	// An external assistant address: the compose script of this node is not in play.
	up = true
	s.envURL = "http://192.0.2.50:8080"
	if d := s.definition(ctx); d.State != assistantDefNone {
		t.Fatalf("external address: %+v", d)
	}
	// No models volume.
	s.envURL, s.dir = "", ""
	if d := s.definition(ctx); d.State != assistantDefNone {
		t.Fatalf("no volume: %+v", d)
	}
}

func TestRequireCurrentDefinitionRefusesOnlyAnOutdatedService(t *testing.T) {
	s := newDefService(t)
	ctx := context.Background()
	for _, ok := range []string{"", "state=running mem_kb=1 cpus=1 wrapper=2", "state=waiting_model mem_kb=1 cpus=1 wrapper=2"} {
		if ok != "" {
			writeGate(t, s, ok)
		}
		if err := s.requireCurrentDefinition(ctx); err != nil {
			t.Fatalf("%q must pass: %v", ok, err)
		}
	}
	writeGate(t, s, "state=waiting_model mem_kb=1 cpus=1")
	err := s.requireCurrentDefinition(ctx)
	ue, isUp := err.(*modelUploadErr)
	if !isUp || ue.status != http.StatusConflict || ue.code != "assistant_update_required" {
		t.Fatalf("outdated service: %v", err)
	}
	// Both languages name the one action; the Turkish text is the primary error text, the English one error_en.
	for _, want := range []string{"./install.sh --update-assistant", "Düğüm dosyalarını yeniden üret"} {
		if !strings.Contains(ue.loc.TR, want) {
			t.Errorf("Turkish text does not name %q: %s", want, ue.loc.TR)
		}
	}
	for _, want := range []string{"./install.sh --update-assistant", "Re-render node files", "2.0.141"} {
		if !strings.Contains(ue.loc.EN, want) {
			t.Errorf("English text does not name %q: %s", want, ue.loc.EN)
		}
	}
	if ue.extra["action"] != "update_assistant" || ue.extra["wrapper_required"] != assistantWrapperCurrent {
		t.Fatalf("extra: %+v", ue.extra)
	}
}

// ---- HTTP: every model change is refused with the same code, reads and the status stay available ----

const uploadBody = `{"filename":"x.gguf","size":4096,"head_sha256":"0000000000000000000000000000000000000000000000000000000000000000"}`

func TestModelRoutesRefuseWhileTheAssistantRunsTheOldScript(t *testing.T) {
	m := newModelAPI(t)
	m.s.envURL = ""
	m.s.svcProbe = func(context.Context) bool { return true }
	m.s.mc.noAuto = true
	writeTestModel(t, m.s.dir, "earlier-model")
	writeGate(t, m.s, "state=running mem_kb=16000000 cpus=8") // the script of 2.0.140

	if err := os.MkdirAll(m.s.incomingPath(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.s.incomingPath(), "other.gguf"), ggufBytes(3, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(m.s.dir, assistantModelFile))
	gen := readGen(t, m.s)

	refused := []struct {
		method, path string
		body         string
	}{
		{http.MethodPost, modelBase + "/uploads", uploadBody},
		{http.MethodPost, modelBase + "/incoming/activate", `{"name":"other.gguf"}`},
		{http.MethodDelete, modelBase, ""},
		{http.MethodPost, modelBase + "/check", ""},
	}
	for _, c := range refused {
		var body []byte
		if c.body != "" {
			body = []byte(c.body)
		}
		w := m.do(auth.RoleAdmin, c.method, c.path, body, map[string]string{"Content-Type": "application/json"})
		if w.Code != http.StatusConflict {
			t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body.String())
		}
		out := mdlJSON(t, w)
		if out["code"] != "assistant_update_required" || out["action"] != "update_assistant" || out["error"] == "" || out["error_en"] == "" {
			t.Fatalf("%s %s: body %v", c.method, c.path, out)
		}
	}
	// Nothing was changed: the model, its generation, the staging area.
	after, _ := os.ReadFile(filepath.Join(m.s.dir, assistantModelFile))
	if string(after) != string(before) || readGen(t, m.s) != gen {
		t.Fatal("a refused request must not touch the model or its generation")
	}
	if ents, _ := os.ReadDir(m.s.uploadsPath()); len(ents) != 0 {
		t.Fatalf("a refused upload must not leave a staging file: %v", ents)
	}
	// Reads stay available.
	for _, p := range []string{"/uploads", "/incoming"} {
		if w := m.do(auth.RoleAdmin, http.MethodGet, modelBase+p, nil, nil); w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", p, w.Code, w.Body.String())
		}
	}

	// The same routes work once the service reports the 2.0.141 script.
	writeGate(t, m.s, "state=running mem_kb=16000000 cpus=8 wrapper=2")
	if w := m.do(auth.RoleAdmin, http.MethodPost, modelBase+"/uploads", []byte(uploadBody), map[string]string{"Content-Type": "application/json"}); w.Code == http.StatusConflict {
		t.Fatalf("a current service must accept the upload: %d %s", w.Code, w.Body.String())
	}
}

func TestStatusJSONCarriesTheDefinition(t *testing.T) {
	s := newDefService(t)
	writeGate(t, s, "state=running mem_kb=16000000 cpus=8")
	b, err := json.Marshal(AssistantStatus{Definition: s.definition(context.Background())})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Definition AssistantDefinition `json:"definition"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Definition.State != assistantDefOutdated || out.Definition.Action != "update_assistant" || out.Definition.Required != assistantWrapperCurrent {
		t.Fatalf("status definition: %s", b)
	}
}
