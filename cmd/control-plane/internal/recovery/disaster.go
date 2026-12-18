// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/backupkey"
)

// Return from disaster (with the backup passphrase): the latest settings backup at the backup location (locked store or SFTP) is selected, the key definition is read with the key
// ID in its header and opened with the passphrase. The escrow in the definition gives the source server's secret keys (Bundle).

// LatestBackup returns the key of the newest (or named) settings backup at the backup location (postgres/*.qsb; names are timestamped).
func LatestBackup(ctx context.Context, d backupdest.Destination, name string) (string, error) {
	objs, err := d.List(ctx, "postgres/")
	if err != nil {
		return "", err
	}
	var names []string
	for _, o := range objs {
		if strings.HasSuffix(o.Key, ".qsb") {
			names = append(names, o.Key)
		}
	}
	if name != "" {
		for _, n := range names {
			if n == "postgres/"+name || n == name {
				return n, nil
			}
		}
		return "", fmt.Errorf("yedek bulunamadı: %s", name)
	}
	if len(names) == 0 {
		return "", errors.New("yedek yerinde ayar yedeği yok (postgres/*.qsb)")
	}
	sort.Strings(names)
	return names[len(names)-1], nil
}

// ArchiveKeyID is the key ID in the .qsb header ("QSB1" + 8 characters); the reader is not consumed.
func ArchiveKeyID(r *bufio.Reader) (string, error) {
	hdr, err := r.Peek(12)
	if err != nil || string(hdr[:4]) != "QSB1" {
		return "", errors.New("yedek biçimi tanınmadı (QSB1 değil)")
	}
	return string(hdr[4:12]), nil
}

// UnlockBackup reads the key definition from the backup location and opens it with the passphrase: the backup's key and the server keys in the escrow.
func UnlockBackup(ctx context.Context, d backupdest.Destination, keyID, passphrase string) ([]byte, Bundle, error) {
	rc, err := d.Get(ctx, backupkey.FileName(keyID))
	if err != nil {
		if errors.Is(err, backupdest.ErrNotFound) {
			return nil, Bundle{}, fmt.Errorf("anahtar tanımı (%s) yedek yerinde yok: bu yedek parola belirlenmeden alınmış olabilir (eski sunucunun anahtarı gerekir)", backupkey.FileName(keyID))
		}
		return nil, Bundle{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(rc, 1<<20))
	rc.Close()
	if err != nil {
		return nil, Bundle{}, err
	}
	desc, err := backupkey.Parse(raw)
	if err != nil {
		return nil, Bundle{}, err
	}
	key, err := backupkey.Unlock(desc, passphrase)
	if err != nil {
		return nil, Bundle{}, err
	}
	var b Bundle
	if err := backupkey.Open(key, desc.Escrow, &b); err != nil {
		return nil, Bundle{}, fmt.Errorf("sunucu anahtarları açılamadı: %w", err)
	}
	for k := range b.Env {
		if !allowed(k) {
			return nil, Bundle{}, fmt.Errorf("emanette izin verilmeyen anahtar: %s", k)
		}
	}
	return key, b, nil
}
