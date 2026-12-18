// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
)

// The archives restored from monitored Guardium devices contain Guardium's OWN backup/archive and account management
// records (ga_* tables). These records are evidence for the customer's questions "when are backups taken in Guardium, who
// manages the accounts, is there LDAP". The data is valid up to the period covered by the loaded archives.

// kvLines parses "PREFIX.KEY = value" lines into a map.
func kvLines(all, prefix string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(all, "\n") {
		line = strings.TrimRight(line, "\r")
		if !strings.HasPrefix(line, prefix+".") {
			continue
		}
		rest := strings.TrimPrefix(line, prefix+".")
		if i := strings.Index(rest, " = "); i > 0 {
			out[rest[:i]] = strings.TrimSpace(rest[i+3:])
		}
	}
	return out
}

// braceKV parses the "{A=b, C=d}" form.
func braceKV(s string) map[string]string {
	out := map[string]string{}
	s = strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "{}"))
	for _, part := range strings.Split(s, ", ") {
		if i := strings.Index(part, "="); i > 0 {
			out[strings.TrimSpace(part[:i])] = strings.TrimSpace(part[i+1:])
		}
	}
	return out
}

func parseGTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"2006-01-02 15:04:05.0", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return &t
		}
	}
	return nil
}

// firstPerDay returns the earliest time for each calendar day (there can be several devices/runs on the same day).
func firstPerDay(ts []time.Time) []time.Time {
	sort.Slice(ts, func(i, j int) bool { return ts[i].Before(ts[j]) })
	var out []time.Time
	last := ""
	for _, t := range ts {
		if d := t.UTC().Format("2006-01-02"); d != last {
			out = append(out, t)
			last = d
		}
	}
	return out
}

// dayOf is the start of the UTC calendar day of the time.
func dayOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// calendarSpan is the number of calendar days between two times (both ends included). If computed from the difference between hours (first day 23:00,
// last day 01:00) the period comes out one day short and the active days look greater than the period ("91/90").
func calendarSpan(first, last time.Time) int {
	a, b := dayOf(first), dayOf(last)
	if b.Before(a) {
		return 0
	}
	return int(b.Sub(a).Hours()/24+0.5) + 1
}

// activeSpan gives the number of active days from the event times and the number of calendar days of the period between the first and last event (active <= period).
func activeSpan(ts []time.Time) (active, span int) {
	days := firstPerDay(ts)
	if len(days) == 0 {
		return 0, 0
	}
	return len(days), calendarSpan(days[0], days[len(days)-1])
}

func medianDur(ts []time.Time) time.Duration {
	ts = firstPerDay(ts)
	if len(ts) < 3 {
		return 0
	}
	d := make([]time.Duration, 0, len(ts)-1)
	for i := 1; i < len(ts); i++ {
		d = append(d, ts[i].Sub(ts[i-1]))
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return d[len(d)/2]
}

func modeHour(ts []time.Time) int {
	cnt := map[int]int{}
	best, bestN := 0, 0
	for _, t := range ts {
		cnt[t.Hour()]++
		if cnt[t.Hour()] > bestN {
			best, bestN = t.Hour(), cnt[t.Hour()]
		}
	}
	return best
}

// ActivityStat is the summary of one activity kind of Guardium.
type ActivityStat struct {
	Key         string     `json:"key"`
	Title       Loc        `json:"title"`
	Success     int64      `json:"success"`
	Failed      int64      `json:"failed"`
	FirstAt     *time.Time `json:"first_at"`
	LastSuccess *time.Time `json:"last_success"`
	LastFailure *time.Time `json:"last_failure"`
	MedianHours float64    `json:"median_interval_hours"` // median time between the first events of consecutive active days
	TypicalHour int        `json:"typical_hour_utc"`
	ActiveDays  int        `json:"active_days"`
	SpanDays    int        `json:"span_days"`
}

// HostCoverage is the archive coverage of a Guardium device.
type HostCoverage struct {
	Host        string     `json:"host"`
	Entries     int64      `json:"entries"`
	FirstDay    *time.Time `json:"first_day"`
	LastDay     *time.Time `json:"last_day"`
	Days        int64      `json:"days_covered"`
	SpanDays    int64      `json:"span_days"`
	CoveragePct float64    `json:"coverage_pct"`
	LastEntryAt *time.Time `json:"last_entry_at"`
}

// GuardiumParam is a Guardium management console parameter.
type GuardiumParam struct {
	Key        string `json:"key"`
	Value      string `json:"value"`
	Title      Loc    `json:"title"`
	Concerning bool   `json:"concerning"`
}

// GuardiumBackupEvidence is the Guardium-side backup/archive evidence.
type GuardiumBackupEvidence struct {
	Available     bool            `json:"available"`
	DataHorizon   *time.Time      `json:"data_horizon"`
	Activities    []ActivityStat  `json:"activities"`
	Hosts         []HostCoverage  `json:"hosts"`
	ConfigBackups []HostCoverage  `json:"config_backups"`
	Params        []GuardiumParam `json:"params"`
	Findings      []Finding       `json:"findings"`
}

type actSpec struct {
	key       string
	title     Loc
	atype     string
	startLike string // START event for the frequency (comment)
	okLike    string // success marker (comment ILIKE)
}

var guardiumActivities = []actSpec{
	{"archive", L("Arşivleme (ARCHIVE data)", "Archiving (ARCHIVE data)"), "2", "ARCHIVE data - START", "ARCHIVE data - DONE"},
	{"export", L("Dışa aktarma (EXPORT data → aggregator)", "Export (EXPORT data → aggregator)"), "38", "EXPORT data - START", "EXPORT data - DONE"},
	{"send", L("Dosyayı uzak sunucuya gönderme (Send)", "Sending files to remote hosts (Send)"), "3", "", "Send Completed"},
	{"config_backup", L("Sistem/yapılandırma yedeği (SQLGUARD_CONFIG)", "System/configuration backup (SQLGUARD_CONFIG)"), "44", "Starting system backup", "Backup done."},
	{"purge", L("Eski veriyi temizleme (Purge)", "Purging old data (Purge)"), "5", "Purge Day - START", "Purge Day - DONE"},
}

// GuardiumBackup produces evidence from ga_aggregator_activity_log / ga_catalog_entry / ADMINCONSOLE_PARAMETER.
func (a *Assurance) GuardiumBackup(ctx context.Context) (GuardiumBackupEvidence, error) {
	ev := GuardiumBackupEvidence{Activities: []ActivityStat{}, Hosts: []HostCoverage{}, ConfigBackups: []HostCoverage{}, Params: []GuardiumParam{}, Findings: []Finding{}}
	if a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil {
		return ev, nil
	}
	conn := a.GM.Repo.Conn
	var total uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM ga_aggregator_activity_log`).Scan(&total); err != nil || total == 0 {
		return ev, nil
	}
	ev.Available = true
	var horizon string
	_ = conn.QueryRow(ctx, `SELECT max(TIMESTAMP) FROM ga_aggregator_activity_log`).Scan(&horizon)
	ev.DataHorizon = parseGTime(horizon)
	h := time.Now().UTC()
	if ev.DataHorizon != nil {
		h = *ev.DataHorizon
	}
	since := h.AddDate(0, 0, -90).Format("2006-01-02 15:04:05")

	for _, sp := range guardiumActivities {
		st := ActivityStat{Key: sp.key, Title: sp.title}
		var okN, failN uint64
		var first, lastOK, lastFail string
		if err := conn.QueryRow(ctx, `SELECT countIf(STATUS = '1' AND COMMENT ILIKE ?), countIf(STATUS = '0'), min(TIMESTAMP), maxIf(TIMESTAMP, STATUS = '1' AND COMMENT ILIKE ?), maxIf(TIMESTAMP, STATUS = '0')
			FROM ga_aggregator_activity_log WHERE ACTIVITY_TYPE = ? AND TIMESTAMP >= ?`, sp.okLike+"%", sp.okLike+"%", sp.atype, since).Scan(&okN, &failN, &first, &lastOK, &lastFail); err != nil {
			continue
		}
		st.Success, st.Failed = int64(okN), int64(failN)
		if st.Success+st.Failed == 0 {
			continue
		}
		st.FirstAt, st.LastSuccess, st.LastFailure = parseGTime(first), parseGTime(lastOK), parseGTime(lastFail)
		if lastOK == "" {
			st.LastSuccess = nil
		}
		if lastFail == "" {
			st.LastFailure = nil
		}
		// Rhythm and active days: for activities with no start event (Send) the success events are used (previously it appeared as 0/0).
		if like := firstNonEmpty(sp.startLike, sp.okLike); like != "" {
			if rows, err := conn.Query(ctx, `SELECT TIMESTAMP FROM ga_aggregator_activity_log WHERE ACTIVITY_TYPE = ? AND COMMENT ILIKE ? AND TIMESTAMP >= ? ORDER BY TIMESTAMP`, sp.atype, like+"%", since); err == nil {
				var ts []time.Time
				for rows.Next() {
					var s string
					if rows.Scan(&s) == nil {
						if t := parseGTime(s); t != nil {
							ts = append(ts, *t)
						}
					}
				}
				rows.Close()
				st.MedianHours = float64(int(medianDur(ts).Minutes()*10/60)) / 10
				st.TypicalHour = modeHour(ts)
				st.ActiveDays, st.SpanDays = activeSpan(ts)
			}
		}
		ev.Activities = append(ev.Activities, st)
	}

	// Archive coverage per device (ga_catalog_entry).
	if rows, err := conn.Query(ctx, `SELECT SOURCE_HOST, count(), max(TIMESTAMP), min(FROM_DATE), max(TO_DATE), uniqExact(substring(TO_DATE, 1, 10))
		FROM ga_catalog_entry WHERE ENTRY_TYPE = 'Data Entry' AND SOURCE_HOST IS NOT NULL GROUP BY SOURCE_HOST ORDER BY count() DESC LIMIT 30`); err == nil {
		for rows.Next() {
			var host *string
			var n, days uint64
			var last, from, to string
			if rows.Scan(&host, &n, &last, &from, &to, &days) != nil || host == nil {
				continue
			}
			hc := HostCoverage{Host: *host, Entries: int64(n), Days: int64(days), LastEntryAt: parseGTime(last), FirstDay: parseGTime(from), LastDay: parseGTime(to)}
			if hc.FirstDay != nil && hc.LastDay != nil {
				hc.SpanDays = int64(calendarSpan(*hc.FirstDay, *hc.LastDay))
				if hc.Days > hc.SpanDays && hc.SpanDays > 0 { // TO_DATE days cannot spill outside the period
					hc.Days = hc.SpanDays
				}
				if hc.SpanDays > 0 {
					hc.CoveragePct = float64(int(float64(hc.Days)/float64(hc.SpanDays)*1000)) / 10
					if hc.CoveragePct > 100 {
						hc.CoveragePct = 100
					}
				}
			}
			ev.Hosts = append(ev.Hosts, hc)
		}
		rows.Close()
	}
	if rows, err := conn.Query(ctx, `SELECT SOURCE_HOST, count(), max(TIMESTAMP), min(TIMESTAMP) FROM ga_catalog_entry WHERE ENTRY_TYPE = 'BACKUP_CONFIG' AND SOURCE_HOST IS NOT NULL GROUP BY SOURCE_HOST ORDER BY max(TIMESTAMP) DESC`); err == nil {
		for rows.Next() {
			var host *string
			var n uint64
			var last, first string
			if rows.Scan(&host, &n, &last, &first) != nil || host == nil {
				continue
			}
			ev.ConfigBackups = append(ev.ConfigBackups, HostCoverage{Host: *host, Entries: int64(n), LastEntryAt: parseGTime(last), FirstDay: parseGTime(first)})
		}
		rows.Close()
	}

	// Management console parameters.
	var all *string
	if err := conn.QueryRow(ctx, `SELECT ALL_VALUES FROM ga_guard_user_activity_audit WHERE OBJECT = 'ADMINCONSOLE_PARAMETER' ORDER BY TIMESTAMP DESC LIMIT 1`).Scan(&all); err == nil && all != nil {
		p := kvLines(*all, "ADMINCONSOLE_PARAMETER")
		nullish := func(v string) bool { return v == "" || v == "null" }
		type pp struct {
			key        string
			title      Loc
			concerning func(v string) bool
		}
		for _, x := range []pp{
			{"RETENTION", L("Veri saklama süresi (gün)", "Data retention (days)"), nil},
			{"ARCHIVE_AT_AGE", L("Arşivleme yaşı (gün)", "Archive at age (days)"), nil},
			{"PURGE_AT_AGE", L("Temizleme yaşı (gün)", "Purge at age (days)"), nil},
			{"ARCHIVE_DEST_HOST", L("Arşiv uzak hedef sunucusu", "Archive remote destination host"), nullish},
			{"ARCHIVE_DEST_DIR", L("Arşiv uzak hedef dizini", "Archive remote destination directory"), nullish},
			{"ARCHIVE_TO_HOST", L("Arşivi uzak sunucuya gönder (0/1)", "Send archive to remote host (0/1)"), func(v string) bool { return v == "0" }},
			{"BACKUP_DATA", L("Veri yedekleme (0/1)", "Data backup (0/1)"), nil},
			{"BACKUP_DESC", L("Yapılandırma yedekleme (0/1)", "Configuration backup (0/1)"), nil},
			{"AUTH_SERV_TYPE", L("Kimlik doğrulama kaynağı", "Authentication source"), nil},
		} {
			v, ok := p[x.key]
			if !ok {
				continue
			}
			// Guardium writes an undefined value as the text "null": it returns empty so that the screen shows "not defined" instead of "null".
			if strings.EqualFold(strings.TrimSpace(v), "null") {
				v = ""
			}
			ev.Params = append(ev.Params, GuardiumParam{Key: x.key, Value: v, Title: x.title, Concerning: x.concerning != nil && x.concerning(v)})
		}
	}

	// Bulgular.
	add := func(f Finding) { ev.Findings = append(ev.Findings, f) }
	act := map[string]ActivityStat{}
	for _, s := range ev.Activities {
		act[s.Key] = s
	}
	if s, ok := act["archive"]; ok {
		if s.Failed > 0 {
			add(Finding{Key: "guardium_archive_failures", Severity: "medium", Title: L("Guardium arşivleme hataları", "Guardium archiving failures"),
				Detail: L(fmt.Sprintf("Son 90 günde %d başarısız arşivleme (başarılı: %d).", s.Failed, s.Success), fmt.Sprintf("%d failed archive runs in the last 90 days (successful: %d).", s.Failed, s.Success))})
		}
	} else {
		add(Finding{Key: "guardium_no_archive", Severity: "medium", Title: L("Guardium arşivleme etkinliği görünmüyor", "No Guardium archiving activity visible"), Detail: L("Son 90 günde arşivleme kaydı yok.", "No archive records in the last 90 days.")})
	}
	if s, ok := act["send"]; ok && s.Failed > 0 {
		sev := "medium"
		if s.LastFailure != nil && (s.LastSuccess == nil || s.LastFailure.After(*s.LastSuccess)) {
			sev = "high"
		}
		add(Finding{Key: "guardium_send_failures", Severity: sev, Title: L("Guardium arşivinin uzak sunucuya kopyalanması başarısız", "Copying Guardium archives to remote hosts failed"),
			Detail: L(fmt.Sprintf("Son 90 günde %d kopyalama hatası (başarılı: %d). Uzak kopya, felaket kurtarma için kritiktir.", s.Failed, s.Success), fmt.Sprintf("%d copy failures in the last 90 days (successful: %d). The remote copy is critical for disaster recovery.", s.Failed, s.Success))})
	}
	for _, p := range ev.Params {
		if p.Key == "ARCHIVE_DEST_HOST" && p.Concerning {
			add(Finding{Key: "guardium_no_archive_dest", Severity: "medium", Title: L("Guardium arşivi için uzak hedef tanımlı değil", "No remote destination defined for Guardium archives"),
				Detail: L("ARCHIVE_DEST_HOST boş: arşivler yalnızca cihazın kendi diskinde ya da başka bir yöntemle taşınıyor olabilir.", "ARCHIVE_DEST_HOST is empty: archives may remain on the appliance's own disk unless moved another way.")})
		}
	}
	for _, c := range ev.ConfigBackups {
		if c.LastEntryAt != nil && ev.DataHorizon != nil && ev.DataHorizon.Sub(*c.LastEntryAt) > 30*24*time.Hour {
			add(Finding{Key: "guardium_config_backup_stale_" + c.Host, Severity: "low", Title: L("Yapılandırma yedeği eski: "+c.Host, "Stale configuration backup: "+c.Host),
				Detail: L("Son kayıt "+humantime.Date(*c.LastEntryAt, "tr")+".", "Last entry "+humantime.Date(*c.LastEntryAt, "en")+".")})
		}
	}
	for _, hc := range ev.Hosts {
		if hc.SpanDays >= 14 && hc.CoveragePct < 90 {
			add(Finding{Key: "guardium_gap_" + hc.Host, Severity: "low", Title: L("Arşiv kapsamında boşluk: "+hc.Host, "Gap in archive coverage: "+hc.Host),
				Detail: L(fmt.Sprintf("%d günlük dönemin %%%s kadarı arşivlenmiş.", hc.SpanDays, strings.Replace(fmt.Sprintf("%.1f", hc.CoveragePct), ".", ",", 1)), fmt.Sprintf("%.1f%% of a %d-day period is archived.", hc.CoveragePct, hc.SpanDays))})
		}
	}
	return ev, nil
}

// ---- Guardium identity / account management evidence ----

// GuardiumAccount is an account in Guardium (last known state).
type GuardiumAccount struct {
	ID              string     `json:"id"`
	Login           string     `json:"login"`
	Disabled        bool       `json:"disabled"`
	Directory       bool       `json:"directory_user"` // imported from LDAP
	PwdExpireOff    bool       `json:"password_expiry_disabled"`
	APIOnly         bool       `json:"api_only"`
	Created         *time.Time `json:"created"`
	LastLogin       *time.Time `json:"last_login"`
	PasswordChanged *time.Time `json:"password_changed"`
	PasswordAgeDays *int       `json:"password_age_days"`
}

// GuardiumActor is the Guardium user who performs account/role management actions.
type GuardiumActor struct {
	Actor    string     `json:"actor"`
	Accounts int64      `json:"account_changes"`
	Roles    int64      `json:"role_changes"`
	LDAP     int64      `json:"ldap_changes"`
	LastAt   *time.Time `json:"last_at"`
}

// GuardiumLogin is the summary of Guardium UI/CLI logins.
type GuardiumLogin struct {
	User        string     `json:"user"`
	Success     int64      `json:"success"`
	Failed      int64      `json:"failed"`
	LastSuccess *time.Time `json:"last_success"`
	LastFailed  *time.Time `json:"last_failed"`
}

// GuardiumLDAP is Guardium's LDAP configuration (no password).
type GuardiumLDAP struct {
	Configured bool       `json:"configured"`
	Host       string     `json:"host"`
	Port       string     `json:"port"`
	BaseDN     string     `json:"base_dn"`
	Secure     string     `json:"secure_connection"`
	Cleartext  bool       `json:"cleartext"`
	ChangedBy  string     `json:"last_changed_by"`
	ChangedAt  *time.Time `json:"last_changed_at"`
	Changes    int64      `json:"changes"`
	AuthSource string     `json:"auth_source"`
}

// GuardiumIdentityEvidence is the Guardium-side account / separation of duties / LDAP evidence.
type GuardiumIdentityEvidence struct {
	Available bool              `json:"available"`
	Accounts  []GuardiumAccount `json:"accounts"`
	Actors    []GuardiumActor   `json:"account_managers"`
	Logins    []GuardiumLogin   `json:"logins"`
	LDAP      GuardiumLDAP      `json:"ldap"`
	Findings  []Finding         `json:"findings"`
}

// GuardiumIdentity produces the account/role/LDAP evidence from ga_guard_user_activity_audit and ga_guard_user_login.
func (a *Assurance) GuardiumIdentity(ctx context.Context) (GuardiumIdentityEvidence, error) {
	ev := GuardiumIdentityEvidence{Accounts: []GuardiumAccount{}, Actors: []GuardiumActor{}, Logins: []GuardiumLogin{}, Findings: []Finding{}}
	if a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil {
		return ev, nil
	}
	conn := a.GM.Repo.Conn
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM ga_guard_user_activity_audit WHERE OBJECT IN ('TURBINE_USER','TURBINE_USER_GROUP_ROLE','LDAP_CONFIG')`).Scan(&n); err != nil || n == 0 {
		return ev, nil
	}
	ev.Available = true
	now := time.Now().UTC()

	// Accounts: the last state of each user (deleted ones excluded).
	if rows, err := conn.Query(ctx, `SELECT ID_VALUE, argMax(ALL_VALUES, TIMESTAMP), argMax(ACTIVITY_TYPE, TIMESTAMP) FROM ga_guard_user_activity_audit WHERE OBJECT = 'TURBINE_USER' GROUP BY ID_VALUE`); err == nil {
		for rows.Next() {
			var id, all *string
			var typ string
			if rows.Scan(&id, &all, &typ) != nil || id == nil || all == nil || typ == "3" {
				continue
			}
			kv := kvLines(*all, "TURBINE_USER")
			od := braceKV(kv["OBJECTDATA"])
			acc := GuardiumAccount{ID: *id, Login: kv["LOGIN_NAME"], Disabled: kv["DISABLED"] == "T", Directory: od["LDAP_CONFIG_ID"] != "" && od["LDAP_CONFIG_ID"] != "null",
				PwdExpireOff: od["PWD_EXPIRE_DISABLED"] == "true", APIOnly: od["API_ONLY"] == "true", Created: parseGTime(kv["CREATED"]), PasswordChanged: parseGTime(kv["PASSWORD_CHANGED"])}
			if t, err := time.Parse("Mon Jan 02 15:04:05 MST 2006", kv["LAST_LOGIN"]); err == nil {
				acc.LastLogin = &t
			}
			if acc.PasswordChanged != nil {
				d := int(now.Sub(*acc.PasswordChanged).Hours() / 24)
				acc.PasswordAgeDays = &d
			}
			if acc.Login != "" {
				ev.Accounts = append(ev.Accounts, acc)
			}
		}
		rows.Close()
	}
	sort.Slice(ev.Accounts, func(i, j int) bool {
		return strings.ToLower(ev.Accounts[i].Login) < strings.ToLower(ev.Accounts[j].Login)
	})

	// Those who made account/role/LDAP changes.
	byActor := map[string]*GuardiumActor{}
	// A user updating their own profile (writing LAST_LOGIN during login) does not count as account management.
	if rows, err := conn.Query(ctx, `SELECT USER_NAME, OBJECT, count(), max(TIMESTAMP) FROM ga_guard_user_activity_audit WHERE OBJECT IN ('TURBINE_USER','TURBINE_USER_GROUP_ROLE','LDAP_CONFIG','ALLOWED_ROLE')
		AND ACTIVITY_TYPE IN ('1','2','3')
		AND NOT (OBJECT = 'TURBINE_USER' AND positionCaseInsensitive(coalesce(ALL_VALUES, ''), concat('LOGIN_NAME = ', USER_NAME, char(10))) > 0)
		GROUP BY USER_NAME, OBJECT`); err == nil {
		for rows.Next() {
			var u, obj, last string
			var c uint64
			if rows.Scan(&u, &obj, &c, &last) != nil {
				continue
			}
			g := byActor[u]
			if g == nil {
				g = &GuardiumActor{Actor: u}
				byActor[u] = g
			}
			switch obj {
			case "TURBINE_USER":
				g.Accounts += int64(c)
			case "LDAP_CONFIG":
				g.LDAP += int64(c)
			default:
				g.Roles += int64(c)
			}
			if t := parseGTime(last); t != nil && (g.LastAt == nil || t.After(*g.LastAt)) {
				g.LastAt = t
			}
		}
		rows.Close()
	}
	for _, g := range byActor {
		ev.Actors = append(ev.Actors, *g)
	}
	sort.Slice(ev.Actors, func(i, j int) bool {
		return ev.Actors[i].Accounts+ev.Actors[i].Roles+ev.Actors[i].LDAP > ev.Actors[j].Accounts+ev.Actors[j].Roles+ev.Actors[j].LDAP
	})

	// Logins (last 90 days, relative to the data horizon).
	var horizon string
	_ = conn.QueryRow(ctx, `SELECT max(TIMESTAMP) FROM ga_guard_user_login`).Scan(&horizon)
	h := now
	if t := parseGTime(horizon); t != nil {
		h = *t
	}
	if rows, err := conn.Query(ctx, `SELECT USER_NAME, countIf(SUCCEDED = '1'), countIf(SUCCEDED = '0'), maxIf(TIMESTAMP, SUCCEDED = '1'), maxIf(TIMESTAMP, SUCCEDED = '0')
		FROM ga_guard_user_login WHERE TIMESTAMP >= ? GROUP BY USER_NAME ORDER BY count() DESC LIMIT 25`, h.AddDate(0, 0, -90).Format("2006-01-02 15:04:05")); err == nil {
		for rows.Next() {
			var l GuardiumLogin
			var ok, bad uint64
			var ls, lf string
			if rows.Scan(&l.User, &ok, &bad, &ls, &lf) != nil {
				continue
			}
			l.Success, l.Failed = int64(ok), int64(bad)
			if ls != "" {
				l.LastSuccess = parseGTime(ls)
			}
			if lf != "" {
				l.LastFailed = parseGTime(lf)
			}
			ev.Logins = append(ev.Logins, l)
		}
		rows.Close()
	}

	// LDAP configuration (the last record).
	var ldapAll *string
	var ldapTS string
	if err := conn.QueryRow(ctx, `SELECT ALL_VALUES, TIMESTAMP FROM ga_guard_user_activity_audit WHERE OBJECT = 'LDAP_CONFIG' ORDER BY TIMESTAMP DESC LIMIT 1`).Scan(&ldapAll, &ldapTS); err == nil && ldapAll != nil {
		kv := kvLines(*ldapAll, "LDAP_CONFIG")
		ev.LDAP = GuardiumLDAP{Configured: kv["SOURCE_HOST"] != "", Host: kv["SOURCE_HOST"], Port: kv["SOURCE_PORT"], BaseDN: kv["SOURCE_DNBASE"], Secure: kv["SECURE_CONNECTION"],
			Cleartext: strings.EqualFold(kv["SECURE_CONNECTION"], "Simple") || strings.EqualFold(kv["SECURE_CONNECTION"], "none"), ChangedAt: parseGTime(ldapTS)}
		var by string
		var cnt uint64
		_ = conn.QueryRow(ctx, `SELECT argMax(USER_NAME, TIMESTAMP), count() FROM ga_guard_user_activity_audit WHERE OBJECT = 'LDAP_CONFIG'`).Scan(&by, &cnt)
		ev.LDAP.ChangedBy, ev.LDAP.Changes = by, int64(cnt)
	}
	var admAll *string
	if err := conn.QueryRow(ctx, `SELECT ALL_VALUES FROM ga_guard_user_activity_audit WHERE OBJECT = 'ADMINCONSOLE_PARAMETER' ORDER BY TIMESTAMP DESC LIMIT 1`).Scan(&admAll); err == nil && admAll != nil {
		ev.LDAP.AuthSource = kvLines(*admAll, "ADMINCONSOLE_PARAMETER")["AUTH_SERV_TYPE"]
	}

	// Bulgular.
	add := func(f Finding) { ev.Findings = append(ev.Findings, f) }
	if ev.LDAP.Configured && ev.LDAP.Cleartext {
		add(Finding{Key: "guardium_ldap_cleartext", Severity: "medium", Title: L("Guardium LDAP bağlantısı şifresiz (Simple)", "Guardium LDAP connection is not encrypted (Simple)"),
			Detail: L(fmt.Sprintf("%s:%s sunucusuna 'Simple' bağlantı: kullanıcı parolaları ağda açık gider.", ev.LDAP.Host, ev.LDAP.Port), fmt.Sprintf("'Simple' connection to %s:%s: user passwords travel in cleartext.", ev.LDAP.Host, ev.LDAP.Port))})
	}
	var noExpire, oldPwd, neverChanged []string
	for _, ac := range ev.Accounts {
		if ac.Disabled {
			continue
		}
		if ac.PwdExpireOff && !ac.Directory {
			noExpire = append(noExpire, ac.Login)
		}
		if ac.PasswordAgeDays != nil && *ac.PasswordAgeDays > 90 && !ac.Directory {
			oldPwd = append(oldPwd, ac.Login)
		}
	}
	if len(noExpire) > 0 {
		add(Finding{Key: "guardium_pwd_expiry_off", Severity: "medium", Users: noExpire, Title: L("Parola süresi dolmayacak şekilde ayarlı Guardium hesapları", "Guardium accounts with password expiry disabled"),
			Detail: L("PWD_EXPIRE_DISABLED etkin yerel hesaplar parola yenilemeden kullanılabilir.", "Local accounts with PWD_EXPIRE_DISABLED can be used without ever renewing the password.")})
	}
	if len(oldPwd) > 0 {
		add(Finding{Key: "guardium_pwd_old", Severity: "low", Users: oldPwd, Title: L("90 günden eski parolalı Guardium yerel hesapları", "Guardium local accounts with passwords older than 90 days"),
			Detail: L("Son parola değişikliği 90 günden eski.", "The last password change is older than 90 days.")})
	}
	_ = neverChanged
	return ev, nil
}
