// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"log"
	"net"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// BUILT-IN rules of the ingest policy: present in every install (PostgreSQL ingest_builtin_rules, migration 061), OFF by default, and the customer
// turns them on with one click. The matching logic is here; the on/off state and the ignored-event counter are in PostgreSQL (all workers add to the same counter).
// While a rule is on, a matching event is not written but is counted (no silent loss); failed events are not ignored by any built-in rule.
// Built-in rules are evaluated BEFORE the user policy; they are applied even if there is no user policy.

// BuiltinRuleAWSRDSAdmin: local (inside AWS) activity of rdsadmin, Amazon RDS/Aurora's own management user.
const BuiltinRuleAWSRDSAdmin = "aws_rdsadmin"

// BuiltinRuleAWSOracleRDSSec: audit-trail maintenance of Database Activity Streams by AWS's RDSSEC user on RDS for Oracle
// (DBMS_AUDIT_MGMT, every ~10 s, ~360 events per hour).
const BuiltinRuleAWSOracleRDSSec = "aws_oracle_rdssec"

// BuiltinRuleAWSSQLServerSystem: NT AUTHORITY\SYSTEM activity of AWS's management service (RdsAdminService) on RDS for SQL Server.
const BuiltinRuleAWSSQLServerSystem = "aws_sqlserver_system"

// BuiltinRuleAzurePostgresAzuresu: local monitoring sessions of azuresu, Microsoft's management user on an Azure Database for PostgreSQL flexible server
// (real Azure, 12 November 2026: ~100 pgaudit lines per minute on an idle B1ms server; pg_stat_*, WAL/slot queries, lsnmover).
const BuiltinRuleAzurePostgresAzuresu = "azure_postgres_azuresu"

// BuiltinRuleAzureSQLMIConnectivity: probes of Azure SQL Managed Instance's own network monitoring (AzureSQL-NetworkMonitoring). Real Azure
// (12 November 2026): two "LOGIN FAILED" records every 10 s from the MI's own subnet (e.g. 10.42.0.10) - the AzureSQLConnectivityChecker login and the
// identity-less "Network error code 0x2746" connection (~700 fake failed logins per hour).
const BuiltinRuleAzureSQLMIConnectivity = "azure_sqlmi_connectivity_probe"

type builtinIngestRule struct {
	ID    string
	Match func(*RawLog) bool
	// Default: the state taken when the row is added while absent. Only login_heartbeat is ON (AM5: it matches only QubeSight's own attempt).
	Default bool
}

// BuiltinIngestRuleDefault is the rule's default state (unknown ID: off).
func BuiltinIngestRuleDefault(id string) bool {
	for _, r := range builtinIngestRules {
		if r.ID == id {
			return r.Default
		}
	}
	return false
}

var builtinIngestRules = []builtinIngestRule{
	{ID: BuiltinRuleAWSRDSAdmin, Match: isAWSRDSAdminActivity},
	{ID: BuiltinRuleAWSOracleRDSSec, Match: isAWSOracleRDSSecActivity},
	{ID: BuiltinRuleAWSSQLServerSystem, Match: isAWSSQLServerSystemActivity},
	{ID: BuiltinRuleAzurePostgresAzuresu, Match: isAzurePostgresAzuresuActivity},
	{ID: BuiltinRuleAzureSQLMIConnectivity, Match: isAzureSQLMIConnectivityProbe},
	{ID: BuiltinRuleLoginHeartbeat, Match: isLoginHeartbeatRow, Default: true},
}

// sqlAuditClient: the client address at the end of SQL Server's login failure message ("... [CLIENT: 10.42.0.10]").
var sqlAuditClient = regexp.MustCompile(`\[CLIENT: ([0-9a-fA-F.:]{3,45})\]\s*$`)

func isPrivateAddr(s string) bool {
	ip := net.ParseIP(strings.TrimSpace(s))
	return ip != nil && ip.IsPrivate()
}

// isAzureSQLMIConnectivityProbe: is the event Azure SQL MI's own connectivity probe? It is the ONLY built-in match that can be ignored although it is a failed login; so
// it is kept narrow (all are required):
//   - The source product's Azure SQL audit parser (azureNative), product Azure SQL Managed Instance, action LOGIN FAILED.
//   - Either the user is EXACTLY AzureSQLConnectivityChecker, the application is EXACTLY AzureSQL-NetworkMonitoring and the client is a private (RFC 1918) address;
//   - or the user is empty, the client is "Unknown", the statement starts with "Network error code 0x2746" and the [CLIENT: ...] address at the end of the message is a private address
//     (half-open connections from the internet carry a public address and are always written).
func isAzureSQLMIConnectivityProbe(r *RawLog) bool {
	if r == nil || !r.azureNative || r.Product != "Azure SQL Managed Instance" || !strings.EqualFold(strings.TrimSpace(r.Verb), "LOGIN FAILED") {
		return false
	}
	if r.DbUser == "AzureSQLConnectivityChecker" {
		return r.SourceProgram == "AzureSQL-NetworkMonitoring" && isPrivateAddr(r.ClientIp)
	}
	if r.DbUser != "" || r.ClientIp != "Unknown" || !strings.HasPrefix(r.SqlQuery, "Network error code 0x2746 ") {
		return false
	}
	m := sqlAuditClient.FindStringSubmatch(r.SqlQuery)
	return m != nil && isPrivateAddr(m[1])
}

// isAzurePostgresAzuresuActivity: is the event local activity of azuresu, the management user of an Azure PostgreSQL flexible server?
//   - The source is the product's Azure parser (azureNative; cannot be set from the producer's payload) and the engine is PostgreSQL.
//   - The user is EXACTLY "azuresu" (Azure reserves this name). The user is known only in the recommended prefix (%t:%r:%u@%d:[%p]:); in the default prefix
//     there is no user and the rule fits no event.
//   - Client address is 127.0.0.1 / ::1 / none, the event succeeded: azuresu events from a remote address or failed ones are always written.
func isAzurePostgresAzuresuActivity(r *RawLog) bool {
	if r == nil || !r.azureNative || r.DbUser != "azuresu" || !strings.EqualFold(strings.TrimSpace(r.ServerType), "POSTGRESQL") {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Succeeded), "FALSE") || strings.TrimSpace(r.Error) != "" {
		return false
	}
	return isLoopbackOrEmptyIP(r.ClientIp)
}

// BuiltinIngestRuleIDs are the IDs of the built-in rules in the code (the API re-adds a missing row with them).
func BuiltinIngestRuleIDs() []string {
	out := make([]string, 0, len(builtinIngestRules))
	for _, r := range builtinIngestRules {
		out = append(out, r.ID)
	}
	return out
}

type builtinCounter struct {
	total   atomic.Uint64 // ignored in this process
	pending atomic.Int64  // not yet added to PostgreSQL
	last    atomic.Int64  // son yoksayma (unix ms)
}

var (
	builtinEnabled  atomic.Pointer[map[string]bool] // nil: not read yet -> defaults (only login_heartbeat on)
	builtinCounters sync.Map                        // id -> *builtinCounter
)

func builtinCounterFor(id string) *builtinCounter {
	if c, ok := builtinCounters.Load(id); ok {
		return c.(*builtinCounter)
	}
	c, _ := builtinCounters.LoadOrStore(id, &builtinCounter{})
	return c.(*builtinCounter)
}

func isLoopbackOrEmptyIP(ip string) bool {
	switch strings.TrimSpace(ip) {
	case "", "127.0.0.1", "::1":
		return true
	}
	return false
}

// isAWSRDSAdminActivity: is the event local activity of the AWS-managed rdsadmin user?
//   - The source is the product's own RDS parser (Database Activity Streams or the RDS audit line in CloudWatch; awsRDSNative cannot be set from the producer's
//     payload): an event with the name "rdsadmin" from another source never matches.
//   - The user name is EXACTLY "rdsadmin" (case-sensitive; RDS reserves this name, a customer cannot create a user with it). Another user with
//     rdsadmin in its name does not match.
//   - The session is local ([local], localhost, 127.0.0.1, ::1 or no client address): every event arriving as rdsadmin from a remote address is written.
//   - Failed events (login failure, a statement that errors) are never ignored.
func isAWSRDSAdminActivity(r *RawLog) bool {
	if r == nil || !r.awsRDSNative || r.DbUser != "rdsadmin" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Succeeded), "FALSE") || strings.TrimSpace(r.Error) != "" {
		return false
	}
	if !isLoopbackOrEmptyIP(r.ClientIp) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(r.ClientHostname)) {
	case "", "[local]", "localhost", "local machine", "127.0.0.1", "::1":
		return true
	}
	return false
}

// awsManagedLocalSuccess: is it a local (no client address or loopback), successful event coming from the product's own RDS parser?
func awsManagedLocalSuccess(r *RawLog, localHosts ...string) bool {
	if r == nil || !r.awsRDSNative {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Succeeded), "FALSE") || strings.TrimSpace(r.Error) != "" {
		return false
	}
	if !isLoopbackOrEmptyIP(r.ClientIp) {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(r.ClientHostname))
	if h == "" {
		return true
	}
	for _, l := range localHosts {
		if h == l {
			return true
		}
	}
	return false
}

// isAWSOracleRDSSecActivity: is it maintenance activity of Database Activity Streams by AWS's RDSSEC user on RDS for Oracle?
//   - The source is the product's RDS parser, the engine is Oracle.
//   - The user is EXACTLY "RDSSEC" (Oracle stores uppercase; a quoted "rdssec" or RDSSEC_APP does not match).
//   - The client program is "RDS Activity Streams" (AWS's streaming agent), the address is 127.0.0.1 / none, the event succeeded.
func isAWSOracleRDSSecActivity(r *RawLog) bool {
	if r == nil || r.DbUser != "RDSSEC" || !strings.EqualFold(strings.TrimSpace(r.ServerType), "ORACLE") {
		return false
	}
	if strings.TrimSpace(r.SourceProgram) != "RDS Activity Streams" {
		return false
	}
	return awsManagedLocalSuccess(r, "localhost", "127.0.0.1")
}

// isAWSSQLServerSystemActivity: is it local NT AUTHORITY\SYSTEM activity of AWS's management service (RdsAdminService) on RDS for SQL Server?
//   - The source is the product's RDS parser, the engine is SQL Server; the user is NT AUTHORITY\SYSTEM (a Windows name, case-insensitive);
//     the program is EXACTLY RdsAdminService; the client is "local machine" or none; the event succeeded.
//   - Events that touch the audit configuration (SERVER AUDIT, AUDIT SPECIFICATION; e.g. ALTER SERVER AUDIT ... STATE = OFF) are always written even when the rule is
//     on: the record of switching auditing off must not be lost.
func isAWSSQLServerSystemActivity(r *RawLog) bool {
	if r == nil || !strings.EqualFold(strings.TrimSpace(r.DbUser), `NT AUTHORITY\SYSTEM`) || !strings.EqualFold(strings.TrimSpace(r.ServerType), "MS SQL SERVER") {
		return false
	}
	if strings.TrimSpace(r.SourceProgram) != "RdsAdminService" {
		return false
	}
	if touchesAuditConfig(r) {
		return false
	}
	return awsManagedLocalSuccess(r, "local machine", "localhost", "127.0.0.1")
}

func touchesAuditConfig(r *RawLog) bool {
	for _, f := range []string{r.Category, r.ObjectType} {
		if strings.Contains(strings.ToUpper(f), "AUDIT") {
			return true
		}
	}
	q := strings.ToUpper(r.SqlQuery)
	return strings.Contains(q, "SERVER AUDIT") || strings.Contains(q, "AUDIT SPECIFICATION")
}

// applyBuiltinIngestRules marks events that match the enabled built-in rules as ignored and counts them. A retry of the same batch
// does not count again (the mark stays on the row).
func applyBuiltinIngestRules(batch []RawLog) {
	en := builtinEnabled.Load()
	if en == nil {
		// The state has not been read yet: defaults apply (only login_heartbeat is on; QubeSight's own attempt is not written as an event at startup either).
		d := map[string]bool{}
		for _, r := range builtinIngestRules {
			if r.Default {
				d[r.ID] = true
			}
		}
		en = &d
	}
	if len(*en) == 0 {
		return
	}
	for i := range batch {
		r := &batch[i]
		if r.Ignored {
			continue
		}
		for _, rule := range builtinIngestRules {
			if !(*en)[rule.ID] || !rule.Match(r) {
				continue
			}
			r.Ignored = true
			c := builtinCounterFor(rule.ID)
			c.total.Add(1)
			c.pending.Add(1)
			c.last.Store(time.Now().UnixMilli())
			countDrop(DropKindBuiltin, rule.ID, 1)
			break
		}
	}
}

// refreshBuiltinIngestRules reads the on/off state and adds the pending counters to PostgreSQL. If it cannot be read the previous state stays
// (if it was never read, all are off: everything is written).
func refreshBuiltinIngestRules(ctx context.Context, dbx *sql.DB) {
	if dbx == nil {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ensureBuiltinIngestRows(qctx, dbx)
	rows, err := dbx.QueryContext(qctx, `SELECT id, enabled FROM ingest_builtin_rules`)
	if err != nil {
		log.Printf("[ingest-builtin] could not read the built-in rules (the previous state stays in effect): %v", err)
	} else {
		en := map[string]bool{}
		ok := true
		for rows.Next() {
			var id string
			var on bool
			if err := rows.Scan(&id, &on); err != nil {
				ok = false
				break
			}
			if on {
				en[id] = true
			}
		}
		if rows.Err() != nil {
			ok = false
		}
		rows.Close()
		if ok {
			prev := builtinEnabled.Load()
			if prev == nil || !sameBoolSet(*prev, en) {
				log.Printf("[ingest-builtin] built-in rules that are on: %v", keysOf(en))
			}
			builtinEnabled.Store(&en)
		}
	}
	flushBuiltinCounters(qctx, dbx)
}

// ensureBuiltinIngestRows adds the row of every built-in rule in the code with its default state (OFF except login_heartbeat); it does not touch the choice of an existing one.
func ensureBuiltinIngestRows(ctx context.Context, dbx *sql.DB) {
	for _, r := range builtinIngestRules {
		_, _ = dbx.ExecContext(ctx, `INSERT INTO ingest_builtin_rules (id, enabled) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, r.ID, r.Default)
	}
}

func flushBuiltinCounters(ctx context.Context, dbx *sql.DB) {
	builtinCounters.Range(func(k, v any) bool {
		c := v.(*builtinCounter)
		n := c.pending.Swap(0)
		if n == 0 {
			return true
		}
		last := time.UnixMilli(c.last.Load()).UTC()
		if _, err := dbx.ExecContext(ctx, `UPDATE ingest_builtin_rules SET ignored_total = ignored_total + $2,
			last_ignored_at = GREATEST(COALESCE(last_ignored_at, $3), $3) WHERE id = $1`, k.(string), n, last); err != nil {
			c.pending.Add(n) // retried in the next round
			log.Printf("[ingest-builtin] could not write the counter (%s, %d): %v", k, n, err)
		}
		return true
	})
}

// BuiltinIngestStats is the built-in rule state in this process for the worker status endpoint.
func BuiltinIngestStats() map[string]any {
	out := map[string]any{}
	en := builtinEnabled.Load()
	for _, r := range builtinIngestRules {
		c := builtinCounterFor(r.ID)
		out[r.ID] = map[string]any{"enabled": en != nil && (*en)[r.ID], "ignored_since_start": c.total.Load()}
	}
	return out
}

func sameBoolSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
