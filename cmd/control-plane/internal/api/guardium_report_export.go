// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/reportdelivery"
)

// Report export: so as not to choke the browser, the file is produced page by page on the server and streamed directly
// as a download. Two steps: prepare (POST, CSRF-protected) binds the request to a token;
// download (GET) starts the browser's native download with the token.

const (
	exportTokenTTL = 10 * time.Minute
	exportPageSize = 20000
)

type exportJob struct {
	req      GuardiumReportExecuteRequest
	format   string
	columns  []string
	filename string
	lang     string // language of the fixed PDF texts (UI language: tr | en)
	// labels: column name -> header text in the UI language (CSV and PDF headers); JSON keys stay the column names.
	labels  map[string]string
	expires time.Time
}

var (
	exportJobsMu sync.Mutex
	exportJobs   = map[string]*exportJob{}
	unsafeFile   = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

func newExportToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ReportExportPrepareHandler: POST {request:{...execute request}, format, columns, filename} -> {token}
func (gm *GuardiumManager) ReportExportPrepareHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST yöntemi gerekli", "POST method required"))
		return
	}
	var body struct {
		Request  GuardiumReportExecuteRequest `json:"request"`
		Format   string                       `json:"format"`
		Columns  []string                     `json:"columns"`
		Filename string                       `json:"filename"`
		Lang     string                       `json:"lang"`
		// ColumnLabels: the UI's translated header for each column name (CSV/PDF); missing ones keep the column name.
		ColumnLabels map[string]string `json:"column_labels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Geçersiz istek gövdesi: ", "Invalid request body: ", err))
		return
	}
	if strings.TrimSpace(body.Request.ReportName) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("report_name alanı zorunludur", "the report_name field is required"))
		return
	}
	format := strings.ToLower(body.Format)
	if format != "csv" && format != "json" && format != "pdf" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("format csv, json veya pdf olmalı", "format must be csv, json or pdf"))
		return
	}
	name := strings.Trim(unsafeFile.ReplaceAllString(body.Filename, "_"), "._-")
	if name == "" {
		name = "rapor"
	}
	if len(name) > 150 {
		name = name[:150]
	}
	tok := newExportToken()
	exportJobsMu.Lock()
	now := time.Now()
	for k, j := range exportJobs {
		if now.After(j.expires) {
			delete(exportJobs, k)
		}
	}
	exportJobs[tok] = &exportJob{req: body.Request, format: format, columns: body.Columns, filename: name + "." + format, lang: notify.NormalizeLang(body.Lang), labels: cleanColumnLabels(body.ColumnLabels), expires: now.Add(exportTokenTTL)}
	exportJobsMu.Unlock()
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "success", "token": tok})
}

type pageRecorder struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func (p *pageRecorder) Header() http.Header         { return p.header }
func (p *pageRecorder) WriteHeader(code int)        { p.status = code }
func (p *pageRecorder) Write(b []byte) (int, error) { return p.buf.Write(b) }

// maxColumnLabels bounds the header map a client may send (a report has a few dozen columns).
const maxColumnLabels = 500

// cleanColumnLabels keeps one-line, non-empty labels of at most 200 characters; anything else falls back to the column name.
func cleanColumnLabels(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		if len(out) >= maxColumnLabels {
			break
		}
		v = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(v))
		if k == "" || v == "" || len([]rune(v)) > 200 {
			continue
		}
		out[k] = v
	}
	return out
}

// headerOf is the header text of a column in an export file: the UI's label, otherwise the column name.
func (j *exportJob) headerOf(col string) string {
	if l, ok := j.labels[col]; ok {
		return l
	}
	return col
}

// markLiveOnly: when the archive is not visible, appends "-live-only" to the file name and puts the (bilingual) note in the response headers; if au is nil it returns the name as is.
func markLiveOnly(w http.ResponseWriter, name string, au *archiveUnreachable, lang string) string {
	if au == nil {
		return name
	}
	text := au.Text
	if lang == "en" {
		text = au.TextEN
	}
	w.Header().Set("X-QubeSight-Archive-Unreachable", url.PathEscape(text))
	ext := ""
	if i := strings.LastIndex(name, "."); i > 0 {
		name, ext = name[:i], name[i:]
	}
	return name + "-live-only" + ext
}

func csvCell(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// csvFormulaSafe turns cells that could run as a FORMULA in a spreadsheet (Excel, LibreOffice, Sheets) into text: if the value (after leading whitespace is stripped) starts with "=", "+", "-", "@", tab or carriage
// return, a single quote is prepended. CSV quoting does not prevent this: any user in the monitored databases could start an SQL text, program/host name or object name with
// a value like "=HYPERLINK(...)" and run a formula in the spreadsheet of the analyst who opens the exported file. It is only for CSV outputs read by humans; signed/evidence
// outputs (JSON export, summary and signature columns) stay canonical.
func csvFormulaSafe(s string) string {
	t := strings.TrimLeft(s, " ")
	if t == "" {
		return s
	}
	switch t[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// exportCell turns a value in a report row into CSV cell text: text values (they come from the database and are attacker-influenced) are made formula-safe before formatting;
// numbers are written as is (-5 is not a formula).
func exportCell(v interface{}) string {
	if s, ok := v.(string); ok {
		return csvFormulaSafe(s)
	}
	return exportValue(v)
}

func exportValue(v interface{}) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprint(x)
	default:
		return fmt.Sprint(x)
	}
}

// ReportExportDownloadHandler: GET ?token=... -> streams the file (not loaded into browser memory).
func (gm *GuardiumManager) ReportExportDownloadHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET yöntemi gerekli", "GET method required"))
		return
	}
	tok := r.URL.Query().Get("token")
	exportJobsMu.Lock()
	job := exportJobs[tok]
	delete(exportJobs, tok) // single use
	exportJobsMu.Unlock()
	if job == nil || time.Now().After(job.expires) {
		writeJSONErrorLoc(w, http.StatusNotFound, L("Dışa aktarma isteği bulunamadı veya süresi doldu; yeniden deneyin", "Export request not found or expired; try again"))
		return
	}

	if job.format == "pdf" {
		gm.serveExportPDF(w, r, job)
		return
	}

	flusher, _ := w.(http.Flusher)
	rc := http.NewResponseController(w)
	started := false
	cols := job.columns
	first := true
	rowsWritten := 0

	for from := 1; ; from += exportPageSize {
		// The server's general write timeout must not cut long streams: the deadline is renewed on every page.
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Minute))
		req := job.req
		req.FetchSize = exportPageSize
		req.IndexFrom = from
		payload, _ := json.Marshal(req)
		sub, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "/api/v1/guardium/reports/execute", bytes.NewReader(payload))
		if err != nil {
			break
		}
		sub.Header = r.Header.Clone()
		sub.Header.Set("Content-Type", "application/json")
		rec := &pageRecorder{header: http.Header{}, status: http.StatusOK}
		gm.GuardiumReportsExecuteHandler(rec, sub)
		if r.Context().Err() != nil {
			return
		}
		var page struct {
			Columns []string                 `json:"columns"`
			Data    []map[string]interface{} `json:"data"`
			HasMore bool                     `json:"has_more"`
			Error   string                   `json:"error"`
			ErrorEN string                   `json:"error_en"`
			Source  struct {
				ArchiveUnreachable *archiveUnreachable `json:"archive_unreachable"`
			} `json:"source"`
		}
		decErr := json.Unmarshal(rec.buf.Bytes(), &page)
		if rec.status != http.StatusOK || decErr != nil {
			if !started {
				msg := L(page.Error, page.ErrorEN)
				if msg.TR == "" {
					msg = L("Rapor çalıştırılamadı", "The report could not be run")
				}
				writeJSONErrorLoc(w, http.StatusBadGateway, msg)
			}
			// If the stream has started, instead of silently cutting it, break the connection so the client feels the error.
			if started {
				panic(http.ErrAbortHandler)
			}
			return
		}
		if len(cols) == 0 {
			cols = page.Columns
		}
		if !started {
			started = true
			// If the archive store is not visible the file contains only live data (2.0.140): "-live-only" is added to the file name and the note goes in the response header (the body schema is not broken).
			job.filename = markLiveOnly(w, job.filename, page.Source.ArchiveUnreachable, job.lang)
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, job.filename))
			if job.format == "csv" {
				w.Header().Set("Content-Type", "text/csv; charset=utf-8")
				w.Write([]byte("\xef\xbb\xbf"))
				hdr := make([]string, len(cols))
				for i, c := range cols {
					hdr[i] = csvCell(csvFormulaSafe(job.headerOf(c)))
				}
				w.Write([]byte(strings.Join(hdr, ",") + "\n"))
			} else {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Write([]byte("[\n"))
			}
		}
		var out bytes.Buffer
		for _, row := range page.Data {
			if job.format == "csv" {
				cells := make([]string, len(cols))
				for i, c := range cols {
					cells[i] = csvCell(exportCell(row[c]))
				}
				out.WriteString(strings.Join(cells, ","))
				out.WriteByte('\n')
			} else {
				if !first {
					out.WriteString(",\n")
				}
				out.WriteString("{")
				for i, c := range cols {
					if i > 0 {
						out.WriteString(",")
					}
					k, _ := json.Marshal(c)
					v, _ := json.Marshal(row[c])
					out.Write(k)
					out.WriteString(":")
					out.Write(v)
				}
				out.WriteString("}")
			}
			first = false
		}
		rowsWritten += len(page.Data)
		w.Write(out.Bytes())
		if flusher != nil {
			flusher.Flush()
		}
		if len(page.Data) < exportPageSize && !page.HasMore {
			break
		}
		if len(page.Data) == 0 {
			break
		}
	}
	if !started {
		// If there are no rows at all, give an empty but valid file.
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, job.filename))
		if job.format == "csv" {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Write([]byte("\xef\xbb\xbf"))
		} else {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Write([]byte("[\n"))
		}
	}
	if job.format == "json" {
		w.Write([]byte("\n]\n"))
	}
	_ = rowsWritten
}

// serveExportPDF gives the first page of the report (at most deliveryPDFMaxRows rows, deliveryPDFMaxCols columns) as a readable PDF table.
// The PDF is not for large data: if there is more it is stated at the top of the document and CSV is recommended for the whole.
func (gm *GuardiumManager) serveExportPDF(w http.ResponseWriter, r *http.Request, job *exportJob) {
	req := job.req
	req.FetchSize = deliveryPDFMaxRows
	req.IndexFrom = 1
	payload, _ := json.Marshal(req)
	sub, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "/api/v1/guardium/reports/execute", bytes.NewReader(payload))
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("Rapor çalıştırılamadı", "The report could not be run"))
		return
	}
	sub.Header = r.Header.Clone()
	sub.Header.Set("Content-Type", "application/json")
	rec := &pageRecorder{header: http.Header{}, status: http.StatusOK}
	gm.GuardiumReportsExecuteHandler(rec, sub)
	var page struct {
		Columns    []string                 `json:"columns"`
		Data       []map[string]interface{} `json:"data"`
		HasMore    bool                     `json:"has_more"`
		TotalCount *uint64                  `json:"total_count"`
		Exact      bool                     `json:"total_count_exact"`
		Error      string                   `json:"error"`
		ErrorEN    string                   `json:"error_en"`
		Source     struct {
			ArchiveUnreachable *archiveUnreachable `json:"archive_unreachable"`
		} `json:"source"`
	}
	if err := json.Unmarshal(rec.buf.Bytes(), &page); err != nil || rec.status != http.StatusOK || page.Error != "" {
		msg := L(page.Error, page.ErrorEN)
		if msg.TR == "" {
			msg = L("Rapor çalıştırılamadı", "The report could not be run")
		}
		writeJSONErrorLoc(w, http.StatusBadGateway, msg)
		return
	}
	cols := pickColumns(page.Columns, job.columns)
	allCols := len(cols)
	if len(cols) > deliveryPDFMaxCols {
		cols = cols[:deliveryPDFMaxCols]
	}
	rows := make([][]string, 0, len(page.Data))
	for _, row := range page.Data {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = exportValue(row[c])
		}
		rows = append(rows, cells)
	}
	headers := make([]string, len(cols))
	for i, c := range cols {
		headers[i] = job.headerOf(c)
	}
	zone, _ := gm.displayTimeZone(r.Context())
	loc, lerr := time.LoadLocation(zone)
	if lerr != nil || zone == "" {
		loc = time.UTC
	}
	tx := deliveryTexts(job.lang)
	reportName := reportNameIn(req.ReportName, job.lang)
	lines := [][2]string{{tx.Report, reportName}}
	from, ferr := time.Parse(time.RFC3339, req.FromDate)
	to, terr := time.Parse(time.RFC3339, req.ToDate)
	if ferr == nil && terr == nil {
		lines = append(lines, [2]string{tx.Period, tx.periodText(from, to, loc)})
	}
	d := &ReportDelivery{Search: strings.TrimSpace(req.Search)}
	for k, v := range req.Parameters {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			d.Params = append(d.Params, GuardiumReportParamItem{Key: k, Value: s})
		}
	}
	if f := tx.filterSummary(d, job.labels); len(f) > 0 {
		lines = append(lines, [2]string{tx.Filters, strings.Join(f, "; ")})
	}
	count := tx.numU(uint64(len(rows)))
	if page.TotalCount != nil && page.Exact {
		count = tx.numU(*page.TotalCount)
	} else if page.HasMore {
		count += "+" // the total is unknown: the row count in the PDF is not the report's total ("2.000" would be misunderstood)
	}
	lines = append(lines, [2]string{tx.Rows, count}, [2]string{tx.Created, tx.dateTimeText(time.Now().In(loc))})
	var note string
	if page.HasMore || (page.TotalCount != nil && *page.TotalCount > uint64(len(rows))) || allCols > len(cols) {
		note = fmt.Sprintf(tx.ExportFirst, tx.numU(uint64(len(rows))), deliveryPDFMaxCols)
	}
	if au := page.Source.ArchiveUnreachable; au != nil {
		note = strings.TrimSpace(tx.archiveNote(au) + " " + note)
		job.filename = markLiveOnly(w, job.filename, au, job.lang)
	}
	out, err := reportdelivery.RenderPDF(reportdelivery.PDFMeta{Title: reportName, Lines: lines, Note: note, Footer: tx.FooterExport,
		Empty: tx.EmptyExport, CutNote: tx.PDFCut}, headers, rows)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("PDF üretilemedi: ", "PDF could not be generated: ", err))
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, job.filename))
	w.Header().Set("Content-Length", fmt.Sprint(len(out)))
	_, _ = w.Write(out)
}
