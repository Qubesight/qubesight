// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"testing"
	"time"
)

// 2.0.140 small fixes (F8): the backup run error, the inner restore-check text and the noise decision notes reach the English screen in English.
func TestBackupRunTextEN(t *testing.T) {
	vendor := `Get "https://192.0.2.10:9400/b/metadata/x.sql": tls: failed to verify certificate: x509: certificate signed by unknown authority`
	cases := map[string]string{
		"yedekte default.guardium_restore_selection tanımı bulunamadı: " + vendor:                "the definition of default.guardium_restore_selection was not found in the backup: " + vendor,
		"ClickHouse yedek doğrulaması başarısız: yedekte default.t tanımı bulunamadı: " + vendor: "ClickHouse backup verification failed: the definition of default.t was not found in the backup: " + vendor,
		"ClickHouse yedek doğrulaması başarısız: kaynak tablo sayılamadı":                        "ClickHouse backup verification failed: the source table could not be counted",
		"ClickHouse yedek doğrulaması başarısız: geri yükleme durumu \"RESTORED\", 0 satır":      "ClickHouse backup verification failed: restore status \"RESTORED\", 0 rows",
		"ClickHouse yedek doğrulaması başarısız: S3 hedefi etkin değil":                          "ClickHouse backup verification failed: the S3 target is not enabled",
		"S3 gizli anahtarı çözülemedi: cipher: message authentication failed":                    "the S3 secret key could not be decrypted: cipher: message authentication failed",
	}
	for tr, want := range cases {
		if got := backupRunTextEN(tr); got != want {
			t.Errorf("%q\n got  %q\n want %q", tr, got, want)
		}
	}
	// Unknown or already English texts offer no translation (the screen shows the original).
	for _, tr := range []string{"", "connection refused", "bilinmeyen garip bir hata oldu"} {
		if got := backupRunTextEN(tr); got != "" {
			t.Errorf("%q should have no English, got %q", tr, got)
		}
	}
}

type fakeRunRow struct {
	errText string
	summary string
}

func (f fakeRunRow) Scan(dest ...any) error {
	now := time.Date(2026, 12, 10, 23, 30, 0, 0, time.UTC)
	vals := []any{int64(7), "clickhouse", "scheduled", now, nil, "failed", f.errText, "", int64(0), "", 0, int64(0), []byte(`[]`), []byte(`{}`), nil, nil, []byte(f.summary), "system"}
	for i, d := range dest {
		switch p := d.(type) {
		case *int64:
			*p = vals[i].(int64)
		case *string:
			*p = vals[i].(string)
		case *int:
			*p = vals[i].(int)
		case *time.Time:
			*p = vals[i].(time.Time)
		case *[]byte:
			*p = vals[i].([]byte)
		}
	}
	return nil
}

func TestScanRunFillsEnglishErrorAndProblem(t *testing.T) {
	r, err := scanRun(fakeRunRow{
		errText: "ClickHouse yedek doğrulaması başarısız: geri yükleme durumu \"RESTORED\", 0 satır",
		summary: `{"ok":false,"problem":"kaynak tablo sayılamadı","method":"tam geri yükleme (geçici veritabanı)"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.ErrorEN != "ClickHouse backup verification failed: restore status \"RESTORED\", 0 rows" {
		t.Fatalf("error_en %q", r.ErrorEN)
	}
	if r.VerifySummary["problem_en"] != "the source table could not be counted" {
		t.Fatalf("problem_en %v", r.VerifySummary["problem_en"])
	}
	if r.VerifySummary["method_en"] != "full restore (temporary database)" {
		t.Fatalf("method_en %v", r.VerifySummary["method_en"])
	}
	raw, _ := json.Marshal(r)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m["error"] == "" || m["error_en"] == nil {
		t.Fatalf("both languages must be in the response: %s", raw)
	}
	// An English-only vendor text has no *_en (nothing to translate).
	r, _ = scanRun(fakeRunRow{errText: "connection refused", summary: `{}`})
	if r.ErrorEN != "" {
		t.Fatalf("unexpected %q", r.ErrorEN)
	}
}

func TestIgnoreNoteEN(t *testing.T) {
	for tr, want := range map[string]string{
		"uzun süredir tespit edilmediği ve karara bağlanmadığı için kapandı": "closed because it has not been detected for a long time and no decision was made",
		"etkinlik normale döndü ya da demet başka yoldan ignore edildi":      "activity returned to normal or the bucket was ignored another way",
		"posta bağlantısından": "from the mail link",
		"benim kendi notum":    "",
		"":                     "",
	} {
		if got := ignoreNoteEN(tr); got != want {
			t.Errorf("%q: got %q want %q", tr, got, want)
		}
	}
}
