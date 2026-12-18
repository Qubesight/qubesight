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

	"github.com/qubesight/control-plane/internal/auth"
)

// Groups -> add manually / pin to a dynamic group (2.0.100).
//
// The members of a dynamic group (including the 14 ready-made groups) come from the rule. The administrator can "pin" an object (db.object) to a dynamic group: a pinned
// member stays in the group independently of the rule and every sync (SyncGroups, reclassification, rule change); it is shown with a "manually added"
// badge (who/when). When the pin is removed the rule decides again: if the object matches the rule it stays as a catalogue member,
// if not it leaves the group.
//
// Storage (no migration): a pinned member is a source='manual' row in qs_group_objects (the same form as the manual members of static groups).
// In a dynamic group source='manual' rows are written only from these endpoints; SyncGroups adds/removes only source='catalog' rows,
// so it does not touch a pinned member. added_by/added_at = who pinned and when; the member's earlier catalogue history
// stays in qs_group_history.
//
// Relation to false positive (the two cannot coexist, both are explicitly confirmed):
//   - Pinning an object marked false positive removes the mark: if the request does not carry clear_false_positives=true it returns 409 (false_positive_conflict)
//     and the list of conflicting objects; the UI shows the confirmation text and repeats the request with the flag.
//   - Marking a pinned member false positive removes the pin: if the request does not carry unpin=true, 409 (pinned_conflict).
//   - When a false positive is undone in a dynamic group the member is not pinned again; the rule decides.
//
// Membership resolution: qs_group_objects is the RESOLVED membership of each group (rule union pinned minus false positives). Every place that reads the membership
// (alarm scope -> ClickHouse mirror mirrorGroups, alarm/syslog "Group" field -> GroupsForObject, report filter group:<name> ->
// sensitiveGroupMemberRefs, morning summary -> is_new counts) reads from this table; there is no reader that re-evaluates the rule itself.

var errGroupNotDyn = errors.New("statik grubun üyeleri zaten elle yönetilir; sabitleme yalnız dinamik gruplarda")

// groupConflictErr: a clash between pinning and false positive (explicit confirmation is required).
type groupConflictErr struct {
	code    string // false_positive_conflict | pinned_conflict
	objects []string
}

func (e *groupConflictErr) Error() string { return e.code + ": " + strings.Join(e.objects, ", ") }

func refName(r GroupObjectRef) string {
	if r.DB == "" {
		return r.Obj
	}
	return r.DB + "." + r.Obj
}

// sensitiveGroupMemberRefs are the group's resolved members (the single read path for the report filter and similar readers).
func sensitiveGroupMemberRefs(ctx context.Context, db *sql.DB, groupID int64, limit int) ([]GroupObjectRef, error) {
	if limit <= 0 {
		limit = 20000
	}
	rows, err := db.QueryContext(ctx, `SELECT db_name, obj FROM qs_group_objects WHERE group_id = $1 ORDER BY db_name, obj LIMIT $2`, groupID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GroupObjectRef{}
	for rows.Next() {
		var r GroupObjectRef
		if err := rows.Scan(&r.DB, &r.Obj); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GroupPinResult is the summary of a pin request.
type GroupPinResult struct {
	Count     int      `json:"count"`      // newly pinned (a catalogue member was pinned or added to the group)
	Already   int      `json:"already"`    // was already pinned
	FPCleared []string `json:"fp_cleared"` // pinned by removing the false positive mark
}

// GroupUnpinResult is the summary of removing pins.
type GroupUnpinResult struct {
	Count      int `json:"count"`        // whose pin was removed
	KeptByRule int `json:"kept_by_rule"` // remaining in the group because they match the rule
	Removed    int `json:"removed"`      // leaving the group because they do not match the rule
}

func (s *SensitiveService) dynamicGroup(ctx context.Context, id int64) (ObjectGroup, error) {
	g, err := s.GetGroup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return g, errGroupNotFound
	} else if err != nil {
		return g, err
	}
	if g.Kind != GroupDynamic {
		return g, errGroupNotDyn
	}
	return g, nil
}

// PinGroupMembers pins objects to a dynamic group. clearFP is required for an object marked false positive (otherwise a conflict error, nothing
// is written).
func (s *SensitiveService) PinGroupMembers(ctx context.Context, id int64, refs []GroupObjectRef, clearFP bool, actor string) (GroupPinResult, error) {
	res := GroupPinResult{FPCleared: []string{}}
	db, err := s.groupDB()
	if err != nil {
		return res, err
	}
	g, err := s.dynamicGroup(ctx, id)
	if err != nil {
		return res, err
	}
	if refs, err = cleanObjectRefs(refs); err != nil {
		return res, err
	}
	s.groupMu.Lock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		s.groupMu.Unlock()
		return res, err
	}
	fail := func(e error) (GroupPinResult, error) {
		_ = tx.Rollback()
		s.groupMu.Unlock()
		return GroupPinResult{FPCleared: []string{}}, e
	}
	excl := map[string]bool{}
	var conflicts []string
	seen := map[string]bool{}
	uniq := refs[:0]
	for _, r := range refs {
		k := r.DB + "\x00" + r.Obj
		if seen[k] {
			continue
		}
		seen[k] = true
		uniq = append(uniq, r)
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM qs_group_exclusions WHERE group_id=$1 AND db_name=$2 AND obj=$3`, id, r.DB, r.Obj).Scan(&one)
		if err == nil {
			excl[k] = true
			conflicts = append(conflicts, refName(r))
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fail(err)
		}
	}
	if len(conflicts) > 0 && !clearFP {
		return fail(&groupConflictErr{code: "false_positive_conflict", objects: conflicts})
	}
	for _, r := range uniq {
		k := r.DB + "\x00" + r.Obj
		details := map[string]any{}
		if excl[k] {
			var reason string
			if err := tx.QueryRowContext(ctx, `DELETE FROM qs_group_exclusions WHERE group_id=$1 AND db_name=$2 AND obj=$3 RETURNING reason`, id, r.DB, r.Obj).Scan(&reason); err != nil {
				return fail(err)
			}
			details["fp_cleared"] = true
			details["fp_reason"] = reason
			res.FPCleared = append(res.FPCleared, refName(r))
		}
		var src string
		err := tx.QueryRowContext(ctx, `SELECT source FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3`, id, r.DB, r.Obj).Scan(&src)
		switch {
		case err == nil && src == groupSourceManual:
			res.Already++
			continue
		case err == nil:
			details["was"] = "rule"
			if _, err := tx.ExecContext(ctx, `UPDATE qs_group_objects SET source='manual', added_by=$4, added_at=NOW(), is_new=false, reviewed_by=$4, reviewed_at=NOW()
				WHERE group_id=$1 AND db_name=$2 AND obj=$3`, id, r.DB, r.Obj, actor); err != nil {
				return fail(err)
			}
		case errors.Is(err, sql.ErrNoRows):
			details["was"] = "not_member"
			if _, err := tx.ExecContext(ctx, `INSERT INTO qs_group_objects (group_id, db_name, obj, source, level, labels, regulations, added_by, is_new, reviewed_by, reviewed_at)
				SELECT $1, $2, $3, 'manual', COALESCE(c.level, ''), COALESCE(c.labels, '[]'::jsonb), COALESCE(c.regulations, '[]'::jsonb), $4, false, $4, NOW()
				FROM (SELECT 1) one LEFT JOIN sensitive_catalog c ON c.db_name=$2 AND c.obj=$3`, id, r.DB, r.Obj, actor); err != nil {
				return fail(err)
			}
		default:
			return fail(err)
		}
		if err := groupHistory(ctx, tx, id, g.Name, "pinned", r.DB, r.Obj, groupSourceManual, actor, details); err != nil {
			return fail(err)
		}
		res.Count++
	}
	if err := tx.Commit(); err != nil {
		s.groupMu.Unlock()
		return GroupPinResult{FPCleared: []string{}}, err
	}
	s.groupMu.Unlock()
	if res.Count == 0 {
		return res, nil
	}
	return res, s.mirrorGroups(ctx, db)
}

// UnpinGroupMembers removes the pin; the rule decides again (a matching member stays as a catalogue member, a non-matching one leaves).
func (s *SensitiveService) UnpinGroupMembers(ctx context.Context, id int64, refs []GroupObjectRef, actor string) (GroupUnpinResult, error) {
	var res GroupUnpinResult
	db, err := s.groupDB()
	if err != nil {
		return res, err
	}
	g, err := s.dynamicGroup(ctx, id)
	if err != nil {
		return res, err
	}
	if refs, err = cleanObjectRefs(refs); err != nil {
		return res, err
	}
	ruleOK := validateGroupRule(g.Rule) == nil
	s.groupMu.Lock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		s.groupMu.Unlock()
		return res, err
	}
	fail := func(e error) (GroupUnpinResult, error) {
		_ = tx.Rollback()
		s.groupMu.Unlock()
		return GroupUnpinResult{}, e
	}
	for _, r := range refs {
		var src string
		err := tx.QueryRowContext(ctx, `SELECT source FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3`, id, r.DB, r.Obj).Scan(&src)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && src != groupSourceManual) {
			continue // not pinned
		}
		if err != nil {
			return fail(err)
		}
		c, found, err := catalogRowTx(ctx, tx, r.DB, r.Obj)
		if err != nil {
			return fail(err)
		}
		result := "removed"
		if found && ruleOK && g.Rule.matches(c) {
			lab, _ := json.Marshal(nonNilStrings(c.labels))
			reg, _ := json.Marshal(nonNilStrings(c.regulations))
			if _, err := tx.ExecContext(ctx, `UPDATE qs_group_objects SET source='catalog', added_by='system', level=$4, labels=$5, regulations=$6 WHERE group_id=$1 AND db_name=$2 AND obj=$3`,
				id, r.DB, r.Obj, c.level, string(lab), string(reg)); err != nil {
				return fail(err)
			}
			result = "kept_by_rule"
			res.KeptByRule++
		} else {
			if _, err := tx.ExecContext(ctx, `DELETE FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3 AND source='manual'`, id, r.DB, r.Obj); err != nil {
				return fail(err)
			}
			res.Removed++
		}
		if err := groupHistory(ctx, tx, id, g.Name, "unpinned", r.DB, r.Obj, groupSourceManual, actor, map[string]any{"result": result}); err != nil {
			return fail(err)
		}
		res.Count++
	}
	if err := tx.Commit(); err != nil {
		s.groupMu.Unlock()
		return GroupUnpinResult{}, err
	}
	s.groupMu.Unlock()
	if res.Count == 0 {
		return res, nil
	}
	return res, s.mirrorGroups(ctx, db)
}

func catalogRowTx(ctx context.Context, tx *sql.Tx, dbName, obj string) (catalogRow, bool, error) {
	c := catalogRow{db: dbName, obj: obj}
	var lab, reg []byte
	err := tx.QueryRowContext(ctx, `SELECT level, labels, regulations FROM sensitive_catalog WHERE db_name=$1 AND obj=$2`, dbName, obj).Scan(&c.level, &lab, &reg)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	_ = json.Unmarshal(lab, &c.labels)
	_ = json.Unmarshal(reg, &c.regulations)
	return c, true, nil
}

// pinnedAmong: those in refs that are pinned in a dynamic group (for explicit confirmation before marking false positive).
func pinnedAmong(ctx context.Context, tx *sql.Tx, id int64, refs []GroupObjectRef) ([]string, error) {
	var out []string
	for _, r := range refs {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3 AND source='manual'`, id, r.DB, r.Obj).Scan(&one)
		if err == nil {
			out = append(out, refName(r))
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return out, nil
}

// ---- HTTP ----

type groupPinBody struct {
	Members             []GroupObjectRef `json:"members"`
	ClearFalsePositives bool             `json:"clear_false_positives"`
}

func writeGroupConflict(w http.ResponseWriter, e *groupConflictErr) {
	msg := L("Seçilen nesnelerden bazıları bu grupta yanlış pozitif işaretli; sabitlemek işareti kaldırır. Onaylayıp yeniden deneyin.",
		"Some of the selected objects are marked as false positive in this group; pinning removes the mark. Confirm and try again.")
	if e.code == "pinned_conflict" {
		msg = L("Seçilen üyelerden bazıları elle eklendi (sabitli); yanlış pozitif işaretlemek sabitlemeyi kaldırır. Onaylayıp yeniden deneyin.",
			"Some of the selected members were added by hand (pinned); marking them as false positive removes the pin. Confirm and try again.")
	}
	writeJSON(w, http.StatusConflict, map[string]any{"status": "failed", "code": e.code, "conflicts": e.objects,
		"error": msg.TR, "detail": msg.TR, "error_en": msg.EN, "detail_en": msg.EN})
}

// POST (pin) / DELETE (remove pin) /api/v1/assurance/groups/{id}/pins - administrator.
func (a *Assurance) handleGroupPins(pin bool) http.HandlerFunc {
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
		var body groupPinBody
		if !decodeJSON(w, r, &body) {
			return
		}
		names := make([]string, 0, len(body.Members))
		for i, m := range body.Members {
			if i >= 20 {
				break
			}
			names = append(names, strings.TrimSpace(refName(GroupObjectRef{DB: strings.TrimSpace(m.DB), Obj: strings.TrimSpace(m.Obj)})))
		}
		action := "sensitive_group_member_pinned"
		if !pin {
			action = "sensitive_group_member_unpinned"
		}
		var out any
		var detail map[string]any
		var err error
		if pin {
			var res GroupPinResult
			res, err = svc.PinGroupMembers(r.Context(), id, body.Members, body.ClearFalsePositives, u.Username)
			out, detail = res, map[string]any{"count": res.Count, "already": res.Already, "members": names, "fp_cleared": res.FPCleared}
		} else {
			var res GroupUnpinResult
			res, err = svc.UnpinGroupMembers(r.Context(), id, body.Members, u.Username)
			out, detail = res, map[string]any{"count": res.Count, "kept_by_rule": res.KeptByRule, "removed": res.Removed, "members": names}
		}
		var ce *groupConflictErr
		if errors.As(err, &ce) {
			a.auditReq(r, AuditCatSensitive, action, "failure", "group", strconv.FormatInt(id, 10), map[string]any{"error": ce.code, "conflicts": ce.objects})
			writeGroupConflict(w, ce)
			return
		}
		if err != nil {
			a.auditReq(r, AuditCatSensitive, action, "failure", "group", strconv.FormatInt(id, 10), map[string]any{"error": err.Error(), "members": names})
			groupErr(w, err)
			return
		}
		a.auditReq(r, AuditCatSensitive, action, "success", "group", strconv.FormatInt(id, 10), detail)
		writeJSON(w, http.StatusOK, out)
	}
}
