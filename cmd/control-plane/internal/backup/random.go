// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package backup

import (
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Random access: in a file written by Encrypt every chunk is opened independently. The chunk's nonce and AAD depend only on its position (and the last chunk
// flag); Encrypt writes every chunk except the last with exactly chunkSize plaintext. If the file size is known the location of each chunk is
// computed and the requested range is served by reading and verifying only the chunks that cover it (the whole file is not decrypted from the start):
//
//	chunk i: at position header(24) + i*(4 + chunkSize + 16), [length(4) | GCM]; the last chunk (the count follows from the size) carries "final" in the AAD.
//
// A truncated, appended, reordered or modified chunk is caught: the size does not fit the chunk layout, the length field is not the expected one
// or the GCM verification (sequence number and last chunk flag in the AAD) does not hold.

const (
	headerSize = 4 + 8 + 12
	// randomCacheChunks is the cache of opened chunks: the Parquet reader asks for small ranges from the same chunk one after another (footer, column starts).
	randomCacheChunks = 4
)

// ErrCorrupt: the file itself is corrupt or tampered with (reading again does not change the result).
var ErrCorrupt = errors.New("yedek bozulmuş ya da kurcalanmış")

// RandomReader is random access to the plaintext of a file written with Encrypt (io.ReaderAt; wrapped with io.NewSectionReader for seeking).
// Every chunk read passes authentication; no unauthenticated byte is ever served. Safe for concurrent use.
type RandomReader struct {
	src      io.ReaderAt
	aead     cipher.AEAD
	base     [12]byte
	chunks   int64 // number of chunks including the last
	lastLen  int64 // plaintext length of the last chunk
	size     int64 // plaintext size
	mu       sync.Mutex
	ct       []byte
	cache    []randomChunk
	useClock uint64
}

type randomChunk struct {
	idx  int64
	data []byte
	used uint64
}

// PickKeyAt chooses the key from the candidates by the key ID in the header of the random access file (the counterpart of PickKey; the first candidate if there is no match).
func PickKeyAt(r io.ReaderAt, keys ...[]byte) []byte {
	if len(keys) == 0 {
		return nil
	}
	hdr := make([]byte, 12)
	if _, err := r.ReadAt(hdr, 0); err == nil && string(hdr[:4]) == magic {
		for _, k := range keys {
			if string(hdr[4:12]) == KeyID(k) {
				return k
			}
		}
	}
	return keys[0]
}

func recordSize(aead cipher.AEAD) int64 { return int64(4 + chunkSize + aead.Overhead()) }

// OpenRandom opens the encrypted file of size bytes for random access: it reads the header, derives the chunk layout from the size and verifies the last chunk right away
// (to catch truncation). ErrWrongKey if encrypted with another key; an error wrapping ErrCorrupt if corrupt/truncated; a read
// (network) error is returned as it is.
func OpenRandom(src io.ReaderAt, size int64, key []byte) (*RandomReader, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	hdr := make([]byte, headerSize)
	if size < headerSize {
		return nil, fmt.Errorf("%w (yedek kesilmiş: başlık eksik)", ErrCorrupt)
	}
	if err := readFullAt(src, hdr, 0); err != nil {
		return nil, fmt.Errorf("yedek başlığı okunamadı: %w", err)
	}
	if string(hdr[:4]) != magic {
		return nil, fmt.Errorf("%w: yedek biçimi tanınmadı (QSB1 değil)", ErrCorrupt)
	}
	if string(hdr[4:12]) != KeyID(key) {
		return nil, ErrWrongKey
	}
	rec, over := recordSize(aead), int64(aead.Overhead())
	body := size - headerSize
	full, last := body/rec, body%rec // the last chunk is never completely full (Encrypt writes a full chunk immediately)
	if last < 4+over {
		return nil, fmt.Errorf("%w (yedek kesilmiş ya da sonuna bayt eklenmiş: geçersiz parça uzunluğu)", ErrCorrupt)
	}
	r := &RandomReader{src: src, aead: aead, chunks: full + 1, lastLen: last - 4 - over, ct: make([]byte, rec-4)}
	copy(r.base[:], hdr[12:])
	r.size = full*chunkSize + r.lastLen
	if _, err := r.chunk(r.chunks - 1); err != nil {
		return nil, err
	}
	return r, nil
}

// Size is the size of the plaintext.
func (r *RandomReader) Size() int64 { return r.size }

// chunk gives chunk i (from the cache or by reading and verifying from the source). The returned slice is valid only under the lock.
func (r *RandomReader) chunk(i int64) ([]byte, error) {
	r.useClock++
	for k := range r.cache {
		if r.cache[k].idx == i {
			r.cache[k].used = r.useClock
			return r.cache[k].data, nil
		}
	}
	final := i == r.chunks-1
	ctLen := int64(len(r.ct))
	if final {
		ctLen = r.lastLen + int64(r.aead.Overhead())
	}
	off := headerSize + i*recordSize(r.aead)
	var l [4]byte
	if err := readFullAt(r.src, l[:], off); err != nil {
		return nil, fmt.Errorf("yedek parçası %d okunamadı: %w", i, err)
	}
	if int64(binary.BigEndian.Uint32(l[:])) != ctLen {
		return nil, fmt.Errorf("%w (parça %d: geçersiz parça uzunluğu)", ErrCorrupt, i)
	}
	ct := r.ct[:ctLen]
	if err := readFullAt(r.src, ct, off+4); err != nil {
		return nil, fmt.Errorf("yedek parçası %d okunamadı: %w", i, err)
	}
	// Place: if empty a new one, if full the buffer of the least used one is reused.
	var slot int
	if len(r.cache) < randomCacheChunks {
		r.cache = append(r.cache, randomChunk{data: make([]byte, 0, chunkSize)})
		slot = len(r.cache) - 1
	} else {
		slot = 0
		for k := range r.cache {
			if r.cache[k].used < r.cache[slot].used {
				slot = k
			}
		}
	}
	pt, err := r.aead.Open(r.cache[slot].data[:0], chunkNonce(r.base, uint64(i)), ct, chunkAAD(uint64(i), final))
	if err != nil {
		r.cache[slot].idx, r.cache[slot].used = -1, 0
		return nil, fmt.Errorf("%w (parça %d: kimlik doğrulama başarısız)", ErrCorrupt, i)
	}
	r.cache[slot] = randomChunk{idx: i, data: pt, used: r.useClock}
	return pt, nil
}

// readFullAt fills p completely from off. io.ReaderAt may also return io.EOF on a full read (end of file); this is not counted as an error. Since the size is given to OpenRandom
// the source turning out shorter than expected is a read error of the source (the backup location); the file layout is checked against the size beforehand.
func readFullAt(src io.ReaderAt, p []byte, off int64) error {
	n, err := src.ReadAt(p, off)
	if n == len(p) {
		return nil
	}
	if err == nil || errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// ReadAt gives the range [off, off+len(p)) of the plaintext under the io.ReaderAt contract; io.EOF is returned at the end of the file.
func (r *RandomReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negatif konum")
	}
	if off >= r.size {
		return 0, io.EOF
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for n < len(p) && off < r.size {
		i := off / chunkSize
		data, err := r.chunk(i)
		if err != nil {
			return n, err
		}
		c := copy(p[n:], data[off-i*chunkSize:])
		n += c
		off += int64(c)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
