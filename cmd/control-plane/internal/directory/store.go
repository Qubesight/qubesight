// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/identnorm"
)

// ErrDuplicate: an active rule already exists for the same scope (account, server, type, IP).
var ErrDuplicate = errors.New("directory: duplicate scope")

// ErrNotFound: no record or it was deleted.
var ErrNotFound = errors.New("directory: not found")

// ErrNoDB: the metadata database is not ready.
var ErrNoDB = errors.New("directory: database not ready")

// Account is a mapping row in the table.
type Account struct {
	ID          int64  `json:"id"`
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
	Source      string `json:"source"`
	// SourceState: the result of the last check of the source (LDAP/database): "" (never checked) | ok | not_found | no_mail | ambiguous | gone.
	// If the person disappeared from the source the entry is not deleted, it is marked.
	SourceState string `json:"source_state"`
	// SourceID: if source is "db" the database source that wrote the entry (directory_db_sources.id); nil for other sources.
	SourceID        *int64     `json:"source_id,omitempty"`
	SourceCheckedAt *time.Time `json:"source_checked_at,omitempty"`
	CreatedBy       string     `json:"created_by,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedBy       string     `json:"updated_by,omitempty"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

func (a Account) rule() Rule {
	return Rule{ID: a.ID, DBUser: a.DBUser, Server: a.Server, DBType: a.DBType, ClientIP: a.ClientIP, Person: Person{
		Name: a.Name, Mail: a.Mail, Department: a.Department, ManagerName: a.ManagerName, ManagerMail: a.ManagerMail, Kind: a.Kind, Source: a.Source}}
}

// ScopeKey gives the identity of a rule (the uniqueness key); import matching uses this.
func (a Account) ScopeKey() string {
	return strings.ToLower(a.DBUser) + "\x00" + strings.ToLower(a.Server) + "\x00" + strings.ToLower(a.DBType) + "\x00" + a.ClientIP
}

// Store is the PostgreSQL store of the account directory; it implements Resolver.
type Store struct {
	db func() *sql.DB
	// Norm gives the name normalization rule (from settings); if nil only the built-in forms (DOMAIN\user, user@domain ...) are applied.
	Norm func(ctx context.Context) identnorm.Rule
}

var _ Resolver = (*Store)(nil)

// NewStore builds the store. db gives the current metadata connection on every call (it may return nil).
func NewStore(db func() *sql.DB) *Store { return &Store{db: db} }

func (s *Store) conn() (*sql.DB, error) {
	if s == nil || s.db == nil {
		return nil, ErrNoDB
	}
	d := s.db()
	if d == nil {
		return nil, ErrNoDB
	}
	return d, nil
}

const cols = `id, db_user, server, db_type, client_ip, person_name, mail, department, manager_name, manager_mail, note, kind, source,
 source_state, source_checked_at, source_id, created_by, created_at, updated_by, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scanAccount(r scanner) (Account, error) {
	var a Account
	var chk sql.NullTime
	var sid sql.NullInt64
	err := r.Scan(&a.ID, &a.DBUser, &a.Server, &a.DBType, &a.ClientIP, &a.Name, &a.Mail, &a.Department, &a.ManagerName, &a.ManagerMail, &a.Note, &a.Kind, &a.Source,
		&a.SourceState, &chk, &sid, &a.CreatedBy, &a.CreatedAt, &a.UpdatedBy, &a.UpdatedAt)
	if sid.Valid {
		v := sid.Int64
		a.SourceID = &v
	}
	if chk.Valid {
		t := chk.Time.UTC()
		a.SourceCheckedAt = &t
	}
	return a, err
}

// ListFilter is the listing filter.
type ListFilter struct {
	Q      string // search in account, person, e-mail, department, manager, server
	Kind   string
	Source string
	Limit  int
	Offset int
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// List returns the active records sorted by account name and gives the total count.
func (s *Store) List(ctx context.Context, f ListFilter) ([]Account, int, error) {
	db, err := s.conn()
	if err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	where := []string{"deleted_at IS NULL"}
	var args []any
	if q := strings.TrimSpace(f.Q); q != "" {
		args = append(args, "%"+likeEscape(strings.ToLower(q))+"%")
		where = append(where, fmt.Sprintf(`(lower(db_user) LIKE $%[1]d OR lower(person_name) LIKE $%[1]d OR lower(mail) LIKE $%[1]d OR lower(department) LIKE $%[1]d
 OR lower(manager_name) LIKE $%[1]d OR lower(server) LIKE $%[1]d OR client_ip LIKE $%[1]d)`, len(args)))
	}
	if f.Kind != "" {
		args = append(args, f.Kind)
		where = append(where, fmt.Sprintf("kind = $%d", len(args)))
	}
	if f.Source != "" {
		args = append(args, f.Source)
		where = append(where, fmt.Sprintf("source = $%d", len(args)))
	}
	w := strings.Join(where, " AND ")
	var total int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM account_directory WHERE "+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM account_directory WHERE %s ORDER BY lower(db_user), lower(server), client_ip, id LIMIT $%d OFFSET $%d", cols, w, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// All gives all active records for export.
func (s *Store) All(ctx context.Context) ([]Account, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT "+cols+" FROM account_directory WHERE deleted_at IS NULL ORDER BY lower(db_user), lower(server), client_ip, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func isUnique(err error) bool {
	var pe *pq.Error
	return errors.As(err, &pe) && pe.Code == "23505"
}

type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

func snapshot(a *Account) []byte {
	if a == nil {
		return nil
	}
	b, _ := json.Marshal(a)
	return b
}

func recordEvent(ctx context.Context, x execer, id int64, action, actor string, before, after *Account) error {
	_, err := x.ExecContext(ctx, `INSERT INTO account_directory_events(account_id, action, actor, before, after) VALUES ($1,$2,$3,$4,$5)`,
		id, action, actor, nullJSON(snapshot(before)), nullJSON(snapshot(after)))
	return err
}

func nullJSON(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}

func insertAccount(ctx context.Context, x execer, a Account, actor string) (Account, error) {
	row := x.QueryRowContext(ctx, `INSERT INTO account_directory(db_user, server, db_type, client_ip, person_name, mail, department, manager_name, manager_mail, note, kind, source, created_by, updated_by, source_id, source_state, source_checked_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::varchar,$13::varchar,$14::bigint,$15::varchar, CASE WHEN $14::bigint IS NULL THEN NULL ELSE NOW() END) RETURNING `+cols,
		a.DBUser, a.Server, a.DBType, a.ClientIP, a.Name, a.Mail, a.Department, a.ManagerName, a.ManagerMail, a.Note, a.Kind, a.Source, actor, a.SourceID, srcState(a))
	out, err := scanAccount(row)
	if err != nil {
		if isUnique(err) {
			return Account{}, ErrDuplicate
		}
		return Account{}, err
	}
	return out, recordEvent(ctx, x, out.ID, "create", actor, nil, &out)
}

// Create adds a new rule (a must have been Normalized beforehand).
func (s *Store) Create(ctx context.Context, a Account, actor string) (Account, error) {
	if err := Normalize(&a); err != nil {
		return Account{}, err
	}
	db, err := s.conn()
	if err != nil {
		return Account{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	out, err := insertAccount(ctx, tx, a, actor)
	if err != nil {
		return Account{}, err
	}
	return out, tx.Commit()
}

// Get gives a single record.
func (s *Store) Get(ctx context.Context, id int64) (Account, error) {
	db, err := s.conn()
	if err != nil {
		return Account{}, err
	}
	a, err := scanAccount(db.QueryRowContext(ctx, "SELECT "+cols+" FROM account_directory WHERE id=$1 AND deleted_at IS NULL", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

func updateAccount(ctx context.Context, x execer, id int64, a Account, actor string) (Account, error) {
	before, err := scanAccount(x.QueryRowContext(ctx, "SELECT "+cols+" FROM account_directory WHERE id=$1 AND deleted_at IS NULL FOR UPDATE", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, err
	}
	out, err := scanAccount(x.QueryRowContext(ctx, `UPDATE account_directory SET db_user=$2, server=$3, db_type=$4, client_ip=$5, person_name=$6, mail=$7, department=$8,
 manager_name=$9, manager_mail=$10, note=$11, kind=$12, source=$13, updated_by=$14, updated_at=NOW(),
 source_id=$15, source_state=CASE WHEN $15::bigint IS NULL THEN CASE WHEN $13::varchar = 'ldap' THEN source_state ELSE '' END ELSE 'ok' END,
 source_checked_at=CASE WHEN $15::bigint IS NULL THEN CASE WHEN $13::varchar = 'ldap' THEN source_checked_at ELSE NULL END ELSE NOW() END WHERE id=$1 RETURNING `+cols,
		id, a.DBUser, a.Server, a.DBType, a.ClientIP, a.Name, a.Mail, a.Department, a.ManagerName, a.ManagerMail, a.Note, a.Kind, a.Source, actor, a.SourceID))
	if err != nil {
		if isUnique(err) {
			return Account{}, ErrDuplicate
		}
		return Account{}, err
	}
	return out, recordEvent(ctx, x, id, "update", actor, &before, &out)
}

// Update updates the record (scope fields included). a is Normalized beforehand.
func (s *Store) Update(ctx context.Context, id int64, a Account, actor string) (Account, error) {
	if err := Normalize(&a); err != nil {
		return Account{}, err
	}
	db, err := s.conn()
	if err != nil {
		return Account{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	out, err := updateAccount(ctx, tx, id, a, actor)
	if err != nil {
		return Account{}, err
	}
	return out, tx.Commit()
}

// Delete soft deletes the record (deleted_at); its previous state stays in the event table. A deleted scope can be added again.
func (s *Store) Delete(ctx context.Context, id int64, actor string) (Account, error) {
	db, err := s.conn()
	if err != nil {
		return Account{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	before, err := scanAccount(tx.QueryRowContext(ctx, "SELECT "+cols+" FROM account_directory WHERE id=$1 AND deleted_at IS NULL FOR UPDATE", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE account_directory SET deleted_at=NOW(), deleted_by=$2 WHERE id=$1", id, actor); err != nil {
		return Account{}, err
	}
	if err := recordEvent(ctx, tx, id, "delete", actor, &before, nil); err != nil {
		return Account{}, err
	}
	return before, tx.Commit()
}

// ImportOutcome, ApplyImport sonucudur.
type ImportOutcome struct {
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
}

func sameContent(a, b Account) bool {
	return a.Name == b.Name && a.Mail == b.Mail && a.Department == b.Department && a.ManagerName == b.ManagerName && a.ManagerMail == b.ManagerMail &&
		a.Note == b.Note && a.Kind == b.Kind
}

// Existing is the map of active records by scope key (import preview).
func (s *Store) Existing(ctx context.Context) (map[string]Account, error) {
	all, err := s.All(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[string]Account, len(all))
	for _, a := range all {
		m[a.ScopeKey()] = a
	}
	return m, nil
}

// ApplyImport adds or updates the normalized rows in a single transaction (an update if the scope key is the same).
func (s *Store) ApplyImport(ctx context.Context, rows []Account, actor string) (ImportOutcome, error) {
	var out ImportOutcome
	db, err := s.conn()
	if err != nil {
		return out, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback() //nolint:errcheck
	existing := map[string]Account{}
	{
		rs, err := tx.QueryContext(ctx, "SELECT "+cols+" FROM account_directory WHERE deleted_at IS NULL")
		if err != nil {
			return out, err
		}
		for rs.Next() {
			a, err := scanAccount(rs)
			if err != nil {
				rs.Close()
				return out, err
			}
			existing[a.ScopeKey()] = a
		}
		rs.Close()
		if err := rs.Err(); err != nil {
			return out, err
		}
	}
	for _, r := range rows {
		if err := Normalize(&r); err != nil {
			return out, err
		}
		if cur, ok := existing[r.ScopeKey()]; ok {
			if sameContent(cur, r) {
				out.Unchanged++
				continue
			}
			u, err := updateAccount(ctx, tx, cur.ID, r, actor)
			if err != nil {
				return out, err
			}
			existing[u.ScopeKey()] = u
			out.Updated++
			continue
		}
		c, err := insertAccount(ctx, tx, r, actor)
		if err != nil {
			return out, err
		}
		existing[c.ScopeKey()] = c
		out.Created++
	}
	return out, tx.Commit()
}

// Rules gives all active rules in resolution form.
func (s *Store) Rules(ctx context.Context) ([]Rule, error) {
	all, err := s.All(ctx)
	if err != nil {
		return nil, err
	}
	rules := make([]Rule, len(all))
	for i, a := range all {
		rules[i] = a.rule()
	}
	return rules, nil
}

// MappedUsers is the set of account names (lowercase) that have at least one active rule ("unmapped accounts" is its opposite).
func (s *Store) MappedUsers(ctx context.Context) (map[string]bool, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT DISTINCT lower(db_user) FROM account_directory WHERE deleted_at IS NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]bool{}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		m[u] = true
	}
	return m, rows.Err()
}

// Resolve is the Resolver contract: found is true only if the person was found and has an e-mail.
func (s *Store) Resolve(ctx context.Context, q Query) (Person, bool, error) {
	rs, err := s.ResolveMany(ctx, []Query{q})
	if err != nil || len(rs) == 0 {
		return Person{}, false, err
	}
	return rs[0].Person, rs[0].Found, nil
}

// ResolveMany reads the rule table once and resolves all queries.
func (s *Store) ResolveMany(ctx context.Context, qs []Query) ([]Result, error) {
	if len(qs) == 0 {
		return []Result{}, nil
	}
	rules, err := s.Rules(ctx)
	if err != nil {
		return nil, err
	}
	return ResolveManyNorm(rules, qs, s.normRule(ctx)), nil
}

func (s *Store) normRule(ctx context.Context) identnorm.Rule {
	if s == nil || s.Norm == nil {
		return identnorm.Rule{}
	}
	return s.Norm(ctx)
}

// ResolveManyFrom resolves many queries from the rule list (pure; only the built-in name forms).
func ResolveManyFrom(rules []Rule, qs []Query) []Result {
	return ResolveManyNorm(rules, qs, identnorm.Rule{})
}

// ResolveManyNorm is the form of ResolveManyFrom that also applies the customer rule. The account name in the query is tried in the order of identnorm.Forms: first as it is
// (an exact match wins), then the normalized forms (the "CORP\\johndoe" -> "johndoe" rule). Result.Matched is the account name of the matching rule.
func ResolveManyNorm(rules []Rule, qs []Query, rule identnorm.Rule) []Result {
	byUser := map[string][]Rule{}
	for _, r := range rules {
		k := strings.ToLower(strings.TrimSpace(r.DBUser))
		byUser[k] = append(byUser[k], r)
	}
	out := make([]Result, len(qs))
	for i, q := range qs {
		out[i] = Result{Query: q, Reason: ReasonUnmapped}
		for _, f := range identnorm.Forms(q.DBUser, rule) {
			rs := byUser[identnorm.Key(f)]
			if len(rs) == 0 {
				continue
			}
			fq := q
			fq.DBUser = f
			r := ResolveFrom(rs, fq)
			if r.Reason == ReasonUnmapped {
				continue
			}
			r.Query, r.Matched = q, f
			out[i] = r
			break
		}
	}
	return out
}

// SetSourceState marks the result of the last check of an entry from a source (LDAP/database); it does not touch the entry's person fields and does not delete it.
func (s *Store) SetSourceState(ctx context.Context, id int64, state string) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `UPDATE account_directory SET source_state=$2, source_checked_at=NOW() WHERE id=$1 AND deleted_at IS NULL`, id, state)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// srcState is the initial source state of the added entry: "ok" if it is from a database source, otherwise empty (the LDAP state is marked on its own path).
func srcState(a Account) string {
	if a.SourceID != nil {
		return "ok"
	}
	return a.SourceState
}
