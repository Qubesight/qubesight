// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package eehook

import (
	"reflect"
	"testing"
)

func TestApplyRunsHooksInNameOrderAndIsEmptyByDefault(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	if got := Apply(ControlPlaneRoutes, &Env{}); len(got) != 0 {
		t.Fatalf("empty table must be a no-op, ran %v", got)
	}
	var order []string
	Register(ControlPlaneRoutes, "b", func(*Env) { order = append(order, "b") })
	Register(ControlPlaneRoutes, "a", func(*Env) { order = append(order, "a") })
	Register(ControlPlaneJobs, "j", func(*Env) { order = append(order, "j") })
	names := Apply(ControlPlaneRoutes, &Env{})
	if !reflect.DeepEqual(names, []string{"a", "b"}) || !reflect.DeepEqual(order, []string{"a", "b"}) {
		t.Fatalf("names=%v order=%v", names, order)
	}
	if got := Names(ControlPlaneJobs); !reflect.DeepEqual(got, []string{"j"}) {
		t.Fatalf("jobs=%v", got)
	}
}

func TestCommands(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	if _, ok := Command("cluster"); ok {
		t.Fatal("no command may exist before an Enterprise file registers it")
	}
	RegisterCommand("cluster", func(a []string) int { return len(a) })
	f, ok := Command("cluster")
	if !ok || f([]string{"x", "y"}) != 2 {
		t.Fatal("registered command not found")
	}
}
