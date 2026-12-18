// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/auth"
)

// Sensitive data group HTTP endpoints (/api/v1/assurance/groups). Read: admin, auditor, analyst, DBA; write: admin. Every write is recorded in the self-audit
// in the "sensitive" category; membership changes are also in the group history.

var groupReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAuditor, auth.RoleAnalyst, auth.RoleDBA}

func (a *Assurance) groupSvc(w http.ResponseWriter) *SensitiveService {
	if a.Sensitive == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("hassas veri hizmeti hazır değil", "the sensitive-data service is not ready"))
		return nil
	}
	return a.Sensitive
}

func groupIDFrom(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz grup kimliği", "invalid group id"))
		return 0, false
	}
	return id, true
}

func groupErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errGroupNotFound), errors.Is(err, sql.ErrNoRows):
		writeJSONErrorLoc(w, http.StatusNotFound, L("grup bulunamadı", "group not found"))
	case errors.Is(err, errGroupBuiltin):
		writeJSONErrorLoc(w, http.StatusConflict, L("hazır grup değiştirilemez ya da silinemez; kendi grubunuzu oluşturun", "a built-in group cannot be changed or deleted; create your own group"))
	case errors.Is(err, errGroupNotStat):
		writeJSONErrorLoc(w, http.StatusConflict, L("dinamik grubun üyeleri kuraldan gelir; nesneyi kuraldan bağımsız tutmak için \"Elle ekle (sabitle)\" kullanın",
			"a dynamic group's members come from its rule; use \"Add by hand (pin)\" to keep an object regardless of the rule"))
	case errors.Is(err, errGroupNotDyn):
		writeJSONErrorLoc(w, http.StatusConflict, L("statik grubun üyeleri zaten elle yönetilir; sabitleme yalnız dinamik gruplarda", "a static group's members are managed by hand already; pinning is for dynamic groups only"))
	case errors.Is(err, errSensitiveNoDB):
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
	default:
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
	}
}

// rulesUsingGroups: group id -> names of the alarm rules that use it as scope.
func (a *Assurance) rulesUsingGroups(r *http.Request) map[int64][]string {
	out := map[int64][]string{}
	if a.Alerts == nil {
		return out
	}
	rules, err := a.Alerts.ListRules(r.Context())
	if err != nil {
		return out
	}
	for _, rule := range rules {
		for _, id := range parseGroupIDs(rule.Params) {
			name := rule.Name
			if name == "" {
				name = rule.ID
			}
			out[id] = append(out[id], name)
		}
	}
	return out
}

func (a *Assurance) handleGroupsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, groupReaderRoles...); !ok {
		return
	}
	svc := a.groupSvc(w)
	if svc == nil {
		return
	}
	if err := svc.EnsureBuiltinGroups(r.Context()); err != nil {
		groupErr(w, err)
		return
	}
	list, err := svc.ListGroups(r.Context(), a.rulesUsingGroups(r))
	if err != nil {
		groupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": list})
}

func (a *Assurance) handleGroupGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, groupReaderRoles...); !ok {
		return
	}
	svc := a.groupSvc(w)
	if svc == nil {
		return
	}
	id, ok := groupIDFrom(w, r)
	if !ok {
		return
	}
	g, err := svc.GetGroup(r.Context(), id)
	if err != nil {
		groupErr(w, err)
		return
	}
	if u := a.rulesUsingGroups(r)[id]; len(u) > 0 {
		g.UsedBy = u
	}
	q := r.URL.Query()
	members, total, err := svc.GroupMembersQ(r.Context(), id, GroupMemberQuery{Q: q.Get("q"), OnlyNew: q.Get("new") == "1" || q.Get("new") == "true",
		OnlyPinned: q.Get("pinned") == "1" || q.Get("pinned") == "true", Limit: queryInt(r, "limit", 200), Offset: queryInt(r, "offset", 0)})
	if err != nil {
		groupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"group": g, "members": members, "total": total})
}

func (a *Assurance) handleGroupCreate(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	svc := a.groupSvc(w)
	if svc == nil {
		return
	}
	var in GroupInput
	if !decodeJSON(w, r, &in) {
		return
	}
	g, err := svc.CreateGroup(r.Context(), in, u.Username)
	if err != nil {
		groupErr(w, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "sensitive_group_created", "success", "group", strconv.FormatInt(g.ID, 10), map[string]any{"name": g.Name, "kind": g.Kind, "rule": g.Rule})
	writeJSON(w, http.StatusOK, g)
}

func (a *Assurance) handleGroupUpdate(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	svc := a.groupSvc(w)
	if svc == nil {
		return
	}
	id, ok := groupIDFrom(w, r)
	if !ok {
		return
	}
	var in GroupInput
	if !decodeJSON(w, r, &in) {
		return
	}
	g, err := svc.UpdateGroup(r.Context(), id, in, u.Username)
	if err != nil {
		groupErr(w, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "sensitive_group_updated", "success", "group", strconv.FormatInt(id, 10), map[string]any{"name": g.Name, "rule": g.Rule})
	writeJSON(w, http.StatusOK, g)
}

func (a *Assurance) handleGroupDelete(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	svc := a.groupSvc(w)
	if svc == nil {
		return
	}
	id, ok := groupIDFrom(w, r)
	if !ok {
		return
	}
	if err := svc.DeleteGroup(r.Context(), id, a.rulesUsingGroups(r)[id], u.Username); err != nil {
		groupErr(w, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "sensitive_group_deleted", "success", "group", strconv.FormatInt(id, 10), nil)
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
}

type groupMembersBody struct {
	Members []GroupObjectRef `json:"members"`
}

func (a *Assurance) handleGroupMembers(add bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		svc := a.groupSvc(w)
		if svc == nil {
			return
		}
		id, ok := groupIDFrom(w, r)
		if !ok {
			return
		}
		var body groupMembersBody
		if !decodeJSON(w, r, &body) {
			return
		}
		var n int
		var err error
		action := "sensitive_group_members_added"
		if add {
			n, err = svc.AddGroupMembers(r.Context(), id, body.Members, u.Username)
		} else {
			action = "sensitive_group_members_removed"
			n, err = svc.RemoveGroupMembers(r.Context(), id, body.Members, u.Username)
		}
		if err != nil {
			groupErr(w, err)
			return
		}
		names := make([]string, 0, len(body.Members))
		for i, m := range body.Members {
			if i >= 20 {
				break
			}
			names = append(names, strings.TrimSpace(m.DB+"."+m.Obj))
		}
		a.auditReq(r, AuditCatSensitive, action, "success", "group", strconv.FormatInt(id, 10), map[string]any{"count": n, "members": names})
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": n})
	}
}

func (a *Assurance) handleGroupReview(w http.ResponseWriter, r *http.Request) {
	// Admin only: marking members reviewed stores state, and the auditor role is strictly read-only (the middleware refuses it too).
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	svc := a.groupSvc(w)
	if svc == nil {
		return
	}
	id, ok := groupIDFrom(w, r)
	if !ok {
		return
	}
	var body groupMembersBody
	if r.ContentLength != 0 {
		if err := decodeJSONOptional(r, &body); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
			return
		}
	}
	n, err := svc.ReviewGroupMembers(r.Context(), id, body.Members, u.Username)
	if err != nil {
		groupErr(w, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "sensitive_group_reviewed", "success", "group", strconv.FormatInt(id, 10), map[string]any{"count": n})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": n})
}

func (a *Assurance) handleGroupHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, groupReaderRoles...); !ok {
		return
	}
	svc := a.groupSvc(w)
	if svc == nil {
		return
	}
	var id int64
	if r.PathValue("id") != "" {
		var ok bool
		if id, ok = groupIDFrom(w, r); !ok {
			return
		}
	}
	qv := r.URL.Query()
	h, total, err := svc.GroupHistoryPage(r.Context(), GroupHistoryQuery{
		GroupID: id, Limit: queryInt(r, "limit", 200), Offset: queryInt(r, "offset", 0),
		From: boundedFrom(parseTimeParam(qv.Get("from")), parseTimeParam(qv.Get("to"))), To: parseTimeParam(qv.Get("to")), Action: qv.Get("action"), Q: qv.Get("q"),
	})
	if err != nil {
		groupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": h, "total": total})
}

func (a *Assurance) handleGroupsRefresh(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	svc := a.groupSvc(w)
	if svc == nil {
		return
	}
	res, err := svc.SyncGroups(r.Context())
	if err != nil {
		groupErr(w, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "sensitive_groups_refreshed", "success", "group", "", map[string]any{"added": res.Added, "removed": res.Removed})
	writeJSON(w, http.StatusOK, res)
}
