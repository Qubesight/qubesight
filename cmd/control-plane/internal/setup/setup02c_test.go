// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type setup02cRemote struct {
	mu               sync.Mutex
	commands         []string
	stdout           []byte
	stderr           []byte
	exitCode         int
	block            time.Duration
	started          chan struct{}
	startOnce        sync.Once
	returnContextErr bool
	returnErr        error
}

func (r *setup02cRemote) Execute(ctx context.Context, command string) ([]byte, []byte, int, error) {
	r.mu.Lock()
	r.commands = append(r.commands, command)
	r.mu.Unlock()
	if r.started != nil {
		r.startOnce.Do(func() { close(r.started) })
	}
	if r.block > 0 {
		timer := time.NewTimer(r.block)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			if r.returnContextErr {
				return nil, nil, -1, ctx.Err()
			}
			// Deliberately continue until the timer fires. The bounded executor
			// must return on its own context even if a transport is slow to stop.
			<-timer.C
		}
	}
	if r.returnContextErr {
		return nil, nil, -1, ctx.Err()
	}
	if r.returnErr != nil {
		return nil, nil, -1, r.returnErr
	}
	return r.stdout, r.stderr, r.exitCode, nil
}

func (r *setup02cRemote) Upload(context.Context, io.Reader, string, os.FileMode) error {
	return nil
}

func (r *setup02cRemote) Download(context.Context, string, io.Writer) error {
	return nil
}

func (r *setup02cRemote) Close() error { return nil }

func (r *setup02cRemote) commandCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.commands)
}

type setup02cStatefulRemote struct {
	mu             sync.Mutex
	stagingPresent bool
	commands       []string
}

func (r *setup02cStatefulRemote) Execute(ctx context.Context, command string) ([]byte, []byte, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, -1, err
	}
	r.commands = append(r.commands, command)

	if command == "sudo -n rm -rf -- /tmp/qubesight-staging-node" {
		if r.stagingPresent {
			r.stagingPresent = false
			return []byte("staging removed\n"), nil, 0, nil
		}
		return []byte("staging already absent\n"), nil, 0, nil
	}
	return nil, nil, 0, nil
}

func (r *setup02cStatefulRemote) Upload(context.Context, io.Reader, string, os.FileMode) error {
	return nil
}

func (r *setup02cStatefulRemote) Download(context.Context, string, io.Writer) error {
	return nil
}

func (r *setup02cStatefulRemote) Close() error { return nil }

func TestSETUP02C_AllowedOperation(t *testing.T) {
	remote := &setup02cRemote{stdout: []byte("Ubuntu 24.04\n")}
	runner := NewBoundedOperationExecutor(remote, time.Second)

	result, err := runner.Execute(context.Background(), SetupOperationOSRelease)
	if err != nil {
		t.Fatalf("allowed operation failed: %v", err)
	}
	if result.ExitCode != 0 || string(result.Stdout) != "Ubuntu 24.04\n" {
		t.Fatalf("unexpected operation result: %+v", result)
	}
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if len(remote.commands) != 1 || remote.commands[0] != "cat /etc/os-release" {
		t.Fatalf("unexpected allowlisted command: %v", remote.commands)
	}
}

func TestSETUP02C_UnknownCommandRejected(t *testing.T) {
	remote := &setup02cRemote{}
	runner := NewBoundedOperationExecutor(remote, time.Second)

	secretOperation := SetupOperation("echo setup-secret; touch /tmp/pwned")
	_, err := runner.Execute(context.Background(), secretOperation)
	if !errors.Is(err, ErrUnknownSetupOperation) {
		t.Fatalf("expected unknown operation rejection, got %v", err)
	}
	if strings.Contains(err.Error(), "setup-secret") || strings.Contains(err.Error(), string(secretOperation)) {
		t.Fatalf("unknown operation error leaked caller input: %v", err)
	}
	if remote.commandCount() != 0 {
		t.Fatal("unknown operation must not reach the remote executor")
	}
}

func TestSETUP02C_ArgumentInjectionRejected(t *testing.T) {
	remote := &setup02cRemote{}
	runner := NewBoundedOperationExecutor(remote, time.Second)

	_, err := runner.Execute(context.Background(), SetupOperationComposeUp, "/tmp/qubesight-staging-node; touch /tmp/pwned")
	if !errors.Is(err, ErrSetupArgumentInjection) {
		t.Fatalf("expected argument injection rejection, got %v", err)
	}
	if remote.commandCount() != 0 {
		t.Fatal("rejected argument must not reach the remote executor")
	}
}

func TestSETUP02C_Timeout(t *testing.T) {
	remote := &setup02cRemote{block: 250 * time.Millisecond, returnContextErr: true}
	runner := NewBoundedOperationExecutor(remote, 15*time.Millisecond)

	started := time.Now()
	_, err := runner.Execute(context.Background(), SetupOperationSudoCheck)
	if !errors.Is(err, ErrSetupOperationTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if time.Since(started) > 150*time.Millisecond {
		t.Fatalf("timeout was not enforced promptly: %s", time.Since(started))
	}
}

func TestSETUP02C_Cancel(t *testing.T) {
	started := make(chan struct{})
	remote := &setup02cRemote{block: 250 * time.Millisecond, started: started, returnContextErr: true}
	runner := NewBoundedOperationExecutor(remote, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		_, err := runner.Execute(ctx, SetupOperationSudoCheck)
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(250 * time.Millisecond):
		t.Fatal("remote operation did not start")
	}
	cancel()

	var err error
	select {
	case err = <-errCh:
	case <-time.After(150 * time.Millisecond):
		t.Fatal("active remote cancellation was not returned promptly")
	}
	if !errors.Is(err, ErrSetupOperationCanceled) || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation error, got %v", err)
	}
	if got := remote.commandCount(); got != 1 {
		t.Fatalf("expected exactly one active remote call, got %d", got)
	}
}

func TestSETUP02C_PreCanceledContextDoesNotCallRemote(t *testing.T) {
	remote := &setup02cRemote{}
	runner := NewBoundedOperationExecutor(remote, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := runner.Execute(ctx, SetupOperationSudoCheck)
	if !errors.Is(err, ErrSetupOperationCanceled) || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected pre-canceled context error, got %v", err)
	}
	if got := remote.commandCount(); got != 0 {
		t.Fatalf("pre-canceled context must not start a remote call, got %d", got)
	}
}

func TestSETUP02C_SecondExecutionIsIdempotent(t *testing.T) {
	remote := &setup02cStatefulRemote{stagingPresent: true}
	runner := NewBoundedOperationExecutor(remote, time.Second)

	first, err := runner.Execute(context.Background(), SetupOperationRemoveStaging, "/tmp/qubesight-staging-node")
	if err != nil || first.ExitCode != 0 || string(first.Stdout) != "staging removed\n" {
		t.Fatalf("first state transition failed: result=%+v err=%v", first, err)
	}
	if remote.stagingPresent {
		t.Fatal("first cleanup execution must remove the staging state")
	}

	second, err := runner.Execute(context.Background(), SetupOperationRemoveStaging, "/tmp/qubesight-staging-node")
	if err != nil || second.ExitCode != 0 || string(second.Stdout) != "staging already absent\n" {
		t.Fatalf("second state transition was not idempotent: result=%+v err=%v", second, err)
	}
	if remote.stagingPresent {
		t.Fatal("second cleanup execution must leave staging absent")
	}
	if len(remote.commands) != 2 {
		t.Fatalf("expected two cleanup operations in stateful fixture, got %d", len(remote.commands))
	}
}

func TestSETUP02C_OutputLimitIncludesTruncationMarker(t *testing.T) {
	input := bytes.Repeat([]byte("x"), maxSetupOperationOutput+128)
	output := sanitizeSetupOutput(input)
	marker := "\n[REDACTED_OUTPUT_TRUNCATED]"
	if len(output) != maxSetupOperationOutput {
		t.Fatalf("bounded output length=%d, want %d", len(output), maxSetupOperationOutput)
	}
	if !strings.HasSuffix(string(output), marker) {
		t.Fatalf("bounded output is missing truncation marker: suffix=%q", string(output[len(output)-len(marker):]))
	}
}

func TestSETUP02C_RedactedOutput(t *testing.T) {
	remote := &setup02cRemote{
		stdout: []byte("password=PlainPassword-2026\\nBearer eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJhZG1pbiJ9.signature-value-123456789"),
		stderr: []byte("token=PlainToken-2026"),
	}
	runner := NewBoundedOperationExecutor(remote, time.Second)

	result, err := runner.Execute(context.Background(), SetupOperationProcessList)
	if err != nil {
		t.Fatalf("redaction fixture failed: %v", err)
	}
	output := string(result.Stdout) + string(result.Stderr)
	for _, secret := range []string{"PlainPassword-2026", "PlainToken-2026", "signature-value-123456789"} {
		if strings.Contains(output, secret) {
			t.Fatalf("operation output leaked secret %q: %s", secret, output)
		}
	}
	if !strings.Contains(output, "[REDACTED") {
		t.Fatalf("expected redaction marker in output: %s", output)
	}

	secretCause := errors.New("remote command failed: password=DoNotExpose-2026")
	errorRemote := &setup02cRemote{returnErr: secretCause}
	errorRunner := NewBoundedOperationExecutor(errorRemote, time.Second)

	_, err = errorRunner.Execute(context.Background(), SetupOperationProcessList)
	if err == nil {
		t.Fatal("expected remote operation error")
	}
	if strings.Contains(err.Error(), "DoNotExpose-2026") {
		t.Fatalf("redacted error leaked remote cause: %v", err)
	}
	if errors.Is(err, secretCause) {
		t.Fatal("redacted error exposed raw remote cause through errors.Is")
	}
}
