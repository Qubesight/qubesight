// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/license"
)

// Assurance Center summary: for each of the questions customers ask most often, an answer produced from LIVE system data, a status and
// evidence links. The answers are not fixed text; they are computed from the current state of the relevant services (identity, integrity, backup/DR, alarm, sensitive data...)
// and change when the configuration breaks.

// ScoreFact is a number/value that supports the answer.
type ScoreFact struct {
	Label Loc    `json:"label"`
	Value string `json:"value"`
	// ValueEN is the English counterpart if the value depends on language; if empty Value is shown as it is in both languages (numbers, names).
	ValueEN string `json:"value_en,omitempty"`
	// At is set when the fact is a point in time: RFC 3339 in UTC, for the client to show in the display time zone. Value then
	// carries the same instant (kept for older clients).
	At string `json:"at,omitempty"`
}

// ScoreLink is the UI section where the evidence is.
type ScoreLink struct {
	Label Loc    `json:"label"`
	Path  string `json:"path"`
}

// ScoreItem is the answer for a single question.
type ScoreItem struct {
	ID          string      `json:"id"`
	Group       string      `json:"group"`
	Question    Loc         `json:"question"`
	Status      string      `json:"status"` // pass | warn | fail | info
	Answer      Loc         `json:"answer"`
	Facts       []ScoreFact `json:"facts"`
	Gaps        []Loc       `json:"gaps"`
	Links       []ScoreLink `json:"links"`
	Regulations []string    `json:"regulations"`
}

// GroupScore is the summary of a question group.
type GroupScore struct {
	ID    string `json:"id"`
	Title Loc    `json:"title"`
	Pass  int    `json:"pass"`
	Warn  int    `json:"warn"`
	Fail  int    `json:"fail"`
	Info  int    `json:"info"`
}

// Scorecard is the answer to all the questions.
type Scorecard struct {
	GeneratedAt time.Time         `json:"generated_at"`
	Items       []ScoreItem       `json:"items"`
	Groups      []GroupScore      `json:"groups"`
	Pass        int               `json:"pass"`
	Warn        int               `json:"warn"`
	Fail        int               `json:"fail"`
	Info        int               `json:"info"`
	Score       int               `json:"score"` // 0-100
	Errors      map[string]string `json:"errors,omitempty"`
}

var scoreGroups = []struct {
	id    string
	title Loc
}{
	{"access", L("Erişim ve hassas veri", "Access and sensitive data")},
	{"identity", L("Kimlik ve görev ayrılığı", "Identity and segregation of duties")},
	{"alerting", L("Alarm ve bildirim", "Alerting and notification")},
	{"integrity", L("Kayıt bütünlüğü ve denetim izi", "Record integrity and self-audit")},
	{"continuity", L("Yedekleme ve süreklilik", "Backup and continuity")},
}

func fact(tr, en, v string) ScoreFact { return ScoreFact{Label: L(tr, en), Value: v} }

// factAt is a point-in-time fact: no time zone is written into the text, the client formats At.
func factAt(tr, en string, t time.Time) ScoreFact {
	ts := t.UTC().Format(time.RFC3339)
	return ScoreFact{Label: L(tr, en), Value: ts, At: ts}
}

// factL produces a fact whose value is also in two languages.
func factL(tr, en, vTR, vEN string) ScoreFact {
	return ScoreFact{Label: L(tr, en), Value: vTR, ValueEN: vEN}
}

// factYN produces a fact with a yes/no value.
func factYN(tr, en string, v bool) ScoreFact {
	a, b := yn(v)
	return factL(tr, en, a, b)
}

// codeLabels are the readable equivalents of the status codes in two languages.
var codeLabels = map[string][2]string{
	"compliant": {"uyumlu", "compliant"}, "partial": {"kısmi", "partial"}, "non_compliant": {"uyumsuz", "non-compliant"},
	"full": {"tam", "full"}, "none": {"yok", "none"},
}

// factCode produces a status code (compliant, full...) as a readable fact in two languages; an unknown code stays as it is.
func factCode(tr, en, code string) ScoreFact {
	if l, ok := codeLabels[code]; ok {
		return factL(tr, en, l[0], l[1])
	}
	return fact(tr, en, code)
}

func link(tr, en, path string) ScoreLink { return ScoreLink{Label: L(tr, en), Path: path} }

func worst(statuses ...string) string {
	rank := map[string]int{"pass": 0, "info": 1, "warn": 2, "fail": 3}
	out := "pass"
	for _, s := range statuses {
		if rank[s] > rank[out] {
			out = s
		}
	}
	return out
}

func yn(b bool) (string, string) {
	if b {
		return "evet", "yes"
	}
	return "hayır", "no"
}

// sections: the output of the relevant services collected in parallel.
type scoreInputs struct {
	identity  *IdentityOverview
	sod       *SoDReport
	access    *AccessSummary
	cold      *ColdTierStatus
	backup    *BackupOverview
	dr        *DRReadiness
	coverage  *Coverage
	rules     []AlertRule
	channels  []NotifyChannel
	ruleMail  bool // e-mail goes to the rule recipients with the server in the Notification tab
	stats     []ChannelStats
	alertStat *AlertStats
	sens      *SensitiveOverview
	assets    *AssetHealthReport
	audit     *AuditSummary
	gBackup   *GuardiumBackupEvidence
	gIdentity *GuardiumIdentityEvidence
	dbAccess  *dbAccessSummary
	scan      *ScanSummary
	logmine   *LogMineSummary
	ingest    *IngestAllowlistBrief
	license   *license.OverEntitlement // licence scope exceeded (only when exceeded; a critical item)
	infra     *infraupg.Notice         // an infrastructure service is behind the release (only then; infra_notice.go)
}

type dbAccessSummary struct {
	Users   int64
	Assets  int64
	Events  int64
	Horizon *time.Time
	TopUser []NameCount
}

func (a *Assurance) collectScoreInputs(ctx context.Context, errs map[string]string) scoreInputs {
	var in scoreInputs
	var mu sync.Mutex
	var wg sync.WaitGroup
	run := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				mu.Lock()
				errs[name] = err.Error()
				mu.Unlock()
			}
		}()
	}
	if a.Identity != nil {
		run("identity", func() error { o := a.Identity.Overview(ctx); in.identity = &o; return nil })
		run("sod", func() error {
			r, ok, err := a.Identity.sodForScore(ctx)
			if ok {
				in.sod = &r
			}
			return err
		})
		run("access", func() error { r, err := a.Identity.Access(ctx, 30); in.access = &r; return err })
	}
	if a.ColdTier != nil {
		run("cold", func() error { r, err := a.coldStatus(ctx); in.cold = &r; return err })
	}
	if a.Backup != nil {
		run("backup", func() error { r, err := a.Backup.Overview(ctx); in.backup = &r; return err })
	}
	if a.DR != nil {
		run("dr", func() error { r, err := a.drReadiness(ctx); in.dr = &r; return err })
	}
	if a.Alerts != nil {
		run("coverage", func() error { r, err := a.Alerts.Coverage(ctx); in.coverage = &r; return err })
		run("rules", func() error { r, err := a.Alerts.ListRules(ctx); in.rules = r; return err })
		run("alert_stats", func() error { r, err := a.Alerts.Stats(ctx); in.alertStat = &r; return err })
		run("assets", func() error {
			params := map[string]any{}
			if rule, err := a.Alerts.GetRule(ctx, "source-silence"); err == nil {
				params = rule.Params
			}
			r, err := a.Alerts.ComputeAssetHealth(ctx, params)
			in.assets = &r
			return err
		})
	}
	if a.Notify != nil {
		run("channels", func() error { r, err := a.Notify.ListChannels(ctx); in.channels = r; return err })
		run("channel_stats", func() error { r, err := a.Notify.Stats(ctx); in.stats = r; return err })
		run("rule_mail", func() error { in.ruleMail = a.Notify.ruleMailInUse(ctx); return nil })
	}
	if a.Sensitive != nil {
		run("sensitive", func() error { r, err := a.Sensitive.Overview(ctx, 30, ""); in.sens = &r; return err })
	}
	if a.Scan != nil {
		run("scan", func() error {
			r, err := a.Scan.Summary(ctx)
			if errors.Is(err, errScanNoDB) {
				return nil // no metadata store: scan data is ignored, it is not an error
			}
			if err == nil {
				in.scan = &r
			}
			return err
		})
	}
	if a.LogMine != nil {
		run("logmine", func() error {
			r, err := a.LogMine.Summary(ctx)
			if errors.Is(err, errLogMineNoDB) {
				return nil // no metadata store: log discovery data is ignored, it is not an error
			}
			if err == nil {
				in.logmine = &r
			}
			return err
		})
	}
	if a.Audit != nil {
		run("audit", func() error { r, err := a.Audit.Summary(ctx); in.audit = &r; return err })
	}
	run("guardium_backup", func() error { r, err := a.guardiumBackup(ctx); in.gBackup = &r; return err })
	run("guardium_identity", func() error { r, err := a.guardiumIdentity(ctx); in.gIdentity = &r; return err })
	run("db_access", func() error { r, err := a.dbAccessSummary(ctx); in.dbAccess = r; return err })
	run("ingest_allowlist", func() error { r, err := a.ingestAllowlistBrief(ctx); in.ingest = r; return err })
	run("license", func() error { in.license = a.currentLicenseOver(ctx); return nil })
	run("infra", func() error {
		if n, known := a.InfraNotice(ctx); known && n.Active {
			in.infra = &n
		}
		return nil
	})
	wg.Wait()
	return in
}

func (a *Assurance) dbAccessSummary(ctx context.Context) (*dbAccessSummary, error) {
	if a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil {
		return nil, nil
	}
	conn := a.GM.Repo.Conn
	var horizon time.Time
	if err := conn.QueryRow(ctx, `SELECT max(last_ts) FROM dash_object_access`).Scan(&horizon); err != nil {
		return nil, err
	}
	if horizon.IsZero() || horizon.Unix() <= 0 {
		return &dbAccessSummary{}, nil
	}
	since := horizon.AddDate(0, 0, -30).Format("2006-01-02")
	out := &dbAccessSummary{}
	h := horizon.UTC()
	out.Horizon = &h
	var users, assets, events uint64
	if err := conn.QueryRow(ctx, `SELECT uniqExact(db_user), uniqExact(asset), sum(events) FROM dash_object_access WHERE day >= toDate(?)`, since).Scan(&users, &assets, &events); err != nil {
		return nil, err
	}
	out.Users, out.Assets, out.Events = int64(users), int64(assets), int64(events)
	if rows, err := conn.Query(ctx, `SELECT db_user, sum(events) c FROM dash_object_access WHERE day >= toDate(?) AND db_user != '' GROUP BY db_user ORDER BY c DESC LIMIT 5`, since); err == nil {
		for rows.Next() {
			var n NameCount
			var c uint64
			if rows.Scan(&n.Name, &c) == nil {
				n.Count = int64(c)
				out.TopUser = append(out.TopUser, n)
			}
		}
		rows.Close()
	}
	return out, nil
}

// Scorecard produces the live answers to all the questions.
func (a *Assurance) Scorecard(ctx context.Context) Scorecard {
	errs := map[string]string{}
	in := a.collectScoreInputs(ctx, errs)
	return a.buildScorecard(in, errs)
}

func (a *Assurance) buildScorecard(in scoreInputs, errs map[string]string) Scorecard {
	sc := Scorecard{GeneratedAt: time.Now().UTC(), Errors: errs}
	add := func(it ScoreItem) {
		if it.Facts == nil {
			it.Facts = []ScoreFact{}
		}
		if it.Gaps == nil {
			it.Gaps = []Loc{}
		}
		// The same path is shown once (so there are no duplicate links and clashing keys in the UI).
		seen := map[string]bool{}
		links := make([]ScoreLink, 0, len(it.Links))
		for _, l := range it.Links {
			if !seen[l.Path] {
				seen[l.Path] = true
				links = append(links, l)
			}
		}
		it.Links = links
		sc.Items = append(sc.Items, it)
	}
	unknown := func(id, group string, q Loc, reg []string, links ...ScoreLink) ScoreItem {
		return ScoreItem{ID: id, Group: group, Question: q, Status: "info", Answer: L("Bu soru için veri okunamadı.", "Data for this question could not be read."), Links: links, Regulations: reg}
	}

	// 1. Who has accessed these systems?
	{
		q := L("Veritabanı sistemlerine kim erişmiş?", "Who accessed the database systems?")
		it := unknown("access_to_systems", "access", q, []string{"PCI DSS 10.2.1", "ISO 27001 A.8.15", "KVKK Md.12"}, link("Denetim panosu", "Audit dashboard", "/dashboards?tab=audit"), link("Güvenlik olayları", "Security events", "/dashboards?tab=security"))
		if d := in.dbAccess; d != nil && d.Events > 0 {
			it.Status = "pass"
			var top []string
			for _, u := range d.TopUser {
				top = append(top, fmt.Sprintf("%s (%d)", u.Name, u.Count))
			}
			it.Answer = L(fmt.Sprintf("Son 30 günde %d veritabanı kullanıcısı, %d sistemde %d işlem gerçekleştirdi; her işlem kullanıcı, istemci IP, nesne ve SQL ile kayıtlı ve sorgulanabilir.", d.Users, d.Assets, d.Events),
				fmt.Sprintf("In the last 30 days %d database users performed %d operations on %d systems; every operation is recorded with user, client IP, object and SQL and is searchable.", d.Users, d.Events, d.Assets))
			it.Facts = []ScoreFact{fact("Kullanıcı", "Users", fmt.Sprint(d.Users)), fact("Sistem", "Systems", fmt.Sprint(d.Assets)), fact("İşlem", "Operations", fmt.Sprint(d.Events)), fact("En etkin", "Most active", strings.Join(top, ", "))}
		} else if d != nil {
			it.Status, it.Answer = "warn", L("Henüz izlenen bir veritabanı etkinliği yok.", "There is no monitored database activity yet.")
		}
		if ac := in.access; ac != nil {
			it.Facts = append(it.Facts, factL("QubeSight girişleri (30 gün)", "QubeSight logins (30 days)", fmt.Sprintf("%d başarılı / %d başarısız", ac.Totals.Success, ac.Totals.Failed), fmt.Sprintf("%d successful / %d failed", ac.Totals.Success, ac.Totals.Failed)))
		}
		add(it)
	}
	// 2. Password policy.
	{
		q := L("Şifre politikası nedir ve uygulanıyor mu?", "What is the password policy and is it enforced?")
		it := unknown("password_policy", "identity", q, []string{"PCI DSS 8.3.4/8.3.6/8.3.7/8.3.9", "ISO 27001 A.5.17", "NIST SP 800-63B"}, link("Parola politikası", "Password policy", "/assurance/identity?tab=policy"))
		if o := in.identity; o != nil {
			met, total := 0, 0
			var gaps []Loc
			for _, c := range o.PolicyChecks {
				total++
				if c.Met {
					met++
				} else {
					gaps = append(gaps, L(fmt.Sprintf("%s: gereken %s, mevcut %s (%s)", c.Title.TR, c.requiredIn(false), c.actualIn(false), c.Standard), fmt.Sprintf("%s: required %s, actual %s (%s)", c.Title.EN, c.requiredIn(true), c.actualIn(true), c.Standard)))
				}
			}
			p := o.Policy
			it.Facts = []ScoreFact{fact("Asgari uzunluk", "Minimum length", fmt.Sprint(p.MinLength)), fact("Parola geçmişi", "History", fmt.Sprint(p.HistoryCount)), fact("Azami yaş (gün)", "Max age (days)", fmt.Sprint(p.MaxAgeDays)),
				factL("Kilitleme", "Lockout", fmt.Sprintf("%d deneme / %d dk", p.LockoutThreshold, p.LockoutMinutes), fmt.Sprintf("%d attempts / %d min", p.LockoutThreshold, p.LockoutMinutes)), fact("Boşta zaman aşımı (dk)", "Idle timeout (min)", fmt.Sprint(p.IdleTimeoutMinutes)),
				fact("Politikaya uymayan hesap", "Non-compliant accounts", fmt.Sprint(o.Totals.NonCompliant))}
			it.Gaps = gaps
			switch {
			case met == total && o.Totals.NonCompliant == 0:
				it.Status = "pass"
			case met >= total-2 && o.Totals.NonCompliant <= 1:
				it.Status = "warn"
			default:
				it.Status = "fail"
			}
			if met == total && o.Totals.NonCompliant > 0 {
				it.Status = "warn"
			}
			it.Answer = L(fmt.Sprintf("Parola politikası kodla uygulanıyor (en az %d karakter, %d karakter sınıfı, son %d parola yeniden kullanılamaz, %d günde bir değişim, %d başarısız denemede %d dk kilit, %d dk boşta oturum kapanır). Politika %d/%d PCI DSS/NIST/ISO tabanını karşılıyor; %d hesabın mevcut parolası politikaya uymuyor.",
				p.MinLength, p.MinClasses, p.HistoryCount, p.MaxAgeDays, p.LockoutThreshold, p.LockoutMinutes, p.IdleTimeoutMinutes, met, total, o.Totals.NonCompliant),
				fmt.Sprintf("The password policy is enforced in code (min %d characters, %d character classes, last %d passwords cannot be reused, change every %d days, %d-minute lockout after %d failed attempts, sessions end after %d idle minutes). The policy meets %d/%d of the PCI DSS/NIST/ISO baseline; %s a password that does not meet it.",
					p.MinLength, p.MinClasses, p.HistoryCount, p.MaxAgeDays, p.LockoutMinutes, p.LockoutThreshold, p.IdleTimeoutMinutes, met, total, enCount(o.Totals.NonCompliant, "account currently holds", "accounts currently hold")))
		}
		add(it)
	}
	// 3. Is there LDAP?
	{
		q := L("Kurumsal dizin (LDAP/AD) entegrasyonu var mı?", "Is there a directory (LDAP/AD) integration?")
		it := unknown("ldap", "identity", q, []string{"ISO 27001 A.5.16", "PCI DSS 8.2.1"}, link("Dizin (LDAP)", "Directory (LDAP)", "/assurance/identity?tab=directory&src=ldap"))
		if o := in.identity; o != nil {
			l := o.LDAP
			tr, en := "", ""
			switch {
			case l.Enabled:
				ok := l.LastTestOK != nil && *l.LastTestOK
				it.Status = "pass"
				if l.Transport == "cleartext" || l.InsecureVerify || !ok {
					it.Status = "warn"
				}
				tr = fmt.Sprintf("Evet: QubeSight %s dizinine (%s) bağlı; %d grup eşlemesi, %d kullanıcı eşlemesi, %d dizin hesabı. LDAP etkinken yalnızca yerel yönetici ve hesap yöneticisi hesapları parolayla girebilir (acil durum hesabı: %d); diğer herkes dizin hesabıyla girer.", l.Host, l.Transport, l.Mappings, l.UserMappings, l.DirectoryUsers, l.BreakGlass)
				en = fmt.Sprintf("Yes: QubeSight is connected to the directory %s (%s); %d group mappings, %d user mappings, %d directory accounts. While LDAP is enabled only the local administrator and access manager accounts can sign in with a password (break-glass accounts: %d); everyone else signs in with their directory account.", l.Host, l.Transport, l.Mappings, l.UserMappings, l.DirectoryUsers, l.BreakGlass)
			default:
				it.Status = "warn"
				tr = "QubeSight'ta LDAP/AD kimlik doğrulaması henüz yapılandırılmamış (tüm hesaplar yerel)."
				en = "LDAP/AD authentication is not configured in QubeSight yet (all accounts are local)."
			}
			if g := in.gIdentity; g != nil && g.Available && g.LDAP.Configured {
				tr += fmt.Sprintf(" İzlenen Guardium cihazında da LDAP yapılandırılmış (%s:%s, bağlantı: %s).", g.LDAP.Host, g.LDAP.Port, g.LDAP.Secure)
				en += fmt.Sprintf(" LDAP is also configured on the monitored Guardium (%s:%s, connection: %s).", g.LDAP.Host, g.LDAP.Port, g.LDAP.Secure)
				it.Facts = append(it.Facts, fact("Guardium LDAP", "Guardium LDAP", fmt.Sprintf("%s:%s (%s)", g.LDAP.Host, g.LDAP.Port, g.LDAP.Secure)))
				if g.LDAP.Cleartext {
					it.Gaps = append(it.Gaps, L("Guardium LDAP bağlantısı şifresiz (Simple)", "Guardium LDAP connection is not encrypted (Simple)"))
				}
			}
			it.Answer = L(tr, en)
			it.Facts = append(it.Facts, factYN("Etkin", "Enabled", l.Enabled), fact("Taşıma", "Transport", l.Transport), fact("Dizin hesabı", "Directory accounts", fmt.Sprint(l.DirectoryUsers)))
			if l.Enabled && l.Transport == "cleartext" {
				it.Gaps = append(it.Gaps, L("QubeSight LDAP bağlantısı şifresiz", "QubeSight LDAP connection is unencrypted"))
			}
		}
		add(it)
	}
	// 4. When are backups taken?
	{
		q := L("Yedekler ne zaman alınıyor ve doğrulanıyor mu?", "When are backups taken and are they verified?")
		it := unknown("backup_schedule", "continuity", q, []string{"PCI DSS 10.5.1", "ISO 27001 A.8.13", "SOX ITGC"}, link("Yedekleme", "Backups", "/data?tab=backup"))
		if b := in.backup; b != nil {
			// The score gives the same result as all the checks on the Backup page (previously only the policy/RPO/verification/last run
			// were counted: while the page showed a problem with the password or backup location missing, here it appeared "on track").
			var statuses []string
			for _, c := range b.Checks {
				statuses = append(statuses, c.Status)
			}
			it.Status = worst(statuses...)
			if b.Postgres.LastSuccess != nil {
				it.Facts = append(it.Facts, factL("Son başarılı yedek", "Last successful backup", fmt.Sprintf("%s önce", roundDur(time.Duration(b.Postgres.AgeMinutes)*time.Minute)), fmt.Sprintf("%s ago", roundDurEN(time.Duration(b.Postgres.AgeMinutes)*time.Minute))))
			}
			it.Facts = append(it.Facts, factL("Zamanlama", "Schedule", b.Schedule.TR, b.Schedule.EN), factL("Saklama", "Retention", fmt.Sprintf("%d yedek / %d gün", b.Config.RetentionCount, b.Config.RetentionDays), fmt.Sprintf("%d backups / %d days", b.Config.RetentionCount, b.Config.RetentionDays)),
				factYN("Uzak kopya", "Off-site copy", b.Postgres.Offsite), factL("Son 30 gün", "Last 30 days", fmt.Sprintf("%d başarılı / %d başarısız", b.Success30d, b.Failed30d), fmt.Sprintf("%d successful / %d failed", b.Success30d, b.Failed30d)))
			ver, verEN := "doğrulanmadı", "not verified"
			if b.Postgres.Verified {
				ver, verEN = "doğrulandı (çözme + SHA-256 + zincir)", "verified (decrypt + SHA-256 + chains)"
			}
			it.Answer = L(fmt.Sprintf("%s; son yedek %s (%s). QubeSight üst verisi ve denetim izi şifreli yedeklenir.", b.Schedule.TR, ageTR(b.Postgres), ver),
				fmt.Sprintf("%s; last backup %s (%s). QubeSight metadata and the self-audit trail are backed up encrypted.", b.Schedule.EN, ageEN(b.Postgres), verEN))
			for _, c := range b.Checks {
				if c.Status == "warn" || c.Status == "fail" {
					it.Gaps = append(it.Gaps, c.Title)
				}
			}
			if g := in.gBackup; g != nil && g.Available {
				for _, s := range g.Activities {
					if s.Key == "archive" {
						it.Facts = append(it.Facts, factL("Guardium arşivleme", "Guardium archiving", fmt.Sprintf("her gün ≈%02d:00 UTC; %d başarılı / %d başarısız (son 90 gün)", s.TypicalHour, s.Success, s.Failed), fmt.Sprintf("daily ≈%02d:00 UTC; %d successful / %d failed (last 90 days)", s.TypicalHour, s.Success, s.Failed)))
					}
					if s.Key == "config_backup" {
						it.Facts = append(it.Facts, factL("Guardium yapılandırma yedeği", "Guardium config backup", fmt.Sprintf("%.0f saatte bir; %d başarılı / %d başarısız", s.MedianHours, s.Success, s.Failed), fmt.Sprintf("every %.0f h; %d successful / %d failed", s.MedianHours, s.Success, s.Failed)))
					}
				}
			}
		}
		add(it)
	}
	// 5 & 6. Is there DR? Does it continue on a zone loss?
	{
		q := L("Felaket kurtarma (DR) ortamı var mı?", "Is there a disaster-recovery (DR) setup?")
		it := unknown("dr_exists", "continuity", q, []string{"ISO 27001 A.5.30 / A.8.14", "SOX ITGC", "PCI DSS 12.10.1"}, link("DR hazırlığı", "DR readiness", "/data?tab=dr"))
		q2 := L("Bir zone'da sorun olursa sistem başka zone'da devam eder mi?", "If one zone fails, does the system continue in another zone?")
		it2 := unknown("zone_failover", "continuity", q2, []string{"ISO 27001 A.8.14", "PCI DSS 12.10.1"}, link("Bölge kaybı simülasyonu", "Zone-loss simulation", "/data?tab=dr"))
		if d := in.dr; d != nil {
			it.Answer = d.AnswerDR
			switch d.DRMode {
			case "active":
				it.Status = "pass"
			case "backup":
				it.Status = "warn"
			default:
				it.Status = "fail"
			}
			it.Facts = []ScoreFact{factL("DR modu", "DR mode", map[string]string{"active": "canlı çoğaltma", "backup": "soğuk DR (yedekten)", "none": "yok"}[d.DRMode], map[string]string{"active": "live replication", "backup": "cold DR (from backup)", "none": "none"}[d.DRMode])}
			if d.Backup != nil && d.Backup.MeasuredRTOMin != nil {
				it.Facts = append(it.Facts, factL("Ölçülen RTO (üst veri)", "Measured RTO (metadata)", fmt.Sprintf("%.1f dk (hedef %d dk)", *d.Backup.MeasuredRTOMin, d.Backup.RTOTargetMin), fmt.Sprintf("%.1f min (target %d min)", *d.Backup.MeasuredRTOMin, d.Backup.RTOTargetMin)))
			}
			if d.LastRestoreDrill != nil {
				it.Facts = append(it.Facts, factL("Son geri yükleme provası", "Last restore drill", fmt.Sprintf("%s önce: %s", roundDur(time.Since(d.LastRestoreDrill.At)), drillResultTR(d.LastRestoreDrill.Result)), fmt.Sprintf("%s ago: %s", roundDurEN(time.Since(d.LastRestoreDrill.At)), drillResultEN(d.LastRestoreDrill.Result))))
			}
			for _, c := range d.Checks {
				if (c.Status == "fail" || c.Status == "warn") && (c.Key == "offsite" || c.Key == "restore_drill" || c.Key == "clickhouse_backup" || c.Key == "backup_recent") {
					it.Gaps = append(it.Gaps, c.Title)
				}
			}
			it2.Answer = d.AnswerZone
			switch d.ZoneTolerance {
			case "full":
				it2.Status = "pass"
			case "partial":
				it2.Status = "warn"
			default:
				it2.Status = "fail"
				if d.DRMode == "backup" {
					it2.Status = "warn"
				}
			}
			it2.Facts = []ScoreFact{fact("Bölge sayısı", "Zones", fmt.Sprint(len(d.Topology.Zones))), fact("Çoğaltma", "Replicas", fmt.Sprint(len(d.Topology.Replicas))), factCode("Dayanıklılık", "Tolerance", d.ZoneTolerance)}
			for _, z := range d.ZoneFailures {
				it2.Facts = append(it2.Facts, factL("Bölge kaybı: "+z.ZoneName, "Zone loss: "+z.ZoneName, map[string]string{"continues": "devam eder", "degraded": "kısmen", "outage": "kesinti"}[z.Verdict], map[string]string{"continues": "continues", "degraded": "degraded", "outage": "outage"}[z.Verdict]))
			}
			if !d.Configured {
				it2.Gaps = append(it2.Gaps, L("Topoloji beyan edilmemiş: bileşenler tek bölgede varsayılıyor", "No topology declared: components are assumed to be in a single zone"))
			}
		}
		add(it)
		add(it2)
	}
	// 7. Immutability of the data.
	{
		q := L("Verilerin değiştirilmediği nasıl kanıtlanır?", "How is it proven that data has not been altered?")
		it := unknown("immutability_proof", "integrity", q, []string{"PCI DSS 10.3.4", "ISO 27001 A.8.15", "SOX ITGC", "GDPR Art.32"}, link("Değiştirilemez arşiv", "Immutable archive", "/assurance/audit?tab=archive"))
		if c := in.cold; c != nil {
			switch {
			case !c.Enabled:
				it.Status = "fail"
				it.Answer = L("Kilitli (değiştirilemez) depo devre dışı: loglar yalnız ClickHouse'ta duruyor ve değiştirilmediği kanıtlanamıyor. Veri ve Yedekleme → Saklama → Sıcak / soğuk depolama'dan açılır.",
					"The locked (immutable) store is off: logs live only in ClickHouse and cannot be proven unaltered. Enable it in Data and Backup → Retention → Hot / cold storage.")
				it.Gaps = append(it.Gaps, L("Kilitli depo devre dışı", "Locked store is off"))
			default:
				it.Status = "pass"
				if c.Verify.Violations > 0 || c.LastError != "" || !c.Store.Reachable {
					it.Status = "fail"
				} else if c.LagSeconds > 3600 || c.Verify.Pending > 1000 {
					it.Status = "warn"
				}
				storeTR, storeEN := coldStoreLabel(c)
				it.Answer = L(fmt.Sprintf("Her 10 dakikalık log bloğu %s Parquet olarak yazılır (%s kipi) ve hemen kilitlenir; olay günü kesinleşince o günün blokları tek bir günlük dosyada birleşir ve günlük dosya %d yıl kilitli kalır. Kilit süresi bitene kadar depo yöneticisi dahil kimse silemez ya da değiştiremez. ClickHouse'taki veri düzenli olarak kilitli kopyayla satır satır karşılaştırılır; fark varsa asıl ve güncel hâl yan yana gösterilir. Son %d gün ClickHouse'ta (sıcak), daha eskisi yalnız kilitli depoda durur ve oradan sorgulanır.", storeTR, orStr(c.Store.LockMode, "COMPLIANCE"), c.ColdYears, c.Hot.HotDays),
					fmt.Sprintf("Every 10-minute log block is written as Parquet to %s (%s mode) and locked at once; when the event day is final its blocks are merged into one daily file that stays locked for %d years. Nobody, including the storage administrator, can delete or change it before the lock expires. ClickHouse is compared row by row with the locked copy; any difference is shown with the original and current values side by side. The last %d days stay in ClickHouse (hot); older data lives only in the locked store and is queried from there.", storeEN, orStr(c.Store.LockMode, "COMPLIANCE"), c.ColdYears, c.Hot.HotDays))
				it.Facts = []ScoreFact{fact("Kilitli blok", "Locked blocks", fmt.Sprint(c.Blocks)), fact("Kilitli satır", "Locked rows", fmt.Sprint(c.Rows)),
					fact("Doğrulanan blok", "Verified blocks", fmt.Sprint(c.Verify.OK)), fact("Günlük dosya", "Daily files", fmt.Sprint(c.Daily.Files)),
					fact("İhlalli blok/gün", "Blocks/days with violations", fmt.Sprint(c.Verify.Violations))}
				if c.Verify.Violations > 0 {
					it.Gaps = append(it.Gaps, L(fmt.Sprintf("%d blokta ClickHouse kilitli kopyadan farklı", c.Verify.Violations), fmt.Sprintf("ClickHouse differs from the locked copy in %s", enCount(c.Verify.Violations, "block", "blocks"))))
				}
				if c.LastError != "" {
					// The raw error names internal hosts and ports; it stays on the admin-only Data Lifecycle screen.
					it.Gaps = append(it.Gaps, L("Kilitli depoya aktarım hata veriyor. Ayrıntı Veri Yaşam Döngüsü ekranındadır.", "Export to the locked store is failing. The details are on the Data Lifecycle screen."))
				}
				if !c.Store.Reachable && !c.Store.CheckedAt.IsZero() {
					it.Gaps = append(it.Gaps, L("Kilitli depoya ulaşılamıyor", "The locked store is unreachable"))
				}
				if c.LagSeconds > 3600 {
					it.Gaps = append(it.Gaps, L(fmt.Sprintf("Aktarım %s geride", roundDur(time.Duration(c.LagSeconds)*time.Second)), fmt.Sprintf("Export is %s behind", roundDurEN(time.Duration(c.LagSeconds)*time.Second))))
				}
			}
		}
		add(it)
	}
	// 8. Where are the self-audit logs?
	{
		q := L("Bu sistemde yapılan işlemlerin logları (denetim izi) nerede?", "Where are the logs of actions performed in this system (self-audit)?")
		it := unknown("self_audit", "integrity", q, []string{"PCI DSS 10.2", "ISO 27001 A.8.15", "SOX ITGC"}, link("Self-audit izi", "Self-audit trail", "/assurance/audit"))
		if s := in.audit; s != nil {
			fwd := 0
			for _, st := range in.stats {
				if st.Forward != nil && st.Enabled {
					fwd++
				}
			}
			it.Status = "pass"
			if s.Total == 0 {
				it.Status = "warn"
			}
			it.Answer = L(fmt.Sprintf("Güvence Merkezi → Denetim ve Bütünlük → Olaylar sekmesinde: her giriş/çıkış, hesap-rol değişikliği, yapılandırma, dışa aktarma, silme ve yedekleme işlemi kim/ne zaman/hangi IP ile kaydedilir (%s kayıt; son 24 saatte %s). Kayıtlar yalnız-ekleme, hash zincirli ve Ed25519 imzalıdır; %d kanal SIEM'e iletiyor.", nTR(int64(s.Total)), nTR(int64(s.Last24h)), fwd),
				fmt.Sprintf("In Assurance Center → Audit & Integrity → Events: every login/logout, account and role change, configuration change, export, deletion and backup is recorded with who/when/which IP (%s; %s in the last 24 hours). Records are append-only, hash-chained and Ed25519-signed; %s to a SIEM.", enCount(s.Total, "record", "records"), nEN(int64(s.Last24h)), enCount(fwd, "channel forwards them", "channels forward them")))
			it.Facts = []ScoreFact{factL("Toplam kayıt", "Total records", nTR(int64(s.Total)), nEN(int64(s.Total))), factL("Son 24 saat", "Last 24h", nTR(int64(s.Last24h)), nEN(int64(s.Last24h))), fact("SIEM'e ileten kanal", "Forwarding channels", fmt.Sprint(fwd))}
			if fwd == 0 {
				it.Gaps = append(it.Gaps, L("Denetim akışını dışarı ileten (syslog/SIEM) kanal yok", "No channel forwards the audit stream (syslog/SIEM)"))
				it.Status = worst(it.Status, "warn")
			}
		}
		add(it)
	}
	// 9. Separation of duties.
	{
		q := L("Hesapları yöneten kişi ile yönetici ayrı mı? Kanıtı nerede?", "Is the person who manages accounts separate from the administrator? Where is the evidence?")
		it := unknown("sod", "identity", q, []string{"ISO 27001 A.5.3", "PCI DSS 7.2 / 8.2", "SOX ITGC"}, link("Görev ayrılığı kanıtı", "Segregation-of-duties evidence", "/assurance/identity?tab=sod"))
		if in.sod != nil {
			fillSoDScore(&it, &in)
		}
		add(it)
	}
	// 10. Alarm on system problems.
	{
		q := L("Sistemde sorun olduğunda alarm üretiliyor mu?", "Are alarms raised when the system has problems?")
		it := unknown("system_alarms", "alerting", q, []string{"ISO 27001 A.8.14 / A.8.16", "PCI DSS 10.7"}, link("Alarm kuralları", "Alert rules", "/assurance/alerts?tab=rules"), link("Kaynak ve bileşen sağlığı", "Source and component health", "/sources/health"))
		if in.rules != nil {
			platform := []string{}
			for _, r := range in.rules {
				if r.Enabled && strings.HasPrefix(r.Kind, "health_") {
					platform = append(platform, r.Name)
				}
			}
			it.Status = "pass"
			if len(platform) < 5 {
				it.Status = "warn"
			}
			open := int64(0)
			if in.alertStat != nil {
				open = in.alertStat.Open
			}
			it.Answer = L(fmt.Sprintf("Evet: %d platform sağlık kuralı etkin (bileşen erişilemez, disk dolu, restore/yedek hatası, bildirim kanalı arızası, denetim kaydı yazılamıyor, bütünlük ihlali…). Kural etkin olduğu sürece alarm tekrar eder, sorun giderilince otomatik kapanır. Şu an %d açık alarm var.", len(platform), open),
				fmt.Sprintf("Yes: %d platform health rules are enabled (component unreachable, disk full, restore/backup failure, notification-channel failure, self-audit write failure, integrity violation…). Alerts repeat while the condition persists and close automatically when it clears. There are currently %d open alerts.", len(platform), open))
			it.Facts = []ScoreFact{fact("Etkin sağlık kuralı", "Enabled health rules", fmt.Sprint(len(platform))), fact("Açık alarm", "Open alerts", fmt.Sprint(open))}
		}
		add(it)
	}
	// 11. Syslog / mail ile bildirim.
	{
		q := L("Sorunlar syslog veya e-posta ile bildiriliyor mu?", "Are problems reported by syslog or e-mail?")
		it := unknown("notification_channels", "alerting", q, []string{"ISO 27001 A.5.24", "PCI DSS 10.7.2", "SOX ITGC"}, link("Bildirim kanalları", "Notification channels", "/settings?tab=notify"))
		if in.channels != nil {
			var smtp, syslog, other int
			var tested, failing []string
			for _, c := range in.channels {
				if !c.Enabled {
					continue
				}
				switch c.Type {
				case "smtp":
					smtp++
				case "syslog":
					syslog++
				default:
					other++
				}
				if c.LastTestOK != nil {
					if *c.LastTestOK {
						tested = append(tested, c.Name)
					} else {
						failing = append(failing, c.Name)
					}
				}
			}
			if in.ruleMail {
				smtp++ // rule recipients: the outgoing e-mail server in the Notification tab
			}
			var sent24, dead24 int64
			for _, st := range in.stats {
				sent24 += st.Sent24h
				dead24 += st.Dead24h
			}
			switch {
			case smtp+syslog == 0:
				it.Status = "fail"
				it.Answer = L("Hayır: etkin bir e-posta ya da syslog kanalı yok; alarmlar yalnızca arayüzde görünür.", "No: there is no enabled e-mail or syslog channel; alerts are visible only in the UI.")
			case len(failing) > 0 || dead24 > 0:
				it.Status = "warn"
				tr, en := deliveryProblemParts(dead24, failing)
				it.Answer = L(fmt.Sprintf("Kısmen: %d e-posta, %d syslog kanalı etkin ancak teslimat sorunları var (%s).", smtp, syslog, tr),
					fmt.Sprintf("Partially: %d e-mail and %d syslog %s enabled but there are delivery problems (%s).", smtp, syslog, pluralWord(smtp+syslog, "channel is", "channels are"), en))
			default:
				it.Status = "pass"
				it.Answer = L(fmt.Sprintf("Evet: %d e-posta, %d syslog (RFC 5424/CEF), %d diğer (webhook/Slack/Teams/PagerDuty) kanal etkin. Alarmlar kalıcı kuyrukla, yeniden denemeli ve hız sınırlı iletilir; son 24 saatte %d bildirim gönderildi.", smtp, syslog, other, sent24),
					fmt.Sprintf("Yes: %d e-mail, %d syslog (RFC 5424/CEF) and %d other (webhook/Slack/Teams/PagerDuty) channels are enabled. Alerts go through a durable queue with retries and rate limiting; %d notifications were sent in the last 24 hours.", smtp, syslog, other, sent24))
			}
			it.Facts = []ScoreFact{fact("E-posta", "E-mail", fmt.Sprint(smtp)), fact("Syslog", "Syslog", fmt.Sprint(syslog)), fact("Diğer", "Other", fmt.Sprint(other)), fact("Son 24 saat gönderilen", "Sent in 24h", fmt.Sprint(sent24)), fact("Teslim edilemeyen (24s)", "Undeliverable (24h)", fmt.Sprint(dead24))}
			if len(tested) == 0 && smtp+syslog > 0 {
				it.Gaps = append(it.Gaps, L("Hiçbir kanal için başarılı bağlantı sınaması kaydı yok", "No successful connection test recorded for any channel"))
				it.Status = worst(it.Status, "warn")
			}
		}
		add(it)
	}
	// 12. Admin hareketleri syslog'a gidiyor mu?
	{
		q := L("Yönetici hareketleri syslog/SIEM'e iletiliyor mu?", "Are administrator actions sent to syslog/SIEM?")
		it := unknown("admin_actions_syslog", "alerting", q, []string{"PCI DSS 10.3.3", "ISO 27001 A.8.15", "SOX ITGC"}, link("Denetim akışı iletimi", "Audit stream forwarding", "/assurance/audit?tab=events"), link("Bildirim kanalları", "Notification channels", "/settings?tab=notify"))
		if in.stats != nil {
			var names []string
			var backlog int64
			var last *time.Time
			for _, st := range in.stats {
				if st.Forward == nil || !st.Enabled {
					continue
				}
				names = append(names, fmt.Sprintf("%s (%s)", st.Name, st.Type))
				backlog += st.Forward.Backlog
				if st.Forward.LastSentAt != nil && (last == nil || st.Forward.LastSentAt.After(*last)) {
					last = st.Forward.LastSentAt
				}
			}
			if len(names) == 0 {
				it.Status = "fail"
				it.Answer = L("Hayır: yönetici ve hesap hareketlerini (denetim izi) dışarı ileten bir syslog/SIEM kanalı tanımlı değil. Bir kanalda 'denetim akışı'nı açın.", "No: no syslog/SIEM channel forwards administrator and account actions (self-audit). Enable 'audit stream' on a channel.")
			} else {
				it.Status = "pass"
				if backlog > 100 {
					it.Status = "warn"
				}
				lastTxt, lastEN := "henüz gönderim yok", "nothing sent yet"
				if last != nil {
					lastTxt, lastEN = roundDur(time.Since(*last))+" önce", roundDurEN(time.Since(*last))+" ago"
				}
				it.Answer = L(fmt.Sprintf("Evet: denetim olayları (giriş, hesap/rol değişikliği, yapılandırma, silme, dışa aktarma, yedekleme…) %s kanallarına imza/hash bilgisiyle iletiliyor; son gönderim %s, bekleyen %d.", strings.Join(names, ", "), lastTxt, backlog),
					fmt.Sprintf("Yes: self-audit events (logins, account/role changes, configuration, deletions, exports, backups…) are forwarded to %s with hash/signature data; last delivery %s, backlog %d.", strings.Join(names, ", "), lastEN, backlog))
			}
			it.Facts = []ScoreFact{fact("Akış kanalı", "Forward channels", fmt.Sprint(len(names))), fact("Bekleyen kayıt", "Backlog", fmt.Sprint(backlog))}
		}
		add(it)
	}
	// 13. Are the actions on critical tables alarmed?
	{
		q := L("Kritik tablolara yapılan hareketler alarmlanıyor mu?", "Are actions on critical tables alarmed?")
		it := unknown("critical_table_alarms", "alerting", q, []string{"PCI DSS 10.2.1.1", "GDPR Art.32/33", "KVKK Md.12", "SOX ITGC"}, link("Alarm kapsamı", "Alert coverage", "/assurance/alerts?tab=coverage"), link("Alarm kuralları", "Alert rules", "/assurance/alerts?tab=rules"))
		if c := in.coverage; c != nil {
			writes := []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE", "DDL", "DCL"}
			covered, delivering, total := 0, 0, 0
			for _, lv := range []string{"critical", "high"} {
				for _, op := range writes {
					total++
					cell := c.Matrix[lv][op]
					if cell.Covered {
						covered++
						if cell.Delivering {
							delivering++
						}
					}
				}
			}
			switch {
			case covered == total && delivering == total:
				it.Status = "pass"
			case covered > 0:
				it.Status = "warn"
			default:
				it.Status = "fail"
			}
			it.Answer = L(fmt.Sprintf("Evet: kritik/yüksek hassasiyetli tablolarda yazma işlemlerinin (INSERT, UPDATE, DELETE, TRUNCATE, DDL, GRANT/REVOKE) %d/%d kombinasyonu her zaman alarm üretir; %d tanesinin alarmı etkin bir bildirim kanalına ulaşır. Toplu okuma ve mesai dışı erişim için koşullu kurallar da var.", covered, total, delivering),
				fmt.Sprintf("Yes: %d/%d combinations of write operations (INSERT, UPDATE, DELETE, TRUNCATE, DDL, GRANT/REVOKE) on critical/high-sensitivity tables always raise an alarm; %d of them reach an enabled notification channel. Conditional rules also exist for mass reads and off-hours access.", covered, total, delivering))
			it.Facts = []ScoreFact{fact("Kapsanan işlem×seviye", "Covered operation×level", fmt.Sprintf("%d/%d", covered, total)), fact("Bildirim kanalına ulaşan", "Reaching a channel", fmt.Sprintf("%d/%d", delivering, total)), fact("Etkin kanal", "Enabled channels", fmt.Sprint(c.ChannelsOn))}
			if c.ChannelsOn == 0 {
				it.Gaps = append(it.Gaps, L("Etkin bildirim kanalı yok: alarmlar kimseye ulaşmaz", "No enabled notification channel: alerts reach nobody"))
			}
		}
		add(it)
	}
	// 14. Who has accessed customer data?
	{
		q := L("Müşteri (hassas) verisine kimler erişmiş?", "Who accessed customer (sensitive) data?")
		it := unknown("sensitive_access", "access", q, []string{"GDPR Art.30/32", "KVKK Md.12", "PCI DSS 10.2.1.1"}, link("Hassas veri erişimi", "Sensitive-data access", "/assurance/sensitive?tab=overview"))
		if s := in.sens; s != nil {
			it.Status = "pass"
			if s.Total == 0 {
				it.Status = "warn"
			}
			var top []string
			for i, u := range s.TopUsers {
				if i >= 5 {
					break
				}
				top = append(top, fmt.Sprintf("%s (%d)", u.User, u.Events))
			}
			var accessors int
			accessors = len(s.TopUsers)
			it.Answer = L(fmt.Sprintf("Son 30 günde hassas nesnelere erişen kullanıcılar kullanıcı bazında listelenir (en etkinler: %s). Her nesne için kimin hangi işlemi (SELECT/INSERT/UPDATE/DELETE…) ne zaman yaptığı erişim matrisinde görülür.", strings.Join(top, ", ")),
				fmt.Sprintf("Users who accessed sensitive objects in the last 30 days are listed per user (most active: %s). For every object the access matrix shows who did which operation (SELECT/INSERT/UPDATE/DELETE…) and when.", strings.Join(top, ", ")))
			it.Facts = []ScoreFact{fact("Hassas nesne (katalog)", "Sensitive objects (catalog)", fmt.Sprint(s.Total)), fact("Erişen kullanıcı (ilk 25)", "Accessing users (top 25)", fmt.Sprint(accessors))}
		}
		add(it)
	}
	// 15. Actions on which tables are monitored?
	{
		q := L("Hangi tablolara yapılan hareketler izleniyor?", "Which tables are monitored?")
		it := unknown("monitored_tables", "access", q, []string{"PCI DSS 10.2.1.1", "ISO 27001 A.8.15"}, link("Hassas veri kataloğu", "Sensitive-data catalog", "/assurance/sensitive?tab=catalog"))
		if s := in.sens; s != nil {
			it.Status = "pass"
			if s.Total == 0 {
				it.Status = "warn"
			}
			it.Answer = L(fmt.Sprintf("İzlenen tüm veritabanı nesneleri hassasiyet kataloğunda sınıflandırılır: %d hassas nesne (%s). Son 30 günde %d tanesinde hareket görüldü, %d tanesi sessiz. Her nesnenin seviyesi, etiketleri ve gerekçesi katalogda görünür.", s.Total, levelSummary(s.ByLevel, false), s.Monitored30d, s.Silent30d),
				fmt.Sprintf("All monitored database objects are classified in the sensitivity catalog: %d sensitive objects (%s). %d showed activity in the last 30 days, %d were silent. Each object's level, labels and rationale are visible in the catalog.", s.Total, levelSummary(s.ByLevel, true), s.Monitored30d, s.Silent30d))
			it.Facts = []ScoreFact{fact("Hassas nesne", "Sensitive objects", fmt.Sprint(s.Total)), fact("Hareket gören (30g)", "Active (30d)", fmt.Sprint(s.Monitored30d)), fact("Sessiz (30g)", "Silent (30d)", fmt.Sprint(s.Silent30d)), fact("Manuel etiket", "Manual labels", fmt.Sprint(s.Manual))}
		}
		add(it)
	}
	// 16. On what basis was the sensitivity found?
	{
		q := L("Tabloların hassaslığı neye göre belirlendi?", "How was table sensitivity determined?")
		it := unknown("sensitivity_basis", "access", q, []string{"GDPR Art.30", "KVKK Md.12", "PCI DSS 3.2"}, link("Sınıflandırma kuralları", "Classification rules", "/assurance/sensitive?tab=rules"))
		if s := in.sens; s != nil {
			it.Status = "pass"
			it.Answer = L("Sınıflandırma açıklanabilir ve kural tabanlıdır: nesne/sütun adları PCI (kart), PII/KVKK (kişisel veri), PHI (sağlık), FIN (finans) ve CRED (kimlik bilgisi) sözlükleriyle eşleştirilir; her sonuç eşleşen kural, eşleşen sözcük, ağırlık ve ilgili düzenlemeyle saklanır. Sistem/sözlük nesneleri dışarıda bırakılır; yönetici kural ekleyebilir ya da bir nesneyi elle etiketleyebilir (manuel etiket otomatik sonucu geçersiz kılar ve denetimde görünür).",
				"Classification is explainable and rule-based: object/column names are matched against PCI (card), PII/KVKK (personal data), PHI (health), FIN (finance) and CRED (credentials) dictionaries; each result stores the matching rule, the matched word, its weight and the related regulation. System/dictionary objects are excluded; administrators can add rules or label an object manually (a manual label overrides the automatic result and is audited).")
			var labels []string
			for k, v := range s.ByLabel {
				labels = append(labels, fmt.Sprintf("%s: %d", k, v))
			}
			sort.Strings(labels)
			it.Facts = []ScoreFact{fact("Etiket dağılımı", "Label distribution", strings.Join(labels, ", ")), fact("Manuel etiket", "Manual labels", fmt.Sprint(s.Manual))}
			addScanBasis(&it, in.scan)
			addLogBasis(&it, in.logmine)
		}
		add(it)
	}
	// 17. The alarm for INSERT / DELETE on a sensitive table.
	{
		q := L("Hassas tabloya INSERT ya da DELETE yapılırsa alarm üretiliyor mu?", "Is an alarm raised on INSERT or DELETE to sensitive tables?")
		it := unknown("insert_delete_alarms", "alerting", q, []string{"PCI DSS 10.2.1.1", "GDPR Art.32", "SOX ITGC"}, link("Alarm kapsamı", "Alert coverage", "/assurance/alerts?tab=coverage"), link("Kural simülasyonu", "Rule simulation", "/assurance/alerts?tab=rules"))
		if c := in.coverage; c != nil {
			ins, del := c.Matrix["high"]["INSERT"], c.Matrix["high"]["DELETE"]
			tr := func(cell CoverageCell) string {
				switch {
				case cell.Covered && cell.Delivering:
					return "alarm + bildirim"
				case cell.Covered:
					return "alarm (bildirim kanalı yok)"
				case cell.Conditional:
					return "yalnız koşullu"
				}
				return "yok"
			}
			en := func(cell CoverageCell) string {
				switch {
				case cell.Covered && cell.Delivering:
					return "alarm + notification"
				case cell.Covered:
					return "alarm (no channel)"
				case cell.Conditional:
					return "conditional only"
				}
				return "none"
			}
			switch {
			case ins.Covered && del.Covered && ins.Delivering && del.Delivering:
				it.Status = "pass"
			case ins.Covered || del.Covered:
				it.Status = "warn"
			default:
				it.Status = "fail"
			}
			it.Answer = L(fmt.Sprintf("INSERT: %s (%d alarm / 30 gün) — DELETE/TRUNCATE: %s (%d alarm / 30 gün). Kurallar canlı simülasyon ve geçmiş veri üzerinde geriye dönük sınama (backtest) ile kanıtlanabilir; sentetik bir olayla gerçek e-posta/syslog teslimatı denenebilir.", tr(ins), ins.Alerts30d, tr(del), del.Alerts30d),
				fmt.Sprintf("INSERT: %s (%d alarms / 30 days) — DELETE/TRUNCATE: %s (%d alarms / 30 days). The rules can be proven by live simulation and a backtest over historical data; a synthetic event can exercise real e-mail/syslog delivery.", en(ins), ins.Alerts30d, en(del), del.Alerts30d))
			it.Facts = []ScoreFact{factL("INSERT", "INSERT", tr(ins), en(ins)), factL("DELETE/TRUNCATE", "DELETE/TRUNCATE", tr(del), en(del)), factL("UPDATE", "UPDATE", tr(c.Matrix["high"]["UPDATE"]), en(c.Matrix["high"]["UPDATE"])), factL("DDL", "DDL", tr(c.Matrix["high"]["DDL"]), en(c.Matrix["high"]["DDL"]))}
		}
		add(it)
	}
	// 18. Audit disable commands.
	{
		q := L("Veritabanında (ör. MongoDB) audit/log kapatılırsa alarm üretiliyor mu?", "If auditing/logging is turned off on a database (e.g. MongoDB), is an alarm raised?")
		it := unknown("audit_disabled_detection", "alerting", q, []string{"PCI DSS 10.2.1.6", "ISO 27001 A.8.15", "SOX ITGC"}, link("Alarm kuralları", "Alert rules", "/assurance/alerts?tab=rules"), link("Kural simülasyonu", "Rule simulation", "/assurance/alerts?tab=rules"))
		if in.rules != nil {
			var offRule *AlertRule
			for i := range in.rules {
				if in.rules[i].ID == "audit-disabled" {
					offRule = &in.rules[i]
				}
			}
			on := offRule != nil && offRule.Enabled
			engines := "Oracle, SQL Server, PostgreSQL, MySQL, MongoDB, Couchbase"
			if on {
				it.Status = "pass"
				it.Answer = L(fmt.Sprintf("Evet: denetimi kapatan ya da azaltan komutlar (%s için audit/pgaudit/setParameter/NOAUDIT/audit_log_policy… kalıpları) görüldüğünde '%s' önemde alarm üretilir. Kural, her motor için sentetik komutlarla sınanıp gerçek e-posta/syslog teslimatıyla denenebilir.", engines, severityName(offRule.Severity, false)),
					fmt.Sprintf("Yes: when commands that disable or reduce auditing are seen (audit/pgaudit/setParameter/NOAUDIT/audit_log_policy… patterns for %s) an alarm with severity '%s' is raised. The rule can be exercised with synthetic commands per engine and real e-mail/syslog delivery.", engines, severityName(offRule.Severity, true)))
			} else {
				it.Status = "fail"
				it.Answer = L("Hayır: 'Denetim / günlükleme kapatma girişimi' kuralı devre dışı ya da yok.", "No: the 'audit / logging disable attempt' rule is disabled or missing.")
			}
			it.Facts = []ScoreFact{factYN("Kural etkin", "Rule enabled", on), fact("Kapsanan motor", "Covered engines", engines)}
		}
		add(it)
	}
	// 19. Latest audit / source silence.
	{
		q := L("Bir sunucudan gelen son audit (log) zamanı izleniyor mu? Log akışı kesilirse alarm üretiliyor mu?", "Is the last audit (log) received from each server tracked? Is an alarm raised if the log flow stops?")
		it := unknown("last_audit_received", "alerting", q, []string{"PCI DSS 10.2.1.6", "ISO 27001 A.8.15/A.8.16", "SOX ITGC"}, link("Kaynak sağlığı", "Source health", "/sources/health"))
		if in.rules != nil {
			var silentRule *AlertRule
			for i := range in.rules {
				if in.rules[i].ID == "source-silence" {
					silentRule = &in.rules[i]
				}
			}
			on := silentRule != nil && silentRule.Enabled
			silent, suspect, active := 0, 0, 0
			var stale []string
			if ah := in.assets; ah != nil {
				for _, as := range ah.Assets {
					if as.Status == "ok" || as.Status == "silent" || as.Status == "sparse_ok" {
						active++
					}
					if as.AuditOffSuspect {
						suspect++
					}
					if as.Status == "silent" {
						silent++
						if len(stale) < 3 {
							stale = append(stale, as.Asset)
						}
					}
				}
			}
			switch {
			case on && silent == 0:
				it.Status = "pass"
			case on:
				it.Status = "warn"
			default:
				it.Status = "fail"
			}
			it.Answer = L(fmt.Sprintf("Evet: her veritabanı sunucusu için son gelen log zamanı izlenir ve 'ölü adam anahtarı' ile sunucunun KENDİ geçmiş ritmine göre beklenen akış kesilirse alarm üretilir (denetim doğrudan kaynakta kapatılmış ya da toplayıcı kopmuş olsa da yakalanır). %d izlenen kaynaktan %d tanesi şu an sessiz.", active, silent),
				fmt.Sprintf("Yes: the time of the last log received from every database server is tracked and a dead-man's switch raises an alarm when the expected flow stops relative to the server's OWN history (it also catches auditing switched off at the source or a broken collector). %d of %d monitored sources are silent right now.", silent, active))
			it.Facts = []ScoreFact{factYN("Kaynak sessizliği kuralı", "Source-silence rule", on), fact("İzlenen kaynak", "Monitored sources", fmt.Sprint(active)), fact("Şu an sessiz", "Silent now", fmt.Sprint(silent)), fact("Denetimi devre dışı olabilir", "Audit may be off", fmt.Sprint(suspect))}
			if silent > 0 {
				it.Gaps = append(it.Gaps, L(fmt.Sprintf("Sessiz kaynaklar: %s", strings.Join(stale, ", ")), fmt.Sprintf("Silent sources: %s", strings.Join(stale, ", "))))
			}
		}
		add(it)
	}

	// 20. Who can write events to the log ingest endpoints? (the source IP allow-list)
	{
		q := L("Log alım uçlarına (syslog, SNMP trap) kim olay yazabilir? Sahte olay yazılması engelleniyor mu?", "Who can write events to the log intake endpoints (syslog, SNMP trap)? Is writing forged events prevented?")
		it := unknown("ingest_source_allowlist", "integrity", q, []string{"PCI DSS 10.3.2", "ISO 27001 A.8.15/A.8.20", "SOX ITGC"}, link("Erişim izni (Syslog/SNMP)", "Access allowlist (Syslog/SNMP)", "/sources/access"), link("Kaynak sağlığı", "Source health", "/sources/health"))
		add(ingestAllowlistScoreItem(in.ingest, it))
	}

	// Licence scope exceeded: a critical item only while the excess lasts (ingest continues; the warning stays until a new licence is loaded).
	if in.license != nil {
		add(licenseCoverageItem(in.license))
	}

	// An infrastructure service behind the release: an item only while it lasts (the same notice as the banner of every administrator page).
	if in.infra != nil {
		add(infraBehindItem(*in.infra))
	}

	// Summary.
	groupIdx := map[string]*GroupScore{}
	for _, g := range scoreGroups {
		sc.Groups = append(sc.Groups, GroupScore{ID: g.id, Title: g.title})
	}
	for i := range sc.Groups {
		groupIdx[sc.Groups[i].ID] = &sc.Groups[i]
	}
	var points, counted float64
	for _, it := range sc.Items {
		g := groupIdx[it.Group]
		switch it.Status {
		case "pass":
			sc.Pass++
			points++
			counted++
			if g != nil {
				g.Pass++
			}
		case "warn":
			sc.Warn++
			points += 0.5
			counted++
			if g != nil {
				g.Warn++
			}
		case "fail":
			sc.Fail++
			counted++
			if g != nil {
				g.Fail++
			}
		default:
			sc.Info++
			if g != nil {
				g.Info++
			}
		}
	}
	if counted > 0 {
		sc.Score = int(points / counted * 100)
	}
	if len(errs) == 0 {
		sc.Errors = nil
	}
	_ = auth.RoleAdmin
	return sc
}

// coldStoreLabel names the locked store for user-facing answers without its endpoint (host:port stays in the admin-only settings API):
// the built-in store on this server, or the configured external store with its bucket.
func coldStoreLabel(c *ColdTierStatus) (tr, en string) {
	if c.Mode == "external" {
		if b := strings.TrimSpace(c.Store.Bucket); b != "" {
			return fmt.Sprintf("yapılandırılan harici depodaki kilitli %s bucket'ına", b), fmt.Sprintf("the locked bucket %s on the configured external store", b)
		}
		return "yapılandırılan harici depodaki kilitli bucket'a", "a locked bucket on the configured external store"
	}
	return "bu sunucudaki yerleşik kilitli depoya", "the built-in locked store on this server"
}

func ageTR(v BackupKindView) string {
	if v.LastSuccess == nil {
		return "yok"
	}
	return roundDur(time.Duration(v.AgeMinutes)*time.Minute) + " önce"
}

func ageEN(v BackupKindView) string {
	if v.LastSuccess == nil {
		return "none"
	}
	return roundDurEN(time.Duration(v.AgeMinutes)*time.Minute) + " ago"
}

// addScanBasis adds the active scan to the sensitivity basis: whether the servers found from the logs were really scanned is visible on the scorecard.
// When servers with no scan account entered or whose scan failed are left open (only name/log-based classification) the item drops to "warning".
func addScanBasis(it *ScoreItem, ss *ScanSummary) {
	if ss == nil {
		return
	}
	t := ss.Targets
	active := t.Total - t.Ignored - t.Unsupported - t.Paused - t.Stale
	if ss.DefaultKey && ss.CredentialsStored > 0 {
		it.Gaps = append(it.Gaps, L("Tarama hesabı parolaları varsayılan (kaynak kodunda bilinen) anahtarla şifreleniyor: üretimde GUARDIUM_SECRET_KEY tanımlayın",
			"Scan-account passwords are encrypted with the built-in default key (known from the source code): set GUARDIUM_SECRET_KEY in production"))
		it.Links = append(it.Links, link("Hassas veri taraması", "Sensitive-data scan", "/assurance/sensitive?tab=discovery"))
		if it.Status == "pass" {
			it.Status = "warn"
		}
	}
	if active <= 0 {
		return
	}
	scanned := t.OK + t.Scanning
	gap := t.NeedsCredentials + t.Failed
	it.Answer.TR += fmt.Sprintf(" Ek olarak aktif tarama vardır: loglardan bulunan %d sunucunun %d tanesine salt okunur bağlanılır; tablo/sütun adları ve örneklenen değerler regex, liste ve algoritma (Luhn, T.C. kimlik no, IBAN…) kurallarıyla değerlendirilir ve bulgular kataloğu sürekli günceller (ham değer saklanmaz). Şu ana kadar %d veritabanında %d hassas sütun bulundu.", active, scanned, ss.Databases, ss.Findings)
	it.Answer.EN += fmt.Sprintf(" In addition, active scanning is in place. Servers discovered from the logs that are scanned over a read-only connection: %d of %d. Table/column names and sampled values are evaluated with regex, list and algorithmic (Luhn, national ID, IBAN…) rules, and the findings keep the catalog current (raw values are never stored). Sensitive columns found so far: %d (databases scanned: %d).", scanned, active, ss.Findings, ss.Databases)
	it.Facts = append(it.Facts, fact("Taranan sunucu", "Scanned servers", fmt.Sprintf("%d / %d", scanned, active)), fact("Taranan veritabanı", "Scanned databases", fmt.Sprint(ss.Databases)),
		fact("Hassas sütun (tarama)", "Sensitive columns (scan)", fmt.Sprint(ss.Findings)))
	if ss.LastScanAt != nil {
		it.Facts = append(it.Facts, factAt("Son tarama", "Last scan", *ss.LastScanAt))
	}
	it.Links = append(it.Links, link("Hassas veri taraması", "Sensitive-data scan", "/assurance/sensitive?tab=discovery"))
	if t.Stale > 0 {
		it.Facts = append(it.Facts, fact(fmt.Sprintf("Son %d günde log göndermeyen (taranmadı)", scanStaleDays), fmt.Sprintf("No logs in %d days (not scanned)", scanStaleDays), fmt.Sprint(t.Stale)))
	}
	if t.NeedsCredentials > 0 {
		it.Gaps = append(it.Gaps, L(fmt.Sprintf("%d sunucu için tarama hesabı girilmemiş%s: bu sunucularda hassasiyet yalnızca log ve nesne adlarına dayanıyor", t.NeedsCredentials, hostList(t.NeedsCredentials, t.NeedsCredentialsHosts)),
			fmt.Sprintf("No scan account has been entered for %s%s: for these, sensitivity relies on log and object names only", enCount(t.NeedsCredentials, "server", "servers"), hostList(t.NeedsCredentials, t.NeedsCredentialsHosts))))
	}
	if t.Failed > 0 {
		it.Gaps = append(it.Gaps, L(fmt.Sprintf("%d sunucunun taraması başarısız%s (hesap reddedildi, sunucuya ulaşılamıyor…)", t.Failed, hostList(t.Failed, t.FailedHosts)),
			fmt.Sprintf("The scan is failing on %s%s (account rejected, server unreachable…)", enCount(t.Failed, "server", "servers"), hostList(t.Failed, t.FailedHosts))))
	}
	if gap > 0 && it.Status == "pass" {
		it.Status = "warn"
	}
}

// addLogBasis adds discovery from the logs to the sensitivity basis: sensitive objects found from the SQL texts in the audit logs, without connecting to the server, are visible on the scorecard.
// If the last analysis failed the item drops to "warning" (it means the catalogue cannot update the log evidence).
func addLogBasis(it *ScoreItem, lm *LogMineSummary) {
	if lm == nil || lm.LastRun == nil {
		return
	}
	it.Answer.TR += fmt.Sprintf(" Ayrıca loglardan keşif yapılır: denetim günlüklerindeki SQL metinlerinden (tablo/sütun adları ve sütuna bağlanan sabit değerler) hassas veri aranır; sunucuya bağlanmak ya da hesap girmek gerekmez ve ham SQL/değerler saklanmaz. Şu ana kadar %d nesnede %d hassas sütun kanıtı bulundu; %d nesne yalnızca loglardan keşfedilerek kataloğa girdi.", lm.Objects, lm.Columns, lm.LogOnly)
	it.Answer.EN += fmt.Sprintf(" Sensitive data is also discovered from the logs: the SQL text in the audit logs (table/column names and constants bound to columns) is analysed without connecting to any server or entering any account, and raw SQL/values are never stored. So far %d columns across %d objects carry such evidence; %d objects entered the catalog solely through log discovery.", lm.Columns, lm.Objects, lm.LogOnly)
	it.Facts = append(it.Facts, fact("Log keşfi: nesne", "Log discovery: objects", fmt.Sprint(lm.Objects)), fact("Yalnızca loglardan bulunan", "Found only via logs", fmt.Sprint(lm.LogOnly)))
	if lm.LastRun.FinishedAt != nil {
		it.Facts = append(it.Facts, factAt("Son log analizi", "Last log analysis", *lm.LastRun.FinishedAt))
	}
	it.Links = append(it.Links, link("Loglardan keşif", "Log discovery", "/assurance/sensitive?tab=discovery&sec=log"))
	if lm.LastRun.Status == "failed" {
		it.Gaps = append(it.Gaps, L("Son log analizi başarısız oldu: log kaynaklı hassasiyet kanıtı güncellenemiyor", "The last log analysis failed: log-derived sensitivity evidence cannot be refreshed"))
		if it.Status == "pass" {
			it.Status = "warn"
		}
	}
}

// levelSeverityNames is the name of the sensitivity level code in the answer text (TR, EN); the raw code ("critical: 10") is not shown to the user.
var levelSeverityNames = map[string][2]string{
	"critical": {"kritik", "critical"},
	"high":     {"yüksek", "high"},
	"medium":   {"orta", "medium"},
	"low":      {"düşük", "low"},
}

// severityName is the name of the severity code in the answer text; an unknown code stays as it is.
func severityName(code string, en bool) string {
	if n, ok := levelSeverityNames[strings.ToLower(code)]; ok {
		if en {
			return n[1]
		}
		return n[0]
	}
	return code
}

// levelSummary writes the level distribution in the selected language: "kritik: 10, yüksek: 62" / "critical: 10, high: 62".
func levelSummary(m map[string]int64, en bool) string {
	var parts []string
	for _, lv := range []string{"critical", "high", "medium", "low"} {
		if m[lv] > 0 {
			name := levelSeverityNames[lv][0]
			if en {
				name = levelSeverityNames[lv][1]
			}
			parts = append(parts, fmt.Sprintf("%s: %d", name, m[lv]))
		}
	}
	return strings.Join(parts, ", ")
}

// hostList is the server list added to the warning: " (a, b, +3)"; "" if the list is empty.
func hostList(total int, hosts []string) string {
	if len(hosts) == 0 {
		return ""
	}
	out := strings.Join(hosts, ", ")
	if total > len(hosts) {
		out += fmt.Sprintf(", +%d", total-len(hosts))
	}
	return " (" + out + ")"
}

// deliveryProblemParts is the inside of the "delivery problems" parentheses: only the problem that actually exists is written. Previously an empty list like
// "failed tests: )" came out when there was no failed channel (2.0.107).
func deliveryProblemParts(dead24 int64, failing []string) (tr, en string) {
	var t, e []string
	if dead24 > 0 {
		t = append(t, fmt.Sprintf("son 24 saatte %d ölü mektup", dead24))
		e = append(e, fmt.Sprintf("%d dead letters in the last 24 hours", dead24))
	}
	if len(failing) > 0 {
		t = append(t, "sınama başarısız: "+strings.Join(failing, ", "))
		e = append(e, "failed tests: "+strings.Join(failing, ", "))
	}
	return strings.Join(t, "; "), strings.Join(e, "; ")
}
