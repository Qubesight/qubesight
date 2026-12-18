// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// testModelName is the model name the tests put in a manifest (the product ships no model; every label comes from the manifest).
const testModelName = "my-model-q4"

// ggufBytes is a tiny file with a valid GGUF header (magic, version 3, zero tensors, zero key/value pairs) followed by n filler bytes.
func ggufBytes(version uint32, n int) []byte {
	b := make([]byte, 24+n)
	copy(b, "GGUF")
	binary.LittleEndian.PutUint32(b[4:], version)
	for i := 24; i < len(b); i++ {
		b[i] = byte(i)
	}
	return b
}

// writeTestModel puts a model.gguf and its manifest into dir and returns the manifest.
func writeTestModel(t testing.TB, dir, name string) ModelManifest {
	t.Helper()
	data := ggufBytes(3, 64)
	if err := os.WriteFile(filepath.Join(dir, assistantModelFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewAssistantService(nil)
	s.dir = dir
	m := ModelManifest{Name: name, FileName: name + ".gguf", Size: int64(len(data)), SHA256: "", Source: modelSourceInstall,
		AddedAt: time.Now().UTC().Format(time.RFC3339), AddedBy: "installer"}
	if err := s.writeManifest(m); err != nil {
		t.Fatal(err)
	}
	return m
}

// testModelService is an assistant service on a fresh models volume holding an active model called name.
func testModelService(t testing.TB, name string) *AssistantService {
	t.Helper()
	dir := t.TempDir()
	s := NewAssistantService(nil)
	s.dir = dir
	s.mc.noAuto = true
	writeTestModel(t, dir, name)
	return s
}
