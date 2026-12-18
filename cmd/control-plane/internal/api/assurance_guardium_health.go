// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"

	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/notify"
)

// Guardium instant health: the UI endpoints and the alarm evaluator. The 5-minute report round collects the data (guardium_health_reports*.go); here it is
// only read, and state rules are turned into alarms.

// guardiumHealthAlertIndex indexes the open Guardium alarms by rule|fingerprint key.
func (a *Assurance) guardiumHealthAlertIndex(ctx context.Context) *guardiumHealthAlertIndex {
	idx := &guardiumHealthAlertIndex{ByKey: map[string]guardiumHealthAlertRef{}}
	db := a.pg()
	if db == nil {
		return idx
	}
	rows, err := db.QueryContext(ctx, `SELECT id, rule_id, fingerprint, severity, status FROM alerts
		WHERE rule_id LIKE 'guardium-%' AND status IN ('open','acknowledged') AND test = FALSE`)
	if err != nil {
		return idx
	}
	defer rows.Close()
	for rows.Next() {
		var ref guardiumHealthAlertRef
		var rule, fingerprint string
		if err := rows.Scan(&ref.ID, &rule, &fingerprint, &ref.Severity, &ref.Status); err != nil {
			continue
		}
		idx.ByKey[rule+"|"+fingerprint] = ref
		if rule == "guardium-policy-alert" {
			idx.OpenPolicy++
			continue
		}
		if ref.Status == "open" {
			idx.OpenHealth++
			if ref.Severity == "critical" {
				idx.OpenCritical++
			}
		}
	}
	return idx
}

// ---- evaluator ----

func minutesSince(t time.Time, now time.Time) int {
	if !knownTime(t) {
		return 0
	}
	if d := now.Sub(t); d > 0 {
		return int(d.Minutes())
	}
	return 0
}

func healthRoleLabel(role string) string {
	switch role {
	case healthRoleCM:
		return "Central Manager"
	case healthRoleCollector:
		return "Kolektör"
	case healthRoleAggr:
		return "Aggregator"
	case healthRoleAppNode:
		return "Uygulama düğümü"
	case healthRoleUC:
		return "Universal Connector"
	case healthRoleStap:
		return "S-TAP"
	case healthRoleGIM:
		return "GIM istemcisi"
	}
	return "Guardium birimi"
}

// healthRoleLabelEN is the English of healthRoleLabel (alarm title/summary).
func healthRoleLabelEN(role string) string {
	if v, ok := guardiumRoleEN[healthRoleLabel(role)]; ok {
		return v
	}
	return healthRoleLabel(role)
}

// healthDetailEN: the Turkish duration abbreviation in the state detail ("12 dk", guardium_health_reports.go) becomes "12 min" in English text.
func healthDetailEN(d string) string {
	if n, ok := strings.CutSuffix(d, " dk"); ok {
		if _, err := strconv.Atoi(n); err == nil {
			return n + " min"
		}
	}
	return d
}

// healthDurationTextEN is the English of healthDurationText.
func healthDurationTextEN(minutes int) string {
	switch {
	case minutes < 1:
		return "just now"
	case minutes < 60:
		return fmt.Sprintf("%d min", minutes)
	case minutes < 48*60:
		return fmt.Sprintf("%d h %d min", minutes/60, minutes%60)
	}
	return fmt.Sprintf("%d days", minutes/(24*60))
}

func healthDurationText(minutes int) string {
	switch {
	case minutes < 1:
		return "az önce"
	case minutes < 60:
		return fmt.Sprintf("%d dk", minutes)
	case minutes < 48*60:
		return fmt.Sprintf("%d sa %d dk", minutes/60, minutes%60)
	}
	return fmt.Sprintf("%d gün", minutes/(24*60))
}

func healthStateEvidence(v healthStateView, minutes int) map[string]any {
	ev := map[string]any{"cm_ip": v.CMIP, "kind": v.Kind, "key": v.Key, "name": v.Name, "role": v.Role, "state": v.State, "reason": v.Reason,
		"minutes": minutes, "version": v.Version}
	if v.Detail != "" {
		ev["detail"] = v.Detail
	}
	if knownTime(v.LastSeen) {
		ev["last_seen"] = v.LastSeen.UTC().Format(time.RFC3339)
	}
	if knownTime(v.LastUp) {
		ev["last_up"] = v.LastUp.UTC().Format(time.RFC3339)
	}
	if knownTime(v.Since) {
		ev["since"] = v.Since.UTC().Format(time.RFC3339)
	}
	if parent := v.ParentKey; parent != "" {
		ev["parent"] = parent
	}
	return ev
}

func healthStateFields(v healthStateView, minutes int) []notify.Field {
	fields := []notify.Field{{Name: "Varlık", Value: v.Name}, {Name: "Tür", Value: healthRoleLabel(v.Role), ValueEN: healthRoleLabelEN(v.Role)}, {Name: "Durum", Value: v.State}, {Name: "Süre", Value: healthDurationText(minutes), ValueEN: healthDurationTextEN(minutes)}}
	if knownTime(v.LastUp) {
		fields = append(fields, notify.Field{Name: "Son sağlıklı", NameEN: "Last healthy", Value: humantime.DateTime(v.LastUp.Local(), "tr"), ValueEN: humantime.DateTime(v.LastUp.Local(), "en")})
	}
	return fields
}

// healthUnitSummary and its siblings return the alarm title and summary in two languages (TR the primary text, EN when the UI language is English).
func healthUnitSummary(v healthStateView, minutes int) (title, summary Loc) {
	label, labelEN := healthRoleLabel(v.Role), healthRoleLabelEN(v.Role)
	switch v.Reason {
	case reasonUnreachable:
		return L(fmt.Sprintf("Guardium %s erişilemiyor: %s", label, v.Name), fmt.Sprintf("Guardium %s unreachable: %s", labelEN, v.Name)),
			L(fmt.Sprintf("%s (%s) yanıt vermiyor (%s); altındaki ajanların durumu bilinmiyor. %s", v.Name, label, healthDurationText(minutes), v.Detail),
				fmt.Sprintf("%s (%s) is not responding (%s); the status of the agents under it is unknown. %s", v.Name, labelEN, healthDurationTextEN(minutes), v.Detail))
	case reasonOffline:
		return L(fmt.Sprintf("Guardium %s çevrimdışı: %s", label, v.Name), fmt.Sprintf("Guardium %s offline: %s", labelEN, v.Name)),
			L(fmt.Sprintf("Central Manager %s birimini %s süredir çevrimdışı görüyor.", v.Name, healthDurationText(minutes)),
				fmt.Sprintf("The Central Manager has reported unit %s as offline for %s.", v.Name, healthDurationTextEN(minutes)))
	}
	return L(fmt.Sprintf("Guardium %s sorunlu: %s", label, v.Name), fmt.Sprintf("Guardium %s faulty: %s", labelEN, v.Name)),
		L(fmt.Sprintf("%s durumu %s (%s).", v.Name, v.State, v.Reason), fmt.Sprintf("%s state is %s (%s).", v.Name, v.State, v.Reason))
}

// healthTLSSummary: the unit's certificate is not trusted (Guardium certificate verification is in "ca" mode, the unit presents a new certificate).
func healthTLSSummary(v healthStateView, minutes int) (title, summary Loc) {
	label, labelEN := healthRoleLabel(v.Role), healthRoleLabelEN(v.Role)
	fp, _ := v.Attrs["tls_sha256"].(string)
	fpTR, fpEN := "", ""
	if fp != "" {
		fpTR, fpEN = " Sunduğu sertifikanın SHA-256 parmak izi: "+fp+".", " SHA-256 fingerprint of the certificate it presents: "+fp+"."
	}
	return L(fmt.Sprintf("Guardium %s sertifikasına güvenilmiyor: %s", label, v.Name), fmt.Sprintf("Guardium %s certificate not trusted: %s", labelEN, v.Name)),
		L(fmt.Sprintf("%s (%s) çalışıyor ama QubeSight %s süredir sertifikasına güvenmediği için S-TAP durumunu ve olaylarını okuyamıyor; altındaki ajanlar \"bilinmiyor\" görünür.%s Parmak izini cihazdan doğrulayıp Akış Kaynakları → Guardium → Guardium sertifika doğrulaması → \"Guardium cihazlarının sertifikalarını getir\" → \"Buna güven\" → Kaydet ile güvenin.",
			v.Name, label, healthDurationText(minutes), fpTR),
			fmt.Sprintf("%s (%s) is running, but QubeSight has not trusted its certificate for %s, so it cannot read its S-TAP status and events; the agents under it show as unknown.%s Check the fingerprint on the appliance, then trust it in Stream Sources → Guardium → Guardium certificate verification → \"Fetch the Guardium appliances' certificates\" → \"Trust this\" → Save.",
				v.Name, labelEN, healthDurationTextEN(minutes), fpEN))
}

func healthAgentSummary(v healthStateView, minutes int) (title, summary Loc) {
	label, labelEN := healthRoleLabel(v.Role), healthRoleLabelEN(v.Role)
	collector, collectorEN := "", ""
	if name, _ := v.Attrs["collector"].(string); name != "" {
		collector, collectorEN = " (kolektör: "+name+")", " (collector: "+name+")"
	}
	switch v.Reason {
	case reasonInactive:
		return L(fmt.Sprintf("Guardium %s pasif: %s", label, v.Name), fmt.Sprintf("Guardium %s inactive: %s", labelEN, v.Name)),
			L(fmt.Sprintf("%s %s süredir pasif%s. Bu ajandan gelen veritabanı etkinliği denetlenmiyor olabilir.", v.Name, healthDurationText(minutes), collector),
				fmt.Sprintf("%s has been inactive for %s%s. Database activity from this agent may not be audited.", v.Name, healthDurationTextEN(minutes), collectorEN))
	case reasonEnginesPartial:
		return L(fmt.Sprintf("Guardium %s motorlarının bir kısmı pasif: %s", label, v.Name), fmt.Sprintf("Some Guardium %s engines inactive: %s", labelEN, v.Name)),
			L(fmt.Sprintf("%s ajanının %s denetim motoru etkin%s.", v.Name, v.Detail, collector),
				fmt.Sprintf("Audit engines active on agent %s: %s%s.", v.Name, v.Detail, collectorEN))
	case reasonResponseStale:
		return L(fmt.Sprintf("Guardium %s yanıt vermiyor: %s", label, v.Name), fmt.Sprintf("Guardium %s not responding: %s", labelEN, v.Name)),
			L(fmt.Sprintf("%s etkin görünüyor ama kolektör %s süredir ondan yanıt almadı%s.", v.Name, v.Detail, collector),
				fmt.Sprintf("%s appears active, but the collector has had no response from it for %s%s.", v.Name, healthDetailEN(v.Detail), collectorEN))
	}
	return L(fmt.Sprintf("Guardium %s sorunlu: %s", label, v.Name), fmt.Sprintf("Guardium %s faulty: %s", labelEN, v.Name)),
		L(fmt.Sprintf("%s durumu %s (%s)%s.", v.Name, v.State, v.Reason, collector), fmt.Sprintf("%s state is %s (%s)%s.", v.Name, v.State, v.Reason, collectorEN))
}

func healthGIMSummary(v healthStateView, minutes int) (title, summary Loc) {
	switch v.Reason {
	case reasonModuleFailed:
		return L("GIM istemcisinde başarısız modül: "+v.Name, "Failed module on GIM client: "+v.Name),
			L(fmt.Sprintf("%s istemcisinde %s modül başarısız durumda (%s).", v.Name, v.Detail, healthDurationText(minutes)),
				fmt.Sprintf("Module failure on client %s: %s (%s).", v.Name, v.Detail, healthDurationTextEN(minutes)))
	case reasonModulePending:
		return L("GIM istemcisinde bekleyen modül işlemi: "+v.Name, "Pending module operation on GIM client: "+v.Name),
			L(fmt.Sprintf("%s istemcisinde %s modül işlemi %s süredir sürüyor.", v.Name, v.Detail, healthDurationText(minutes)),
				fmt.Sprintf("Module work on client %s has been pending for %s: %s.", v.Name, healthDurationTextEN(minutes), v.Detail))
	}
	return L("GIM istemcisi sorunlu: "+v.Name, "GIM client faulty: "+v.Name), L(fmt.Sprintf("%s durumu %s.", v.Name, v.State), fmt.Sprintf("%s state is %s.", v.Name, v.State))
}

// evalGuardiumHealth produces alarms from the Guardium health state. The rule parameter check is one of:
//
//	unit_down    CM or managed unit offline/unreachable (for min_minutes)
//	unit_tls     unit is running but its certificate is not trusted; S-TAP status cannot be read (for min_minutes, default 10)
//	agent_down   S-TAP / Universal Connector inactive or partly inactive (for min_minutes)
//	gim_fault    failed/pending module on a GIM client (for min_minutes)
//	stap_events  S-TAP/GIM warning event within the last window_minutes
//	data_stale   the health round is not running or failed (max_age_minutes)
//	resource     disk (disk_percent) or Buff Usage empty buffer (buffer_free_percent) threshold
//
// All are state rules: the alarm resolves automatically when the condition is fixed.
func evalGuardiumHealth(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	p := ec.Rule.Params
	check := pStr(p, "check", "")
	gm := e.gm
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return stateful(nil), nil
	}
	if err := gm.ensureHealthReportTables(ctx); err != nil {
		return evalResult{}, err
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		return evalResult{}, err
	}
	cms := map[string]bool{}
	names := map[string]string{}
	for _, s := range settings {
		if s.CmIP != "" && s.APITokenEnc != "" && s.Status == GuardiumStatusConnected {
			cms[s.CmIP] = true
			names[s.CmIP] = strings.TrimSpace(s.Name)
			if names[s.CmIP] == "" {
				names[s.CmIP] = s.CmIP
			}
		}
	}
	if len(cms) == 0 {
		return stateful(nil), nil
	}
	now := time.Now().UTC()
	var ms []Match
	switch check {
	case "unit_tls":
		// The unit is online but does not trust the QubeSight certificate: S-TAP status/events cannot be read (agents appear "unknown").
		states, err := gm.latestHealthStates(ctx, cms)
		if err != nil {
			return evalResult{}, err
		}
		minMinutes := pInt(p, "min_minutes", 10)
		for _, v := range states {
			if v.Kind != healthKindUnit || v.Reason != reasonTLSUntrusted {
				continue
			}
			minutes := minutesSince(v.Since, now)
			if minutes < minMinutes {
				continue
			}
			title, summary := healthTLSSummary(v, minutes)
			fp, _ := v.Attrs["tls_sha256"].(string)
			ev := healthStateEvidence(v, minutes)
			ev["tls_sha256"] = fp
			fields := append(healthStateFields(v, minutes), notify.Field{Name: "Sertifika SHA-256", Value: fp, NameEN: "Certificate SHA-256"})
			ms = append(ms, Match{Fingerprint: healthAlertFingerprint(check, v.CMIP, v.Kind, v.Key), Title: title.TR, Summary: summary.TR, TitleEN: title.EN, SummaryEN: summary.EN, Count: 1,
				Evidence: ev, Fields: fields})
		}
	case "unit_down", "agent_down", "gim_fault":
		states, err := gm.latestHealthStates(ctx, cms)
		if err != nil {
			return evalResult{}, err
		}
		kind := healthKindUnit
		minDefault := 10
		switch check {
		case "agent_down":
			kind, minDefault = healthKindStap, 15
		case "gim_fault":
			kind, minDefault = healthKindGIM, 60
		}
		minMinutes := pInt(p, "min_minutes", minDefault)
		// A5 / B4 (2.0.139): the "inactive: not sending data" reason is not an alarm if the agent's server is a passive member of a cluster whose active member exists or if the server's login
		// heartbeat is healthy (path proven, silence is calm). The other reasons (stopped, connection lost) continue to raise an alarm.
		var quietHosts map[string]bool
		quietLoaded := false
		for _, v := range states {
			if v.Kind != kind || (v.State != healthStateDown && v.State != healthStateDegraded) {
				continue
			}
			if check == "unit_down" && v.State != healthStateDown {
				continue // a degraded unit (ping latency) is not an alarm, it is visible on screen
			}
			if check == "agent_down" && v.Reason == reasonInactive {
				if !quietLoaded {
					quietHosts, quietLoaded = e.agentDownQuietHosts(ctx), true
				}
				if guardiumHostActive(quietHosts, []string{v.Name}) {
					continue
				}
			}
			minutes := minutesSince(v.Since, now)
			if minutes < minMinutes {
				continue
			}
			var title, summary Loc
			switch check {
			case "unit_down":
				title, summary = healthUnitSummary(v, minutes)
			case "agent_down":
				title, summary = healthAgentSummary(v, minutes)
			default:
				title, summary = healthGIMSummary(v, minutes)
			}
			severity := ""
			if v.State == healthStateDegraded {
				severity = "medium"
			}
			ms = append(ms, Match{Fingerprint: healthAlertFingerprint(check, v.CMIP, v.Kind, v.Key), Title: title.TR, Summary: summary.TR, TitleEN: title.EN, SummaryEN: summary.EN, Severity: severity, Count: 1,
				Evidence: healthStateEvidence(v, minutes), Fields: healthStateFields(v, minutes)})
		}
	case "stap_events":
		window := pInt(p, "window_minutes", 60)
		rows, err := gm.Repo.Conn.Query(ctx, `
			SELECT cm_ip, source, entity_key, any(name), count(), max(ts), argMax(message, ts), max(multiIf(severity = 'critical', 2, 1))
			FROM guardium_health_events
			WHERE source IN ('stap_event', 'gim_event') AND severity IN ('warning', 'critical') AND ts > now() - toIntervalMinute(?)
			GROUP BY cm_ip, source, entity_key`, window)
		if err != nil {
			return evalResult{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var cm, source, key, name, message string
			var n uint64
			var last time.Time
			var worst uint8
			if err := rows.Scan(&cm, &source, &key, &name, &n, &last, &message, &worst); err != nil {
				return evalResult{}, err
			}
			if !cms[cm] {
				continue
			}
			what, label, labelEN := "S-TAP", "kolektör", "collector"
			if source == healthEventGIM {
				what, label, labelEN = "GIM", "GIM istemcisi", "GIM client"
			}
			nameEN := name
			if name == "" {
				name, nameEN = label, labelEN
			}
			severity := ""
			if worst >= 2 {
				severity = "high"
			}
			ms = append(ms, Match{Fingerprint: "guardium_health|stap_events|" + cm + "|" + source + "|" + key,
				Title:     fmt.Sprintf("Guardium %s olayı: %s", what, name),
				Summary:   fmt.Sprintf("%s için son %d dakikada %d uyarı olayı (son: %s).", name, window, n, message),
				TitleEN:   fmt.Sprintf("Guardium %s event: %s", what, nameEN),
				SummaryEN: fmt.Sprintf("%s for %s in the last %d minutes (latest: %s).", enCount(n, "warning event", "warning events"), nameEN, window, message),
				Severity:  severity, Count: int64(n),
				Evidence: map[string]any{"cm_ip": cm, "source": source, "key": key, "name": name, "events": n, "last_at": last.UTC().Format(time.RFC3339), "last_message": message, "window_minutes": window},
				Fields:   []notify.Field{{Name: "Varlık", Value: name}, {Name: "Olay sayısı", Value: fmt.Sprint(n)}, {Name: "Son ileti", Value: message}}})
		}
		if err := rows.Err(); err != nil {
			return evalResult{}, err
		}
	case "data_stale":
		maxAge := pInt(p, "max_age_minutes", healthDataStaleMinutes)
		runs, err := gm.healthRuns(ctx, names)
		if err != nil {
			return evalResult{}, err
		}
		for _, run := range runs {
			if run.LastRunAt == nil {
				continue // no round has run yet (right after install)
			}
			stale := run.LastSuccess == nil || now.Sub(*run.LastSuccess) > time.Duration(maxAge)*time.Minute
			if run.LastOK && !stale {
				continue
			}
			reason := "son başarılı okuma " + maxAgeText(run.LastSuccess, now)
			reasonEN := "last successful read: " + maxAgeTextEN(run.LastSuccess, now)
			if !run.LastOK && run.LastError != "" {
				reason, reasonEN = run.LastError, run.LastError
			}
			ms = append(ms, Match{Fingerprint: healthAlertFingerprint("data_stale", run.CMIP, "collection", run.CMIP),
				Title:     "Guardium sağlık verisi güncellenmiyor: " + run.Name,
				Summary:   fmt.Sprintf("%s için sağlık turu başarısız ya da %d dakikadır yenilenmedi: %s", run.Name, maxAge, reason),
				TitleEN:   "Guardium health data not updating: " + run.Name,
				SummaryEN: fmt.Sprintf("The health collection for %s failed or has not refreshed for %d minutes: %s", run.Name, maxAge, reasonEN),
				Count:     1,
				Evidence:  map[string]any{"cm_ip": run.CMIP, "name": run.Name, "last_ok": run.LastOK, "last_error": run.LastError, "max_age_minutes": maxAge},
				Fields:    []notify.Field{{Name: "Central Manager", Value: run.Name}, {Name: "Ayrıntı", Value: reason, ValueEN: reasonEN}}})
		}
	case "resource":
		disk := float64(pInt(p, "disk_percent", int(healthDiskWarnPercent)))
		free := float64(pInt(p, "buffer_free_percent", int(healthBufferWarnFree)))
		states, err := gm.latestHealthStates(ctx, cms)
		if err != nil {
			return evalResult{}, err
		}
		keys := healthDeviceKeys{byName: map[string]string{}}
		unitStates := map[string]healthStateView{}
		for _, v := range states {
			if v.Kind != healthKindUnit {
				continue
			}
			unitStates[v.CMIP+"|"+v.Key] = v
			keys.byName[strings.ToLower(v.Key)] = v.Key
			keys.byName[strings.ToLower(v.Name)] = v.Key
			if host, _ := v.Attrs["host"].(string); host != "" {
				keys.byName[strings.ToLower(host)] = v.Key
			}
		}
		snmp, _ := gm.healthSNMP(ctx, keys, false)
		buffer, _ := gm.healthBuffer(ctx, keys, false)
		for id, unit := range unitStates {
			for _, f := range healthResourceFindings(unit.Role, snmp[id], buffer[id], disk, free) {
				what := map[string]string{"root_disk": "kök disk (/) doluluğu", "var_disk": "/var disk doluluğu", "free_buffer": "boş sniffer tamponu"}[f.Metric]
				whatEN := guardiumResourceEN[what]
				value := formatFindingValue(f)
				ms = append(ms, Match{Fingerprint: healthAlertFingerprint("resource", unit.CMIP, "resource", unit.Key+"|"+f.Metric),
					Title:     fmt.Sprintf("Guardium %s: %s %s", healthRoleLabel(unit.Role), unit.Name, what),
					Summary:   fmt.Sprintf("%s birimindeki %s %s (eşik %v).", unit.Name, what, value, f.Threshold),
					TitleEN:   fmt.Sprintf("Guardium %s: %s %s", healthRoleLabelEN(unit.Role), unit.Name, whatEN),
					SummaryEN: fmt.Sprintf("%s on unit %s is %s (threshold %v).", whatEN, unit.Name, value, f.Threshold),
					Severity:  f.Severity, Count: 1,
					Evidence: map[string]any{"cm_ip": unit.CMIP, "key": unit.Key, "name": unit.Name, "metric": f.Metric, "value": f.Value, "threshold": f.Threshold},
					Fields:   []notify.Field{{Name: "Birim", Value: unit.Name}, {Name: "Ölçüm", Value: what, ValueEN: whatEN}, {Name: "Değer", Value: value}}})
			}
		}
	default:
		return evalResult{}, fmt.Errorf("guardium_health: bilinmeyen check %q", check)
	}
	return stateful(ms), nil
}

// maxAgeTextEN is the English of maxAgeText.
func maxAgeTextEN(last *time.Time, now time.Time) string {
	if last == nil {
		return "never"
	}
	return healthDurationTextEN(int(now.Sub(*last).Minutes())) + " ago"
}

func maxAgeText(last *time.Time, now time.Time) string {
	if last == nil {
		return "hiç yok"
	}
	return healthDurationText(int(now.Sub(*last).Minutes())) + " önce"
}
