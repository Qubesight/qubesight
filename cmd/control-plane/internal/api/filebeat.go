// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/qubesight/control-plane/internal/metadata"
	"net"
	"net/http"
	"os"

	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"

	"github.com/qubesight/control-plane/internal/db"
)

// The Filebeat integration needs no registration: the MongoDB / Couchbase native audit
// logs are written through Filebeat (filestream input, Kafka output) to the shared
// "filebeat-db-logs" topic; the worker parses every envelope that arrives and
// transfers it with the sender IP (sender_ip) to global_db_activity_logs.
// The only management point left here is the global enable/disable switch and the install
// document given to the customer (filebeat.yml + the steps to enable audit).

const filebeatTopic = "filebeat-db-logs"

// filebeatKafkaPlaceholder: the placeholder the customer fills in, left in the sample configuration if the address is not known.
const filebeatKafkaPlaceholder = "<QUBESIGHT_HOST>:9092"

// filebeatPasswordPlaceholder: the place of the password in the sample filebeat.yml. The password is returned in the response only to the administrator and only when explicitly requested (?reveal=1);
// when "show" is pressed the UI replaces the placeholder with the real value.
const filebeatPasswordPlaceholder = "<FILEBEAT_PASSWORD>"

// filebeatKafkaAuth is the Kafka identity of external Filebeat clients (SASL/SCRAM; docs/KAFKA_AUTH.md). The install provides QS_FILEBEAT_KAFKA_USERNAME /
// QS_FILEBEAT_KAFKA_PASSWORD (the user qs-filebeat can write only to filebeat-db-logs). If the user name is empty Kafka is without SASL (an old install).
type filebeatKafkaAuth struct {
	Username, Password, Mechanism string
}

func filebeatKafkaAuthFromEnv(getenv func(string) string) filebeatKafkaAuth {
	a := filebeatKafkaAuth{Username: strings.TrimSpace(getenv("QS_FILEBEAT_KAFKA_USERNAME")), Password: getenv("QS_FILEBEAT_KAFKA_PASSWORD"),
		Mechanism: strings.ToUpper(strings.TrimSpace(getenv("QS_FILEBEAT_KAFKA_MECHANISM")))}
	if a.Mechanism == "" {
		a.Mechanism = "SCRAM-SHA-256"
	}
	return a
}

func (a filebeatKafkaAuth) enabled() bool { return a.Username != "" }

// filebeatKafkaHosts is the broker addresses to be written to the Filebeat output (output.kafka.hosts). After the first connection the Kafka client goes straight to the leader of each partition,
// with the address the broker advertises.
//   - In a cluster with a virtual IP the brokers advertise themselves as <virtual IP>:1909x (clusternode.KafkaVIPPortBase) and the front door of the server that carries the virtual IP
//     forwards these ports to the brokers: Filebeat knows only <virtual IP>:9092 (even if server addresses are written, after the first
//     connection it returns to the virtual IP; the firewall would have been opened to the servers needlessly). The ports to open are filebeatKafkaAdvertised.
//   - In a cluster without a virtual IP every node that has a broker is listed as address:9092 (if a single address is given, Filebeat cannot write when that broker goes down).
//
// The Filebeat connection of the cluster map is drawn with the same rule (assurance_cluster_map_ingest.go).
// Order: FILEBEAT_KAFKA_ENDPOINT (the operator's explicit preference; several addresses separated by commas) > the cluster definition > QUBESIGHT_PUBLIC_HOST:KAFKA_PORT (in a single-server
// install, the address at which Redpanda advertises its external listener) > the placeholder.
func filebeatKafkaHosts(spec *clusterSpec, getenv func(string) string) (hosts []string) {
	if v := strings.TrimSpace(getenv("FILEBEAT_KAFKA_ENDPOINT")); v != "" {
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) > 0 {
			return hosts
		}
	}
	if hosts := filebeatClusterKafkaHosts(spec); len(hosts) > 0 {
		return hosts
	}
	if host := strings.TrimSpace(getenv("QUBESIGHT_PUBLIC_HOST")); host != "" && !isLoopbackHost(host) {
		port := strings.TrimSpace(getenv("KAFKA_PORT"))
		if port == "" {
			port = "9092"
		}
		return []string{net.JoinHostPort(host, port)}
	}
	return []string{filebeatKafkaPlaceholder}
}

// filebeatCAPath: the path of the root certificate on the Filebeat server (in the sample configuration; the root is downloaded from /api/v1/tls/ca.crt).
const filebeatCAPath = "/etc/filebeat/qubesight-ca.crt"

func isLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// kafkaHosts: the broker list according to the cluster definition at the moment of the request and (in a cluster with a virtual IP) the advertised addresses (if the definition cannot be read it falls back to the single
// server path).
// cloudLB: the cluster takes its resources from a cloud load balancer (AWS NLB) (filebeatCloudLBNote).
func (fm *FilebeatManager) kafkaHosts(ctx context.Context) (hosts, advertised []string, kafkaTLS, cloudLB bool) {
	var spec *clusterSpec
	if d := fm.metaDB(); d != nil {
		if s, ok, err := loadClusterSpec(ctx, d); err == nil && ok {
			spec = s
		}
	}
	return filebeatKafkaHosts(spec, os.Getenv), filebeatKafkaAdvertised(spec, os.Getenv),
		filebeatKafkaTLS(spec) && strings.TrimSpace(os.Getenv("FILEBEAT_KAFKA_ENDPOINT")) == "", filebeatCloudLB(spec)
}

// filebeatTCPRetries: the recommended net.ipv4.tcp_retries2 for the Filebeat server in a cluster behind an AWS NLB (default 15).
//
// 2.0.110/2.0.111 AWS node loss tests: when the node of the partition leader broker stops, Filebeat's open connection to that broker sometimes stays
// half closed (the broker sends FIN, Filebeat's Kafka client keeps writing without noticing; the NLB drops the packets of a stream whose target is gone without
// sending RST). The client learns the connection is dead only when the kernel gives up retransmitting: with 15 ~15-17 min, with 6 ~30 s
// (filebeat 8.15, docs/testing/2.0.111/filebeat-node-loss.md). Not needed on an on-prem virtual IP since the front door/new holder returns RST.
const filebeatTCPRetries = 6

func filebeatCloudLBStep() Loc {
	cmd := fmt.Sprintf("echo 'net.ipv4.tcp_retries2 = %d' | sudo tee /etc/sysctl.d/90-qubesight-filebeat.conf && sudo sysctl --system", filebeatTCPRetries)
	return L(fmt.Sprintf("AWS kümesi (Network Load Balancer): TCP yeniden gönderme sınırını düşürün. Filebeat sunucusunda çalıştırın: %s . Bir küme düğümü durduğunda "+
		"yük dengeleyici o düğüme açık bağlantıyı sessizce düşürür; varsayılan ayarla (15) Filebeat bunu ancak ~15 dakika sonra fark eder ve o sürece "+
		"gönderim bekler (kayıp olmaz), %d ile yarım dakika içinde diğer broker'a geçer. Filebeat'i konteynerde çalıştırıyorsanız bunun yerine yalnız "+
		"konteynere verin: docker run --sysctl net.ipv4.tcp_retries2=%d …", cmd, filebeatTCPRetries, filebeatTCPRetries),
		fmt.Sprintf("AWS cluster (Network Load Balancer): lower the TCP retransmission limit. Run on the Filebeat server: %s . When a cluster node stops, the "+
			"load balancer silently drops the open connection to that node; with the default (15) Filebeat notices only after about 15 minutes and "+
			"sending waits until then (nothing is lost); with %d it moves to another broker within half a minute. If Filebeat runs in a container, set "+
			"it for the container only instead: docker run --sysctl net.ipv4.tcp_retries2=%d …", cmd, filebeatTCPRetries, filebeatTCPRetries))
}

// FilebeatManager: the collection switch is in the PostgreSQL global settings (filebeat_enabled); the event statistics are from ClickHouse.
type FilebeatManager struct {
	Repo  *db.ClickHouseRepo
	pg    func() *sql.DB
	audit func(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any)
	// getenv: the Kafka identity is read from this source (replaced in tests; os.Getenv if empty).
	getenv func(string) string
}

// SetAuditor writes showing the password to the self-audit.
func (fm *FilebeatManager) SetAuditor(a *Assurance) {
	if a != nil {
		fm.audit = a.auditReq
	}
}

func (fm *FilebeatManager) env(key string) string {
	if fm.getenv != nil {
		return fm.getenv(key)
	}
	return os.Getenv(key)
}

func NewFilebeatManager(repo *db.ClickHouseRepo) *FilebeatManager {
	return &FilebeatManager{Repo: repo}
}

// SetMetadataDB provides the settings database provider.
func (fm *FilebeatManager) SetMetadataDB(f func() *sql.DB) { fm.pg = f }

func (fm *FilebeatManager) metaDB() *sql.DB {
	if fm.pg == nil {
		return nil
	}
	return fm.pg()
}

func (fm *FilebeatManager) getFilebeatEnabled(ctx context.Context) (bool, error) {
	return metadata.FilebeatEnabled(ctx, fm.metaDB())
}

type filebeatSourceStat struct {
	Source      string `json:"source"`
	SenderIP    string `json:"sender_ip,omitempty"`
	EventCount  uint64 `json:"event_count"`
	LastEventAt string `json:"last_event_at"` // RFC3339
	// Engines: the engines (server_type, upper case: POSTGRESQL, MYSQL, MS SQL SERVER, ORACLE, HANA, CLICKHOUSE, MONGODB, COUCHBASE) this source sent events for (2.0.116).
	Engines []string `json:"engines"`
}

// getFilebeatSourceStats: a volume/time summary of the records with the filebeat: prefix.
// Since there is no registration the list is derived entirely from real data: whichever host
// is sending appears here by itself.
func (fm *FilebeatManager) getFilebeatSourceStats(ctx context.Context) ([]filebeatSourceStat, error) {
	if fm.Repo == nil || fm.Repo.Conn == nil {
		return nil, nil // no ClickHouse (test/readiness): the source list is empty
	}
	rows, err := fm.Repo.Conn.Query(ctx, `
		SELECT source, anyIf(sender_ip, sender_ip != ''), count(), max(received_at), arraySort(groupUniqArrayIf(5)(upper(server_type), server_type != ''))
		FROM global_db_activity_logs
		WHERE source LIKE 'filebeat:%'
		GROUP BY source ORDER BY max(received_at) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var stats []filebeatSourceStat
	for rows.Next() {
		var s filebeatSourceStat
		var last time.Time
		if err := rows.Scan(&s.Source, &s.SenderIP, &s.EventCount, &last, &s.Engines); err == nil {
			if !last.IsZero() {
				s.LastEventAt = last.UTC().Format(time.RFC3339)
			}
			if s.Engines == nil {
				s.Engines = []string{}
			}
			stats = append(stats, s)
		}
	}
	return stats, nil
}

type filebeatDocs struct {
	// FilebeatYml: the full config containing both inputs. The per-type
	// FilebeatYmlMongodb / FilebeatYmlCouchbase variants are also given.
	FilebeatYml          string `json:"filebeat_yml"`
	FilebeatYmlMongodb   string `json:"filebeat_yml_mongodb"`
	FilebeatYmlCouchbase string `json:"filebeat_yml_couchbase"`
	// Instructions*: the Turkish text of the install steps (for old clients); *Loc is the bilingual form of the same steps.
	InstructionsMongodb      []string `json:"instructions_mongodb"`
	InstructionsCouchbase    []string `json:"instructions_couchbase"`
	InstructionsMongodbLoc   []Loc    `json:"instructions_mongodb_loc"`
	InstructionsCouchbaseLoc []Loc    `json:"instructions_couchbase_loc"`
	// WinlogbeatYml: SQL Server on Windows (event 33205) with the same Kafka output; FilebeatWindowsNote: the Windows paths of the export-job input (2.0.115).
	WinlogbeatYml       string `json:"winlogbeat_yml"`
	FilebeatWindowsNote string `json:"filebeat_windows_note"`
	// Engines: every engine of the Filebeat path with its delivery methods, steps and ready config blocks (2.0.116; the screen is engine-first).
	Engines []filebeatEngine `json:"engines"`
}

type filebeatStatusResponse struct {
	Enabled bool `json:"enabled"`
	// KafkaEndpoint: the comma-separated form of the broker list (for old clients); KafkaBrokers is the full list.
	KafkaEndpoint string   `json:"kafka_endpoint"`
	KafkaBrokers  []string `json:"kafka_brokers"`
	// KafkaAdvertised: the addresses the brokers advertise that differ from the list (a cluster with a virtual IP); none if empty.
	KafkaAdvertised []string `json:"kafka_advertised"`
	Topic           string   `json:"topic"`
	// Kafka authentication (SASL/SCRAM): if KafkaUsername is empty it is off. The password itself is returned only to the administrator and with ?reveal=1
	// (written to the self-audit); in the sample configurations the <FILEBEAT_PASSWORD> placeholder stands in its place.
	KafkaUsername      string `json:"kafka_username"`
	KafkaPasswordSet   bool   `json:"kafka_password_set"`
	KafkaSASLMechanism string `json:"kafka_sasl_mechanism,omitempty"`
	KafkaPassword      string `json:"kafka_password,omitempty"`
	// KafkaTLS: Filebeat connects to the TLS external listener (9093) and verifies the server with the install's root certificate; the root is downloaded from KafkaCAURL
	// without a session.
	KafkaTLS   bool                 `json:"kafka_tls"`
	KafkaCAURL string               `json:"kafka_ca_url,omitempty"`
	Sources    []filebeatSourceStat `json:"sources"`
	Docs       filebeatDocs         `json:"docs"`
}

// FilebeatIntegrationsHandler GET /api/v1/filebeat/integrations[?reveal=1]
// The old record (POST/DELETE) model was removed; the endpoint now returns only the state,
// the detected sources and the install document. reveal=1: Filebeat's Kafka password is returned too (administrator only; written to the self-audit).
func (fm *FilebeatManager) FilebeatIntegrationsHandler(w http.ResponseWriter, r *http.Request) {

	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	kafkaAuth := filebeatKafkaAuthFromEnv(fm.env)
	reveal := r.URL.Query().Get("reveal") == "1"
	if reveal {
		u, ok := auth.UserFromContext(r.Context())
		if !ok || u == nil || auth.NormalizeRole(u.Role) != auth.NormalizeRole(auth.RoleAdmin) {
			fm.auditReveal(r, "denied", kafkaAuth.Username)
		}
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		if !kafkaAuth.enabled() || kafkaAuth.Password == "" {
			writeJSONErrorLoc(w, http.StatusConflict, L("Kafka kimlik doğrulaması bu kurulumda etkin değil (./install.sh --enable-kafka-auth)", "Kafka authentication is not enabled on this installation (./install.sh --enable-kafka-auth)"))
			return
		}
	}

	enabled, err := fm.getFilebeatEnabled(r.Context())
	if err != nil {
		// Even if the setting cannot be read, collection stays on by default.
		enabled = true
	}
	sources, err := fm.getFilebeatSourceStats(r.Context())
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kaynaklar okunamadı: ", "sources could not be read: ", err))
		return
	}
	if sources == nil {
		sources = []filebeatSourceStat{}
	}

	hosts, advertised, kafkaTLS, cloudLB := fm.kafkaHosts(r.Context())
	if advertised == nil {
		advertised = []string{}
	}

	resp := filebeatStatusResponse{
		Enabled:          enabled,
		KafkaEndpoint:    strings.Join(hosts, ", "),
		KafkaBrokers:     hosts,
		KafkaAdvertised:  advertised,
		Topic:            filebeatTopic,
		KafkaUsername:    kafkaAuth.Username,
		KafkaPasswordSet: kafkaAuth.enabled() && kafkaAuth.Password != "",
		Sources:          sources,
		Docs: filebeatDocs{
			FilebeatYml:              withCloudLBNote(generateFilebeatYMLTLS("both", hosts, kafkaAuth, kafkaTLS), cloudLB),
			FilebeatYmlMongodb:       withCloudLBNote(generateFilebeatYMLTLS("mongodb", hosts, kafkaAuth, kafkaTLS), cloudLB),
			FilebeatYmlCouchbase:     withCloudLBNote(generateFilebeatYMLTLS("couchbase", hosts, kafkaAuth, kafkaTLS), cloudLB),
			InstructionsMongodb:      locTRs(generateAuditInstructions("mongodb", cloudLB)),
			InstructionsCouchbase:    locTRs(generateAuditInstructions("couchbase", cloudLB)),
			InstructionsMongodbLoc:   generateAuditInstructions("mongodb", cloudLB),
			InstructionsCouchbaseLoc: generateAuditInstructions("couchbase", cloudLB),
			WinlogbeatYml:            generateWinlogbeatYML(hosts, kafkaAuth, kafkaTLS),
			FilebeatWindowsNote:      filebeatWindowsNote(kafkaTLS),
			Engines:                  filebeatEngines(hosts, kafkaAuth, kafkaTLS, cloudLB),
		},
	}
	if kafkaAuth.enabled() {
		resp.KafkaSASLMechanism = kafkaAuth.Mechanism
	}
	if kafkaTLS {
		resp.KafkaTLS, resp.KafkaCAURL = true, GUICAPath
	}
	if reveal {
		resp.KafkaPassword = kafkaAuth.Password
		// If the password was explicitly requested the sample files also come with the real password (2.0.112 H14: while the placeholder remained, the first Filebeat start gave a SASL error).
		resp.Docs.FilebeatYml = fillFilebeatPassword(resp.Docs.FilebeatYml, kafkaAuth.Password)
		resp.Docs.FilebeatYmlMongodb = fillFilebeatPassword(resp.Docs.FilebeatYmlMongodb, kafkaAuth.Password)
		resp.Docs.FilebeatYmlCouchbase = fillFilebeatPassword(resp.Docs.FilebeatYmlCouchbase, kafkaAuth.Password)
		resp.Docs.WinlogbeatYml = fillFilebeatPassword(resp.Docs.WinlogbeatYml, kafkaAuth.Password)
		for _, e := range resp.Docs.Engines {
			for _, m := range e.Methods {
				for i := range m.Variants {
					m.Variants[i].YML = fillFilebeatPassword(m.Variants[i].YML, kafkaAuth.Password)
				}
			}
		}
		fm.auditReveal(r, "success", kafkaAuth.Username)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(resp)
}

// fillFilebeatPassword: safely replaces the placeholder with the real password as a double-quoted YAML value.
func fillFilebeatPassword(yml, password string) string {
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(password)
	return strings.ReplaceAll(yml, filebeatPasswordPlaceholder, esc)
}

// auditReveal writes showing the Filebeat Kafka password (or the rejected attempt) to the self-audit; the password itself is not written.
func (fm *FilebeatManager) auditReveal(r *http.Request, outcome, username string) {
	if fm.audit == nil {
		return
	}
	fm.audit(r, AuditCatAccess, "filebeat_kafka_password_reveal", outcome, "kafka_user", username, map[string]any{"topic": filebeatTopic})
}

// FilebeatSettingsHandler GET/POST /api/v1/filebeat/settings
// The global Filebeat collection switch. The default is on; turning it off means the ingestion
// worker stops writing the filebeat-db-logs messages.
func (fm *FilebeatManager) FilebeatSettingsHandler(w http.ResponseWriter, r *http.Request) {

	switch r.Method {
	case http.MethodGet:
		enabled, err := fm.getFilebeatEnabled(r.Context())
		if err != nil {
			enabled = true
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{"enabled": enabled})

	case http.MethodPost:
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("enabled (bool) zorunlu", "enabled (bool) is required"))
			return
		}
		if err := metadata.SetFilebeatEnabled(r.Context(), fm.metaDB(), *req.Enabled); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("ayar kaydedilemedi: ", "setting could not be saved: ", err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{"enabled": *req.Enabled})

	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
	}
}

// generateFilebeatYML: the config given to the customer. dbType mongodb | couchbase |
// both; the "both" variant containing both inputs is the general document. hosts: all the brokers (filebeatKafkaHosts).
// If kafkaAuth is on the SASL/SCRAM identity is added to the output; the <FILEBEAT_PASSWORD> placeholder is written in place of the password.
func generateFilebeatYML(dbType string, hosts []string, kafkaAuth filebeatKafkaAuth) string {
	return generateFilebeatYMLTLS(dbType, hosts, kafkaAuth, false)
}

// withCloudLBNote adds the tcp_retries2 note to the filebeat.yml of a cluster behind an AWS NLB (so that even someone who only copies the file sees it).
func withCloudLBNote(yml string, cloudLB bool) string {
	if !cloudLB {
		return yml
	}
	return fmt.Sprintf("# AWS cluster behind a Network Load Balancer: on the Filebeat server set net.ipv4.tcp_retries2 = %d\n"+
		"# (/etc/sysctl.d/90-qubesight-filebeat.conf, or docker run --sysctl net.ipv4.tcp_retries2=%d for a Filebeat container). With the default 15,\n"+
		"# Filebeat notices a stopped cluster node only after ~15 minutes (sending waits, nothing is lost); with %d within half a minute.\n",
		filebeatTCPRetries, filebeatTCPRetries, filebeatTCPRetries) + yml
}

// filebeatCloseInactive is the filestream input's "close the file if there is no new line" time (Filebeat default 5m).
// 2.0.110 AWS node loss (docs/testing/2.0.111/filebeat-node-loss.md): while waiting to send (queue full) the reader stops too; after 5 min the file
// closes as "inactive" and the remaining lines of a file that is not being written are read only at the next write (1,966 lines were ~20 min late).
// The time is kept longer than the longest expected send pause (node loss, queue outage); a deleted file still closes immediately.
const filebeatCloseInactive = "2h"

var filebeatCloseInactiveBlock = fmt.Sprintf(`    # Keep the file open while sending waits (e.g. a cluster node is restarting). With Filebeat's default (5m) the last lines of a
    # file that is no longer written are read only after the next write. A removed file is still closed at once.
    close.on_state_change.inactive: %s
`, filebeatCloseInactive)

// filebeatSelfManagedInputs: ready-made COMMENTED-OUT inputs for databases on one's own server (remove the leading "# " of the one to be used). The blocks
// are those tried with Filebeat 9.5.3 in the docs/testing/2.0.114/*-self-managed.md records; add_locale in the processor list adds event.timezone to every event
// (for local-time records without a zone: MariaDB, PostgreSQL, HANA). The SQL Server/Oracle/ClickHouse files are written by the export jobs under tools/audit-export/
// and the "ndjson" parser is NOT USED (the line is read in message). SQL Server Winlogbeat (Windows) is not in this file, it is in the Winlogbeat configuration.
var filebeatSelfManagedInputs = strings.ReplaceAll(`  # ---- Your own database server (uncomment the block you need; the Kafka output below is shared) ----
  # PostgreSQL server log (a statement may span lines: a record starts with the time stamp of log_line_prefix, %t or %m):
  # - type: filestream
  #   id: postgresql-log
  #   paths: ["/var/log/postgresql/postgresql-*.log"]
  #   close.on_state_change.inactive: @CLOSE@
  #   parsers:
  #     - multiline:
  #         type: pattern
  #         pattern: '^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}'
  #         negate: true
  #         match: after
  #         timeout: 3s
  # MariaDB server_audit file:
  # - type: filestream
  #   id: mariadb-server-audit
  #   paths: ["/var/log/mysql/server_audit.log"]
  #   close.on_state_change.inactive: @CLOSE@
  # Percona Server audit_log (JSON, one object per line):
  # - type: filestream
  #   id: percona-audit-log
  #   paths: ["/var/log/mysql/audit.log"]
  #   close.on_state_change.inactive: @CLOSE@
  # Percona 8.4 / MySQL audit_log_filter (JSON array of indented records). A record STARTS with "  {" and is sent as soon as its last member closes
  # ("    }"): the server writes the record's final "  }" line without a line break until the NEXT record arrives, so a block that waited for it
  # would hold the newest record. The script adds the missing closing line; the lone "[", "]" and "  }," lines are dropped. Tested lossless
  # across Filebeat stop, restart and kill (every record's last member is the "*_data" object at four spaces).
  # - type: filestream
  #   id: mysql-audit-log-filter
  #   paths: ["/var/log/mysql/audit_filter*.log"]
  #   close.on_state_change.inactive: @CLOSE@
  #   parsers:
  #     - multiline:
  #         type: pattern
  #         pattern: '^  \{\s*$'
  #         negate: true
  #         match: after
  #         flush_pattern: '^    \},?\s*$'
  #         timeout: 30m
  #   processors:
  #     - drop_event:
  #         when:
  #           regexp:
  #             message: '^[\s\[\]{},]*$'
  #     - script:
  #         lang: javascript
  #         source: >
  #           function process(e) { var m = e.Get("message"); if (/\n    \},?\s*$/.test(m)) { e.Put("message", m.replace(/,?\s*$/, "") + "\n  }"); } }
  # SQL Server / Oracle / ClickHouse / SAP HANA: files written by the export job (tools/audit-export/<engine>/); do NOT use the ndjson parser:
  # - type: filestream
  #   id: mssql-audit-export
  #   paths: ["/var/log/qubesight/mssql-audit.jsonl"]
  #   close.on_state_change.inactive: @CLOSE@
  # - type: filestream
  #   id: oracle-audit-export
  #   paths: ["/var/log/qubesight/oracle-audit.jsonl"]   # QS_ORA_MODE=traditional writes oracle-audit-traditional.jsonl instead: ship ONE of the two
  #   close.on_state_change.inactive: @CLOSE@
  # - type: filestream
  #   id: clickhouse-audit-export
  #   paths: ["/var/log/qubesight/clickhouse-audit.jsonl"]
  #   close.on_state_change.inactive: @CLOSE@
  # - type: filestream
  #   id: hana-audit-export
  #   paths: ["/var/log/qubesight/hana-audit.jsonl"]
  #   close.on_state_change.inactive: @CLOSE@
  # SAP HANA audit trail written as CSV lines (trail type CSVTEXTFILE; needs OS access to the HANA host; a database has ONE trail type: SYSLOGPROTOCOL,
  # CSVTEXTFILE or CSTABLE). With CSTABLE (the HANA default, and the only one a RISE with SAP customer can read) use the export job above. A record starts with the time stamp.
  # If HANA writes a zone other than this host's, uncomment the "add_fields" entry at the END of the global processors list below (an
  # add_fields on this input does not work: the global add_locale runs afterwards and overwrites event.timezone).
  # - type: filestream
  #   id: sap-hana-audit
  #   paths: ["/hana/shared/<SID>/HDB<NN>/<host>/trace/DB_<SID>/*audit_trail.csv"]
  #   close.on_state_change.inactive: @CLOSE@
  #   parsers:
  #     - multiline:
  #         type: pattern
  #         pattern: '^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}'
  #         negate: true
  #         match: after
  #         timeout: 3s
`, "@CLOSE@", filebeatCloseInactive)

func filebeatMongoInput() string {
	return fmt.Sprintf(`  - type: filestream
    id: mongodb-audit
    enabled: true
    paths:
      - /var/log/mongodb/audit.json
    tags: ["mongodb"]
%s`, filebeatCloseInactiveBlock)
}

func filebeatCouchbaseInput() string {
	return fmt.Sprintf(`  - type: filestream
    id: couchbase-audit
    enabled: true
    paths:
      - /opt/couchbase/var/lib/couchbase/logs/audit.log
    tags: ["couchbase"]
%s`, filebeatCloseInactiveBlock)
}

// generateFilebeatYMLTLS is generateFilebeatYML's TLS external listener form: the ssl section trusts the install's root certificate.
func generateFilebeatYMLTLS(dbType string, hosts []string, kafkaAuth filebeatKafkaAuth, tls bool) string {
	var inputs strings.Builder
	if dbType == "mongodb" || dbType == "both" {
		inputs.WriteString(filebeatMongoInput() + "\n")
	}
	if dbType == "couchbase" || dbType == "both" {
		inputs.WriteString(filebeatCouchbaseInput() + "\n")
	}
	inputs.WriteString(filebeatSelfManagedInputs + "\n")
	return "filebeat.inputs:\n" + inputs.String() + filebeatOutputTail(hosts, kafkaAuth, tls)
}

// filebeatOutputTail: the shared part of every generated file (Kafka output, queue, global processors); inputs differ per file.
func filebeatOutputTail(hosts []string, kafkaAuth filebeatKafkaAuth, tls bool) string {
	quoted := make([]string, 0, len(hosts))
	for _, h := range hosts {
		quoted = append(quoted, fmt.Sprintf("%q", h))
	}
	// The comments of the generated file are in English (a configuration file; i18n check, 2.0.107): the commands and keys do not depend on language anyway.
	note := "# Kafka output: QubeSight Redpanda. In a cluster every broker is listed (writes continue if one fails).\n"
	authBlock := ""
	if kafkaAuth.enabled() {
		authBlock = fmt.Sprintf(`  # Authentication (SASL/SCRAM): this user may only write to the %s topic. Replace the password placeholder with the password on the
  # QubeSight Filebeat page (or use the Filebeat keystore: filebeat keystore add FILEBEAT_KAFKA_PASSWORD, then password: "${FILEBEAT_KAFKA_PASSWORD}").
  username: %q
  password: %q
  sasl.mechanism: %s
`, filebeatTopic, kafkaAuth.Username, filebeatPasswordPlaceholder, kafkaAuth.Mechanism)
	}
	if tls {
		authBlock += fmt.Sprintf(`  # TLS: the server certificate must chain to the installation's root certificate. Download it: curl -k -o %s https://<QubeSight address>:3000%s
  # Host name: the broker certificates list every address the brokers advertise (node, virtual IP / DNS name), so full verification is requested.
  # Note: Beats' Kafka output checks the certificate chain only and does not compare the host name (measured on 8.15 and 9.x); do not rely
  # on the name check. Keep the root certificate file private to this host and point only at QubeSight addresses.
  ssl.enabled: true
  ssl.verification_mode: full
  ssl.certificate_authorities: [%q]
`, filebeatCAPath, GUICAPath, filebeatCAPath)
	}
	return fmt.Sprintf(`%soutput.kafka:
  hosts: [%s]
  topic: "%s"
%s  required_acks: -1
  compression: gzip

queue.mem:
  flush.min_events: 1
  flush.timeout: 1s

processors:
  - add_host_metadata: ~
  - add_locale: ~
  # SAP HANA files only, when HANA writes a zone other than this host's: uncomment and set the zone HANA writes. It must stay AFTER add_locale.
  # - add_fields:
  #     when:
  #       contains: {log.file.path: "/hana/"}
  #     target: event
  #     fields: {timezone: "+00:00"}
`, note, strings.Join(quoted, ", "), filebeatTopic, authBlock)
}

// generateAuditInstructions gives the steps to be done on the source server in two languages (TR/EN); the command and config lines are the same in both languages.
// cloudLB: a cluster behind an AWS NLB; the tcp_retries2 step is added for the Filebeat server (filebeatCloudLBStep).
func generateAuditInstructions(dbType string, cloudLB bool) []Loc {
	steps := auditPrereqSteps(dbType)
	same := func(s string) Loc { return L(s, s) }
	steps = append(steps,
		L("filebeat.yml dosyasını kaynak sunucuda /etc/filebeat/filebeat.yml olarak kaydedin (izlemediğiniz veritabanının input bloğunu silebilirsiniz).",
			"Save filebeat.yml on the source server as /etc/filebeat/filebeat.yml (you can delete the input block of a database you do not monitor)."),
		L("Kendi sunucunuzdaki PostgreSQL, MariaDB/Percona/MySQL, SQL Server, Oracle, ClickHouse ya da SAP HANA denetim günlüğünü de göndermek için dosyadaki ilgili yorumlu girişin başındaki \"# \" işaretlerini kaldırın (kullanım kılavuzundaki motor bölümüne bakın).",
			"To also ship the audit log of your own PostgreSQL, MariaDB/Percona/MySQL, SQL Server, Oracle, ClickHouse or SAP HANA server, remove the leading \"# \" of the matching commented input in the file (see the engine section of the user guide)."),
	)
	if cloudLB {
		steps = append(steps, filebeatCloudLBStep())
	}
	steps = append(steps,
		same("systemctl enable --now filebeat"),
		L("Veri aktıkça kaynak, Filebeat sayfasındaki 'Tespit Edilen Kaynaklar' listesinde kendiliğinden görünür.",
			"Once data flows, the source appears automatically in the 'Detected sources' list on the Filebeat page."),
	)
	return steps
}

// auditPrereqSteps: the steps on the MongoDB / Couchbase server itself (turn auditing on); other engines are described in filebeatEngines.
func auditPrereqSteps(dbType string) []Loc {
	var steps []Loc
	same := func(s string) Loc { return L(s, s) }
	if dbType == "mongodb" {
		mongoConf := "\n  auditLog:\n    destination: file\n    format: JSON\n    path: /var/log/mongodb/audit.json\nsetParameter:\n  auditAuthorizationSuccess: true"
		steps = append(steps,
			L("MongoDB Enterprise 8.0 kurulu olmalı (native audit Enterprise özelliğidir).",
				"MongoDB Enterprise 8.0 must be installed (native auditing is an Enterprise feature)."),
			L("/etc/mongod.conf içine ekleyin:"+mongoConf, "Add to /etc/mongod.conf:"+mongoConf),
			same("systemctl restart mongod"),
		)
	}
	if dbType == "couchbase" {
		steps = append(steps,
			L("Couchbase Server Enterprise kurulu olmalı (audit EE özelliğidir).",
				"Couchbase Server Enterprise must be installed (auditing is an EE feature)."),
			L("Audit'i açın: /opt/couchbase/bin/couchbase-cli setting-audit -c localhost -u Administrator -p <şifre> --enable 1",
				"Enable auditing: /opt/couchbase/bin/couchbase-cli setting-audit -c localhost -u Administrator -p <password> --enable 1"),
			L("N1QL sorgularının metniyle auditlenmesi için ilgili event'ler etkin olmalı. settings/audit'te 28672+ (SELECT/INSERT/UPDATE/DELETE) event'lerinin engellenmemiş olması gerekir.",
				"N1QL queries are audited with their statement text only if the events are enabled. Events 28672+ (SELECT/INSERT/UPDATE/DELETE) must not be disabled in settings/audit."),
		)
	}
	return steps
}

// locTRs returns the Turkish forms of the bilingual texts in order.
func locTRs(in []Loc) []string {
	out := make([]string, len(in))
	for i, l := range in {
		out[i] = l.TR
	}
	return out
}
