// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Shared by the Community live ingest (SNMP apply writes Guardium policy actions, guardium_smtp.go), the Community noise/ignore flow and the
// Enterprise policy/group management handlers (guardium_policies_ee.go, guardium_groups*_ee.go, guardium_sync_handlers_ee.go).

package api

import (
	"context"
	"database/sql"
	"errors"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"time"
)

// Existing ClickHouse groups are copied exactly once, preserving groups after
// a Guardium integration is removed. The marker prevents deleted rows returning.
func (gm *GuardiumManager) ensurePostgresGroups(ctx context.Context) error {
	db := gm.getDB()
	if db == nil {
		return errors.New("PostgreSQL grup kataloğu kullanılamıyor")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(73119009)"); err != nil {
		return err
	}
	var done bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM qubesight_group_catalog_state WHERE key = 'legacy_ch_migration')").Scan(&done); err != nil {
		return err
	}
	if done {
		return tx.Commit()
	}
	// The ClickHouse group copy of earlier versions is transferred once (the table does not exist on a new install).
	legacy := false
	if gm.Repo != nil && gm.Repo.Conn != nil {
		if legacy, err = chTableExists(ctx, gm.Repo.Conn, "guardium_groups"); err != nil {
			return err
		}
	}
	if legacy {
		rows, err := gm.Repo.Conn.Query(ctx, `SELECT group_id, description, type, type_id, application, tuple_count, hierarchical,
   created_at, updated_at FROM guardium_groups FINAL`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var desc, typ, app string
			var typeID int32
			var tuple uint32
			var hier uint8
			var created, updated time.Time
			if err = rows.Scan(&id, &desc, &typ, &typeID, &app, &tuple, &hier, &created, &updated); err != nil {
				rows.Close()
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO qubesight_groups
    (group_id, description, type, type_id, application, tuple_count, hierarchical, source, created_at, updated_at)
    VALUES ($1,$2,$3,$4,$5,$6,$7,'guardium',$8,$9) ON CONFLICT (group_id) DO NOTHING`,
				id, desc, typ, typeID, app, tuple, hier != 0, created, updated)
			if err != nil {
				rows.Close()
				return err
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		hasMembers, err := chTableExists(ctx, gm.Repo.Conn, "guardium_group_members")
		if err != nil {
			return err
		}
		if hasMembers {
			if err := copyLegacyGroupMembers(ctx, gm.Repo.Conn, tx); err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `SELECT setval('qubesight_group_id_seq',
		GREATEST((SELECT COALESCE(MAX(group_id), 0) FROM qubesight_groups), 999999999), true)`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO qubesight_group_catalog_state (key,value)
  VALUES ('legacy_ch_migration','complete')`); err != nil {
		return err
	}
	return tx.Commit()
}

// copyLegacyGroupMembers adds the old ClickHouse group members to the PostgreSQL catalogue (a member without a group is skipped).
func copyLegacyGroupMembers(ctx context.Context, ch driver.Conn, tx *sql.Tx) error {
	members, err := ch.Query(ctx, "SELECT group_id, member, description, created_at FROM guardium_group_members FINAL")
	if err != nil {
		return err
	}
	defer members.Close()
	for members.Next() {
		var id int64
		var member, desc string
		var created time.Time
		if err := members.Scan(&id, &member, &desc, &created); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO qubesight_group_members (group_id, member, description, created_at)
			SELECT $1,$2,$3,$4 WHERE EXISTS (SELECT 1 FROM qubesight_groups WHERE group_id=$1)
			ON CONFLICT DO NOTHING`, id, member, desc, created); err != nil {
			return err
		}
	}
	return members.Err()
}

// groupSyncJob holds the background state of the full group synchronisation
// (since the member copy can take minutes with 341+ groups it returns at request time,
// the UI polls the state endpoint).
type groupSyncJob struct {
	running       bool
	phase         string // "groups" | "members" | "push" | "done" | "error"
	groupsTotal   int
	groupsDone    int
	memberGroups  int
	pendingPushed int
	message       string
	err           string
	startedAt     time.Time
	finishedAt    time.Time
}
