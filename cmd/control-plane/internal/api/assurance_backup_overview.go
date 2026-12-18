// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
)

// BackupKindView is the summary of a backup kind (PostgreSQL / ClickHouse).
type BackupKindView struct {
	Last        *BackupRun `json:"last"`
	LastSuccess *BackupRun `json:"last_success"`
	AgeMinutes  int64      `json:"age_minutes"`
	RPOOK       bool       `json:"rpo_ok"`
	Verified    bool       `json:"verified"`
	Offsite     bool       `json:"offsite"`
}

// BackupConfigView is the configuration without secrets.
type BackupConfigView struct {
	BackupConfig
	SecretKeySet      bool `json:"s3_secret_key_set"`
	SFTPPasswordSet   bool `json:"sftp_password_set"`
	SFTPPrivateKeySet bool `json:"sftp_private_key_set"`
}

// BackupOverview, yedekleme panelidir.
type BackupOverview struct {
	GeneratedAt time.Time        `json:"generated_at"`
	Configured  bool             `json:"configured"`
	Config      BackupConfigView `json:"config"`
	Status      string           `json:"status"` // healthy | attention | failing
	Schedule    Loc              `json:"schedule"`
	NextDue     *time.Time       `json:"next_due"`
	Postgres    BackupKindView   `json:"postgres"`
	ClickHouse  BackupKindView   `json:"clickhouse"`
	Runs        []BackupRun      `json:"runs"`
	Success30d  int              `json:"success_30d"`
	Failed30d   int              `json:"failed_30d"`
	LocalFiles  int              `json:"local_files"`
	LocalBytes  int64            `json:"local_bytes"`
	Encryption  map[string]any   `json:"encryption"`
	Drills      []Drill          `json:"drills"`
	Checks      []AssuranceCheck `json:"checks"`
	// ColdTier: the continuous, locked copy of the activity logs (immutable archive); a protection layer separate from the nightly backups.
	ColdTier *BackupColdView `json:"cold_tier,omitempty"`
	// Passphrase: the state of the backup password (the password does not come back).
	Passphrase BackupKeyStatus `json:"passphrase"`
	// OffsiteLogs: when the backup location is SFTP, the encrypted daily copies of the activity logs.
	OffsiteLogs *OffsiteLogsState `json:"offsite_logs,omitempty"`
}

// BackupColdView is the locked store summary shown on the backup screen (detail: Audit and Integrity > Immutable Archive).
type BackupColdView struct {
	Enabled         bool      `json:"enabled"`
	Mode            string    `json:"mode"` // local | external
	Endpoint        string    `json:"endpoint"`
	Bucket          string    `json:"bucket"`
	ColdYears       int       `json:"cold_years"`
	BlockLockDays   int       `json:"block_lock_days"`
	HotDays         int       `json:"hot_days"`
	Reachable       bool      `json:"reachable"`
	ExportedThrough time.Time `json:"exported_through"`
	LagSeconds      int64     `json:"lag_seconds"`
	LastError       string    `json:"last_error,omitempty"`
	DailyFiles      int64     `json:"daily_files"`
	MergedThrough   string    `json:"merged_through"`
	Violations      int64     `json:"violations"`
	Tampered        int64     `json:"tampered"`
	// VersionGate: the reason if the cold tier round is skipped because of the version gate (old node / mixed version; fourth review H2); empty otherwise.
	VersionGate *ColdVersionGate `json:"version_gate,omitempty"`
}

func scheduleText(c BackupConfig) Loc {
	tz := c.effectiveTimezone()
	if c.ScheduleMode == "interval" {
		return L(fmt.Sprintf("Her %d saatte bir", c.IntervalHours), fmt.Sprintf("Every %d hours", c.IntervalHours))
	}
	return L(fmt.Sprintf("Her gün %s (%s)", c.DailyAt, tz), fmt.Sprintf("Daily at %s (%s)", c.DailyAt, tz))
}

func (s *BackupService) kindView(runs []BackupRun, kind string, cfg BackupConfig) BackupKindView {
	v := BackupKindView{}
	for i := range runs {
		r := runs[i]
		if r.Kind != kind {
			continue
		}
		if v.Last == nil {
			v.Last = &runs[i]
		}
		if r.Status == "success" && v.LastSuccess == nil {
			v.LastSuccess = &runs[i]
			v.AgeMinutes = int64(s.now().Sub(r.StartedAt).Minutes())
			v.RPOOK = v.AgeMinutes <= int64(cfg.RPOHours*60)
			v.Verified = r.VerifyOK != nil && *r.VerifyOK
			for _, d := range r.Destinations {
				if (d["type"] == "s3" || d["type"] == BackupMethodMinIO || d["type"] == BackupMethodSFTP) && d["ok"] == true {
					v.Offsite = true
				}
			}
		}
	}
	return v
}

// Overview produces the backup panel.
func (s *BackupService) Overview(ctx context.Context) (BackupOverview, error) {
	cfg := s.Config(ctx)
	o := BackupOverview{GeneratedAt: time.Now().UTC(), Configured: s.Configured(ctx), Checks: []AssuranceCheck{}, Drills: []Drill{}}
	o.Config = BackupConfigView{BackupConfig: cfg, SecretKeySet: cfg.S3.SecretKeyEnc != "", SFTPPasswordSet: cfg.SFTP.PasswordEnc != "", SFTPPrivateKeySet: cfg.SFTP.PrivateKeyEnc != ""}
	o.Config.S3.SecretKey, o.Config.S3.SecretKeyEnc = "", ""
	o.Config.SFTP.Password, o.Config.SFTP.PasswordEnc, o.Config.SFTP.PrivateKey, o.Config.SFTP.PrivateKeyEnc = "", "", "", ""
	keySt, _ := s.KeyStatus(ctx)
	o.Passphrase = keySt
	o.Schedule = scheduleText(cfg)
	runs, err := s.Runs(ctx, "", 200)
	if err != nil {
		return o, err
	}
	if len(runs) > 25 {
		o.Runs = runs[:25]
	} else {
		o.Runs = runs
	}
	markLocal(cfg, o.Runs)
	o.Postgres, o.ClickHouse = s.kindView(runs, "postgres", cfg), s.kindView(runs, "clickhouse", cfg)
	cutoff := s.now().AddDate(0, 0, -30)
	for _, r := range runs {
		if r.StartedAt.After(cutoff) {
			switch r.Status {
			case "success":
				o.Success30d++
			case "failed":
				o.Failed30d++
			}
		}
	}
	if cfg.Enabled {
		var last time.Time
		_ = s.db().QueryRowContext(ctx, `SELECT coalesce(max(started_at), 'epoch'::timestamptz) FROM backup_runs WHERE kind = 'postgres' AND trigger = 'schedule'`).Scan(&last)
		if last.Unix() <= 0 {
			last = time.Time{}
		}
		if d := NextDue(cfg, last, s.now()); !d.IsZero() {
			d = d.UTC()
			o.NextDue = &d
		}
	}
	if entries, err := os.ReadDir(cfg.LocalDir); err == nil {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".qsb") {
				if info, err := e.Info(); err == nil {
					o.LocalFiles++
					o.LocalBytes += info.Size()
				}
			}
		}
	}
	keySource, defaultSecret := "derived", false
	if os.Getenv("BACKUP_ENCRYPTION_KEY") != "" {
		keySource = "BACKUP_ENCRYPTION_KEY"
	} else if os.Getenv("GUARDIUM_SECRET_KEY") == "" {
		keySource, defaultSecret = "built-in development secret", true
	} else {
		keySource = "GUARDIUM_SECRET_KEY"
	}
	o.Encryption = map[string]any{"algorithm": "AES-256-GCM (1 MiB parçalar, kesilmeye karşı final bayrağı)", "key_source": keySource, "default_secret_in_use": defaultSecret, "compression": "gzip", "format": "QSB1"}
	if s.a.DR != nil {
		o.Drills, _ = s.a.DR.Drills(ctx, 10)
	}

	add := func(c AssuranceCheck) { o.Checks = append(o.Checks, c) }
	// 1. Politika.
	if cfg.Enabled {
		add(AssuranceCheck{Key: "policy", Status: "pass", Title: L("Otomatik yedekleme etkin", "Automatic backups enabled"),
			Detail: L(fmt.Sprintf("%s; son %d yedek / %d gün saklanır.", o.Schedule.TR, cfg.RetentionCount, cfg.RetentionDays), fmt.Sprintf("%s; last %d backups / %d days kept.", o.Schedule.EN, cfg.RetentionCount, cfg.RetentionDays))})
	} else {
		add(AssuranceCheck{Key: "policy", Status: "fail", Title: L("Otomatik yedekleme devre dışı", "Automatic backups are disabled"), Detail: L("Otomatik yedekleme devre dışı.", "Automatic backups are disabled.")})
	}
	// 2. RPO.
	pg := o.Postgres
	switch {
	case pg.LastSuccess == nil:
		add(AssuranceCheck{Key: "rpo", Status: "fail", Title: L("Başarılı yedek yok", "No successful backup"), Detail: L("Henüz başarılı PostgreSQL yedeği yok.", "There is no successful PostgreSQL backup yet.")})
	case pg.RPOOK:
		add(AssuranceCheck{Key: "rpo", Status: "pass", Title: L("Son başarılı yedek RPO hedefi içinde", "Last successful backup within RPO target"),
			Detail: L(fmt.Sprintf("Son başarılı yedek %s önce (hedef: %d saat).", roundDur(time.Duration(pg.AgeMinutes)*time.Minute), cfg.RPOHours), fmt.Sprintf("Last successful backup %s ago (target: %d hours).", roundDurEN(time.Duration(pg.AgeMinutes)*time.Minute), cfg.RPOHours))})
	default:
		add(AssuranceCheck{Key: "rpo", Status: "fail", Title: L("Son başarılı yedek RPO hedefini aştı", "Last successful backup exceeds the RPO target"),
			Detail: L(fmt.Sprintf("Son başarılı yedek %s önce: RPO hedefi (%d saat) aşıldı.", roundDur(time.Duration(pg.AgeMinutes)*time.Minute), cfg.RPOHours), fmt.Sprintf("Last successful backup %s ago: RPO target (%d hours) exceeded.", roundDurEN(time.Duration(pg.AgeMinutes)*time.Minute), cfg.RPOHours))})
	}
	// 3. Was the last run successful? (separate for each kind; an old error is closed by the next successful run)
	if ch := o.ClickHouse; cfg.ClickHouse.Enabled && ch.Last != nil && ch.Last.Status == "failed" {
		add(AssuranceCheck{Key: "last_run_ch", Status: "fail", Evidence: ch.Last.Error, Title: L("Son ClickHouse yedek koşusu başarısız", "The last ClickHouse backup run failed"), Detail: L("Son ClickHouse yedek koşusu başarısız: "+trunc(ch.Last.Error, 300), "The last ClickHouse backup run failed: "+trunc(firstNonEmpty(ch.Last.ErrorEN, ch.Last.Error), 300))})
	}
	if pg.Last != nil && pg.Last.Status == "failed" {
		add(AssuranceCheck{Key: "last_run", Status: "fail", Evidence: pg.Last.Error, Title: L("Son yedek koşusu başarısız", "The last backup run failed"), Detail: L("Son yedek koşusu başarısız: "+trunc(pg.Last.Error, 300), "The last backup run failed: "+trunc(firstNonEmpty(pg.Last.ErrorEN, pg.Last.Error), 300))})
	} else if pg.Last != nil {
		add(AssuranceCheck{Key: "last_run", Status: "pass", Title: L("Son yedek koşusu başarılı", "Last backup run succeeded"), Detail: L(fmt.Sprintf("Son 30 günde %d başarılı, %d başarısız koşu.", o.Success30d, o.Failed30d), fmt.Sprintf("%d successful and %d failed runs in the last 30 days.", o.Success30d, o.Failed30d))})
	}
	// 4. Verification.
	switch {
	case pg.LastSuccess == nil:
	case pg.Verified:
		det := L("Son yedek şifre çözülerek okundu; tablo SHA-256 ve satır sayıları doğru.", "The last backup was decrypted and read; table SHA-256 and row counts match.")
		if ac, ok := pg.LastSuccess.VerifySummary["audit_chain"].(map[string]any); ok && ac["ok"] == true {
			rowsTR, rowsEN := fmt.Sprint(ac["rows"]), fmt.Sprint(ac["rows"])
			if n, ok := mcpNum(ac["rows"]); ok {
				rowsTR, rowsEN = nTR(n), nEN(n)
			}
			det = L(fmt.Sprintf("Son yedek çözülüp okundu; tablo SHA-256/satır sayıları doğru ve yedeğin içindeki denetim kaydı zinciri (%s kayıt) imzalarıyla sağlam.", rowsTR), fmt.Sprintf("The last backup was decrypted and read; table SHA-256/row counts match and the self-audit chain inside it (%s records) verifies with its signatures.", rowsEN))
		}
		add(AssuranceCheck{Key: "verified", Status: "pass", Title: L("Yedekler alındıktan hemen sonra doğrulanıyor", "Backups are verified right after creation"), Detail: det})
	default:
		add(AssuranceCheck{Key: "verified", Status: "fail", Title: L("Son yedek doğrulanmadı", "The last backup is not verified"), Detail: L("Son başarılı yedeğin doğrulaması yok ya da başarısız.", "The last successful backup has no (or a failed) verification.")})
	}
	// 5. Backup location (locked store or SFTP; an additional S3 copy in old installations).
	offTitle := L("Ayar yedeği ayrı bir yere yazılıyor", "The configuration backup is written to a separate location")
	switch {
	case cfg.Method == "" && !cfg.S3.Enabled:
		add(AssuranceCheck{Key: "offsite", Status: "fail", Title: L("Yedek yeri seçilmedi", "No backup location chosen"), Detail: L("Yedek yeri seçilmedi: yedek yalnız bu sunucunun diskinde, sunucu kaybolursa ayarlar da kaybolur. Yedek ayarı → Yedek yeri (kilitli depo ya da SFTP).",
			"No backup location: the backup exists only on this server's disk and is lost with it. Backup settings → Backup location (locked store or SFTP).")})
	case pg.LastSuccess != nil && pg.Offsite:
		where := map[string]Loc{BackupMethodMinIO: L(fmt.Sprintf("kilitli depoya, %d gün kilitli", cfg.PGLockDays), fmt.Sprintf("to the locked store, locked for %d days", cfg.PGLockDays)),
			BackupMethodSFTP: L("SFTP sunucusuna ("+cfg.SFTP.Host+")", "to the SFTP server ("+cfg.SFTP.Host+")")}[cfg.Method]
		if where.TR == "" {
			where = L("S3 uyumlu depoya", "to S3-compatible storage")
		}
		add(AssuranceCheck{Key: "offsite", Status: "pass", Title: offTitle, Detail: L("Son yedek "+where.TR+" yazıldı.", "The last backup was written "+where.EN+".")})
	case pg.LastSuccess != nil:
		add(AssuranceCheck{Key: "offsite", Status: "warn", Title: L("Son yedek yedek yerine yazılmadı", "The last backup was not written to the backup location"), Detail: L("Son başarılı yedek yedek yerine yazılmadı (yer sonradan seçilmiş olabilir); bir sonraki yedekte yazılır.", "The last successful backup was not written to the backup location (it may have been chosen later); the next backup will be.")})
	}
	// 6. Encryption: the backup password.
	encTitle := L("Yedekler parolayla şifreli", "Backups are encrypted with the passphrase")
	switch {
	case !keySt.Set:
		add(AssuranceCheck{Key: "encryption", Status: "warn", Title: L("Yedek parolası belirlenmedi", "No backup passphrase set"), Detail: L("Yedek parolası belirlenmedi: ilk yedek varsayılan parolayla (qubesight) şifrelenecek; sunucu kaybolsa da açılır ama dosyayı ele geçiren de açabilir. Yedek ayarı → Yedek parolası.",
			"No backup passphrase: the first backup will be encrypted with the default passphrase (qubesight); it opens even if the server is lost, but so can anyone holding a file. Backup settings → Backup passphrase.")})
	case keySt.Default:
		add(AssuranceCheck{Key: "encryption", Status: "warn", Title: L("Varsayılan yedek parolası kullanılıyor", "The default backup passphrase is in use"), Detail: L("Yedekler varsayılan parolayla (qubesight) şifreleniyor: sunucu kaybolsa da açılır, ama dosyayı ele geçiren de açabilir. Yedek ayarı → Yedek parolası'ndan kendi parolanızı belirleyin.",
			"Backups are encrypted with the default passphrase (qubesight): they open even if the server is lost, but so can anyone who gets the file. Set your own in Backup settings → Backup passphrase.")})
	case pg.LastSuccess != nil && pg.LastSuccess.Detail["key_id"] != keySt.KeyID:
		add(AssuranceCheck{Key: "encryption", Status: "warn", Title: L("Son yedek henüz parolayla şifrelenmedi", "The last backup is not yet encrypted with the passphrase"), Detail: L("Parola belirlendi; son yedek henüz eski anahtarla alınmış, bir sonraki yedek parolalı olacak.", "The passphrase is set; the last backup still used the earlier key, the next one will use the passphrase.")})
	default:
		add(AssuranceCheck{Key: "encryption", Status: "pass", Title: encTitle, Detail: L("AES-256-GCM; anahtar parolasından türetiliyor (anahtar "+keySt.KeyID+"). Parolayı yedeklerden ayrı saklayın.",
			"AES-256-GCM; the key is derived from the passphrase (key "+keySt.KeyID+"). Keep the passphrase apart from the backups.")})
	}
	// 7. Activity logs: the locked store (a continuous, immutable copy).
	o.ColdTier = s.coldView(ctx)
	cv := o.ColdTier
	coldTitle := L("Aktivite logları kilitli depoya yazılıyor", "Activity logs are written to the locked store")
	switch {
	case (cv == nil || !cv.Enabled) && cfg.Method == BackupMethodSFTP:
		add(AssuranceCheck{Key: "cold_tier", Status: "warn", Title: L("Değiştirilemez arşiv devre dışı", "The immutable archive is off"), Detail: L("Değiştirilemez arşiv devre dışı: aktivite loglarının kilitli kopyası yok; loglar SFTP sunucusundaki şifreli günlük kopyalarla korunuyor (SFTP'de silinmeye karşı kilit yoktur). Veri ve Yedekleme → Saklama → Sıcak / soğuk depolama.",
			"The immutable archive is off: activity logs have no locked copy; they are protected by the encrypted daily copies on the SFTP server (SFTP has no lock against deletion). Data and Backup → Retention → Hot / cold storage.")})
	case (cv == nil || !cv.Enabled) && cfg.S3.Enabled && cfg.ClickHouse.Enabled:
		add(AssuranceCheck{Key: "cold_tier", Status: "warn", Title: L("Değiştirilemez arşiv devre dışı", "The immutable archive is off"), Detail: L("Değiştirilemez arşiv devre dışı: aktivite loglarının kilitli kopyası yok, loglar yalnız gece ClickHouse yedeğiyle (S3 hedefi) korunuyor. Veri ve Yedekleme → Saklama → Sıcak / soğuk depolama.",
			"The immutable archive is off: activity logs have no locked copy and are protected only by the nightly ClickHouse backup (S3 target). Data and Backup → Retention → Hot / cold storage.")})
	case cv == nil || !cv.Enabled:
		add(AssuranceCheck{Key: "cold_tier", Status: "warn", Title: L("Değiştirilemez arşiv devre dışı", "The immutable archive is off"), Detail: L("Değiştirilemez arşiv devre dışı: aktivite loglarının kilitli kopyası yok ve yedek yeri seçilmediği için sunucu dışına kopyalanmıyor. Veri ve Yedekleme → Saklama → Sıcak / soğuk depolama, ya da Veri ve Yedekleme → Yedek ayarları → Yedek yeri: SFTP.",
			"The immutable archive is off: activity logs have no locked copy and, with no backup location, are not copied off the server. Data and Backup → Retention → Hot / cold storage, or Data and Backup → Backup settings → Backup location: SFTP.")})
	case cv.Violations > 0:
		add(AssuranceCheck{Key: "cold_tier", Status: "fail", Title: L("ClickHouse verisi kilitli kopyadan farklı", "ClickHouse data differs from the locked copy"), Detail: L(fmt.Sprintf("ClickHouse'taki veri kilitli kopyadan farklı (%d blok/gün): Denetim ve Bütünlük → Değiştirilemez Arşiv.", cv.Violations),
			fmt.Sprintf("ClickHouse data differs from the locked copy (%d blocks/days): Audit & Integrity → Immutable Archive.", cv.Violations))})
	case cv.VersionGate != nil:
		// The version gate is holding the round: the reason (which node is on which version) must be visible; not a generic "transfer is stalling".
		g := cv.VersionGate
		add(AssuranceCheck{Key: "cold_tier", Status: "fail", Evidence: g.ReasonEN, Title: L("Değiştirilemez arşiv bir sürüm kapısında bekliyor", "The immutable archive is waiting on a version gate"),
			Detail: L("Soğuk katman turu çalışmıyor, arşive yeni veri yazılmıyor: "+g.Reason+gateNodesTR(g)+". Düğümleri yükseltin: Sistem ve Küme → Küme.",
				"The cold-tier cycle is not running and no new data is archived: "+g.ReasonEN+gateNodesEN(g)+". Upgrade the nodes: System and cluster → Cluster.")})
	case !cv.Reachable || cv.LagSeconds > 3600 || cv.LastError != "":
		add(AssuranceCheck{Key: "cold_tier", Status: "fail", Evidence: cv.LastError, Title: L("Kilitli depoya aktarım aksıyor", "Export to the locked store is failing"), Detail: func() Loc {
			tr, en := coldExportedThrough(cv.ExportedThrough)
			return L(fmt.Sprintf("Kilitli depoya aktarım aksıyor (%s): %s.", cv.Endpoint, tr), fmt.Sprintf("Export to the locked store is failing (%s): %s.", cv.Endpoint, en))
		}()})
	default:
		st, title := "pass", coldTitle
		if cv.Tampered > 0 {
			st, title = "warn", L("Kilitli depoda müdahale bulundu", "Interventions found in the locked store")
		}
		lagTR, lagEN := "son aktarım "+roundDur(time.Duration(cv.LagSeconds)*time.Second)+" önce", "last export "+roundDurEN(time.Duration(cv.LagSeconds)*time.Second)+" ago"
		if cv.ExportedThrough.IsZero() { // no rows to lock yet (new installation; Guardium live rows wait to be finalised)
			lagTR, lagEN = "henüz aktarılacak satır olmadı", "nothing to export yet"
		}
		add(AssuranceCheck{Key: "cold_tier", Status: st, Title: title,
			Detail: L(fmt.Sprintf("Her 10 dakikada %s deposuna yazılıyor ve hemen kilitleniyor (%s). Günler birleşip %d yıl kilitli tek dosyada tutuluyor (birleşen son gün %s). Son 7 günde depoda %d müdahale bulundu.",
				cv.Endpoint, lagTR, cv.ColdYears, orStr(humantime.Day(cv.MergedThrough, "tr"), "—"), cv.Tampered),
				fmt.Sprintf("Written every 10 minutes to %s and locked at once (%s). Days are merged into one file locked for %d years (merged through %s). %d interventions found in the store in the last 7 days.",
					cv.Endpoint, lagEN, cv.ColdYears, orStr(humantime.Day(cv.MergedThrough, "en"), "—"), cv.Tampered))})
	}
	// 7b. Backup location SFTP: the encrypted daily copies of the activity logs.
	if cfg.Method == BackupMethodSFTP {
		ol := s.loadOffsiteState(ctx)
		if ol.Dest != offsiteDestID(cfg) {
			ol = OffsiteLogsState{Dest: offsiteDestID(cfg)}
		}
		ol.ErrorEN = backupRunTextEN(ol.Error)
		o.OffsiteLogs = &ol
		srcTR, srcEN := "kilitli deponun mühürlü günlük dosyaları", "the sealed daily files of the locked store"
		if ol.Source == "clickhouse" {
			srcTR, srcEN = "ClickHouse'tan kesinleşen günler", "finalised days from ClickHouse"
		}
		offTitle := L("Aktivite logları SFTP'ye şifreli kopyalanıyor", "Activity logs are copied to SFTP, encrypted")
		switch {
		case ol.Error != "":
			add(AssuranceCheck{Key: "offsite_logs", Status: "fail", Evidence: ol.Error, Title: L("SFTP log kopyası aksıyor", "The SFTP log copy is failing"), Detail: L("SFTP log kopyası aksıyor: "+trunc(ol.Error, 300), "The SFTP log copy is failing: "+trunc(ol.Error, 300))})
		case ol.LastRunAt == nil:
			add(AssuranceCheck{Key: "offsite_logs", Status: "warn", Title: L("SFTP log kopyası henüz başlamadı", "The SFTP log copy has not started yet"), Detail: L("İlk kopya turu birkaç dakika içinde başlar.", "The first copy round starts within a few minutes.")})
		case ol.Pending > 0:
			add(AssuranceCheck{Key: "offsite_logs", Status: "warn", Title: L("SFTP log kopyası sürüyor", "The SFTP log copy is in progress"), Detail: L(fmt.Sprintf("%d gün kopyalandı, %d dosya/ay sırada (%s).", ol.Days, ol.Pending, srcTR), fmt.Sprintf("%d days copied, %d files/months queued (%s).", ol.Days, ol.Pending, srcEN))})
		default:
			add(AssuranceCheck{Key: "offsite_logs", Status: "pass", Title: offTitle, Detail: L(fmt.Sprintf("%d gün (%s – %s), %s; kaynak: %s. Kopyalar soğuk depo süresi kadar tutulur.", ol.Days, humantime.Day(orStr(ol.FirstDay, "—"), "tr"), humantime.Day(orStr(ol.LastDay, "—"), "tr"), humanBytes(ol.Bytes), srcTR),
				fmt.Sprintf("%d days (%s – %s), %s; source: %s. Copies are kept as long as the cold retention.", ol.Days, humantime.Day(orStr(ol.FirstDay, "—"), "en"), humantime.Day(orStr(ol.LastDay, "—"), "en"), humanBytes(ol.Bytes), srcEN))})
		}
	}
	// 8. ClickHouse backup: quick restore for incoming data (hot logs, dashboard summaries, state tables); the settings are in the PostgreSQL backup.
	ch := o.ClickHouse
	chTitle := L("ClickHouse yedeği alınıyor", "ClickHouse backup is taken")
	switch {
	case !cfg.ClickHouse.Enabled && cv != nil && cv.Enabled:
		add(AssuranceCheck{Key: "clickhouse", Status: "warn", Title: L("ClickHouse yedeği devre dışı", "ClickHouse backup is off"), Detail: L("ClickHouse yedeği devre dışı: aktivite logları kilitli depoda, ama pano özetleri ve durum tabloları yedeklenmiyor; geri dönüşte sıcak loglar kilitli depodan yeniden yüklenmelidir (ayarlar PostgreSQL yedeğindedir).",
			"ClickHouse backup is off: activity logs are in the locked store, but dashboard rollups and state tables are not backed up; a recovery must reload hot logs from the locked store (settings are in the PostgreSQL backup).")})
	case !cfg.ClickHouse.Enabled:
		add(AssuranceCheck{Key: "clickhouse", Status: "warn", Title: L("ClickHouse yedeği tanımlı değil", "ClickHouse backup is not configured"), Detail: L("ClickHouse yedeği tanımlı değil: toplanan olay logları bu yedeklerin kapsamında değil (üst veri ve denetim kayıtları yedekleniyor).", "ClickHouse backup is not configured: collected event logs are not covered (metadata and self-audit are backed up).")})
	case ch.LastSuccess == nil:
		add(AssuranceCheck{Key: "clickhouse", Status: "fail", Title: L("Başarılı ClickHouse yedeği yok", "No successful ClickHouse backup"), Detail: L("ClickHouse yedeği tanımlı ancak başarılı koşu yok.", "ClickHouse backup is configured but there is no successful run.")})
	default:
		st, title := "pass", chTitle
		if !ch.RPOOK {
			st, title = "fail", L("ClickHouse yedeği RPO hedefini aştı", "ClickHouse backup exceeds the RPO target")
		}
		scTR, scEN := chScopeText(chRunScope(ch.LastSuccess, cfg), ch.LastSuccess.Tables)
		if ex, _ := ch.LastSuccess.Detail["excluded_tables"].([]any); len(ex) > 0 {
			scTR += "; aktivite logları hariç, onların yedeği " + map[bool]string{true: "SFTP'deki günlük kopyalar", false: "kilitli depo"}[cfg.Method == BackupMethodSFTP]
			scEN += "; activity logs excluded, their backup is " + map[bool]string{true: "the daily copies on SFTP", false: "the locked store"}[cfg.Method == BackupMethodSFTP]
		}
		add(AssuranceCheck{Key: "clickhouse", Status: st, Title: title,
			Detail: L(fmt.Sprintf("Son ClickHouse yedeği %s önce (%s).", roundDur(time.Duration(ch.AgeMinutes)*time.Minute), scTR), fmt.Sprintf("Last ClickHouse backup %s ago (%s).", roundDurEN(time.Duration(ch.AgeMinutes)*time.Minute), scEN))})
	}
	// 9. Restore rehearsal.
	if len(o.Drills) > 0 {
		var d *Drill
		for i := range o.Drills {
			if o.Drills[i].Type == "restore" {
				d = &o.Drills[i]
				break
			}
		}
		if d != nil {
			st, title := "pass", L("Geri yükleme provası yapılıyor", "Restore drills are performed")
			if d.Result != "pass" {
				st, title = "fail", L("Son geri yükleme provası başarısız", "The last restore drill failed")
			} else if cfg.DrillIntervalDays > 0 && time.Since(d.At) > time.Duration(cfg.DrillIntervalDays*2)*24*time.Hour {
				st, title = "warn", L("Geri yükleme provası gecikti", "The restore drill is overdue")
			}
			rto, rtoEN := "", ""
			if d.RTOMinutes != nil {
				rto, rtoEN = fmt.Sprintf(" Ölçülen süre: %.1f dk.", *d.RTOMinutes), fmt.Sprintf(" Measured time: %.1f min.", *d.RTOMinutes)
			}
			resTR, resEN := drillResultText(d.Result)
			add(AssuranceCheck{Key: "restore_drill", Status: st, Title: title, Detail: L(fmt.Sprintf("Son prova %s önce: %s.%s", roundDur(time.Since(d.At)), resTR, rto), fmt.Sprintf("Last drill %s ago: %s.%s", roundDurEN(time.Since(d.At)), resEN, rtoEN))})
		}
	}
	if !hasCheck(o.Checks, "restore_drill") {
		add(AssuranceCheck{Key: "restore_drill", Status: "warn", Title: L("Geri yükleme provası yapılmadı", "No restore drill yet"), Detail: L("Henüz geri yükleme provası yapılmadı; yedek alınıyor ama geri yüklenebildiği kanıtlanmadı.", "No restore drill has run yet; backups are taken but restorability is not proven.")})
	}
	// 10. Failed runs: an error closed by the next successful run of the same kind is shown only as information.
	if o.Failed30d > 0 {
		lastOK := map[string]time.Time{}
		for _, r := range runs {
			if r.Status == "success" && r.StartedAt.After(lastOK[r.Kind]) {
				lastOK[r.Kind] = r.StartedAt
			}
		}
		open := 0
		for _, r := range runs {
			if r.Status == "failed" && r.StartedAt.After(cutoff) && !lastOK[r.Kind].After(r.StartedAt) {
				open++
			}
		}
		title := L("Başarısız yedek koşusu açıkta değil", "No unresolved failed backup run")
		if open > 0 {
			add(AssuranceCheck{Key: "failures", Status: "warn", Title: L("Açıkta başarısız yedek koşusu var", "Unresolved failed backup run"), Detail: L(fmt.Sprintf("%d başarısız koşudan sonra aynı türde başarılı koşu yok; koşu geçmişine bakın.", open), enCount(open, "failed run", "failed runs")+" without a later successful run of the same kind; see the run history.")})
		} else {
			add(AssuranceCheck{Key: "failures", Status: "pass", Title: title, Detail: L(fmt.Sprintf("Son 30 günde %d başarısız koşu oldu; her birinden sonra aynı türde başarılı koşu var.", o.Failed30d), fmt.Sprintf("%s in the last 30 days, each followed by a successful run of the same kind.", enCount(o.Failed30d, "failed run", "failed runs")))})
		}
	}

	o.Status = "healthy"
	for _, c := range o.Checks {
		switch c.Status {
		case "fail":
			o.Status = "failing"
		case "warn":
			if o.Status == "healthy" {
				o.Status = "attention"
			}
		}
	}
	return o, nil
}

// chRunScope is the scope of a ClickHouse run (the run's own record; otherwise the current setting).
func chRunScope(r *BackupRun, cfg BackupConfig) string {
	if r != nil {
		if s, ok := r.Detail["scope"].(string); ok && s != "" {
			return s
		}
	}
	return cfg.ClickHouse.Scope
}

// chScopeText gives the ClickHouse backup scope in readable form. In "database" scope BACKUP DATABASE is taken; since the table count was not recorded in old
// runs (0) "whole database" is written instead of a number.
func chScopeText(scope string, tables int) (string, string) {
	switch scope {
	case "database":
		if tables > 0 {
			return fmt.Sprintf("veritabanı, %d tablo", tables), fmt.Sprintf("database, %d tables", tables)
		}
		return "veritabanı", "database"
	case "tables":
		return fmt.Sprintf("seçili %d tablo", tables), fmt.Sprintf("%d selected tables", tables)
	case "config":
		return fmt.Sprintf("küçük durum tabloları, %d tablo", tables), fmt.Sprintf("small state tables, %d tables", tables)
	}
	return fmt.Sprintf("%s kapsamı, %d tablo", scope, tables), fmt.Sprintf("%s scope, %d tables", scope, tables)
}

func drillResultTR(r string) string { tr, _ := drillResultText(r); return tr }
func drillResultEN(r string) string { _, en := drillResultText(r); return en }

// drillResultText, tatbikat sonucunu (pass | partial | fail) iki dilde verir.
func drillResultText(r string) (string, string) {
	switch r {
	case "pass":
		return "başarılı", "passed"
	case "partial":
		return "kısmen başarılı", "partially passed"
	case "fail":
		return "başarısız", "failed"
	}
	return r, r
}

func hasCheck(cs []AssuranceCheck, key string) bool {
	for _, c := range cs {
		if c.Key == key {
			return true
		}
	}
	return false
}

var _ = filepath.Join

// coldView is the locked store summary (Enabled=false if the cold tier is disabled).
func (s *BackupService) coldView(ctx context.Context) *BackupColdView {
	if s.a.ColdTier == nil {
		return nil
	}
	cfg, _, err := s.a.ColdTier.Config(ctx)
	if err != nil {
		return nil
	}
	v := &BackupColdView{Enabled: cfg.Enabled(), Mode: cfg.Mode, Endpoint: cfg.Endpoint, Bucket: cfg.Bucket, ColdYears: cfg.ColdYears, HotDays: cfg.HotDays,
		BlockLockDays: int(cfg.BlockLock() / (24 * time.Hour))}
	if !v.Enabled {
		return v
	}
	st, err := s.a.ColdTier.Status(ctx)
	if err != nil {
		v.LastError = err.Error()
		return v
	}
	v.Reachable, v.ExportedThrough, v.LagSeconds, v.LastError = st.Store.Reachable, st.ExportedThrough, st.LagSeconds, st.LastError
	v.DailyFiles, v.MergedThrough, v.Violations, v.Tampered = st.Daily.Files, st.Daily.MergedThrough, st.Verify.Violations, st.Store.Tampered
	v.VersionGate = st.Gate
	return v
}

// gateNodesTR / gateNodesEN add the nodes the gate is waiting for by name (reason already contains the names; if empty it states the running version and the required version).
func gateNodesTR(g *ColdVersionGate) string {
	return fmt.Sprintf(" (çalışan sürüm %s, gereken en düşük sürüm %s)", orStr(g.Running, "?"), g.Required)
}

func gateNodesEN(g *ColdVersionGate) string {
	return fmt.Sprintf(" (running %s, required at least %s)", orStr(g.Running, "?"), g.Required)
}

// coldExportedThrough is the "exported through" phrase (TR, EN). With no exported block the time is zero and no year-1 date is written.
func coldExportedThrough(t time.Time) (tr, en string) {
	if t.IsZero() {
		return "henüz hiçbir şey aktarılmadı", "nothing has been exported yet"
	}
	return "son aktarılan an " + humantime.DateTime(t.UTC(), "tr") + " UTC", "exported through " + humantime.DateTime(t.UTC(), "en") + " UTC"
}
