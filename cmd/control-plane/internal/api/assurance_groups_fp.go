// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Groups -> false positive (2.0.100). A member of a sensitive data group is marked "false positive" (with multi-select): the member leaves the group
// (it also drops from the alarm scope in the ClickHouse mirror), is written with its reason to qs_group_exclusions and is NOT added BACK to the group
// in later syncs of the dynamic rule. It is listed in the "false positive" filter; when undone a manually added member returns at once, a member that came from the rule (if it still
// matches the rule) returns to the group at the next sync. Every mark/undo is written to the group history and the audit record. Permission: group editor
// (administrator).

// GroupFalsePositive is a member marked as false positive.
type GroupFalsePositive struct {
	DB          string    `json:"db_name"`
	Obj         string    `json:"object"`
	Reason      string    `json:"reason"`
	PrevSource  string    `json:"prev_source"`
	Level       string    `json:"level"`
	Labels      []string  `json:"labels"`
	Regulations []string  `json:"regulations"`
	ExcludedBy  string    `json:"excluded_by"`
	ExcludedAt  time.Time `json:"excluded_at"`
}

const groupFPReasonMax = 500

// groupExclusionKeys: the group's false positive keys (db\x00obj).
func groupExclusionKeys(ctx context.Context, db *sql.DB, id int64) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT db_name, obj FROM qs_group_exclusions WHERE group_id=$1`, id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var d, o string
		if err := rows.Scan(&d, &o); err != nil {
			return out, err
		}
		out[d+"\x00"+o] = true
	}
	return out, rows.Err()
}

// MarkGroupFalsePositives marks the selected members as false positive (removes them from the group, they do not come back on sync). A member not in the group is skipped.
// If a member pinned (manually added) in a dynamic group is marked the pin is removed; unpin=true is required for this (otherwise a conflict error,
// nothing is written).
func (s *SensitiveService) MarkGroupFalsePositives(ctx context.Context, id int64, refs []GroupObjectRef, reason string, unpin bool, actor string) (int, error) {
	db, err := s.groupDB()
	if err != nil {
		return 0, err
	}
	g, err := s.GetGroup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errGroupNotFound
	} else if err != nil {
		return 0, err
	}
	refs, err = cleanObjectRefs(refs)
	if err != nil {
		return 0, err
	}
	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) > groupFPReasonMax {
		reason = string([]rune(reason)[:groupFPReasonMax])
	}
	s.groupMu.Lock()
	defer s.groupMu.Unlock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if g.Kind == GroupDynamic {
		pinned, err := pinnedAmong(ctx, tx, id, refs)
		if err != nil {
			return 0, err
		}
		if len(pinned) > 0 && !unpin {
			return 0, &groupConflictErr{code: "pinned_conflict", objects: pinned}
		}
	}
	n := 0
	for _, r := range refs {
		var src, level string
		var lab, reg []byte
		err := tx.QueryRowContext(ctx, `DELETE FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3 RETURNING source, level, labels, regulations`,
			id, r.DB, r.Obj).Scan(&src, &level, &lab, &reg)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO qs_group_exclusions (group_id, db_name, obj, reason, prev_source, level, labels, regulations, excluded_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (group_id, db_name, obj) DO UPDATE SET reason=EXCLUDED.reason, prev_source=EXCLUDED.prev_source, level=EXCLUDED.level,
				labels=EXCLUDED.labels, regulations=EXCLUDED.regulations, excluded_by=EXCLUDED.excluded_by, excluded_at=NOW()`,
			id, r.DB, r.Obj, reason, src, level, string(lab), string(reg), actor); err != nil {
			return 0, err
		}
		hd := map[string]any{"reason": reason}
		if g.Kind == GroupDynamic && src == groupSourceManual {
			hd["unpinned"] = true
		}
		if err := groupHistory(ctx, tx, id, g.Name, "false_positive", r.DB, r.Obj, src, actor, hd); err != nil {
			return 0, err
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	return n, s.mirrorGroups(ctx, db)
}

// RestoreGroupFalsePositives removes the false positive mark. A manually added member in a static group returns to the group at once; in a dynamic group
// (even if it was pinned before being marked) the rule decides: a member that still matches the rule returns on sync (triggered immediately below). Since the pin
// was explicitly removed when marking false positive, undoing does not bring it back by itself.
func (s *SensitiveService) RestoreGroupFalsePositives(ctx context.Context, id int64, refs []GroupObjectRef, actor string) (int, error) {
	db, err := s.groupDB()
	if err != nil {
		return 0, err
	}
	g, err := s.GetGroup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errGroupNotFound
	} else if err != nil {
		return 0, err
	}
	refs, err = cleanObjectRefs(refs)
	if err != nil {
		return 0, err
	}
	s.groupMu.Lock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		s.groupMu.Unlock()
		return 0, err
	}
	n, catalog := 0, 0
	for _, r := range refs {
		var src, level string
		var lab, reg []byte
		err := tx.QueryRowContext(ctx, `DELETE FROM qs_group_exclusions WHERE group_id=$1 AND db_name=$2 AND obj=$3 RETURNING prev_source, level, labels, regulations`,
			id, r.DB, r.Obj).Scan(&src, &level, &lab, &reg)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			_ = tx.Rollback()
			s.groupMu.Unlock()
			return 0, err
		}
		if src == groupSourceCatalog || g.Kind == GroupDynamic {
			catalog++
		} else {
			if _, err := tx.ExecContext(ctx, `INSERT INTO qs_group_objects (group_id, db_name, obj, source, level, labels, regulations, added_by, is_new, reviewed_by, reviewed_at)
				VALUES ($1,$2,$3,'manual',$4,$5,$6,$7,false,$7,NOW()) ON CONFLICT (group_id, db_name, obj) DO NOTHING`,
				id, r.DB, r.Obj, level, string(lab), string(reg), actor); err != nil {
				_ = tx.Rollback()
				s.groupMu.Unlock()
				return 0, err
			}
		}
		if err := groupHistory(ctx, tx, id, g.Name, "fp_restored", r.DB, r.Obj, src, actor, nil); err != nil {
			_ = tx.Rollback()
			s.groupMu.Unlock()
			return 0, err
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		s.groupMu.Unlock()
		return 0, err
	}
	s.groupMu.Unlock()
	if n == 0 {
		return 0, nil
	}
	if catalog > 0 && g.Kind == GroupDynamic {
		_, err := s.SyncGroups(ctx) // let the member from the rule return at once (SyncGroups also writes the mirror)
		return n, err
	}
	return n, s.mirrorGroups(ctx, db)
}

// GroupFalsePositives is the group's false positive list (from new to old).
func (s *SensitiveService) GroupFalsePositives(ctx context.Context, id int64, q string, limit, offset int) ([]GroupFalsePositive, int64, error) {
	db, err := s.groupDB()
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	where := `group_id=$1 AND ($2='' OR db_name ILIKE '%'||$2||'%' OR obj ILIKE '%'||$2||'%' OR reason ILIKE '%'||$2||'%')`
	q = strings.TrimSpace(q)
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM qs_group_exclusions WHERE `+where, id, q).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := db.QueryContext(ctx, `SELECT db_name, obj, reason, prev_source, level, labels, regulations, excluded_by, excluded_at FROM qs_group_exclusions
		WHERE `+where+` ORDER BY excluded_at DESC, db_name, obj LIMIT $3 OFFSET $4`, id, q, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []GroupFalsePositive{}
	for rows.Next() {
		var f GroupFalsePositive
		var lab, reg []byte
		if err := rows.Scan(&f.DB, &f.Obj, &f.Reason, &f.PrevSource, &f.Level, &lab, &reg, &f.ExcludedBy, &f.ExcludedAt); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(lab, &f.Labels)
		_ = json.Unmarshal(reg, &f.Regulations)
		f.Labels, f.Regulations = nonNilStrings(f.Labels), nonNilStrings(f.Regulations)
		f.ExcludedAt = f.ExcludedAt.UTC()
		out = append(out, f)
	}
	return out, total, rows.Err()
}

// ---- HTTP ----

type groupFPBody struct {
	Members []GroupObjectRef `json:"members"`
	Reason  string           `json:"reason"`
	Unpin   bool             `json:"unpin"` // also mark pinned members in a dynamic group (the pin is removed)
}

// GET /api/v1/assurance/groups/{id}/false-positives - grup okuyan her rol.
func (a *Assurance) handleGroupFPList(w http.ResponseWriter, r *http.Request) {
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
	items, total, err := svc.GroupFalsePositives(r.Context(), id, r.URL.Query().Get("q"), queryInt(r, "limit", 200), queryInt(r, "offset", 0))
	if err != nil {
		groupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

// POST (mark) / DELETE (undo) /api/v1/assurance/groups/{id}/false-positives - administrator.
func (a *Assurance) handleGroupFP(mark bool) http.HandlerFunc {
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
		var body groupFPBody
		if !decodeJSON(w, r, &body) {
			return
		}
		if len(body.Members) == 0 || len(body.Members) > 1000 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("1 ile 1000 arasında üye seçin", "Select between 1 and 1000 members"))
			return
		}
		var n int
		var err error
		action := "sensitive_group_false_positive"
		if mark {
			n, err = svc.MarkGroupFalsePositives(r.Context(), id, body.Members, body.Reason, body.Unpin, u.Username)
		} else {
			action = "sensitive_group_false_positive_restored"
			n, err = svc.RestoreGroupFalsePositives(r.Context(), id, body.Members, u.Username)
		}
		var ce *groupConflictErr
		if errors.As(err, &ce) {
			a.auditReq(r, AuditCatSensitive, action, "failure", "group", strconv.FormatInt(id, 10), map[string]any{"error": ce.code, "conflicts": ce.objects})
			writeGroupConflict(w, ce)
			return
		}
		if err != nil {
			a.auditReq(r, AuditCatSensitive, action, "failure", "group", strconv.FormatInt(id, 10), map[string]any{"error": err.Error()})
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
		detail := map[string]any{"count": n, "members": names}
		if mark {
			detail["reason"] = strings.TrimSpace(body.Reason)
			detail["unpin"] = body.Unpin
		}
		a.auditReq(r, AuditCatSensitive, action, "success", "group", strconv.FormatInt(id, 10), detail)
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": n})
	}
}
