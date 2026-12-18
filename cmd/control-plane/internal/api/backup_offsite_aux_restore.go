// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// READING BACK the quarantine / record copies on SFTP (2.0.138 N3). offsiteCopyAux writes these objects encrypted; when the locked store is lost (a new, empty store) PostgreSQL still says "sealed"
// and every version check (checkQuarantinePins) would fail forever on those days: there was no step that wrote back from the copy. restoreOffsiteAux is that step: from the SFTP copy it writes
// the quarantine files, the decision record (manifest) and the late row records to the new locked store, extends the lock to the target of the daily files (ColdYears), re-pins the NEW object versions
// in the manifest and in PostgreSQL and compares the row digest with the one the decision pinned. An object that is sound in the store (whose pinned version is readable) is not touched.

// OffsiteAuxRestore is the result of the write-back.
type OffsiteAuxRestore struct {
	Decisions int      `json:"decisions"` // number of decisions looked at
	Intact    int      `json:"intact"`    // decisions whose files and record are already sound in the store
	Files     int      `json:"files"`     // quarantine files written back
	Manifests int      `json:"manifests"` // decision records written back
	Records   int      `json:"records"`   // late row records written back
	Failed    []string `json:"failed,omitempty"`
}

// objectIntact: that the object (the version if given) is readable in the locked store.
func objectIntact(ctx context.Context, st *coldtier.Store, key, version string) bool {
	rc, err := st.Open(ctx, key, version)
	if err != nil {
		return false
	}
	rc.Close()
	return true
}

// openOffsitePlain opens the encrypted copy in the backup location and gives it as a decrypted stream.
func openOffsitePlain(ctx context.Context, dest backupdest.Destination, destKey string, keys [][]byte) (io.Reader, io.Closer, error) {
	rc, err := dest.Get(ctx, destKey)
	if err != nil {
		return nil, nil, err
	}
	br, k := backup.PickKey(rc, keys...)
	plain, err := backup.Decrypt(br, k)
	if err != nil {
		rc.Close()
		return nil, nil, wrapL("açılamadı: ", "could not be opened: ", err)
	}
	return plain, rc, nil
}

// stageOffsitePlain decrypts the encrypted copy into a temporary file (authentication completes) and returns the file rewound to the start and its size; the caller Closes (the file is deleted when closed).
func stageOffsitePlain(ctx context.Context, dest backupdest.Destination, destKey string, keys [][]byte) (int64, *tempFile, error) {
	r, c, err := openOffsitePlain(ctx, dest, destKey, keys)
	if err != nil {
		return 0, nil, err
	}
	defer c.Close()
	f, err := os.CreateTemp("", "qs-offsite-aux-*")
	if err != nil {
		return 0, nil, err
	}
	tf := &tempFile{File: f}
	n, err := io.Copy(f, r)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		tf.Close()
		return 0, nil, wrapL("okunamadı (kesilmiş ya da kurcalanmış): ", "could not be read (truncated or tampered with): ", err)
	}
	return n, tf, nil
}

// tempFile is a temporary file that deletes itself when closed.
type tempFile struct{ *os.File }

func (t *tempFile) Close() error {
	err := t.File.Close()
	_ = os.Remove(t.File.Name())
	return err
}

func readOffsitePlain(ctx context.Context, dest backupdest.Destination, destKey string, keys [][]byte, limit int64) ([]byte, error) {
	r, c, err := openOffsitePlain(ctx, dest, destKey, keys)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, wrapL("okunamadı (kesilmiş ya da kurcalanmış): ", "could not be read (truncated or tampered with): ", err)
	}
	return b, nil
}

// restoreOffsiteAux: see the file header. If the locked store is not configured or is off it does nothing. A decision that cannot be written back (no copy, could not be decrypted, digest did not match) does not stop the job:
// it is written to Failed and the other decisions continue; a store/PostgreSQL access error returns as err (the job is retried).
func (s *BackupService) restoreOffsiteAux(ctx context.Context, dest backupdest.Destination, keys [][]byte) (OffsiteAuxRestore, error) {
	var rep OffsiteAuxRestore
	cold := s.a.ColdTier
	if cold == nil {
		return rep, nil
	}
	cc, _, err := cold.Config(ctx)
	if err != nil || !cc.Enabled() {
		return rep, nil
	}
	st, err := coldtier.Open(cc)
	if err != nil {
		return rep, err
	}
	if _, err := st.Ensure(ctx); err != nil {
		return rep, wrapL("kilitli depo hazırlanamadı: ", "the locked store could not be prepared: ", err)
	}
	objs, err := dest.List(ctx, destQuarantineDir)
	if err != nil {
		return rep, err
	}
	ids := map[int64]bool{}
	for _, o := range objs {
		rest := strings.TrimPrefix(o.Key, destQuarantineDir)
		if n, err := strconv.ParseInt(strings.SplitN(rest, "/", 2)[0], 10, 64); err == nil && n > 0 {
			ids[n] = true
		}
	}
	type pgRow struct {
		digest, mver string
		files        []ColdQuarantineFile
	}
	have := map[int64]pgRow{}
	hr, err := s.db().QueryContext(ctx, `SELECT id, digest, files, manifest_version FROM cold_late_exceptions WHERE state = 'sealed'`)
	if err != nil {
		return rep, err
	}
	for hr.Next() {
		var id int64
		var r pgRow
		var fj []byte
		if err := hr.Scan(&id, &r.digest, &fj, &r.mver); err != nil {
			hr.Close()
			return rep, err
		}
		_ = json.Unmarshal(fj, &r.files)
		have[id] = r
		ids[id] = true
	}
	hr.Close()
	order := make([]int64, 0, len(ids))
	for id := range ids {
		order = append(order, id)
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	var ex *coldExporter
	target := cc.DailyRetainUntil(time.Now())
	unknownToPG := false
	fail := func(id int64, why string) {
		rep.Failed = append(rep.Failed, fmt.Sprintf("#%d: %s", id, why))
		log.Printf("[backup] could not write the quarantine copy back (decision #%d): %s", id, why)
	}
	// lock: extends the lock of the new object to the target and verifies that its version is locked.
	lock := func(key, ver string) error {
		if _, err := st.ExtendRetention(ctx, key, target); err != nil {
			return errLf("kilit uzatılamadı (%s): %w", "the lock could not be extended (%s): %w", key, err)
		}
		if mode, until, err := st.RetentionOf(ctx, key, ver); err != nil || mode == "" || until.Before(target) {
			return errLf("kilit hedeften kısa ya da yok (%s)", "the lock is missing or shorter than the target (%s)", key)
		}
		return nil
	}
	for _, id := range order {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		rep.Decisions++
		row, inPG := have[id]
		mkey := quarantineManifestKey(id)
		mdest := fmt.Sprintf("%s%d/manifest.json.qsb", destQuarantineDir, id)
		// Is it sound? If the pinned version of the files and the record are readable it is not touched.
		manOK := false
		if inPG {
			if row.mver == "" {
				ok, e := st.Exists(ctx, mkey)
				manOK = ok && e == nil
			} else {
				manOK = objectIntact(ctx, st, mkey, row.mver)
			}
		}
		intact := inPG && len(row.files) > 0 && manOK
		if intact {
			for _, f := range row.files {
				if f.Version == "" {
					if ok, e := st.Exists(ctx, f.Key); !ok || e != nil {
						intact = false
					}
				} else if !objectIntact(ctx, st, f.Key, f.Version) {
					intact = false
				}
			}
		}
		if intact {
			rep.Intact++
			continue
		}
		mb, err := readOffsitePlain(ctx, dest, mdest, keys, 4<<20)
		if err != nil {
			fail(id, "karar kaydının SFTP kopyası yok ya da okunamadı ("+mdest+"): "+err.Error())
			continue
		}
		var man quarantineManifest
		if err := json.Unmarshal(mb, &man); err != nil || man.Kind != "quarantine" || man.ID != id || len(man.Files) == 0 {
			fail(id, "karar kaydının SFTP kopyası tutarsız")
			continue
		}
		if inPG && row.digest != man.Digest {
			fail(id, fmt.Sprintf("PostgreSQL'deki karar özeti (%s) SFTP kaydındakinden (%s) farklı: geri yazılmadı", row.digest, man.Digest))
			continue
		}
		files := append([]ColdQuarantineFile(nil), man.Files...)
		if inPG && len(row.files) > 0 {
			files = append([]ColdQuarantineFile(nil), row.files...)
		}
		restored, bad := 0, ""
		for i := range files {
			f := &files[i]
			if f.Version != "" && objectIntact(ctx, st, f.Key, f.Version) {
				continue
			}
			if f.Version == "" {
				if ok, e := st.Exists(ctx, f.Key); ok && e == nil {
					continue
				}
			}
			// The decrypted content is taken into a temporary file FIRST: decryption authenticates (a truncated / tampered copy fails here) and nothing is written to the locked store (a locked corrupt version could not be deleted);
			// also the size is known (an upload of unknown size allocates a multipart buffer on a large file).
			size, tmp, err := stageOffsitePlain(ctx, dest, fmt.Sprintf("%s%d/%s.qsb", destQuarantineDir, id, path.Base(f.Key)), keys)
			if err != nil {
				bad = f.Key + " SFTP kopyası okunamadı: " + err.Error()
				break
			}
			ver, err := st.Put(ctx, f.Key, tmp, size, "application/octet-stream")
			tmp.Close()
			if err != nil {
				return rep, fmt.Errorf("%s kilitli depoya yazılamadı: %w", f.Key, err)
			}
			if err := lock(f.Key, ver); err != nil {
				return rep, err
			}
			f.Version, f.ReadVersion = ver, ver
			restored++
		}
		if bad != "" {
			fail(id, bad)
			continue
		}
		// The row digest must be the same as the one the decision pinned (the files are read from the new store).
		pinned, ok := parseTupleDigest(man.Digest)
		if !ok {
			fail(id, "kararın özeti okunamadı")
			continue
		}
		if ex == nil {
			if ex, err = newColdExporter(ctx, cold, cc, st); err != nil {
				return rep, err
			}
		}
		if err := ex.verifyQuarantineFiles(ctx, files, pinned); err != nil {
			if errors.Is(err, errQuarantineMismatch) {
				fail(id, "geri yazılan karantina dosyalarının özeti kararınkinden farklı: "+locOfErr(err).EN)
				continue
			}
			return rep, err
		}
		// The decision record: rewritten with the NEW file versions (the version ids in the SFTP copy belong to the lost store).
		man.Files = files
		mver, err := st.PutJSONVersion(ctx, mkey, man)
		if err != nil {
			return rep, wrapL("karar kaydı kilitli depoya yazılamadı: ", "the decision record could not be written to the locked store: ", err)
		}
		if err := lock(mkey, mver); err != nil {
			return rep, err
		}
		fj, _ := json.Marshal(files)
		if inPG {
			if _, err := s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET files = $2::jsonb, manifest_key = $3, object_key = $3, manifest_version = $4, manifest_read_version = $4 WHERE id = $1 AND state = 'sealed'`,
				id, string(fj), mkey, mver); err != nil {
				return rep, err
			}
		} else {
			unknownToPG = true
		}
		rep.Files += restored
		rep.Manifests++
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_quarantine_restored_from_offsite", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "high",
			TargetType: "cold_late_exception", TargetID: strconv.FormatInt(id, 10), Details: map[string]any{"files": len(files), "restored_files": restored, "rows": man.Rows, "digest": man.Digest, "manifest": mkey, "in_postgres": inPG}})
		log.Printf("[backup] decision #%d: %d quarantine files and the decision record were written back from the SFTP copy to the locked store, locked, and their versions pinned again (digest verified)", id, restored)
	}
	if unknownToPG {
		// Decisions with no counterpart in PostgreSQL (PostgreSQL was lost too): written back from the records in the locked store with their own ids.
		if ks, err := st.List(ctx, quarantinePrefix, 0); err == nil {
			if _, err := cold.catchUpQuarantines(ctx, s.db(), st, ks); err != nil {
				return rep, err
			}
		}
	}
	if err := s.restoreOffsiteRecords(ctx, dest, keys, st, lock, &rep); err != nil {
		return rep, err
	}
	return rep, nil
}

// restoreOffsiteRecords: writes back from the SFTP copy the persistent late row records (the object_keys in PostgreSQL) that are not in the locked store.
func (s *BackupService) restoreOffsiteRecords(ctx context.Context, dest backupdest.Destination, keys [][]byte, st *coldtier.Store, lock func(key, ver string) error, rep *OffsiteAuxRestore) error {
	rr, err := s.db().QueryContext(ctx, `SELECT id, object_key FROM cold_late_completions WHERE object_key <> '' ORDER BY id`)
	if err != nil {
		return err
	}
	type rec struct {
		id  int64
		key string
	}
	var recs []rec
	for rr.Next() {
		var r rec
		if err := rr.Scan(&r.id, &r.key); err != nil {
			rr.Close()
			return err
		}
		recs = append(recs, r)
	}
	rr.Close()
	for _, r := range recs {
		if ok, err := st.Exists(ctx, r.key); err != nil {
			return err
		} else if ok {
			continue
		}
		b, err := readOffsitePlain(ctx, dest, destRecordsDir+path.Base(r.key)+".qsb", keys, 8<<20)
		var obj lateRecordObject
		if err != nil || json.Unmarshal(b, &obj) != nil || obj.Version < 1 || obj.ID != r.id {
			why := "SFTP kopyası tutarsız"
			if err != nil {
				why = err.Error()
			}
			rep.Failed = append(rep.Failed, fmt.Sprintf("kayıt %s: %s", r.key, why))
			log.Printf("[backup] could not write the late row record back (%s): %s", r.key, why)
			continue
		}
		ver, err := st.Put(ctx, r.key, bytes.NewReader(b), int64(len(b)), "application/json")
		if err != nil {
			return fmt.Errorf("%s kilitli depoya yazılamadı: %w", r.key, err)
		}
		if err := lock(r.key, ver); err != nil {
			return err
		}
		rep.Records++
	}
	return nil
}
