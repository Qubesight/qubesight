// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package backup produces, verifies and restores the logical backup of QubeSight's PostgreSQL metadata (accounts, policies, self-audit chain, ledger, alarm rules...).
// It does not require pg_dump: the tables are read as NDJSON from a consistent snapshot
// (REPEATABLE READ), written into a tar+gzip and encrypted chunk by chunk with AES-256-GCM.
// Restore produces typed rows with json_populate_recordset; this makes it robust against target schema/database version differences.
//
// File format (.qsb): "QSB1" | key ID (8 bytes) | base nonce (12 bytes) | [length(4) | GCM(chunk)]... the last chunk
// carries the "final" flag in the AAD; a truncated file cannot be decrypted.
package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	magic     = "QSB1"
	chunkSize = 1 << 20
	// FormatVersion is the manifest format version.
	FormatVersion = 1
)

// ExcludedTables: temporary tables that are not backed up (session token digests are meaningless on restore and unnecessarily sensitive).
// report_delivery_files: the time-limited download files of report delivery (live at most a few days, large binary content; on restore the links have already
// expired).
var ExcludedTables = map[string]bool{"auth_sessions": true, "auth_revoked_tokens": true, "report_delivery_files": true}

// priorityTables: tables written first in the archive (the public keys needed for verification must be read first).
var priorityTables = []string{"assurance_keys"}

// KeyFromSecret derives a 32-byte backup encryption key from a secret.
func KeyFromSecret(secret []byte) []byte {
	h := sha256.New()
	h.Write([]byte("qubesight-backup-v1"))
	h.Write(secret)
	return h.Sum(nil)
}

// PickKey chooses the matching key from the candidates by looking at the key ID (KeyID) in the archive header; the returned reader must be used to continue reading
// (the header is not consumed). If there is no match the first candidate is returned (reading fails with ErrWrongKey). Backups taken before a key rotation
// can thus be opened with the old key; new backups are always written with the current key.
func PickKey(r io.Reader, keys ...[]byte) (io.Reader, []byte) {
	br := bufio.NewReaderSize(r, 1<<16)
	if len(keys) == 0 {
		return br, nil
	}
	hdr, err := br.Peek(12)
	if err == nil && string(hdr[:4]) == magic {
		for _, k := range keys {
			if string(hdr[4:12]) == KeyID(k) {
				return br, k
			}
		}
	}
	return br, keys[0]
}

// KeyID is the short fingerprint of the key (in the file header; to catch a key mismatch early).
func KeyID(key []byte) string {
	sum := sha256.Sum256(append([]byte("qsb-keyid:"), key...))
	return hex.EncodeToString(sum[:4])
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("yedek anahtarı 32 bayt olmalı")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func chunkNonce(base [12]byte, ctr uint64) []byte {
	n := make([]byte, 12)
	copy(n, base[:])
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], ctr)
	for i := 0; i < 8; i++ {
		n[4+i] ^= c[i]
	}
	return n
}

func chunkAAD(ctr uint64, final bool) []byte {
	aad := make([]byte, 0, 13)
	aad = append(aad, []byte(magic)...)
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], ctr)
	aad = append(aad, c[:]...)
	if final {
		return append(aad, 1)
	}
	return append(aad, 0)
}

type encWriter struct {
	w     io.Writer
	aead  cipher.AEAD
	base  [12]byte
	ctr   uint64
	buf   []byte
	total int64
}

func newEncWriter(w io.Writer, key []byte) (*encWriter, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	e := &encWriter{w: w, aead: aead}
	if _, err := rand.Read(e.base[:]); err != nil {
		return nil, err
	}
	hdr := append([]byte(magic), []byte(KeyID(key))...) // 4 + 8 hex karakter
	hdr = append(hdr, e.base[:]...)
	n, err := w.Write(hdr)
	e.total += int64(n)
	return e, err
}

func (e *encWriter) flush(final bool) error {
	ct := e.aead.Seal(nil, chunkNonce(e.base, e.ctr), e.buf, chunkAAD(e.ctr, final))
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
	if _, err := e.w.Write(l[:]); err != nil {
		return err
	}
	if _, err := e.w.Write(ct); err != nil {
		return err
	}
	e.total += int64(4 + len(ct))
	e.ctr++
	e.buf = e.buf[:0]
	return nil
}

func (e *encWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		room := chunkSize - len(e.buf)
		n := len(p)
		if n > room {
			n = room
		}
		e.buf = append(e.buf, p[:n]...)
		p = p[n:]
		written += n
		if len(e.buf) == chunkSize {
			if err := e.flush(false); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

// Close writes the last (final) chunk.
func (e *encWriter) Close() error { return e.flush(true) }

// Encrypt encrypts what is written to w in the same format as the settings backup (.qsb: QSB1 header + key ID + chunked AES-256-GCM). Close writes the last chunk;
// an unclosed (truncated) stream cannot be decrypted. Other files that go in place of a backup (log copies, ClickHouse tables) use this.
func Encrypt(w io.Writer, key []byte) (io.WriteCloser, error) { return newEncWriter(w, key) }

// Decrypt decrypts a stream written with Encrypt; if the key does not match the ID in the header ErrWrongKey is returned.
func Decrypt(r io.Reader, key []byte) (io.Reader, error) { return newDecReader(r, key) }

type decReader struct {
	r     *bufio.Reader
	aead  cipher.AEAD
	base  [12]byte
	ctr   uint64
	cur   []byte
	final bool
}

// ErrWrongKey: the file was encrypted with another key.
var ErrWrongKey = errors.New("yedek başka bir anahtarla şifrelenmiş")

func newDecReader(r io.Reader, key []byte) (*decReader, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(r, 1<<16)
	hdr := make([]byte, 4+8+12)
	if _, err := io.ReadFull(br, hdr); err != nil {
		return nil, fmt.Errorf("yedek başlığı okunamadı: %w", err)
	}
	if string(hdr[:4]) != magic {
		return nil, errors.New("yedek biçimi tanınmadı (QSB1 değil)")
	}
	if string(hdr[4:12]) != KeyID(key) {
		return nil, ErrWrongKey
	}
	d := &decReader{r: br, aead: aead}
	copy(d.base[:], hdr[12:])
	return d, nil
}

func (d *decReader) Read(p []byte) (int, error) {
	for len(d.cur) == 0 {
		if d.final {
			return 0, io.EOF
		}
		var l [4]byte
		if _, err := io.ReadFull(d.r, l[:]); err != nil {
			return 0, errors.New("yedek kesilmiş (son parça yok)")
		}
		n := binary.BigEndian.Uint32(l[:])
		if n < uint32(d.aead.Overhead()) || n > chunkSize+uint32(d.aead.Overhead()) {
			return 0, errors.New("yedek bozuk (geçersiz parça uzunluğu)")
		}
		ct := make([]byte, n)
		if _, err := io.ReadFull(d.r, ct); err != nil {
			return 0, errors.New("yedek kesilmiş (parça eksik)")
		}
		// First try with the assumption that it is not a final chunk; if not, as final.
		pt, err := d.aead.Open(nil, chunkNonce(d.base, d.ctr), ct, chunkAAD(d.ctr, false))
		if err != nil {
			pt, err = d.aead.Open(nil, chunkNonce(d.base, d.ctr), ct, chunkAAD(d.ctr, true))
			if err != nil {
				return 0, errors.New("yedek bozulmuş ya da kurcalanmış (kimlik doğrulama başarısız)")
			}
			d.final = true
		}
		d.ctr++
		d.cur = pt
	}
	n := copy(p, d.cur)
	d.cur = d.cur[n:]
	return n, nil
}

// TableInfo is a table's manifest record.
type TableInfo struct {
	Name   string `json:"name"`
	Rows   int64  `json:"rows"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// ChainHead is the head of a hash chain at the moment of the backup.
type ChainHead struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

// Manifest defines the contents and the integrity information of the backup.
type Manifest struct {
	Format     string               `json:"format"`
	Version    int                  `json:"version"`
	CreatedAt  time.Time            `json:"created_at"`
	Database   string               `json:"database"`
	PGVersion  string               `json:"pg_version"`
	Migrations []int                `json:"migrations"`
	Tables     []TableInfo          `json:"tables"`
	Rows       int64                `json:"rows"`
	Heads      map[string]ChainHead `json:"chain_heads"`
	Software   string               `json:"software"`
	// SoftwareVersion: the product version that took the backup (e.g. 2.0.4). On disaster recovery a backup with a newer schema
	// requires "the installation package of at least this version" (recovery.CheckSchema); it is empty in old backups.
	SoftwareVersion string `json:"software_version,omitempty"`
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// ListTables returns the tables to back up in the public schema in foreign key order (parent tables first);
// the priority tables (public keys) come first.
func ListTables(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE' ORDER BY table_name`)
	if err != nil {
		return nil, err
	}
	var all []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		if !ExcludedTables[n] && identRE.MatchString(n) {
			all = append(all, n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, n := range all {
		have[n] = true
	}
	// Dependencies: child -> parent.
	deps := map[string]map[string]bool{}
	frows, err := q.QueryContext(ctx, `SELECT c.conrelid::regclass::text, c.confrelid::regclass::text FROM pg_constraint c WHERE c.contype = 'f' AND c.connamespace = 'public'::regnamespace`)
	if err == nil {
		for frows.Next() {
			var child, parent string
			if frows.Scan(&child, &parent) == nil && child != parent && have[child] && have[parent] {
				if deps[child] == nil {
					deps[child] = map[string]bool{}
				}
				deps[child][parent] = true
			}
		}
		frows.Close()
	}
	// Kahn: among the ready ones, priority tables first, then alphabetical.
	prio := map[string]int{}
	for i, p := range priorityTables {
		prio[p] = i + 1
	}
	var out []string
	done := map[string]bool{}
	for len(out) < len(all) {
		var ready []string
		for _, n := range all {
			if done[n] {
				continue
			}
			ok := true
			for p := range deps[n] {
				if !done[p] {
					ok = false
				}
			}
			if ok {
				ready = append(ready, n)
			}
		}
		if len(ready) == 0 { // cycle: add the remaining ones alphabetically
			for _, n := range all {
				if !done[n] {
					ready = append(ready, n)
				}
			}
		}
		sort.SliceStable(ready, func(i, j int) bool {
			pi, pj := prio[ready[i]], prio[ready[j]]
			if (pi > 0) != (pj > 0) {
				return pi > 0
			}
			if pi != pj {
				return pi < pj
			}
			return ready[i] < ready[j]
		})
		n := ready[0]
		out = append(out, n)
		done[n] = true
	}
	return out, nil
}

// ExportOptions are the export settings.
type ExportOptions struct {
	Software string
	// Version: the product version that took the backup (manifest: software_version).
	Version string
	// Heads is an optional hook that computes the chain heads at the backup moment (called within the same transaction).
	Heads func(ctx context.Context, tx *sql.Tx) map[string]ChainHead
}

// Export writes a consistent snapshot of the database to w as an encrypted archive.
func Export(ctx context.Context, db *sql.DB, w io.Writer, key []byte, opts ExportOptions) (*Manifest, int64, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	tables, err := ListTables(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	man := &Manifest{Format: "qubesight-pg-backup", Version: FormatVersion, CreatedAt: time.Now().UTC(), Software: opts.Software, SoftwareVersion: opts.Version,
		Heads: map[string]ChainHead{}}
	_ = tx.QueryRowContext(ctx, `SELECT current_database(), version()`).Scan(&man.Database, &man.PGVersion)
	if rows, err := tx.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`); err == nil {
		for rows.Next() {
			var v int
			if rows.Scan(&v) == nil {
				man.Migrations = append(man.Migrations, v)
			}
		}
		rows.Close()
	}
	if opts.Heads != nil {
		man.Heads = opts.Heads(ctx, tx)
	}

	enc, err := newEncWriter(w, key)
	if err != nil {
		return nil, 0, err
	}
	gz := gzip.NewWriter(enc)
	tw := tar.NewWriter(gz)
	for _, name := range tables {
		ti, err := exportTable(ctx, tx, tw, name)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", name, err)
		}
		man.Tables = append(man.Tables, *ti)
		man.Rows += ti.Rows
	}
	mb, _ := json.MarshalIndent(man, "", "  ")
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(mb)), ModTime: man.CreatedAt}); err != nil {
		return nil, 0, err
	}
	if _, err := tw.Write(mb); err != nil {
		return nil, 0, err
	}
	if err := tw.Close(); err != nil {
		return nil, 0, err
	}
	if err := gz.Close(); err != nil {
		return nil, 0, err
	}
	if err := enc.Close(); err != nil {
		return nil, 0, err
	}
	return man, enc.total, nil
}

// primaryKeyOrder produces an ORDER BY expression from the table's primary key columns (it returns empty if there is no key).
// Heap order does not preserve insertion order: the free space map reuses the pages freed by rolled back transactions and
// cleaned up rows; for this reason row 55 may be read before 16-54. Chain verification (audit_events)
// expects the rows to arrive by sequence number and backups taken from the same data must be identical to each other.
func primaryKeyOrder(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.attname FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
		WHERE i.indrelid = ('public.' || quote_ident($1))::regclass AND i.indisprimary
		ORDER BY array_position(i.indkey::int2[], a.attnum)`, name)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return "", err
		}
		cols = append(cols, "t."+quoteIdent(c))
	}
	return strings.Join(cols, ", "), rows.Err()
}

// exportTable writes a table into the tar as NDJSON. Because the tar header requires the size beforehand, the rows are first put into a temporary
// file (large tables are not kept in memory).
func exportTable(ctx context.Context, tx *sql.Tx, tw *tar.Writer, name string) (*TableInfo, error) {
	order, err := primaryKeyOrder(ctx, tx, name)
	if err != nil {
		return nil, err
	}
	query := `SELECT row_to_json(t)::text FROM public.` + quoteIdent(name) + ` t`
	if order != "" {
		query += ` ORDER BY ` + order
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tmp, err := os.CreateTemp("", "qsb-table-*")
	if err != nil {
		return nil, err
	}
	defer func() { tmp.Close(); os.Remove(tmp.Name()) }()
	h := sha256.New()
	bw := bufio.NewWriterSize(io.MultiWriter(tmp, h), 1<<20)
	var n, size int64
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		if _, err := bw.WriteString(line); err != nil {
			return nil, err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return nil, err
		}
		size += int64(len(line)) + 1
		n++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if err := tw.WriteHeader(&tar.Header{Name: "tables/" + name + ".ndjson", Mode: 0o600, Size: size, ModTime: time.Now().UTC()}); err != nil {
		return nil, err
	}
	if _, err := io.Copy(tw, tmp); err != nil {
		return nil, err
	}
	return &TableInfo{Name: name, Rows: n, SHA256: hex.EncodeToString(h.Sum(nil)), Bytes: size}, nil
}

// RowHandler receives table rows during verification/restore (for streaming jobs such as chain verification).
type RowHandler interface {
	// Row receives a row (raw JSON). If it returns an error the operation stops.
	Row(table string, row json.RawMessage) error
	// EndTable is called when all rows of a table have been processed.
	EndTable(table string) error
}

// Report is the result of verification/restore.
type Report struct {
	Manifest       *Manifest     `json:"manifest"`
	TablesChecked  int           `json:"tables_checked"`
	RowsChecked    int64         `json:"rows_checked"`
	ChecksumOK     bool          `json:"checksum_ok"`
	CountsOK       bool          `json:"counts_ok"`
	Problems       []string      `json:"problems"`
	Duration       time.Duration `json:"duration_ns"`
	RestoredSchema string        `json:"restored_schema,omitempty"`
	RowsPerSecond  float64       `json:"rows_per_second,omitempty"`
	RestoredTables int           `json:"restored_tables,omitempty"`
	RestoredRows   int64         `json:"restored_rows,omitempty"`
	// Skipped: SkipUnknownTables ile atlanan (hedefte olmayan) tablolar.
	Skipped []string `json:"skipped,omitempty"`
}

// OK: is the report free of errors?
func (r *Report) OK() bool { return r.ChecksumOK && r.CountsOK && len(r.Problems) == 0 }

// walk decrypts the archive and calls fn for every table file; the manifest is returned last.
func walk(r io.Reader, key []byte, fn func(table string, data io.Reader) (rows int64, sum string, err error)) (*Manifest, map[string]TableInfo, error) {
	dec, err := newDecReader(r, key)
	if err != nil {
		return nil, nil, err
	}
	gz, err := gzip.NewReader(dec)
	if err != nil {
		return nil, nil, fmt.Errorf("sıkıştırma çözülemedi: %w", err)
	}
	tr := tar.NewReader(gz)
	seen := map[string]TableInfo{}
	var man *Manifest
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("arşiv okunamadı: %w", err)
		}
		switch {
		case hdr.Name == "manifest.json":
			var m Manifest
			if err := json.NewDecoder(tr).Decode(&m); err != nil {
				return nil, nil, fmt.Errorf("manifest çözülemedi: %w", err)
			}
			man = &m
		case strings.HasPrefix(hdr.Name, "tables/") && strings.HasSuffix(hdr.Name, ".ndjson"):
			name := strings.TrimSuffix(strings.TrimPrefix(hdr.Name, "tables/"), ".ndjson")
			if !identRE.MatchString(name) {
				return nil, nil, fmt.Errorf("geçersiz tablo adı: %q", name)
			}
			h := sha256.New()
			cr := &countReader{r: io.TeeReader(tr, h)}
			rows, _, err := fn(name, cr)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			seen[name] = TableInfo{Name: name, Rows: rows, SHA256: hex.EncodeToString(h.Sum(nil)), Bytes: cr.n}
		}
	}
	// Make sure the body is read to the end (the last GCM chunk is verified).
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return nil, nil, err
	}
	if man == nil {
		return nil, nil, errors.New("manifest bulunamadı (yedek eksik)")
	}
	return man, seen, nil
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func eachRow(data io.Reader, fn func(line []byte) error) (int64, error) {
	sc := bufio.NewReaderSize(data, 1<<20)
	var n int64
	for {
		line, err := sc.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimRight(line, "\n")
			if len(line) > 0 {
				if ferr := fn(line); ferr != nil {
					return n, ferr
				}
				n++
			}
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// Verify reads and decrypts the backup fully: encryption/truncation check, table SHA-256 and row counts, every row being valid JSON.
// If handler is given the rows are also streamed to it (e.g. chain verification).
func Verify(r io.Reader, key []byte, handler RowHandler) (*Report, error) {
	started := time.Now()
	rep := &Report{ChecksumOK: true, CountsOK: true}
	var handlerErr error
	man, seen, err := walk(r, key, func(table string, data io.Reader) (int64, string, error) {
		n, err := eachRow(data, func(line []byte) error {
			if !json.Valid(line) {
				return errors.New("geçersiz JSON satırı")
			}
			if handler != nil && handlerErr == nil {
				if err := handler.Row(table, json.RawMessage(line)); err != nil {
					handlerErr = fmt.Errorf("%s: %w", table, err)
				}
			}
			return nil
		})
		if err == nil && handler != nil && handlerErr == nil {
			if err := handler.EndTable(table); err != nil {
				handlerErr = fmt.Errorf("%s: %w", table, err)
			}
		}
		return n, "", err
	})
	if err != nil {
		return nil, err
	}
	rep.Manifest = man
	compare(rep, man, seen)
	if handlerErr != nil {
		rep.Problems = append(rep.Problems, handlerErr.Error())
	}
	rep.Duration = time.Since(started)
	return rep, nil
}

func compare(rep *Report, man *Manifest, seen map[string]TableInfo) {
	names := make([]string, 0, len(man.Tables))
	want := map[string]TableInfo{}
	for _, t := range man.Tables {
		want[t.Name] = t
		names = append(names, t.Name)
	}
	sort.Strings(names)
	for _, n := range names {
		got, ok := seen[n]
		w := want[n]
		if !ok {
			rep.CountsOK = false
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: arşivde yok", n))
			continue
		}
		rep.TablesChecked++
		rep.RowsChecked += got.Rows
		if got.SHA256 != w.SHA256 {
			rep.ChecksumOK = false
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: SHA-256 uyuşmuyor", n))
		}
		if got.Rows != w.Rows {
			rep.CountsOK = false
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: satır sayısı %d, manifestte %d", n, got.Rows, w.Rows))
		}
	}
	for n := range seen {
		if _, ok := want[n]; !ok {
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: manifestte olmayan tablo", n))
		}
	}
}

// RestoreOptions are the restore settings.
type RestoreOptions struct {
	// Schema is the target schema. If it is other than "public" the tables are created with (LIKE public.<table>) and at the end of the operation the schema is dropped if
	// DropAfter is true (restore rehearsal). If "public" the tables must already exist (an empty database + migrations).
	Schema    string
	DropAfter bool
	// ReuseSchema: the target schema ALREADY exists (created at installation with the administrator account, owned by the runtime account: qs_drill). The schema is
	// not created/dropped - the least privileged runtime account has no CREATE privilege on the database. Tables left in the schema at the start (an old rehearsal
	// that was interrupted) are dropped; with DropAfter only the tables created by this restore are dropped.
	ReuseSchema bool
	// SkipUnknownTables: on a restore to public, a table that does NOT exist in the target (not in the product schema: added by hand, an old test leftover) does not
	// stop the restore; its rows are read and skipped and recorded in the report (Skipped). The DR restore uses this.
	SkipUnknownTables bool
	BatchSize         int
	Handler           RowHandler
}

// restoreColumns gives the column list and the select expressions of the restore INSERT. json_populate_recordset converts JSON null to SQL NULL in every
// column; in a NOT NULL json/jsonb column this means a row carrying the value 'null'::jsonb cannot be restored because of a constraint error. Since SQL NULL cannot
// exist in those columns, NULL can arise only from a JSON null and is turned back into the original.
func restoreColumns(ctx context.Context, db DB, table string) (names, exprs []string, err error) {
	rows, err := db.QueryContext(ctx, `SELECT column_name, udt_name, is_nullable, is_generated, coalesce(column_default, '') FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1 ORDER BY ordinal_position`, table)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, udt, nullable, generated, def string
		if err := rows.Scan(&name, &udt, &nullable, &generated, &def); err != nil {
			return nil, nil, err
		}
		if generated == "ALWAYS" {
			continue // generated columns cannot be written
		}
		q := quoteIdent(name)
		names = append(names, q)
		switch {
		case (udt == "jsonb" || udt == "json") && nullable == "NO":
			// JSON null cannot be distinguished from "no column"; JSON null is turned back into the original (TestRestoreKeepsJSONNullInNotNullJSONBColumns).
			exprs = append(exprs, "COALESCE(r."+q+", 'null'::"+udt+") AS "+q)
		case nullable == "NO" && def != "":
			// If the backup is from an older version this (later added) column is not in the row: the table's own default is used (the expression
			// comes from the database catalog). Rows that have a value in the backup keep their value.
			exprs = append(exprs, "COALESCE(r."+q+", "+def+") AS "+q)
		default:
			exprs = append(exprs, "r."+q)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(names) == 0 {
		return nil, nil, fmt.Errorf("%w: %s", errNoTable, table)
	}
	return names, exprs, nil
}

// DB is the connection used by the restore: *sql.DB or *sql.Tx (disaster recovery does all the writing in a single transaction).
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// errNoTable: hedefte tablo yok.
var errNoTable = errors.New("tablo bulunamadı")

// dropTablesIn drops all tables in the schema (only for the rehearsal schema; the schema itself stays).
func dropTablesIn(ctx context.Context, db DB, schema string) error {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = $1)`, schema).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("şema yok")
	}
	rows, err := db.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = $1`, schema)
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		names = append(names, n)
	}
	rows.Close()
	for _, n := range names {
		if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS `+quoteIdent(schema)+"."+quoteIdent(n)+` CASCADE`); err != nil {
			return err
		}
	}
	return nil
}

// Restore writes the backup to the target and then verifies the row counts.
func Restore(ctx context.Context, db DB, r io.Reader, key []byte, opts RestoreOptions) (*Report, error) {
	started := time.Now()
	if opts.Schema == "" {
		opts.Schema = "public"
	}
	if !identRE.MatchString(opts.Schema) {
		return nil, errors.New("geçersiz şema adı")
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = 1000
	}
	scratch := opts.Schema != "public"
	var created []string // ReuseSchema: the tables created by this restore (dropped at the end)
	if scratch && opts.ReuseSchema {
		if err := dropTablesIn(ctx, db, opts.Schema); err != nil {
			return nil, fmt.Errorf("prova şeması hazırlanamadı (%s): %w", opts.Schema, err)
		}
		if opts.DropAfter {
			defer func() {
				for _, t := range created {
					_, _ = db.ExecContext(context.Background(), `DROP TABLE IF EXISTS `+quoteIdent(opts.Schema)+"."+quoteIdent(t))
				}
			}()
		}
	} else if scratch {
		if _, err := db.ExecContext(ctx, `CREATE SCHEMA `+quoteIdent(opts.Schema)); err != nil {
			return nil, fmt.Errorf("geçici şema oluşturulamadı (yetki?): %w", err)
		}
		if opts.DropAfter {
			defer func() {
				_, _ = db.ExecContext(context.Background(), `DROP SCHEMA `+quoteIdent(opts.Schema)+` CASCADE`)
			}()
		}
	}
	rep := &Report{ChecksumOK: true, CountsOK: true, RestoredSchema: opts.Schema}
	var handlerErr error
	man, seen, err := walk(r, key, func(table string, data io.Reader) (int64, string, error) {
		target := quoteIdent(opts.Schema) + "." + quoteIdent(table)
		if scratch {
			if _, err := db.ExecContext(ctx, `CREATE TABLE `+target+` (LIKE public.`+quoteIdent(table)+` INCLUDING DEFAULTS)`); err != nil {
				return 0, "", fmt.Errorf("tablo oluşturulamadı: %w", err)
			}
			created = append(created, table)
		}
		names, exprs, err := restoreColumns(ctx, db, table)
		if err != nil && !scratch && opts.SkipUnknownTables && errors.Is(err, errNoTable) {
			n, derr := eachRow(data, func([]byte) error { return nil })
			if derr != nil {
				return n, "", derr
			}
			rep.Skipped = append(rep.Skipped, table)
			return n, "", nil
		}
		if err != nil {
			return 0, "", fmt.Errorf("sütunlar okunamadı: %w", err)
		}
		insert := `INSERT INTO ` + target + ` (` + strings.Join(names, ", ") + `) SELECT ` + strings.Join(exprs, ", ") +
			` FROM json_populate_recordset(NULL::public.` + quoteIdent(table) + `, $1::json) AS r`
		if !scratch {
			insert += ` ON CONFLICT DO NOTHING` // skipped if seeded rows (e.g. schema_migrations) conflict
		}
		var batch []json.RawMessage
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			b, _ := json.Marshal(batch)
			batch = batch[:0]
			_, err := db.ExecContext(ctx, insert, string(b))
			return err
		}
		n, err := eachRow(data, func(line []byte) error {
			if opts.Handler != nil && handlerErr == nil {
				if err := opts.Handler.Row(table, json.RawMessage(append([]byte(nil), line...))); err != nil {
					handlerErr = fmt.Errorf("%s: %w", table, err)
				}
			}
			batch = append(batch, append(json.RawMessage(nil), line...))
			if len(batch) >= opts.BatchSize {
				return flush()
			}
			return nil
		})
		if err != nil {
			return n, "", err
		}
		if err := flush(); err != nil {
			return n, "", err
		}
		if opts.Handler != nil && handlerErr == nil {
			if err := opts.Handler.EndTable(table); err != nil {
				handlerErr = fmt.Errorf("%s: %w", table, err)
			}
		}
		rep.RestoredTables++
		rep.RestoredRows += n
		return n, "", nil
	})
	if err != nil {
		return nil, err
	}
	rep.Manifest = man
	compare(rep, man, seen)
	if handlerErr != nil {
		rep.Problems = append(rep.Problems, handlerErr.Error())
	}
	// The actual row counts in the target must match the manifest (except the skipped unknown tables).
	skipped := map[string]bool{}
	for _, t := range rep.Skipped {
		skipped[t] = true
	}
	for _, t := range man.Tables {
		if skipped[t.Name] {
			continue
		}
		var got int64
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+quoteIdent(opts.Schema)+"."+quoteIdent(t.Name)).Scan(&got); err != nil {
			// Diagnostics for "relation ... does not exist": how many of this restore's tables are still in the schema (a concurrent rehearsal dropping them shows as 0).
			var present int
			if derr := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = $1`, opts.Schema).Scan(&present); derr == nil {
				err = fmt.Errorf("%w (şemada şu an %d tablo var, bu geri yükleme %d tablo oluşturdu; 0 ise aynı şemayı başka bir geri yükleme/prova siliyor olabilir)", err, present, len(created))
			}
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: hedef sayılamadı: %v", t.Name, err))
			rep.CountsOK = false
			continue
		}
		if opts.Schema == "public" {
			if got < t.Rows { // on a restore to public there may be data beforehand; it must be at least as much as the manifest
				rep.CountsOK = false
				rep.Problems = append(rep.Problems, fmt.Sprintf("%s: hedefte %d satır, beklenen en az %d", t.Name, got, t.Rows))
			}
		} else if got != t.Rows {
			rep.CountsOK = false
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: hedefte %d satır, beklenen %d", t.Name, got, t.Rows))
		}
	}
	rep.Duration = time.Since(started)
	if rep.Duration > 0 {
		rep.RowsPerSecond = float64(rep.RestoredRows) / rep.Duration.Seconds()
	}
	return rep, nil
}
