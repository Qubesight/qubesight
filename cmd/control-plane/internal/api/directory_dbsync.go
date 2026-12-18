// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Account directory <- customer database (2.0.122): "person from database" sources. A source runs a SINGLE read-only SELECT in one of the customer's databases
// and fills the account directory (register number / user name -> e-mail, name, department, manager). The logic is in internal/dirsync; this file is only endpoints.
//
// Roles (the same as the directory): read admin, access_manager, auditor; write, test, preview and sync admin and access_manager. A role that has read permission but cannot edit
// (auditor) does not see the connection and query detail. Capability: identity. Every record change, test, preview and sync is written to the audit log.
// The source paths are under /api/v1/assurance/identity/ (the prefix access_manager can access).

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/dirsync"
)

func writeDBSyncErr(w http.ResponseWriter, err error) {
	var ve *dirsync.ValidationError
	var se *dirsync.SyncError
	switch {
	case errors.As(err, &ve):
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "failed", "error": ve.TR, "detail": ve.TR, "error_en": ve.EN, "detail_en": ve.EN, "field": ve.Field})
	case errors.As(err, &se):
		st := http.StatusBadGateway
		if se.Kind == "config" || se.Kind == "unsupported" || se.Kind == "empty" {
			st = http.StatusUnprocessableEntity
		}
		writeJSON(w, st, map[string]any{"status": "failed", "error": se.TR, "detail": se.TR, "error_en": se.EN, "detail_en": se.EN, "kind": se.Kind})
	case errors.Is(err, dirsync.ErrNotFound):
		writeJSONErrorLoc(w, http.StatusNotFound, L("kaynak bulunamadı", "source not found"))
	case errors.Is(err, dirsync.ErrDuplicate):
		writeJSONErrorLoc(w, http.StatusConflict, L("Bu adla bir kaynak zaten var", "A source with this name already exists"))
	case errors.Is(err, dirsync.ErrBusy):
		writeJSONErrorLoc(w, http.StatusConflict, L("Bu kaynak şu anda eşitleniyor; bitince tekrar deneyin", "This source is being synchronised right now; try again when it finishes"))
	case errors.Is(err, dirsync.ErrNoDB):
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoDB)
	default:
		fe := dirsync.Friendly(err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "failed", "error": fe.TR, "detail": fe.TR, "error_en": fe.EN, "detail_en": fe.EN})
	}
}

func dbSourceID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz kaynak kimliği", "invalid source id"))
		return 0, false
	}
	return id, true
}

// dbSourceDraft is the test/preview body: draft changes to a saved source (id) or a brand-new draft.
type dbSourceDraft struct {
	ID int64 `json:"id"`
	dirsync.Input
}

func (a *Assurance) canEditDirectory(r *http.Request) bool {
	u, ok := auth.UserFromContext(r.Context())
	return ok && u != nil && roleIn(u, directoryWriterRoles)
}

// dbSourceNames is the source id -> name map so the directory list can show "Database: <name>".
func (a *Assurance) dbSourceNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	if a.DirSync == nil {
		return out
	}
	list, err := a.DirSync.Store.List(ctx)
	if err != nil {
		return out
	}
	for _, s := range list {
		out[strconv.FormatInt(s.ID, 10)] = s.Name
	}
	return out
}

func (a *Assurance) registerDirectoryDBSyncRoutes(mux *http.ServeMux, id func(http.HandlerFunc) http.HandlerFunc) {
	svc := func() *dirsync.Service { return a.DirSync }
	audit := func(r *http.Request, action string, ok bool, target string, d map[string]any) {
		out := "success"
		if !ok {
			out = "failure"
		}
		a.auditReq(r, AuditCatAccount, action, out, "directory_db_source", target, d)
	}
	errDetail := func(err error) map[string]any {
		fe := dirsync.Friendly(err)
		return map[string]any{"reason": fe.EN}
	}

	mux.HandleFunc("GET /api/v1/assurance/identity/directory/db-sources", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryReaderRoles...); !ok {
			return
		}
		list, err := svc().Store.List(r.Context())
		if err != nil {
			writeDBSyncErr(w, err)
			return
		}
		edit := a.canEditDirectory(r)
		if !edit {
			for i := range list {
				list[i] = list[i].Redacted()
			}
		}
		noStore(w)
		writeJSON(w, http.StatusOK, map[string]any{"items": list, "can_edit": edit, "row_cap": 200000, "timeout_seconds": 60,
			"engines": []string{"postgresql", "mysql", "sqlserver", "oracle"}})
	}))

	mux.HandleFunc("POST /api/v1/assurance/identity/directory/db-sources", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		var in dirsync.Input
		if !decodeJSON(w, r, &in) {
			return
		}
		src, err := svc().Store.Create(r.Context(), in, u.Username, svc().Now())
		if err != nil {
			audit(r, "directory_db_source_create", false, in.Name, errDetail(err))
			writeDBSyncErr(w, err)
			return
		}
		audit(r, "directory_db_source_create", true, strconv.FormatInt(src.ID, 10), map[string]any{"name": src.Name, "engine": src.Engine, "host": src.Host, "port": src.Port,
			"tls_mode": src.TLSMode, "schedule": src.ScheduleMode, "source_wins": src.SourceWins})
		writeJSON(w, http.StatusCreated, src)
	}))

	mux.HandleFunc("GET /api/v1/assurance/identity/directory/db-sources/{id}", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryReaderRoles...); !ok {
			return
		}
		sid, ok := dbSourceID(w, r)
		if !ok {
			return
		}
		src, err := svc().Store.Get(r.Context(), sid)
		if err != nil {
			writeDBSyncErr(w, err)
			return
		}
		if !a.canEditDirectory(r) {
			src = src.Redacted()
		}
		noStore(w)
		writeJSON(w, http.StatusOK, src)
	}))

	mux.HandleFunc("PUT /api/v1/assurance/identity/directory/db-sources/{id}", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		sid, ok := dbSourceID(w, r)
		if !ok {
			return
		}
		var in dirsync.Input
		if !decodeJSON(w, r, &in) {
			return
		}
		src, err := svc().Store.Update(r.Context(), sid, in, u.Username, svc().Now())
		if err != nil {
			audit(r, "directory_db_source_update", false, strconv.FormatInt(sid, 10), errDetail(err))
			writeDBSyncErr(w, err)
			return
		}
		audit(r, "directory_db_source_update", true, strconv.FormatInt(sid, 10), map[string]any{"name": src.Name, "engine": src.Engine, "host": src.Host, "port": src.Port,
			"tls_mode": src.TLSMode, "schedule": src.ScheduleMode, "source_wins": src.SourceWins, "password_changed": in.Password != ""})
		writeJSON(w, http.StatusOK, src)
	}))

	mux.HandleFunc("DELETE /api/v1/assurance/identity/directory/db-sources/{id}", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		sid, ok := dbSourceID(w, r)
		if !ok {
			return
		}
		old, kept, err := svc().Store.Delete(r.Context(), sid, u.Username)
		if err != nil {
			audit(r, "directory_db_source_delete", false, strconv.FormatInt(sid, 10), errDetail(err))
			writeDBSyncErr(w, err)
			return
		}
		audit(r, "directory_db_source_delete", true, strconv.FormatInt(sid, 10), map[string]any{"name": old.Name, "entries_kept_as_manual": kept})
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "id": sid, "entries_kept": kept})
	}))

	mux.HandleFunc("POST /api/v1/assurance/identity/directory/db-sources/test", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryWriterRoles...); !ok {
			return
		}
		var d dbSourceDraft
		if !decodeJSON(w, r, &d) {
			return
		}
		res, err := svc().Test(r.Context(), d.ID, d.Input)
		if err != nil {
			audit(r, "directory_db_source_test", false, strconv.FormatInt(d.ID, 10), errDetail(err))
			writeDBSyncErr(w, err)
			return
		}
		audit(r, "directory_db_source_test", true, strconv.FormatInt(d.ID, 10), map[string]any{"engine": d.Engine, "host": d.Host, "port": d.Port, "tls_mode": d.TLSMode})
		noStore(w)
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("POST /api/v1/assurance/identity/directory/db-sources/preview", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryWriterRoles...); !ok {
			return
		}
		var d dbSourceDraft
		if !decodeJSON(w, r, &d) {
			return
		}
		res, err := svc().Preview(r.Context(), d.ID, d.Input)
		if err != nil {
			audit(r, "directory_db_source_preview", false, strconv.FormatInt(d.ID, 10), errDetail(err))
			writeDBSyncErr(w, err)
			return
		}
		audit(r, "directory_db_source_preview", true, strconv.FormatInt(d.ID, 10), map[string]any{"engine": d.Engine, "host": d.Host, "rows_read": res.Counts.Read,
			"create": res.Counts.Create, "update": res.Counts.Update, "errors": res.Counts.Errors, "truncated": res.Counts.Truncated})
		noStore(w)
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("POST /api/v1/assurance/identity/directory/db-sources/{id}/sync", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, directoryWriterRoles...)
		if !ok {
			return
		}
		sid, ok := dbSourceID(w, r)
		if !ok {
			return
		}
		res, err := svc().Sync(r.Context(), sid, u.Username, dirsync.TriggerManual)
		if err != nil {
			if !errors.Is(err, dirsync.ErrBusy) && !errors.Is(err, dirsync.ErrNotFound) {
				audit(r, "directory_db_sync", false, strconv.FormatInt(sid, 10), errDetail(err))
			}
			writeDBSyncErr(w, err)
			return
		}
		audit(r, "directory_db_sync", true, strconv.FormatInt(sid, 10), map[string]any{"rows_read": res.Counts.Read, "created": res.Counts.Create, "updated": res.Counts.Update,
			"unchanged": res.Counts.Unchanged, "gone": res.Counts.Removed, "protected": res.Counts.Protected, "row_errors": res.Counts.Errors, "truncated": res.Counts.Truncated})
		noStore(w)
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("GET /api/v1/assurance/identity/directory/db-sources/{id}/runs", id(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, directoryReaderRoles...); !ok {
			return
		}
		sid, ok := dbSourceID(w, r)
		if !ok {
			return
		}
		runs, err := svc().Store.Runs(r.Context(), sid, clampInt(queryInt(r, "limit", 10), 1, dirsyncRunsMax))
		if err != nil {
			writeDBSyncErr(w, err)
			return
		}
		if !a.canEditDirectory(r) {
			for i := range runs {
				runs[i].Error, runs[i].ErrorEN = "", ""
			}
		}
		noStore(w)
		writeJSON(w, http.StatusOK, map[string]any{"items": runs})
	}))
}

const dirsyncRunsMax = dirsync.RunsKept

// newDirSync builds the source service: scheduled runs are written to the audit log in the name of "system" (manual runs are written by the endpoint); if the feature is off the scheduler waits.
func (a *Assurance) newDirSync() *dirsync.Service {
	svc := dirsync.New(dirsync.NewStore(a.pg), a.Directory)
	svc.Audit = func(ctx context.Context, actor, action string, target int64, ok bool, d map[string]any) {
		if actor != "system" || a.Audit == nil {
			return
		}
		out, sev := "success", "info"
		if !ok {
			out, sev = "failure", "warning"
		}
		a.Audit.Enqueue(AuditEvent{Category: AuditCatAccount, Action: action, Outcome: out, Severity: sev, Actor: "system", ActorRole: "system", AuthMethod: "system",
			TargetType: "directory_db_source", TargetID: strconv.FormatInt(target, 10), Details: d})
	}
	// The same gate as manual sync (capability identity); if the capability record does not exist yet the scheduler does not run.
	svc.Enabled = func() bool { return a.capReg != nil && a.capReg.IsEnabled(capabilities.CapIdentity) }
	svc.Logf = func(f string, args ...any) { log.Printf("directory db sync: "+f, args...) }
	return svc
}
