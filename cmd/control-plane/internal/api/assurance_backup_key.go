// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/backupkey"
	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/secrets"
)

// Backup password: backup files are encrypted with a key derived from the password the administrator sets (internal/backupkey). So that scheduled
// backups can be taken without asking for the password, the server stores the derived key encrypted with its own key (backup_keys, migration 037). When the password
// changes the old key is "retired" but not deleted: old backups can still be verified and restored on this server.

// ErrNoBackupPassphrase: no backup password has been set.
var ErrNoBackupPassphrase = errL("yedek parolası belirlenmemiş: Yedekleme ayarlarında bir yedek parolası girin", "no backup passphrase is set: enter a backup passphrase in the backup settings")

// BackupKeyStatus is the state of the password (contains no secret).
type BackupKeyStatus struct {
	Set       bool      `json:"set"`
	KeyID     string    `json:"key_id,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"`
	Hint      string    `json:"hint,omitempty"`
	// Default: the administrator did not set a password, backups are encrypted with the default password (backupkey.DefaultPassphrase).
	Default bool `json:"default"`
	Retired int  `json:"retired_keys"`
}

type backupKeyRow struct {
	desc  backupkey.Descriptor
	key   []byte
	by    string
	retAt sql.NullTime
}

func (s *BackupService) loadBackupKeys(ctx context.Context) ([]backupKeyRow, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT descriptor, key_enc, created_by, retired_at FROM backup_keys ORDER BY retired_at IS NOT NULL, created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []backupKeyRow
	for rows.Next() {
		var raw []byte
		var enc string
		var r backupKeyRow
		if err := rows.Scan(&raw, &enc, &r.by, &r.retAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r.desc); err != nil {
			return nil, err
		}
		plain, err := secrets.Decrypt(enc)
		if err != nil && r.desc.Default {
			// The default password's key is re-derived from the definition even if the server key changes.
			var k []byte
			if k, err = backupkey.Unlock(r.desc, ""); err == nil {
				plain = hex.EncodeToString(k)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("yedek anahtarı (%s) çözülemedi: %w", r.desc.KeyID, err)
		}
		if r.key, err = hex.DecodeString(plain); err != nil || backupkey.KeyIDOf(r.key) != r.desc.KeyID {
			return nil, fmt.Errorf("yedek anahtarı (%s) bozuk", r.desc.KeyID)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// KeyStatus returns the state of the backup password.
func (s *BackupService) KeyStatus(ctx context.Context) (BackupKeyStatus, error) {
	keys, err := s.loadBackupKeys(ctx)
	if err != nil {
		return BackupKeyStatus{}, err
	}
	st := BackupKeyStatus{}
	for _, k := range keys {
		if !k.retAt.Valid && !st.Set {
			st = BackupKeyStatus{Set: true, KeyID: k.desc.KeyID, CreatedAt: k.desc.CreatedAt, CreatedBy: k.by, Hint: k.desc.Hint, Default: k.desc.Default}
		} else {
			st.Retired++
		}
	}
	return st, nil
}

// SetPassphrase saves the new backup password (the previous key is retired). Later backups are encrypted with the new key.
func (s *BackupService) SetPassphrase(ctx context.Context, passphrase, hint, by string) (backupkey.Descriptor, error) {
	db := s.db()
	if db == nil {
		return backupkey.Descriptor{}, errNoDB
	}
	d, key, err := backupkey.New(passphrase, hint)
	if err != nil {
		return d, err
	}
	enc, err := secrets.Encrypt(hex.EncodeToString(key))
	if err != nil {
		return d, err
	}
	raw, _ := json.Marshal(d)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return d, err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `UPDATE backup_keys SET retired_at = NOW() WHERE retired_at IS NULL`); err != nil {
		return d, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO backup_keys (key_id, descriptor, key_enc, created_by) VALUES ($1, $2::jsonb, $3, $4)`, d.KeyID, string(raw), enc, by); err != nil {
		return d, err
	}
	return d, tx.Commit()
}

// ensureDefaultKey: if there is no active backup key (no password was given at install) it saves a key from the default password (backupkey.DefaultPassphrase);
// called at the first backup (writeKey), not at startup (see defaultKeyGrace in Tick). So that backups can be opened even if the server is lost: a backup encrypted with the server's own key could be opened only on that server. When the administrator
// sets a password this key is retired. If two control-planes try at the same time in a cluster the single-active-key index accepts one.
func (s *BackupService) ensureDefaultKey(ctx context.Context) error {
	db := s.db()
	if db == nil {
		return errNoDB
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM backup_keys WHERE retired_at IS NULL`).Scan(&n); err != nil || n > 0 {
		return err
	}
	d, key, err := backupkey.NewDefault()
	if err != nil {
		return err
	}
	enc, err := secrets.Encrypt(hex.EncodeToString(key))
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(d)
	if _, err := db.ExecContext(ctx, `INSERT INTO backup_keys (key_id, descriptor, key_enc, created_by) VALUES ($1, $2::jsonb, $3, 'system') ON CONFLICT DO NOTHING`, d.KeyID, string(raw), enc); err != nil {
		return err
	}
	log.Printf("[backup] no backup passphrase is set: backups will be encrypted with the default passphrase (key %s); change it under Backup settings -> Backup passphrase", d.KeyID)
	return nil
}

// writeKey is the key for new backups: the active password's key (ok=true); if no password was set, the default password's key. If the default
// key cannot be saved it falls back to the server key so that the backup is not interrupted (ok=false): no key definition is written to the target, the panel shows a critical issue.
func (s *BackupService) writeKey(ctx context.Context) (key []byte, d backupkey.Descriptor, ok bool, err error) {
	for attempt := 0; attempt < 2; attempt++ {
		keys, err := s.loadBackupKeys(ctx)
		if err != nil {
			return nil, d, false, err
		}
		for _, k := range keys {
			if !k.retAt.Valid {
				return k.key, k.desc, true, nil
			}
		}
		if attempt == 0 {
			if err := s.ensureDefaultKey(ctx); err != nil {
				log.Printf("[backup] could not save the default backup key: %v", err)
				break
			}
		}
	}
	return backupKey(), d, false, nil
}

// readKeys are the keys tried when reading a backup: the password keys (active + retired) and the pre-password server keys.
func (s *BackupService) readKeys(ctx context.Context) [][]byte {
	var out [][]byte
	if keys, err := s.loadBackupKeys(ctx); err == nil {
		for _, k := range keys {
			out = append(out, k.key)
		}
	}
	return append(out, backupReadKeys()...)
}

// descriptorWithEscrow is the key definition written to the target: the server's secret keys (GUARDIUM_SECRET_KEY...) sealed with the derived key.
// In a disaster a new installation opens both the backup and the encrypted values in the database with this definition + the password.
func descriptorWithEscrow(d backupkey.Descriptor, key []byte, version string) (backupkey.Descriptor, error) {
	b := recovery.Current(version)
	sealed, err := backupkey.Seal(key, b)
	if err != nil {
		return d, err
	}
	d.Escrow = sealed
	return d, nil
}

// BuildVersion is this binary's version (main sets it; written to the escrow in the key definition as the source version).
var BuildVersion = "dev"

// Paths on the target (at the root of the method; under the backups/ prefix in minio).
const (
	destPostgresDir = "postgres/"
)

// backupDestination connects to the backup location (nil if there is no method). The caller closes it.
func (s *BackupService) backupDestination(ctx context.Context, cfg BackupConfig) (backupdest.Destination, error) {
	switch cfg.Method {
	case BackupMethodMinIO:
		if s.a.ColdTier == nil {
			return nil, errors.New("kilitli depo servisi yok")
		}
		cc, _, err := s.a.ColdTier.Config(ctx)
		if err != nil {
			return nil, err
		}
		if !cc.Enabled() {
			return nil, errL("kilitli depo (soğuk katman) devre dışı", "the locked store (cold tier) is disabled")
		}
		return backupdest.OpenMinIO(backupdest.MinIOConfig{Endpoint: cc.Endpoint, Secure: cc.Secure, Region: cc.Region, Bucket: cc.Bucket, AccessKey: cc.AccessKey, SecretKey: cc.SecretKey,
			IAM: cc.UsesIAM(), LockMode: cc.ObjectLockMode(), CAPEM: cc.CAPEM})
	case BackupMethodSFTP:
		t := cfg.SFTP
		var pass, pk string
		var err error
		if t.PasswordEnc != "" {
			if pass, err = secrets.Decrypt(t.PasswordEnc); err != nil {
				return nil, fmt.Errorf("SFTP parolası çözülemedi: %w", err)
			}
		}
		if t.PrivateKeyEnc != "" {
			if pk, err = secrets.Decrypt(t.PrivateKeyEnc); err != nil {
				return nil, fmt.Errorf("SFTP özel anahtarı çözülemedi: %w", err)
			}
		}
		dctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		return backupdest.DialSFTP(dctx, backupdest.SFTPConfig{Host: t.Host, Port: t.Port, User: t.User, Password: pass, PrivateKey: pk, Path: t.Path, HostKey: t.HostKey})
	}
	return nil, nil
}

// putToDestination writes the backup file and the key definition to the backup location. In the locked store both are locked for PGLockDays: if the definition
// is deleted the salt is lost and the backup cannot be opened even with the password.
func (s *BackupService) putToDestination(ctx context.Context, cfg BackupConfig, res *runResult, path, name string, size int64, key []byte, desc backupkey.Descriptor, keyOK bool) error {
	entry := map[string]any{"type": cfg.Method}
	fail := func(err error) error {
		entry["ok"], entry["error"] = false, err.Error()
		res.destinations = append(res.destinations, entry)
		return fmt.Errorf("yedek yeri (%s): %w", cfg.Method, err)
	}
	dest, err := s.backupDestination(ctx, cfg)
	if err != nil {
		return fail(err)
	}
	defer dest.Close()
	entry["where"] = dest.Describe()
	var lock time.Time
	if cfg.Method == BackupMethodMinIO {
		lock = s.now().UTC().AddDate(0, 0, cfg.PGLockDays)
		entry["locked_until"] = lock.Format(time.RFC3339)
	}
	f, err := os.Open(path)
	if err != nil {
		return fail(err)
	}
	err = dest.Put(ctx, destPostgresDir+name, f, size, lock)
	f.Close()
	if err != nil {
		return fail(err)
	}
	entry["key"], entry["bytes"] = destPostgresDir+name, size
	if keyOK {
		d, err := descriptorWithEscrow(desc, key, BuildVersion)
		if err != nil {
			return fail(fmt.Errorf("anahtar tanımı mühürlenemedi: %w", err))
		}
		b, _ := json.MarshalIndent(d, "", "  ")
		if err := dest.Put(ctx, backupkey.FileName(d.KeyID), bytes.NewReader(b), int64(len(b)), lock); err != nil {
			return fail(fmt.Errorf("anahtar tanımı yazılamadı: %w", err))
		}
		entry["key_descriptor"] = backupkey.FileName(d.KeyID)
	} else {
		entry["warning"] = "yedek parolası belirlenmedi: dosya sunucu anahtarıyla şifreli, sunucu kaybolursa açılamaz"
	}
	entry["ok"] = true
	res.destinations = append(res.destinations, entry)
	return nil
}

// destinationRetention deletes the old settings backups in the backup location according to the retention policy; a file whose lock has not expired cannot be touched (skipped).
func (s *BackupService) destinationRetention(ctx context.Context, cfg BackupConfig, keep string) {
	if cfg.Method == "" {
		return
	}
	dest, err := s.backupDestination(ctx, cfg)
	if err != nil || dest == nil {
		return
	}
	defer dest.Close()
	objs, err := dest.List(ctx, destPostgresDir)
	if err != nil {
		return
	}
	sort.Slice(objs, func(i, j int) bool { return objs[i].Key > objs[j].Key }) // names are timestamped: from new to old
	cutoff := s.now().Add(-time.Duration(cfg.RetentionDays) * 24 * time.Hour)
	for i, o := range objs {
		if strings.HasSuffix(o.Key, "/"+keep) {
			continue
		}
		if i >= cfg.RetentionCount || (!o.Modified.IsZero() && o.Modified.Before(cutoff)) {
			if err := dest.Delete(ctx, o.Key); err != nil && !errors.Is(err, backupdest.ErrLocked) {
				log.Printf("[backup] could not delete the old backup at the backup location (%s): %v", o.Key, err)
			}
		}
	}
}
