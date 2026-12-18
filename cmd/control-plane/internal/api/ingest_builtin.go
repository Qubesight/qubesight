// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/worker"
)

// The built-in rules of the ingest policy (PostgreSQL ingest_builtin_rules, migration 061; matching logic worker/ingest_builtin.go). Present on every installation,
// OFF by default (the one exception is login_heartbeat: it matches only QubeSight's own login heartbeat and is seeded ON; AM5); the administrator
// turns them on/off. There is no delete path.

type builtinRuleText struct {
	Name, NameEN, Desc, DescEN, Warn, WarnEN string
}

var builtinRuleTexts = map[string]builtinRuleText{
	worker.BuiltinRuleAWSRDSAdmin: {
		Name:   "AWS rdsadmin etkinliğini yoksay (Amazon RDS / Aurora)",
		NameEN: "Ignore AWS rdsadmin activity (Amazon RDS / Aurora)",
		Desc: "Amazon RDS ve Aurora'nın kendi yönetim kullanıcısı rdsadmin'in yerel oturumlarını (izleme sorguları, bağlantılar) Database Activity " +
			"Streams ve CloudWatch denetim günlüklerinden yazmaz; yoksayılan olaylar sayılır. Yalnız kullanıcı adı tam olarak rdsadmin olan, yerel " +
			"([local]/localhost) ve başarılı olaylara uyar; uzak adresten gelen ya da başarısız rdsadmin olayları ve adında rdsadmin geçen başka " +
			"kullanıcılar her zaman yazılır.",
		DescEN: "Does not store the local sessions (monitoring queries, connections) of rdsadmin, Amazon RDS and Aurora's own management user, " +
			"from Database Activity Streams and CloudWatch audit logs; ignored events are counted. It only matches events whose user name is exactly " +
			"rdsadmin, that are local ([local]/localhost) and successful; rdsadmin events from a remote address or that failed, and other users " +
			"whose name merely contains rdsadmin, are always stored.",
		Warn: "Bu etkinliği AWS yönetir ve hacmi yüksektir (boşta bir Aurora MySQL'de 5 dakikada ~1.500 olay); ancak bazı denetimler veritabanındaki " +
			"bütün oturumların kaydını ister. Açmadan önce denetim gereksinimlerinizi doğrulayın.",
		WarnEN: "This activity is managed by AWS and is high-volume (about 1,500 events in 5 minutes on an idle Aurora MySQL cluster), but some " +
			"audits require a record of every session on the database. Check your audit requirements before you turn it on.",
	},
	worker.BuiltinRuleAzurePostgresAzuresu: {
		Name:   "Azure azuresu etkinliğini yoksay (Azure Database for PostgreSQL)",
		NameEN: "Ignore Azure azuresu activity (Azure Database for PostgreSQL)",
		Desc: "Azure Database for PostgreSQL esnek sunucuda Microsoft'un yönetim kullanıcısı azuresu'nun yerel izleme oturumlarını (pg_stat_*, WAL ve " +
			"çoğaltma yuvası sorguları, lsnmover) yazmaz; yoksayılan olaylar sayılır. Yalnız kullanıcı adı tam olarak azuresu, adresi 127.0.0.1 olan " +
			"başarılı olaylara uyar; kullanıcı yalnız önerilen log_line_prefix ayarında (%t:%r:%u@%d:[%p]:) bilinir. Uzak adresten gelen ya da " +
			"başarısız azuresu olayları her zaman yazılır.",
		DescEN: "Does not store the local monitoring sessions (pg_stat_*, WAL and replication-slot queries, lsnmover) of azuresu, Microsoft's own " +
			"management user on Azure Database for PostgreSQL flexible server; ignored events are counted. It only matches successful events whose " +
			"user is exactly azuresu and whose address is 127.0.0.1; the user is known only with the recommended log_line_prefix " +
			"(%t:%r:%u@%d:[%p]:). azuresu events from a remote address or that failed are always stored.",
		Warn: "Bu etkinliği Microsoft yönetir ve hacmi yüksektir (boşta bir sunucuda dakikada ~100 olay); ancak bazı denetimler veritabanındaki " +
			"bütün oturumların kaydını ister. Açmadan önce denetim gereksinimlerinizi doğrulayın.",
		WarnEN: "This activity is managed by Microsoft and is high-volume (about 100 events a minute on an idle server), but some audits require " +
			"a record of every session on the database. Check your audit requirements before you turn it on.",
	},
	worker.BuiltinRuleAzureSQLMIConnectivity: {
		Name:   "Azure SQL MI bağlantı yoklamalarını yoksay",
		NameEN: "Ignore Azure SQL MI connectivity probes",
		Desc: "Azure SQL Managed Instance'ın kendi ağ izlemesinin 10 saniyede bir yaptığı bağlantı yoklamalarını (saatte ~700 \"LOGIN FAILED\" " +
			"kaydı) yazmaz; yoksayılan olaylar sayılır. Yalnız şunlara uyar: kullanıcısı AzureSQLConnectivityChecker, uygulaması " +
			"AzureSQL-NetworkMonitoring ve adresi özel ağda olan girişler; kullanıcısı boş, adresi \"Unknown\" olan ve denetim kaydındaki " +
			"adresi özel ağda olan \"Network error code 0x2746\" bağlantıları. Genel adresten gelen her başarısız giriş yazılır.",
		DescEN: "Does not store the connectivity probes that Azure SQL Managed Instance's own network monitoring runs every 10 seconds (about " +
			"700 \"LOGIN FAILED\" records an hour); ignored events are counted. It only matches logins whose user is AzureSQLConnectivityChecker, " +
			"whose application is AzureSQL-NetworkMonitoring and whose address is private, and \"Network error code 0x2746\" connections with an " +
			"empty user, client \"Unknown\" and a private address in the audit record. Failed logins from a public address are always stored.",
		Warn: "Bu kayıtlar başarısız giriş olarak görünür; kural devre dışıyken başarısız giriş alarmları ve panoları bu yoklamalarla dolar. Kural " +
			"etkinken bile MI'nin alt ağından gelen başka başarısız girişler yazılır.",
		WarnEN: "These records look like failed logins; while the rule is off, failed-login alerts and dashboards fill up with these probes. " +
			"Even with the rule on, other failed logins from the MI subnet are stored.",
	},
	worker.BuiltinRuleLoginHeartbeat: {
		Name:   "QubeSight giriş kalp atışı kayıtlarını yazma",
		NameEN: "Do not store QubeSight login-heartbeat records",
		Desc: "QubeSight'ın denetim yolunu kanıtlamak için yaptığı bilerek başarısız girişin (kullanıcı qubesightheartbeat) veritabanı kaydını olay " +
			"olarak yazmaz; kayıt sayılır ve kaynağın kalp atışı olarak işlenir (Kaynak Sağlığı → Kalp atışı). Yalnız başarısız giriş, kullanıcı " +
			"tam olarak qubesightheartbeat ve istemci adresi QubeSight'ın kendi adresi olan kayıtlara uyar; başka bir adresten bu adla gelen her " +
			"deneme olağan başarısız giriş olarak yazılır.",
		DescEN: "Does not store, as an event, the database record of the deliberately failing login QubeSight makes to prove the audit path " +
			"(user qubesightheartbeat); the record is counted and noted as the source's heartbeat (Source Health → Heartbeat). It only matches " +
			"failed logins whose user is exactly qubesightheartbeat and whose client address is one of QubeSight's own addresses; every attempt " +
			"with that name from another address is stored as an ordinary failed login.",
		Warn: "Kapatılırsa kalp atışı kayıtları olağan başarısız giriş olarak yazılır: başarısız giriş panoları, raporları ve kaba kuvvet " +
			"alarmları bu kayıtları da sayar.",
		WarnEN: "When it is off, heartbeat records are stored as ordinary failed logins: failed-login dashboards, reports and brute-force " +
			"alerts then count them too.",
	},
	worker.BuiltinRuleAWSOracleRDSSec: {
		Name:   "AWS RDSSEC etkinliğini yoksay (Amazon RDS for Oracle)",
		NameEN: "Ignore AWS RDSSEC activity (Amazon RDS for Oracle)",
		Desc: "RDS for Oracle'da AWS'nin RDSSEC kullanıcısının Database Activity Streams için yaptığı denetim izi bakımını (DBMS_AUDIT_MGMT " +
			"SET_LAST_ARCHIVE_TIMESTAMP / CLEAN_AUDIT_TRAIL, yaklaşık 10 saniyede bir) yazmaz; yoksayılan olaylar sayılır. Yalnız kullanıcı adı tam " +
			"olarak RDSSEC, programı \"RDS Activity Streams\", adresi 127.0.0.1 olan başarılı Oracle olaylarına uyar; başka programdan ya da " +
			"adresten gelen ve başarısız RDSSEC olayları her zaman yazılır.",
		DescEN: "Does not store the audit-trail housekeeping that AWS's RDSSEC user runs for Database Activity Streams on RDS for Oracle " +
			"(DBMS_AUDIT_MGMT SET_LAST_ARCHIVE_TIMESTAMP / CLEAN_AUDIT_TRAIL, about every 10 seconds); ignored events are counted. It only matches " +
			"successful Oracle events whose user is exactly RDSSEC, whose program is \"RDS Activity Streams\" and whose address is 127.0.0.1; " +
			"RDSSEC events from another program or address, and failed ones, are always stored.",
		Warn: "Saatte yaklaşık 360 olaydır ve AWS'nin akış ajanının kendi işidir; ancak bu olaylar Oracle denetim izinin temizlenmesini de " +
			"kapsar (CLEAN_AUDIT_TRAIL). Denetiminiz denetim izi üzerindeki her işlemin kaydını istiyorsa devre dışı bırakın.",
		WarnEN: "About 360 events an hour, all from AWS's own streaming agent; but they include purging the Oracle audit trail (CLEAN_AUDIT_TRAIL). " +
			"Leave it off if your audit requires a record of every operation on the audit trail.",
	},
	worker.BuiltinRuleAWSSQLServerSystem: {
		Name:   "AWS yönetim servisi etkinliğini yoksay (Amazon RDS for SQL Server)",
		NameEN: "Ignore AWS management service activity (Amazon RDS for SQL Server)",
		Desc: "RDS for SQL Server'da AWS'nin yönetim servisinin (RdsAdminService) NT AUTHORITY\\SYSTEM olarak yaptığı yerel işlemleri yazmaz; " +
			"yoksayılan olaylar sayılır. Yalnız programı tam olarak RdsAdminService, istemcisi \"local machine\" olan başarılı SQL Server " +
			"olaylarına uyar. Denetim yapılandırmasına dokunan olaylar (SERVER AUDIT, AUDIT SPECIFICATION; ör. denetimin kapatılması) kural " +
			"etkinken de her zaman yazılır; başka programdan ya da uzak adresten gelen NT AUTHORITY\\SYSTEM olayları da yazılır.",
		DescEN: "Does not store the local operations that AWS's management service (RdsAdminService) runs as NT AUTHORITY\\SYSTEM on RDS for " +
			"SQL Server; ignored events are counted. It only matches successful SQL Server events whose program is exactly RdsAdminService and " +
			"whose client is \"local machine\". Events that touch the audit configuration (SERVER AUDIT, AUDIT SPECIFICATION, e.g. turning auditing " +
			"off) are always stored even when the rule is on, and so are NT AUTHORITY\\SYSTEM events from another program or a remote address.",
		Warn: "Bu etkinliği AWS yönetir (yedekleme, bakım). NT AUTHORITY\\SYSTEM SQL Server'ın en yetkili hesabıdır; denetiminiz bütün " +
			"yönetici işlemlerinin kaydını istiyorsa devre dışı bırakın.",
		WarnEN: "This activity is managed by AWS (backups, maintenance). NT AUTHORITY\\SYSTEM is SQL Server's most privileged account; leave the " +
			"rule off if your audit requires a record of every administrative operation.",
	},
}

type builtinIngestRule struct {
	ID             string     `json:"id"`
	Enabled        bool       `json:"enabled"`
	DefaultEnabled bool       `json:"default_enabled"`
	Name           string     `json:"name"`
	NameEN         string     `json:"name_en"`
	Description    string     `json:"description"`
	DescriptionEN  string     `json:"description_en"`
	Warning        string     `json:"warning"`
	WarningEN      string     `json:"warning_en"`
	IgnoredTotal   int64      `json:"ignored_total"`
	LastIgnoredAt  *time.Time `json:"last_ignored_at"`
	ChangedAt      *time.Time `json:"changed_at"`
	ChangedBy      string     `json:"changed_by"`
}

func listBuiltinIngestRules(ctx context.Context, dbx *sql.DB) ([]builtinIngestRule, error) {
	for _, id := range worker.BuiltinIngestRuleIDs() {
		_, _ = dbx.ExecContext(ctx, `INSERT INTO ingest_builtin_rules (id, enabled) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, id, worker.BuiltinIngestRuleDefault(id))
	}
	rows, err := dbx.QueryContext(ctx, `SELECT id, enabled, ignored_total, last_ignored_at, changed_at, changed_by FROM ingest_builtin_rules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []builtinIngestRule{}
	for rows.Next() {
		var r builtinIngestRule
		var last, changed sql.NullTime
		if err := rows.Scan(&r.ID, &r.Enabled, &r.IgnoredTotal, &last, &changed, &r.ChangedBy); err != nil {
			return nil, err
		}
		txt, known := builtinRuleTexts[r.ID]
		if !known {
			continue // an old rule removed from the code: not shown, not applied
		}
		if last.Valid {
			r.LastIgnoredAt = &last.Time
		}
		if changed.Valid {
			r.ChangedAt = &changed.Time
		}
		r.Name, r.NameEN, r.Description, r.DescriptionEN, r.Warning, r.WarningEN = txt.Name, txt.NameEN, txt.Desc, txt.DescEN, txt.Warn, txt.WarnEN
		r.DefaultEnabled = worker.BuiltinIngestRuleDefault(r.ID)
		out = append(out, r)
	}
	return out, rows.Err()
}

// IngestBuiltinRulesHandler handles GET/POST /api/v1/ingest/policies/builtin.
func (pm *IngestPolicyManager) IngestBuiltinRulesHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	dbx, err := pm.pg()
	if err != nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	switch r.Method {
	case http.MethodGet:
		list, err := listBuiltinIngestRules(ctx, dbx)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("yerleşik kurallar okunamadı: ", "built-in rules could not be read: ", err))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"rules": list, "count": len(list)})
	case http.MethodPost:
		var req struct {
			ID      string `json:"id"`
			Enabled *bool  `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" || req.Enabled == nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("id ve enabled zorunludur", "id and enabled are required"))
			return
		}
		if _, known := builtinRuleTexts[req.ID]; !known {
			writeJSONErrorLoc(w, http.StatusNotFound, L("böyle bir yerleşik kural yok", "no such built-in rule"))
			return
		}
		by := ""
		if u, ok := auth.UserFromContext(r.Context()); ok && u != nil {
			by = u.Username
		}
		if _, err := dbx.ExecContext(ctx, `INSERT INTO ingest_builtin_rules (id, enabled, changed_at, changed_by) VALUES ($1, $2, NOW(), $3)
			ON CONFLICT (id) DO UPDATE SET enabled = EXCLUDED.enabled, changed_at = NOW(), changed_by = EXCLUDED.changed_by`, req.ID, *req.Enabled, by); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kaydedilemedi: ", "could not be saved: ", err))
			return
		}
		msg, msgEN := "Yerleşik kural DEVRE DIŞI — eşleşen olaylar yazılır", "Built-in rule OFF — matching events are stored"
		if *req.Enabled {
			msg, msgEN = "Yerleşik kural ETKİN — worker 30 sn içinde uygular; yoksayılan olaylar sayılır", "Built-in rule ON — the worker applies it within 30 s; ignored events are counted"
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "id": req.ID, "enabled": *req.Enabled, "message": msg, "message_en": msgEN})
	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET/POST kullanın", "Use GET/POST"))
	}
}
