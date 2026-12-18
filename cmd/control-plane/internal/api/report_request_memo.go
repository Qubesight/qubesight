// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sync"
)

// Per-request memo (2.0.139): a report request (and its progressive slices) read the same metadata over and over: the cold tier configuration, the column list,
// the hot tier cut (time zone + oldest month), the stored flag scope. The values live ONLY in the request's context: they are discarded when the request ends, not
// shared across requests; so no staleness arises beyond the existing TTLs. If there is no memo in the context (background jobs, tests) the function runs directly.

type reqMemoKey struct{}

type reqMemo struct {
	mu sync.Mutex
	m  map[string]*memoCell
}

type memoCell struct {
	once sync.Once
	v    any
}

func withReqMemo(ctx context.Context) context.Context {
	if ctx.Value(reqMemoKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, reqMemoKey{}, &reqMemo{m: map[string]*memoCell{}})
}

// memoDo: runs fn once for key in the request memo in the context (concurrent calls wait for the same result).
func memoDo[T any](ctx context.Context, key string, fn func() T) T {
	rm, _ := ctx.Value(reqMemoKey{}).(*reqMemo)
	if rm == nil {
		return fn()
	}
	rm.mu.Lock()
	c := rm.m[key]
	if c == nil {
		c = &memoCell{}
		rm.m[key] = c
	}
	rm.mu.Unlock()
	c.once.Do(func() { c.v = fn() })
	return c.v.(T)
}
