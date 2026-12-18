// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// GDM_SENTENCE is the Guardium source of the command verb. Daily archives can
// carry a construct's sentence in a different file than its SQL instance, so
// keep a device-scoped lookup instead of rewriting the activity log.
const guardiumSentenceLookupDDL = `CREATE TABLE IF NOT EXISTS guardium_sentence_lookup (
	device String,
	construct_id String,
	verb String,
	depth Int32,
	updated_at DateTime64(3) DEFAULT now64(3)
) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (device, construct_id)`

const guardiumSentenceJoinDDL = `CREATE TABLE IF NOT EXISTS guardium_sentence_join (
	device String,
	construct_id String,
	verb String
) ENGINE = Join(ANY, LEFT, device, construct_id) SETTINGS join_any_take_last_row = 1`

const guardiumSentenceGlobalJoinDDL = `CREATE TABLE IF NOT EXISTS guardium_sentence_global_join (
	construct_id String,
	verb String
) ENGINE = Join(ANY, LEFT, construct_id) SETTINGS join_any_take_last_row = 1`

func (gm *GuardiumManager) ensureGuardiumSentenceLookup(ctx context.Context) error {
	gm.sentenceLookupMu.Lock()
	if gm.sentenceLookupReady {
		gm.sentenceLookupMu.Unlock()
		gm.maybeRefreshSentenceJoin(ctx)
		return nil
	}
	defer gm.sentenceLookupMu.Unlock()
	if err := gm.Repo.Conn.Exec(ctx, guardiumSentenceLookupDDL); err != nil {
		return fmt.Errorf("Guardium cümle eşleme tablosu: %w", err)
	}
	if err := gm.Repo.Conn.Exec(ctx, guardiumSentenceJoinDDL); err != nil {
		return fmt.Errorf("Guardium cümle eşleme önbelleği: %w", err)
	}
	if err := gm.Repo.Conn.Exec(ctx, guardiumSentenceGlobalJoinDDL); err != nil {
		return fmt.Errorf("Guardium genel fiil eşleme önbelleği: %w", err)
	}
	var cached uint64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM guardium_sentence_join").Scan(&cached); err != nil {
		return err
	}
	if cached == 0 {
		if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_sentence_join
			SELECT device, construct_id, verb FROM guardium_sentence_lookup FINAL`); err != nil {
			return fmt.Errorf("Guardium cümle eşleme önbelleği yüklenemedi: %w", err)
		}
	}
	var globalCached uint64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM guardium_sentence_global_join").Scan(&globalCached); err != nil {
		return err
	}
	if globalCached == 0 {
		if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_sentence_global_join
			SELECT construct_id, if(uniqExact(verb) = 1, any(verb), '') FROM guardium_sentence_lookup FINAL
			WHERE notEmpty(construct_id) AND notEmpty(verb)
			GROUP BY construct_id`); err != nil {
			return fmt.Errorf("Guardium genel fiil eşlemesi yüklenemedi: %w", err)
		}
	}
	gm.sentenceLookupReady = true
	gm.sentenceJoinRefreshedAt = time.Now()
	return nil
}

type guardiumSentenceVerb struct {
	verb      string
	depth     int32
	ambiguous bool
}

func (gm *GuardiumManager) foldGuardiumSentences(ctx context.Context, mysql *sql.DB, device string) error {
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		return err
	}
	rows, err := mysql.QueryContext(ctx, `SELECT CONSTRUCT_ID, VERB, DEPTH
		FROM AGG_TMP.GDM_SENTENCE WHERE CONSTRUCT_ID <> '' AND VERB <> ''`)
	if err != nil {
		return err
	}
	changes := make(map[string]guardiumSentenceVerb)
	for rows.Next() {
		var cid, verb string
		var depth int32
		if err := rows.Scan(&cid, &verb, &depth); err != nil {
			rows.Close()
			return err
		}
		verb = strings.TrimSpace(verb)
		if verb == "" {
			continue
		}
		old, ok := changes[cid]
		switch {
		case !ok || depth < old.depth:
			changes[cid] = guardiumSentenceVerb{verb: verb, depth: depth}
		case depth == old.depth && verb != old.verb:
			old.ambiguous = true
			changes[cid] = old
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(changes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(changes))
	for cid := range changes {
		ids = append(ids, cid)
	}
	previous := make(map[string]guardiumSentenceVerb)
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		oldRows, err := gm.Repo.Conn.Query(ctx, `SELECT construct_id, verb, depth FROM guardium_sentence_lookup FINAL
			WHERE device = ? AND construct_id IN (?)`, device, ids[start:end])
		if err != nil {
			return err
		}
		for oldRows.Next() {
			var cid string
			var old guardiumSentenceVerb
			if err := oldRows.Scan(&cid, &old.verb, &old.depth); err != nil {
				oldRows.Close()
				return err
			}
			previous[cid] = old
		}
		if err := oldRows.Err(); err != nil {
			oldRows.Close()
			return err
		}
		oldRows.Close()
	}
	changedIDs := make([]string, 0)
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `INSERT INTO guardium_sentence_lookup
		(device, construct_id, verb, depth, updated_at)`)
	if err != nil {
		return err
	}
	for cid, entry := range changes {
		if entry.ambiguous {
			continue // Multiple source verbs at the same root depth: no invented winner.
		}
		old, ok := previous[cid]
		if ok && old.depth <= entry.depth && old.verb != "" {
			continue
		}
		if err := batch.Append(device, cid, entry.verb, entry.depth, time.Now()); err != nil {
			batch.Abort()
			return err
		}
		changedIDs = append(changedIDs, cid)
	}
	if len(changedIDs) == 0 {
		batch.Abort()
		return nil
	}
	if err := batch.Send(); err != nil {
		return err
	}
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_sentence_join
		SELECT device, construct_id, verb FROM guardium_sentence_lookup FINAL
		WHERE device = ? AND construct_id IN (?)`, device, changedIDs); err != nil {
		return err
	}
	return gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_sentence_global_join
		SELECT construct_id, if(uniqExact(verb) = 1, any(verb), '') FROM guardium_sentence_lookup FINAL
		WHERE construct_id IN (?) AND notEmpty(verb)
		GROUP BY construct_id`, changedIDs)
}
