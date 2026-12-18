// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Account directory (2.0.119, Identity and Access -> Account directory; Community, capability identity): the database account -> real person mapping.
// The resolution contract is in internal/directory (Resolver); this file is only the management endpoints. The paths are under /api/v1/assurance/identity/:
// the access_manager role can access only this prefix and the account management endpoints (separation of duties), the directory is its job.
//
// Roles: read admin, access_manager, auditor; write (add, change, delete, import) admin and access_manager. "Unmapped accounts" reads from the activity
// log (data read): it is closed to access_manager. Every state change is written to the audit log with the account category.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/directory"
	"github.com/qubesight/control-plane/internal/identnorm"
)

var (
	directoryReaderRoles   = []auth.Role{auth.RoleAdmin, auth.RoleAccessManager, auth.RoleAuditor}
	directoryWriterRoles   = []auth.Role{auth.RoleAdmin, auth.RoleAccessManager}
	directoryUnmappedRoles = []auth.Role{auth.RoleAdmin, auth.RoleAuditor}
)

const unmappedDays = 7

// DirectoryResolver is the resolver that person tickets and alarm features hold (cannot be nil: if the store is not ready the calls return ErrNoDB).
func (a *Assurance) DirectoryResolver() directory.Resolver { return a.Directory }

func writeDirErr(w http.ResponseWriter, err error) {
	var ve *directory.ValidationError
	switch {
	case errors.As(err, &ve):
		body := map[string]any{"status": "failed", "error": ve.TR, "detail": ve.TR, "error_en": ve.EN, "detail_en": ve.EN, "field": ve.Field}
		writeJSON(w, http.StatusBadRequest, body)
	case errors.Is(err, directory.ErrDuplicate):
		writeJSONErrorLoc(w, http.StatusConflict, L("Bu hesap ve kapsam için zaten bir kayıt var", "A record for this account and scope already exists"))
	case errors.Is(err, directory.ErrNotFound):
		writeJSONErrorLoc(w, http.StatusNotFound, L("kayıt bulunamadı", "record not found"))
	case errors.Is(err, directory.ErrNoDB):
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoDB)
	default:
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
	}
}

func dirAccountID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz kayıt kimliği", "invalid record id"))
		return 0, false
	}
	return id, true
}

// directoryAccountInput is the add/update body.
type directoryAccountInput struct {
	DBUser      string `json:"db_user"`
	Server      string `json:"server"`
	DBType      string `json:"db_type"`
	ClientIP    string `json:"client_ip"`
	Name        string `json:"name"`
	Mail        string `json:"mail"`
	Department  string `json:"department"`
	ManagerName string `json:"manager_name"`
	ManagerMail string `json:"manager_mail"`
	Note        string `json:"note"`
	Kind        string `json:"kind"`
	Source      string `json:"source"` // manual (default) | ldap (when "Suggest from LDAP" is accepted)
}

func (in directoryAccountInput) account() directory.Account {
	src := in.Source
	if src != directory.SourceLDAP {
		src = directory.SourceManual
	}
	return directory.Account{DBUser: in.DBUser, Server: in.Server, DBType: in.DBType, ClientIP: in.ClientIP, Name: in.Name, Mail: in.Mail, Department: in.Department,
		ManagerName: in.ManagerName, ManagerMail: in.ManagerMail, Note: in.Note, Kind: in.Kind, Source: src}
}

func (a *Assurance) ldapForDirectory() (auth.LDAPConfig, bool) {
	if a.Identity == nil || a.Identity.store == nil {
		return auth.LDAPConfig{}, false
	}
	c := a.Identity.store.LDAPConfig()
	return c, c.Enabled && strings.TrimSpace(c.URL) != ""
}

// directoryUnmapped gives, with their event counts, the accounts seen in the activity log in the last unmappedDays days that have no rule at all in the directory.
type directoryUnmapped struct {
	Account  string    `json:"account"`
	Events   int64     `json:"events"`
	LastSeen time.Time `json:"last_seen"`
	Servers  []string  `json:"servers"`
}

// unmappedScanLimit: the most accounts scanned from the activity store (descending by event count).
const unmappedScanLimit = 2000

// selectUnmapped searches the list ordered by event count (in the account or server name, case-insensitive), and applies page and page size.
// total: the number of accounts matching the search (including those outside the page).
func selectUnmapped(all []directoryUnmapped, q string, offset, limit int) (items []directoryUnmapped, total int) {
	q = strings.ToLower(strings.TrimSpace(q))
	match := all
	if q != "" {
		match = make([]directoryUnmapped, 0, len(all))
		for _, u := range all {
			hit := strings.Contains(strings.ToLower(u.Account), q)
			for _, sv := range u.Servers {
				hit = hit || strings.Contains(strings.ToLower(sv), q)
			}
			if hit {
				match = append(match, u)
			}
		}
	}
	sort.SliceStable(match, func(i, j int) bool { return match[i].Events > match[j].Events })
	total = len(match)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := offset + limit
	if limit <= 0 || end > total {
		end = total
	}
	return append([]directoryUnmapped{}, match[offset:end]...), total
}

// unmappedAccounts gives ALL the unmapped accounts (among at most unmappedScanLimit scanned accounts) descending by event count; paging is in selectUnmapped.
func (a *Assurance) unmappedAccounts(ctx context.Context, mapped map[string]bool) (items []directoryUnmapped, err error) {
	if !a.chReady() {
		return nil, errAssistantNoCH
	}
	// Those that produce the most events first; when the mapped ones are filtered out, up to the limit remain (the first 2000 accounts are scanned).
	q := fmt.Sprintf(`SELECT db_user, count() AS n, max(sql_timestamp) AS last, groupUniqArray(3)(server_ip) FROM global_db_activity_logs
 PREWHERE sql_timestamp >= now() - INTERVAL %d DAY WHERE db_user != '' GROUP BY db_user ORDER BY n DESC LIMIT %d`, unmappedDays, unmappedScanLimit)
	rows, err := a.GM.Repo.Conn.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items = []directoryUnmapped{}
	for rows.Next() {
		var u directoryUnmapped
		var n uint64
		if err := rows.Scan(&u.Account, &n, &u.LastSeen, &u.Servers); err != nil {
			return nil, err
		}
		if mapped[strings.ToLower(strings.TrimSpace(u.Account))] {
			continue
		}
		u.Events = int64(n)
		u.LastSeen = u.LastSeen.UTC()
		srv := u.Servers[:0]
		for _, sv := range u.Servers {
			if strings.TrimSpace(sv) != "" { // an empty server name must not appear empty in the list
				srv = append(srv, sv)
			}
		}
		u.Servers = srv
		items = append(items, u)
	}
	return items, rows.Err()
}

// RegisterDirectoryRoutes is the account directory endpoints (OpenAPI: 43-directory.yaml).
func (a *Assurance) RegisterDirectoryRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	if a.capReg == nil {
		a.capReg = reg // the scheduler (database sources) looks at the same capability record
	}
	id := func(h http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(reg, capabilities.CapIdentity, func(w http.ResponseWriter, r *http.Request) {
			if a.Directory == nil {
				writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoDB)
				return
			}
			h(w, r)
		})
	}

	a.registerDirectoryLDAPRoutes(mux, id)
	a.registerDirectoryDBSyncRoutes(mux, id)
	a.registerServiceMarkRoutes(mux, id) // 2.0.139 assurance chain: the application account marker from the alarm/ticket/mapping row

	mux.HandleFunc("GET /api/v1/assurance/identity/directory/accounts", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryReaderRoles...); !ok {
			return
		}
		q := r.URL.Query()
		items, total, err := a.Directory.List(r.Context(), directory.ListFilter{Q: q.Get("q"), Kind: q.Get("kind"), Source: q.Get("source"),
			Limit: queryInt(r, "limit", 100), Offset: queryInt(r, "offset", 0)})
		if err != nil {
			writeDirErr(w, err)
			return
		}
		_, ldapOn := a.ldapForDirectory()
		noStore(w)
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "ldap_available": ldapOn, "db_sources": a.dbSourceNames(r.Context())})
	}))

	mux.HandleFunc("POST /api/v1/assurance/identity/directory/accounts", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		var in directoryAccountInput
		if !decodeJSON(w, r, &in) {
			return
		}
		acc, err := a.Directory.Create(r.Context(), in.account(), u.Username)
		if err != nil {
			a.auditReq(r, AuditCatAccount, "directory_account_create", "failure", "directory_account", in.DBUser, map[string]any{"reason": err.Error()})
			writeDirErr(w, err)
			return
		}
		a.auditReq(r, AuditCatAccount, "directory_account_create", "success", "directory_account", strconv.FormatInt(acc.ID, 10),
			map[string]any{"db_user": acc.DBUser, "server": acc.Server, "client_ip": acc.ClientIP, "kind": acc.Kind, "source": acc.Source})
		writeJSON(w, http.StatusCreated, acc)
	}))

	mux.HandleFunc("PUT /api/v1/assurance/identity/directory/accounts/{id}", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		rid, ok := dirAccountID(w, r)
		if !ok {
			return
		}
		var in directoryAccountInput
		if !decodeJSON(w, r, &in) {
			return
		}
		acc, err := a.Directory.Update(r.Context(), rid, in.account(), u.Username)
		if err != nil {
			a.auditReq(r, AuditCatAccount, "directory_account_update", "failure", "directory_account", strconv.FormatInt(rid, 10), map[string]any{"reason": err.Error()})
			writeDirErr(w, err)
			return
		}
		a.auditReq(r, AuditCatAccount, "directory_account_update", "success", "directory_account", strconv.FormatInt(rid, 10),
			map[string]any{"db_user": acc.DBUser, "server": acc.Server, "client_ip": acc.ClientIP, "kind": acc.Kind, "source": acc.Source})
		writeJSON(w, http.StatusOK, acc)
	}))

	mux.HandleFunc("DELETE /api/v1/assurance/identity/directory/accounts/{id}", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		rid, ok := dirAccountID(w, r)
		if !ok {
			return
		}
		old, err := a.Directory.Delete(r.Context(), rid, u.Username)
		if err != nil {
			a.auditReq(r, AuditCatAccount, "directory_account_delete", "failure", "directory_account", strconv.FormatInt(rid, 10), map[string]any{"reason": err.Error()})
			writeDirErr(w, err)
			return
		}
		a.auditReq(r, AuditCatAccount, "directory_account_delete", "success", "directory_account", strconv.FormatInt(rid, 10),
			map[string]any{"db_user": old.DBUser, "server": old.Server, "client_ip": old.ClientIP, "kind": old.Kind})
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "id": rid})
	}))

	mux.HandleFunc("POST /api/v1/assurance/identity/directory/accounts/import", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		var in struct {
			CSV   string `json:"csv"`
			Apply bool   `json:"apply"`
		}
		if !decodeJSONLarge(w, r, &in) {
			return
		}
		rows, err := directory.ParseCSV([]byte(in.CSV))
		if err != nil {
			writeDirErr(w, err)
			return
		}
		existing, err := a.Directory.Existing(r.Context())
		if err != nil {
			writeDirErr(w, err)
			return
		}
		plan, sum := directory.PlanImport(rows, existing)
		resp := map[string]any{"rows": plan, "summary": sum, "applied": false}
		if in.Apply {
			valid := directory.ValidAccounts(plan)
			if len(valid) == 0 {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("İçe aktarılacak geçerli satır yok", "There are no valid rows to import"))
				return
			}
			out, err := a.Directory.ApplyImport(r.Context(), valid, u.Username)
			if err != nil {
				a.auditReq(r, AuditCatAccount, "directory_import", "failure", "directory_account", "csv", map[string]any{"reason": err.Error()})
				writeDirErr(w, err)
				return
			}
			a.auditReq(r, AuditCatAccount, "directory_import", "success", "directory_account", "csv",
				map[string]any{"created": out.Created, "updated": out.Updated, "unchanged": out.Unchanged, "skipped_errors": sum.Errors})
			resp["applied"], resp["result"] = true, out
		}
		noStore(w)
		writeJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET /api/v1/assurance/identity/directory/accounts/export", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryReaderRoles...); !ok {
			return
		}
		all, err := a.Directory.All(r.Context())
		if err != nil {
			writeDirErr(w, err)
			return
		}
		a.auditReq(r, AuditCatExport, "directory_export", "success", "directory_account", "csv", map[string]any{"rows": len(all)})
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="account-directory.csv"`)
		noStore(w)
		_ = directory.WriteCSV(w, all)
	}))

	mux.HandleFunc("GET /api/v1/assurance/identity/directory/accounts/template", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryReaderRoles...); !ok {
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="people-list-template.csv"`)
		noStore(w)
		_, _ = w.Write(append([]byte("\xef\xbb\xbf"), directory.PeopleTemplateCSV...))
	}))

	mux.HandleFunc("GET /api/v1/assurance/identity/directory/unmapped", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryUnmappedRoles...); !ok {
			return
		}
		mapped, err := a.Directory.MappedUsers(r.Context())
		if err != nil {
			writeDirErr(w, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		all, err := a.unmappedAccounts(ctx, mapped)
		if err != nil {
			if errors.Is(err, errAssistantNoCH) {
				// No activity store: the list is empty, the screen shows this as an empty state, not an error.
				writeJSON(w, http.StatusOK, map[string]any{"items": []directoryUnmapped{}, "total": 0, "days": unmappedDays, "activity_available": false})
				return
			}
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		items, total := selectUnmapped(all, r.URL.Query().Get("q"), queryInt(r, "offset", 0), clampInt(queryInt(r, "limit", 50), 1, 500))
		noStore(w)
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "all": len(all), "days": unmappedDays, "activity_available": true})
	}))

	mux.HandleFunc("GET /api/v1/assurance/identity/directory/ldap-suggest", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryWriterRoles...); !ok {
			return
		}
		cfg, on := a.ldapForDirectory()
		if !on {
			writeJSONErrorLoc(w, http.StatusConflict, L("LDAP yapılandırılmamış", "LDAP is not configured"))
			return
		}
		name := strings.TrimSpace(r.URL.Query().Get("account"))
		if name == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("hesap adı gerekli", "the account name is required"))
			return
		}
		var p *auth.LDAPPerson
		var err error = auth.ErrLDAPNotFound
		var rule identnorm.Rule
		if a.Directory != nil && a.Directory.Norm != nil {
			rule = a.Directory.Norm(r.Context())
		}
		for _, f := range identnorm.Forms(name, rule) { // first as is, then the normalised forms
			if p, err = cfg.LookupPerson(f); !errors.Is(err, auth.ErrLDAPNotFound) {
				break
			}
		}
		writeLDAPSuggest(w, p, err)
	}))
}

// writeLDAPSuggest writes the result of the "Suggest from LDAP" search. The raw directory error (server name, port, driver text) does not go to the user:
// it is written only to the server log.
func writeLDAPSuggest(w http.ResponseWriter, p *auth.LDAPPerson, err error) {
	switch {
	case err == nil:
		noStore(w)
		writeJSON(w, http.StatusOK, p)
	case errors.Is(err, auth.ErrLDAPInvalid):
		writeJSONErrorLoc(w, http.StatusNotFound, L("Bu hesap dizinde bulunamadı (ya da birden fazla eşleşti)", "This account was not found in the directory (or matched more than one entry)"))
	default:
		log.Printf("directory ldap-suggest: lookup failed: %v", err)
		writeJSONErrorLoc(w, http.StatusBadGateway, ldapSuggestUnreachable)
	}
}

// ldapSuggestUnreachable is the clean bilingual sentence returned when "Suggest from LDAP" cannot reach the directory (the same wording as the plan, bulk search and refresh:
// it contains no host, port or driver text).
var ldapSuggestUnreachable = L("Dizine şu an ulaşılamadı; biraz sonra yeniden deneyin", "The directory could not be reached right now; try again in a moment")

func clampInt(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

// decodeJSONLarge is decodeJSON raised to 4 MB, for CSV bodies.
func decodeJSONLarge(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, directory.MaxCSVBytes+(64<<10))).Decode(v); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
		return false
	}
	return true
}
