// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package reportdelivery

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

// PDFMeta is the PDF's header block. Lines are short pieces of information in "Label: value" form (period, filters, row count...).
type PDFMeta struct {
	Title    string
	Subtitle string
	Lines    [][2]string
	Note     string // highlighted information above the table (e.g. "Showing the first 2,000 rows; all of them in the CSV")
	Footer   string // at the bottom of every page (e.g. "QubeSight - Report delivery")
	Empty    string // the text written in place of the table when there are no rows
	// CutNote is the note added above the table if a very long cell did not fit in MaxCellLines lines and was truncated ("%s" = number of truncated cells, "%d" = maximum lines).
	// If empty, truncation is not reported.
	CutNote string
}

// A cell wraps to at most this many lines; anything longer is truncated with "..." and noted with CutNote (the full text is in the CSV).
const MaxCellLines = 8

const (
	lineH   = 3.3 // table text line height (mm, 7 pt)
	cellPad = 0.8 // cell padding (mm)
)

// The fonts are the Go fonts (BSD licensed, include Turkish characters); it does not depend on the system or on any other file.
const fontFamily = "gofont"

// Sayfa: A4 yatay, 10 mm kenar.
const (
	pageW, pageH = 297.0, 210.0
	margin       = 10.0
	usableW      = pageW - 2*margin
)

// cleanCell reduces the cell text to a single line: line breaks and tabs become spaces, control characters are dropped, invalid UTF-8 is fixed.
func cleanCell(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	var b strings.Builder
	space := false
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r == ' ' {
			if !space {
				b.WriteByte(' ')
			}
			space = true
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		space = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// wrapCell wraps the text into lines by width: if a word does not fit it is split by character (IP, digest, long object name); at most max lines, the rest is truncated with "..."
// The second value is whether it was truncated.
func wrapCell(pdf *fpdf.Fpdf, s string, w float64, max int) ([]string, bool) {
	if s == "" {
		return []string{""}, false
	}
	var lines []string
	cur := ""
	flush := func() {
		lines = append(lines, cur)
		cur = ""
	}
	for _, word := range strings.Split(s, " ") {
		for pdf.GetStringWidth(word) > w { // a word that does not fit alone: split by character
			if cur != "" {
				flush()
			}
			r := []rune(word)
			k := 1
			for k < len(r) && pdf.GetStringWidth(string(r[:k+1])) <= w {
				k++
			}
			lines = append(lines, string(r[:k]))
			word = string(r[k:])
		}
		if word == "" {
			continue
		}
		try := word
		if cur != "" {
			try = cur + " " + word
		}
		if pdf.GetStringWidth(try) <= w {
			cur = try
		} else {
			flush()
			cur = word
		}
	}
	if cur != "" {
		flush()
	}
	if len(lines) <= max {
		return lines, false
	}
	last := lines[max-1]
	for last != "" && pdf.GetStringWidth(last+"…") > w {
		r := []rune(last)
		last = string(r[:len(r)-1])
	}
	lines = append(lines[:max-1], last+"…")
	return lines, true
}

// columnWidths distributes the column widths. Columns with short values (time, IP, ID, number: widest value narrower than 26 mm) take enough room for their values and headers to fit
// without truncation; the remaining width is shared by the long-text columns (SQL, name) in proportion to their average length.
// maxTokenW is the widest value (mm) at which a column with single-piece (no spaces) values is fitted in full.
const maxTokenW = 34.0

func columnWidths(pdf *fpdf.Fpdf, cols []string, rows [][]string) []float64 {
	n := len(cols)
	sample := rows
	if len(sample) > 200 {
		sample = sample[:200]
	}
	pad := 2*cellPad + 0.6
	minW := make([]float64, n) // at least this much (the header's longest word fits)
	want := make([]float64, n) // wanted (average content)
	fixed := make([]bool, n)   // short-value column: fits in full
	for i, c := range cols {
		pdf.SetFont(fontFamily, "B", 7)
		hw := 0.0
		for _, w := range strings.Fields(c) {
			if x := pdf.GetStringWidth(w); x > hw {
				hw = x
			}
		}
		pdf.SetFont(fontFamily, "", 7)
		total, widest, cnt := 0.0, 0.0, 0
		oneToken := true           // no value has a space: a single-piece value such as an ID/IP/time; splitting it hurts readability
		for k, row := range rows { // the widest value from ALL rows (a longer IP/ID may appear in later rows); the average only from the sample
			if i < len(row) {
				cw := pdf.GetStringWidth(row[i])
				widest = max(widest, cw)
				if strings.ContainsAny(row[i], " \t") {
					oneToken = false
				}
				if k < len(sample) {
					total += cw
					cnt++
				}
			}
		}
		avg := 0.0
		if cnt > 0 {
			avg = total / float64(cnt)
		}
		minW[i] = max(hw+pad, 12)
		if widest <= 26 || (oneToken && widest <= maxTokenW) { // a 20-digit session ID (uint64) exceeds 26 mm but must stay on one line
			fixed[i] = true
			want[i] = max(minW[i], widest+pad)
		} else {
			want[i] = min(max(avg+pad, minW[i]), usableW/2)
			minW[i] = max(minW[i], 20)
		}
	}
	w := make([]float64, n)
	fixedSum, flexWant, flexMin := 0.0, 0.0, 0.0
	for i := range w {
		if fixed[i] {
			fixedSum += want[i]
		} else {
			flexWant += want[i]
			flexMin += minW[i]
		}
	}
	switch {
	case flexWant == 0: // all short: the remaining room is distributed proportionally
		for i := range w {
			w[i] = want[i] * usableW / fixedSum
		}
	case fixedSum+flexMin <= usableW:
		room := usableW - fixedSum
		flexSum := 0.0
		for i := range w {
			if fixed[i] {
				w[i] = want[i]
			} else {
				w[i] = max(minW[i], room*want[i]/flexWant)
				flexSum += w[i]
			}
		}
		// if applying the minimum limit pushed the total over, only the flexible (long-text) columns shrink, by as much as they are above their minimums; short columns stay fixed
		if excess := flexSum - room; excess > 0 {
			spare := 0.0
			for i := range w {
				if !fixed[i] {
					spare += w[i] - minW[i]
				}
			}
			if spare > 0 {
				for i := range w {
					if !fixed[i] {
						w[i] -= excess * (w[i] - minW[i]) / spare
					}
				}
			}
		}
	default: // many columns: all are squeezed proportionally
		sum := 0.0
		for _, x := range want {
			sum += x
		}
		for i := range w {
			w[i] = want[i] * usableW / sum
		}
	}
	return w
}

// RenderPDF pours the report rows into a landscape A4 table. Long texts are wrapped into lines inside the cell (not cut; anything beyond MaxCellLines is truncated with "..."
// and reported with CutNote). The header row repeats on every page, the page number is written at the bottom.
func RenderPDF(meta PDFMeta, cols []string, rows [][]string) ([]byte, error) {
	pdf := fpdf.New("L", "mm", "A4", "")
	pdf.SetMargins(margin, margin, margin)
	pdf.SetAutoPageBreak(false, margin)
	pdf.AddUTF8FontFromBytes(fontFamily, "", goregular.TTF)
	pdf.AddUTF8FontFromBytes(fontFamily, "B", gobold.TTF)
	pdf.SetTitle(meta.Title, true)
	pdf.SetCreator("QubeSight", true)
	pdf.AliasNbPages("{nb}")
	pdf.SetFooterFunc(func() {
		pdf.SetY(pageH - 8)
		pdf.SetFont(fontFamily, "", 7)
		pdf.SetTextColor(120, 120, 120)
		fw := usableW / 2
		ft := meta.Footer
		for pdf.GetStringWidth(ft) > fw && ft != "" {
			r := []rune(ft)
			ft = string(r[:len(r)-1])
		}
		pdf.CellFormat(fw, 4, ft, "", 0, "L", false, 0, "")
		pdf.CellFormat(fw, 4, fmt.Sprintf("%d / {nb}", pdf.PageNo()), "", 0, "R", false, 0, "")
	})

	clean := make([][]string, len(rows))
	for i, row := range rows {
		c := make([]string, len(cols))
		for j := range cols {
			if j < len(row) {
				c[j] = cleanCell(row[j])
			}
		}
		clean[i] = c
	}
	headers := make([]string, len(cols))
	for i, c := range cols {
		headers[i] = cleanCell(c)
	}

	// Column widths and wrapped cells are computed beforehand: the number of truncated cells is known before the table.
	var widths []float64
	var wrapped [][][]string
	var rowLines []int
	var hdrWrapped [][]string
	hdrLines := 1
	cut := 0
	if len(cols) > 0 && len(clean) > 0 {
		pdf.SetFont(fontFamily, "", 7)
		widths = columnWidths(pdf, headers, clean)
		wrapped = make([][][]string, len(clean))
		rowLines = make([]int, len(clean))
		for r, row := range clean {
			wrapped[r] = make([][]string, len(cols))
			n := 1
			for i := range cols {
				ls, c := wrapCell(pdf, row[i], widths[i]-2*cellPad, MaxCellLines)
				if c {
					cut++
				}
				wrapped[r][i] = ls
				if len(ls) > n {
					n = len(ls)
				}
			}
			rowLines[r] = n
		}
		pdf.SetFont(fontFamily, "B", 7)
		hdrWrapped = make([][]string, len(cols))
		for i, h := range headers {
			ls, _ := wrapCell(pdf, h, widths[i]-2*cellPad, 4) // header words wrap to at most 4 lines; headers like "Alerts (Policy Violations)" are not cut with '...'
			hdrWrapped[i] = ls
			if len(ls) > hdrLines {
				hdrLines = len(ls)
			}
		}
	}

	pdf.AddPage()
	pdf.SetTextColor(20, 20, 30)
	pdf.SetFont(fontFamily, "B", 14)
	pdf.MultiCell(usableW, 7, cleanCell(meta.Title), "", "L", false)
	if meta.Subtitle != "" {
		pdf.SetFont(fontFamily, "", 9)
		pdf.SetTextColor(90, 90, 100)
		pdf.MultiCell(usableW, 4.5, cleanCell(meta.Subtitle), "", "L", false)
	}
	pdf.Ln(2)
	for _, l := range meta.Lines {
		pdf.SetFont(fontFamily, "B", 8)
		pdf.SetTextColor(60, 60, 70)
		lab := cleanCell(l[0])
		for pdf.GetStringWidth(lab) > 37 && lab != "" {
			r := []rune(lab)
			lab = string(r[:len(r)-1])
		}
		pdf.CellFormat(38, 4.5, lab, "", 0, "L", false, 0, "")
		pdf.SetFont(fontFamily, "", 8)
		pdf.SetTextColor(20, 20, 30)
		pdf.MultiCell(usableW-38, 4.5, cleanCell(l[1]), "", "L", false)
	}
	note := meta.Note
	if cut > 0 && meta.CutNote != "" {
		note = strings.TrimSpace(note + " " + fmt.Sprintf(meta.CutNote, fmt.Sprint(cut), MaxCellLines))
	}
	if note != "" {
		pdf.Ln(1)
		pdf.SetFont(fontFamily, "B", 8)
		pdf.SetFillColor(255, 244, 214)
		pdf.SetTextColor(120, 80, 0)
		pdf.MultiCell(usableW, 5, cleanCell(note), "", "L", true)
	}
	pdf.Ln(3)

	if len(cols) == 0 || len(clean) == 0 {
		pdf.SetFont(fontFamily, "", 10)
		pdf.SetTextColor(90, 90, 100)
		empty := meta.Empty
		if empty == "" {
			empty = "Kayıt yok."
		}
		pdf.MultiCell(usableW, 6, empty, "", "L", false)
		var buf bytes.Buffer
		if err := pdf.Output(&buf); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}

	drawCells := func(y, h float64, cells [][]string, fill bool) {
		x := margin
		for i := range cols {
			pdf.Rect(x, y, widths[i], h, map[bool]string{true: "DF", false: "D"}[fill])
			for k, l := range cells[i] {
				pdf.Text(x+cellPad, y+cellPad+float64(k+1)*lineH-0.8, l)
			}
			x += widths[i]
		}
	}
	header := func() {
		pdf.SetFont(fontFamily, "B", 7)
		pdf.SetFillColor(40, 44, 64)
		pdf.SetTextColor(255, 255, 255)
		pdf.SetDrawColor(200, 200, 210)
		h := float64(hdrLines)*lineH + 2*cellPad
		drawCells(pdf.GetY(), h, hdrWrapped, true)
		pdf.SetY(pdf.GetY() + h)
		pdf.SetFont(fontFamily, "", 7)
		pdf.SetTextColor(20, 20, 30)
	}
	header()
	for r := range clean {
		h := float64(rowLines[r])*lineH + 2*cellPad
		if pdf.GetY()+h > pageH-margin-4 {
			pdf.AddPage()
			header()
		}
		if r%2 == 1 {
			pdf.SetFillColor(244, 245, 250)
		} else {
			pdf.SetFillColor(255, 255, 255)
		}
		drawCells(pdf.GetY(), h, wrapped[r], true)
		pdf.SetY(pdf.GetY() + h)
	}
	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
