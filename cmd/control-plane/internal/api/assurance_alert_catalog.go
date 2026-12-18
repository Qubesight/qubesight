// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// The catalogue of alarm rule kinds: the "New rule" editor draws, for every kind, what is monitored, the selectable conditions (states), the parameters
// (default, lower/upper bound, unit) and the preview sentence from here. The catalogue is kept exactly in step with the evaluators: a condition is listed only if
// its evaluator really detects it (test: TestAlertKindCatalogMatchesEvaluators). Parameter limits are also
// validated at save (validateCatalogParams).

// AlertKindOption is a selectable condition of a kind or the value of a choice parameter.
type AlertKindOption struct {
	Value string `json:"value"`
	Label Loc    `json:"label"`
	// Desc describes the state in which the condition produces an alarm; the {param} placeholders are filled with the rule's value in the editor.
	Desc Loc `json:"desc"`
}

// AlertKindParam is a kind-specific parameter.
type AlertKindParam struct {
	Key  string `json:"key"`
	Type string `json:"type"` // int | number | bool | enum | text | regex | report
	// Optional: can be left empty (the key is removed from the parameters, the evaluator's own default applies).
	Optional bool              `json:"optional,omitempty"`
	Label    Loc               `json:"label"`
	Hint     Loc               `json:"hint"`
	Default  any               `json:"default,omitempty"`
	Min      *int              `json:"min,omitempty"`
	Max      *int              `json:"max,omitempty"`
	Unit     string            `json:"unit,omitempty"` // minutes | hours | days | percent | count | rows
	Options  []AlertKindOption `json:"options,omitempty"`
	// ForConditions: meaningful only while one of these conditions is selected (the editor hides it in the other states).
	ForConditions []string `json:"for_conditions,omitempty"`
	Advanced      bool     `json:"advanced,omitempty"`
}

// AlertKindInfo is the definition of a rule kind.
type AlertKindInfo struct {
	Kind     string `json:"kind"`
	Label    Loc    `json:"label"`
	Desc     Loc    `json:"desc"`
	Category string `json:"category"`
	Severity string `json:"severity"`
	// Mode: event (newly arriving events; every match is an alarm) | state (the current state; the alarm resolves by itself when the condition is fixed).
	Mode string `json:"mode"`
	// Conditions are the selectable conditions; the selection is written to the ConditionsParam parameter (an array if ConditionsMulti, otherwise a single value).
	Conditions      []AlertKindOption `json:"conditions,omitempty"`
	ConditionsParam string            `json:"conditions_param,omitempty"`
	ConditionsMulti bool              `json:"conditions_multi,omitempty"`
	ConditionsLabel Loc               `json:"conditions_label"`
	Params          []AlertKindParam  `json:"params"`
	// Scoped: the sensitive object scope (min_level or groups) is selected.
	Scoped bool `json:"scoped,omitempty"`
	// Simulate: can be tried with a synthetic event (the Simulate endpoint).
	Simulate bool `json:"simulate,omitempty"`
	// Example is the preview sentence (the {param} and {conditions} placeholders are filled in the editor).
	Example Loc `json:"example"`
	// Defaults is the initial parameters of a new rule.
	Defaults map[string]any `json:"defaults"`
}

func ip(n int) *int { return &n }

// Common (advanced) event rule parameters.
var (
	paramMaxAge = AlertKindParam{Key: "max_event_age_hours", Type: "int", Default: 72, Min: ip(1), Max: ip(8760), Unit: "hours", Advanced: true,
		Label: L("En eski olay yaşı", "Oldest event age"),
		Hint:  L("Bundan eski zaman damgalı olaylar (ör. geç gelen arşiv) alarm üretmez.", "Events with an older timestamp (e.g. a late archive) raise no alert.")}
	paramIncludeRestored = AlertKindParam{Key: "include_restored", Type: "bool", Default: false, Advanced: true,
		Label: L("Arşivden geri yüklenen kayıtları da değerlendir", "Also evaluate records restored from archives"),
		Hint:  L("Yalnız canlı akışı olmayan kurulumlar için; canlı akış da varsa aynı olay için iki alarm doğar.", "Only for installations without a live feed; with a live feed the same event raises two alerts.")}
	paramAutoResolve = AlertKindParam{Key: "auto_resolve_hours", Type: "int", Default: 72, Min: ip(0), Max: ip(8760), Unit: "hours", Advanced: true,
		Label: L("Tekrarlanmayan alarmı kapat", "Close an alert that does not recur"),
		Hint:  L("Açık alarm bu süre boyunca yeniden görülmezse otomatik çözülür (0 = hiç).", "An open alert that is not seen again for this long is resolved automatically (0 = never).")}
	paramExcludeUsers = AlertKindParam{Key: "exclude_users_regex", Type: "regex", Optional: true, Advanced: true,
		Label: L("Hariç tutulan kullanıcılar (düzenli ifade)", "Excluded users (regular expression)"),
		Hint:  L("Eşleşen DB kullanıcıları alarm üretmez. Boşsa yerleşik sistem hesabı listesi kullanılır.", "Matching DB users raise no alert. Empty uses the built-in system-account list.")}
)

func opOptions() []AlertKindOption {
	o := func(v, tr, en, dtr, den string) AlertKindOption {
		return AlertKindOption{Value: v, Label: L(tr, en), Desc: L(dtr, den)}
	}
	return []AlertKindOption{
		o("SELECT", "SELECT (okuma)", "SELECT (read)", "hassas nesne okunduğunda", "a sensitive object is read"),
		o("INSERT", "INSERT (ekleme)", "INSERT (insert)", "hassas nesneye kayıt eklendiğinde", "a row is inserted into a sensitive object"),
		o("UPDATE", "UPDATE / MERGE (güncelleme)", "UPDATE / MERGE (update)", "hassas nesnede kayıt güncellendiğinde", "a row in a sensitive object is updated"),
		o("DELETE", "DELETE (silme)", "DELETE (delete)", "hassas nesneden kayıt silindiğinde", "a row is deleted from a sensitive object"),
		o("TRUNCATE", "TRUNCATE (tabloyu boşaltma)", "TRUNCATE (empty the table)", "hassas tablo TRUNCATE ile boşaltıldığında", "a sensitive table is emptied with TRUNCATE"),
		o("DDL", "DDL (CREATE / ALTER / DROP)", "DDL (CREATE / ALTER / DROP)", "hassas nesnede şema değişikliği yapıldığında", "the schema of a sensitive object is changed"),
		o("DCL", "DCL (GRANT / REVOKE)", "DCL (GRANT / REVOKE)", "hassas nesne üzerinde yetki verilip alındığında", "privileges on a sensitive object are granted or revoked"),
		o("EXEC", "EXEC (prosedür çalıştırma)", "EXEC (run a procedure)", "hassas nesne bir prosedür çağrısında kullanıldığında", "a sensitive object is used in a procedure call"),
	}
}

func opt(v, tr, en, dtr, den string) AlertKindOption {
	return AlertKindOption{Value: v, Label: L(tr, en), Desc: L(dtr, den)}
}

// alertKindCatalog returns the definition of every supported rule kind (sorted by kind).
func alertKindCatalog() []AlertKindInfo {
	ev, st := "event", "state"
	cat := []AlertKindInfo{
		{Kind: "object_op", Label: L("Hassas nesne işlemi", "Sensitive object operation"), Category: AlertCatData, Severity: "high", Mode: ev, Scoped: true, Simulate: true,
			Desc: L("Hassas olarak sınıflandırılmış bir tablo/nesne üzerinde seçtiğiniz SQL işlemleri çalıştığında alarm üretir. Her yeni olay (kullanıcı + nesne) bir alarmdır.",
				"Raises an alert when the SQL operations you pick run against a table/object classified as sensitive. Each new event (user + object) is an alert."),
			ConditionsParam: "ops", ConditionsMulti: true, Conditions: opOptions(), ConditionsLabel: L("Hangi işlemler alarm üretsin?", "Which operations raise an alert?"),
			Params:   []AlertKindParam{paramExcludeUsers, paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("Hassas bir nesnede {conditions} işlemi görüldüğünde alarm üretir.", "Raises an alert when {conditions} is seen on a sensitive object."),
			Defaults: map[string]any{"ops": []string{"DELETE", "TRUNCATE"}, "min_level": "high", "max_event_age_hours": 72}},
		{Kind: "mass_read", Label: L("Toplu okuma", "Mass read"), Category: AlertCatData, Severity: "high", Mode: ev, Scoped: true, Simulate: true,
			Desc: L("Bir kullanıcı kısa sürede çok sayıda hassas nesne okuması yaptığında (olası veri sızdırma) alarm üretir.",
				"Raises an alert when one user reads sensitive objects very many times in a short period (possible exfiltration)."),
			Params: []AlertKindParam{
				{Key: "threshold", Type: "int", Default: 1000, Min: ip(1), Max: ip(100000000), Unit: "count", Label: L("Okuma eşiği", "Read threshold"), Hint: L("Pencere içinde bu kadar ya da daha fazla hassas okuma.", "This many or more sensitive reads within the window.")},
				{Key: "window_minutes", Type: "int", Default: 10, Min: ip(1), Max: ip(1440), Unit: "minutes", Label: L("Zaman penceresi", "Time window"), Hint: L("Okumaların sayıldığı süre.", "The period over which reads are counted.")},
				paramExcludeUsers, paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("Bir kullanıcı {window_minutes} dakika içinde hassas nesnelerde en az {threshold} okuma yaptığında alarm üretir.", "Raises an alert when one user performs at least {threshold} reads on sensitive objects within {window_minutes} minutes."),
			Defaults: map[string]any{"threshold": 1000, "window_minutes": 10, "min_level": "high", "max_event_age_hours": 72}},
		{Kind: "off_hours", Label: L("Mesai dışı erişim", "Off-hours access"), Category: AlertCatData, Severity: "medium", Mode: ev, Scoped: true, Simulate: true,
			Desc: L("Hassas nesnelere mesai saatleri dışında (ve isteğe bağlı olarak hafta sonu) erişildiğinde alarm üretir.",
				"Raises an alert when sensitive objects are accessed outside business hours (and optionally at weekends)."),
			ConditionsParam: "ops", ConditionsMulti: true, Conditions: opOptions(), ConditionsLabel: L("Hangi işlemler sayılsın?", "Which operations count?"),
			Params: []AlertKindParam{
				{Key: "start_hour", Type: "int", Default: 8, Min: ip(0), Max: ip(23), Unit: "hour", Label: L("Mesai başlangıcı (saat)", "Business hours start (hour)"), Hint: L("0-23", "0-23")},
				{Key: "end_hour", Type: "int", Default: 19, Min: ip(1), Max: ip(24), Unit: "hour", Label: L("Mesai bitişi (saat)", "Business hours end (hour)"), Hint: L("1-24; başlangıçtan büyük olmalı.", "1-24; must be after the start.")},
				{Key: "weekdays_only", Type: "bool", Default: true, Label: L("Hafta sonu tümüyle mesai dışı", "Weekends are entirely off-hours"), Hint: L("Etkinken cumartesi ve pazar günü her erişim mesai dışı sayılır.", "When on, any access on Saturday or Sunday counts as off-hours.")},
				{Key: "timezone", Type: "text", Optional: true, Label: L("Saat dilimi", "Time zone"), Hint: L("Ör. Europe/Istanbul. Boşsa sistem saat dilimi.", "E.g. Europe/Istanbul. Empty uses the system time zone."), Advanced: true},
				paramExcludeUsers, paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("Hassas bir nesnede {start_hour}:00-{end_hour}:00 dışında {conditions} işlemi görüldüğünde alarm üretir.", "Raises an alert when {conditions} is seen on a sensitive object outside {start_hour}:00-{end_hour}:00."),
			Defaults: map[string]any{"start_hour": 8, "end_hour": 19, "weekdays_only": true, "min_level": "high", "max_event_age_hours": 72}},
		{Kind: sensitiveReadKind, Label: L("Hassas veri okuma (kişi)", "Sensitive data read (person)"), Category: AlertCatData, Severity: "medium", Mode: ev, Scoped: true, Simulate: true,
			Desc: L("Hesap dizininde gerçek bir kişiye eşlenmiş bir hesap (uygulama/servis hesabı değil) hassas işaretli bir nesneyi pencere içinde eşikten fazla okuduğunda alarm üretir. Kişi + nesne başına günde en çok bir alarm; kural başına günlük üst sınır vardır; uygulama hesabı olarak işaretlenen ve Guardium'da ignore edilen hesaplar alarm üretmez.",
				"Raises an alert when an account mapped to a real person in the account directory (not an application/service account) reads a sensitive object more often than the threshold within the window. At most one alert per person + object per day, with a daily cap per rule; accounts marked as application accounts and accounts ignored in Guardium raise nothing."),
			Params: []AlertKindParam{
				{Key: "threshold", Type: "int", Default: sensitiveReadDefThreshold, Min: ip(1), Max: ip(100000), Unit: "count", Label: L("Okuma eşiği", "Read threshold"), Hint: L("Pencere içinde aynı nesnede bu kadar ya da daha fazla okuma.", "This many or more reads of the same object within the window.")},
				{Key: "window_minutes", Type: "int", Default: sensitiveReadDefWindow, Min: ip(1), Max: ip(1440), Unit: "minutes", Label: L("Zaman penceresi", "Time window"), Hint: L("Okumaların sayıldığı süre.", "The period over which reads are counted.")},
				{Key: "max_alerts_per_day", Type: "int", Default: sensitiveReadDefDayCap, Min: ip(1), Max: ip(sensitiveReadMaxDayCap), Unit: "count", Label: L("Günlük alarm üst sınırı", "Daily alert cap"), Hint: L("Kural bir günde (UTC) en çok bu kadar yeni alarm açar; açık alarmlar güncellenmeye devam eder.", "The rule opens at most this many new alerts per day (UTC); open alerts keep being updated.")},
				{Key: "persons_only", Type: "bool", Default: true, Label: L("Yalnız kişiye eşlenmiş hesaplar", "Only accounts mapped to a person"), Hint: L("Devre dışıyken hesap dizininde olmayan hesaplar da alarm üretir; servis/uygulama hesapları hiçbir zaman.", "When off, accounts missing from the account directory alert too; service/application accounts never do."), Advanced: true},
				paramExcludeUsers, paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("Kişiye eşlenmiş bir hesap {window_minutes} dakika içinde aynı hassas nesneyi en az {threshold} kez okuduğunda alarm üretir.", "Raises an alert when an account mapped to a person reads the same sensitive object at least {threshold} times within {window_minutes} minutes."),
			Defaults: map[string]any{"threshold": sensitiveReadDefThreshold, "window_minutes": sensitiveReadDefWindow, "max_alerts_per_day": sensitiveReadDefDayCap, "persons_only": true, "min_level": "medium", "max_event_age_hours": 72, "auto_resolve_hours": 24}},
		{Kind: "priv_change", Label: L("Yetki / hesap değişikliği", "Privilege / account change"), Category: AlertCatData, Severity: "high", Mode: ev, Simulate: true,
			Desc: L("Herhangi bir veritabanında yetki verme/alma (GRANT, REVOKE) ya da hesap oluşturma/değiştirme (CREATE/ALTER/DROP USER, rol) komutu çalıştığında alarm üretir; kullanıcı ve sunucu başına bir alarm.",
				"Raises an alert when a privilege (GRANT, REVOKE) or account (CREATE/ALTER/DROP USER, role) command runs on any database; one alert per user and server."),
			Params:   []AlertKindParam{paramExcludeUsers, paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("Bir kullanıcı GRANT/REVOKE ya da hesap yönetimi komutu çalıştırdığında alarm üretir.", "Raises an alert when a user runs GRANT/REVOKE or an account-management command."),
			Defaults: map[string]any{"max_event_age_hours": 72}},
		{Kind: "audit_disable", Label: L("Denetimin kapatılması", "Audit disabled"), Category: AlertCatData, Severity: "critical", Mode: ev, Simulate: true,
			Desc: L("Oracle, SQL Server, PostgreSQL, MySQL, MongoDB ya da Couchbase'de denetimi/günlüklemeyi kapatan ya da azaltan bir komut görüldüğünde alarm üretir.",
				"Raises an alert when a command that disables or reduces auditing/logging is seen on Oracle, SQL Server, PostgreSQL, MySQL, MongoDB or Couchbase."),
			Params:   []AlertKindParam{paramExcludeUsers, paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("Bir veritabanında denetimi kapatan/azaltan komut çalıştığında alarm üretir.", "Raises an alert when a command disabling/reducing auditing runs on a database."),
			Defaults: map[string]any{"max_event_age_hours": 72}},
		{Kind: "login_burst", Label: L("Başarısız giriş yoğunluğu", "Failed login burst"), Category: AlertCatAuth, Severity: "high", Mode: ev, Simulate: true,
			Desc: L("Aynı kullanıcı ve istemciden kısa sürede çok sayıda başarısız veritabanı girişi olduğunda (kaba kuvvet) alarm üretir.",
				"Raises an alert when the same user and client fail to log in to a database many times in a short period (brute force)."),
			Params: []AlertKindParam{
				{Key: "threshold", Type: "int", Default: 5, Min: ip(2), Max: ip(100000), Unit: "count", Label: L("Başarısız giriş eşiği", "Failed-login threshold"), Hint: L("Pencere içinde bu kadar ya da daha fazla başarısız giriş (en az 2).", "This many or more failed logins within the window (at least 2).")},
				{Key: "window_minutes", Type: "int", Default: 10, Min: ip(1), Max: ip(1440), Unit: "minutes", Label: L("Zaman penceresi", "Time window"), Hint: L("Başarısız girişlerin sayıldığı süre.", "The period over which failures are counted.")},
				paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("Aynı kullanıcı ve istemciden {window_minutes} dakika içinde en az {threshold} başarısız giriş olduğunda alarm üretir.", "Raises an alert when the same user and client fail at least {threshold} logins within {window_minutes} minutes."),
			Defaults: map[string]any{"threshold": 5, "window_minutes": 10, "max_event_age_hours": 72}},
		{Kind: "security_detection", Label: L("Güvenlik tespiti (SQL enjeksiyonu, kurcalama)", "Security detection (SQL injection, tampering)"), Category: AlertCatData, Severity: "critical", Mode: ev,
			Desc: L("Güvenlik panosunun desen tespitlerinden biri (SQL enjeksiyonu türleri, veri/şema kurcalama, zararlı saklı yordam, yetki yükseltme) görüldüğünde alarm üretir; koşul panodakiyle aynıdır. Eşik, gruplama ve isteğe bağlı \"ardından kurcalama\" ilişkilendirmesi seçilebilir.",
				"Raises an alert when one of the Security dashboard's pattern detections (SQL injection kinds, data/schema tampering, malicious stored procedure, privilege escalation) is seen; the condition is the same as on the dashboard. Threshold, grouping and an optional \"followed by tampering\" correlation can be chosen."),
			Params: []AlertKindParam{
				{Key: "detector", Type: "enum", Default: "sqli_any", Label: L("Tespit", "Detection"), Hint: L("Güvenlik panosundaki tespit.", "The Security dashboard detection."),
					Options: []AlertKindOption{
						opt("sqli_any", "SQL enjeksiyonu (herhangi biri)", "SQL injection (any)", "", ""),
						opt("sqli_exploitation", "SQL enjeksiyonu - istismar", "SQL injection - exploitation", "", ""),
						opt("sqli_data", "SQL enjeksiyonu - veri çekme", "SQL injection - data access", "", ""),
						opt("sqli_command", "SQL enjeksiyonu - komut çalıştırma", "SQL injection - command execution", "", ""),
						opt("sqli_probing", "SQL enjeksiyonu - keşif", "SQL injection - probing", "", ""),
						opt("sqli_side_channel", "SQL enjeksiyonu - yan kanal", "SQL injection - side channel", "", ""),
						opt("data_tampering", "Veri kurcalama", "Data tampering", "", ""),
						opt("schema_tampering", "Şema kurcalama", "Schema tampering", "", ""),
						opt("malicious_proc", "Zararlı saklı yordam", "Malicious stored procedure", "", ""),
						opt("priv_esc", "Yetki yükseltme", "Privilege escalation", "", "")}},
				{Key: "threshold", Type: "int", Default: 1, Min: ip(1), Max: ip(100000), Unit: "count", Label: L("Olay eşiği", "Event threshold"), Hint: L("Pencere içinde bu kadar ya da daha fazla olay (1 = her olay).", "This many or more events within the window (1 = every event).")},
				{Key: "window_minutes", Type: "int", Default: 10, Min: ip(1), Max: ip(1440), Unit: "minutes", Label: L("Zaman penceresi", "Time window"), Hint: L("Eşik 1'den büyükse olayların sayıldığı süre.", "The period over which events are counted when the threshold is above 1.")},
				{Key: "group_by", Type: "enum", Default: "user_ip", Label: L("Gruplama", "Grouping"), Hint: L("Alarm hangi anahtar başına üretilir.", "What each alert is raised per."),
					Options: []AlertKindOption{opt("user_ip", "Kullanıcı + istemci IP", "User + client IP", "", ""), opt("user", "Kullanıcı", "User", "", ""), opt("ip", "İstemci IP", "Client IP", "", "")}},
				{Key: "followed_by", Type: "enum", Default: "", Optional: true, Label: L("Ardından", "Followed by"), Hint: L("Seçilirse yalnız tespitten sonra aynı kullanıcı + istemci veri/şema kurcalaması da yaptığında alarm üretir.", "If set, alerts only when the same user + client also tampers with data/schema after the detection."),
					Options: []AlertKindOption{opt("", "—", "—", "", ""), opt("tampering", "Veri/şema kurcalama", "Data/schema tampering", "", "")}},
				{Key: "follow_minutes", Type: "int", Default: 10, Min: ip(1), Max: ip(1440), Unit: "minutes", Label: L("İlişkilendirme süresi", "Correlation window"), Hint: L("Kurcalamanın tespitten en çok bu kadar sonra olması gerekir.", "The tampering must happen at most this long after the detection."), Advanced: true},
				paramExcludeUsers, paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("{detector} tespitinde alarm üretir.", "Raises an alert on the {detector} detection."),
			Defaults: map[string]any{"detector": "sqli_any", "threshold": 1, "window_minutes": 10, "group_by": "user_ip", "max_event_age_hours": 72}},
		{Kind: "guardium_alert", Label: L("Guardium politika alarmı", "Guardium policy alert"), Category: AlertCatPolicy, Severity: "medium", Mode: ev, Simulate: true,
			Desc: L("Guardium'un kendi politika kurallarının ürettiği (önem derecesi > 0) politika ihlallerini iletir; kural + politika + önem başına bir alarm.",
				"Forwards the policy violations raised by Guardium's own policy rules (severity > 0); one alert per rule + policy + severity."),
			Params:   []AlertKindParam{paramMaxAge, paramIncludeRestored, paramAutoResolve},
			Example:  L("Guardium bir politika ihlali (önem > 0) bildirdiğinde alarm üretir.", "Raises an alert when Guardium reports a policy violation (severity > 0)."),
			Defaults: map[string]any{"max_event_age_hours": 72}},
		{Kind: "source_silence", Label: L("Kaynak sessizliği", "Source silence"), Category: AlertCatSource, Severity: "high", Mode: st,
			Desc: L("Bir veritabanı sunucusundan beklenen log akışı kesildiğinde alarm üretir. Beklenen en uzun sessizlik varlığın kendi geçmiş ritminden öğrenilir; denetimin kapatıldığı ya da toplayıcının koptuğu durumları yakalar.",
				"Raises an alert when the expected log flow from a database server stops. The longest expected silence is learned from the asset's own history; catches disabled auditing or a disconnected collector."),
			Params: []AlertKindParam{
				{Key: "min_silence_minutes", Type: "int", Default: 60, Min: ip(1), Max: ip(100000), Unit: "minutes", Label: L("En kısa sessizlik", "Minimum silence"), Hint: L("Bundan kısa sessizlik hiçbir varlıkta alarm üretmez.", "No asset alerts on a silence shorter than this.")},
				{Key: "multiplier", Type: "int", Default: 3, Min: ip(1), Max: ip(100), Unit: "count", Label: L("Ritim çarpanı", "Rhythm multiplier"), Hint: L("Varlığın olağan en uzun boşluğunun kaç katı sessizlik alarm üretir.", "How many times the asset's usual longest gap counts as silence.")},
				{Key: "sparse_silence_hours", Type: "int", Default: 24, Min: ip(1), Max: ip(8760), Unit: "hours", Label: L("Seyrek varlık eşiği", "Sparse-asset threshold"), Hint: L("Seyrek log üreten varlıklar için sessizlik süresi.", "Silence period for assets that log sparsely.")},
				{Key: "mode", Type: "enum", Default: "auto", Label: L("Referans zaman", "Reference time"), Hint: L("Canlı akış varsa şimdi, yalnız arşiv varsa en son arşiv zamanı.", "Now when there is a live feed, the latest archive time when there is only an archive."),
					Options: []AlertKindOption{opt("auto", "Otomatik", "Automatic", "", ""), opt("live", "Canlı (şimdi)", "Live (now)", "", ""), opt("archive", "Arşiv (son kayıt)", "Archive (latest record)", "", "")}, Advanced: true},
				{Key: "lookback_days", Type: "int", Default: 14, Min: ip(1), Max: ip(365), Unit: "days", Label: L("Ritim öğrenme süresi", "Rhythm learning period"), Hint: L("Varlığın ritmi bu kadar günlük geçmişten öğrenilir.", "The asset's rhythm is learned from this many days of history."), Advanced: true},
				{Key: "forget_days", Type: "int", Default: 30, Min: ip(1), Max: ip(3650), Unit: "days", Label: L("Unutma süresi", "Forget after"), Hint: L("Bu kadar gündür hiç log göndermeyen varlık izlenmez.", "An asset that has not logged for this many days is no longer watched."), Advanced: true},
				{Key: "exclude_assets_regex", Type: "regex", Default: "^restore:", Optional: true, Label: L("Hariç tutulan varlıklar (düzenli ifade)", "Excluded assets (regular expression)"), Hint: L("Varsayılan: arşivden geri yüklenen (restore:) kaynaklar.", "Default: sources restored from archives (restore:)."), Advanced: true}},
			Example:  L("Bir veritabanı sunucusu olağan ritminin {multiplier} katından (en az {min_silence_minutes} dakika) uzun süre log göndermediğinde alarm üretir; akış dönünce alarm çözülür.", "Raises an alert when a database server sends no logs for longer than {multiplier}× its usual rhythm (at least {min_silence_minutes} minutes); resolved when the flow resumes."),
			Defaults: map[string]any{"mode": "auto", "min_silence_minutes": 60, "sparse_silence_hours": 24, "multiplier": 3, "lookback_days": 14, "forget_days": 30, "exclude_assets_regex": "^restore:"}},
		{Kind: "guardium_health", Label: L("Guardium sağlığı", "Guardium health"), Category: AlertCatSource, Severity: "high", Mode: st,
			Desc: L("Bağlı Guardium Central Manager'ların sağlık verisini (Managed Units, S-TAP, GIM, Buff Usage) izler. Seçtiğiniz durumlardan biri görüldüğünde alarm üretir, durum düzelince alarm kendiliğinden çözülür.",
				"Watches the health data of connected Guardium Central Managers (Managed Units, S-TAP, GIM, Buff Usage). Raises an alert when one of the selected conditions is seen; the alert resolves itself when the condition clears."),
			ConditionsParam: "checks", ConditionsMulti: true, ConditionsLabel: L("Hangi durumlar alarm üretsin?", "Which conditions raise an alert?"),
			Conditions: []AlertKindOption{
				opt("unit_down", "Guardium cihazı çevrimdışı", "Guardium appliance offline", "CM ya da yönetilen bir birim (kolektör, aggregator) en az {min_minutes} dakikadır çevrimdışı/erişilemiyor", "the CM or a managed unit (collector, aggregator) has been offline/unreachable for at least {min_minutes} minutes"),
				opt("unit_tls", "Guardium cihaz sertifikasına güvenilmiyor", "Guardium appliance certificate not trusted", "bir birim çalışıyor ama QubeSight sertifikasına en az {min_minutes} dakikadır güvenmiyor (S-TAP durumu okunamıyor)", "a unit is running but QubeSight has not trusted its certificate for at least {min_minutes} minutes (S-TAP status cannot be read)"),
				opt("agent_down", "S-TAP / Universal Connector pasif", "S-TAP / Universal Connector inactive", "bir S-TAP ya da UC en az {min_minutes} dakikadır pasif ya da kısmen pasif", "an S-TAP or UC has been inactive or partly inactive for at least {min_minutes} minutes"),
				opt("gim_fault", "GIM istemcisi sorunlu", "GIM client failing", "bir GIM istemcisinde modül işlemi en az {min_minutes} dakikadır başarısız ya da bekliyor", "a GIM client's module operation has been failing or pending for at least {min_minutes} minutes"),
				opt("stap_events", "S-TAP / GIM uyarı olayı", "S-TAP / GIM warning event", "son {window_minutes} dakikada S-TAP/GIM hata ya da uyarı olayı görüldü", "an S-TAP/GIM error or warning event was seen in the last {window_minutes} minutes"),
				opt("data_stale", "Sağlık verisi güncellenmiyor", "Health data not updating", "sağlık turu başarısız ya da {max_age_minutes} dakikadır yenilenmedi", "the health collection failed or has not refreshed for {max_age_minutes} minutes"),
				opt("resource", "Cihaz kaynağı kritik", "Appliance resource critical", "bir birimin diski %{disk_percent} üstünde ya da boş sniffer tamponu %{buffer_free_percent} altında", "a unit's disk is above {disk_percent}% or its free sniffer buffer is below {buffer_free_percent}%"),
			},
			Params: []AlertKindParam{
				{Key: "min_minutes", Type: "int", Optional: true, Min: ip(1), Max: ip(10080), Unit: "minutes", ForConditions: []string{"unit_down", "unit_tls", "agent_down", "gim_fault"}, Label: L("En az süre", "Minimum duration"), Hint: L("Durum bu kadar sürmeden alarm üretilmez. Boşsa: cihaz ve sertifika 10, ajan 15, GIM 60 dakika.", "No alert before the condition lasts this long. Empty: appliance and certificate 10, agent 15, GIM 60 minutes.")},
				{Key: "window_minutes", Type: "int", Default: 60, Min: ip(1), Max: ip(10080), Unit: "minutes", ForConditions: []string{"stap_events"}, Label: L("Olay penceresi", "Event window"), Hint: L("Uyarı olaylarına bakılan son süre.", "How far back warning events are looked at.")},
				{Key: "max_age_minutes", Type: "int", Default: 20, Min: ip(1), Max: ip(10080), Unit: "minutes", ForConditions: []string{"data_stale"}, Label: L("En eski sağlık verisi", "Oldest health data"), Hint: L("Sağlık verisi bundan eskiyse alarm.", "Alert when the health data is older than this.")},
				{Key: "disk_percent", Type: "int", Default: 90, Min: ip(1), Max: ip(100), Unit: "percent", ForConditions: []string{"resource"}, Label: L("Disk doluluk eşiği", "Disk usage threshold"), Hint: L("Kök ya da /var diski bu yüzdeyi aşarsa alarm.", "Alert when the root or /var disk exceeds this percentage.")},
				{Key: "buffer_free_percent", Type: "int", Default: 20, Min: ip(0), Max: ip(100), Unit: "percent", ForConditions: []string{"resource"}, Label: L("Boş tampon eşiği", "Free buffer threshold"), Hint: L("Buff Usage boş sniffer tamponu bu yüzdenin altına inerse alarm.", "Alert when the free sniffer buffer (Buff Usage) drops below this percentage.")}},
			Example:  L("Guardium'da şu durumlardan biri görüldüğünde alarm üretir; durum düzelince alarm çözülür:", "Raises an alert when one of these is seen on Guardium; resolved when the condition clears:"),
			Defaults: map[string]any{"checks": []string{"unit_down", "agent_down"}}},
		{Kind: "guardium_archive_gap", Label: L("Guardium arşiv boşluğu", "Guardium archive gap"), Category: AlertCatSource, Severity: "high", Mode: st,
			Desc: L("Guardium canlı (SNMP) kayıtlarını günlük arşivle karşılaştırır: arşiv gelmediğinde ya da canlı kaydın arşivde karşılığı bulunmadığında alarm üretir. Canlı kayıtlar hiçbir durumda silinmez.",
				"Compares Guardium live (SNMP) records with the daily archive: raises an alert when an archive did not arrive or a live record has no counterpart in the archive. Live records are never deleted."),
			ConditionsParam: "checks", ConditionsMulti: true, ConditionsLabel: L("Hangi durumlar alarm üretsin?", "Which conditions raise an alert?"),
			Conditions: []AlertKindOption{
				opt("archive_missing", "Guardium arşivi gelmedi", "Guardium archive did not arrive", "bir ünitenin {max_age_hours} saatten eski canlı kayıtları hiçbir arşivle karşılaştırılmadı (arşiv üretilmedi, indirilemedi ya da restore hata verdi)", "a unit's live records older than {max_age_hours} hours were never compared with an archive (not produced, not downloaded or the restore failed)"),
				opt("live_not_in_archive", "Canlı kayıt arşivde yok", "Live record missing from the archive", "arşiv restore edildikten sonra o ünitenin canlı kayıtlarından arşivde karşılığı olmayan kaldı", "after the archive was restored some of that unit's live records have no counterpart in it"),
			},
			Params: []AlertKindParam{
				{Key: "max_age_hours", Type: "int", Default: 36, Min: ip(1), Max: ip(720), Unit: "hours", ForConditions: []string{"archive_missing"}, Label: L("Arşiv bekleme süresi", "Archive waiting time"), Hint: L("Canlı kayıt bu kadar saat eskidiği halde arşivle karşılaştırılmadıysa alarm.", "Alert when a live record this old has still not been compared with an archive.")},
				{Key: "lookback_days", Type: "int", Default: 14, Min: ip(1), Max: ip(365), Unit: "days", Label: L("Bakılan geçmiş", "Look-back"), Hint: L("Bu kadar günlük canlı kayıt incelenir.", "This many days of live records are examined."), Advanced: true}},
			Example:  L("Guardium canlı kayıtları ile arşiv arasında şu durumlardan biri görüldüğünde alarm üretir:", "Raises an alert when one of these is seen between Guardium live records and the archive:"),
			Defaults: map[string]any{"checks": []string{"archive_missing", "live_not_in_archive"}, "max_age_hours": 36, "lookback_days": 14}},
		{Kind: "guardium_excessive", Label: L("Guardium aşırı aktivite", "Guardium excessive activity"), Category: AlertCatSource, Severity: "high", Mode: st,
			Desc: L("Daha önce diski doldurmayan ama son saatlerde Guardium'a aşırı kayıt yazmaya başlayan aktivite demetlerini (DB kullanıcısı + istemci + kaynak program) bulur ve bildirimde \"bu aktivite ignore edilsin mi?\" diye sorar. Ayarlar Boru Hattı → Gürültü yönetimi ile ortaktır; önce oradaki ön kontrolü yapın.",
				"Finds activity tuples (DB user + client + source program) that recently started writing excessive records to Guardium and asks in the notification whether to ignore them. Shares its settings with Pipeline → Noise management; run the pre-check there first."),
			Params: []AlertKindParam{
				{Key: "min_events_per_hour", Type: "number", Default: 20000, Label: L("Saatlik en az olay", "Minimum events per hour"), Hint: L("Bundan az olay üreten demet aday olmaz.", "A tuple producing fewer events is never a candidate.")},
				{Key: "ratio", Type: "number", Default: 5, Label: L("Taban çizgisine oran", "Ratio to baseline"), Hint: L("Son pencere, geçmiş ortalamanın en az bu katı olmalı.", "The recent window must be at least this many times the historical average.")},
				{Key: "min_share_percent", Type: "number", Default: 10, Label: L("Toplam içindeki pay (%)", "Share of total (%)"), Hint: L("Demetin toplam kayıt içindeki en az payı.", "The tuple's minimum share of all records.")},
				{Key: "baseline_days", Type: "int", Default: 7, Min: ip(1), Max: ip(90), Unit: "days", Label: L("Taban çizgisi süresi", "Baseline period"), Hint: L("Karşılaştırılan geçmiş.", "The history compared against."), Advanced: true},
				{Key: "interval_minutes", Type: "int", Default: 10, Min: ip(1), Max: ip(1440), Unit: "minutes", Label: L("Değerlendirme aralığı", "Evaluation interval"), Hint: L("Ağır sorgu; bu aralıktan sık çalışmaz.", "Heavy query; never runs more often than this."), Advanced: true}},
			Example:  L("Bir aktivite demeti taban çizgisinin {ratio} katından fazla ve saatte en az {min_events_per_hour} kayıt yazdığında ignore önerisiyle alarm üretir.", "Raises an alert with an ignore proposal when an activity tuple writes more than {ratio}× its baseline and at least {min_events_per_hour} records per hour."),
			Defaults: map[string]any{"window_hours": []int{3, 24}, "baseline_days": 7, "min_events_per_hour": 20000, "ratio": 5, "peak_factor": 2, "min_share_percent": 10, "max_candidates": 10, "interval_minutes": 10, "disk_warn_percent": 85, "disk_growth_points": 5}},
		{Kind: "change_unapproved", Label: L("Onaysız değişiklik (ticket yok)", "Unapproved change (no ticket)"), Category: AlertCatPolicy, Severity: "high", Mode: ev,
			Desc: L("Değişiklik kaydı uyumu (Güvence Merkezi → Değişiklik uyumu) bir veritabanı değişikliğini (varsayılan DDL + DCL) onaylı bir ServiceNow / Jira / REST / CSV kaydıyla eşleştiremediğinde alarm üretir. Kullanıcı ve sunucu başına tek alarm; eşleştirme kuralları ve kaynaklar Değişiklik uyumu ekranındadır. Kaynak tanımlı değilse hiçbir şey üretmez (Enterprise).",
				"Raises an alert when change reconciliation (Assurance Center → Change reconciliation) cannot match a database change (DDL + DCL by default) to an approved ServiceNow / Jira / REST / CSV ticket. One alert per user and server; matching rules and sources are on the Change reconciliation screen. Produces nothing while no source is configured (Enterprise)."),
			Example:  L("DBA1 kullanıcısı onaylı kayıt olmadan ALTER TABLE çalıştırdığında alarm üretir.", "Raises an alert when user DBA1 runs ALTER TABLE without an approved ticket."),
			Defaults: map[string]any{}},
		{Kind: "noise_burst", Label: L("Ani log patlaması (gürültü)", "Sudden log burst (noise)"), Category: AlertCatSource, Severity: "medium", Mode: st,
			Desc: L("Bir aktivite demetinin (DB kullanıcısı + istemci IP + kaynak program) son birkaç dakikada yazdığı SQL olayı sayısı eşiği ve kendi taban çizgisini aştığında alarm üretir. Tetikleme Boru Hattı → Gürültü yönetimi ayarlarındadır: öneri + onay (bildirimde Guardium'da ignore et / QubeSight'ta özetle) ya da otomatik (QubeSight özetlemesi süreli açılır, patlama bitince kapanır; Guardium'a dokunmaz). Eşikler de orada ayarlanır.",
				"Raises an alert when the SQL events an activity tuple (DB user + client IP + source program) wrote in the last few minutes exceed the threshold and its own baseline. Triggering is set under Pipeline → Noise management: proposal + approval (the notification offers ignore in Guardium / summarize in QubeSight) or automatic (QubeSight summarizing turns on for a limited time and off when the burst ends; Guardium is never touched). The thresholds are set there too."),
			Example:  L("Bir demet dakikada eşikten fazla SQL olayı ürettiğinde (Gürültü yönetimi ayarları) alarm üretir; öneri ya da otomatik özetleme ayara göre.", "Raises an alert when a tuple produces more SQL events per minute than the threshold (Noise management settings); proposal or automatic summarizing depending on the setting."),
			Defaults: map[string]any{}},
		{Kind: "cold_tier", Label: L("Kilitli depo (değiştirilemez arşiv)", "Locked store (immutable archive)"), Category: AlertCatIntegrity, Severity: "critical", Mode: st,
			Desc: L("Aktivite loglarının 10 dakikalık bloklar hâlinde kopyalandığı değiştirilemez (WORM, nesne kilitli) depoyu izler. Seçtiğiniz durumlardan biri görüldüğünde alarm üretir; durum düzelince alarm kendiliğinden çözülür. Kilitli depo devre dışıysa bu kural hiçbir şey üretmez.",
				"Watches the immutable (WORM, object-locked) store that activity logs are copied to in 10-minute blocks. Raises an alert when one of the selected conditions is seen; the alert resolves itself when the condition clears. Produces nothing while the locked store is off."),
			ConditionsParam: "checks", ConditionsMulti: true, ConditionsLabel: L("Hangi durumlar alarm üretsin?", "Which conditions raise an alert?"),
			Conditions: []AlertKindOption{
				opt("violation", "Log verisi kilitli kopyadan farklı (doğrulama hatası)", "Log data differs from the locked copy (verification failure)", "doğrulamada ClickHouse'taki loglarda kilitli kopyaya göre silinmiş, değiştirilmiş ya da sonradan eklenmiş satır bulundu", "verification found rows in ClickHouse deleted, modified or added later compared with the locked copy"),
				opt("lag", "Aktarım gecikti ya da hata veriyor (yükleme hatası)", "Export lagging or failing (upload failure)", "kilitli depoya aktarım {max_lag_minutes} dakikadan fazla geride ya da son 30 dakikada yükleme hatası verdi", "the export to the locked store is more than {max_lag_minutes} minutes behind or failed to upload in the last 30 minutes"),
				opt("store", "Depoya ulaşılamıyor / kilit zayıf / uzun kilit kurulamadı", "Store unreachable / lock weak / long-term lock not set", "depoya (MinIO/S3) ulaşılamıyor, bucket kilidi COMPLIANCE değil ya da saklama süresinden kısa, veya günlük dosyaların uzun kilidi bir saattir kurulamadı", "the store (MinIO/S3) is unreachable, the bucket lock is not COMPLIANCE or shorter than the retention, or the long-term lock on daily files could not be set for an hour"),
				opt("tamper", "Depoya müdahale (dosya gizlendi / üstüne yazıldı / değişti)", "Tampering (file hidden / overwritten / changed)", "kilitli depoda bir dosya silme işaretiyle gizlendi, üstüne yeni sürüm yazıldı ya da blok özeti tutmadı", "a file in the locked store was hidden with a delete marker, overwritten with a new version or its block digest did not match"),
			},
			Params: []AlertKindParam{
				{Key: "max_lag_minutes", Type: "int", Default: 60, Min: ip(10), Max: ip(10080), Unit: "minutes", ForConditions: []string{"lag"}, Label: L("Kabul edilen gecikme", "Accepted lag"), Hint: L("Aktarım bundan fazla geride kalırsa alarm (en az 10 dakika: bloklar 10 dakikalıktır).", "Alert when the export falls further behind than this (at least 10 minutes: blocks are 10 minutes long).")}},
			Example:  L("Kilitli depoda şu durumlardan biri görüldüğünde alarm üretir; durum düzelince alarm çözülür:", "Raises an alert when one of these is seen on the locked store; resolved when the condition clears:"),
			Defaults: map[string]any{"checks": []string{"violation", "lag", "store", "tamper"}, "max_lag_minutes": 60}},
		{Kind: "report", Label: L("Rapor", "Report"), Category: AlertCatData, Severity: "high", Mode: st,
			Desc: L("Kaydedilmiş bir raporu (kendi filtreleriyle) düzenli aralıkla, değerlendirme anına göre son N dakikalık pencerede çalıştırır. Rapor dolu ya da boş geldiğinde alarm üretir; e-postada raporun ilk satırları yer alır. Koşul ortadan kalkınca alarm kendiliğinden çözülür.",
				"Runs a saved report (with its own filters) at a regular interval over the last N minutes before each evaluation. Raises an alert when the report returns rows or comes back empty; the email carries the report's first rows. The alert resolves itself when the condition clears."),
			ConditionsParam: "condition", ConditionsLabel: L("Ne zaman alarm üretsin?", "When should it alert?"),
			Conditions: []AlertKindOption{
				opt("not_empty", "Rapor dolu gelirse", "Report returns rows", "son {window_minutes} içinde \"{report_name}\" raporu en az {min_rows} satır döndürdü", "the \"{report_name}\" report returned rows for the last {window_minutes} (minimum {min_rows})"),
				opt("empty", "Rapor boş gelirse", "Report comes back empty", "son {window_minutes} içinde \"{report_name}\" raporu hiç satır döndürmedi", "the \"{report_name}\" report returned no rows for the last {window_minutes}"),
			},
			Params: []AlertKindParam{
				{Key: "report_name", Type: "report", Label: L("Rapor", "Report"), Hint: L("Raporlar sayfasında kaydettiğiniz rapor; kayıtlı filtreleri ve sütunlarıyla çalışır (rapor sonradan değişirse kural da yeni hâlini kullanır).", "A report saved on the Reports page; it runs with its saved filters and columns (if the report changes later the rule uses the new version).")},
				{Key: "window_minutes", Type: "int", Default: 60, Min: ip(5), Max: ip(43200), Unit: "minutes", Label: L("Zaman penceresi", "Time window"), Hint: L("Her değerlendirmede rapor şimdiden geriye bu kadar süre için çalışır.", "On each evaluation the report runs for this long back from now."),
					Options: []AlertKindOption{opt("15", "Son 15 dakika", "Last 15 minutes", "", ""), opt("60", "Son 1 saat", "Last hour", "", ""), opt("240", "Son 4 saat", "Last 4 hours", "", ""), opt("1440", "Son 24 saat", "Last 24 hours", "", ""), opt("10080", "Son 7 gün", "Last 7 days", "", "")}},
				{Key: "min_rows", Type: "int", Default: 1, Min: ip(1), Max: ip(5000), Unit: "rows", ForConditions: []string{"not_empty"}, Label: L("En az satır", "Minimum rows"), Hint: L("Rapor en az bu kadar satır döndürürse alarm (1 = herhangi bir satır).", "Alert when the report returns at least this many rows (1 = any row).")},
				{Key: "interval_minutes", Type: "int", Default: 15, Min: ip(1), Max: ip(1440), Unit: "minutes", Label: L("Değerlendirme aralığı", "Evaluation interval"), Hint: L("Rapor bu sıklıkla çalıştırılır.", "The report runs this often.")},
				{Key: "sample_rows", Type: "int", Default: 5, Min: ip(0), Max: ip(20), Unit: "rows", Label: L("E-postadaki örnek satır", "Sample rows in the email"), Hint: L("Bildirimde gösterilecek ilk satır sayısı (en çok 20).", "How many of the first rows the notification shows (at most 20)."), Advanced: true}},
			Example:  L("{interval_minutes} aralıkla çalışır ve şu durumda alarm üretir:", "Runs every {interval_minutes} and raises an alert when:"),
			Defaults: map[string]any{"condition": "not_empty", "window_minutes": 60, "min_rows": 1, "interval_minutes": 15, "sample_rows": 5}},

		// ---- platform health ----
		{Kind: "health_component", Label: L("Platform bileşeni", "Platform component"), Category: AlertCatPlatform, Severity: "critical", Mode: st,
			Desc: L("ClickHouse, PostgreSQL, Redpanda, Worker gibi platform bileşenleri art arda yoklamada yanıt vermediğinde alarm üretir.", "Raises an alert when platform components such as ClickHouse, PostgreSQL, Redpanda or the Worker fail consecutive probes."),
			Params: []AlertKindParam{
				{Key: "consecutive_failures", Type: "int", Default: 2, Min: ip(1), Max: ip(100), Unit: "count", Label: L("Art arda başarısız yoklama", "Consecutive failed probes"), Hint: L("Yoklama 30 saniyede bir yapılır.", "A probe runs every 30 seconds.")},
				{Key: "critical_only", Type: "bool", Default: true, Label: L("Yalnız kritik bileşenler", "Critical components only"), Hint: L("Devre dışıyken isteğe bağlı bileşenler de izlenir.", "When off, optional components are watched too.")}},
			Example:  L("Bir platform bileşeni {consecutive_failures} yoklama üst üste yanıt vermediğinde alarm üretir.", "Raises an alert when a platform component fails {consecutive_failures} probes in a row."),
			Defaults: map[string]any{"consecutive_failures": 2, "critical_only": true}},
		{Kind: "health_disk", Label: L("Disk doluluğu", "Disk usage"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc:     L("ClickHouse veri diskinin doluluğu eşiği aştığında alarm üretir.", "Raises an alert when the ClickHouse data disk usage exceeds the threshold."),
			Params:   []AlertKindParam{{Key: "used_percent", Type: "int", Default: 85, Min: ip(1), Max: ip(100), Unit: "percent", Label: L("Doluluk eşiği", "Usage threshold"), Hint: L("Disk bu yüzdeyi aşınca alarm.", "Alert when the disk exceeds this percentage.")}},
			Example:  L("ClickHouse diski %{used_percent} doluluğu aştığında alarm üretir.", "Raises an alert when the ClickHouse disk exceeds {used_percent}% usage."),
			Defaults: map[string]any{"used_percent": 85}},
		// ---- server resources (2.0.139, health_host.go) ----
		{Kind: "health_host_disk", Label: L("Sunucu diski", "Server disk"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc: L("QubeSight'ın çalıştığı her sunucunun (kümede her düğüm) veri ve yedek diskini ölçer: uyarı eşiğinde orta, kritik eşikte yüksek önemli alarm üretir. Sunucu dizinleri bağlı değilse ClickHouse veri diski ölçülür; aynı dosya sistemi tek disktir.",
				"Measures the data and backup disks of every server QubeSight runs on (every node of a cluster): medium severity at the warning threshold, high at the critical threshold. Without the server directory mounts the ClickHouse data disk is measured; one file system is one disk."),
			Params: []AlertKindParam{
				{Key: "warn_percent", Type: "int", Default: 80, Min: ip(1), Max: ip(100), Unit: "percent", Label: L("Uyarı eşiği", "Warning threshold"), Hint: L("Disk (ya da inode) bu yüzdeyi geçince orta önemli alarm.", "Medium-severity alert when the disk (or its inodes) passes this percentage.")},
				{Key: "critical_percent", Type: "int", Default: 90, Min: ip(1), Max: ip(100), Unit: "percent", Label: L("Kritik eşik", "Critical threshold"), Hint: L("Bu yüzdeyi geçince alarm yüksek önemli olur.", "Above this percentage the alert becomes high severity.")}},
			Example:  L("Bir sunucu diski %{warn_percent} doluluğu geçince uyarı, %{critical_percent} doluluğu geçince kritik alarm üretir.", "Raises a warning when a server disk passes {warn_percent}% and a critical alert above {critical_percent}%."),
			Defaults: map[string]any{"warn_percent": 80, "critical_percent": 90}},
		{Kind: "health_host_memory", Label: L("Sunucu belleği", "Server memory"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc: L("Bir sunucunun belleği belirlenen süre boyunca eşiğin üstünde kalırsa alarm üretir. Yalnız sunucunun kendi ölçümüyle (sunucunun /proc'u bağlı) değerlendirilir; konteyner sınırıyla değerlendirilmez.",
				"Raises an alert when a server's memory stays above the threshold for the configured time. Evaluated only with the server's own measurement (the server's /proc is mounted), never with a container limit."),
			Params: []AlertKindParam{
				{Key: "percent", Type: "int", Default: 90, Min: ip(1), Max: ip(100), Unit: "percent", Label: L("Kullanım eşiği", "Usage threshold"), Hint: L("Kullanılan bellek bu yüzdenin üstünde kalırsa.", "When used memory stays above this percentage.")},
				{Key: "minutes", Type: "int", Default: 10, Min: ip(2), Max: ip(120), Unit: "minutes", Label: L("Süre", "Duration"), Hint: L("Ölçüm dakikada birdir; bu süre boyunca her ölçüm eşiğin üstünde olmalı.", "Measured once a minute; every measurement in this period must be above the threshold.")}},
			Example:  L("Bir sunucunun belleği {minutes} dakika boyunca %{percent} üstünde kalırsa alarm üretir.", "Raises an alert when a server's memory stays above {percent}% for {minutes} minutes."),
			Defaults: map[string]any{"percent": 90, "minutes": 10}},
		{Kind: "health_host_cpu", Label: L("Sunucu işlemcisi", "Server CPU"), Category: AlertCatPlatform, Severity: "medium", Mode: st,
			Desc: L("Bir sunucunun işlemci kullanımının 15 dakikalık ortalaması eşiğin üstündeyse alarm üretir. Yalnız sunucunun kendi ölçümüyle değerlendirilir.",
				"Raises an alert when a server's 15-minute CPU average is above the threshold. Evaluated only with the server's own measurement."),
			Params: []AlertKindParam{
				{Key: "percent", Type: "int", Default: 90, Min: ip(1), Max: ip(100), Unit: "percent", Label: L("15 dakikalık ortalama eşiği", "15-minute average threshold"), Hint: L("Bütün çekirdeklerin ortalaması.", "Average over all cores.")}},
			Example:  L("Bir sunucunun 15 dakikalık işlemci ortalaması %{percent} üstündeyse alarm üretir.", "Raises an alert when a server's 15-minute CPU average is above {percent}%."),
			Defaults: map[string]any{"percent": 90}},
		{Kind: "health_disk_forecast", Label: L("Disk dolma tahmini", "Disk fill-up forecast"), Category: AlertCatPlatform, Severity: "medium", Mode: st,
			Desc: L("Veri diski son günlerin büyüme hızıyla (7 günün medyanı) belirlenen günden kısa sürede disk koruması eşiğine (devre dışıysa %95) ulaşacaksa alarm üretir. Saklama süresi diske sığıyorsa ve 3 günden az ölçüm varken üretmez.",
				"Raises an alert when, at the recent growth rate (median of 7 days), the data disk will reach the disk guard threshold (95% when the guard is off) in fewer than the configured days. Not raised while the retention period fits on the disk or with fewer than 3 days of measurements."),
			Params: []AlertKindParam{
				{Key: "days", Type: "int", Default: 14, Min: ip(1), Max: ip(365), Unit: "days", Label: L("Kalan gün sınırı", "Days-left limit"), Hint: L("Eşiğe kalan gün bundan azsa alarm.", "Alert when fewer days than this are left to the threshold.")}},
			Example:  L("Veri diski {days} günden kısa sürede dolacaksa alarm üretir.", "Raises an alert when the data disk will fill up in fewer than {days} days."),
			Defaults: map[string]any{"days": 14}},
		{Kind: "health_rollup_lag", Label: L("Ön-hesap gecikmesi", "Pre-aggregation lag"), Category: AlertCatPlatform, Severity: "medium", Mode: st,
			Desc:     L("Dashboard ön-hesap (checkpoint) katmanı geride kaldığında ya da hata verdiğinde alarm üretir.", "Raises an alert when the dashboard pre-aggregation (checkpoint) layer falls behind or fails."),
			Params:   []AlertKindParam{{Key: "max_lag_minutes", Type: "int", Default: 15, Min: ip(1), Max: ip(10080), Unit: "minutes", Label: L("Kabul edilen gecikme", "Accepted lag"), Hint: L("Bundan fazla gecikme alarm üretir.", "More lag than this raises an alert.")}},
			Example:  L("Ön-hesap katmanı {max_lag_minutes} dakikadan fazla geride kaldığında ya da hata verdiğinde alarm üretir.", "Raises an alert when the pre-aggregation layer is more than {max_lag_minutes} minutes behind or failing."),
			Defaults: map[string]any{"max_lag_minutes": 15}},
		{Kind: "health_restore_failed", Label: L("Geri yükleme hatası", "Restore failure"), Category: AlertCatPlatform, Severity: "medium", Mode: st,
			Desc:     L("Guardium arşiv restore işlemlerinde hata veren dosya olduğunda alarm üretir.", "Raises an alert when files fail in Guardium archive restore jobs."),
			Params:   []AlertKindParam{{Key: "window_hours", Type: "int", Default: 24, Min: ip(1), Max: ip(720), Unit: "hours", Label: L("Bakılan süre", "Look-back"), Hint: L("Son bu kadar saatteki restore hataları.", "Restore errors in this many past hours.")}},
			Example:  L("Son {window_hours} saatte bir Guardium arşiv dosyası restore edilemediğinde alarm üretir.", "Raises an alert when a Guardium archive file failed to restore in the last {window_hours} hours."),
			Defaults: map[string]any{"window_hours": 24}},
		{Kind: "health_masking", Label: L("Maskeleme durumu", "Masking state"), Category: AlertCatIntegrity, Severity: "high", Mode: st,
			Desc:     L("Hassas Veri → Maskeleme kurallarının veritabanındaki durumunu izler: kaldırılan/değişen maske, yeni maskesiz görme yetkisi ya da loglarda maskeleme değiştiren komut.", "Watches Sensitive Data → Masking rules in the database: removed/changed masks, new unmasked-access grants or masking-changing statements in the logs."),
			Params:   []AlertKindParam{{Key: "check", Type: "string", Default: "drift", Label: L("Denetim", "Check"), Hint: L("drift: kaldırılan maske · exemption: yeni muafiyet · live: loglarda komut", "drift: removed mask · exemption: new exemption · live: statement in logs")}},
			Example:  L("Maskeleme kuralı veritabanında bozulduğunda alarm üretir ({check}).", "Raises an alert when a masking rule breaks in the database ({check})."),
			Defaults: map[string]any{"check": "drift"}},
		{Kind: "health_notification", Label: L("Bildirim kanalı sorunu", "Notification channel problem"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc:    L("Bir bildirim kanalına teslimat son 24 saatte kalıcı olarak başarısız olduğunda (ölü mektup) ya da kanalın son sınaması başarısızsa alarm üretir.", "Raises an alert when deliveries to a notification channel failed permanently in the last 24 hours (dead letter) or the channel's last test failed."),
			Example: L("Bir bildirim kanalı teslim edemediğinde alarm üretir.", "Raises an alert when a notification channel cannot deliver."), Defaults: map[string]any{}},
		{Kind: "health_audit_write", Label: L("İşlem kaydı yazımı", "Audit record write"), Category: AlertCatIntegrity, Severity: "critical", Mode: st,
			Desc:    L("QubeSight'ın kendi denetim kaydı yazılamadığında alarm üretir: denetim izi eksik kalır.", "Raises an alert when QubeSight's own audit record (self-audit) cannot be written: the audit trail would have gaps."),
			Example: L("Denetim kaydı yazılamadığında alarm üretir.", "Raises an alert when a self-audit record cannot be written."), Defaults: map[string]any{}},
		{Kind: "health_no_channel", Label: L("Bildirim kanalı yok", "No notification channel"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc:    L("Hiçbir e-posta/syslog/webhook kanalı etkin değilse ve hiçbir kural doğrudan e-posta alıcısı kullanmıyorsa alarm üretir: alarmlar kimseye ulaşmaz.", "Raises an alert when no email/syslog/webhook channel is enabled and no rule has direct mail recipients: alerts reach no one."),
			Example: L("Alarmların ulaşacağı hiçbir kanal kalmadığında alarm üretir.", "Raises an alert when no channel is left for alerts to reach."), Defaults: map[string]any{}},
		{Kind: "health_forwarding", Label: L("İşlem kaydı iletimi", "Audit record forwarding"), Category: AlertCatIntegrity, Severity: "high", Mode: st,
			Desc:     L("Yönetici hareketlerini (denetim kaydı) syslog/SIEM'e ileten kanalda bekleyen kayıt birikirse ya da iletim 15 dakikadır hata veriyorsa alarm üretir.", "Raises an alert when records pile up on the channel forwarding administrator actions (self-audit) to syslog/SIEM, or forwarding has failed for 15 minutes."),
			Params:   []AlertKindParam{{Key: "max_backlog", Type: "int", Default: 500, Min: ip(1), Max: ip(10000000), Unit: "count", Label: L("Bekleyen kayıt eşiği", "Backlog threshold"), Hint: L("Bundan fazla bekleyen kayıt alarm üretir.", "More pending records than this raise an alert.")}},
			Example:  L("SIEM iletiminde {max_backlog} kayıttan fazla birikme olduğunda alarm üretir.", "Raises an alert when more than {max_backlog} records are pending SIEM forwarding."),
			Defaults: map[string]any{"max_backlog": 500}},
		{Kind: "health_backup_overdue", Label: L("Gecikmiş yedek", "Overdue backup"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc:     L("Otomatik yedekleme devre dışı bırakıldığında ya da son başarılı yedek RPO süresinden eskiyse alarm üretir.", "Raises an alert when automatic backups are off or the last successful backup is older than the RPO."),
			Params:   []AlertKindParam{{Key: "rpo_hours", Type: "int", Optional: true, Default: 26, Min: ip(1), Max: ip(8760), Unit: "hours", Label: L("RPO (saat)", "RPO (hours)"), Hint: L("Boşsa yedekleme ayarlarındaki RPO.", "Empty uses the RPO in the backup settings.")}},
			Example:  L("Son başarılı yedek {rpo_hours} saatten eskiyse ya da yedekleme devre dışıysa alarm üretir.", "Raises an alert when the last successful backup is older than {rpo_hours} hours or backups are off."),
			Defaults: map[string]any{"rpo_hours": 26}},
		{Kind: "health_backup_failed", Label: L("Başarısız yedek", "Failed backup"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc:    L("Bir yedek türünün (PostgreSQL / ClickHouse) en son koşusu başarısız olduğunda alarm üretir; sonraki başarılı koşu alarmı çözer.", "Raises an alert when the latest run of a backup type (PostgreSQL / ClickHouse) failed; the next successful run resolves it."),
			Example: L("Son yedek koşusu başarısız olduğunda alarm üretir.", "Raises an alert when the latest backup run failed."), Defaults: map[string]any{}},
		{Kind: "health_dr_drill", Label: L("Geri yükleme provası", "Restore drill"), Category: AlertCatPlatform, Severity: "medium", Mode: st,
			Desc:    L("Son geri yükleme provası başarısızsa ya da prova aralığının iki katından eskiyse alarm üretir.", "Raises an alert when the last restore drill failed or is older than twice the drill interval."),
			Example: L("Geri yükleme provası başarısız ya da gecikmiş olduğunda alarm üretir.", "Raises an alert when the restore drill failed or is overdue."), Defaults: map[string]any{}},
		{Kind: "health_scan_failed", Label: L("Başarısız tarama", "Failed scan"), Category: AlertCatPlatform, Severity: "medium", Mode: st,
			Desc:     L("Bir veritabanı sunucusunun hassas veri taraması art arda başarısız olduğunda alarm üretir.", "Raises an alert when a database server's sensitive-data scan fails repeatedly."),
			Params:   []AlertKindParam{{Key: "consecutive_failures", Type: "int", Default: 3, Min: ip(1), Max: ip(100), Unit: "count", Label: L("Art arda başarısız tarama", "Consecutive failed scans"), Hint: L("Bu kadar tarama üst üste başarısız olunca alarm.", "Alert after this many failed scans in a row.")}},
			Example:  L("Bir sunucunun taraması {consecutive_failures} kez üst üste başarısız olduğunda alarm üretir.", "Raises an alert when a server's scan fails {consecutive_failures} times in a row."),
			Defaults: map[string]any{"consecutive_failures": 3}},
		{Kind: "health_logmine_failed", Label: L("Başarısız log keşfi", "Failed log discovery"), Category: AlertCatPlatform, Severity: "medium", Mode: st,
			Desc:     L("Loglardan hassas veri keşfi analizi art arda başarısız olduğunda alarm üretir.", "Raises an alert when the sensitive-data discovery from logs fails repeatedly."),
			Params:   []AlertKindParam{{Key: "consecutive_failures", Type: "int", Default: 3, Min: ip(1), Max: ip(100), Unit: "count", Label: L("Art arda başarısız analiz", "Consecutive failed runs"), Hint: L("Bu kadar analiz üst üste başarısız olunca alarm.", "Alert after this many failed runs in a row.")}},
			Example:  L("Log keşfi {consecutive_failures} kez üst üste başarısız olduğunda alarm üretir.", "Raises an alert when log discovery fails {consecutive_failures} times in a row."),
			Defaults: map[string]any{"consecutive_failures": 3}},
		{Kind: "health_update", Label: L("Otomatik güncelleme", "Automatic updates"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc: L("Otomatik güncelleme (Enterprise) başarısız olup sistem önceki sürüme döndüğünde (yüksek), güncelleme kanalına günlerce ulaşılamadığında ya da kanalın imzalı bildirgesi geçersiz/süresi dolmuş olduğunda (orta) ve politika 'bildir'/'indir' iken yeni sürüm beklerken (düşük) alarm üretir; durum düzelince çözülür.",
				"Raises an alert when an automatic update (Enterprise) failed and the system rolled back (high), when the update channel has been unreachable for days or its signed manifest is invalid/expired (medium), and when a new version is waiting while the policy is 'notify'/'download' (low); resolves when the condition clears."),
			Params: []AlertKindParam{
				{Key: "stale_days", Type: "int", Default: 3, Min: ip(1), Max: ip(60), Unit: "days", Label: L("Kanala ulaşılamama süresi", "Channel unreachable for"), Hint: L("Kanal bu kadar gün başarıyla denetlenemezse alarm.", "Alert when the channel could not be checked successfully for this many days.")},
				{Key: "notify_available", Type: "bool", Default: true, Label: L("Yeni sürümü bildir", "Notify about new versions"), Hint: L("Politika 'bildir' ya da 'indir' iken bekleyen yeni sürüm düşük önemli alarm üretir.", "With the 'notify' or 'download' policy a waiting new version raises a low-severity alert.")}},
			Example:  L("Otomatik güncelleme başarısız olduğunda, kanala {stale_days} gündür ulaşılamadığında ya da yeni sürüm beklediğinde alarm üretir.", "Raises an alert when an automatic update failed, the channel has been unreachable for {stale_days} days or a new version is waiting."),
			Defaults: map[string]any{"stale_days": 3, "notify_available": true}},
		{Kind: "health_login_heartbeat", Label: L("Giriş kalp atışı", "Login heartbeat"), Category: AlertCatSource, Severity: "high", Mode: st,
			Desc: L("Giriş kalp atışı etkin kaynaklarda: veritabanı QubeSight'ın bilerek başarısız girişine yanıt verdiği hâlde kaydı 2 aralık + 10 dakika içinde gelmezse (denetim yolu kesik), art arda 3 denemede veritabanına ulaşılamazsa (orta) ya da qubesightheartbeat girişi kabul edilirse (yüksek) alarm üretir. Kayıt gelince ya da hedef devre dışı bırakılınca çözülür.",
				"For sources with the login heartbeat on: raises an alert when the database answered QubeSight's deliberately failing login but its record did not arrive within 2 intervals + 10 minutes (the audit path is broken), when the database cannot be reached in 3 attempts in a row (medium) or when the qubesightheartbeat login is accepted (high). Resolves when the record arrives or the target is switched off."),
			Example: L("Kalp atışı kaydı beklenen sürede gelmediğinde denetim yolunun koptuğunu söyleyen alarm üretir.", "Raises an alert saying the audit path is broken when the heartbeat record does not arrive in time."), Defaults: map[string]any{}},
		{Kind: "source_cluster_failover", Label: L("Küme yük devri", "Cluster failover"), Category: AlertCatSource, Severity: "low", Mode: ev,
			Desc: L("Kaynak kümesinin etkin üyesi değiştiğinde bilgi amaçlı olay üretir (önceki üye art arda 2 değerlendirmede etkin değilse; okunabilir ikincillerde salınım olmaz). Durumsuzdur, 24 saatte kendiliğinden kapanır; bildirim yalnız 'Bildir' etkinken gider.",
				"Raises an informational event when the active member of a source cluster changes (only when the previous member was not active in 2 evaluations in a row, so readable secondaries do not flap). It is not stateful and closes by itself after 24 hours; a notification is sent only when 'Notify' is on."),
			Params: []AlertKindParam{
				{Key: "notify", Type: "bool", Default: false, Label: L("Bildir", "Notify"), Hint: L("Devre dışıyken olay yalnız alarm listesinde görünür; etkinken kuralın kanallarına bildirim gider.", "When off the event only shows in the alert list; when on a notification goes to the rule's channels.")},
				{Key: "auto_resolve_hours", Type: "int", Default: 24, Min: ip(0), Max: ip(8760), Unit: "hours", Advanced: true, Label: L("Kendiliğinden kapanma", "Close automatically after"), Hint: L("Olay bu süre sonunda kapanır (0 = hiç).", "The event closes after this long (0 = never).")}},
			Example:  L("ALWAYSON kümesinin etkin üyesi SQLNODE01'den SQLNODE02'ye geçtiğinde bilgi olayı üretir.", "Raises an information event when the active member of the ALWAYSON cluster moves from SQLNODE01 to SQLNODE02."),
			Defaults: map[string]any{"notify": false, "auto_resolve_hours": 24}},
		{Kind: entChangeKind, Label: L("Yetki envanteri değişikliği", "Entitlement change"), Category: AlertCatData, Severity: "high", Mode: ev,
			Desc: L("Yetki envanterinin yeni koşusu bir öncekine göre yüksek önemli fark bulduğunda (ayrıcalıklı yeni hesap, süper kullanıcı kazanımı, kilitli hesabın açılması, ayrıcalıklı role üyelik, ayrıcalıklı ya da hassas nesneye yetki) veri kaynağı başına tek alarm üretir. Orta ve düşük farklar yalnız Yetki envanteri → Değişiklikler'de görünür.",
				"Raises one alert per data source when a new entitlement inventory run finds high-severity changes against the previous one (new privileged principal, superuser gained, locked account opened, membership of a privileged role, grant that is privileged or on a sensitive object). Medium and low changes are shown only in Entitlements → Changes."),
			Example: L("Yetki envanterinde bir hesaba DBA rolü verildiğinde alarm üretir.", "Raises an alert when an account is given the DBA role in the entitlement inventory."), Defaults: map[string]any{}},
		{Kind: "health_license_end", Label: L("Lisans bitişi ve bulut alımı", "Licence end and cloud ingest"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc: L("Enterprise lisansı ya da süreli dönem bitmeden 7 gün ve 1 gün önce, ayrıca bittiğinde alarm üretir: Event Hub, Kinesis ve CloudWatch Logs okuması kayıpsız duraklar, ama her kaynak olayları yalnız kendi saklama süresi kadar tutar. Alarm, tanımlı kaynakları, saklama sürelerini ve veri kaybının başlayacağı anı söyler; lisans gelince ya da süre uzayınca çözülür. Tanımlı bulut kaynağı yoksa alarm üretilmez.",
				"Raises an alert 7 days and 1 day before an Enterprise licence or timed period ends, and when it ends: Event Hub, Kinesis and CloudWatch Logs reading pauses without loss, but each source keeps events only for its own retention. The alert names the configured sources, their retention and the moment data loss starts; it resolves when a licence arrives or the period is extended. No alert is raised when no cloud source is configured."),
			Example: L("Lisans 7 gün içinde bitecekse ve bir Kinesis akışı tanımlıysa, akışın saklama süresini ve veri kaybı anını bildirir.", "When the licence ends within 7 days and a Kinesis stream is configured, reports the stream's retention and the moment data loss starts."), Defaults: map[string]any{}},
		{Kind: "health_history_import", Label: L("Geçmiş içe aktarma", "History import"), Category: AlertCatPlatform, Severity: "medium", Mode: st,
			Desc: L("CloudWatch Logs geçmiş içe aktarması disk eşiği (varsayılan %70) aşıldığı için 2 dakikadan uzun duraklarsa ya da bir grup okunamadığı için 10 dakikadan uzun hata durumunda kalırsa alarm üretir; içe aktarma yeniden çalışınca, bitince ya da durdurulunca çözülür.",
				"Raises an alert when a CloudWatch Logs history import has been paused for more than 2 minutes because the disk threshold (default 70%) was exceeded, or has been in error for more than 10 minutes because a group cannot be read; resolves when the import runs again, finishes or is stopped."),
			Example: L("Geçmiş içe aktarma diski korumak için durduğunda alarm üretir.", "Raises an alert when a history import stops to protect the disk."), Defaults: map[string]any{}},
		{Kind: "health_install_dir", Label: L("Kurulum dizini", "Install directory"), Category: AlertCatPlatform, Severity: "high", Mode: st,
			Desc: L("Çalışan bir düğümün kurulum dizini (docker-compose.yml, .env, secrets/) ya da konteynerlere bağlanan yapılandırma yolları (pipeline/...) kaybolduysa düğüm başına alarm üretir: konteynerler çalışmaya devam eder ama bir sonraki yeniden başlatma ya da güncelleme düğümü açamaz. Yollar geri gelince kendiliğinden çözülür. Güncelleme servisi olan (install.sh ile kurulmuş) düğümlerde çalışır.",
				"Raises one alert per node when the install directory of a running node (docker-compose.yml, .env, secrets/) or the configuration paths bind-mounted into its containers (pipeline/...) have vanished: the containers keep running, but the next restart or update cannot start the node. Resolves by itself when the paths are back. Runs on nodes that have the updater service (installed with install.sh)."),
			Example: L("Birisi bir düğümün kurulum dizinini sildiğinde, düğüm adını ve eksik yolları söyleyen alarm üretir.", "When someone deletes a node's install directory, raises an alert naming the node and the missing paths."), Defaults: map[string]any{}},
		{Kind: "health_storage_lifecycle", Label: L("Disk koruması", "Disk protection"), Category: AlertCatPlatform, Severity: "critical", Mode: st,
			Desc:    L("Disk dolduğu için gelen olaylar bekletiliyor/düşürülüyorsa ya da disk koruması son 24 saatte en eski veriyi sildiyse alarm üretir (Veri ve Yedekleme → Saklama).", "Raises an alert when incoming events are held/dropped because the disk is full, or disk protection deleted the oldest data in the last 24 hours (Data & Backup → Retention)."),
			Example: L("Disk koruması devreye girdiğinde alarm üretir.", "Raises an alert when disk protection kicks in."), Defaults: map[string]any{}},
	}
	sort.SliceStable(cat, func(i, j int) bool { return cat[i].Kind < cat[j].Kind })
	for i := range cat {
		if cat[i].Params == nil {
			cat[i].Params = []AlertKindParam{}
		}
	}
	return cat
}

// alertKindInfo is the catalogue entry of a single kind.
func alertKindInfo(kind string) (AlertKindInfo, bool) {
	for _, k := range alertKindCatalog() {
		if k.Kind == kind {
			return k, true
		}
	}
	return AlertKindInfo{}, false
}

// ruleChecks returns the selected conditions from the "checks" (array) or the old "check" (single value) parameter.
func ruleChecks(p map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range append(pStrs(p, "checks", nil), pStr(p, "check", "")) {
		c = strings.TrimSpace(c)
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// multiCheck runs the state kinds with a condition selection (cold_tier, guardium_health, guardium_archive_gap) with several conditions: each condition is evaluated
// separately, the matches are merged (fingerprints are condition-specific, the same alarm is not born twice).
func multiCheck(fn evaluator) evaluator {
	return func(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
		checks := ruleChecks(ec.Rule.Params)
		if len(checks) == 0 {
			return fn(ctx, e, ec)
		}
		out := evalResult{Stateful: true}
		for _, c := range checks {
			sub := ec
			sub.Rule.Params = make(map[string]any, len(ec.Rule.Params)+1)
			for k, v := range ec.Rule.Params {
				sub.Rule.Params[k] = v
			}
			delete(sub.Rule.Params, "checks")
			sub.Rule.Params["check"] = c
			r, err := fn(ctx, e, sub)
			if err != nil {
				return evalResult{}, err
			}
			out.Matches = append(out.Matches, r.Matches...)
			if !r.Stateful {
				out.Stateful = false
			}
		}
		return out, nil
	}
}

// validateCatalogParams validates the rule parameters against the kind's catalogue: condition selection, number limits, choice values.
func validateCatalogParams(r AlertRule) error {
	info, ok := alertKindInfo(r.Kind)
	if !ok {
		return nil
	}
	p := r.Params
	if len(info.Conditions) > 0 && info.ConditionsParam != "ops" {
		known := map[string]bool{}
		for _, c := range info.Conditions {
			known[c.Value] = true
		}
		var sel []string
		if info.ConditionsParam == "checks" {
			sel = ruleChecks(p)
		} else if v := pStr(p, info.ConditionsParam, ""); v != "" {
			sel = []string{v}
		}
		if len(sel) == 0 {
			return errL(fmt.Sprintf("en az bir koşul seçilmeli (%s)", info.ConditionsParam), fmt.Sprintf("pick at least one condition (%s)", info.ConditionsParam))
		}
		for _, c := range sel {
			if !known[c] {
				return errL(fmt.Sprintf("bilinmeyen koşul: %q", c), fmt.Sprintf("unknown condition: %q", c))
			}
		}
	}
	if info.ConditionsParam == "ops" {
		if raw, present := p["ops"]; present && raw != nil && len(pStrs(p, "ops", nil)) == 0 {
			return errL("en az bir işlem seçilmeli (ops)", "pick at least one operation (ops)")
		}
	}
	for _, prm := range info.Params {
		raw, present := p[prm.Key]
		if !present || raw == nil {
			continue
		}
		switch prm.Type {
		case "int":
			if s, isStr := raw.(string); isStr && strings.TrimSpace(s) == "" {
				continue
			}
			n, ok := paramInt(raw)
			if !ok {
				return errL(fmt.Sprintf("%s bir tam sayı olmalı", prm.Key), fmt.Sprintf("%s must be an integer", prm.Key))
			}
			if (prm.Min != nil && n < *prm.Min) || (prm.Max != nil && n > *prm.Max) {
				lo, hi := "-", "-"
				if prm.Min != nil {
					lo = fmt.Sprint(*prm.Min)
				}
				if prm.Max != nil {
					hi = fmt.Sprint(*prm.Max)
				}
				return errL(fmt.Sprintf("%s %s ile %s arasında olmalı", prm.Key, lo, hi), fmt.Sprintf("%s must be between %s and %s", prm.Key, lo, hi))
			}
		case "bool":
			if s, isStr := raw.(string); isStr && (strings.EqualFold(s, "true") || strings.EqualFold(s, "false")) {
				continue
			}
			if _, ok := raw.(bool); !ok {
				return errL(fmt.Sprintf("%s true ya da false olmalı", prm.Key), fmt.Sprintf("%s must be true or false", prm.Key))
			}
		case "enum":
			v, _ := raw.(string)
			found := false
			for _, o := range prm.Options {
				found = found || o.Value == v
			}
			if !found {
				return errL(fmt.Sprintf("%s geçersiz: %q", prm.Key, v), fmt.Sprintf("%s is invalid: %q", prm.Key, v))
			}
		case "regex":
			if s, _ := raw.(string); s != "" {
				if _, err := compileGoRegexp(s); err != nil {
					return errL(fmt.Sprintf("%s geçersiz düzenli ifade: %v", prm.Key, err), fmt.Sprintf("%s is not a valid regular expression: %v", prm.Key, err))
				}
			}
		}
	}
	return nil
}

// paramInt converts a number coming from JSON (float64, json.Number, int, digit text) to an integer; a fractional value is rejected.
func paramInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		if v != float64(int(v)) {
			return 0, false
		}
		return int(v), true
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err != nil || fmt.Sprint(n) != strings.TrimSpace(v) {
			return 0, false
		}
		return n, true
	}
	if n, ok := raw.(interface{ Int64() (int64, error) }); ok {
		if x, err := n.Int64(); err == nil {
			return int(x), true
		}
	}
	return 0, false
}

var _ = errors.New

// ruleParamsAnyKind: the general parameters read in every kind (notification/alarm lifecycle).
var ruleParamsAnyKind = []string{"mail_include_sql", "auto_resolve_hours", "max_event_age_hours", "include_restored", "min_active_hours"}

// supportedRuleParams are the parameter keys a kind reads: catalogue parameters, defaults, the condition parameter, the sensitive object
// scope and the keys the built-in rules use. nil for an unknown kind.
func supportedRuleParams(kind string) map[string]bool {
	info, ok := alertKindInfo(kind)
	if !ok {
		return nil
	}
	out := map[string]bool{}
	for _, k := range ruleParamsAnyKind {
		out[k] = true
	}
	for _, p := range info.Params {
		out[p.Key] = true
	}
	for k := range info.Defaults {
		out[k] = true
	}
	if info.ConditionsParam != "" {
		out[info.ConditionsParam] = true
		if info.ConditionsParam == "checks" {
			out["check"] = true
		}
	}
	if info.Scoped {
		out["min_level"], out["groups"], out["ops"] = true, true, true
	}
	for _, r := range builtinRules() {
		if r.Kind == kind {
			for k := range r.Params {
				out[k] = true
			}
		}
	}
	return out
}

// unsupportedRuleParams are the parameter keys the rule kind does not read (ordered). 2.0.107: the assistant gave the priv_change preview
// {user, statements}; since the kind does not read them the preview returned the events of all users and the assistant thought the filter
// had been applied. The preview reports these keys as ignored_params, the assistant's tools reject them.
func unsupportedRuleParams(kind string, params map[string]any) []string {
	known := supportedRuleParams(kind)
	if known == nil {
		return nil
	}
	var out []string
	for k := range params {
		if !known[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// supportedRuleParamList is the ordered list of the keys the kind supports (for the tool error message).
func supportedRuleParamList(kind string) []string {
	var out []string
	for k := range supportedRuleParams(kind) {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
