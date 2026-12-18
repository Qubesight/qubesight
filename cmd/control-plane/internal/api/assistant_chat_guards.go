// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Loop guards of the chat's tool loop (2.0.141). Lab, built-in 9 B model on a CPU: the model repeated the same two tool calls for 30 minutes (10 calls, 27.7 k input tokens) and never
// answered, because nothing in the loop noticed. The guards act only where they fire (the external engine's request is unchanged when they do not):
//
//   - a repeated call (same tool, same arguments as an earlier step of the turn) is not executed again; the model is told once that it already has that result and must answer; if it still
//     does not answer, the turn ends with an honest answer built from what was gathered;
//   - on the local engine a turn is at most chatLocalMaxRounds model rounds and at most the wall-clock budget (chatLocalTurnBudget); the end is the same honest answer.

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

const (
	// chatLocalMaxRounds: model rounds of one turn on the local engine. A round on a CPU takes minutes (lab: 95 s, then 5-7 min as the prompt grows); two tool rounds and the answer round are what a
	// small model can finish, more only repeats itself.
	chatLocalMaxRounds = 3
	// chatLocalTurnBudget: the wall-clock budget of a local turn when no speed is measured yet. With a measured speed it is twice the time of a one-tool-call answer at that speed (localTurnBudget),
	// never below this default and never above chatLocalTurnBudgetMax.
	chatLocalTurnBudget    = 10 * time.Minute
	chatLocalTurnBudgetMax = 30 * time.Minute
)

// localTurnBudget is the wall-clock budget of one local turn: chatLocalTurnBudget by default; when the server's speed is measured, twice the estimated time of a one-tool-call answer
// (firstAnswerSeconds, assistant_chat_warm.go), within [chatLocalTurnBudget, chatLocalTurnBudgetMax].
func localTurnBudget(firstAnswerSeconds int) time.Duration {
	if firstAnswerSeconds <= 0 {
		return chatLocalTurnBudget
	}
	b := time.Duration(2*firstAnswerSeconds) * time.Second
	return min(max(b, chatLocalTurnBudget), chatLocalTurnBudgetMax)
}

// chatGathered is one tool result of the turn (the text that went to the model), kept for the honest answer.
type chatGathered struct{ ID, Tool, Text string }

// chatRepeatKey identifies a call by its tool and its arguments (decoded and re-encoded, so key order and spacing do not matter). A null value counts as absent on the local engine (dropNull),
// where the optional arguments are nullable. Arguments that do not decode are compared as text.
func chatRepeatKey(tool, argsJSON string, dropNull bool) string {
	s := strings.TrimSpace(argsJSON)
	if s == "" || s == "null" {
		return tool + "\x00{}"
	}
	var args map[string]any
	if json.Unmarshal([]byte(llm.ExtractJSON(s)), &args) != nil {
		return tool + "\x00" + s
	}
	if dropNull {
		dropNullArgs(args)
	}
	b, _ := json.Marshal(args) // map keys are sorted
	return tool + "\x00" + string(b)
}

// dropNullArgs removes the null-valued entries (the local engine's optional arguments are nullable: null = not given).
func dropNullArgs(args map[string]any) {
	for k, v := range args {
		if v == nil {
			delete(args, k)
		}
	}
}

// chatRepeatNotice is the tool result of a repeated call: the model is told, once, that it already has this result.
func chatRepeatNotice(prevID string) string {
	// text for the model (a tool result), never shown to a person
	note := fmt.Sprintf("You already called this tool with these exact arguments (result %s above) and have its result. It was not run again. Do not call it again: answer now with action \"answer\" from the results you have.", prevID)
	b, _ := json.Marshal(map[string]string{"error": "repeated_call", "message": note})
	return string(b)
}

const (
	chatNudgeRepeat = "You repeated a tool call whose result you already have. Do not call tools again: answer now with action \"answer\" from the results you have; say what is missing."
	chatNudgeBudget = "Tool budget exhausted: answer now with action \"answer\" from what you have; say what is missing."
)

// honestReason says why a turn ended without the model's own answer.
type honestReason int

const (
	honestRepeat honestReason = iota // the model kept repeating a step
	honestRounds                     // the round limit (local engine) was reached without an answer
	honestTime                       // the wall-clock budget (local engine) ran out
	honestEmpty                      // the last round returned no answer
)

// honestAnswer is the answer of a turn that could not be completed: what happened and what was gathered, in the user's language. It never presents a half result as an answer.
func (ag *chatAgent) honestAnswer(why honestReason, gathered []chatGathered) string {
	reason := map[honestReason]Loc{
		honestRepeat: L("model aynı adımı tekrarlayıp durdu", "the model kept repeating the same step"),
		honestRounds: L("yerel modelin adım sınırına ulaşıldı", "the local model's step limit was reached"),
		honestTime:   Lf("bir yerel sorunun süre sınırına ulaşıldı (%d dk)", "the time limit of a local question was reached (%d min)", int(ag.budget/time.Minute)),
		honestEmpty:  L("model bir cevap yazmadı", "the model wrote no answer"),
	}[why]
	en := ag.lang == "en"
	pick := func(l Loc) string {
		if en {
			return l.EN
		}
		return l.TR
	}
	var b strings.Builder
	b.WriteString(pick(L(fmt.Sprintf("Bu soruyu tamamlayamadım (%s).", pick(reason)), fmt.Sprintf("I could not complete this question (%s).", pick(reason)))))
	digests := make([]string, 0, len(gathered))
	for _, g := range gathered {
		if d := digestToolResult(g.Tool, g.Text, en); d != "" {
			digests = append(digests, d)
		}
	}
	if len(digests) > 0 {
		b.WriteString("\n\n")
		b.WriteString(pick(L("Şimdiye kadar bulduklarım:", "Here is what I found so far:")))
		for _, d := range digests {
			b.WriteString("\n- " + d)
		}
	} else {
		b.WriteString("\n\n")
		b.WriteString(pick(L("Henüz kullanabileceğim bir sonuç toplanamadı.", "Nothing usable was gathered yet.")))
	}
	b.WriteString("\n\n")
	b.WriteString(pick(L("Soruyu daha dar sorun (kullanıcı, zaman aralığı, işlem türü) ya da çok adımlı incelemeler için harici bir büyük model kullanın.",
		"Ask a narrower question (a user, a time range, an operation type), or use an external large model for multi-step investigations.")))
	return b.String()
}

// digestToolResult is one short line about a tool result for the honest answer: the pipeline's own answer sentence when there is one, else the totals, else the start of the text; "" for an
// empty or failed result (a failure is named, without its text).
func digestToolResult(tool, text string, en bool) string {
	var m map[string]any
	if json.Unmarshal([]byte(text), &m) != nil {
		return ""
	}
	if _, bad := m["error"]; bad {
		if en {
			return tool + ": failed"
		}
		return tool + ": başarısız"
	}
	if a, ok := m["answer"]; ok {
		switch v := a.(type) {
		case string:
			return tool + ": " + trunc(v, 300)
		case map[string]any:
			k := "tr"
			if en {
				k = "en"
			}
			if s, _ := v[k].(string); s != "" {
				return tool + ": " + trunc(s, 300)
			}
		}
	}
	var facts []string
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch k {
		case "total", "total_count", "count", "returned":
			facts = append(facts, fmt.Sprintf("%s %v", k, m[k]))
		}
	}
	if len(facts) > 0 {
		return tool + ": " + strings.Join(facts, ", ")
	}
	return ""
}
