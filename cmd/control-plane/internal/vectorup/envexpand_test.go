// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import "testing"

func TestExpandVarsForms(t *testing.T) {
	env := map[string]string{"A": "x", "EMPTY": ""}
	look := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	cases := map[string]string{
		"${A}":             "x",
		"${NOPE}":          "",
		"${NOPE:-def}":     "def",
		"${EMPTY:-def}":    "def",
		"${EMPTY-def}":     "",
		"${A:+alt}":        "alt",
		"${NOPE:+alt}":     "",
		"${EMPTY:+alt}":    "",
		"a$$b":             "a$b",
		"pre-${A}-post":    "pre-x-post",
		"${KAFKA:+qs-ing}": "",
	}
	for in, want := range cases {
		if got := ExpandVars(in, look); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestComposeEnvExpandsTheVectorBlock(t *testing.T) {
	compose := "services:\n  vector:\n    image: timberio/vector:0.38.0-alpine\n    environment:\n      - QS_KAFKA_SASL_ENABLED=${KAFKA_SASL_ENABLED:-false}\n      - QS_KAFKA_SASL_USERNAME=${KAFKA_SASL_ENABLED:+qs-ingest}\n      - QS_VECTOR_BUFFER_BYTES=${VECTOR_BUFFER_BYTES:-2147483648}\n    volumes:\n      - ./pipeline/vector:/etc/vector:ro\n"
	env := map[string]string{"KAFKA_SASL_ENABLED": "true"}
	got, err := ComposeEnv(compose, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{SwitchVar: "true", "QS_KAFKA_SASL_ENABLED": "true", "QS_KAFKA_SASL_USERNAME": "qs-ingest", "QS_VECTOR_BUFFER_BYTES": "2147483648"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unexpected keys: %v", got)
	}
}
