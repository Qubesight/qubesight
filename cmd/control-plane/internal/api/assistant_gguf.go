// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"time"
)

// GGUF metadata (2.0.141): the few numbers needed to estimate how much memory a context size costs for the model that is loaded. The reader walks the
// key/value section of a GGUF file (versions 2 and 3), keeps only the integer fields below and skips everything else (the tokenizer arrays are skipped without being
// kept). It never reads the tensor data, never allocates more than a few kilobytes for a value and gives up on a malformed file with an error.
//
// Fields (arch = the value of general.architecture):
//
//	{arch}.block_count                    layers
//	{arch}.embedding_length               model width
//	{arch}.attention.head_count           attention heads (an int, or one int per layer)
//	{arch}.attention.head_count_kv        key/value heads (an int, or one int per layer; absent = head_count)
//	{arch}.attention.key_length           per-head key width (absent = embedding_length / head_count)
//	{arch}.attention.value_length         per-head value width (absent = key_length)
//	{arch}.context_length                 the context the model was trained for
//	{arch}.full_attention_interval        hybrid models: only every n-th layer keeps a key/value cache

// ggufMeta is what estimateContextMemory needs. Zero means "not in the file".
type ggufMeta struct {
	Arch            string
	BlockCount      int
	EmbeddingLength int
	HeadCount       []int // one value, or one per layer
	HeadCountKV     []int // one value, or one per layer
	KeyLength       int
	ValueLength     int
	ContextLength   int
	FullAttnEvery   int
}

const (
	ggufMaxKeys   = 1 << 20 // refuse a header that claims more key/value pairs than any real model has
	ggufMaxKeyLen = 1 << 12
	ggufMaxStrLen = 1 << 24 // longest string value that is read at all (only general.architecture is read; the rest is skipped)
	ggufMaxArr    = 1 << 16 // per-layer arrays above this are not kept
)

// GGUF value types.
const (
	ggufU8, ggufI8, ggufU16, ggufI16, ggufU32, ggufI32, ggufF32, ggufBool = 0, 1, 2, 3, 4, 5, 6, 7
	ggufStr, ggufArr, ggufU64, ggufI64, ggufF64                           = 8, 9, 10, 11, 12
)

func ggufFixedSize(t uint32) int {
	switch t {
	case ggufU8, ggufI8, ggufBool:
		return 1
	case ggufU16, ggufI16:
		return 2
	case ggufU32, ggufI32, ggufF32:
		return 4
	case ggufU64, ggufI64, ggufF64:
		return 8
	}
	return 0
}

type ggufReader struct {
	r   *bufio.Reader
	err error
}

func (g *ggufReader) bytes(n int) []byte {
	if g.err != nil {
		return nil
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(g.r, b); err != nil {
		g.err = err
		return nil
	}
	return b
}

func (g *ggufReader) u32() uint32 {
	b := g.bytes(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

func (g *ggufReader) u64() uint64 {
	b := g.bytes(8)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}

func (g *ggufReader) skip(n uint64) {
	if g.err != nil {
		return
	}
	for n > 0 {
		step := n
		if step > 1<<30 {
			step = 1 << 30
		}
		d, err := g.r.Discard(int(step))
		n -= uint64(d)
		if err != nil {
			g.err = err
			return
		}
	}
}

// intOf reads a fixed-size integer value of type t (floats and bools are consumed and returned as 0).
func (g *ggufReader) intOf(t uint32) int64 {
	n := ggufFixedSize(t)
	b := g.bytes(n)
	if b == nil {
		return 0
	}
	switch t {
	case ggufU8, ggufBool:
		return int64(b[0])
	case ggufI8:
		return int64(int8(b[0]))
	case ggufU16:
		return int64(binary.LittleEndian.Uint16(b))
	case ggufI16:
		return int64(int16(binary.LittleEndian.Uint16(b)))
	case ggufU32:
		return int64(binary.LittleEndian.Uint32(b))
	case ggufI32:
		return int64(int32(binary.LittleEndian.Uint32(b)))
	case ggufU64:
		v := binary.LittleEndian.Uint64(b)
		if v > math.MaxInt32*4 {
			return 0
		}
		return int64(v)
	case ggufI64:
		return int64(binary.LittleEndian.Uint64(b))
	}
	return 0
}

// skipValue consumes a value of type t that is not kept.
func (g *ggufReader) skipValue(t uint32, depth int) {
	switch {
	case g.err != nil:
	case t == ggufStr:
		g.skip(g.u64())
	case t == ggufArr:
		if depth > 2 {
			g.err = errors.New("gguf: arrays nested too deep")
			return
		}
		et, n := g.u32(), g.u64()
		if sz := ggufFixedSize(et); sz > 0 {
			if n > math.MaxInt64/uint64(sz) {
				g.err = errors.New("gguf: array too long")
				return
			}
			g.skip(n * uint64(sz))
			return
		}
		for i := uint64(0); i < n && g.err == nil; i++ {
			g.skipValue(et, depth+1)
		}
	case ggufFixedSize(t) > 0:
		g.skip(uint64(ggufFixedSize(t)))
	default:
		g.err = errors.New("gguf: unknown value type")
	}
}

// readGGUFMeta reads the metadata fields above from the file at path.
func readGGUFMeta(path string) (ggufMeta, error) {
	f, err := os.Open(path)
	if err != nil {
		return ggufMeta{}, err
	}
	defer f.Close()
	g := &ggufReader{r: bufio.NewReaderSize(f, 64<<10)}
	if string(g.bytes(4)) != "GGUF" {
		return ggufMeta{}, errors.New("not a GGUF file")
	}
	if v := g.u32(); !ggufVersions[v] {
		return ggufMeta{}, errors.New("unsupported GGUF version")
	}
	_ = g.u64() // tensor count
	nkv := g.u64()
	if g.err != nil {
		return ggufMeta{}, g.err
	}
	if nkv > ggufMaxKeys {
		return ggufMeta{}, errors.New("gguf: implausible key count")
	}
	ints := map[string][]int{} // suffix after the architecture prefix -> values
	arch := ""
	suffixes := map[string]bool{"block_count": true, "embedding_length": true, "attention.head_count": true, "attention.head_count_kv": true,
		"attention.key_length": true, "attention.value_length": true, "context_length": true, "full_attention_interval": true}
	for i := uint64(0); i < nkv && g.err == nil; i++ {
		kl := g.u64()
		if kl > ggufMaxKeyLen {
			return ggufMeta{}, errors.New("gguf: key too long")
		}
		key := string(g.bytes(int(kl)))
		t := g.u32()
		if g.err != nil {
			break
		}
		if key == "general.architecture" && t == ggufStr {
			n := g.u64()
			if n > 256 {
				return ggufMeta{}, errors.New("gguf: architecture name too long")
			}
			arch = string(g.bytes(int(n)))
			continue
		}
		dot := strings.IndexByte(key, '.')
		if dot <= 0 || !suffixes[key[dot+1:]] || strings.HasPrefix(key, "tokenizer.") || strings.HasPrefix(key, "general.") {
			g.skipValue(t, 0)
			continue
		}
		suf := key[dot+1:]
		switch {
		case ggufFixedSize(t) > 0 && t != ggufF32 && t != ggufF64:
			ints[key[:dot]+"|"+suf] = []int{int(g.intOf(t))}
		case t == ggufArr:
			et, n := g.u32(), g.u64()
			if ggufFixedSize(et) == 0 || et == ggufF32 || et == ggufF64 || n > ggufMaxArr {
				g.skipValue2(et, n)
				continue
			}
			vals := make([]int, 0, n)
			for j := uint64(0); j < n && g.err == nil; j++ {
				vals = append(vals, int(g.intOf(et)))
			}
			ints[key[:dot]+"|"+suf] = vals
		default:
			g.skipValue(t, 0)
		}
	}
	if g.err != nil {
		return ggufMeta{}, g.err
	}
	m := ggufMeta{Arch: arch}
	pick := func(suf string) []int { return ints[arch+"|"+suf] }
	one := func(suf string) int {
		if v := pick(suf); len(v) > 0 {
			return v[0]
		}
		return 0
	}
	m.BlockCount, m.EmbeddingLength = one("block_count"), one("embedding_length")
	m.HeadCount, m.HeadCountKV = pick("attention.head_count"), pick("attention.head_count_kv")
	m.KeyLength, m.ValueLength = one("attention.key_length"), one("attention.value_length")
	m.ContextLength, m.FullAttnEvery = one("context_length"), one("full_attention_interval")
	return m, nil
}

// skipValue2 consumes the elements of an array whose element type and count were already read.
func (g *ggufReader) skipValue2(et uint32, n uint64) {
	if sz := ggufFixedSize(et); sz > 0 {
		if n > math.MaxInt64/uint64(sz) {
			g.err = errors.New("gguf: array too long")
			return
		}
		g.skip(n * uint64(sz))
		return
	}
	for i := uint64(0); i < n && g.err == nil; i++ {
		g.skipValue(et, 1)
	}
}

// kvBytesPerToken is the size of the key/value cache for one token of context (f16 keys and values, which is what llama-server uses without cache-type options):
// the sum over the layers that keep a cache of kv_heads x (key_length + value_length) x 2 bytes. It is an UPPER bound: sliding-window layers (Gemma) and
// recurrent layers keep less, and a hybrid model with full_attention_interval n is counted with ceil(layers/n) cache layers. 0 when the file lacks the fields.
func (m ggufMeta) kvBytesPerToken() int64 {
	layers := m.BlockCount
	if layers <= 0 || len(m.HeadCount) == 0 && len(m.HeadCountKV) == 0 {
		return 0
	}
	at := func(v []int, l int) int {
		switch {
		case len(v) == 0:
			return 0
		case len(v) == 1:
			return v[0]
		case l < len(v):
			return v[l]
		}
		return 0
	}
	heads := func(l int) int { return at(m.HeadCount, l) }
	kvHeads := func(l int) int {
		if len(m.HeadCountKV) == 0 {
			return heads(l)
		}
		return at(m.HeadCountKV, l)
	}
	cacheLayers := layers
	if len(m.HeadCountKV) <= 1 && m.FullAttnEvery > 1 {
		cacheLayers = (layers + m.FullAttnEvery - 1) / m.FullAttnEvery
	}
	var total int64
	for l := 0; l < cacheLayers; l++ {
		kl, vl := m.KeyLength, m.ValueLength
		if kl == 0 && heads(l) > 0 {
			kl = m.EmbeddingLength / heads(l)
		}
		if vl == 0 {
			vl = kl
		}
		if kl <= 0 || vl <= 0 {
			return 0
		}
		total += int64(kvHeads(l)) * int64(kl+vl) * 2
	}
	return total
}

// ggufMetaCache keeps the parsed metadata of the active model file until the file changes (size or modification time).
type ggufMetaCache struct {
	mu    sync.Mutex
	path  string
	size  int64
	mtime time.Time
	meta  ggufMeta
	err   error
}

func (c *ggufMetaCache) get(path string) (ggufMeta, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return ggufMeta{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.path == path && c.size == fi.Size() && c.mtime.Equal(fi.ModTime()) {
		return c.meta, c.err
	}
	m, err := readGGUFMeta(path)
	c.path, c.size, c.mtime, c.meta, c.err = path, fi.Size(), fi.ModTime(), m, err
	return m, err
}
