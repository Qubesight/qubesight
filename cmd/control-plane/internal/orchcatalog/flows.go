// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package orchcatalog holds the STATIC catalogues that an unlicensed build shows on the Agents and Flows screens (the lock card and the read-only
// map): the flow trigger / action / operator catalogue and the agent limits, read roles and automatic allow list. It carries no engine, no store and
// no execution logic: the Enterprise packages ee/agents and ee/flows keep their own definitions and the Enterprise build tests that the two agree
// (TestOrchCatalogMatchesEngines), so a source build answers GET /api/v1/flows/catalog and GET /api/v1/agents exactly as an unlicensed official build
// does (OSS phase B round 4, docs/testing/2.0.140/oss-phase-b4.md row 2).
package orchcatalog

import "sort"

// Field types (the type of the values conditions refer to).
const (
	TypeInteger = "integer"
	TypeEnum    = "enum"
	TypeText    = "text"
	TypeBool    = "bool"
)

// Operators (fixed list; there is no expression language).
var Operators = []string{">=", "<=", ">", "<", "==", "!=", "in", "contains"}

// OperatorsFor returns the operators usable on a field type.
func OperatorsFor(typ string) []string {
	switch typ {
	case TypeInteger:
		return []string{">=", "<=", ">", "<", "==", "!=", "in"}
	case TypeEnum:
		return []string{"==", "!=", "in"}
	case TypeText:
		return []string{"==", "!=", "in", "contains"}
	case TypeBool:
		return []string{"==", "!="}
	}
	return nil
}

func opAllowed(typ, op string) bool {
	for _, o := range OperatorsFor(typ) {
		if o == op {
			return true
		}
	}
	return false
}

// Severities: severity order (ascending).
var Severities = []string{"info", "low", "medium", "high", "critical"}

// Field is a field conditions can refer to (a trigger field or an agent step output).
type Field struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Values  []string `json:"values,omitempty"`
	Min     *int     `json:"min,omitempty"`
	Max     *int     `json:"max,omitempty"`
	Label   string   `json:"label"`
	LabelEN string   `json:"label_en"`
}

// FilterField is one field of a trigger filter (for the UI form).
type FilterField struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"` // string_list | enum | bool | integer | enum_list
	Values  []string `json:"values,omitempty"`
	Label   string   `json:"label"`
	LabelEN string   `json:"label_en"`
	// Presets: ready-made choices (the UI applies them in one click); Value is the field's value.
	Presets []FilterPreset `json:"presets,omitempty"`
}

// FilterPreset is a ready-made choice of a filter field.
type FilterPreset struct {
	Label   string   `json:"label"`
	LabelEN string   `json:"label_en"`
	Value   []string `json:"value"`
}

// TriggerSpec defines one trigger kind.
type TriggerSpec struct {
	Type    string        `json:"type"`
	Label   string        `json:"label"`
	LabelEN string        `json:"label_en"`
	Fields  []Field       `json:"fields"`  // referenced in conditions as "trigger.<name>"
	Filter  []FilterField `json:"filter"`  // filter fields of the trigger
	Subject string        `json:"subject"` // subject the results are applied to: finding | ticket | alert | none
}

func ip(v int) *int { return &v }

// Triggers is the trigger catalogue (the order is the UI order).
func Triggers() []TriggerSpec {
	sev := Severities
	return []TriggerSpec{
		{Type: TriggerSensitiveFP, Label: "Hassas veri bulgusu AI incelemesinden geçtiğinde", LabelEN: "When a sensitive-data finding has been AI-reviewed", Subject: "finding",
			Fields: []Field{
				{Name: "confidence", Type: TypeInteger, Min: ip(0), Max: ip(100), Label: "Kararın güveni (0-100): asistanın KARARINDAN ne kadar emin olduğu", LabelEN: "Confidence of the verdict (0-100): how sure the assistant is of its VERDICT"},
				{Name: "sensitivity", Type: TypeInteger, Min: ip(0), Max: ip(100), Label: "Sütunun hassas olma olasılığı (0-100): karar doğruysa güven, yanlışsa 100-güven, inceleme gerekiyorsa 50", LabelEN: "Likelihood the column IS sensitive (0-100): verdict correct = confidence, wrong = 100 - confidence, review = 50"},
				{Name: "verdict", Type: TypeEnum, Values: []string{"correct", "review", "wrong"}, Label: "Asistanın kararı", LabelEN: "Assistant verdict"},
				{Name: "rule_id", Type: TypeText, Label: "Kural kimliği", LabelEN: "Rule id"},
				{Name: "source", Type: TypeEnum, Values: []string{"scan", "log"}, Label: "Kaynak", LabelEN: "Source"},
				{Name: "suggested_group_id", Type: TypeInteger, Min: ip(0), Label: "Önerilen grup kimliği (0: yok)", LabelEN: "Suggested group id (0: none)"},
			},
			Filter: []FilterField{
				{Name: "sources", Type: "enum_list", Values: []string{"scan", "log"}, Label: "Kaynak (boş: ikisi)", LabelEN: "Source (empty: both)"},
				{Name: "verdicts", Type: "enum_list", Values: []string{"correct", "review", "wrong"}, Label: "Asistan kararı (boş: hepsi; kararı verilmiş bulgular hariç)", LabelEN: "Assistant verdict (empty: all; findings already decided by a person are excluded)",
					Presets: []FilterPreset{{Label: "Yalnız olası yanlış pozitifler", LabelEN: "Only likely false positives", Value: []string{"wrong"}}}},
				{Name: "rule_ids", Type: "string_list", Label: "Kural kimlikleri (boş: hepsi)", LabelEN: "Rule ids (empty: all)"},
			}},
		{Type: TriggerTicketReplied, Label: "Kişi ticket'ı yanıtlanınca", LabelEN: "When a person ticket is answered", Subject: "ticket",
			Fields: []Field{
				{Name: "ai_class", Type: TypeText, Label: "Yanıtın sınıfı", LabelEN: "Reply class"},
				{Name: "ai_next", Type: TypeText, Label: "Önerilen sonraki adım", LabelEN: "Suggested next step"},
				{Name: "severity", Type: TypeEnum, Values: sev, Label: "Ticket önemi", LabelEN: "Ticket severity"},
				{Name: "from_manager", Type: TypeBool, Label: "Yanıtı yönetici verdi", LabelEN: "The manager answered"},
			},
			Filter: []FilterField{
				{Name: "from_manager", Type: "bool", Label: "Yalnız yönetici yanıtları / yalnız kişi yanıtları", LabelEN: "Manager replies only / person replies only"},
				{Name: "severities", Type: "enum_list", Values: sev, Label: "Önem (boş: hepsi)", LabelEN: "Severity (empty: all)"},
			}},
		{Type: TriggerAlertOpened, Label: "Alarm açılınca", LabelEN: "When an alert is opened", Subject: "alert",
			Fields: []Field{
				{Name: "kind", Type: TypeText, Label: "Alarm türü", LabelEN: "Alert kind"},
				{Name: "severity", Type: TypeEnum, Values: sev, Label: "Önem", LabelEN: "Severity"},
				{Name: "category", Type: TypeText, Label: "Kategori", LabelEN: "Category"},
			},
			Filter: []FilterField{
				{Name: "kinds", Type: "string_list", Label: "Alarm türleri (boş: hepsi)", LabelEN: "Alert kinds (empty: all)"},
				{Name: "min_severity", Type: "enum", Values: sev, Label: "En düşük önem (varsayılan: orta)", LabelEN: "Minimum severity (default: medium)"},
			}},
		{Type: TriggerSchedule, Label: "Takvimle", LabelEN: "On a schedule", Subject: "none", Fields: []Field{},
			Filter: []FilterField{
				{Name: "kind", Type: "enum", Values: []string{"daily", "weekly", "monthly"}, Label: "Sıklık", LabelEN: "Frequency"},
				{Name: "weekdays", Type: "integer_list", Label: "Haftanın günleri (1-7)", LabelEN: "Weekdays (1-7)"},
				{Name: "month_day", Type: "integer", Label: "Ayın günü", LabelEN: "Day of month"},
				{Name: "hour", Type: "integer", Label: "Saat", LabelEN: "Hour"},
				{Name: "minute", Type: "integer", Label: "Dakika", LabelEN: "Minute"},
			}},
		{Type: TriggerManual, Label: "Elle", LabelEN: "Manually", Subject: "none", Fields: []Field{}, Filter: []FilterField{}},
	}
}

// TriggerSpecFor returns the definition of a kind.
func TriggerSpecFor(typ string) (TriggerSpec, bool) {
	for _, t := range Triggers() {
		if t.Type == typ {
			return t, true
		}
	}
	return TriggerSpec{}, false
}

// ParamSpec, bir eylem parametresidir.
type ParamSpec struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"` // string | integer | enum
	Label   string   `json:"label"`
	LabelEN string   `json:"label_en"`
	Values  []string `json:"values,omitempty"`
}

// ActionSpec defines one action: on which triggers, in which modes, whether it is allowed automatically, whether it can be undone.
type ActionSpec struct {
	Name      string      `json:"name"`
	Label     string      `json:"label"`
	LabelEN   string      `json:"label_en"`
	Triggers  []string    `json:"triggers"`
	Modes     []string    `json:"modes"`
	Automatic bool        `json:"automatic"` // can be applied without a person in automatic mode (AutomaticAllowList)
	Undoable  bool        `json:"undoable"`
	Params    []ParamSpec `json:"params"`
}

// Actions is the action catalogue.
func Actions() []ActionSpec {
	all := []string{ModePreview, ModeApproval, ModeAutomatic}
	return []ActionSpec{
		{Name: ActionAddToGroup, Label: "Hassas veri grubuna ekle", LabelEN: "Add to a sensitive-data group", Triggers: []string{TriggerSensitiveFP}, Modes: all,
			Automatic: AutomaticAllowed(ActionAddToGroup), Undoable: true,
			Params: []ParamSpec{{Name: "group", Type: "string", Label: "Grup: 'suggested' (asistanın önerdiği) ya da grup kimliği", LabelEN: "Group: 'suggested' (the assistant's) or a group id"}}},
		{Name: ActionMarkFP, Label: "Yanlış pozitif olarak işaretle", LabelEN: "Mark as a false positive", Triggers: []string{TriggerSensitiveFP}, Modes: all,
			Automatic: AutomaticAllowed(ActionMarkFP), Undoable: true,
			Params: []ParamSpec{{Name: "reason", Type: "string", Label: "Gerekçe (en çok 300 karakter)", LabelEN: "Reason (300 characters at most)"}}},
		{Name: ActionOpenPersonTkt, Label: "İlgili kişiye ticket aç", LabelEN: "Open a ticket for the person", Triggers: []string{TriggerAlertOpened}, Modes: all,
			Automatic: AutomaticAllowed(ActionOpenPersonTkt), Undoable: false,
			Params: []ParamSpec{{Name: "lang", Type: "enum", Values: []string{"tr", "en"}, Label: "Ticket e-postasının dili", LabelEN: "Ticket mail language"}}},
		{Name: ActionWriteAlarmNote, Label: "Alarma not yaz", LabelEN: "Write a note on the alert", Triggers: []string{TriggerAlertOpened}, Modes: []string{ModePreview, ModeAutomatic},
			Automatic: AutomaticAllowed(ActionWriteAlarmNote), Undoable: true,
			Params: []ParamSpec{{Name: "field", Type: "string", Label: "Notun metni: bir ajan adımının metin çıktısına başvuru ('<adım>.<çıktı>', zorunlu)", LabelEN: "Note text: a reference to an agent step's text output ('<step>.<output>', required)"}}},
		{Name: ActionProposeMasking, Label: "Taslak maskeleme kuralları öner", LabelEN: "Propose draft masking rules", Triggers: []string{TriggerSchedule, TriggerManual}, Modes: []string{ModePreview, ModeApproval},
			Automatic: false, Undoable: false,
			Params: []ParamSpec{{Name: "max", Type: "integer", Label: "En çok kaç kural (1-50)", LabelEN: "At most how many rules (1-50)"}}},
		{Name: ActionSendToDecisions, Label: "Karar Merkezi'ne gönder (bir kişi baksın)", LabelEN: "Send to the Decision Center (a person looks)",
			Triggers: []string{TriggerSensitiveFP, TriggerTicketReplied, TriggerAlertOpened, TriggerSchedule, TriggerManual}, Modes: []string{ModeApproval},
			Automatic: false, Undoable: false, Params: []ParamSpec{{Name: "note", Type: "string", Label: "Karar kartına not (en çok 300 karakter)", LabelEN: "Note on the decision card (300 characters at most)"}}},
		{Name: ActionNone, Label: "Bitir (hiçbir şey yapma)", LabelEN: "Finish (do nothing)",
			Triggers: []string{TriggerSensitiveFP, TriggerTicketReplied, TriggerAlertOpened, TriggerSchedule, TriggerManual}, Modes: []string{ModeApproval},
			Automatic: false, Undoable: false, Params: []ParamSpec{}},
	}
}

// ActionSpecFor returns the definition of an action.
func ActionSpecFor(name string) (ActionSpec, bool) {
	for _, a := range Actions() {
		if a.Name == name {
			return a, true
		}
	}
	return ActionSpec{}, false
}

func (a ActionSpec) allowsTrigger(t string) bool { return contains(a.Triggers, t) }
func (a ActionSpec) allowsMode(m string) bool    { return contains(a.Modes, m) }

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Catalog is the body of GET /flows/catalog (the read tools are added by the api package).
type Catalog struct {
	Triggers           []TriggerSpec       `json:"triggers"`
	Actions            []ActionSpec        `json:"actions"`
	Operators          map[string][]string `json:"operators"`
	OutputTypes        []string            `json:"output_types"`
	ReadRoles          []string            `json:"read_roles"`
	Modes              []string            `json:"modes"`
	AutomaticAllowList []string            `json:"automatic_allow_list"`
	Limits             map[string]any      `json:"limits"`
}

// BuildCatalog builds the fixed catalogue.
func BuildCatalog() Catalog {
	ops := map[string][]string{}
	for _, t := range []string{TypeInteger, TypeEnum, TypeText, TypeBool} {
		ops[t] = OperatorsFor(t)
	}
	al := append([]string{}, AutomaticAllowList...)
	sort.Strings(al)
	return Catalog{Triggers: Triggers(), Actions: Actions(), Operators: ops, OutputTypes: []string{TypeInteger, TypeEnum, TypeText}, ReadRoles: ReadRoles, Modes: Modes,
		AutomaticAllowList: al,
		Limits: map[string]any{
			"defaults": DefaultLimits(), "ceilings": Limits{MaxActionsPerRun: MaxActionsPerRun, MaxAutomaticPerDay: MaxAutomaticPerDay, RunsPerHour: MaxRunsPerHour, DailyTokenBudget: MaxDailyTokens},
			"max_steps": MaxSteps, "max_outputs": MaxOutputs, "max_enum_values": MaxEnumValues, "max_text_chars": MaxTextChars, "max_branches": MaxBranches, "max_clauses": MaxClauses,
		}}
}

// DefaultLimits are the default limits.
func DefaultLimits() Limits {
	return Limits{MaxActionsPerRun: DefaultActionsPerRun, MaxAutomaticPerDay: DefaultAutomaticPerDay, RunsPerHour: DefaultRunsPerHour, DailyTokenBudget: DefaultDailyTokens}
}

// Flow trigger types, modes and actions (the values of ee/flows).
const (
	TriggerSensitiveFP   = "sensitive_fp_queued"
	TriggerTicketReplied = "ticket_replied"
	TriggerAlertOpened   = "alert_opened"
	TriggerSchedule      = "schedule"
	TriggerManual        = "manual"

	ModePreview   = "preview"
	ModeApproval  = "approval"
	ModeAutomatic = "automatic"

	ActionAddToGroup      = "add_to_group"
	ActionMarkFP          = "mark_false_positive"
	ActionOpenPersonTkt   = "open_person_ticket"
	ActionWriteAlarmNote  = "write_alarm_note"
	ActionProposeMasking  = "propose_masking_rules"
	ActionSendToDecisions = "send_to_decision_center"
	ActionNone            = "none"
)

// Modes are the valid flow modes.
var Modes = []string{ModePreview, ModeApproval, ModeAutomatic}

// AutomaticAllowList: flow actions that may be applied without a person.
var AutomaticAllowList = []string{ActionAddToGroup, ActionMarkFP, ActionOpenPersonTkt, ActionWriteAlarmNote}

// AutomaticAllowed reports whether a flow action may be applied without a person in automatic mode.
func AutomaticAllowed(action string) bool {
	for _, x := range AutomaticAllowList {
		if x == action {
			return true
		}
	}
	return false
}

// ReadRoles: the read identity of an agent step (admin cannot be chosen).
var ReadRoles = []string{"auditor", "analyst", "dba"}

// Flow limits and ceilings.
const (
	MaxSteps               = 6
	MaxOutputs             = 8
	MaxEnumValues          = 8
	MaxTextChars           = 500
	MaxClauses             = 8
	MaxBranches            = 12
	DefaultActionsPerRun   = 20
	MaxActionsPerRun       = 200
	DefaultAutomaticPerDay = 50
	MaxAutomaticPerDay     = 1000
	DefaultRunsPerHour     = 120
	MaxRunsPerHour         = 2000
	DefaultDailyTokens     = 200000
	MaxDailyTokens         = 2000000
)

// Limits: the limits of a flow (0 = default).
type Limits struct {
	MaxActionsPerRun   int `json:"max_actions_per_run,omitempty"`
	MaxAutomaticPerDay int `json:"max_automatic_per_day,omitempty"`
	RunsPerHour        int `json:"runs_per_hour,omitempty"`
	DailyTokenBudget   int `json:"daily_token_budget,omitempty"`
}

// Agents: limits, ceilings, read roles and the automatic allow list as the agent list answers them.
const (
	AgentDefaultRunsPerHour = 6
	AgentDefaultStepsPerRun = 6
	AgentDefaultToolCalls   = 10
	AgentDefaultDailyTokens = 200000
	AgentMaxRunsPerHour     = 60
	AgentMaxStepsPerRun     = 12
	AgentMaxToolCalls       = 30
	AgentMaxDailyTokens     = 2000000
	AgentMaxConcurrentRuns  = 2
)

// AgentLimits: the limits of an agent.
type AgentLimits struct {
	RunsPerHour int `json:"runs_per_hour"`
	StepsPerRun int `json:"steps_per_run"`
	ToolCalls   int `json:"tool_calls_per_run"`
	DailyTokens int `json:"daily_token_budget"`
}

// AgentDefaultLimits are the default limits of an agent.
func AgentDefaultLimits() AgentLimits {
	return AgentLimits{RunsPerHour: AgentDefaultRunsPerHour, StepsPerRun: AgentDefaultStepsPerRun, ToolCalls: AgentDefaultToolCalls, DailyTokens: AgentDefaultDailyTokens}
}

// AgentCeilings are the fixed ceilings of an agent's limits.
func AgentCeilings() AgentLimits {
	return AgentLimits{RunsPerHour: AgentMaxRunsPerHour, StepsPerRun: AgentMaxStepsPerRun, ToolCalls: AgentMaxToolCalls, DailyTokens: AgentMaxDailyTokens}
}

// AgentReadRoles: the read identity of an agent (admin cannot be chosen).
var AgentReadRoles = []string{"auditor", "analyst", "dba"}

// AgentAutomaticAllowList: write tools an agent may apply without a person.
var AgentAutomaticAllowList = []string{"open_person_tickets"}

// AgentAutomaticAllowed reports whether a write tool may be applied without a person.
func AgentAutomaticAllowed(tool string) bool {
	for _, x := range AgentAutomaticAllowList {
		if x == tool {
			return true
		}
	}
	return false
}
