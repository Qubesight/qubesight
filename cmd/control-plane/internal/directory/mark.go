// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// 2.0.139 assurance chain: from a row waiting on an alarm / ticket / mapping, a one-click "application account" mark. There is no second store: the mark is
// the kind=service entry in the account directory (resolution gives the service_account reason; intent mail and sensitive_read skip it for this reason).
// Every mark and undo goes to account_directory_events as mark_service / unmark_service; the undo reverses only what this button did
// (the previous state is read from the event).

const (
	ActionMarkService   = "mark_service"
	ActionUnmarkService = "unmark_service"
)

// ErrNotMarked: the account was not marked as an application account with this button (a manually added service entry is not undone through this path).
var ErrNotMarked = errors.New("directory: account was not marked as an application account here")

// MarkRequest is the scope of the account to be marked: the account name is required; if the server is set the mark applies only on that server.
type MarkRequest struct {
	DBUser string `json:"db_user"`
	Server string `json:"server"`
	DBType string `json:"db_type"`
	// Ref: where the mark was given from (e.g. "alert 42", "TCK-1042"); it is written to the note.
	Ref string `json:"ref"`
}

// MarkState is the state of an account's application account mark (for the UI button).
type MarkState struct {
	DBUser  string   `json:"db_user"`
	Server  string   `json:"server"`
	Service bool     `json:"service"` // resolution says service account in this scope
	Marked  bool     `json:"marked"`  // marked with this button, can be undone from here
	Account *Account `json:"account,omitempty"`
}

func (m *MarkRequest) normalize() error {
	m.DBUser = strings.TrimSpace(m.DBUser)
	m.Server = strings.TrimSpace(m.Server)
	m.DBType = strings.ToLower(strings.TrimSpace(m.DBType))
	m.Ref = strings.Join(strings.Fields(m.Ref), " ")
	if utf8.RuneCountInString(m.Ref) > 120 {
		m.Ref = string([]rune(m.Ref)[:120])
	}
	if m.DBUser == "" {
		return verr("db_user", "hesap adı zorunlu", "the account name is required")
	}
	if utf8.RuneCountInString(m.DBUser) > maxName || utf8.RuneCountInString(m.Server) > maxName || strings.ContainsAny(m.DBUser+m.Server+m.DBType, "\r\n\x00") {
		return verr("db_user", "alan çok uzun ya da satır sonu içeriyor", "the field is too long or contains a line break")
	}
	return nil
}

func exactScope(ctx context.Context, x execer, m MarkRequest, lock bool) (Account, error) {
	q := "SELECT " + cols + ` FROM account_directory WHERE deleted_at IS NULL AND lower(db_user)=lower($1) AND lower(server)=lower($2)
 AND lower(db_type)=lower($3) AND client_ip=''`
	if lock {
		q += " FOR UPDATE"
	}
	a, err := scanAccount(x.QueryRowContext(ctx, q, m.DBUser, m.Server, m.DBType))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

func markNote(note, ref string) string {
	line := "Uygulama hesabı olarak işaretlendi / marked as application account"
	if ref != "" {
		line += " (" + ref + ")"
	}
	if strings.Contains(note, line) {
		return note
	}
	if note = strings.TrimSpace(note); note != "" {
		note += "\n"
	}
	out := note + line
	if utf8.RuneCountInString(out) > maxNote {
		return note
	}
	return out
}

// MarkService marks the account as an application (service) account. If there is an entry in the same scope its kind is made service (the previous state stays in the event);
// if not, a kind=service, source=manual entry is added. If it is already a service it makes no change (changed=false).
func (s *Store) MarkService(ctx context.Context, m MarkRequest, actor string) (bool, error) {
	if err := m.normalize(); err != nil {
		return false, err
	}
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck
	cur, err := exactScope(ctx, tx, m, true)
	switch {
	case errors.Is(err, ErrNotFound):
		a := Account{DBUser: m.DBUser, Server: m.Server, DBType: m.DBType, Kind: KindService, Source: SourceManual, Note: markNote("", m.Ref)}
		if err := Normalize(&a); err != nil {
			return false, err
		}
		out, err := insertAccount(ctx, tx, a, actor)
		if err != nil {
			return false, err
		}
		if err := recordEvent(ctx, tx, out.ID, ActionMarkService, actor, nil, &out); err != nil {
			return false, err
		}
	case err != nil:
		return false, err
	case cur.Kind == KindService:
		return false, nil
	default:
		next := cur
		next.Kind = KindService
		next.Note = markNote(cur.Note, m.Ref)
		var out Account
		out, err = scanAccount(tx.QueryRowContext(ctx, `UPDATE account_directory SET kind='service', note=$2, updated_by=$3, updated_at=NOW() WHERE id=$1 RETURNING `+cols,
			cur.ID, next.Note, actor))
		if err != nil {
			return false, err
		}
		if err := recordEvent(ctx, tx, cur.ID, ActionMarkService, actor, &cur, &out); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// lastMark gives the previous state of the entry's latest mark_service event (nil: the button had newly added the entry). ok=false: there is no latest mark event
// or it was undone after that.
func lastMark(ctx context.Context, x execer, id int64) (before *Account, ok bool, err error) {
	var action string
	var raw sql.NullString
	err = x.QueryRowContext(ctx, `SELECT action, before::text FROM account_directory_events WHERE account_id=$1 AND action IN ($2,$3)
 ORDER BY at DESC, id DESC LIMIT 1`, id, ActionMarkService, ActionUnmarkService).Scan(&action, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil || action != ActionMarkService {
		return nil, false, err
	}
	if !raw.Valid || raw.String == "" || raw.String == "null" {
		return nil, true, nil
	}
	var a Account
	if err := json.Unmarshal([]byte(raw.String), &a); err != nil {
		return nil, false, err
	}
	return &a, true, nil
}

// UnmarkService undoes MarkService: if the entry was added by the button it is soft deleted; if an existing entry was changed its kind and note
// return to their previous state. A manually added service entry does not change through this path (ErrNotMarked); it is edited from the account directory.
func (s *Store) UnmarkService(ctx context.Context, m MarkRequest, actor string) error {
	if err := m.normalize(); err != nil {
		return err
	}
	db, err := s.conn()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	cur, err := exactScope(ctx, tx, m, true)
	if errors.Is(err, ErrNotFound) {
		return ErrNotMarked
	}
	if err != nil {
		return err
	}
	if cur.Kind != KindService {
		return ErrNotMarked
	}
	before, ok, err := lastMark(ctx, tx, cur.ID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotMarked
	}
	if before == nil {
		if _, err := tx.ExecContext(ctx, "UPDATE account_directory SET deleted_at=NOW(), deleted_by=$2 WHERE id=$1", cur.ID, actor); err != nil {
			return err
		}
		if err := recordEvent(ctx, tx, cur.ID, ActionUnmarkService, actor, &cur, nil); err != nil {
			return err
		}
		return tx.Commit()
	}
	out, err := scanAccount(tx.QueryRowContext(ctx, `UPDATE account_directory SET kind=$2, note=$3, updated_by=$4, updated_at=NOW() WHERE id=$1 RETURNING `+cols,
		cur.ID, before.Kind, before.Note, actor))
	if err != nil {
		return err
	}
	if err := recordEvent(ctx, tx, cur.ID, ActionUnmarkService, actor, &cur, &out); err != nil {
		return err
	}
	return tx.Commit()
}

// ServiceState gives the account's mark state: Service = resolution (the most specific rule) says service account; Marked = the entry in this scope
// was marked with this button and can be undone from here.
func (s *Store) ServiceState(ctx context.Context, m MarkRequest) (MarkState, error) {
	if err := m.normalize(); err != nil {
		return MarkState{}, err
	}
	st := MarkState{DBUser: m.DBUser, Server: m.Server}
	db, err := s.conn()
	if err != nil {
		return st, err
	}
	res, err := s.ResolveMany(ctx, []Query{{DBUser: m.DBUser, Server: m.Server, DBType: m.DBType}})
	if err != nil {
		return st, err
	}
	st.Service = len(res) == 1 && res[0].Reason == ReasonService
	cur, err := exactScope(ctx, db, m, false)
	if errors.Is(err, ErrNotFound) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	st.Account = &cur
	if cur.Kind == KindService {
		_, ok, err := lastMark(ctx, db, cur.ID)
		if err != nil {
			return st, err
		}
		st.Marked = ok
	}
	return st, nil
}
