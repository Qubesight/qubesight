// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"

	"github.com/qubesight/control-plane/internal/notify"
)

// English of the notification texts. The place that produces the notification writes the English of the title/summary/field value itself (TitleEN, SummaryEN,
// Field.ValueEN); since field names are fixed labels they are kept in a single table here and the missing ones are filled in before being written to the queue.

// notifyFieldNameEN is the English of the notification field names.
var notifyFieldNameEN = map[string]string{
	"Adres": "Address", "Dizin": "Directory", "Eksik": "Missing", "Sertifika SHA-256": "Certificate SHA-256", "Art arda başarısız": "Consecutive failures", "Ayrıntı": "Detail", "Başarısız giriş": "Failed logins",
	"Bekleyen": "Pending", "Bileşen": "Component", "Düğüm": "Node", "Son sinyal": "Last heartbeat", "Uyuşmazlık": "Mismatch", "Birim": "Unit", "Boş": "Free", "Central Manager": "Central Manager",
	"DB kullanıcısı": "DB user", "Değer": "Value", "Kaynak program": "Source program", "Disk": "Disk", "Dosya sayısı": "Files", "Doluluk": "Usage", "Durum": "State",
	"Düşürülen olay (1 sa)": "Dropped events (1 h)", "Düzenleme": "Regulation", "Gönderen": "Sender", "Guardium kuralı": "Guardium rule",
	"Güvenlik": "Security", "Hata": "Error", "Hata türü": "Error type", "İlk/Son": "First/Last", "İnceleme gerekir": "Needs review",
	"Grup": "Group", "Kapsam": "Scope", "Hassasiyet": "Sensitivity", "İşlem": "Operation", "İstemci IP": "Client IP", "İşlemler": "Operations", "Kanal": "Channel", "Kategori": "Category", "Komut sayısı": "Commands",
	"Kullanıcı": "User", "Kullanıcılar": "Users", "Kullanım": "Usage", "Kural": "Rule", "Motor": "Engine", "Nesne": "Object", "Nesneler": "Objects",
	"Okuma": "Reads", "Olay": "Events", "Olay sayısı": "Events", "Ölçüm": "Metric", "Önceki günler": "Previous days", "Örnek": "Example",
	"Politika": "Policy", "Politika ihlali": "Policy violations", "Servis adı": "Service name", "Sessizlik": "Silence", "Silinen bölüm": "Deleted partitions",
	"Silinen olay": "Deleted events", "Son": "Last", "Son rapor": "Last report", "Son olay": "Last event", "Son kayıt": "Last record", "Son başarılı": "Last success", "Son ileti": "Last message", "Son sağlıklı": "Last healthy",
	"Sorun": "Problem", "Sunucu": "Server", "Sunucu IP": "Server IP", "Süre": "Duration", "Tespit": "Detection", "Tetikleyen": "Triggered by",
	"Toplam içindeki pay": "Share of total", "Kolektör": "Collector", "Toplayıcı": "Collector", "Tür": "Type", "Varlık": "Asset", "Yürütme": "Executions",
	"Küme": "Cluster", "Üyeler": "Members", "Önceki etkin üye": "Previous active member", "Yeni etkin üye": "New active member", "Kaynak": "Source", "Bakılacak yer": "Where to look",
}

var (
	notifyFieldLastHoursRE = regexp.MustCompile(`^Son (\d+) saat$`)
	notifyFieldVarDiskRE   = regexp.MustCompile(`^/var diski — (.*)$`)
)

// notifyFieldEN is the English of a field name; an unknown name returns as it is.
func notifyFieldEN(name string) string {
	if en, ok := notifyFieldNameEN[name]; ok {
		return en
	}
	if m := notifyFieldLastHoursRE.FindStringSubmatch(name); m != nil {
		return "Last " + m[1] + " hours"
	}
	if m := notifyFieldVarDiskRE.FindStringSubmatch(name); m != nil {
		return "/var disk — " + m[1]
	}
	return name
}

// fillNotifyEN fills the field names whose English was not written from the table, translates the unknown-user placeholder (Dispatch calls it before writing
// to the queue).
func fillNotifyEN(n *notify.Notification) {
	for i := range n.Fields {
		f := &n.Fields[i]
		if f.NameEN == "" {
			if en := notifyFieldEN(f.Name); en != f.Name {
				f.NameEN = en
			}
		}
		if f.ValueEN == "" && strings.Contains(f.Value, unknownUserTR) {
			f.ValueEN = strings.ReplaceAll(f.Value, unknownUserTR, userEN(unknownUserTR))
		}
	}
}

// regulationRules is the English of the Turkish parts of the regulation labels (the same as ui/src/lib/regulations.ts in the UI).
var regulationRules = []struct {
	re *regexp.Regexp
	en string
}{
	{regexp.MustCompile(`\bMd\.\s?`), "Art. "},
	{regexp.MustCompile(`\(özel nitelikli\)`), "(special category)"},
	{regexp.MustCompile(`BDDK Bilgi Sistemleri Yönetmeliği`), "BDDK Information Systems Regulation"},
}

// regulationsEN combines the regulation list with English labels.
func regulationsEN(regs []string) string {
	out := make([]string, 0, len(regs))
	for _, r := range regs {
		for _, rule := range regulationRules {
			r = rule.re.ReplaceAllString(r, rule.en)
		}
		out = append(out, r)
	}
	return strings.Join(out, ", ")
}
