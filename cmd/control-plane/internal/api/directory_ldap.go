// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Account directory <-> LDAP (2.0.121): bulk "Search in LDAP" for "Unmapped accounts" (preview -> approve -> save) and "Refresh from LDAP" for an LDAP-sourced entry.
// The searches are bounded (see internal/ldaplookup: timeout, budget, at most 25 searches) and no raw directory error is returned anywhere.
// The saved person information comes NOT from the client but from the fresh search the server makes at approval time.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/directory"
	"github.com/qubesight/control-plane/internal/identnorm"
	"github.com/qubesight/control-plane/internal/ldaplookup"
)

// ldapBulkMax: the most accounts that can be listed in a single request (the searches are also bounded by ldaplookup.DefaultCap).
const ldapBulkMax = 50

// ldapBulkItem is a row of the preview/apply table.
type ldapBulkItem struct {
	Account     string `json:"account"`
	Found       bool   `json:"found"`
	Reason      string `json:"reason,omitempty"` // if not Found, the ldap_* reason, or already_mapped
	Lookup      string `json:"lookup,omitempty"`
	Name        string `json:"name,omitempty"`
	Mail        string `json:"mail,omitempty"`
	Department  string `json:"department,omitempty"`
	ManagerName string `json:"manager_name,omitempty"`
	ManagerMail string `json:"manager_mail,omitempty"`
	Saved       bool   `json:"saved,omitempty"`
}

type ldapBulkResult struct {
	Items       []ldapBulkItem `json:"items"`
	Looked      int            `json:"looked"`
	Found       int            `json:"found"`
	Capped      int            `json:"capped"`
	OutOfBudget int            `json:"out_of_budget"`
	Unreachable int            `json:"unreachable"`
	Cap         int            `json:"cap"`
	Saved       int            `json:"saved,omitempty"`
}

// buildLDAPBulk searches the accounts and builds the table (pure logic: no store and no HTTP). mapped: accounts that already have a mapping (lower case), they are not searched.
func buildLDAPBulk(ctx context.Context, k *ldaplookup.Looker, accounts []string, mapped map[string]bool) ldapBulkResult {
	var todo []string
	seen := map[string]bool{}
	for _, a := range accounts {
		a = strings.TrimSpace(a)
		if a == "" || seen[strings.ToLower(a)] || len(a) > 255 {
			continue
		}
		seen[strings.ToLower(a)] = true
		todo = append(todo, a)
	}
	res := ldapBulkResult{Items: []ldapBulkItem{}, Cap: k.Limits.Cap}
	var ask []string
	for _, a := range todo {
		if !mapped[strings.ToLower(a)] {
			ask = append(ask, a)
		}
	}
	b := k.LookupMany(ctx, ask)
	byAcc := map[string]ldaplookup.Outcome{}
	for _, o := range b.Outcomes {
		byAcc[strings.ToLower(o.Account)] = o
	}
	res.Looked, res.Capped, res.OutOfBudget, res.Unreachable = b.Looked, b.Capped, b.OutOfBudget, b.Unreachable
	for _, a := range todo {
		it := ldapBulkItem{Account: a}
		if mapped[strings.ToLower(a)] {
			it.Reason = "already_mapped"
			res.Items = append(res.Items, it)
			continue
		}
		o := byAcc[strings.ToLower(a)]
		it.Lookup, it.Reason = o.Lookup, o.Reason
		if o.Person != nil {
			it.Name, it.Mail, it.Department, it.ManagerName, it.ManagerMail = o.Person.Name, o.Person.Mail, o.Person.Department, o.Person.ManagerName, o.Person.ManagerMail
		}
		if o.Found() {
			it.Found = true
			res.Found++
		}
		res.Items = append(res.Items, it)
	}
	return res
}

// refreshOutcome is the decision of the refresh from LDAP.
type refreshOutcome struct {
	State   string            // ok | not_found | no_mail | ambiguous
	Updated directory.Account // the new content when State == ok
	Changed []string          // changed fields
}

// decideRefresh compares the record with the fresh search result. If found, LDAP's FILLED fields are written (an empty field does not delete the existing value: if the manager
// could not be read the old manager stays); if not found/no e-mail/ambiguous the entry does NOT CHANGE, it is only marked (the person may have left, it is not deleted).
func decideRefresh(cur directory.Account, o ldaplookup.Outcome) (refreshOutcome, bool) {
	switch o.Reason {
	case "":
	case ldaplookup.ReasonNotFound:
		return refreshOutcome{State: "not_found"}, true
	case ldaplookup.ReasonNoMail:
		return refreshOutcome{State: "no_mail"}, true
	case ldaplookup.ReasonAmbiguous:
		return refreshOutcome{State: "ambiguous"}, true
	default:
		return refreshOutcome{}, false // unreachable / budget: the state does not change
	}
	n := cur
	var ch []string
	set := func(field string, dst *string, v string) {
		if v = strings.TrimSpace(v); v != "" && v != *dst {
			*dst = v
			ch = append(ch, field)
		}
	}
	set("name", &n.Name, o.Person.Name)
	set("mail", &n.Mail, o.Person.Mail)
	set("department", &n.Department, o.Person.Department)
	set("manager_name", &n.ManagerName, o.Person.ManagerName)
	set("manager_mail", &n.ManagerMail, o.Person.ManagerMail)
	n.Source = directory.SourceLDAP
	return refreshOutcome{State: "ok", Updated: n, Changed: ch}, true
}

func (a *Assurance) dirNormRule(ctx context.Context) identnorm.Rule {
	if a.Directory != nil && a.Directory.Norm != nil {
		return a.Directory.Norm(ctx)
	}
	return identnorm.Rule{}
}

func (a *Assurance) registerDirectoryLDAPRoutes(mux *http.ServeMux, id func(http.HandlerFunc) http.HandlerFunc) {
	// Bulk search: apply=false is a preview, apply=true saves those found with source "ldap" (with a fresh search).
	mux.HandleFunc("POST /api/v1/assurance/identity/directory/ldap-bulk", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		var in struct {
			Accounts []string `json:"accounts"`
			Apply    bool     `json:"apply"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if len(in.Accounts) == 0 || len(in.Accounts) > ldapBulkMax {
			writeJSONErrorLoc(w, http.StatusBadRequest, Lf("1 ile %d arasında hesap verin", "give between 1 and %d accounts", ldapBulkMax))
			return
		}
		k, on := a.newLDAPLooker(a.dirNormRule(r.Context()))
		if !on {
			writeJSONErrorLoc(w, http.StatusConflict, L("LDAP yapılandırılmamış", "LDAP is not configured"))
			return
		}
		k.Cache = nil // a deliberate action: a fresh search, not from the cache
		mapped, err := a.Directory.MappedUsers(r.Context())
		if err != nil {
			writeDirErr(w, err)
			return
		}
		res := buildLDAPBulk(r.Context(), k, in.Accounts, mapped)
		if in.Apply {
			for i := range res.Items {
				it := &res.Items[i]
				if !it.Found {
					continue
				}
				acc, err := a.Directory.Create(r.Context(), directory.Account{DBUser: it.Account, Name: it.Name, Mail: it.Mail, Department: it.Department,
					ManagerName: it.ManagerName, ManagerMail: it.ManagerMail, Kind: directory.KindPerson, Source: directory.SourceLDAP}, u.Username)
				if err != nil {
					it.Found, it.Reason = false, "save_failed"
					if errors.Is(err, directory.ErrDuplicate) {
						it.Reason = "already_mapped"
					}
					continue
				}
				it.Saved = true
				res.Saved++
				a.auditReq(r, AuditCatAccount, "directory_account_create", "success", "directory_account", strconv.FormatInt(acc.ID, 10),
					map[string]any{"db_user": acc.DBUser, "kind": acc.Kind, "source": acc.Source, "via": "ldap_bulk"})
			}
			a.auditReq(r, AuditCatAccount, "directory_ldap_bulk", "success", "directory_account", "ldap_bulk",
				map[string]any{"requested": len(in.Accounts), "looked": res.Looked, "saved": res.Saved, "capped": res.Capped})
		}
		noStore(w)
		writeJSON(w, http.StatusOK, res)
	}))

	// Refresh from LDAP: only an entry whose source is ldap.
	mux.HandleFunc("POST /api/v1/assurance/identity/directory/accounts/{id}/ldap-refresh", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		rid, ok := dirAccountID(w, r)
		if !ok {
			return
		}
		cur, err := a.Directory.Get(r.Context(), rid)
		if err != nil {
			writeDirErr(w, err)
			return
		}
		if cur.Source != directory.SourceLDAP {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("Yalnız LDAP kaynaklı girdi LDAP'tan yenilenir", "Only an entry whose source is LDAP can be refreshed from LDAP"))
			return
		}
		k, on := a.newLDAPLooker(a.dirNormRule(r.Context()))
		if !on {
			writeJSONErrorLoc(w, http.StatusConflict, L("LDAP yapılandırılmamış", "LDAP is not configured"))
			return
		}
		k.Cache = nil
		o := k.LookupMany(r.Context(), []string{cur.DBUser}).Outcomes[0]
		dec, decided := decideRefresh(cur, o)
		if !decided {
			a.auditReq(r, AuditCatAccount, "directory_ldap_refresh", "failure", "directory_account", strconv.FormatInt(rid, 10), map[string]any{"reason": o.Reason})
			writeJSONErrorLoc(w, http.StatusBadGateway, L("Dizine şu an ulaşılamadı; girdi değişmedi", "The directory could not be reached right now; the entry was not changed"))
			return
		}
		out := cur
		if dec.State == "ok" && len(dec.Changed) > 0 {
			if out, err = a.Directory.Update(r.Context(), rid, dec.Updated, u.Username); err != nil {
				writeDirErr(w, err)
				return
			}
		}
		if err := a.Directory.SetSourceState(r.Context(), rid, dec.State); err != nil {
			writeDirErr(w, err)
			return
		}
		out.SourceState = dec.State
		a.auditReq(r, AuditCatAccount, "directory_ldap_refresh", "success", "directory_account", strconv.FormatInt(rid, 10),
			map[string]any{"db_user": cur.DBUser, "state": dec.State, "changed": dec.Changed})
		noStore(w)
		writeJSON(w, http.StatusOK, map[string]any{"entry": out, "state": dec.State, "changed": dec.Changed})
	}))
}
