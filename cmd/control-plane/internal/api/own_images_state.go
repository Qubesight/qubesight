// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

// The signed record of the images QubeSight builds itself (internal/ownimages: MinIO qs4, Patroni, keepalived). The update service of the install node holds it (it came
// with the signed patch or with the offline package); this process reads it from there, verifies it against the embedded release keys itself and keeps the signed bytes in
// system_settings, so that a node without an update service (a cluster member, the witness) finds the same record in the shared database. Every use verifies the signature
// again: a changed database row verifies as nothing. No record (a release before 2.0.141, or an installation that has neither a patch nor a package with one): the callers
// behave as they always did.

const settingOwnImages = "own_infra_images" // system_settings: {"record":"<json>","signature":"<json>"}

// ownImagesTrust is the trust store the record is verified against: the embedded release keys (tests replace it).
var ownImagesTrust = patch.DefaultTrustStore

type ownCandidate struct{ record, sig []byte }

// pickOwnRecord returns the newest candidate that verifies (an unverifiable one is skipped, never used).
func pickOwnRecord(trust *patch.TrustStore, cands ...ownCandidate) (*ownimages.Record, ownCandidate) {
	var best *ownimages.Record
	var from ownCandidate
	for _, c := range cands {
		if len(c.record) == 0 {
			continue
		}
		r, err := ownimages.Verify(trust, c.record, c.sig)
		if err != nil {
			continue
		}
		if ownimages.Newer(r, best) {
			best, from = r, c
		}
	}
	return best, from
}

// fetchUpdaterOwnImages asks the update service of this node for its record (ok=false: no update service, or it did not answer).
func fetchUpdaterOwnImages(ctx context.Context) (ownCandidate, bool) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("UPDATER_URL")), "/")
	token := strings.TrimSpace(os.Getenv("UPDATER_API_TOKEN"))
	if base == "" || token == "" {
		return ownCandidate{}, false
	}
	rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, base+"/v1/own-images", nil)
	if err != nil {
		return ownCandidate{}, false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return ownCandidate{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ownCandidate{}, false
	}
	var v struct{ Record, Signature string }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&v); err != nil || v.Record == "" {
		return ownCandidate{}, false
	}
	return ownCandidate{[]byte(v.Record), []byte(v.Signature)}, true
}

// ownImageRecord is the record in force for this installation ("nil": none). A record fetched from the update service is verified and then kept in the database.
func (a *Assurance) ownImageRecord(ctx context.Context) *ownimages.Record {
	trust := ownImagesTrust()
	cands := []ownCandidate{}
	if c, ok := fetchUpdaterOwnImages(ctx); ok {
		cands = append(cands, c)
	}
	db := a.pg()
	stored, haveStored := readOwnImagesSetting(ctx, db)
	if haveStored {
		cands = append(cands, stored)
	}
	rec, from := pickOwnRecord(trust, cands...)
	if rec != nil && db != nil && (!haveStored || string(from.record) != string(stored.record)) {
		writeOwnImagesSetting(ctx, db, from)
	}
	return rec
}

// signedOwnImage is the signed identity of one image (ok=false: no record, or it does not list the image).
func (a *Assurance) signedOwnImage(ctx context.Context, ref string) (ownimages.Image, bool) {
	return a.ownImageRecord(ctx).Lookup(ref)
}

func readOwnImagesSetting(ctx context.Context, db *sql.DB) (ownCandidate, bool) {
	if db == nil {
		return ownCandidate{}, false
	}
	cx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var raw string
	if err := db.QueryRowContext(cx, `SELECT value #>> '{}' FROM system_settings WHERE key = $1`, settingOwnImages).Scan(&raw); err != nil {
		_ = errors.Is(err, sql.ErrNoRows) // absent or unreadable: no stored record
		return ownCandidate{}, false
	}
	var v struct{ Record, Signature string }
	if json.Unmarshal([]byte(raw), &v) != nil || v.Record == "" {
		return ownCandidate{}, false
	}
	return ownCandidate{[]byte(v.Record), []byte(v.Signature)}, true
}

func writeOwnImagesSetting(ctx context.Context, db *sql.DB, c ownCandidate) {
	b, _ := json.Marshal(struct {
		Record    string `json:"record"`
		Signature string `json:"signature"`
	}{string(c.record), string(c.sig)})
	cx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, _ = db.ExecContext(cx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, to_jsonb($2::text), NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingOwnImages, string(b))
}
