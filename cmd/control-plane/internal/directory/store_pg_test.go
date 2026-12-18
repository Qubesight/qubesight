// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// These tests are skipped if QUBESIGHT_TEST_POSTGRES_ADMIN_DSN is absent (testutil.Postgres).
func newPGStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db := testutil.Postgres(t)
	return NewStore(func() *sql.DB { return db }), db
}

func TestStoreCRUDDuplicateAndSoftDelete(t *testing.T) {
	s, db := newPGStore(t)
	ctx := context.Background()
	a, err := s.Create(ctx, Account{DBUser: "Scott", Name: "Scott T", Mail: "scott@x.io", Department: "R&D"}, "admin")
	if err != nil || a.ID == 0 || a.Kind != KindPerson || a.Source != SourceManual || a.CreatedBy != "admin" {
		t.Fatalf("%v %+v", err, a)
	}
	// the same scope (case-insensitive) collides; it works if the server scope is different
	if _, err := s.Create(ctx, Account{DBUser: "SCOTT", Name: "Dup"}, "admin"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("want duplicate, got %v", err)
	}
	if _, err := s.Create(ctx, Account{DBUser: "scott", Server: "db1", Name: "Scoped", Mail: "scoped@x.io"}, "admin"); err != nil {
		t.Fatal(err)
	}
	var ve *ValidationError
	if _, err := s.Create(ctx, Account{DBUser: "x", Name: "y", Mail: "bad"}, "admin"); !errors.As(err, &ve) {
		t.Fatalf("want validation error, got %v", err)
	}
	u, err := s.Update(ctx, a.ID, Account{DBUser: "scott", Name: "Scott Tiger", Mail: "scott@x.io", Kind: KindPerson, Source: SourceManual}, "mgr")
	if err != nil || u.Name != "Scott Tiger" || u.UpdatedBy != "mgr" {
		t.Fatalf("%v %+v", err, u)
	}
	// if an update hits the scope of another rule it is a conflict
	if _, err := s.Update(ctx, a.ID, Account{DBUser: "scott", Server: "DB1", Name: "x"}, "mgr"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("want duplicate on update, got %v", err)
	}
	list, total, err := s.List(ctx, ListFilter{Q: "tiger"})
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("%v %d %+v", err, total, list)
	}
	if _, total, _ = s.List(ctx, ListFilter{Q: "100%_"}); total != 0 {
		t.Fatal("like wildcard leaked")
	}
	p, ok, err := s.Resolve(ctx, Query{DBUser: "SCOTT", Server: "db1"})
	if err != nil || !ok || p.Name != "Scoped" {
		t.Fatalf("%v %v %+v", err, ok, p)
	}
	mapped, _ := s.MappedUsers(ctx)
	if !mapped["scott"] || mapped["ghost"] {
		t.Fatalf("%v", mapped)
	}
	if _, err := s.Delete(ctx, a.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted row visible: %v", err)
	}
	if _, err := s.Delete(ctx, a.ID, "admin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double delete: %v", err)
	}
	// silinen kapsam yeniden eklenebilir
	if _, err := s.Create(ctx, Account{DBUser: "scott", Name: "Again"}, "admin"); err != nil {
		t.Fatalf("recreate after soft delete: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM account_directory_events WHERE account_id=$1`, a.ID).Scan(&n); err != nil || n != 3 {
		t.Fatalf("events for first row = %d (%v), want create+update+delete", n, err)
	}
}

func TestStoreApplyImportUpsert(t *testing.T) {
	s, _ := newPGStore(t)
	ctx := context.Background()
	if _, err := s.Create(ctx, Account{DBUser: "a", Name: "A", Mail: "a@x.io"}, "admin"); err != nil {
		t.Fatal(err)
	}
	out, err := s.ApplyImport(ctx, []Account{
		{DBUser: "A", Name: "A", Mail: "a@x.io", Source: SourceManual}, // same content
		{DBUser: "a", Server: "s1", Name: "A2", Mail: "a2@x.io", Source: SourceCSV},
		{DBUser: "b", Name: "B", Mail: "b@x.io", Source: SourceCSV},
	}, "admin")
	if err != nil || out.Created != 2 || out.Unchanged != 1 || out.Updated != 0 {
		t.Fatalf("%v %+v", err, out)
	}
	out, err = s.ApplyImport(ctx, []Account{{DBUser: "b", Name: "B Changed", Mail: "b@x.io", Source: SourceCSV}}, "admin")
	if err != nil || out.Updated != 1 {
		t.Fatalf("%v %+v", err, out)
	}
	// a bad row rolls back the whole import (a single transaction)
	if _, err := s.ApplyImport(ctx, []Account{{DBUser: "c", Name: "C", Mail: "c@x.io"}, {DBUser: "d", Name: "D", Mail: "bad"}}, "admin"); err == nil {
		t.Fatal("bad row accepted")
	}
	if _, total, _ := s.List(ctx, ListFilter{Q: "c@x.io"}); total != 0 {
		t.Fatal("partial import not rolled back")
	}
}

// 2.0.121 (migration 080): source "db" is accepted, the check state of an LDAP/db entry is marked (not deleted), normalized resolution.
func TestSourceStateFlagAndNormalisedResolve(t *testing.T) {
	s, _ := newPGStore(t)
	ctx := context.Background()
	a, err := s.Create(ctx, Account{DBUser: "johndoe", Name: "A G", Mail: "ag@x.io", Source: SourceLDAP}, "admin")
	if err != nil || a.SourceState != "" || a.SourceCheckedAt != nil {
		t.Fatalf("%v %+v", err, a)
	}
	if _, err := s.Create(ctx, Account{DBUser: "u9", Name: "D B", Mail: "d@x.io", Source: SourceDB}, "admin"); err != nil {
		t.Fatalf("source db must be accepted: %v", err)
	}
	if err := s.SetSourceState(ctx, a.ID, "not_found"); err != nil {
		t.Fatal(err)
	}
	g, err := s.Get(ctx, a.ID)
	if err != nil || g.SourceState != "not_found" || g.SourceCheckedAt == nil || g.Mail != "ag@x.io" {
		t.Fatalf("flagged, not deleted, content kept: %v %+v", err, g)
	}
	if err := s.SetSourceState(ctx, 999999, "ok"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	// the resolver normalizes (no Store.Norm: only the built-in forms)
	for _, in := range []string{"johndoe", "CORP\\JOHNDOE", "corp/johndoe", "johndoe@example.com"} {
		p, ok, err := s.Resolve(ctx, Query{DBUser: in})
		if err != nil || !ok || p.Mail != "ag@x.io" {
			t.Errorf("%q: %v %v %+v", in, err, ok, p)
		}
	}
}
