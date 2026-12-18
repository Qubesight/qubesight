// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest"
)

// ClickHouse backup when the backup location is SFTP: ClickHouse's BACKUP command writes only to S3 (or its own disk). The product itself carries it to SFTP:
// each table is read from the HTTP interface in Native format and written in a single stream (gzip + encrypted with the backup password's key) as clickhouse/<time>.qsc.
// The activity table is not taken: its rows go to SFTP as daily copies (backup_offsite.go).
//
// Stream format (after gzip): "QSCH1\n" | for each table a JSON header line + [length(4) | data]... + length 0 | a JSON end line.

const (
	destCHDir    = "clickhouse/"
	chStreamHead = "QSCH1\n"
)

type chStreamTable struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
	DDL     string   `json:"ddl"`
	Rows    uint64   `json:"rows"`
}

type chStreamEnd struct {
	End    bool `json:"end"`
	Tables int  `json:"tables"`
}

// sftpCHTables are the ClickHouse tables that will enter the SFTP backup (the activity table is in no scope).
func (s *BackupService) sftpCHTables(ctx context.Context, t CHTarget) ([]string, error) {
	exclude := []string{coldActivityTbl}
	_, tables, err := s.chBackupTables(ctx, t, exclude)
	if err != nil {
		return nil, err
	}
	if t.Scope != "database" {
		return tables, nil
	}
	all, err := s.chDataTables(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range all {
		if !slices.Contains(exclude, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// runClickHouseSFTP backs up the ClickHouse tables encrypted to SFTP, reads the file back and verifies it, and deletes old backups.
func (s *BackupService) runClickHouseSFTP(ctx context.Context, cfg BackupConfig, trigger, by string) (BackupRun, error) {
	id, err := s.startRun(ctx, "clickhouse", trigger, by)
	if err != nil {
		return BackupRun{}, err
	}
	var res runResult
	runErr := func() error {
		key, desc, keyOK, err := s.writeKey(ctx)
		if err != nil {
			return fmt.Errorf("yedek anahtarı: %w", err)
		}
		if !keyOK {
			return errors.New("yedek anahtarı yok")
		}
		tables, err := s.sftpCHTables(ctx, cfg.ClickHouse)
		if err != nil {
			return err
		}
		if len(tables) == 0 {
			return errors.New("yedeklenecek ClickHouse tablosu yok")
		}
		if _, err := s.chHTTP(ctx); err != nil {
			return err
		}
		dest, err := s.backupDestination(ctx, cfg)
		if err != nil {
			return err
		}
		defer dest.Close()
		if err := s.ensureDescriptor(ctx, dest, key, desc); err != nil {
			return err
		}
		name := fmt.Sprintf("%squbesight-ch-%s.qsc", destCHDir, s.now().UTC().Format("20060102-150405"))
		started := time.Now()
		var written []chStreamTable
		pr, pw := io.Pipe()
		go func() {
			pw.CloseWithError(s.writeCHStream(ctx, pw, tables, &written))
		}()
		size, sum, err := offsitePut(ctx, dest, key, name, pr)
		pr.CloseWithError(errors.New("yazma bitti"))
		if err != nil {
			return err
		}
		var rows int64
		names := make([]string, len(written))
		for i, t := range written {
			rows += int64(t.Rows)
			names[i] = t.Table
		}
		res = runResult{file: name, size: size, sum: sum, tables: len(written), rows: rows,
			destinations: []map[string]any{{"type": BackupMethodSFTP, "ok": true, "where": dest.Describe(), "key": name, "bytes": size}},
			detail: map[string]any{"scope": cfg.ClickHouse.Scope, "tables": names, "key_id": backup.KeyID(key), "excluded_tables": []string{coldActivityTbl},
				"activity_in_sftp_log_copies": true, "kind": "full", "duration_s": round2(time.Since(started).Seconds())}}
		if cfg.VerifyAfterBackup {
			ok, summary := s.verifyCHStream(ctx, dest, name, [][]byte{key}, written)
			s.setVerification(ctx, id, ok, summary)
			res.detail["verified"] = ok
			if !ok {
				return fmt.Errorf("ClickHouse yedek doğrulaması başarısız: %v", summary["problem"])
			}
		}
		s.retentionCHSFTP(ctx, cfg, dest, name)
		return nil
	}()
	run := s.closeRun(ctx, id, res, runErr)
	s.emitBackupEvent(run, runErr)
	return run, runErr
}

func (s *BackupService) writeCHStream(ctx context.Context, w io.Writer, tables []string, written *[]chStreamTable) error {
	gz := gzip.NewWriter(w)
	bw := bufio.NewWriterSize(gz, 1<<20)
	if _, err := bw.WriteString(chStreamHead); err != nil {
		return err
	}
	hc, err := s.chHTTP(ctx)
	if err != nil {
		return err
	}
	conn := s.a.GM.Repo.Conn
	for _, t := range tables {
		hdr := chStreamTable{Table: t}
		rows, err := conn.Query(ctx, `SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ? AND default_kind NOT IN ('MATERIALIZED', 'ALIAS') ORDER BY position`, t)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			hdr.Columns = append(hdr.Columns, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("%s sütunları okunamadı: %w", t, err)
		}
		if len(hdr.Columns) == 0 {
			continue
		}
		// The definition and the row count are part of the backup: if they cannot be read the backup fails (a backup table with an empty definition cannot be returned from).
		if err := conn.QueryRow(ctx, `SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = ?`, t).Scan(&hdr.DDL); err != nil {
			return fmt.Errorf("%s tanımı okunamadı: %w", t, err)
		}
		if strings.TrimSpace(hdr.DDL) == "" {
			return fmt.Errorf("%s tanımı boş", t)
		}
		if err := conn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s", chIdent(t))).Scan(&hdr.Rows); err != nil {
			return fmt.Errorf("%s satır sayısı okunamadı: %w", t, err)
		}
		quoted := make([]string, len(hdr.Columns))
		for i, c := range hdr.Columns {
			quoted[i] = chIdent(c)
		}
		body, err := hc.Query(ctx, "SELECT "+strings.Join(quoted, ", ")+" FROM "+chIdent(t)+" FORMAT Native", nil, map[string]string{"wait_end_of_query": "1", "max_threads": "1"})
		if err != nil {
			return fmt.Errorf("%s okunamadı: %w", t, err)
		}
		line, _ := json.Marshal(hdr)
		if _, err := bw.Write(append(line, '\n')); err != nil {
			body.Close()
			return err
		}
		err = writeChunks(bw, body)
		body.Close()
		if err != nil {
			return fmt.Errorf("%s yazılamadı: %w", t, err)
		}
		*written = append(*written, hdr)
	}
	end, _ := json.Marshal(chStreamEnd{End: true, Tables: len(*written)})
	if _, err := bw.Write(append(end, '\n')); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	return gz.Close()
}

// writeChunks splits r into chunks and writes it, closing with length 0. Only io.EOF is a clean finish: a truncated HTTP body
// (io.ErrUnexpectedEOF or a connection error) counts as a table written incomplete and the backup fails (so that a half table does not appear "complete").
func writeChunks(w io.Writer, r io.Reader) error {
	buf := make([]byte, 1<<20)
	var l [4]byte
	for {
		n := 0
		var err error
		for n < len(buf) && err == nil {
			var m int
			m, err = r.Read(buf[n:])
			n += m
		}
		if n > 0 {
			binary.BigEndian.PutUint32(l[:], uint32(n))
			if _, werr := w.Write(l[:]); werr != nil {
				return werr
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			binary.BigEndian.PutUint32(l[:], 0)
			_, werr := w.Write(l[:])
			return werr
		}
		if err != nil {
			return err
		}
	}
}

// chChunkReader reads a table's chunked data (ends at length 0).
type chChunkReader struct {
	r    *bufio.Reader
	left uint32
	done bool
}

func (c *chChunkReader) Read(p []byte) (int, error) {
	for c.left == 0 {
		if c.done {
			return 0, io.EOF
		}
		var l [4]byte
		if _, err := io.ReadFull(c.r, l[:]); err != nil {
			return 0, errors.New("ClickHouse yedeği kesilmiş")
		}
		c.left = binary.BigEndian.Uint32(l[:])
		if c.left == 0 {
			c.done = true
			return 0, io.EOF
		}
	}
	if uint32(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= uint32(n)
	if err == io.EOF && c.left > 0 {
		return n, errors.New("ClickHouse yedeği kesilmiş")
	}
	if err == io.EOF {
		err = nil
	}
	return n, err
}

// readCHStream opens the stream and calls fn for each table (if fn does not read the data to the end the rest is skipped).
func readCHStream(r io.Reader, keys [][]byte, fn func(chStreamTable, io.Reader) error) (int, error) {
	br, k := backup.PickKey(r, keys...)
	plain, err := backup.Decrypt(br, k)
	if err != nil {
		return 0, err
	}
	gz, err := gzip.NewReader(plain)
	if err != nil {
		return 0, fmt.Errorf("ClickHouse yedeği açılamadı: %w", err)
	}
	in := bufio.NewReaderSize(gz, 1<<20)
	head := make([]byte, len(chStreamHead))
	if _, err := io.ReadFull(in, head); err != nil || string(head) != chStreamHead {
		return 0, errors.New("ClickHouse yedeği tanınmadı (QSCH1 değil)")
	}
	n := 0
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return n, errors.New("ClickHouse yedeği kesilmiş (bitiş kaydı yok)")
		}
		var end chStreamEnd
		if json.Unmarshal(line, &end) == nil && end.End {
			if end.Tables != n {
				return n, fmt.Errorf("ClickHouse yedeği eksik: %d/%d tablo", n, end.Tables)
			}
			return n, nil
		}
		var t chStreamTable
		if err := json.Unmarshal(line, &t); err != nil || t.Table == "" {
			return n, errors.New("ClickHouse yedeği bozuk (tablo başlığı okunamadı)")
		}
		cr := &chChunkReader{r: in}
		if err := fn(t, cr); err != nil {
			return n, err
		}
		if _, err := io.Copy(io.Discard, cr); err != nil {
			return n, err
		}
		n++
	}
}

// verifyCHStream reads the written file back from the backup location: it is decrypted, all the tables and the end record are in place.
func (s *BackupService) verifyCHStream(ctx context.Context, dest backupdest.Destination, name string, keys [][]byte, want []chStreamTable) (bool, map[string]any) {
	started := time.Now()
	rc, err := dest.Get(ctx, name)
	if err != nil {
		return false, map[string]any{"ok": false, "problem": err.Error()}
	}
	defer rc.Close()
	var bytes int64
	var noDDL []string
	n, err := readCHStream(rc, keys, func(t chStreamTable, r io.Reader) error {
		if strings.TrimSpace(t.DDL) == "" {
			noDDL = append(noDDL, t.Table)
		}
		c, err := io.Copy(io.Discard, r)
		bytes += c
		return err
	})
	sum := map[string]any{"ok": err == nil && n == len(want) && len(noDDL) == 0, "tables": n, "bytes": bytes, "duration_ms": time.Since(started).Milliseconds(),
		"method": "yedek yerinden geri okundu: şifre çözüldü, bütün tablolar, tablo tanımları ve bitiş kaydı yerinde"}
	if err != nil {
		sum["problem"] = err.Error()
	} else if n != len(want) {
		sum["problem"] = fmt.Sprintf("%d/%d tablo", n, len(want))
	} else if len(noDDL) > 0 {
		sum["problem"] = "tablo tanımı boş: " + strings.Join(noDDL, ", ")
	}
	return sum["ok"] == true, sum
}

// retentionCHSFTP deletes old SFTP ClickHouse backups according to the retention policy (the one just taken always stays).
func (s *BackupService) retentionCHSFTP(ctx context.Context, cfg BackupConfig, dest backupdest.Destination, keep string) {
	objs, err := dest.List(ctx, destCHDir)
	if err != nil {
		return
	}
	sort.Slice(objs, func(i, j int) bool { return objs[i].Key > objs[j].Key })
	cutoff := s.now().Add(-time.Duration(cfg.RetentionDays) * 24 * time.Hour)
	for i, o := range objs {
		if o.Key == keep || !strings.HasSuffix(o.Key, ".qsc") {
			continue
		}
		if i >= cfg.RetentionCount || (!o.Modified.IsZero() && o.Modified.Before(cutoff)) {
			if err := dest.Delete(ctx, o.Key); err != nil {
				log.Printf("[backup] could not delete the old ClickHouse backup on SFTP (%s): %v", o.Key, err)
			}
		}
	}
}

// latestCHStream is the newest ClickHouse backup in the backup location ("" if none).
func latestCHStream(ctx context.Context, dest backupdest.Destination) (string, error) {
	objs, err := dest.List(ctx, destCHDir)
	if err != nil {
		return "", err
	}
	best := ""
	for _, o := range objs {
		if strings.HasSuffix(o.Key, ".qsc") && o.Key > best {
			best = o.Key
		}
	}
	return best, nil
}

// restoreCHStream restores the tables in the ClickHouse backup on SFTP: if a table exists it is emptied and filled, if not it is created with the definition in the backup
// (non-replicated). Tables in done are skipped (returned in the previous attempt).
func (s *BackupService) restoreCHStream(ctx context.Context, dest backupdest.Destination, name string, keys [][]byte, done map[string]bool, progress func(table string, rows uint64)) ([]string, error) {
	hc, err := s.chHTTP(ctx)
	if err != nil {
		return nil, err
	}
	rc, err := dest.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	conn := s.a.GM.Repo.Conn
	var problems []string
	_, err = readCHStream(rc, keys, func(t chStreamTable, data io.Reader) error {
		if done[t.Table] {
			return nil
		}
		// If the existence query fails it is not counted as "no table": if it were, an existing table would be rewritten without being emptied and the rows would double.
		var exists uint64
		if err := conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?`, t.Table).Scan(&exists); err != nil {
			return fmt.Errorf("%s: tablo varlığı okunamadı: %w", t.Table, err)
		}
		if exists == 0 {
			ddl, err := restorableTableDDL(t)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", t.Table, err))
				return nil
			}
			if err := conn.Exec(ctx, ddl); err != nil {
				problems = append(problems, fmt.Sprintf("%s: tablo kurulamadı: %v", t.Table, err))
				return nil
			}
		} else if err := conn.Exec(ctx, "TRUNCATE TABLE "+chIdent(t.Table)); err != nil {
			return fmt.Errorf("%s boşaltılamadı: %w", t.Table, err)
		}
		quoted := make([]string, len(t.Columns))
		for i, c := range t.Columns {
			quoted[i] = chIdent(c)
		}
		if err := hc.Exec(ctx, "INSERT INTO "+chIdent(t.Table)+" ("+strings.Join(quoted, ", ")+") FORMAT Native", data, map[string]string{"max_insert_threads": "1"}); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", t.Table, err))
			return nil
		}
		done[t.Table] = true
		if progress != nil {
			progress(t.Table, t.Rows)
		}
		return nil
	})
	if err != nil {
		return problems, err
	}
	return problems, nil
}
