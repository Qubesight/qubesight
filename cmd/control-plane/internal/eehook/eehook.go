// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package eehook is the registration table through which Enterprise code joins the control plane and the worker.
//
// In the Community build (no `ee` tag) nothing registers and every Apply is a no-op. A file named *_ee.go (build tag `ee`) calls Register from an
// init() function; main and worker/main call Apply once at the matching point. This keeps cmd code free of Enterprise imports: the package
// that owns a feature is compiled in only when the tag is set. Features that live inside a shared package (internal/api) do not need the table:
// they use ee-tagged files plus Community stubs (see docs/oss/PHASE_B_NOTES.md).
package eehook

import (
	"context"
	"net/http"
	"sort"
	"sync"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// Point is a named place where a process calls Apply.
type Point string

const (
	// ControlPlaneRoutes: main registers the HTTP routes of Enterprise packages on the router (Env.Mux, Env.Registry).
	ControlPlaneRoutes Point = "control-plane.routes"
	// ControlPlaneJobs: background jobs of Enterprise packages start (Env.Ctx).
	ControlPlaneJobs Point = "control-plane.jobs"
	// WorkerSources: the worker registers Enterprise ingest sources (Env.Ctx, Env.Values).
	WorkerSources Point = "worker.sources"
)

// Env carries what a hook needs. Values holds process-specific handles under documented keys (typed by the hook that reads them).
type Env struct {
	Ctx      context.Context
	Mux      *http.ServeMux
	Registry *capabilities.Registry
	Values   map[string]any
}

type hook struct {
	name string
	f    func(*Env)
}

var (
	mu    sync.Mutex
	hooks = map[Point][]hook{}
	cmds  = map[string]func(args []string) int{}
)

// Register adds a hook at a point. Called from init() of ee-tagged files only; names are for the start-up log and tests.
func Register(p Point, name string, f func(*Env)) {
	mu.Lock()
	defer mu.Unlock()
	hooks[p] = append(hooks[p], hook{name, f})
}

// Apply runs the hooks of a point in registration-name order (deterministic) and returns their names.
func Apply(p Point, env *Env) []string {
	mu.Lock()
	list := append([]hook(nil), hooks[p]...)
	mu.Unlock()
	sort.SliceStable(list, func(i, j int) bool { return list[i].name < list[j].name })
	names := make([]string, 0, len(list))
	for _, h := range list {
		h.f(env)
		names = append(names, h.name)
	}
	return names
}

// Names lists the hook names registered at a point (sorted).
func Names(p Point) []string {
	mu.Lock()
	defer mu.Unlock()
	var out []string
	for _, h := range hooks[p] {
		out = append(out, h.name)
	}
	sort.Strings(out)
	return out
}

// RegisterCommand adds a command-line subcommand of package main that exists only in the Enterprise build (for example `cluster`, `disaster`).
// f returns the process exit code.
func RegisterCommand(name string, f func(args []string) int) {
	mu.Lock()
	defer mu.Unlock()
	cmds[name] = f
}

// Command returns the registered subcommand, if any. Community builds have none.
func Command(name string) (func(args []string) int, bool) {
	mu.Lock()
	defer mu.Unlock()
	f, ok := cmds[name]
	return f, ok
}

// Reset clears the table (tests only).
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	hooks = map[Point][]hook{}
	cmds = map[string]func([]string) int{}
}
