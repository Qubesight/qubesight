// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
)

// InstallID is the random identifier an install makes for itself the first time something needs one (system_settings 'install_id', shared by
// the nodes of a cluster because it lives in PostgreSQL). It is NOT derived from the host, the licence or the customer, so it identifies no
// one; it only lets the update channel tell two installs behind one address apart for a soft limit (internal/updateauth/community.go).
func InstallID(ctx context.Context, db *sql.DB) (string, error) {
	if db == nil {
		return "", errors.New("no database")
	}
	read := func() (string, error) {
		var id string
		err := db.QueryRowContext(ctx, `SELECT COALESCE(value->>'id','') FROM system_settings WHERE key = 'install_id'`).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return id, err
	}
	id, err := read()
	if err != nil {
		return "", err
	}
	if installIDRe.MatchString(id) {
		return id, nil
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	nid := "qsi-" + hex.EncodeToString(b)
	// Two nodes racing: the first insert wins, both then read the same value.
	if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ('install_id', jsonb_build_object('id', $1::text), NOW())
		ON CONFLICT (key) DO UPDATE SET value = jsonb_build_object('id', $1::text), updated_at = NOW()
		WHERE COALESCE(system_settings.value->>'id','') = ''`, nid); err != nil {
		return "", err
	}
	if id, err = read(); err != nil || !installIDRe.MatchString(id) {
		return "", errors.New("install id could not be stored")
	}
	return id, nil
}

var installIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{7,63}$`)
