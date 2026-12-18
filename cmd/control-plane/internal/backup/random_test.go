// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package backup

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	mrand "math/rand"
	"strings"
	"testing"
)

func encryptBytes(t *testing.T, plain []byte, key []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc, err := Encrypt(&buf, key)
	if err != nil {
		t.Fatal(err)
	}
	// Write with irregular pieces: the chunk boundary must not depend on the Write calls.
	for p := plain; len(p) > 0; {
		n := 1 + mrand.Intn(300000)
		if n > len(p) {
			n = len(p)
		}
		if _, err := enc.Write(p[:n]); err != nil {
			t.Fatal(err)
		}
		p = p[n:]
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// Random access gives the same bytes as streaming decryption: an empty file, one below/exactly at/one above the chunk boundary, and random ranges in a file of
// several chunks (including those that cross the chunk boundary), the end of the file and seeking with io.SectionReader.
func TestRandomReaderMatchesStreamAtRandomRanges(t *testing.T) {
	key := testKey()
	for _, size := range []int{0, 1, chunkSize - 1, chunkSize, chunkSize + 1, 3*chunkSize + 12345} {
		plain := randomBytes(t, size)
		file := encryptBytes(t, plain, key)
		dec, err := Decrypt(bytes.NewReader(file), key)
		if err != nil {
			t.Fatal(err)
		}
		if streamed, err := io.ReadAll(dec); err != nil || !bytes.Equal(streamed, plain) {
			t.Fatalf("%d: akış çözümü: %v", size, err)
		}
		r, err := OpenRandom(bytes.NewReader(file), int64(len(file)), key)
		if err != nil {
			t.Fatalf("%d: %v", size, err)
		}
		if r.Size() != int64(size) {
			t.Fatalf("düz metin boyutu %d, beklenen %d", r.Size(), size)
		}
		rng := mrand.New(mrand.NewSource(int64(size)))
		for i := 0; i < 200 && size > 0; i++ {
			off := rng.Int63n(int64(size))
			n := 1 + rng.Intn(2*chunkSize+100)
			p := make([]byte, n)
			got, err := r.ReadAt(p, off)
			want := plain[off:min(int(off)+n, size)]
			if got != len(want) || !bytes.Equal(p[:got], want) {
				t.Fatalf("%d: [%d,+%d) yanlış: %d bayt", size, off, n, got)
			}
			if (got < n) != errors.Is(err, io.EOF) || (err != nil && !errors.Is(err, io.EOF)) {
				t.Fatalf("%d: [%d,+%d) hata sözleşmesi: %d %v", size, off, n, got, err)
			}
		}
		// A range that exactly crosses the chunk boundary.
		if size > chunkSize+10 {
			p := make([]byte, 20)
			if n, err := r.ReadAt(p, chunkSize-10); err != nil || n != 20 || !bytes.Equal(p, plain[chunkSize-10:chunkSize+10]) {
				t.Fatalf("parça sınırı: %d %v", n, err)
			}
		}
		if n, err := r.ReadAt(make([]byte, 1), int64(size)); n != 0 || err != io.EOF {
			t.Fatalf("dosya sonu: %d %v", n, err)
		}
		sr := io.NewSectionReader(r, 0, r.Size())
		if size > 100 {
			if _, err := sr.Seek(int64(size-100), io.SeekStart); err != nil {
				t.Fatal(err)
			}
			tail, err := io.ReadAll(sr)
			if err != nil || !bytes.Equal(tail, plain[size-100:]) {
				t.Fatalf("arama + okuma: %v", err)
			}
		}
		if _, err := sr.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if all, err := io.ReadAll(sr); err != nil || !bytes.Equal(all, plain) {
			t.Fatalf("%d: baştan sona: %v", size, err)
		}
	}
}

// countingReaderAt counts how many bytes were read from the source.
type countingReaderAt struct {
	r io.ReaderAt
	n int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// Random access does not read the whole file: a range has only the chunks that cover it (and the last chunk at open) read.
func TestRandomReaderReadsOnlyTheChunksItNeeds(t *testing.T) {
	key := testKey()
	plain := randomBytes(t, 10*chunkSize+7)
	file := encryptBytes(t, plain, key)
	src := &countingReaderAt{r: bytes.NewReader(file)}
	r, err := OpenRandom(src, int64(len(file)), key)
	if err != nil {
		t.Fatal(err)
	}
	opened := src.n
	if opened > 2*int64(headerSize+4+16)+7 {
		t.Fatalf("açılış yalnız başlığı ve son parçayı okumalı: %d bayt", opened)
	}
	p := make([]byte, 100)
	if _, err := r.ReadAt(p, 5*chunkSize+10); err != nil || !bytes.Equal(p, plain[5*chunkSize+10:5*chunkSize+110]) {
		t.Fatal(err)
	}
	if read := src.n - opened; read > chunkSize+64 {
		t.Fatalf("100 baytlık aralık bir parçadan fazlasını okuttu: %d", read)
	}
	// The second read from the same chunk comes from the cache.
	before := src.n
	if _, err := r.ReadAt(p, 5*chunkSize+500); err != nil {
		t.Fatal(err)
	}
	if src.n != before {
		t.Fatalf("önbellekteki parça yeniden okundu: %d", src.n-before)
	}
}

func chunkOffset(i int) int { return headerSize + i*(4+chunkSize+16) }

// Tampering: a changed chunk is caught only in that chunk's range (other chunks can still be read); a truncated file, one with bytes appended, one with chunks
// swapped, one with the last chunk dropped, one with the length field changed, another key and a non-QSB1 file are rejected.
func TestRandomReaderDetectsTamperingTruncationAndWrongKey(t *testing.T) {
	key := testKey()
	plain := randomBytes(t, 3*chunkSize+500)
	file := encryptBytes(t, plain, key)
	open := func(b []byte) (*RandomReader, error) { return OpenRandom(bytes.NewReader(b), int64(len(b)), key) }

	// A single bit in a middle chunk.
	bad := append([]byte(nil), file...)
	bad[chunkOffset(1)+4+1000] ^= 0x01
	r, err := open(bad)
	if err != nil {
		t.Fatalf("son parça sağlam: açılmalı: %v", err)
	}
	p := make([]byte, 64)
	if _, err := r.ReadAt(p, 10); err != nil || !bytes.Equal(p, plain[10:74]) {
		t.Fatalf("sağlam parça okunmalı: %v", err)
	}
	if _, err := r.ReadAt(p, chunkSize+5); !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "kurcalanmış") {
		t.Fatalf("değişen parça yakalanmalı: %v", err)
	}
	if n, err := r.ReadAt(make([]byte, 2*chunkSize), 0); !errors.Is(err, ErrCorrupt) || n != chunkSize {
		t.Fatalf("bozuk parçaya kadar olan verilir, ötesi verilmez: %d %v", n, err)
	}
	if _, err := r.ReadAt(p, 2*chunkSize+5); err != nil || !bytes.Equal(p, plain[2*chunkSize+5:2*chunkSize+69]) {
		t.Fatalf("bozuk parçadan sonraki parça yine okunmalı (rastgele erişim): %v", err)
	}

	// A change in the last chunk is caught at open.
	bad = append([]byte(nil), file...)
	bad[len(bad)-3] ^= 0x80
	if _, err := open(bad); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("son parça: %v", err)
	}
	// Last chunk dropped (truncated at a chunk boundary): the remaining last chunk is not "final".
	if _, err := open(file[:chunkOffset(3)]); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("parça sınırında kesilme: %v", err)
	}
	// Truncated in the middle of a chunk, bytes appended.
	for name, b := range map[string][]byte{"orta": file[:chunkOffset(2)+5000], "ek": append(append([]byte(nil), file...), 0, 1, 2)} {
		if _, err := open(b); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Two full chunks swapped: the sequence number is in the AAD/nonce, neither can be verified.
	sw := append([]byte(nil), file...)
	rec := 4 + chunkSize + 16
	copy(sw[chunkOffset(0):], file[chunkOffset(1):chunkOffset(1)+rec])
	copy(sw[chunkOffset(1):], file[chunkOffset(0):chunkOffset(0)+rec])
	if r, err := open(sw); err != nil {
		t.Fatal(err)
	} else if _, err := r.ReadAt(p, 0); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("yer değiştirmiş parça: %v", err)
	}
	// Length field.
	bad = append([]byte(nil), file...)
	binary.BigEndian.PutUint32(bad[chunkOffset(1):], 100)
	if r, err := open(bad); err != nil {
		t.Fatal(err)
	} else if _, err := r.ReadAt(p, chunkSize); !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "geçersiz parça uzunluğu") {
		t.Fatalf("uzunluk alanı: %v", err)
	}
	if _, err := OpenRandom(bytes.NewReader(file), int64(len(file)), KeyFromSecret([]byte("baska"))); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("başka anahtar: %v", err)
	}
	if _, err := open([]byte(strings.Repeat("PAR1", 20))); !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "biçimi tanınmadı") {
		t.Fatalf("QSB1 olmayan dosya: %v", err)
	}
	if _, err := open(file[:10]); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("başlığı eksik dosya: %v", err)
	}
	// PickKeyAt chooses the right key by the ID in the header.
	other := KeyFromSecret([]byte("eski"))
	if k := PickKeyAt(bytes.NewReader(file), other, key); !bytes.Equal(k, key) {
		t.Fatal("PickKeyAt başlıktaki anahtarı seçmeli")
	}
}

// A read error of the source (SFTP connection dropped) is not counted as corruption: it can be retried.
func TestRandomReaderSourceErrorIsNotCorruption(t *testing.T) {
	key := testKey()
	file := encryptBytes(t, randomBytes(t, 2*chunkSize+1), key)
	src := &failingReaderAt{r: bytes.NewReader(file)}
	r, err := OpenRandom(src, int64(len(file)), key)
	if err != nil {
		t.Fatal(err)
	}
	src.fail = errors.New("bağlantı koptu")
	if _, err := r.ReadAt(make([]byte, 10), 0); err == nil || errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "bağlantı koptu") {
		t.Fatalf("okuma hatası olduğu gibi dönmeli: %v", err)
	}
	src.fail = nil
	if _, err := r.ReadAt(make([]byte, 10), 0); err != nil {
		t.Fatalf("bağlantı dönünce okunmalı: %v", err)
	}
}

type failingReaderAt struct {
	r    io.ReaderAt
	fail error
}

func (f *failingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if f.fail != nil {
		return 0, f.fail
	}
	return f.r.ReadAt(p, off)
}
