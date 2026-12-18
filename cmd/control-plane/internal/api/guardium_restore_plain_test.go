// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"testing"
)

// SEC-05 #9: a plain gzip archive bypasses the shared secret; rejected by default.
func TestDecryptRefusesPlainGzipArchives(t *testing.T) {
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte("GDM_SESSION_1.ibd"))
	_ = w.Close()
	t.Setenv("QUBESIGHT_ALLOW_UNENCRYPTED_ARCHIVES", "")
	err := decryptAndExtract(context.Background(), bytes.NewReader(gz.Bytes()), "pass", t.TempDir(), nil, nil)
	if !errors.Is(err, errPlainArchiveRefused) {
		t.Fatalf("düz gzip reddedilmeli: %v", err)
	}
	if allowPlainGzipArchives() {
		t.Fatal("varsayılan kapalı olmalı")
	}
	t.Setenv("QUBESIGHT_ALLOW_UNENCRYPTED_ARCHIVES", "true")
	if !allowPlainGzipArchives() {
		t.Fatal("açık bayrak kabul edilmeli")
	}
}
