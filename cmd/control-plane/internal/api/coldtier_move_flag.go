// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Archive-moving flag (2.0.140): during the cutover window (a few minutes) the archive cannot be read. When the reachability gate (coldtier_reach.go) sees the flag it counts the store as "closed, reason
// moving": reports show live data and give the note "Archive is being moved: unreadable for a few minutes"; background jobs and ClickHouse statements do not start.

const (
	settingColdMoving = "cold_tier_moving"
	reachReasonMoving = "moving"
	movingFlagTTL     = 3 * time.Second
	// movingFlagMaxAge: if the flag is older than this (the move job died and nobody took over) it is ignored: so that the archive does not stay closed forever.
	movingFlagMaxAge = 2 * time.Hour
)

// coldMoving: the cold_tier_moving record.
type coldMoving struct {
	MoveID int64     `json:"move_id"`
	Target string    `json:"target"` // witness | s3
	Since  time.Time `json:"since"`
}

func archiveMovingText(days int) (string, string) {
	return "Arşiv taşınıyor: birkaç dakika okunamaz. Canlı veriden gelen sonuçlar gösteriliyor.",
		"The archive is being moved: unreadable for a few minutes. Results from live data are shown."
}

// refreshMoving reads the flag from PostgreSQL at most once per movingFlagTTL.
func (s *ColdTierService) refreshMoving(ctx context.Context) {
	db := s.db()
	if db == nil {
		return
	}
	g := &s.reach
	g.mu.Lock()
	if time.Since(g.movingAt) < movingFlagTTL {
		g.mu.Unlock()
		return
	}
	g.movingAt = time.Now()
	g.mu.Unlock()
	mv := readMovingFlag(ctx, db)
	g.mu.Lock()
	g.moving = mv
	g.movingAt = time.Now()
	g.mu.Unlock()
}

func readMovingFlag(ctx context.Context, db *sql.DB) *coldMoving {
	var raw []byte
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := db.QueryRowContext(cctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdMoving).Scan(&raw); err != nil {
		return nil
	}
	var m coldMoving
	if json.Unmarshal(raw, &m) != nil || m.MoveID == 0 || time.Since(m.Since) > movingFlagMaxAge {
		return nil
	}
	return &m
}

// setMovingFlag / clearMovingFlag: the move job opens/closes the window (idempotent). This process sees the flag immediately; the others after at most movingFlagTTL.
func (a *Assurance) setMovingFlag(ctx context.Context, m coldMoving) error {
	db := a.pg()
	if db == nil {
		return errNoDB
	}
	raw, _ := json.Marshal(m)
	if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingColdMoving, string(raw)); err != nil {
		return errLf("taşıma bayrağı yazılamadı: %w", "the move flag could not be written: %w", err)
	}
	a.noteMoving(&m)
	return nil
}

func (a *Assurance) clearMovingFlag(ctx context.Context) error {
	db := a.pg()
	if db == nil {
		return errNoDB
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, settingColdMoving); err != nil {
		return err
	}
	a.noteMoving(nil)
	return nil
}

func (a *Assurance) noteMoving(m *coldMoving) {
	if a.ColdTier == nil {
		return
	}
	g := &a.ColdTier.reach
	g.mu.Lock()
	g.moving, g.movingAt = m, time.Now()
	g.mu.Unlock()
}

// coldIsMoving: is the archive being moved right now (manual archive actions return 409).
func (a *Assurance) coldIsMoving(ctx context.Context) bool {
	db := a.pg()
	return db != nil && readMovingFlag(ctx, db) != nil
}
