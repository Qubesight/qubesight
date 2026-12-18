// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestGPGPassphraseTravelsThroughDescriptorAndNeverArguments(t *testing.T) {
	binary, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg is not installed")
	}
	home, err := os.MkdirTemp("/tmp", "qs-gpg-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	if conf, err := exec.LookPath("gpgconf"); err == nil {
		defer exec.Command(conf, "--homedir", home, "--kill", "gpg-agent").Run()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	const secret = "private-passphrase-that-must-not-appear-in-ps"
	const plain = "archive payload for security regression"
	encrypt, closeEncrypt, _, err := gpgDecryptCommand(ctx, binary, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer closeEncrypt()
	encrypt.Args[len(encrypt.Args)-1] = "--symmetric"
	encrypt.Args = append(encrypt.Args, "--homedir", home, "--s2k-count", "1024")
	encrypt.Stdin = strings.NewReader(plain)
	var diagnostics bytes.Buffer
	encrypt.Stderr = &diagnostics
	ciphertext, err := encrypt.Output()
	if err != nil {
		t.Fatalf("encrypt: %v: %s", err, &diagnostics)
	}
	decrypt, closeDecrypt, decStatus, err := gpgDecryptCommand(ctx, binary, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDecrypt()
	if strings.Contains(decrypt.String(), secret) {
		t.Fatal("passphrase exposed in process arguments")
	}
	decrypt.Args = append(decrypt.Args, "--homedir", home, "--no-symkey-cache")
	decrypt.Stdin = bytes.NewReader(ciphertext)
	diagnostics.Reset()
	decrypt.Stderr = &diagnostics
	got, err := decrypt.Output()
	if err != nil {
		t.Fatalf("decrypt: %v: %s", err, &diagnostics)
	}
	if string(got) != plain {
		t.Fatal("archive stream or passphrase descriptor changed the payload")
	}
	decStatus.Started()
	if err := decStatus.Verify(); err != nil {
		t.Fatalf("a real decryption must pass the status check: %v", err)
	}
	for _, invalid := range []string{"line\nbreak", "carriage\rreturn", "nul\x00byte"} {
		if cmd, close, _, err := gpgDecryptCommand(ctx, binary, invalid); err == nil {
			close()
			t.Fatalf("invalid passphrase accepted: %v", cmd.Args)
		}
	}
}

// Verification runs up to 8 gpg processes at once. On a fresh container they raced to create the GnuPG home and the losing attempt failed
// with "Fatal: can't create directory ... File exists" (lab, 2026-10-20..22: the right secret lost the race and the archive was never restored).
func TestGPGParallelDecryptsShareAPreparedHome(t *testing.T) {
	binary, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg is not installed")
	}
	home, err := gpgHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(home); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("GnuPG home not prepared: %v %v", st, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	const secret, plain = "parallel-secret", "parallel payload"
	enc, closeEnc, _, err := gpgDecryptCommand(ctx, binary, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer closeEnc()
	enc.Args[len(enc.Args)-1] = "--symmetric"
	enc.Args = append(enc.Args, "--s2k-count", "1024")
	enc.Stdin = strings.NewReader(plain)
	ciphertext, err := enc.Output()
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		go func() {
			cmd, done, _, err := gpgDecryptCommand(ctx, binary, secret)
			if err != nil {
				errs <- err
				return
			}
			defer done()
			var stderr bytes.Buffer
			cmd.Stdin, cmd.Stderr = bytes.NewReader(ciphertext), &stderr
			got, err := cmd.Output()
			if err == nil && string(got) != plain {
				err = errors.New("payload changed")
			}
			if err != nil {
				err = fmt.Errorf("%v: %s", err, stderr.String())
			}
			errs <- err
		}()
	}
	for i := 0; i < 16; i++ {
		if err := <-errs; err != nil {
			t.Errorf("parallel decrypt: %v", err)
		}
	}
}
