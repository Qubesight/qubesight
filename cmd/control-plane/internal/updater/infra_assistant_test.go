// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
)

func asstReq() InfraRequest {
	return InfraRequest{Services: []string{"assistant"}, Operator: "tester", ConfigFiles: map[string]string{infraComposeFile: simRelease}}
}

func asstEngine(t *testing.T) (*sim, *Engine) {
	s, eng := newSim(t)
	eng.drivers = []infraDriver{&assistantDriver{eng}}
	return s, eng
}

func TestInfraAssistant_PreviewNeedsNoConfirmationAndShowsTheRow(t *testing.T) {
	_, eng := asstEngine(t)
	v, err := eng.InfraPreview(context.Background(), asstReq())
	if err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, v.Overview, infraupg.SvcAssistant)
	if !row.Behind || row.Running != "wrapper 1" || row.Target != "wrapper 4" || !row.Runnable || len(row.Confirm) != 0 || !v.OK || len(row.Notes) == 0 {
		t.Fatalf("row: %+v ok=%v", row, v.OK)
	}
}

// 2.0.141 development installs (and any install updated once already) run the wrapper-2 script (model handling, no context size): the same driver moves them to
// wrapper 4 by replacing only the assistant block; an install that is already on 4 shows nothing behind.
func TestInfraAssistant_Wrapper2MovesToWrapper3(t *testing.T) {
	s, eng := asstEngine(t)
	s.wrapper = 2
	v, err := eng.InfraPreview(context.Background(), asstReq())
	if err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, v.Overview, infraupg.SvcAssistant)
	if !row.Behind || row.Running != "wrapper 2" || row.Target != "wrapper 4" || !row.Runnable {
		t.Fatalf("a wrapper-2 service is behind the wrapper-4 target: %+v", row)
	}
	run := startSuite(t, eng, asstReq())
	if run.State != "succeeded" || svcState(run, "assistant") != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if !strings.Contains(s.file(t, infraComposeFile), "wrapper=4") {
		t.Fatal("the assistant block must be the wrapper-4 one")
	}
	s.wrapper = 4
	v, _ = eng.InfraPreview(context.Background(), asstReq())
	if row := rowOf(t, v.Overview, infraupg.SvcAssistant); row.Behind {
		t.Fatalf("wrapper 4 is the target: %+v", row)
	}
}

func TestInfraAssistant_HappyPathReplacesOnlyTheAssistantBlock(t *testing.T) {
	s, eng := asstEngine(t)
	run := startSuite(t, eng, asstReq())
	if run.State != "succeeded" || svcState(run, "assistant") != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	got := s.file(t, infraComposeFile)
	want := strings.Replace(simCompose, "        old start script: llama-server -m $$m\n", "        new start script: llama-server -m $$m .model-generation wrapper=4\n", 1)
	if got != want {
		t.Fatalf("only the assistant start script may change:\n%s", got)
	}
	if s.file(t, infraComposeFile+".qs-prev") != simCompose {
		t.Fatal("the previous file must stay as .qs-prev")
	}
	for _, o := range s.opLog() {
		if strings.HasPrefix(o, "recreate ") && o != "recreate assistant" {
			t.Fatalf("no other service may be recreated: %s", o)
		}
	}
	if st := eng.InfraState(context.Background()); st.Overview.Notice.Active {
		t.Fatalf("nothing is behind after the run: %+v", st.Overview.Notice)
	}
}

func TestInfraAssistant_NewScriptThatDoesNotReportItselfRollsBack(t *testing.T) {
	s, eng := asstEngine(t)
	s.stuck = true
	run := startSuite(t, eng, asstReq())
	if run.State != "rolled_back" || svcState(run, "assistant") != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if s.file(t, infraComposeFile) != simCompose {
		t.Fatal("the old definition must be back, byte for byte")
	}
}

func TestInfraAssistant_WithoutTheReleaseDefinitionTheRowIsBlocked(t *testing.T) {
	s, eng := asstEngine(t)
	req := asstReq()
	req.ConfigFiles = map[string]string{infraComposeFile: "services:\n  ui:\n    image: x\n"}
	v, _ := eng.InfraPreview(context.Background(), req)
	row := rowOf(t, v.Overview, infraupg.SvcAssistant)
	if row.Runnable || len(row.Blocks) == 0 || row.Blocks[0].Code != "no_release_block" {
		t.Fatalf("row: %+v", row)
	}
	if s.has("recreate") {
		t.Fatal("nothing may be touched")
	}
}

func TestInfraAssistant_AbsentWhenTheAssistantIsNotTurnedOn(t *testing.T) {
	s, eng := asstEngine(t)
	s.fakeDocker.cs = filterOut(s.fakeDocker.cs, "assistant")
	v, _ := eng.InfraPreview(context.Background(), asstReq())
	for _, r := range v.Rows {
		if r.ID == infraupg.SvcAssistant {
			t.Fatalf("an installation without the assistant has no row for it: %+v", r)
		}
	}
}

func filterOut(cs []*fc, service string) []*fc {
	var out []*fc
	for _, c := range cs {
		if c.service != service {
			out = append(out, c)
		}
	}
	return out
}
