// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"errors"
	"strings"
	"testing"
)

const blockCompose = "x-logging: &default-logging\n  driver: json-file\nservices:\n  a:\n    image: a:1\n  assistant:\n    image: cp\n    command:\n      - |\n        old script\n    ports:\n      - \"1:2\"\n\n  # --- next ---\n  b:\n    image: b:1\nvolumes:\n  v: {}\n"

func TestServiceBlockBounds(t *testing.T) {
	got, err := ServiceBlockText(blockCompose, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "  assistant:\n") || !strings.HasSuffix(got, "      - \"1:2\"") || strings.Contains(got, "next") || strings.Contains(got, "image: b") {
		t.Fatalf("block = %q", got)
	}
	if _, err := ServiceBlockText(blockCompose, "nope"); !errors.Is(err, ErrNoServiceBlock) {
		t.Fatalf("want ErrNoServiceBlock, got %v", err)
	}
	// the last service ends at the next top-level key
	if got, _ := ServiceBlockText(blockCompose, "b"); got != "  b:\n    image: b:1" {
		t.Fatalf("last block = %q", got)
	}
}

func TestReplaceServiceBlockKeepsEverythingElse(t *testing.T) {
	from := "services:\n  assistant:\n    image: cp\n    command:\n      - |\n        new script wrapper=2\n"
	out, err := ReplaceServiceBlock(blockCompose, "assistant", from)
	if err != nil {
		t.Fatal(err)
	}
	want := "x-logging: &default-logging\n  driver: json-file\nservices:\n  a:\n    image: a:1\n  assistant:\n    image: cp\n    command:\n      - |\n        new script wrapper=2\n\n  # --- next ---\n  b:\n    image: b:1\nvolumes:\n  v: {}\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	// replacing twice is a no-op
	again, _ := ReplaceServiceBlock(out, "assistant", from)
	if again != out {
		t.Fatal("not idempotent")
	}
}

func TestServiceBlockRefusesDuplicates(t *testing.T) {
	dup := blockCompose + "  assistant:\n    image: x\n"
	if _, _, err := ServiceBlock(strings.Replace(dup, "volumes:\n  v: {}\n", "", 1), "assistant"); !errors.Is(err, ErrNoServiceBlock) {
		t.Fatalf("a duplicate must be refused, got %v", err)
	}
}

func TestRaiseRedpandaMemoryLimit(t *testing.T) {
	old := "services:\n  vector:\n    deploy:\n      resources:\n        limits:\n          cpus: \"0.5\"\n          memory: 1G\n  redpanda:\n    image: x\n    deploy:\n      resources:\n        limits:\n          cpus: \"1.0\"\n          memory: 1G # broker\n  clickhouse:\n    deploy:\n      resources:\n        limits:\n          memory: 1G\n"
	got, ok := RaiseRedpandaMemoryLimit(old)
	if !ok || strings.Count(got, "1536M") != 1 || strings.Count(got, "memory: 1G") != 2 || !strings.Contains(got, "memory: 1536M # broker") {
		t.Fatalf("only the redpanda limit moves:\n%s", got)
	}
	if again, ok := RaiseRedpandaMemoryLimit(got); ok || again != got {
		t.Fatal("a second run changes nothing")
	}
	set := strings.Replace(old, "memory: 1G # broker", "memory: 3G", 1)
	if g, ok := RaiseRedpandaMemoryLimit(set); ok || g != set {
		t.Fatal("an operator's own limit stays")
	}
	if g, ok := RaiseRedpandaMemoryLimit("services:\n  vector:\n    image: x\n"); ok || g == "" {
		t.Fatal("no redpanda block: unchanged")
	}
}
