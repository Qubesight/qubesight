// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package reportdelivery

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

var pdfStrRe = regexp.MustCompile(`(?s)\(((?:\\.|[^\\)])*)\) ?Tj`)

// pdfLines extracts every text operation (UTF-16BE string) in the fpdf output as a line; it decompresses compressed streams.
func pdfLines(t *testing.T, pdf []byte) []string {
	t.Helper()
	var out []string
	data := pdf
	for {
		i := bytes.Index(data, []byte("stream\n"))
		if i < 0 {
			break
		}
		data = data[i+7:]
		j := bytes.Index(data, []byte("endstream"))
		if j < 0 {
			break
		}
		body := data[:j]
		data = data[j+9:]
		if zr, err := zlib.NewReader(bytes.NewReader(body)); err == nil {
			if b, err := io.ReadAll(zr); err == nil {
				body = b
			}
		}
		for _, m := range pdfStrRe.FindAllSubmatch(body, -1) {
			raw := unescapePDF(m[1])
			u := make([]uint16, 0, len(raw)/2)
			for k := 0; k+1 < len(raw); k += 2 {
				u = append(u, uint16(raw[k])<<8|uint16(raw[k+1]))
			}
			out = append(out, string(utf16.Decode(u)))
		}
	}
	return out
}

func unescapePDF(b []byte) []byte {
	var o []byte
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && i+1 < len(b) {
			i++
			switch b[i] {
			case 'n':
				o = append(o, '\n')
			case 'r':
				o = append(o, '\r')
			case 't':
				o = append(o, '\t')
			case '0', '1', '2', '3', '4', '5', '6', '7':
				v, n := 0, 0
				for n < 3 && i < len(b) && b[i] >= '0' && b[i] <= '7' {
					v = v*8 + int(b[i]-'0')
					i++
					n++
				}
				i--
				o = append(o, byte(v))
			default:
				o = append(o, b[i])
			}
			continue
		}
		o = append(o, b[i])
	}
	return o
}

func pageCount(raw []byte) int { return len(regexp.MustCompile(`/Type /Page\b[^s]`).FindAll(raw, -1)) }

const longSQL = "SELECT c.kart_no, c.ad_soyad, m.şehir FROM müşteri_kartları c JOIN müşteriler m ON m.id = c.müşteri_id WHERE c.ad_soyad LIKE 'ŞÜKRÜ%' AND m.şehir IN ('İstanbul','Ankara','Çanakkale','Iğdır') ORDER BY c.kart_no DESC LIMIT 100"

// Long SQL is wrapped into lines inside the cell: no word is lost, it is not cut with "..."; the line count grows after wrapping.
func TestRenderPDFWrapsLongTextInsteadOfClipping(t *testing.T) {
	cols := []string{"Zaman", "DB Kullanıcı", "İstemci IP", "Full SQL", "Oturum"}
	var rows [][]string
	for i := 0; i < 90; i++ {
		rows = append(rows, []string{fmt.Sprintf("2026-11-%02d 09:%02d:00", i%28+1, i%60), "ŞÜKRÜ_ĞÖÇ_ı", "192.0.2.128", longSQL, fmt.Sprintf("S%09d", 3305674226+i)})
	}
	out, err := RenderPDF(PDFMeta{Title: "Hassas Veri Erişimi", Lines: [][2]string{{"Kayıt", "90"}}, Footer: "QubeSight · Rapor"}, cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	lines := pdfLines(t, out)
	txt := strings.Join(lines, " ")
	if strings.Contains(txt, "…") {
		t.Fatal("a cell that fits in the line budget must not be shortened with an ellipsis")
	}
	for _, w := range strings.Fields(longSQL) {
		if !strings.Contains(txt, w) {
			t.Fatalf("word %q of the SQL text is missing from the PDF", w)
		}
	}
	// 90 rows x ~5 lines of wrapped SQL: does not fit on a single page, the header repeats on every page
	pages := pageCount(out)
	if pages < 2 {
		t.Fatalf("expected a multi-page PDF, got %d page(s)", pages)
	}
	hdr := 0
	for _, l := range lines {
		if l == "İstemci IP" {
			hdr++
		}
	}
	if hdr != pages {
		t.Fatalf("header must repeat on every page: %d header cells for %d pages", hdr, pages)
	}
	// line count: every row has its session ID written
	for i := 0; i < 90; i++ {
		if !strings.Contains(txt, fmt.Sprintf("S%09d", 3305674226+i)) {
			t.Fatalf("row %d is missing from the PDF", i)
		}
	}
	for _, want := range []string{"ŞÜKRÜ_ĞÖÇ_ı", "İstanbul", "Çanakkale", "Iğdır", "müşteri_kartları", "Hassas Veri Erişimi"} {
		if !strings.Contains(txt, want) {
			t.Errorf("Turkish text %q did not render", want)
		}
	}
	if !strings.Contains(txt, fmt.Sprintf("1 / %d", pages)) {
		t.Errorf("page footer numbering missing")
	}
}

// A very long cell is truncated at MaxCellLines and counted with CutNote; if there is no truncation the note is not added.
func TestRenderPDFCutNote(t *testing.T) {
	long := strings.Repeat("SELECT a FROM b WHERE c = 1 AND d = 2 ", 120)
	out, err := RenderPDF(PDFMeta{Title: "T", CutNote: "Kısaltılan hücre: %s (en çok %d satır).", Footer: "f"}, []string{"id", "sql"}, [][]string{{"1", long}, {"2", "kısa"}, {"3", long}})
	if err != nil {
		t.Fatal(err)
	}
	txt := strings.Join(pdfLines(t, out), "\n")
	if !strings.Contains(txt, fmt.Sprintf("Kısaltılan hücre: 2 (en çok %d satır).", MaxCellLines)) {
		t.Fatalf("cut note missing or wrong:\n%s", txt[:min(len(txt), 600)])
	}
	out, _ = RenderPDF(PDFMeta{Title: "T", CutNote: "Kısaltılan hücre: %s (en çok %d satır).", Footer: "f"}, []string{"id", "sql"}, [][]string{{"1", "kısa"}})
	if strings.Contains(strings.Join(pdfLines(t, out), "\n"), "Kısaltılan") {
		t.Fatal("no note expected when nothing was cut")
	}
}

// Every line of wrapCell fits the given width (if a word does not fit it is split by character) and the whole text is preserved (if there is no truncation).
func TestWrapCellFitsWidthAndKeepsText(t *testing.T) {
	pdf := fpdf.New("L", "mm", "A4", "")
	pdf.AddUTF8FontFromBytes(fontFamily, "", goregular.TTF)
	pdf.SetFont(fontFamily, "", 7)
	for _, tc := range []struct {
		s string
		w float64
	}{
		{"u_QSMIX1795804912@10.77.0.7", 14}, {longSQL, 30}, {"192.0.2.128", 12}, {strings.Repeat("W", 80), 10}, {"çok kısa", 40}, {"ŞÜKRÜ ĞÖÇ ıİ", 9},
	} {
		lines, cut := wrapCell(pdf, tc.s, tc.w, 100)
		if cut {
			t.Fatalf("%q: not expected to be cut at 100 lines", tc.s)
		}
		for _, l := range lines {
			if pdf.GetStringWidth(l) > tc.w+0.001 {
				t.Errorf("%q: line %q is %.1f mm wide, limit %.1f", tc.s, l, pdf.GetStringWidth(l), tc.w)
			}
		}
		if strings.Join(strings.Fields(strings.Join(lines, " ")), "") != strings.Join(strings.Fields(tc.s), "") {
			t.Errorf("%q: text changed by wrapping: %q", tc.s, lines)
		}
	}
}

// Short-value columns (timestamp, IP, ID) and header words fit without being split across lines; the long SQL column takes the remaining room.
func TestRenderPDFShortColumnsStayOnOneLine(t *testing.T) {
	cols := []string{"SQL Timestamp", "DB User Name", "OS User", "Client IP", "Source Program", "Succeeded", "Event Count", "Full Sql", "Session ID"}
	var rows [][]string
	for i := 0; i < 60; i++ {
		rows = append(rows, []string{fmt.Sprintf("2026-11-25 19:%02d:05", i), "qs_report", "", "203.0.113.81", "", "TRUE", "1", longSQL, fmt.Sprintf("33056%05d", i)})
	}
	out, err := RenderPDF(PDFMeta{Title: "x", Footer: "f"}, cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, l := range pdfLines(t, out) {
		have[l] = true
	}
	for _, want := range []string{"2026-11-25 19:05:05", "203.0.113.81", "Succeeded", "3305600007"} {
		if !have[want] {
			t.Errorf("%q was split across lines or clipped", want)
		}
	}
}

// The column width does not look only at the first 200 rows: a longer IP and session ID that come later also stay on a single line (lab: 192.0.2.128 and a 13-digit ID were being split).
func TestRenderPDFShortColumnsWidthSeesLateRows(t *testing.T) {
	cols := []string{"SQL Timestamp", "DB User Name", "OS User", "Client IP", "Source Program", "Database Name", "SQL Verb", "Object Name", "Succeeded", "Event Count", "Full Sql", "Session ID"}
	var rows [][]string
	for i := 0; i < 300; i++ {
		ip, sid := "10.7.0.7", fmt.Sprintf("%d", 1000+i)
		if i >= 250 {
			ip, sid = "192.0.2.128", fmt.Sprintf("67821600000%05d", i)
		}
		rows = append(rows, []string{fmt.Sprintf("2026-11-25 19:%02d:05", i%60), "qs_report", "", ip, "PSQL", "TRBENCH", "GRANT", "", "TRUE", "1", longSQL, sid})
	}
	out, err := RenderPDF(PDFMeta{Title: "x", Footer: "f"}, cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, l := range pdfLines(t, out) {
		have[l] = true
	}
	for _, want := range []string{"192.0.2.128", "6782160000000250"} {
		if !have[want] {
			t.Errorf("%q was split across lines", want)
		}
	}
}

// Lab report (SQL Activity, 12 columns, long SQL, wide name columns): the timestamp, IP and session ID still stay on a single line.
func TestRenderPDFTwelveColumnsKeepShortColumnsUnbroken(t *testing.T) {
	cols := []string{"SQL Timestamp", "DB User Name", "OS User", "Client IP", "Source Program", "Database Name", "SQL Verb", "Object Name", "Succeeded", "Event Count", "Full Sql", "Session ID"}
	var rows [][]string
	for i := 0; i < 400; i++ {
		ip := "local machine"
		if i%3 == 0 {
			ip = "192.0.2.186"
		}
		rows = append(rows, []string{fmt.Sprintf("2026-11-30 03:33:%02d", i%60), `NT SERVICE\SQLTELEMETRY`, "", ip, "SQL Server Management Studio", "qs_audit_test", "SELECT", "sys.plan_persisted_query_in_memory", "TRUE", "1", longSQL, fmt.Sprintf("%d", 52+i)})
	}
	out, err := RenderPDF(PDFMeta{Title: "x", Footer: "f"}, cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, l := range pdfLines(t, out) {
		have[l] = true
	}
	for _, want := range []string{"2026-11-30 03:33:05", "192.0.2.186", "Succeeded", "SQL Timestamp"} {
		if !have[want] {
			t.Errorf("%q was split across lines", want)
		}
	}
}

// columnWidths: short-value columns (timestamp, IP, ID) take their widest value + padding; the squeeze is absorbed only by the long-text columns.
func TestColumnWidthsKeepShortColumnsWhenSqueezed(t *testing.T) {
	cols := []string{"SQL Timestamp", "DB User Name", "OS User", "Client IP", "Source Program", "Database Name", "SQL Verb", "Object Name", "Succeeded", "Event Count", "Full Sql", "Session ID"}
	var rows [][]string
	for i := 0; i < 300; i++ {
		user, prog, obj := "sa", "psql", "t1" // short in most rows, long in some: the average stays below the minimum limit, the widest value exceeds 26 mm
		if i%50 == 0 {
			user, prog, obj = `NT SERVICE\SQLTELEMETRY`, "SQL Server Management Studio", "sys.plan_persisted_query_in_memory"
		}
		rows = append(rows, []string{"2026-11-30 03:33:28", user, "", "192.0.2.186", prog, "qs_audit_test", "SELECT", obj, "TRUE", "1", longSQL + longSQL, "52"})
	}
	pdf := fpdf.New("L", "mm", "A4", "")
	pdf.AddUTF8FontFromBytes(fontFamily, "", goregular.TTF)
	pdf.AddUTF8FontFromBytes(fontFamily, "B", gobold.TTF)
	pdf.SetFont(fontFamily, "", 7)
	w := columnWidths(pdf, cols, rows)
	sum := 0.0
	for _, x := range w {
		sum += x
	}
	if sum > usableW+0.01 {
		t.Errorf("widths sum %.1f > usable %.1f", sum, usableW)
	}
	for _, i := range []int{0, 3, 6, 8, 9, 11} {
		need := 0.0
		for _, r := range rows[:1] {
			need = pdf.GetStringWidth(r[i]) + 2*cellPad
		}
		if w[i] < need {
			t.Errorf("%s: width %.1f < needed %.1f (squeezed)", cols[i], w[i], need)
		}
	}
}

// The session ID can be 20 digits (uint64) and exceeds 26 mm: it still stays on a single line; a narrow column header of 3 words is not cut with '...' (lab DCL / User Activity Summary).
func TestRenderPDFTwentyDigitSessionIDAndLongHeader(t *testing.T) {
	cols := []string{"SQL Timestamp", "DB User Name", "OS User", "Client IP", "Source Program", "Database Name", "SQL Verb", "Object Name", "Succeeded", "Event Count", "Full Sql", "Session ID", "Alerts (Policy Violations)"}
	var rows [][]string
	for i := 0; i < 120; i++ {
		rows = append(rows, []string{"2026-11-27 21:41:53", "u_qsmix", "", "10.77.0.7", "mixdb", "mixdb", "GRANT", "APP.ORDERS", "TRUE", "1", longSQL, fmt.Sprintf("1657424160943724%04d", i), "7"})
	}
	out, err := RenderPDF(PDFMeta{Title: "x", Footer: "f"}, cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, l := range pdfLines(t, out) {
		have[l] = true
		if strings.Contains(l, "…") {
			t.Errorf("unexpected ellipsis in %q", l)
		}
	}
	for _, want := range []string{"16574241609437240007", "Violations)"} {
		if !have[want] {
			t.Errorf("%q was split across lines or clipped", want)
		}
	}
}
