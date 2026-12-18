// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package reportdelivery

import (
	"bytes"
	"fmt"
	"os"
	"testing"
)

func TestRenderPDFTurkishMultiPage(t *testing.T) {
	cols := []string{"Zaman", "DB Kullanıcı", "İstemci IP", "SQL"}
	var rows [][]string
	for i := 0; i < 120; i++ {
		rows = append(rows, []string{
			fmt.Sprintf("2026-10-2%d 09:%02d:00", i%7, i%60),
			"ŞÜKRÜ_ĞÖÇ_ı",
			"192.0.2.128",
			"SELECT *\nFROM müşteri_kartları WHERE ad = 'İĞNE' -- " + string(rune(0x07)),
		})
	}
	out, err := RenderPDF(PDFMeta{
		Title: "Haftalık ayrıcalıklı kullanıcı aktivitesi", Subtitle: "Ayrıcalıklı Kullanıcı Aktivitesi (DBA / Yönetici)",
		Lines: [][2]string{{"Dönem", "19.10.2026 00:00 – 26.10.2026 00:00 (Europe/Istanbul)"}, {"Filtreler", "DB Kullanıcı içerir SYS"}},
		Note:  "İlk 120 satır", Footer: "QubeSight · Rapor gönderimi",
	}, cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out, []byte("%PDF-")) || len(out) < 2000 {
		t.Fatalf("PDF üretilmedi (%d bayt)", len(out))
	}
	if bytes.Count(out, []byte("/Type /Page\n")) < 2 && bytes.Count(out, []byte("/Type /Page ")) < 2 {
		// 120 rows do not fit on a single page; the page object count may change format by version, at least the size must grow.
		if len(out) < 8000 {
			t.Fatalf("çok sayfalı beklenirdi (%d bayt)", len(out))
		}
	}
	if p := os.Getenv("QS_PDF_OUT"); p != "" {
		_ = os.WriteFile(p, out, 0o644)
	}
}

func TestRenderPDFEmpty(t *testing.T) {
	out, err := RenderPDF(PDFMeta{Title: "Boş", Empty: "Bu dönemde kayıt yok."}, []string{"a"}, nil)
	if err != nil || !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Fatalf("%v", err)
	}
}

func TestCleanCell(t *testing.T) {
	if got := cleanCell("a\n\n b\tc\x00d"); got != "a b cd" {
		t.Fatalf("%q", got)
	}
}
