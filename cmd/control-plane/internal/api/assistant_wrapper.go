// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The assistant service's start script (the "wrapper") lives in the compose file on the host, not in an image. A signed patch replaces images only and the
// installer does not recreate running services on a patch-managed installation, so an installation that was made with 2.0.140 or older keeps the OLD script after the
// update: llama-server pointed straight at the legacy model file, no model.gguf, no .model-generation watching. A model uploaded to such an installation would be
// stored, shown as active and fitness-checked against the OLD server (which answers from the earlier file), but never loaded.
//
// The control plane cannot see the compose file (no Docker socket, no host mount), so the 2.0.141 script says what it is: every state line it writes into the
// models volume carries "wrapper=2". The old script writes the same file without that field. The state file is the one fact both sides can share.

// assistantStateFile is the gate state the assistant service writes into the models volume (docker-compose.yml and the cluster render's entry script).
const assistantStateFile = ".assistant-node"

// assistantWrapperCurrent is the generation of the start script that handles a customer-supplied model: 2 = model.gguf + .model-generation watching (2.0.141).
// An absent field means generation 1 (the script of 2.0.140 and older). Below this, model changes are refused (requireCurrentDefinition). Generation 3
// (assistantWrapperContext, assistant_context.go) adds the context size and the memory limit to the state line; a node on generation 2 is "current" here and keeps
// working with a 4096 context. Bump the "wrapper=" text in the compose files and the updater's target when the contract changes.
const assistantWrapperCurrent = 2

// Definition states of the local assistant service.
const (
	assistantDefCurrent  = "current"  // the service runs the script this version expects
	assistantDefOutdated = "outdated" // the service runs an older script: it does not load an uploaded model
	assistantDefUnknown  = "unknown"  // a service exists but has not written its state yet (it is starting)
	assistantDefNone     = "none"     // no assistant service on this node (profile off, external address)
)

// assistantGate is the state the assistant service writes into the models volume
// ("state=running mem_kb=... cpus=... ctx=16384 ctxwant=16384 memlimit=8589934592 wrapper=4"; ctx, ctxwant and memlimit only from wrapper 3, reason and stepat from wrapper 4).
type assistantGate struct {
	State   string
	MemKB   int64
	CPUs    int
	Wrapper int // 0: the field is absent (script of 2.0.140 or older)
	// Ctx: the context the server was started with; CtxWant: the value the script was asked for (differs when the script fell back to 4096 after the server died
	// right after its start); MemLimit: the container's memory limit in bytes, 0 when unlimited or unreadable.
	Ctx      int
	CtxWant  int
	MemLimit int64
	// Reason: why Ctx is below CtxWant: "oom" (wrapper 4: the server was killed twice at the same context within 30 minutes, most likely by the memory limit; the
	// script stepped the context down and stays there until the setting, the model or the memory limit changes) or "start" (the server died right after its start
	// and the script went on with 4096); "" = no fall-back. StepAt: unix time of the step-down (reason "oom" only), the key that keeps one step from being recorded twice.
	Reason string
	StepAt int64
}

func readAssistantGate(dir string) (assistantGate, bool) {
	b, err := os.ReadFile(filepath.Join(dir, assistantStateFile))
	if err != nil {
		return assistantGate{}, false
	}
	return parseAssistantGate(string(b)), true
}

func parseAssistantGate(s string) assistantGate {
	var g assistantGate
	for _, f := range strings.Fields(s) {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		switch k {
		case "state":
			switch v {
			case "running", "waiting_model", "disabled_resources":
				g.State = v
			}
		case "mem_kb":
			g.MemKB, _ = strconv.ParseInt(v, 10, 64)
		case "cpus":
			g.CPUs, _ = strconv.Atoi(v)
		case "wrapper":
			g.Wrapper, _ = strconv.Atoi(v)
		case "ctx":
			g.Ctx, _ = strconv.Atoi(v)
		case "ctxwant":
			g.CtxWant, _ = strconv.Atoi(v)
		case "memlimit":
			g.MemLimit, _ = strconv.ParseInt(v, 10, 64)
		case "reason":
			if v == "oom" || v == "start" {
				g.Reason = v
			}
		case "stepat":
			g.StepAt, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return g
}

// assistantDefinitionOf is the rule as a pure function: serviceHere = this node has an assistant service of its own, haveGate = it has written its state file.
func assistantDefinitionOf(serviceHere, haveGate bool, g assistantGate) string {
	switch {
	case !serviceHere:
		return assistantDefNone
	case !haveGate || g.State == "":
		return assistantDefUnknown
	case g.Wrapper >= assistantWrapperCurrent:
		return assistantDefCurrent
	default:
		return assistantDefOutdated
	}
}

// AssistantDefinition is what the status says about the start script of this node's assistant service.
type AssistantDefinition struct {
	State    string `json:"state"`            // current | outdated | unknown | none
	Wrapper  int    `json:"wrapper"`          // generation the service reported (0: none, the script of 2.0.140 or older)
	Required int    `json:"wrapper_required"` // generation this version expects
	// Action is "update_assistant" while the state is outdated: the one thing to do (the texts are the screen's and the guide's).
	Action string `json:"action,omitempty"`
}

// serviceHere: does this node's compose network have an "assistant" service (the name does not resolve without a container). An external address
// (QUBESIGHT_ASSISTANT_URL) counts as "the service is elsewhere": the compose script of this node is not in play.
func (s *AssistantService) serviceHere(ctx context.Context) bool {
	if s.envURL != "" {
		return true
	}
	if s.svcProbe != nil {
		return s.svcProbe(ctx)
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(cctx, "assistant")
	return err == nil && len(addrs) > 0
}

// definition reads the state of the local assistant service's start script.
func (s *AssistantService) definition(ctx context.Context) AssistantDefinition {
	d := AssistantDefinition{State: assistantDefNone, Required: assistantWrapperCurrent}
	if s == nil || s.dir == "" || s.envURL != "" {
		return d
	}
	g, have := readAssistantGate(s.dir)
	d.State = assistantDefinitionOf(s.serviceHere(ctx), have, g)
	d.Wrapper = g.Wrapper
	if d.State == assistantDefOutdated {
		d.Action = "update_assistant"
	}
	return d
}

// requireCurrentDefinition refuses a model change while the assistant service runs an older start script: the change would be stored and never loaded.
// Nothing is refused when the state is unknown (the service is still starting) or there is no service on this node.
func (s *AssistantService) requireCurrentDefinition(ctx context.Context) error {
	d := s.definition(ctx)
	if d.State != assistantDefOutdated {
		return nil
	}
	return upErr(http.StatusConflict, "assistant_update_required",
		L("bu düğümdeki asistan servisi eski başlatma betiğiyle çalışıyor (2.0.140 ya da öncesi): yüklenen model kaydedilirdi ama hiç açılmazdı, asistan önceki model dosyasıyla yanıt vermeyi sürdürür. "+
			"Önce asistan servisini güncelleyin: tek sunucuda ya da kurulum betiğiyle kurulmuş düğümde, 2.0.141 kurulum dosyalarını kurulum dizinine koyup ./install.sh --update-assistant çalıştırın; "+
			"sihirbazla eklenmiş küme düğümünde Sistem ve Küme → Küme → Düğüm dosyalarını yeniden üret",
			"the assistant service on this node runs an older start script (2.0.140 or earlier): an uploaded model would be stored but never loaded, and the assistant keeps answering with the earlier model file. "+
				"Update the assistant service first: on a single server or a node installed with the setup script, put the 2.0.141 install files in the install directory and run ./install.sh --update-assistant; "+
				"on a cluster node added with the wizard, use System and Cluster → Cluster → Re-render node files"),
		"action", "update_assistant", "wrapper", d.Wrapper, "wrapper_required", d.Required)
}
