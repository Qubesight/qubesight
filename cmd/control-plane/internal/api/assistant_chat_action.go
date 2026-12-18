// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The action hint of Ask AI on the built-in local model (2.0.141, lab build 15). "Create an alert rule for failed logins" went to the question pipeline as a data question: a one-year scan, ClickHouse hit
// its memory limit, and after 126 s the user was told the provider did not answer in time. The local engine has no write tools (creating or changing needs the external engine's proposal cards), so a
// request to DO something is recognised before anything else runs and answered at once with a fixed text: what was asked, where on the product's own pages it is done, and, when an external model's
// write tools really cover it, that Ask AI with an external model can propose it. No model call, no query.
//
// The detection is one table (below): an action verb together with a product object the chat's write tools or the product's own pages act on. Questions ("how many alert rules fired", "list reports",
// "how many alert rules fired") are not actions: a leading question word or data verb rules the sentence out.
//
// HOW-TO FORMS (2.0.141, lab: "How do I create a report?" went to the data pipeline, 194 s, and was answered with "10,842 events ... operation: CREATE", while its Turkish twin was handled): a
// "how do I / how can I / how to / where do I / can you show me how to / is there a way to / what are the steps to" question whose verb is an action verb of the table and that names a product
// object is the same request asked as a question. It gets the same fixed answer, worded as the "how" it asks (actionRequest.HowTo: where it is done, no "I cannot create"). The Turkish forms
// ("nasil olustururum", "nereden eklerim", "nasil silinir") are the same rule (detectHowTo). A how-to sentence whose verb is not an action verb ("how do I find the report created by X") or
// that names no object stays a question for the pipeline; "how many ...", "which users created ...", "show reports created by ..." never match.

import (
	"regexp"
	"strings"
	"time"
	"unicode"
)

// actionClass is what the user wants done to the object.
type actionClass string

const (
	actCreate actionClass = "create"
	actChange actionClass = "change"
	actDelete actionClass = "delete"
	// actConfigure: "configure / set up the settings of ..." (2.0.141 build 19: licence, certificate, notifications, model).
	actConfigure actionClass = "configure"
	// actLocate: "where do I find / enter / see / open ..." a product object (2.0.141 build 20: "Where do I find the licence?"): answered with the object's page.
	actLocate actionClass = "locate"
)

// actionObject is a product object an action request can name. coverage lists the classes the external engine's chat write tools (aiWriteTools) cover for it: only then does the answer say that
// Ask AI with an external model can do it. A test ties the covered pairs to the tool names so the claim stays true.
type actionObject struct {
	key      string
	coverage []actionClass
	nounEN   string // "an alert rule" (after the gerund: "Creating an alert rule")
	nounTR   string // "alarm kurali" (before the verbal noun: "Alarm kurali olusturmak")
	pathEN   []string
	pathTR   []string
	tool     string // the chat write tool that covers the object ("" = none)
	// leadOnly: the object is a common word of activity questions ("user", "source", "model"); outside a how-to question it counts only in an imperative sentence that starts with the verb ("add a user",
	// "kullanici ekle"), so "users that create tables" or "failed logins of user X" can never become an action request.
	leadOnly bool
}

// actionPages are the labels of the menu path of each page, with the dictionary key each label comes from: the test checks that the key is still in ui/src/lib/nav.ts and that the dictionary
// still says the same words, so the path cannot drift unnoticed.
type actionLabel struct {
	key    string // dictionary key (nav.ts labelKey), e.g. "assurance.alerts.tabRules"
	file   string // dictionary file base name under ui/src/i18n/dictionaries
	en, tr string
}

var (
	lblAssurance = actionLabel{"assurance.nav.group", "assurance", "Assurance Center", "Güvence Merkezi"}
	lblAlerts    = actionLabel{"assurance.nav.alerts", "assurance", "Alerts & Notifications", "Alarmlar ve Bildirim"}
	lblRules     = actionLabel{"assurance.alerts.tabRules", "assurance", "Rules", "Kurallar"}
	lblSensitive = actionLabel{"assurance.nav.sensitive", "assurance", "Sensitive Data", "Hassas Veri"}
	lblMasking   = actionLabel{"masking.tab", "masking", "Masking", "Maskeleme"}
	lblReports   = actionLabel{"hubs.nav.reports", "hubs", "Reports", "Raporlar"}
	lblCreateAI  = actionLabel{"aiBuilder.tab", "aiBuilder", "Create with AI", "AI ile oluştur"}
	lblDelivers  = actionLabel{"hubs.reports.deliveries", "hubs", "Scheduled deliveries", "Zamanlanmış gönderimler"}
	lblTickets   = actionLabel{"personTickets.nav", "personTickets", "Tickets", "Ticket'lar"}
	// 2.0.141 build 19: the other product objects a how-to question names (data sources, users, roles, notifications, licence, backup, certificate, model).
	lblStreams  = actionLabel{"hubs.nav.streams", "hubs", "Stream Sources", "Akış Kaynakları"}
	lblIdentity = actionLabel{"assurance.nav.identity", "assurance", "Identity & Access", "Kimlik ve Erişim"}
	lblAccounts = actionLabel{"assurance.identity.tabUsers", "assurance", "Accounts", "Hesaplar"}
	lblSettings = actionLabel{"hubs.nav.settings", "hubs", "Settings", "Ayarlar"}
	lblNotify   = actionLabel{"hubs.settings.notify", "hubs", "Notifications", "Bildirimler"}
	lblLicense  = actionLabel{"hubs.settings.license", "hubs", "License", "Lisans"}
	lblTLS      = actionLabel{"hubs.settings.tls", "hubs", "Web certificate (HTTPS)", "Web sertifikası (HTTPS)"}
	lblModel    = actionLabel{"hubs.settings.assistant", "hubs", "Assistant", "Asistan"}
	lblDataBk   = actionLabel{"hubs.nav.data", "hubs", "Data and Backup", "Veri ve Yedekleme"}
	lblBackup   = actionLabel{"hubs.data.backup", "hubs", "Backup", "Yedekleme"}
)

// actionPaths: the menu path of each object's page, in the order the user clicks.
var actionPaths = map[string][]actionLabel{
	"alert_rule":      {lblAssurance, lblAlerts, lblRules},
	"report":          {lblReports, lblCreateAI},
	"report_delivery": {lblReports, lblDelivers},
	"person_ticket":   {lblAssurance, lblTickets},
	"masking":         {lblAssurance, lblSensitive, lblMasking},
	"data_source":     {lblStreams},
	"user":            {lblAssurance, lblIdentity, lblAccounts},
	"role":            {lblAssurance, lblIdentity, lblAccounts},
	"notification":    {lblSettings, lblNotify},
	"license":         {lblSettings, lblLicense},
	"backup":          {lblDataBk, lblBackup},
	"certificate":     {lblSettings, lblTLS},
	"model":           {lblSettings, lblModel},
}

// actionObjects: the objects. The first four are the ones the chat's write tools act on (ai_changes.go: create_alert_rule, update_alert_rule, create_saved_report, create_report_delivery,
// open_person_tickets); masking has a page and no chat tool.
var actionObjects = map[string]actionObject{
	"alert_rule": {key: "alert_rule", coverage: []actionClass{actCreate, actChange}, tool: "create_alert_rule", nounEN: "an alert rule", nounTR: "alarm kuralı"},
	"report":     {key: "report", coverage: []actionClass{actCreate}, tool: "create_saved_report", nounEN: "a report", nounTR: "rapor"},
	"report_delivery": {key: "report_delivery", coverage: []actionClass{actCreate}, tool: "create_report_delivery",
		nounEN: "a scheduled report delivery", nounTR: "zamanlanmış rapor gönderimi"},
	"person_ticket": {key: "person_ticket", coverage: []actionClass{actCreate}, tool: "open_person_tickets", nounEN: "a ticket", nounTR: "ticket"},
	"masking":       {key: "masking", nounEN: "masking", nounTR: "maskeleme"},
	"data_source":   {key: "data_source", nounEN: "a data source", nounTR: "veri kaynağı", leadOnly: true},
	"user":          {key: "user", nounEN: "a user", nounTR: "kullanıcı", leadOnly: true},
	"role":          {key: "role", nounEN: "a role", nounTR: "rol", leadOnly: true},
	"notification":  {key: "notification", nounEN: "a notification channel", nounTR: "bildirim kanalı", leadOnly: true},
	"license":       {key: "license", nounEN: "the licence", nounTR: "lisans", leadOnly: true},
	"backup":        {key: "backup", nounEN: "a backup", nounTR: "yedek", leadOnly: true},
	"certificate":   {key: "certificate", nounEN: "the web certificate", nounTR: "web sertifikası", leadOnly: true},
	"model":         {key: "model", nounEN: "the assistant model", nounTR: "asistan modeli", leadOnly: true},
}

func init() {
	for k, o := range actionObjects {
		for _, l := range actionPaths[k] {
			o.pathEN, o.pathTR = append(o.pathEN, l.en), append(o.pathTR, l.tr)
		}
		actionObjects[k] = o
	}
}

// actionObjectWords: the words that name an object. EN words are exact (singular and plural); TR words are stems (Turkish adds suffixes: kurali, kurallarini, raporu).
var actionObjectWords = []struct {
	object string
	en     []string
	trStem []string
}{
	{"report_delivery", []string{"delivery", "deliveries", "subscription", "subscriptions"}, []string{"gonderim", "abonelik"}},
	{"person_ticket", []string{"ticket", "tickets"}, []string{"ticket", "bilet"}},
	{"masking", []string{"masking", "mask", "masks"}, []string{"maske"}},
	{"report", []string{"report", "reports"}, []string{"rapor"}},
	{"alert_rule", []string{"rule", "rules", "alert", "alerts", "alarm", "alarms"}, []string{"kural", "uyari", "alarm"}},
	{"data_source", []string{"source", "sources", "datasource", "datasources", "integration", "integrations"}, []string{"kayna", "entegrasyon"}},
	{"user", []string{"user", "users"}, []string{"kullanici"}},
	{"role", []string{"role", "roles"}, []string{"rol"}},
	{"notification", []string{"notification", "notifications", "channel", "channels", "smtp"}, []string{"bildirim", "kanal", "smtp"}},
	{"license", []string{"license", "licenses", "licence", "licences"}, []string{"lisans"}},
	{"backup", []string{"backup", "backups"}, []string{"yedek"}},
	{"certificate", []string{"certificate", "certificates", "cert", "https", "tls"}, []string{"sertifika"}},
	{"model", []string{"model", "models", "llm"}, []string{"model"}},
}

// actionVerb is one action verb. EN words are exact tokens ("set up" is two tokens); TR stems take the suffix set below (trVerbSuffixes) so "kur" matches "kurun" and "kurar" but not "kural".
// objects limits the verb to those objects (empty = any): "send" and "schedule" are about reports, "open" about tickets, "mute" about alerts.
type actionVerb struct {
	class   actionClass
	en      [][]string
	trStems []string
	objects []string
	// deliver: with a report this is a scheduled delivery, not a saved report ("schedule the report every Monday", "raporu her pazartesi gonder").
	deliver bool
}

var actionVerbs = []actionVerb{
	{class: actCreate, en: [][]string{{"create"}, {"add"}, {"make"}, {"build"}, {"define"}, {"set", "up"}, {"setup"}}, trStems: []string{"olustur", "ekle", "tanimla", "kur", "hazirla"}},
	{class: actCreate, en: [][]string{{"open"}}, trStems: []string{"ac"}, objects: []string{"person_ticket"}},
	{class: actCreate, en: [][]string{{"schedule"}, {"send"}}, trStems: []string{"zamanla", "gonder"}, objects: []string{"report", "report_delivery"}, deliver: true},
	{class: actCreate, en: [][]string{{"save"}}, trStems: []string{"kaydet", "kayded"}, objects: []string{"report"}},
	{class: actChange, en: [][]string{{"change"}, {"update"}, {"edit"}, {"modify"}, {"rename"}, {"enable"}, {"disable"}, {"activate"}, {"deactivate"}, {"pause"}, {"turn", "on"}, {"turn", "off"}, {"switch", "on"}, {"switch", "off"}},
		trStems: []string{"degistir", "guncelle", "duzenle", "etkinlestir", "aktiflestir", "durdur"}},
	{class: actChange, trStems: []string{"birak"}, objects: nil, en: nil}, // "devre disi birak": handled with its two lead words in matchActionVerb
	{class: actChange, en: [][]string{{"mute"}, {"silence"}, {"ignore"}}, trStems: []string{"sustur", "yoksay"}, objects: []string{"alert_rule"}},
	{class: actDelete, en: [][]string{{"delete"}, {"remove"}}, trStems: []string{"sil", "kaldir"}},
	// 2.0.141 build 19: verbs of the other product objects (users, data sources, licence, backup, certificate, model...).
	{class: actConfigure, en: [][]string{{"configure"}, {"reconfigure"}}, trStems: []string{"yapilandir", "ayarla"}},
	{class: actCreate, en: [][]string{{"upload"}, {"install"}, {"import"}, {"load"}, {"register"}, {"connect"}, {"apply"}, {"renew"}}, trStems: []string{"yukle"},
		objects: []string{"data_source", "license", "certificate", "model", "backup"}},
	{class: actCreate, en: [][]string{{"take"}}, trStems: []string{"al"}, objects: []string{"backup"}},
}

// trVerbSuffixes: what a Turkish request form adds to a verb stem (imperative, polite, aorist, "can you", "let's", "to ..."). The forms are folded (no Turkish letters).
var trVerbSuffixes = []string{"", "n", "in", "un", "yin", "yun", "yiniz", "yunuz", "r", "ur", "ir", "ar", "er", "yar", "yer", "abilir", "ebilir", "yabilir", "yebilir", "sana", "sene", "sun", "sin",
	"alim", "elim", "yalim", "yelim", "mak", "mek"}

// actionQuestionWords: a sentence that starts with one of these asks something; it is not an action. EN question words and auxiliaries; TR question words.
var actionQuestionWords = map[string]bool{
	"who": true, "whom": true, "whose": true, "what": true, "which": true, "when": true, "where": true, "why": true, "how": true, "whether": true,
	"did": true, "does": true, "do": true, "is": true, "are": true, "was": true, "were": true, "has": true, "have": true, "had": true,
	"kim": true, "kime": true, "kimin": true, "ne": true, "nedir": true, "hangi": true, "hangisi": true, "kac": true, "nasil": true, "neden": true, "nicin": true, "niye": true, "nerede": true,
}

// actionDataVerbs: a sentence that starts with one of these asks to see or count something; it is not an action (even when it names an alert rule or a report).
var actionDataVerbs = map[string]bool{
	"show": true, "list": true, "display": true, "give": true, "tell": true, "find": true, "count": true, "get": true, "see": true, "view": true, "explain": true, "describe": true,
	"search": true, "look": true, "check": true, "summarize": true, "summarise": true, "compare": true, "export": true, "download": true, "print": true,
	"goster": true, "listele": true, "say": true, "bul": true, "ver": true, "anlat": true, "acikla": true, "ozetle": true,
}

// actionPreamble: the polite lead-in that does not change what the sentence is ("please", "can you", "I want to", "let's").
var actionPreamble = map[string]bool{
	"please": true, "kindly": true, "can": true, "could": true, "would": true, "will": true, "you": true, "i": true, "want": true, "to": true, "need": true, "like": true, "d": true, "ll": true,
	"let": true, "s": true, "now": true, "just": true, "also": true, "then": true, "and": true, "so": true, "go": true, "ahead": true, "help": true, "me": true, "us": true, "my": true,
	"lutfen": true, "simdi": true, "bana": true, "bir": true,
}

var actionFold = strings.NewReplacer("İ", "i", "I", "i", "ı", "i", "ç", "c", "Ç", "c", "ş", "s", "Ş", "s", "ğ", "g", "Ğ", "g", "ö", "o", "Ö", "o", "ü", "u", "Ü", "u")

// actionTokens lower-cases a sentence, folds the Turkish letters to ASCII and splits it into words (an apostrophe splits: the Turkish "Ticket'lari" (plural suffix, dotless i) -> "ticket", "lari").
func actionTokens(q string) []string {
	s := strings.ToLower(actionFold.Replace(q))
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// trVerbForm reports whether tok is a request form of one of the stems.
func trVerbForm(tok string, stems []string) bool {
	for _, st := range stems {
		if !strings.HasPrefix(tok, st) {
			continue
		}
		rest := tok[len(st):]
		for _, sf := range trVerbSuffixes {
			if rest == sf {
				return true
			}
		}
	}
	return false
}

// matchActionVerb matches a verb at position i: its class, the number of tokens it takes and the verb's entry.
func matchActionVerb(toks []string, i int) (*actionVerb, int) {
	for vi := range actionVerbs {
		v := &actionVerbs[vi]
		for _, seq := range v.en {
			if i+len(seq) > len(toks) {
				continue
			}
			ok := true
			for j, w := range seq {
				if toks[i+j] != w {
					ok = false
					break
				}
			}
			if ok {
				return v, len(seq)
			}
		}
		if len(v.trStems) > 0 && trVerbForm(toks[i], v.trStems) {
			if len(v.en) == 0 { // "devre disi birak": the verb is "birak" and only counts after "devre disi"
				if i >= 2 && toks[i-2] == "devre" && toks[i-1] == "disi" {
					return v, 1
				}
				continue
			}
			return v, 1
		}
	}
	return nil, 0
}

// actionObjectAt names the object a token is, "" when it is none.
func actionObjectAt(tok string) string {
	for _, o := range actionObjectWords {
		for _, w := range o.en {
			if tok == w {
				return o.object
			}
		}
		for _, st := range o.trStem {
			if strings.HasPrefix(tok, st) {
				return o.object
			}
		}
	}
	return ""
}

// actionRequest is what the detector found.
type actionRequest struct {
	Class  actionClass
	Object string
	// HowTo: the request is asked as a how-to question ("how do I create a report?"): the answer says where it is done.
	HowTo bool
}

// detectAction decides whether the message asks to DO something to a product object (create, change, delete) and, if so, what. A question is never an action.
func detectAction(q string) (actionRequest, bool) {
	toks := actionTokens(q)
	if r, ok := detectLocate(q, toks); ok {
		return r, true
	}
	if r, ok := detectHowTo(toks); ok {
		return r, true
	}
	// Any other "how to" sentence (no action verb or no product object in it) is a question: it goes on as before.
	for i, t := range toks {
		if t == "nasil" || (t == "how" && i+1 < len(toks) && (toks[i+1] == "to" || toks[i+1] == "do" || toks[i+1] == "can" || toks[i+1] == "should" || toks[i+1] == "would" || toks[i+1] == "does")) {
			return actionRequest{}, false
		}
	}
	first := 0
	for first < len(toks) && actionPreamble[toks[first]] {
		first++
	}
	if first >= len(toks) || actionQuestionWords[toks[first]] || actionDataVerbs[toks[first]] {
		return actionRequest{}, false
	}
	for i := 0; i < len(toks); i++ {
		v, n := matchActionVerb(toks, i)
		if v == nil {
			continue
		}
		// The nearest object (EN: after the verb; TR: usually before it, "alarm kurali olustur"); an object word that belongs to the verb itself ("schedule") is skipped.
		best, bestDist := "", 1<<30
		for j, t := range toks {
			if j >= i && j < i+n {
				continue
			}
			obj := actionObjectAt(t)
			if obj == "" {
				continue
			}
			if len(v.objects) > 0 && !containsStr(v.objects, obj) {
				continue
			}
			if actionObjects[obj].leadOnly && !actionVerbLeads(toks, i, n, first) {
				continue
			}
			// English puts the object after the verb; a Turkish verb stem is recognised by its TR spelling, an English one by its EN word.
			if isEnglishVerbToken(toks[i]) && j < i {
				continue
			}
			d := j - i
			if d < 0 {
				d = -d
			}
			if d < bestDist {
				best, bestDist = obj, d
			}
		}
		if best == "" {
			continue
		}
		if v.deliver && best == "report" {
			best = "report_delivery"
		}
		return actionRequest{Class: v.class, Object: best}, true
	}
	return actionRequest{}, false
}

// actionTrailParticles: the question particles that may follow a Turkish verb ("olusturabilir misin").
var actionTrailParticles = map[string]bool{"mi": true, "mu": true, "misin": true, "musun": true, "misiniz": true, "musunuz": true, "lutfen": true}

// actionVerbLeads: the verb at i (n tokens) leads the sentence: English, the first word after the polite lead-in; Turkish, the last word (before a question particle). Objects of leadOnly count only then.
func actionVerbLeads(toks []string, i, n, first int) bool {
	if isEnglishVerbToken(toks[i]) {
		return i == first
	}
	k := len(toks)
	for k > 0 && actionTrailParticles[toks[k-1]] {
		k--
	}
	return i+n == k
}

// ---- how-to forms ----

// howToLead: the words that may stand in front of a how-to head ("can you please show me how to ...", "I don't know how to ...", "quick question: where do I ..."); every token in front of the head
// must be one of these, so a sentence that merely contains "how to" somewhere later ("who created it, how to ...") is not taken.
var howToLead = map[string]bool{
	"please": true, "kindly": true, "can": true, "could": true, "would": true, "will": true, "you": true, "i": true, "me": true, "us": true, "my": true, "to": true, "the": true, "d": true, "ll": true, "m": true,
	"hi": true, "hello": true, "hey": true, "ok": true, "okay": true, "so": true, "and": true, "also": true, "then": true, "now": true, "just": true, "thanks": true, "thank": true,
	"show": true, "tell": true, "explain": true, "teach": true, "walk": true, "through": true, "guide": true, "help": true, "let": true, "know": true, "wonder": true, "wondering": true, "was": true, "am": true,
	"dont": true, "don": true, "t": true, "not": true, "sure": true, "understand": true, "figure": true, "out": true, "trying": true, "need": true, "want": true, "like": true, "do": true, "any": true, "idea": true,
	"quick": true, "question": true, "learn": true, "find": true, "looking": true, "look": true, "for": true, "if": true, "whether": true, "it": true, "is": true, "possible": true, "anyone": true, "someone": true,
	"s": true, "what": true, "about": true, "ask": true, "say": true, "a": true, "in": true, "this": true, "product": true, "app": true, "here": true, "qubesight": true,
}

// howToAux / howToSubject: "how do I", "how can we", "where should one", "how would a user".
var howToAux = map[string]bool{"do": true, "can": true, "should": true, "would": true, "could": true, "may": true, "might": true, "will": true, "does": true}
var howToSubject = map[string]bool{"i": true, "we": true, "you": true, "one": true, "someone": true, "anyone": true, "people": true, "users": true, "admins": true, "everyone": true}
var howToDet = map[string]bool{"a": true, "an": true, "the": true}
var howToNoun = map[string]bool{"user": true, "admin": true, "administrator": true, "person": true, "analyst": true, "auditor": true, "customer": true}
var howToWayNoun = map[string]bool{"way": true, "ways": true, "process": true, "procedure": true, "method": true, "command": true, "step": true, "steps": true, "button": true, "page": true, "option": true, "menu": true,
	"screen": true, "tab": true, "instructions": true, "guide": true, "tutorial": true, "place": true}

// howToFiller: words between the head and the verb ("how do I quickly create ...", "where can I actually add ...").
var howToFiller = map[string]bool{"quickly": true, "easily": true, "properly": true, "correctly": true, "manually": true, "actually": true, "newly": true, "also": true, "then": true, "first": true, "just": true,
	"ever": true, "even": true, "go": true, "about": true, "myself": true, "simply": true, "best": true, "safely": true}

// howToSubjectEnd returns the index after a how-to subject at i ("i", "one", "a user"), -1 when there is none.
func howToSubjectEnd(toks []string, i int) int {
	if i >= len(toks) {
		return -1
	}
	if howToSubject[toks[i]] {
		return i + 1
	}
	if howToDet[toks[i]] && i+1 < len(toks) && howToNoun[toks[i+1]] {
		return i + 2
	}
	return -1
}

// howToHeadEnd returns the index after a how-to head that starts at i, -1 when none starts there. The heads: how to | how do/can/should... I | where to | where do/can... I | what is/are the way/steps
// to | is there a way/button/page to | what do I (need to) do to | which page/menu/tab do/can I use/open/go to to.
func howToHeadEnd(toks []string, i int) int {
	at := func(j int) string {
		if j < len(toks) {
			return toks[j]
		}
		return ""
	}
	switch toks[i] {
	case "how", "where":
		if at(i+1) == "to" {
			return i + 2
		}
		if howToAux[at(i+1)] {
			return howToSubjectEnd(toks, i+2)
		}
	case "what":
		j := i + 1
		if at(j) == "is" || at(j) == "are" || at(j) == "s" {
			j++
			if at(j) == "the" {
				j++
			}
			for k := 0; k < 3 && j < len(toks) && !howToWayNoun[toks[j]]; k++ { // "the best / easiest / quickest way"
				j++
			}
			if howToWayNoun[at(j)] && (at(j+1) == "to" || at(j+1) == "for") {
				return j + 2
			}
			return -1
		}
		if at(j) == "do" || at(j) == "should" || at(j) == "would" {
			if n := howToSubjectEnd(toks, j+1); n >= 0 {
				j = n
				if at(j) == "need" || at(j) == "have" {
					j++
					if at(j) == "to" {
						j++
					}
				}
				if at(j) == "do" && at(j+1) == "to" {
					return j + 2
				}
			}
		}
	case "is", "s":
		if at(i+1) == "there" || (toks[i] == "s" && at(i+1) == "there") {
			j := i + 2
			if howToDet[at(j)] || at(j) == "any" {
				j++
			}
			if howToWayNoun[at(j)] && (at(j+1) == "to" || at(j+1) == "for") {
				return j + 2
			}
		}
	case "which":
		if howToWayNoun[at(i+1)] && howToAux[at(i+2)] {
			if n := howToSubjectEnd(toks, i+3); n >= 0 {
				j := n
				for j < len(toks) && (toks[j] == "use" || toks[j] == "open" || toks[j] == "click" || toks[j] == "go" || toks[j] == "select" || toks[j] == "to" && j+1 < len(toks) && toks[j+1] == "to") {
					j++
				}
				if at(j) == "to" {
					return j + 1
				}
			}
		}
	case "steps", "step", "way", "ways", "instructions", "guide", "tutorial", "procedure", "process", "method":
		if at(i+1) == "to" || at(i+1) == "for" {
			return i + 2
		}
	}
	return -1
}

// trHowToSuffix: what a Turkish how-to form adds to a verb stem (the folded forms: olustururum, olusturabilirim, olusturulur, olusturulabilir, eklerim, eklenir, silinir, olusturmak, olusturmayi ...).
var trHowToSuffix = regexp.MustCompile(`^(il|ul|in|un|n|l)?(abil|ebil|yabil|yebil)?(ir|ur|ar|er|r)?(im|um|iz|uz|sin|sun|ayim|eyim|yayim|yeyim|maliyim|meliyim)?$|^(mak|mek|ma|me|mayi|meyi|manin|menin|masi|mesi|mam|mem)$`)

// trHowToVerb: tok is a how-to form of one of the stems (the request forms of trVerbForm and the forms above).
func trHowToVerb(tok string, stems []string) bool {
	if trVerbForm(tok, stems) {
		return true
	}
	for _, st := range stems {
		if rest, ok := strings.CutPrefix(tok, st); ok && rest != "" && trHowToSuffix.MatchString(rest) {
			return true
		}
	}
	return false
}

// trHowToMarker: the tokens that make a Turkish sentence a how-to / where question: nasil (how), nereden / nerede / nereye (where from / where / where to), "yolu" / "yontemi" / "adimlari" (the way, the steps),
// and "hangi sayfadan / menuden / ekrandan" (from which page).
func trHowToMarker(toks []string, i int) bool {
	switch toks[i] {
	case "nasil", "nereden", "nerede", "nereye", "yolu", "yontemi", "adimlari", "adimi":
		return true
	case "hangi":
		return i+1 < len(toks) && (toks[i+1] == "sayfadan" || toks[i+1] == "menuden" || toks[i+1] == "ekrandan" || toks[i+1] == "sekmeden" || toks[i+1] == "butondan")
	}
	return false
}

// nearestActionObject names the object nearest to the verb at i (n tokens), limited by the verb's objects; from/to bound the search (token indexes). "" when none.
func nearestActionObject(toks []string, v *actionVerb, i, n, from, to int) string {
	best, bestDist := "", 1<<30
	for j := max(from, 0); j < min(to, len(toks)); j++ {
		if j >= i && j < i+n {
			continue
		}
		obj := actionObjectAt(toks[j])
		if obj == "" || (len(v.objects) > 0 && !containsStr(v.objects, obj)) {
			continue
		}
		if d := max(j-i, i-j); d < bestDist {
			best, bestDist = obj, d
		}
	}
	return best
}

// detectHowTo recognises the how-to forms of an action request (see the header). English: a how-to head (howToHeadEnd) at the start of the sentence, after a lead-in of polite words only, and an action
// verb right after it (filler words skipped), with its object after it. Turkish: a how-to marker (trHowToMarker) next to a how-to form of an action verb and the object word within the sentence.
func detectHowTo(toks []string) (actionRequest, bool) {
	// English
	for i := 0; i < len(toks); i++ {
		if i > 0 && !howToLead[toks[i-1]] {
			break // the lead-in is polite words only
		}
		end := howToHeadEnd(toks, i)
		if end < 0 {
			continue
		}
		j := end
		for k := 0; k < 3 && j < len(toks) && howToFiller[toks[j]]; k++ {
			j++
		}
		if j >= len(toks) || !isEnglishVerbToken(toks[j]) {
			return actionRequest{}, false
		}
		v, n := matchActionVerb(toks, j)
		if v == nil {
			return actionRequest{}, false
		}
		obj := nearestActionObject(toks, v, j, n, j+n, j+n+8)
		if obj == "" {
			return actionRequest{}, false
		}
		if v.deliver && obj == "report" {
			obj = "report_delivery"
		}
		return actionRequest{Class: v.class, Object: obj, HowTo: true}, true
	}
	// Turkish
	marker := -1
	for i := range toks {
		if trHowToMarker(toks, i) {
			marker = i
			break
		}
	}
	if marker < 0 {
		return actionRequest{}, false
	}
	for i := range toks {
		if max(i-marker, marker-i) > 7 {
			continue
		}
		for vi := range actionVerbs {
			v := &actionVerbs[vi]
			if len(v.trStems) == 0 || len(v.en) == 0 && !(i >= 2 && toks[i-2] == "devre" && toks[i-1] == "disi") || !trHowToVerb(toks[i], v.trStems) {
				continue
			}
			obj := nearestActionObject(toks, v, i, 1, i-6, i+7)
			if obj == "" {
				continue
			}
			if v.deliver && obj == "report" {
				obj = "report_delivery"
			}
			return actionRequest{Class: v.class, Object: obj, HowTo: true}, true
		}
	}
	return actionRequest{}, false
}

// ---- "where is it" forms (build 20) ----
//
// "Where do I find the licence?" / "Where do I enter the licence key?" / "Where can I see my backups?" / "Lisansi nerede bulurum?" / "Lisans anahtarini nereye girerim?" ask WHERE a product object
// is, not for the customer's data: the answer is the object's page (the action table's path). Deliberately narrow, so that data questions about the same words stay data ("where do users log in
// from", "how can I see who deleted a table yesterday", "show the reports created by X"): a how/where head, one of the locate verbs right after it, the object right after the verb (articles
// skipped), and nothing after the object but a few page words ("key", "status", "page", "settings"); no number and no time of its own.

// locateVerbsEN: the verbs of a "where is it" question.
var locateVerbsEN = map[string]bool{"find": true, "enter": true, "see": true, "view": true, "open": true, "locate": true, "check": true, "access": true, "put": true, "type": true, "paste": true}

// locateTrailEN: the words that may follow the object ("the licence key", "my licence status", "the backup page").
var locateTrailEN = map[string]bool{"key": true, "keys": true, "status": true, "page": true, "screen": true, "settings": true, "setting": true, "info": true, "information": true, "details": true, "number": true,
	"file": true, "expiry": true, "in": true, "qubesight": true, "the": true, "product": true, "app": true, "here": true, "tab": true, "section": true, "menu": true}

// locateDet: the words between the verb and the object.
var locateDet = map[string]bool{"the": true, "a": true, "an": true, "my": true, "our": true, "your": true, "this": true, "current": true, "new": true, "its": true, "web": true, "https": true, "assistant": true}

// locateStemsTR: the stems of the Turkish locate verbs (bul = find, gor = see, gir = enter, goruntule = view, ac = open, kontrol = check).
var locateStemsTR = []string{"bul", "gor", "gir", "goruntule", "ac", "kontrol"}

// locateTrailTR: the words that may stand next to the object in a Turkish locate question ("lisans anahtarini", "yedekleme sayfasini").
var locateTrailTR = map[string]bool{"anahtar": true, "anahtari": true, "anahtarini": true, "kod": true, "kodu": true, "kodunu": true, "sayfa": true, "sayfasi": true, "sayfasini": true, "ekran": true, "ekrani": true,
	"ekranini": true, "ayar": true, "ayari": true, "ayarlari": true, "ayarini": true, "bilgi": true, "bilgisi": true, "bilgilerini": true, "durum": true, "durumu": true, "durumunu": true, "bu": true, "su": true,
	"benim": true, "bizim": true, "urun": true, "urunde": true, "urunun": true, "qubesight": true, "de": true, "da": true, "dosya": true, "dosyasi": true, "dosyasini": true, "sekme": true, "sekmesi": true, "menu": true,
	"menude": true, "mi": true, "mu": true, "nerede": true, "nereden": true, "nereye": true, "nasil": true}

// actionObjectEN names the object an English token is (exact words only: the Turkish stems of actionObjectAt must not match English words).
func actionObjectEN(tok string) string {
	for _, o := range actionObjectWords {
		for _, w := range o.en {
			if tok == w {
				return o.object
			}
		}
	}
	return ""
}

// detectLocate recognises the "where is it" forms (see above).
func detectLocate(q string, toks []string) (actionRequest, bool) {
	if len(toks) == 0 || len(toks) > 10 || strings.IndexFunc(q, unicode.IsDigit) >= 0 || hasFollowCue(q) {
		return actionRequest{}, false
	}
	if _, _, ok := questionTimeRange(q, time.Now().UTC()); ok {
		return actionRequest{}, false
	}
	// English
	for i := 0; i < len(toks); i++ {
		if i > 0 && !howToLead[toks[i-1]] {
			break
		}
		j, bare := -1, false
		if toks[i] == "where" && i+1 < len(toks) && (toks[i+1] == "is" || toks[i+1] == "are" || toks[i+1] == "s") {
			j, bare = i+2, true // "where is the licence?"
		} else if toks[i] == "how" || toks[i] == "where" {
			j = howToHeadEnd(toks, i)
		}
		if j < 0 {
			continue
		}
		for k := 0; k < 3 && j < len(toks) && howToFiller[toks[j]]; k++ {
			j++
		}
		if !bare {
			if j >= len(toks) || !locateVerbsEN[toks[j]] {
				return actionRequest{}, false
			}
			j++
		}
		for k := 0; k < 2 && j < len(toks) && locateDet[toks[j]]; k++ {
			j++
		}
		if j >= len(toks) {
			return actionRequest{}, false
		}
		obj := actionObjectEN(toks[j])
		if obj == "" {
			return actionRequest{}, false
		}
		for _, t := range toks[j+1:] {
			if !locateTrailEN[t] {
				return actionRequest{}, false
			}
		}
		return actionRequest{Class: actLocate, Object: obj, HowTo: true}, true
	}
	// Turkish: a where / how marker, a locate verb form and the object, nothing else but page words.
	if len(toks) > 6 {
		return actionRequest{}, false
	}
	marker, verb, obj := false, false, ""
	for i, t := range toks {
		switch {
		case trHowToMarker(toks, i):
			marker = true
		case locateTrailTR[t]:
		case trHowToVerb(t, locateStemsTR) && !verb:
			verb = true
		case actionObjectAt(t) != "" && obj == "":
			obj = actionObjectAt(t)
		default:
			return actionRequest{}, false
		}
	}
	if !marker || !verb || obj == "" {
		return actionRequest{}, false
	}
	return actionRequest{Class: actLocate, Object: obj, HowTo: true}, true
}

// locateNoun: the object with its definite article ("a user" -> "the user").
func locateNounEN(o actionObject) string {
	if rest, ok := strings.CutPrefix(o.nounEN, "an "); ok {
		return "the " + rest
	}
	if rest, ok := strings.CutPrefix(o.nounEN, "a "); ok {
		return "the " + rest
	}
	return o.nounEN
}

// isEnglishVerbToken: the token is one of the English verb words (so the object must come after it).
func isEnglishVerbToken(tok string) bool {
	for vi := range actionVerbs {
		for _, seq := range actionVerbs[vi].en {
			if len(seq) > 0 && seq[0] == tok {
				return true
			}
		}
	}
	return false
}

// actionCovered: the external engine's chat write tools cover this class on this object.
func (o actionObject) covered(c actionClass) bool {
	for _, k := range o.coverage {
		if k == c {
			return true
		}
	}
	return false
}

var actionGerundEN = map[actionClass]string{actCreate: "Creating", actChange: "Changing", actDelete: "Deleting", actConfigure: "Configuring"}
var actionVerbalTR = map[actionClass]string{actCreate: "oluşturmak", actChange: "değiştirmek", actDelete: "silmek", actConfigure: "yapılandırmak"}

// actionHintText is the fixed answer of an action request on the local engine, in the answer language ("en" or anything else = Turkish).
func actionHintText(lang string, r actionRequest) string {
	o := actionObjects[r.Object]
	if r.Class == actLocate {
		if lang == "en" {
			return upperFirstEN(locateNounEN(o)) + " is on the product's own page: " + strings.Join(o.pathEN, " → ") + "."
		}
		return upperFirstTR(o.nounTR) + " ürünün kendi sayfasında: " + strings.Join(o.pathTR, " → ") + "."
	}
	ext := o.covered(r.Class)
	if lang == "en" {
		var b strings.Builder
		if !r.HowTo {
			b.WriteString("Ask AI on the built-in local model answers questions about your activity data; it cannot create or change things. ")
		}
		b.WriteString(actionGerundEN[r.Class] + " " + o.nounEN + " is done on the product's own page")
		if len(o.pathEN) > 0 {
			b.WriteString(": " + strings.Join(o.pathEN, " → "))
		}
		b.WriteString(".")
		if ext {
			b.WriteString(" You can also ask for it in Ask AI with an external model: it proposes the change and you confirm it.")
		}
		return b.String()
	}
	var b strings.Builder
	if !r.HowTo {
		b.WriteString("Yerleşik yerel modeldeki Ask AI etkinlik verisi hakkındaki soruları yanıtlar; bir şey oluşturamaz ya da değiştiremez. ")
	}
	b.WriteString(upperFirstTR(o.nounTR) + " " + actionVerbalTR[r.Class] + " ürünün kendi sayfasında yapılır")
	if len(o.pathTR) > 0 {
		b.WriteString(": " + strings.Join(o.pathTR, " → "))
	}
	b.WriteString(".")
	if ext {
		b.WriteString(" İsterseniz Ask AI'da harici bir modelle de isteyebilirsiniz: değişikliği öneri olarak sunar, onayı siz verirsiniz.")
	}
	return b.String()
}

func upperFirstEN(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// upperFirstTR upper-cases the first letter of a Turkish phrase ("alarm kurali" -> "Alarm kurali"); the Turkish dotted/dotless i pair is kept right (dotted i -> dotted capital I, dotless i -> plain I).
func upperFirstTR(s string) string {
	rs := []rune(s)
	if len(rs) == 0 {
		return s
	}
	rs[0] = unicode.TurkishCase.ToUpper(rs[0])
	return string(rs)
}
