// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// MinSecretBytes defines the minimum cryptographically secure random entropy (32 bytes = 256 bits).
	MinSecretBytes = 32
	// DefaultSecretFilePerm defines strict root/owner-only read-write permissions (0600).
	DefaultSecretFilePerm os.FileMode = 0600
	// DefaultSecretDirPerm defines strict owner-only directory permissions (0700).
	DefaultSecretDirPerm os.FileMode = 0700
)

// RedactSecret removes a known secret from text before it is written to a log
// or diagnostic artifact. It deliberately does not try to infer secrets from
// arbitrary text; callers must pass the value they are protecting.
func RedactSecret(text, secret string) string {
	if text == "" || secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "***")
}

// enforcePrivateFilePermissions makes an existing secret file owner-readable
// and owner-writable only. Symlinks and directories are rejected so setup
// cannot accidentally chmod or replace an unexpected path during restart.
func enforcePrivateFilePermissions(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("secret path %s is not a regular file", path)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("secret path %s must not be a symlink", path)
	}
	if err := os.Chmod(path, DefaultSecretFilePerm); err != nil {
		return fmt.Errorf("failed to secure secret file %s: %w", path, err)
	}
	secured, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("failed to verify permissions for secret file %s: %w", path, err)
	}
	if secured.Mode().Perm() != DefaultSecretFilePerm {
		return fmt.Errorf("secret file %s has permissions %o, want %o", path, secured.Mode().Perm(), DefaultSecretFilePerm)
	}
	return nil
}

// GenerateCSPRNGSecret generates a cryptographically secure random string with at least byteCount bytes of entropy.
// Returns a 64-character hex-encoded string for 32 bytes.
func GenerateCSPRNGSecret(byteCount int) (string, error) {
	if byteCount < MinSecretBytes {
		byteCount = MinSecretBytes
	}
	buf := make([]byte, byteCount)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("csprng read error: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// EnsureSecretFile ensures that a secret file exists at secretPath.
// If the file already exists and contains content, the existing secret is read and returned (created = false).
// If the file does not exist, a new 32-byte CSPRNG secret is generated and written atomically with 0600 permissions (created = true).
// This guarantees that restart/resume does NOT regenerate passwords or break existing database credentials.
func EnsureSecretFile(secretPath string) (secret string, created bool, err error) {
	if secretPath == "" {
		return "", false, errors.New("secretPath cannot be empty")
	}

	// Clean path
	secretPath = filepath.Clean(secretPath)

	// Check if file exists and has content. Existing files are secured on every
	// startup so a restart cannot leave a previously loosened mode in place.
	if info, err := os.Lstat(secretPath); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return "", false, fmt.Errorf("secret path %s must be a regular file", secretPath)
		}
		if err := enforcePrivateFilePermissions(secretPath); err != nil {
			return "", false, err
		}
		data, readErr := os.ReadFile(secretPath)
		if readErr != nil {
			return "", false, fmt.Errorf("failed to read secret file %s: %w", secretPath, readErr)
		}
		trimmed := strings.TrimSpace(string(data))
		if trimmed != "" {
			return trimmed, false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("failed to inspect secret file %s: %w", secretPath, err)
	}

	// Generate new secret
	newSecret, genErr := GenerateCSPRNGSecret(MinSecretBytes)
	if genErr != nil {
		return "", false, genErr
	}

	// Ensure parent directory exists with 0700
	dir := filepath.Dir(secretPath)
	if mkErr := os.MkdirAll(dir, DefaultSecretDirPerm); mkErr != nil {
		return "", false, fmt.Errorf("failed to create secrets directory %s: %w", dir, mkErr)
	}

	// Write atomically using temporary file
	tmpPath := fmt.Sprintf("%s.tmp.%d", secretPath, os.Getpid())
	if writeErr := os.WriteFile(tmpPath, []byte(newSecret+"\n"), DefaultSecretFilePerm); writeErr != nil {
		return "", false, fmt.Errorf("failed to write secret to tmp file: %w", writeErr)
	}

	// Set strict permissions explicitly in case umask modified it
	if chmodErr := os.Chmod(tmpPath, DefaultSecretFilePerm); chmodErr != nil {
		_ = os.Remove(tmpPath)
		return "", false, fmt.Errorf("failed to secure secret tmp file: %w", chmodErr)
	}

	// Atomic rename
	if renErr := os.Rename(tmpPath, secretPath); renErr != nil {
		_ = os.Remove(tmpPath)
		return "", false, fmt.Errorf("failed to atomically rename secret file: %w", renErr)
	}

	return newSecret, true, nil
}

// ReadSecretFromFile reads and trims a secret from the given file path.
func ReadSecretFromFile(filePath string) (string, error) {
	if filePath == "" {
		return "", errors.New("empty secret file path")
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("cannot read secret file %s: %w", filePath, err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return "", fmt.Errorf("secret file %s is empty", filePath)
	}
	return trimmed, nil
}
