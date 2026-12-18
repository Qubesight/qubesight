// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateCSPRNGSecret(t *testing.T) {
	s1, err := GenerateCSPRNGSecret(MinSecretBytes)
	if err != nil {
		t.Fatalf("GenerateCSPRNGSecret failed: %v", err)
	}
	if len(s1) < MinSecretBytes*2 {
		t.Errorf("Expected at least %d hex chars, got %d", MinSecretBytes*2, len(s1))
	}

	s2, err := GenerateCSPRNGSecret(MinSecretBytes)
	if err != nil {
		t.Fatalf("GenerateCSPRNGSecret failed: %v", err)
	}
	if s1 == s2 {
		t.Errorf("Subsequent CSPRNG secrets should not match: %s == %s", s1, s2)
	}
}

func TestEnsureSecretFile(t *testing.T) {
	tmpDir := t.TempDir()
	secretPath := filepath.Join(tmpDir, "metadata_db_password")

	// First call: file should be created
	sec1, created, err := EnsureSecretFile(secretPath)
	if err != nil {
		t.Fatalf("EnsureSecretFile failed on first call: %v", err)
	}
	if !created {
		t.Errorf("Expected created=true on first call, got false")
	}
	if len(sec1) < MinSecretBytes*2 {
		t.Errorf("Expected >= 64 hex chars, got %d", len(sec1))
	}

	// Verify file permissions (0600)
	info, err := os.Stat(secretPath)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	perm := info.Mode().Perm()
	if perm != DefaultSecretFilePerm {
		t.Errorf("Expected file perm %04o, got %04o", DefaultSecretFilePerm, perm)
	}

	// Second call (simulate restart/resume): MUST NOT regenerate secret
	sec2, created2, err2 := EnsureSecretFile(secretPath)
	if err2 != nil {
		t.Fatalf("EnsureSecretFile failed on second call: %v", err2)
	}
	if created2 {
		t.Errorf("Expected created=false on second call (resume/restart), got true")
	}
	if sec1 != sec2 {
		t.Errorf("Secret changed on resume! Expected %s, got %s", sec1, sec2)
	}

	// Verify ReadSecretFromFile
	readSec, err := ReadSecretFromFile(secretPath)
	if err != nil {
		t.Fatalf("ReadSecretFromFile failed: %v", err)
	}
	if readSec != sec1 {
		t.Errorf("ReadSecretFromFile mismatch: %s != %s", readSec, sec1)
	}
}

func TestEnsureSecretFile_EmptyPath(t *testing.T) {
	_, _, err := EnsureSecretFile("")
	if err == nil {
		t.Error("Expected error when secretPath is empty, got nil")
	}
}

func TestReadSecretFromFile_Errors(t *testing.T) {
	// 1. Empty path
	_, err := ReadSecretFromFile("")
	if err == nil {
		t.Error("Expected error for empty file path")
	}

	// 2. Non-existent file
	_, err = ReadSecretFromFile("/non/existent/path/secret")
	if err == nil {
		t.Error("Expected error for non-existent file")
	}

	// 3. Empty file content
	tmpFile := filepath.Join(t.TempDir(), "empty_secret")
	if err := os.WriteFile(tmpFile, []byte("   \n\t  "), 0600); err != nil {
		t.Fatalf("Failed to create empty test file: %v", err)
	}
	_, err = ReadSecretFromFile(tmpFile)
	if err == nil {
		t.Error("Expected error for file with whitespace-only content")
	}
}
