// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/llm"
)

// ---- GGUF fixtures ----

type gkv struct {
	key string
	typ uint32
	val any // string | uint32 | uint64 | bool | float32 | []uint32 (array of u32) | []string (array of strings)
}

// buildGGUF writes a GGUF v3 file (header + key/value section, no tensors) holding kvs.
func buildGGUF(kvs []gkv) []byte {
	var b bytes.Buffer
	w := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	str := func(s string) { w(uint64(len(s))); b.WriteString(s) }
	b.WriteString("GGUF")
	w(uint32(3))
	w(uint64(0))
	w(uint64(len(kvs)))
	for _, kv := range kvs {
		str(kv.key)
		w(kv.typ)
		switch v := kv.val.(type) {
		case string:
			str(v)
		case uint32:
			w(v)
		case uint64:
			w(v)
		case bool:
			w(v)
		case float32:
			w(v)
		case []uint32:
			w(uint32(ggufU32))
			w(uint64(len(v)))
			for _, x := range v {
				w(x)
			}
		case []string:
			w(uint32(ggufStr))
			w(uint64(len(v)))
			for _, x := range v {
				str(x)
			}
		}
	}
	return b.Bytes()
}

func tokenizerNoise() []gkv {
	toks := make([]string, 5000)
	for i := range toks {
		toks[i] = strings.Repeat("x", 1+i%13)
	}
	return []gkv{{"tokenizer.ggml.tokens", ggufArr, toks}, {"tokenizer.ggml.scores", ggufArr, make([]uint32, 5000)}}
}

// A 4B-class model (modelled on the published metadata of a Gemma 3 4B: 34 layers, 4 key/value heads, 256-wide heads) and a 9B-class dense model (modelled on an 8-9B Qwen3-style
// model: 36 layers, 8 key/value heads, 128-wide heads). The numbers are fixtures for the formula, not claims about a particular file.
func model4B() []byte {
	kv := []gkv{{"general.architecture", ggufStr, "gemma3"}, {"general.name", ggufStr, "fixture 4b"}}
	kv = append(kv, tokenizerNoise()...)
	return buildGGUF(append(kv, []gkv{
		{"gemma3.block_count", ggufU32, uint32(34)}, {"gemma3.embedding_length", ggufU32, uint32(2560)},
		{"gemma3.attention.head_count", ggufU32, uint32(8)}, {"gemma3.attention.head_count_kv", ggufU32, uint32(4)},
		{"gemma3.attention.key_length", ggufU32, uint32(256)}, {"gemma3.attention.value_length", ggufU32, uint32(256)},
		{"gemma3.context_length", ggufU32, uint32(131072)}, {"general.file_type", ggufU32, uint32(15)}}...))
}

func model9B(trained uint32) []byte {
	kv := []gkv{{"general.architecture", ggufStr, "qwen3"}}
	kv = append(kv, tokenizerNoise()...)
	return buildGGUF(append([]gkv{{"qwen3.context_length", ggufU32, trained}}, append(kv, []gkv{
		{"qwen3.block_count", ggufU32, uint32(36)}, {"qwen3.embedding_length", ggufU32, uint32(4096)},
		{"qwen3.attention.head_count", ggufU32, uint32(32)}, {"qwen3.attention.head_count_kv", ggufU32, uint32(8)},
		{"qwen3.attention.key_length", ggufU32, uint32(128)}, {"qwen3.attention.value_length", ggufU32, uint32(128)}}...)...))
}

func writeGGUFFile(t testing.TB, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.gguf")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGGUFMetaReadsTheFieldsAndSkipsTheRest(t *testing.T) {
	m, err := readGGUFMeta(writeGGUFFile(t, model4B()))
	if err != nil {
		t.Fatal(err)
	}
	if m.Arch != "gemma3" || m.BlockCount != 34 || m.EmbeddingLength != 2560 || len(m.HeadCount) != 1 || m.HeadCount[0] != 8 || m.HeadCountKV[0] != 4 || m.KeyLength != 256 || m.ValueLength != 256 || m.ContextLength != 131072 {
		t.Fatalf("%+v", m)
	}
	// The architecture key may come after the keys that use it.
	m, err = readGGUFMeta(writeGGUFFile(t, model9B(40960)))
	if err != nil || m.Arch != "qwen3" || m.BlockCount != 36 || m.ContextLength != 40960 {
		t.Fatalf("%+v %v", m, err)
	}
}

// KV bytes per token: layers x kv_heads x (key_length + value_length) x 2 bytes (f16).
func TestKVBytesPerToken(t *testing.T) {
	m4, _ := readGGUFMeta(writeGGUFFile(t, model4B()))
	m9, _ := readGGUFMeta(writeGGUFFile(t, model9B(40960)))
	if got := m4.kvBytesPerToken(); got != 34*4*512*2 { // 139264
		t.Fatalf("4B: %d", got)
	}
	if got := m9.kvBytesPerToken(); got != 36*8*256*2 { // 147456
		t.Fatalf("9B: %d", got)
	}
	// Widths missing from the file come from embedding_length / head_count (value = key).
	if got := (ggufMeta{BlockCount: 10, EmbeddingLength: 1024, HeadCount: []int{8}, HeadCountKV: []int{2}}).kvBytesPerToken(); got != 10*2*(128+128)*2 {
		t.Fatalf("derived widths: %d", got)
	}
	// No kv head count: multi-head attention (kv heads = heads).
	if got := (ggufMeta{BlockCount: 2, EmbeddingLength: 64, HeadCount: []int{4}}).kvBytesPerToken(); got != 2*4*(16+16)*2 {
		t.Fatalf("MHA: %d", got)
	}
	// One kv head count per layer (0 for a layer without a cache).
	if got := (ggufMeta{BlockCount: 4, KeyLength: 64, ValueLength: 64, HeadCount: []int{8, 8, 8, 8}, HeadCountKV: []int{4, 0, 4, 0}}).kvBytesPerToken(); got != (4+0+4+0)*128*2 {
		t.Fatalf("per layer: %d", got)
	}
	// A hybrid model with a cache in every 4th layer: counted for ceil(layers/4) layers (an upper bound).
	if got := (ggufMeta{BlockCount: 30, KeyLength: 256, ValueLength: 256, HeadCount: []int{16}, HeadCountKV: []int{4}, FullAttnEvery: 4}).kvBytesPerToken(); got != 8*4*512*2 {
		t.Fatalf("hybrid: %d", got)
	}
	// Not enough in the file: no estimate (0), never a guess.
	for _, bad := range []ggufMeta{{}, {BlockCount: 10}, {BlockCount: 10, HeadCount: []int{8}}} {
		if got := bad.kvBytesPerToken(); got != 0 {
			t.Fatalf("%+v: %d", bad, got)
		}
	}
}

// The estimate for the two sample models (hand-computed constants pin the formula): need = file + tokens x kvBytesPerToken + 1 GiB. The calibrated numbers with the lab's real
// file sizes are in TestContextEstimateTable.
func TestContextNeedBytesForTwoSampleModels(t *testing.T) {
	m4, _ := readGGUFMeta(writeGGUFFile(t, model4B()))
	m9, _ := readGGUFMeta(writeGGUFFile(t, model9B(40960)))
	const flat = 1 << 30
	file4, file9 := int64(2576980378), int64(5583457484)
	for _, c := range []struct {
		name   string
		meta   ggufMeta
		file   int64
		tokens int
		kv     int64
	}{
		{"4B 4096", m4, file4, 4096, 570425344}, {"4B 16384", m4, file4, 16384, 2281701376}, {"4B 32768", m4, file4, 32768, 4563402752},
		{"9B 4096", m9, file9, 4096, 603979776}, {"9B 16384", m9, file9, 16384, 2415919104}, {"9B 32768", m9, file9, 32768, 4831838208},
	} {
		need, kv, ok := contextNeedBytes(c.meta, c.file, c.tokens)
		if !ok || kv != c.kv || need != c.file+c.kv+flat {
			t.Fatalf("%s: need=%d kv=%d ok=%v want %d", c.name, need, kv, ok, c.file+c.kv+flat)
		}
	}
	if _, _, ok := contextNeedBytes(ggufMeta{}, file9, 4096); ok {
		t.Fatal("no metadata, no estimate")
	}
}

// A model whose metadata cannot be read still gets an estimate (the cache assumed at file/16384 per token), never silence: the earlier code returned no estimate and so
// no warning at all for such a model.
func TestContextRoughNeedBytesIsOnTheHighSide(t *testing.T) {
	m9, _ := readGGUFMeta(writeGGUFFile(t, model9B(40960)))
	file9 := int64(5583457484)
	for _, tokens := range localContextChoices {
		rough, kv, ok := contextRoughNeedBytes(file9, tokens)
		exact, _, _ := contextNeedBytes(m9, file9, tokens)
		if !ok || kv != file9/16384*int64(tokens) || rough < exact {
			t.Fatalf("%d: rough %d (kv %d) below the exact estimate %d", tokens, rough, kv, exact)
		}
	}
	if _, _, ok := contextRoughNeedBytes(0, 4096); ok {
		t.Fatal("no file size, no estimate")
	}
}

// A broken file is an error, never a panic or a runaway allocation.
func TestGGUFMetaRejectsBrokenFiles(t *testing.T) {
	good := model9B(40960)
	hdr := func(nkv uint64, rest ...byte) []byte {
		b := append([]byte("GGUF"), 3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
		b = binary.LittleEndian.AppendUint64(b, nkv)
		return append(b, rest...)
	}
	le64 := func(v uint64) []byte { return binary.LittleEndian.AppendUint64(nil, v) }
	cases := map[string][]byte{
		"empty":            {},
		"wrong magic":      append([]byte("GGUX"), good[4:]...),
		"truncated":        good[:len(good)/2],
		"header only":      good[:24],
		"huge key count":   hdr(1 << 40),
		"unsupported ver":  append([]byte("GGUF"), 9, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0),
		"unknown type":     buildGGUF([]gkv{{"x.y", 77, uint32(1)}}),
		"giant key length": hdr(1, le64(1<<40)...),
		"giant string":     hdr(1, append(append(le64(3), "a.b"...), append([]byte{ggufStr, 0, 0, 0}, le64(1<<62)...)...)...),
		"giant array":      hdr(1, append(append(le64(3), "a.b"...), append(append([]byte{ggufArr, 0, 0, 0}, []byte{ggufStr, 0, 0, 0}...), le64(1<<62)...)...)...),
	}
	for name, b := range cases {
		if _, err := readGGUFMeta(writeGGUFFile(t, b)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := readGGUFMeta(filepath.Join(t.TempDir(), "missing.gguf")); err == nil {
		t.Error("a missing file is an error")
	}
}

// ---- the setting and the file ----

func ctxService(t testing.TB) (*AssistantService, *int) {
	t.Helper()
	s := newDefService(t)
	// A closed local port as the settings address: status() fails fast and no DNS lookup happens.
	s.settings, s.loadedAt = assistantSettings{URL: "http://127.0.0.1:1", Key: "k"}, time.Now().Add(time.Hour)
	stored := new(int)
	*stored = localContextDefault
	s.lc.load = func(context.Context) (int, bool) { return *stored, true }
	s.lc.store = func(_ context.Context, n int) error { *stored = n; return nil }
	return s, stored
}

func TestLocalContextChoicesAreValidated(t *testing.T) {
	for _, n := range []int{4096, 8192, 16384, 32768} {
		if !validLocalContext(n) {
			t.Fatalf("%d must be valid", n)
		}
	}
	for _, n := range []int{0, -1, 1, 2048, 4097, 12288, 65536, 1 << 31} {
		if validLocalContext(n) {
			t.Fatalf("%d must be refused", n)
		}
	}
}

func TestSyncContextFileWritesAndRemoves(t *testing.T) {
	s := newDefService(t)
	path := s.contextFilePath()
	read := func() string { b, _ := os.ReadFile(path); return string(b) }
	exists := func() bool { _, err := os.Stat(path); return err == nil }

	if ch, err := s.syncContextFile(4096); err != nil || ch || exists() {
		t.Fatalf("4096 with no file is the state of every earlier install: nothing to do (%v %v)", ch, err)
	}
	if ch, err := s.syncContextFile(16384); err != nil || !ch || read() != "16384\n" {
		t.Fatalf("write 16384: %v %v %q", ch, err, read())
	}
	if ch, err := s.syncContextFile(16384); err != nil || ch {
		t.Fatalf("the same value again is not a change: %v %v", ch, err)
	}
	if ch, err := s.syncContextFile(8192); err != nil || !ch || read() != "8192\n" {
		t.Fatalf("8192: %v %v %q", ch, err, read())
	}
	if ch, err := s.syncContextFile(4096); err != nil || !ch || exists() {
		t.Fatalf("4096 removes the file: %v %v", ch, err)
	}
	if ch, err := s.syncContextFile(4096); err != nil || ch {
		t.Fatalf("removing twice: %v %v", ch, err)
	}
	// A value outside the list is never written.
	if ch, err := s.syncContextFile(12345); err != nil || ch || exists() {
		t.Fatalf("invalid value: %v %v", ch, err)
	}
	// A hand-written file that means 4096 to the script is replaced when the setting is 16384; one that already holds the value in another spelling is left as it is.
	_ = os.WriteFile(path, []byte("junk"), 0o644)
	if s.contextFileValue() != 4096 {
		t.Fatal("junk reads as 4096, like the script")
	}
	if ch, err := s.syncContextFile(16384); err != nil || !ch || read() != "16384\n" {
		t.Fatalf("%v %v %q", ch, err, read())
	}
	_ = os.WriteFile(path, []byte(" 16384 \r\n"), 0o644)
	if ch, err := s.syncContextFile(16384); err != nil || ch || read() != " 16384 \r\n" {
		t.Fatalf("same value, different spelling: no change: %v %v %q", ch, err, read())
	}
	// No models volume on this node (an external address): nothing is written.
	none := NewAssistantService(nil)
	none.dir = filepath.Join(t.TempDir(), "absent")
	if ch, err := none.syncContextFile(16384); err != nil || ch {
		t.Fatalf("%v %v", ch, err)
	}
}

// The loop must not touch the file when the setting cannot be read (a database outage would otherwise remove the file and restart the server at 4096).
func TestContextSyncLeavesTheFileAloneWhenTheSettingIsUnreadable(t *testing.T) {
	s := newDefService(t)
	_ = os.WriteFile(s.contextFilePath(), []byte("16384\n"), 0o644)
	s.lc.load = func(context.Context) (int, bool) { return localContextDefault, false }
	s.contextSyncOnce(context.Background())
	if s.contextFileValue() != 16384 {
		t.Fatal("an unreadable setting must not change the file")
	}
	// No database at all: the same.
	s.lc.load = nil
	s.contextSyncOnce(context.Background())
	if s.contextFileValue() != 16384 {
		t.Fatal("no database must not change the file")
	}
	// Readable again: the file follows the setting.
	s.lc.load = func(context.Context) (int, bool) { return 8192, true }
	s.contextSyncOnce(context.Background())
	if s.contextFileValue() != 8192 {
		t.Fatal("the file must follow the setting")
	}
}

// Every node keeps its own file equal to the one cluster-wide setting.
func TestContextSyncFollowsTheSettingOnEveryNode(t *testing.T) {
	setting := 16384
	nodes := []*AssistantService{newDefService(t), newDefService(t)}
	for _, s := range nodes {
		s.lc.load = func(context.Context) (int, bool) { return setting, true }
	}
	for _, s := range nodes {
		s.contextSyncOnce(context.Background())
	}
	for i, s := range nodes {
		if s.contextFileValue() != 16384 {
			t.Fatalf("node %d: %d", i, s.contextFileValue())
		}
	}
	setting = 4096
	for _, s := range nodes {
		s.contextSyncOnce(context.Background())
		if _, err := os.Stat(s.contextFilePath()); err == nil {
			t.Fatal("4096 means no file")
		}
	}
}

func TestParseAssistantGateReadsTheWrapper3Fields(t *testing.T) {
	g := parseAssistantGate("state=running mem_kb=32000000 cpus=8 ctx=16384 ctxwant=32768 memlimit=8589934592 wrapper=3\n")
	if g.State != "running" || g.Wrapper != 3 || g.Ctx != 16384 || g.CtxWant != 32768 || g.MemLimit != 8589934592 || g.MemKB != 32000000 || g.CPUs != 8 {
		t.Fatalf("%+v", g)
	}
	old := parseAssistantGate("state=running mem_kb=1 cpus=1 wrapper=2")
	if old.Wrapper != 2 || old.Ctx != 0 || old.MemLimit != 0 {
		t.Fatalf("%+v", old)
	}
	for _, junk := range []string{"ctx=abc memlimit=-5x wrapper=3", "ctx= ctxwant= memlimit= wrapper=", "ctx"} {
		_ = parseAssistantGate(junk) // must not panic
	}
}

// ---- status ----

func putModel(t testing.TB, s *AssistantService, gguf []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, assistantModelFile), gguf, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(s.manifestPath())
}

func TestContextStatusPhasesAndSupport(t *testing.T) {
	s, stored := ctxService(t)
	ctx := context.Background()
	putModel(t, s, model9B(40960))

	// A service that has not written its state yet.
	if st := s.contextStatus(ctx); st.Phase != "restarting" || st.Supported || st.Tokens != 4096 {
		t.Fatalf("no state yet: %+v", st)
	}
	// 2.0.140 / wrapper-2 scripts: 4096 is built in, the setting cannot be applied.
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 wrapper=2")
	*stored = 16384
	s.lc.mu.Lock()
	s.lc.at = time.Time{}
	s.lc.mu.Unlock()
	st := s.contextStatus(ctx)
	if st.Phase != "needs_update" || st.Supported || st.Server != 4096 || st.Tokens != 16384 {
		t.Fatalf("wrapper 2: %+v", st)
	}
	// Wrapper 3 that has not restarted yet (still on the old value).
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=8589934592 wrapper=3")
	if st := s.contextStatus(ctx); st.Phase != "restarting" || !st.Supported || st.Server != 4096 {
		t.Fatalf("restarting: %+v", st)
	}
	// Applied.
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=16384 ctxwant=16384 memlimit=8589934592 wrapper=3")
	if st := s.contextStatus(ctx); st.Phase != "ok" || st.Server != 16384 {
		t.Fatalf("ok: %+v", st)
	}
	// The script could not start the server with it and fell back.
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=16384 memlimit=8589934592 wrapper=3")
	if st := s.contextStatus(ctx); st.Phase != "fallback" || st.Server != 4096 || st.Wanted != 16384 {
		t.Fatalf("fallback: %+v", st)
	}
	// Waiting for a model: nothing to compare yet.
	writeGate(t, s, "state=waiting_model mem_kb=32000000 cpus=8 memlimit=8589934592 wrapper=3")
	if st := s.contextStatus(ctx); st.Phase != "ok" || st.Server != 0 {
		t.Fatalf("waiting for a model: %+v", st)
	}
	// No local service at all.
	s.svcProbe = func(context.Context) bool { return false }
	if st := s.contextStatus(ctx); st.Phase != "none" || len(st.Estimates) != 0 {
		t.Fatalf("no service: %+v", st)
	}
}

func TestContextStatusEstimatesAgainstTheContainerLimit(t *testing.T) {
	s, _ := ctxService(t)
	ctx := context.Background()
	putModel(t, s, model9B(40960))
	fi, _ := os.Stat(filepath.Join(s.dir, assistantModelFile))
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")

	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=5368709120 wrapper=3") // 5 GiB
	st := s.contextStatus(ctx)
	if st.MemoryLimitBytes != 5<<30 || st.MemoryLimitSource != "container" || st.KVBytesPerToken != 147456 || st.ModelBytes != fi.Size() || st.ModelContext != 40960 || len(st.Estimates) != 4 {
		t.Fatalf("%+v", st)
	}
	for _, e := range st.Estimates {
		want := fi.Size() + e.KVBytes + 1<<30
		if e.NeedBytes != want || e.KVBytes != int64(e.Tokens)*147456 || e.Fits == nil || (*e.Fits) != (want <= 5<<30) {
			t.Fatalf("%+v want need %d", e, want)
		}
		if e.AboveModel {
			t.Fatalf("40960 is the trained context: %+v", e)
		}
	}
	// A tiny file: 4096 and 16384 fit 5 GiB (1.6 and 3.3 GiB), 32768 does not (5.5 GiB: its cache alone is 4.5 GiB, plus the flat 1 GiB).
	if !*st.Estimates[0].Fits || !*st.Estimates[2].Fits || *st.Estimates[3].Fits {
		t.Fatalf("%+v", st.Estimates)
	}
	// A wrapper-2 service does not report its limit: the value the compose file gives the control plane is used, and it is said where it came from.
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 wrapper=2")
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "6G")
	if st := s.contextStatus(ctx); st.MemoryLimitBytes != 6<<30 || st.MemoryLimitSource != "env" {
		t.Fatalf("%+v", st)
	}
	// No limit anywhere: no verdict, no "fits".
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")
	if st := s.contextStatus(ctx); st.MemoryLimitBytes != 0 || st.Estimates[0].Fits != nil {
		t.Fatalf("%+v", st)
	}
	// A model whose metadata cannot be read: the rough estimate (cache assumed), marked as such, never silence.
	putModel(t, s, ggufBytes(3, 64))
	if st := s.contextStatus(ctx); len(st.Estimates) != 4 || st.KVBytesPerToken != 0 || !st.Estimates[0].Rough || st.Estimates[0].NeedBytes <= st.ModelBytes {
		t.Fatalf("%+v", st)
	}
	// The trained context of the model is reported and a larger choice is marked.
	putModel(t, s, model9B(8192))
	for _, e := range s.contextStatus(ctx).Estimates {
		if e.AboveModel != (e.Tokens > 8192) {
			t.Fatalf("%+v", e)
		}
	}
}

// ---- the fitness check uses the context the server runs with ----

func TestModelCheckMemoryRuleUsesTheContext(t *testing.T) {
	f := newModelFakeLlama(t, goodPlan)
	s := checkService(t, f)
	putModel(t, s, model9B(40960))
	_ = os.Remove(s.manifestPath())
	fi, _ := os.Stat(filepath.Join(s.dir, assistantModelFile))
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")
	// The fake server reports n_ctx 4096. With a 1 GiB container limit the estimate (file + cache + 1 GiB) is above the limit.
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=1073741824 wrapper=3")
	res := s.runModelCheck("tester")
	want := fi.Size() + 4096*147456 + 1<<30
	if res.Verdict != modelVerdictWeak || res.MemoryLimitBytes != 1<<30 || res.MemoryNeedBytes != want || !strings.Contains(reasonsEN(res), "4096-token context needs about") {
		t.Fatalf("%+v %s", res, reasonsEN(res))
	}
	// With a limit that holds it, the verdict is ok and the need is reported.
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=17179869184 wrapper=3")
	res = s.runModelCheck("tester")
	if res.Verdict != modelVerdictOK || res.MemoryNeedBytes != want {
		t.Fatalf("%+v %s", res, reasonsEN(res))
	}
	// The setting asks for 16384 but the script fell back to 4096 (the larger context could not start): said, and the verdict is weak.
	s.lc.mu.Lock()
	s.lc.tokens, s.lc.at = 16384, time.Now()
	s.lc.mu.Unlock()
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=16384 memlimit=17179869184 wrapper=3")
	res = s.runModelCheck("tester")
	if res.Verdict != modelVerdictWeak || !strings.Contains(reasonsEN(res), "configured context is 16384 tokens but the server runs with 4096") {
		t.Fatalf("%+v %s", res, reasonsEN(res))
	}
	// A model without readable metadata keeps the older rough rule.
	putModel(t, s, ggufBytes(3, 64))
	_ = os.Remove(s.manifestPath())
	s.lc.mu.Lock()
	s.lc.tokens = 4096
	s.lc.mu.Unlock()
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=1048576 wrapper=3")
	res = s.runModelCheck("tester")
	if res.Verdict != modelVerdictWeak || !strings.Contains(reasonsEN(res), "may not fit the assistant's memory limit") {
		t.Fatalf("%+v %s", res, reasonsEN(res))
	}
}

// ---- the route ----

type ctxAPI struct {
	t      *testing.T
	s      *AssistantService
	stored *int
	mux    *http.ServeMux
	stores int
}

func newCtxAPI(t *testing.T) *ctxAPI {
	t.Helper()
	s, stored := ctxService(t)
	c := &ctxAPI{t: t, s: s, stored: stored}
	inner := s.lc.store
	s.lc.store = func(ctx context.Context, n int) error { c.stores++; return inner(ctx, n) }
	a := &Assurance{Assistant: s}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	c.mux = http.NewServeMux()
	a.registerAssistantContextRoutes(c.mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")
	return c
}

func (c *ctxAPI) put(role auth.Role, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/analysis/assistant/local-context", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "tester-" + string(role), Role: role})))
	w := httptest.NewRecorder()
	c.mux.ServeHTTP(w, req)
	return w
}

func TestLocalContextRouteValidatesAndNeedsAdmin(t *testing.T) {
	c := newCtxAPI(t)
	putModel(t, c.s, model9B(40960))
	writeGate(t, c.s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=34359738368 wrapper=3")
	for _, body := range []string{`{"tokens":0}`, `{"tokens":5000}`, `{"tokens":-4096}`, `{"tokens":65536}`, `{}`, `{"tokens":"16384"}`, `not json`} {
		if w := c.put(auth.RoleAdmin, body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleAuditor, auth.Role("")} {
		if w := c.put(role, `{"tokens":16384}`); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
			t.Fatalf("role %q: %d", role, w.Code)
		}
	}
	if c.stores != 0 || *c.stored != 4096 {
		t.Fatalf("nothing may be saved by a refused request: stores=%d", c.stores)
	}
	if _, err := os.Stat(c.s.contextFilePath()); err == nil {
		t.Fatal("no file for a refused request")
	}
}

func TestLocalContextRouteSavesWritesTheFileAndRemovesItAt4096(t *testing.T) {
	c := newCtxAPI(t)
	putModel(t, c.s, model9B(40960))
	writeGate(t, c.s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=34359738368 wrapper=3") // 32 GiB: everything fits a tiny file
	w := c.put(auth.RoleAdmin, `{"tokens":16384}`)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var st struct {
		Context AssistantContext `json:"context"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if *c.stored != 16384 || st.Context.Tokens != 16384 || st.Context.Phase != "restarting" || len(st.Context.Estimates) != 4 {
		t.Fatalf("stored %d, %+v", *c.stored, st.Context)
	}
	if b, _ := os.ReadFile(c.s.contextFilePath()); string(b) != "16384\n" {
		t.Fatalf("file %q", b)
	}
	if w := c.put(auth.RoleAdmin, `{"tokens":4096}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(c.s.contextFilePath()); err == nil || *c.stored != 4096 {
		t.Fatalf("4096 removes the file (stored %d)", *c.stored)
	}
}

// A context the estimate says will not fit the container's limit is NOT saved until the administrator confirms; the answer carries the numbers and how to raise the limit.
// The default context is never held back (lowering it is how a memory problem is fixed).
func TestLocalContextRouteWarnsBeforeSavingWhenTheMemoryDoesNotFit(t *testing.T) {
	c := newCtxAPI(t)
	putModel(t, c.s, model9B(40960))
	writeGate(t, c.s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=2147483648 wrapper=3") // 2 GiB
	w := c.put(auth.RoleAdmin, `{"tokens":16384}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	out := mdlJSON(t, w)
	if out["code"] != "assistant_context_memory" || out["limit_bytes"] != float64(2<<30) || out["need_bytes"].(float64) < float64(2<<30) || out["tokens"] != float64(16384) {
		t.Fatalf("%v", out)
	}
	en, tr := out["error_en"].(string), out["error"].(string)
	for _, want := range []string{"16384 tokens", "needs about", "limited to 2.0 GiB", "ASSISTANT_MEMORY=", "./install.sh --assistant-memory", "docker compose up -d --no-deps --force-recreate assistant", "/opt/qubesight-node", "lowers the context one step"} {
		if !strings.Contains(en, want) {
			t.Fatalf("EN lacks %q: %s", want, en)
		}
	}
	if !strings.Contains(tr, "ASSISTANT_MEMORY=") || !strings.Contains(tr, "16384") {
		t.Fatalf("TR: %s", tr)
	}
	if c.stores != 0 || *c.stored != 4096 {
		t.Fatal("the warning must come before anything is saved")
	}
	if _, err := os.Stat(c.s.contextFilePath()); err == nil {
		t.Fatal("no file before confirmation")
	}
	// Confirmed: saved (the start script keeps the server from looping), the audit marks it.
	if w := c.put(auth.RoleAdmin, `{"tokens":16384,"confirm":true}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if *c.stored != 16384 || c.s.contextFileValue() != 16384 {
		t.Fatalf("stored %d", *c.stored)
	}
	// Going back to 4096 never needs a confirmation, even though the model does not fit 2 GiB at 4096 either.
	if w := c.put(auth.RoleAdmin, `{"tokens":4096}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestLocalContextRouteWarnsAboveTheTrainedContext(t *testing.T) {
	c := newCtxAPI(t)
	putModel(t, c.s, model9B(8192))
	writeGate(t, c.s, "state=running mem_kb=32000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=34359738368 wrapper=3")
	if w := c.put(auth.RoleAdmin, `{"tokens":8192}`); w.Code != http.StatusOK {
		t.Fatalf("8192 is the trained context: %d %s", w.Code, w.Body.String())
	}
	w := c.put(auth.RoleAdmin, `{"tokens":16384}`)
	if w.Code != http.StatusConflict || !strings.Contains(mdlJSON(t, w)["error_en"].(string), "trained for at most 8192 tokens") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := c.put(auth.RoleAdmin, `{"tokens":16384,"confirm":true}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// Without a known memory limit there is no verdict to hold a value back for.
func TestLocalContextRouteWithoutAMemoryLimitSavesDirectly(t *testing.T) {
	c := newCtxAPI(t)
	putModel(t, c.s, model9B(40960))
	writeGate(t, c.s, "state=running mem_kb=32000000 cpus=8 wrapper=2")
	if w := c.put(auth.RoleAdmin, `{"tokens":32768}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// The wrapper-2 node reports that the setting cannot be applied yet.
	var st struct {
		Context AssistantContext `json:"context"`
	}
	w := c.put(auth.RoleAdmin, `{"tokens":32768}`)
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	if st.Context.Supported || st.Context.Phase != "needs_update" || st.Context.Server != 4096 || st.Context.Tokens != 32768 {
		t.Fatalf("%+v", st.Context)
	}
}

// Prompt budgeting: a request answered by this node's own server is sized for what that server runs with; everything else keeps 4096.
func TestEffectiveLocalContext(t *testing.T) {
	s, _ := ctxService(t)
	ctx := context.Background()
	writeGate(t, s, "state=running mem_kb=1 cpus=1 ctx=16384 ctxwant=16384 wrapper=3")
	if n := s.effectiveLocalContext(ctx); n != 4096 {
		t.Fatalf("via an address in the settings the other server's context is unknown: %d", n)
	}
	s.settings = assistantSettings{Key: "k"} // no address in the settings: the local service
	if n := s.effectiveLocalContext(ctx); n != 16384 {
		t.Fatalf("the node's own server runs 16384: %d", n)
	}
	writeGate(t, s, "state=running mem_kb=1 cpus=1 wrapper=2")
	if n := s.effectiveLocalContext(ctx); n != 4096 {
		t.Fatalf("an older script: %d", n)
	}
	writeGate(t, s, "state=waiting_model mem_kb=1 cpus=1 wrapper=3")
	if n := s.effectiveLocalContext(ctx); n != 4096 {
		t.Fatalf("no server running: %d", n)
	}
}

func TestShorterLocalRequestUsesTheServersContext(t *testing.T) {
	req := llm.Request{MaxTokens: 300, Messages: []llm.Message{{Role: "user", Content: "q"}}}
	small := shorterLocalRequest(req, 3300, 4096) // room = 4096-3300-200 = 596
	if small.MaxTokens != 596 {
		t.Fatalf("room-bound answer budget: %d", small.MaxTokens)
	}
	if big := shorterLocalRequest(req, 3300, 16384); big.MaxTokens != 600 { // not room-bound: max(2*300, 600) = 600, never above 900
		t.Fatalf("a larger context does not enlarge the answer budget beyond the cap: %d", big.MaxTokens)
	}
	if capped := shorterLocalRequest(llm.Request{MaxTokens: 800, Messages: []llm.Message{{Role: "user", Content: "q"}}}, 100, 32768); capped.MaxTokens != 900 {
		t.Fatalf("cap 900: %d", capped.MaxTokens)
	}
}

// ---- 2.0.141 lab findings: per-node limits and the wait for running requests ----

// A pending change that waits for running local requests says how many (the slot holder and requests served for other nodes); the requests are not touched.
func TestContextStatusCountsTheRequestsAChangeWaitsFor(t *testing.T) {
	s, stored := ctxService(t)
	ctx := context.Background()
	putModel(t, s, model9B(40960))
	*stored = 8192
	s.lc.mu.Lock()
	s.lc.at = time.Time{}
	s.lc.mu.Unlock()
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=16384 ctxwant=16384 memlimit=8589934592 wrapper=3")
	if st := s.contextStatus(ctx); st.Phase != "restarting" || st.WaitingRequests != 0 {
		t.Fatalf("nothing running: %+v", st)
	}
	s.lq.mu.Lock()
	s.lq.busy = true // an Investigate summary holds the single slot
	s.lq.mu.Unlock()
	s.lc.peerBusy.Add(2) // two requests of other nodes
	if st := s.contextStatus(ctx); st.Phase != "restarting" || st.WaitingRequests != 3 {
		t.Fatalf("3 running requests expected: %+v", st)
	}
	if n := s.runningLocalRequests(); n != 3 {
		t.Fatalf("runningLocalRequests %d", n)
	}
	// once the server runs with the value the wait is over
	writeGate(t, s, "state=running mem_kb=32000000 cpus=8 ctx=8192 ctxwant=8192 memlimit=8589934592 wrapper=3")
	if st := s.contextStatus(ctx); st.Phase != "ok" || st.WaitingRequests != 0 {
		t.Fatalf("applied: %+v", st)
	}
}

// The heartbeat row carries what the node was asked for, its state, ITS memory limit and its own estimates: a node that fell back says why.
func TestNodeRowCarriesTheNodesOwnContextAndLimit(t *testing.T) {
	s, stored := ctxService(t)
	ctx := context.Background()
	putModel(t, s, model9B(40960))
	*stored = 32768
	s.lc.mu.Lock()
	s.lc.at = time.Time{}
	s.lc.mu.Unlock()
	writeGate(t, s, "state=running mem_kb=8000000 cpus=4 ctx=4096 ctxwant=32768 memlimit=5368709120 wrapper=3") // 5 GiB, fell back
	var n AssistantNodeStatus
	s.fillNodeContext(ctx, &n)
	if n.ContextAsked != 32768 || n.ContextPhase != "fallback" || n.MemoryLimitBytes != 5<<30 || len(n.ContextEstimates) != 4 {
		t.Fatalf("%+v", n)
	}
	var e32 *ContextEstimate
	for i := range n.ContextEstimates {
		if n.ContextEstimates[i].Tokens == 32768 {
			e32 = &n.ContextEstimates[i]
		}
	}
	if e32 == nil || e32.Fits == nil || *e32.Fits || e32.NeedBytes <= 5<<30 {
		t.Fatalf("32768 must not fit 5 GiB: %+v", e32)
	}
	// no local service: nothing is added
	s.svcProbe = func(context.Context) bool { return false }
	var none AssistantNodeStatus
	s.fillNodeContext(ctx, &none)
	if none.ContextPhase != "" || none.MemoryLimitBytes != 0 {
		t.Fatalf("%+v", none)
	}
}

// The warning before saving names every node whose own limit cannot hold the context, also when THIS node fits; it stays a confirm (409 without confirm, 200 with).
func TestContextWarningNamesOtherNodesThatDoNotFit(t *testing.T) {
	c := newCtxAPI(t)
	s := c.s
	putModel(t, s, model9B(40960))
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")
	writeGate(t, s, "state=running mem_kb=64000000 cpus=8 ctx=4096 ctxwant=4096 memlimit=34359738368 wrapper=3") // this node: 32 GiB
	no, yes := false, true
	s.lc.nodes = func(context.Context) []AssistantNodeStatus {
		return []AssistantNodeStatus{
			{Node: "node-1", Self: true, Service: true, MemoryLimitBytes: 32 << 30, ContextEstimates: []ContextEstimate{{Tokens: 32768, NeedBytes: 11 << 30, Fits: &yes}}},
			{Node: "node-2", Service: true, MemoryLimitBytes: 6 << 30, ContextEstimates: []ContextEstimate{{Tokens: 32768, NeedBytes: 11 << 30, Fits: &no}}},
			{Node: "node-3", Service: true, MemoryLimitBytes: 16 << 30, ContextEstimates: []ContextEstimate{{Tokens: 32768, NeedBytes: 11 << 30, Fits: &yes}}},
		}
	}
	msg, need, limit, warn := s.contextWarning(context.Background(), 32768)
	if !warn || need != 11<<30 || limit != 6<<30 {
		t.Fatalf("warn=%v need=%d limit=%d", warn, need, limit)
	}
	for _, want := range []string{"node-2", "6.0 GiB", "11.0 GiB"} {
		if !strings.Contains(msg.EN, want) || !strings.Contains(msg.TR, want) {
			t.Fatalf("the warning must name %q:\nTR %s\nEN %s", want, msg.TR, msg.EN)
		}
	}
	if strings.Contains(msg.EN, "node-3") || strings.Contains(msg.EN, "node-1") {
		t.Fatalf("only the node that does not fit is named: %s", msg.EN)
	}
	if !strings.Contains(msg.EN, "ASSISTANT_MEMORY") {
		t.Fatalf("the warning says how to raise the limit: %s", msg.EN)
	}
	// 16384 fits everywhere: no warning
	if _, _, _, w := s.contextWarning(context.Background(), 16384); w {
		t.Fatal("no warning expected")
	}
	// a confirm, not a block
	if rec := c.put(auth.RoleAdmin, `{"tokens":32768}`); rec.Code != http.StatusConflict {
		t.Fatalf("without confirm: %d %s", rec.Code, rec.Body.String())
	}
	if rec := c.put(auth.RoleAdmin, `{"tokens":32768,"confirm":true}`); rec.Code != http.StatusOK {
		t.Fatalf("with confirm: %d %s", rec.Code, rec.Body.String())
	}
}

// ---- wrapper 4: a kill at a context is measured, not estimated ----

func TestParseAssistantGateReadsReasonAndStepAt(t *testing.T) {
	g := parseAssistantGate("state=running mem_kb=1 cpus=2 ctx=8192 ctxwant=16384 memlimit=6442450944 reason=oom stepat=1765800000 wrapper=4\n")
	if g.Reason != "oom" || g.StepAt != 1765800000 || g.Ctx != 8192 || g.CtxWant != 16384 || g.Wrapper != 4 {
		t.Fatalf("%+v", g)
	}
	if g := parseAssistantGate("state=running ctx=4096 ctxwant=16384 reason=start wrapper=4"); g.Reason != "start" || g.StepAt != 0 {
		t.Fatalf("%+v", g)
	}
	// A value the script never writes is dropped.
	if g := parseAssistantGate("state=running reason=<script> stepat=x wrapper=4"); g.Reason != "" || g.StepAt != 0 {
		t.Fatalf("%+v", g)
	}
}

// Node 2 of the lab: 6 GiB limit, asked 16384, killed twice at 16384, stepped down to 8192. The status says why, marks the sizes above the applied one as measured not fitting
// (whatever the formula says) and keeps the one below as the formula says.
func TestContextStatusMarksTheKilledSizesAsMeasuredNotFitting(t *testing.T) {
	s, stored := ctxService(t)
	ctx := context.Background()
	putModel(t, s, model4B()) // a small cache: the formula alone would let 16384 through a large limit
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")
	*stored = 16384
	s.lc.mu.Lock()
	s.lc.at = time.Time{}
	s.lc.mu.Unlock()
	writeGate(t, s, "state=running mem_kb=8000000 cpus=4 ctx=8192 ctxwant=16384 memlimit=137438953472 reason=oom stepat=1765800000 wrapper=4") // 128 GiB: the formula fits everything
	st := s.contextStatus(ctx)
	if st.Phase != "fallback" || st.Reason != "oom" || st.StepAt != 1765800000 || st.Server != 8192 || st.Wanted != 16384 || st.Tokens != 16384 {
		t.Fatalf("%+v", st)
	}
	for _, e := range st.Estimates {
		// 16384: above the applied 8192, not above the asked 16384 -> measured. Everything else: the formula (128 GiB: all fit); 32768 was never tried.
		if killed := e.Tokens == 16384; e.Fits == nil || (e.Measured == "oom") != killed || *e.Fits == killed {
			t.Fatalf("%d: %+v", e.Tokens, e)
		}
	}
	// The pre-save warning for the killed size names this node and says it is measured.
	t.Setenv("QUBESIGHT_NODE_NAME", "node-2")
	msg, _, _, warn := s.contextWarning(ctx, 16384)
	if !warn || !strings.Contains(msg.EN, "node-2") || !strings.Contains(msg.EN, "already killed by the memory limit at this size") || !strings.Contains(msg.TR, "node-2 düğümündeki") {
		t.Fatalf("%v %+v", warn, msg)
	}
	// A wrapper-3 node (or no reason) has no measured sizes.
	writeGate(t, s, "state=running mem_kb=8000000 cpus=4 ctx=4096 ctxwant=16384 memlimit=137438953472 wrapper=3")
	for _, e := range s.contextStatus(ctx).Estimates {
		if e.Measured != "" {
			t.Fatalf("%+v", e)
		}
	}
}

// One audit record and one log line per step-down: the same stepat is not recorded again (not by the next tick, not after a restart of the control plane), a new one is.
func TestStepDownIsAuditedOncePerStep(t *testing.T) {
	s, _ := ctxService(t)
	var got []AuditEvent
	s.lc.audit = func(e AuditEvent) { got = append(got, e) }
	t.Setenv("QUBESIGHT_NODE_NAME", "node-2")
	writeGate(t, s, "state=running mem_kb=1 cpus=1 ctx=16384 ctxwant=16384 memlimit=6442450944 wrapper=4")
	s.noteContextStepDown()
	if len(got) != 0 {
		t.Fatalf("no step-down yet: %+v", got)
	}
	writeGate(t, s, "state=running mem_kb=1 cpus=1 ctx=8192 ctxwant=16384 memlimit=6442450944 reason=oom stepat=1765800000 wrapper=4")
	s.noteContextStepDown()
	s.noteContextStepDown()
	if len(got) != 1 || got[0].Action != "assistant_context_stepped_down" || got[0].Details["node"] != "node-2" || got[0].Details["asked_tokens"] != 16384 || got[0].Details["applied_tokens"] != 8192 || got[0].Details["memory_limit_bytes"] != int64(6442450944) {
		t.Fatalf("%+v", got)
	}
	// A restart of the control plane (no memory of the last step) does not record it again.
	s.lc.steppedAudited.Store(0)
	s.noteContextStepDown()
	if len(got) != 1 {
		t.Fatalf("recorded again after a restart: %d", len(got))
	}
	// The next step (8192 -> 4096) is a new record.
	writeGate(t, s, "state=running mem_kb=1 cpus=1 ctx=4096 ctxwant=16384 memlimit=6442450944 reason=oom stepat=1765803600 wrapper=4")
	s.noteContextStepDown()
	if len(got) != 2 || got[1].Details["applied_tokens"] != 4096 {
		t.Fatalf("%+v", got)
	}
	// A fall-back after a failed start (reason=start) is not a step-down.
	writeGate(t, s, "state=running mem_kb=1 cpus=1 ctx=4096 ctxwant=32768 memlimit=6442450944 reason=start wrapper=4")
	s.noteContextStepDown()
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

// ---- the "slow" verdict: the model file alone nearly fills the memory limit ----

func TestContextWarningSaysTheModelWillRunVerySlowly(t *testing.T) {
	s, _ := ctxService(t)
	ctx := context.Background()
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")
	t.Setenv("QUBESIGHT_NODE_NAME", "node-2")
	putModel(t, s, model9B(40960))
	fi, _ := os.Stat(filepath.Join(s.dir, assistantModelFile))
	// This node: the limit is (almost) the file itself.
	writeGate(t, s, fmt.Sprintf("state=running mem_kb=1 cpus=1 ctx=4096 ctxwant=4096 memlimit=%d wrapper=4", fi.Size()*100/90))
	st := s.contextStatus(ctx)
	if !st.ModelSlow {
		t.Fatalf("%+v", st)
	}
	msg, _, _, warn := s.contextWarning(ctx, 8192)
	if !warn || !strings.Contains(msg.EN, "runs very slowly on these nodes even if the server is not killed") || !strings.Contains(msg.EN, "node-2 (model") || !strings.Contains(msg.TR, "çok yavaş") {
		t.Fatalf("%v %+v", warn, msg)
	}
	// The node row carries the verdict for the other nodes.
	var row AssistantNodeStatus
	s.fillNodeContext(ctx, &row)
	if !row.ModelSlow {
		t.Fatalf("%+v", row)
	}
	// A roomy limit: no verdict.
	writeGate(t, s, "state=running mem_kb=1 cpus=1 ctx=4096 ctxwant=4096 memlimit=137438953472 wrapper=4")
	if st := s.contextStatus(ctx); st.ModelSlow {
		t.Fatalf("%+v", st)
	}
	// Only ANOTHER node is starved: the warning (confirm, not block) names it although this node's estimate fits.
	s.lc.nodes = func(context.Context) []AssistantNodeStatus {
		return []AssistantNodeStatus{{Node: "node-1", Service: true, ModelSlow: true, MemoryLimitBytes: 6 << 30}}
	}
	msg, _, _, warn = s.contextWarning(ctx, 8192)
	if !warn || !strings.Contains(msg.EN, "very slowly") || !strings.Contains(msg.EN, "node-1") || !strings.Contains(msg.EN, "Raise the memory limit") {
		t.Fatalf("%v %+v", warn, msg)
	}
	// The baseline is checked like every other size (D2): this node's limit is roomy, only the other node is starved, so 4096 warns because of node-1 and says so.
	if msg, _, _, w := s.contextWarning(ctx, 4096); !w || !strings.Contains(msg.EN, "node-1") {
		t.Fatalf("4096 is warned about like any size: %v %+v", w, msg)
	}
}

// D2 (lab, 2026-12-17): node 2 (6 GiB) accepted 4096 without the memory warning although Bilge needs 6.71 GiB there; only 8192 and 32768 were refused. Every size, the smallest and the
// one already saved included, is checked, and the API agrees with the UI's "does not fit" label (ContextEstimate.Fits) for all four sizes on both nodes.
func TestContextWarningCoversEverySizeOnTheLabNodes(t *testing.T) {
	for _, c := range []struct {
		name  string
		limit int64
	}{{"node 2 (6 GiB)", lab6GiB}, {"node 1 (12 GiB)", lab12GiB}} {
		for _, saved := range localContextChoices {
			s, stored := ctxService(t)
			ctx := context.Background()
			t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")
			putModel(t, s, model9B(40960))
			if err := os.Truncate(filepath.Join(s.dir, assistantModelFile), labBilgeFile); err != nil { // the real size of the file (sparse)
				t.Skip("cannot size the fixture:", err)
			}
			writeGate(t, s, fmt.Sprintf("state=running mem_kb=1 cpus=1 ctx=%d ctxwant=%d memlimit=%d wrapper=4", saved, saved, c.limit))
			*stored = saved
			s.lc.mu.Lock()
			s.lc.at = time.Time{}
			s.lc.mu.Unlock()
			st := s.contextStatus(ctx)
			if len(st.Estimates) != 4 {
				t.Fatalf("%s: %+v", c.name, st)
			}
			for _, e := range st.Estimates {
				_, _, _, warn := s.contextWarning(ctx, e.Tokens)
				noFit := e.Fits != nil && !*e.Fits
				if (c.limit == lab6GiB) != noFit {
					t.Errorf("%s %d: the estimate %.2f GiB against %.1f GiB: fits=%v", c.name, e.Tokens, ctxGiB(e.NeedBytes), ctxGiB(c.limit), !noFit)
				}
				// UI label and API agree for this node; the 6 GiB node also carries the "very slow" verdict, which warns on its own.
				if warn != (noFit || st.ModelSlow) {
					t.Errorf("%s size %d (saved %d): API warns=%v, UI label does not fit=%v, slow=%v", c.name, e.Tokens, saved, warn, noFit, st.ModelSlow)
				}
			}
		}
	}
}
