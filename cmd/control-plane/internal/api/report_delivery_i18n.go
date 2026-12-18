// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/notify"
)

// The fixed texts of the report delivery e-mail and PDF and of the PDF taken from the screen are in two languages. Deliveries use the notification language (Alarms and
// Notification -> Notification -> Notification language), the PDF taken from the screen uses the UI language. The delivery name and message the user wrote stay as
// they are; the name of a ready report is written with its English name in English.

type deliveryText struct {
	Report, Period, Rows, Filters, Created, Search string
	Message, Note, Links, Attachments              string
	LinksValid                                     string // %s = expiry time
	SentBy                                         string // %d = delivery no
	Truncated                                      string // %s = row limit
	MovedToLink                                    string // %d = MB
	PDFLimited                                     string // %s rows, %d columns (e-mail note)
	PDFFirst                                       string // %s rows, %d columns (PDF note)
	PDFTruncated                                   string // %s row limit
	FooterDelivery                                 string // %d = delivery no
	EmptyDelivery, FooterExport, EmptyExport       string
	ExportFirst                                    string // %s rows, %d columns (PDF taken from the screen)
	PDFCut                                         string // %s cells, %d rows (PDF note that very long cells were shortened)
	Ops                                            map[string]string

	// Delivery e-mail (buildDeliveryMail)
	Kicker, Trigger, Schedule, Recipients, Files, Download string
	TriggerSchedule, TriggerManual, TriggerToMe            string
	RecipientsN, RecipientsOne                             string // %d = recipient count; RecipientsOne is used when it is 1
	Attached, AsLink                                       string // the delivery method in the file row
	RowsUnit, NoRows                                       string // subject: "(2 kayıt)" / "(kayıt yok)"
	PreviewTitle                                           string // %s = displayed rows (tx.num)
	PreviewSome                                            string // %s displayed (tx.num), %s total, %s where
	PreviewAll                                             string // %s nerede
	PreviewCols                                            string // %d displayed, %d total columns
	InAttachment, InLink, InBoth                           string // "all in the attachment / the link"
	PreviewHidden                                          string // link only: no data is put in the e-mail
	ManageHint                                             string
	Daily, Weekly, MonthlyDay, MonthlyLast                 string   // schedule: %s hours (Weekly: %s days, %s hours; MonthlyDay: %d day, %s hours)
	Weekdays                                               []string // ISO: Pazartesi ... Pazar
}

var deliveryTextTR = deliveryText{
	Report: "Rapor", Period: "Dönem", Rows: "Kayıt sayısı", Filters: "Filtreler", Created: "Oluşturma", Search: "Arama",
	Message: "Mesaj", Note: "Not", Links: "İndirme bağlantıları", Attachments: "Ekler",
	LinksValid:     "%s tarihine kadar geçerli; QubeSight'ta oturum açmanız gerekir",
	SentBy:         "Bu e-posta QubeSight Rapor Gönderimleri tarafından gönderildi (gönderim #%d).",
	Truncated:      "Rapor %s satırla sınırlandı; daha fazla kayıt var. Zaman aralığını daraltın ya da filtre ekleyin.",
	MovedToLink:    "Dosyalar e-posta ekine sığmadığı için (%d MB) indirme bağlantısı olarak gönderildi.",
	PDFLimited:     "PDF okunabilirlik için en çok %s satır ve %d sütun içerir; tamamı CSV dosyasındadır.",
	PDFFirst:       "Bu PDF ilk %s satırı ve ilk %d sütunu gösterir; raporun tamamı CSV dosyasındadır.",
	PDFTruncated:   " Rapor %s satırla sınırlandı.",
	FooterDelivery: "QubeSight · Rapor Gönderimleri · #%d", EmptyDelivery: "Bu dönemde filtrelere uyan kayıt yok.",
	FooterExport: "QubeSight · Rapor", EmptyExport: "Seçilen dönemde filtrelere uyan kayıt yok.",
	ExportFirst: "Bu PDF ilk %s satırı ve en çok %d sütunu gösterir; raporun tamamı için CSV olarak dışa aktarın.",
	PDFCut:      "Çok uzun %s hücre en çok %d satırla gösterildi ve sonu kısaltıldı; tam metin CSV dosyasındadır.",
	Ops:         map[string]string{"contains": "içerir", "eq": "eşittir", "neq": "eşit değil", "regex": "düzenli ifadeye uyar", "ingroup": "grubunda", "notin": "grubunda değil", "range": "aralığında"},

	Kicker: "Zamanlanmış rapor", Trigger: "Gönderim", Schedule: "Takvim", Recipients: "Alıcılar", Files: "Dosyalar", Download: "İndir",
	TriggerSchedule: "Takvime göre (otomatik)", TriggerManual: "Elle — Şimdi gönder", TriggerToMe: "Elle — Bana gönder",
	RecipientsN: "%d alıcı", RecipientsOne: "%d alıcı", Attached: "ekte", AsLink: "bağlantı",
	RowsUnit: "kayıt", NoRows: "kayıt yok",
	PreviewTitle: "Önizleme — ilk %s satır",
	PreviewSome:  "İlk %s satır gösteriliyor (toplam %s) — tamamı %s.",
	PreviewAll:   "Tüm satırlar gösteriliyor; dosya olarak %s.",
	PreviewCols:  " İlk %d sütun gösteriliyor (toplam %d).",
	InAttachment: "ekte", InLink: "indirme bağlantısında", InBoth: "ekte ve indirme bağlantısında",
	PreviewHidden: "Bu gönderim yalnız indirme bağlantısıyla yapıldığı için e-postaya veri önizlemesi konmadı; kayıtlara QubeSight'ta oturum açarak ulaşılır.",
	ManageHint:    "Gönderimi QubeSight'ta Raporlar → Zamanlanmış gönderimler ekranından yönetebilirsiniz.",
	Daily:         "Her gün %s", Weekly: "Her %s %s", MonthlyDay: "Her ayın %d. günü %s", MonthlyLast: "Her ayın son günü %s",
	Weekdays: []string{"Pazartesi", "Salı", "Çarşamba", "Perşembe", "Cuma", "Cumartesi", "Pazar"},
}

var deliveryTextEN = deliveryText{
	Report: "Report", Period: "Period", Rows: "Records", Filters: "Filters", Created: "Created", Search: "Search",
	Message: "Message", Note: "Note", Links: "Download links", Attachments: "Attachments",
	LinksValid:     "valid until %s; you need to sign in to QubeSight",
	SentBy:         "This e-mail was sent by QubeSight Report Deliveries (delivery #%d).",
	Truncated:      "The report was limited to %s rows; there are more records. Narrow the time range or add a filter.",
	MovedToLink:    "The files did not fit in an e-mail attachment (%d MB), so they were sent as download links.",
	PDFLimited:     "For readability the PDF contains at most %s rows and %d columns; everything is in the CSV file.",
	PDFFirst:       "This PDF shows the first %s rows and the first %d columns; the whole report is in the CSV file.",
	PDFTruncated:   " The report was limited to %s rows.",
	FooterDelivery: "QubeSight · Report Deliveries · #%d", EmptyDelivery: "No records match the filters in this period.",
	FooterExport: "QubeSight · Report", EmptyExport: "No records match the filters in the selected period.",
	ExportFirst: "This PDF shows the first %s rows and at most %d columns; export as CSV for the whole report.",
	PDFCut:      "%s very long cells are shown with at most %d lines and shortened at the end; the full text is in the CSV file.",
	Ops:         map[string]string{"contains": "contains", "eq": "equals", "neq": "not equal to", "regex": "matches regex", "ingroup": "in group", "notin": "not in group", "range": "in range"},

	Kicker: "Scheduled report", Trigger: "Sent", Schedule: "Schedule", Recipients: "Recipients", Files: "Files", Download: "Download",
	TriggerSchedule: "On schedule (automatic)", TriggerManual: "Manually — Send now", TriggerToMe: "Manually — Send to me",
	RecipientsN: "%d recipients", RecipientsOne: "%d recipient", Attached: "attached", AsLink: "link",
	RowsUnit: "records", NoRows: "no records",
	PreviewTitle: "Preview — first %s rows",
	PreviewSome:  "Showing the first %s rows (of %s) — the full result is %s.",
	PreviewAll:   "All rows are shown; the file is %s.",
	PreviewCols:  " The first %d of %d columns are shown.",
	InAttachment: "attached", InLink: "behind the download link", InBoth: "attached and behind the download link",
	PreviewHidden: "This delivery is sent as a download link only, so no data preview is included in the e-mail; sign in to QubeSight to see the records.",
	ManageHint:    "You can manage this delivery in QubeSight under Reports → Scheduled deliveries.",
	Daily:         "Daily at %s", Weekly: "Every %s at %s", MonthlyDay: "Monthly on day %d at %s", MonthlyLast: "Monthly on the last day at %s",
	Weekdays: []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"},
}

// archiveNote: the e-mail/PDF note when the report was produced only with live data (the archive store was not visible); the text is in the language's own form.
func (t deliveryText) archiveNote(a *archiveUnreachable) string {
	if t.lang() == "en" {
		return a.TextEN
	}
	return a.Text
}

func (t deliveryText) lang() string {
	if t.Report == deliveryTextEN.Report {
		return notify.LangEN
	}
	return notify.LangTR
}

// recipientsText writes the recipient count with the right singular/plural form.
func (t deliveryText) recipientsText(n int) string {
	if n == 1 {
		return fmt.Sprintf(t.RecipientsOne, n)
	}
	return fmt.Sprintf(t.RecipientsN, n)
}

func deliveryTexts(lang string) deliveryText {
	if notify.NormalizeLang(lang) == notify.LangEN {
		return deliveryTextEN
	}
	return deliveryTextTR
}

// dateTimeText is the house date shape: "2 Kas 2026 08:00" / "2 Nov 2026 08:00".
func (t deliveryText) dateTimeText(at time.Time) string { return humantime.DateTime(at, t.lang()) }

func (t deliveryText) periodText(from, to time.Time, loc *time.Location) string {
	return fmt.Sprintf("%s – %s (%s)", t.dateTimeText(from.In(loc)), t.dateTimeText(to.In(loc)), loc.String())
}

// filterSummary converts the filters to short lines a person can read ("DB User Name contains SYS").
// labels (the filter key sent by the UI on screen export -> the name in the UI language) come first; if absent the name in the delivery's language,
// and if that is absent the column name is used (2.0.139 FB4: the PDF showed a raw key or an English column name in Turkish text).
func (t deliveryText) filterSummary(d *ReportDelivery, labels map[string]string) []string {
	var out []string
	for _, p := range d.Params {
		op, operand := parseFilterValue(p.Value)
		out = append(out, fmt.Sprintf("%s %s %s", t.filterLabel(p.Key, labels), t.Ops[op], operand))
	}
	if d.Search != "" {
		out = append(out, t.Search+": "+d.Search)
	}
	return out
}

// filterKeyLabels is the name in both languages of the filter keys that often appear in saved reports and deliveries (the same as the UI's column names).
var filterKeyLabels = map[string][2]string{ // anahtar -> {TR, EN}
	"request_type":     {"İstek tipi", "Request Type"},
	"login_attempt":    {"Giriş denemesi", "Login attempt"},
	"command_class":    {"Komut sınıfı", "Command Class"},
	"outcome":          {"Sonuç", "Outcome"},
	"session_id":       {"Oturum kimliği", "Session ID"},
	"succeeded":        {"Başarılı mı?", "Succeeded"},
	"db_user":          {"DB kullanıcısı", "DB User Name"},
	"objects":          {"Nesne", "Object Name"},
	"verb":             {"SQL komutu", "SQL Verb"},
	"sql_query":        {"Tam SQL", "Full Sql"},
	"rule_description": {"Kural açıklaması", "Access Rule Description"},
	"server_ip":        {"Sunucu IP", "Server IP"},
	"client_ip":        {"İstemci IP", "Client IP"},
	"db_name":          {"Veritabanı adı", "Database Name"},
	"source_program":   {"Kaynak program", "Source Program"},
}

func (t deliveryText) filterLabel(key string, labels map[string]string) string {
	if l := strings.TrimSpace(labels[key]); l != "" {
		return l
	}
	k := strings.ToLower(key)
	if l, ok := filterKeyLabels[k]; ok {
		if t.lang() == notify.LangEN {
			return l[1]
		}
		return l[0]
	}
	if l, ok := qubesightColumnLabels[k]; ok && l != "" {
		return l
	}
	return key
}

// reportNameIn gives the name of a ready report by language (a user report and Turkish as they are).
func reportNameIn(name, lang string) string {
	if notify.NormalizeLang(lang) == notify.LangEN {
		if en := builtinReportNameEN(name); en != "" {
			return en
		}
	}
	return name
}
