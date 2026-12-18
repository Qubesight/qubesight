// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// A backup taken before the key rotation (with the development key) is opened after rotation by choosing the old key from the ID in the header, even though the current key is the first candidate;
// it cannot be opened with only the current key (ErrWrongKey). The selection does not consume the header.
func TestPickKeyOpensBackupsTakenBeforeKeyRotation(t *testing.T) {
	ctx := context.Background()
	db := testutil.Postgres(t)
	dev := sha256.Sum256([]byte("qubesight-dev-guardium-secret"))
	nw := sha256.Sum256([]byte("yeni-ozel-anahtar-0123456789abcdef-XYZ"))
	oldKey, newKey := KeyFromSecret(dev[:]), KeyFromSecret(nw[:])
	var buf bytes.Buffer
	if _, _, err := Export(ctx, db, &buf, oldKey, ExportOptions{Software: "test"}); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	if _, err := Verify(bytes.NewReader(raw), newKey, nil); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("yalnız yeni anahtarla açılmamalı: %v", err)
	}
	r, k := PickKey(bytes.NewReader(raw), newKey, oldKey)
	if !bytes.Equal(k, oldKey) {
		t.Fatal("başlıktaki kimlikten eski anahtar seçilmeli")
	}
	rep, err := Verify(r, k, nil)
	if err != nil || rep == nil || rep.Manifest == nil {
		t.Fatalf("eski yedek açılmalı: %v", err)
	}
	// A backup taken with the new key: the first candidate is selected.
	buf.Reset()
	if _, _, err := Export(ctx, db, &buf, newKey, ExportOptions{Software: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, k := PickKey(bytes.NewReader(buf.Bytes()), newKey, oldKey); !bytes.Equal(k, newKey) {
		t.Fatal("güncel anahtarlı yedekte güncel anahtar seçilmeli")
	}
}
