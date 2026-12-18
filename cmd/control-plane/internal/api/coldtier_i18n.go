// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The English of the cold tier (immutable archive) texts: the block/day verification detail (cold_blocks.detail, cold_day_checks.detail),
// the detail of the locked-store intervention event (cold_store_events.detail) and why dropping a month from the hot tier waits (HotDropAllowed).
// The details are stored in Turkish; when reading, the API fills the *_en fields from here (old records are translated too).

var coldTextTable = &enTable{
	// Notes of one check are joined with "; " (joinNotes); each part is translated on its own.
	split: "; ",
	exact: map[string]string{
		// Reasons of an unproven table proof (coldtier_tableread.go ProveDay; 2.0.140 lab5, B2)
		"günlük dosyaların sütun listesi ortak değil ya da özet okunamadı": "the column lists of the daily files differ or the digest could not be read",
		"arşivde olmayan sütunlarda varsayılandan farklı değer var":        "columns that are not in the archive hold non-default values",
		"received_at özeti arşivle tutmuyor":                               "the received_at digest does not match the archive",
		"ayın bölümünde sıcak satır yok":                                   "the month's partition holds no hot rows",
		"geçersiz kılındı":                                                 "invalidated (will be proven again)",
		"veri yalnız kilitli depoda (sıcak katmandan düşürüldü)":           "data only in the locked store (dropped from the hot tier)",
		"blok kaydında şema/gün bilgisi yok":                               "the block record has no schema/day information",
		"soğuk katman devre dışı":                                          "cold tier is disabled",
		"soğuk katman kapalı":                                              "cold tier is disabled", // record from before 2.0.139
		"henüz aktarılmış blok yok":                                        "no block has been exported yet",
		"ay okunamadı":                                                     "the month could not be parsed",
		"yerel kilitli depo bu düğümde yok ve depoyu barındıran düğümden son 30 dakikada yoklama sonucu gelmedi": "the local locked store is not on this node and the node that hosts it has not reported a check in the last 30 minutes",
	},
	patterns: []enPattern{
		enPat(`^mühürlü karantina kararı olan (\d+) gün satır sayısından atlandı: (?P<list>.+)$`, "${1} days with a sealed quarantine decision were left out of the row count: ${list}"),
		enPat(`^kilitli depo açılamadı: (?P<rest>.*)$`, "the locked store could not be opened: ${rest}"),
		enPat(`^karantina okunamadı: (?P<rest>.*)$`, "the quarantine could not be read: ${rest}"),
		enPat(`^tablo özeti arşivle tutmuyor \(tablo (?P<num1>\d[\d.]*) satır, arşiv (?P<num2>\d[\d.]*) satır\)$`, "the table digest does not match the archive (table ${num1} rows, archive ${num2} rows)"),
		enPat(`^tabloda bu günün satırı yok; gün yalnız arşivde \(tablo 0 satır, arşiv (?P<num1>\d[\d.]*) satır\)$`, "the table holds no rows of this day; the day is only in the archive (table 0 rows, archive ${num1} rows)"),
		enPat(`^tablo özeti hesaplanamadı: (?P<rest>.*)$`, "the table digest could not be computed: ${rest}"),
		enPat(`^doğrulanamadı: (?P<rest>.*)$`, "could not be verified: ${rest}"),
		enPat(`^(\S+) günü için kayıtlı kilitli dosya yok$`, "no locked file recorded for day ${1}"),
		enPat(`^günlük dosyalarda (?P<num1>\d[\d.]*) satır okundu, kayıtta (?P<num2>\d[\d.]*)$`, "${num1} rows read from the daily files, the record says ${num2}"),
		enPat(`^kilitli dosyada (?P<num1>\d[\d.]*) satır okundu, kayıtta (?P<num2>\d[\d.]*)$`, "${num1} rows read from the locked file, the record says ${num2}"),
		enPat(`^(?P<num1>\d[\d.]*) satır yalnız kilitli depoda$`, "${num1} rows only in the locked store"),
		enPat(`^(?P<num1>\d[\d.]*) satır kayıtlı geri alındı$`, "${num1} rows withdrawn with a record"),
		enPat(`^kilitli kopyadan farklı: (\d+) silinmiş, (\d+) değiştirilmiş, (\d+) sonradan eklenmiş satır$`,
			"differs from the locked copy: ${1} deleted, ${2} modified, ${3} later-added rows"),
		enPat(`^(\d+) satır arşive alınmadı: yönetici kararı #(\d+)$`, "${1} rows were not taken into the archive: administrator decision #${2}"),
		enPat(`^(?P<num1>\d[\d.]*) satır arşive alınmadı, kilitli karantinada: yönetici kararı #(?P<ids>.+)$`, "${num1} rows were not taken into the archive, they are in the locked quarantine: administrator decision #${ids}"),
		enPat(`^bu ayın (1) kararının karantinası henüz kilitli değil \(karar geçerli değil\)$`, "the quarantine of ${1} decision of this month is not locked yet (the decision is not valid)"),
		enPat(`^bu ayın (\d+) kararının karantinası henüz kilitli değil \(karar geçerli değil\)$`, "the quarantine of ${1} decisions of this month is not locked yet (the decisions are not valid)"),
		enPat(`^(\S+) gününde (\d+) sıcak satır ne arşivde ne mühürlü karantinada$`, "on day ${1}, ${2} hot rows are neither in the archive nor in a sealed quarantine"),
		enPat(`^karantina okunamadı: (?P<rest>.*)$`, "the quarantine could not be read: ${rest}"),
		enPat(`^kilitli depo açılamadı: (?P<rest>.*)$`, "the locked store could not be opened: ${rest}"),
		enPat(`^boş aktarılan bloğa sonradan (?P<num1>\d[\d.]*) satır eklenmiş$`, "${num1} rows were added later to a block that was exported empty"),
		// HotDropAllowed
		enPat(`^ClickHouse okunamadı: (?P<rest>.*)$`, "ClickHouse could not be read: ${rest}"),
		enPat(`^(?P<num1>\d[\d.]*) satır henüz kilitli depoya aktarılmadı$`, "${num1} rows not yet exported to the locked store"),
		enPat(`^(\d+) Guardium canlı satırı henüz kesinleşmedi$`, "${1} Guardium live rows not yet finalized"),
		enPat(`^bu aya ait (\d+) blok henüz doğrulanmadı ya da ihlalli$`, "${1} blocks of this month not yet verified or in violation"),
		enPat(`^bu ayın (\d+) blok dosyası henüz günlük dosyaya birleşmedi$`, "${1} block files of this month not yet merged into daily files"),
		enPat(`^bu ayın (?P<num1>\d[\d.]*) olay günü için kilitli kayıt yok \(doğrulama sıraya alındı\)$`, "${num1} event days of this month have no locked record (verification was queued)"),
		enPat(`^bu ayın (?P<num1>\d[\d.]*) olay günü için kilitli kayıt yok \(doğrulama çalışmadı, plan hiçbir şeyi sıraya almaz\)$`, "${num1} event days of this month have no locked record (verification has not run; the plan queues nothing)"),
		enPat(`^bu ayın (\d+) günü son veri değişikliğinden sonra doğrulanmadı$`, "${1} days of this month were not verified after the latest data change"),
		enPat(`^PostgreSQL okunamadı: (?P<rest>.*)$`, "PostgreSQL could not be read: ${rest}"),
		enPat(`^bu ayın (\d+) günü henüz doğrulanmadı ya da ihlalli$`, "${1} days of this month not yet verified or in violation"),
		enPat(`^bu ayın (\d+) günlük dosyasının uzun kilidi henüz kurulmadı$`, "the long-term lock of ${1} daily files of this month is not set yet"),
		enPat(`^tabloda arşivde olmayan satır var \(gün: tablo/arşiv \(fark\)\): (?P<list>.+); (?P<n1>\d+) günde toplam (?P<num1>\d[\d.]*) satır fazla; henüz günlük dosyaya birleşmemiş (?P<n2>\d+) gün \(gün: tablo satırı / bekleyen blok dosyası\): (?P<list2>.+)$`,
			"the table holds rows the archive does not (day: table/archive (difference)): ${list}; ${n1} days, ${num1} rows in excess in total; ${n2} days not yet merged into a daily file (day: table rows / pending block files): ${list2}"),
		enPat(`^bu ayın (?P<n1>\d+) günü henüz günlük dosyaya birleşmedi, arşivde günlük dosya yok \(gün: tablo satırı / bekleyen blok dosyası\): (?P<list>.+)$`,
			"${n1} days of this month are not yet merged into a daily file, there is no daily file in the archive yet (day: table rows / pending block files): ${list}"),
		enPat(`^tabloda arşivde olmayan satır var \(gün: tablo/arşiv \(fark\)\): (?P<list>.+); (?P<n1>\d+) günde toplam (?P<num1>\d[\d.]*) satır fazla$`, "the table holds rows the archive does not (day: table/archive (difference)): ${list}; ${n1} days, ${num1} rows in excess in total"),
		enPat(`^tabloda arşivde olmayan (?P<num1>\d[\d.]*) satır var: hepsi mühürlü karantinada \(yönetici kararı #(?P<ids>.+)\); tablo (?P<num2>\d[\d.]*), arşiv (?P<num3>\d[\d.]*) satır$`,
			"the table holds ${num1} rows the archive does not: all are in the sealed quarantine (administrator decision #${ids}); table ${num2}, archive ${num3} rows"),
		// Locked-store intervention events (coldtier_daily.go)
		enPat(`^(\S+) (\S+) bloğunun kilitli dosyasına sonradan yeni sürüm yazılmış; özet aktarım anındakiyle tutmuyor$`,
			"a new version was later written to the locked file of ${1} block ${2}; the digest no longer matches the one taken at export"),
		enPat(`^(\S+) (\S+) bloğunun dosyaları aktarım anındaki özetle tutmuyor \((.*)\)$`,
			"the files of ${1} block ${2} do not match the digest taken at export (${3})"),
		enPat(`^dosya silme işaretiyle gizlenmişti; (1) işaret kaldırıldı, kilitli sürüm yeniden görünür$`,
			"the file had been hidden with a delete marker; ${1} marker removed, the locked version is visible again"),
		enPat(`^dosya silme işaretiyle gizlenmişti; (\d+) işaret kaldırıldı, kilitli sürüm yeniden görünür$`,
			"the file had been hidden with a delete marker; ${1} markers removed, the locked version is visible again"),
		enPat(`^kilitli dosyanın üstüne yeni bir sürüm \((.*)\) yazılmıştı; asıl sürüm \((.*)\) yeniden en üste kopyalandı$`,
			"a new version (${1}) had been written over the locked file; the original version (${2}) was copied back to the top"),
		// Vault integrity check findings (coldtier_vaultcheck_ee.go, ee/vaultcheck): the Turkish detail is the stored text, the English is filled from here.
		enPat(`^bucket depoda yok$`, "the bucket is not in the store"),
		enPat(`^nesne kilidi kapalı ya da yapılandırması yok \(beklenen: (\S+), en az (\d+) gün\)$`, "object lock is off or its configuration is gone (expected: ${1}, at least ${2} days)"),
		enPat(`^varsayılan kilit kipi beklenenden farklı: (\S+) \(beklenen: (\S+), en az (\d+) gün\)$`, "the default lock mode differs from the expected one: ${1} (expected: ${2}, at least ${3} days)"),
		enPat(`^varsayılan kilit süresi beklenenden kısa: (\d+) gün \(beklenen: (\S+), en az (\d+) gün\)$`, "the default lock period is shorter than expected: ${1} days (expected: ${2}, at least ${3} days)"),
		enPat(`^bucket'ta sürümleme açık değil \(durum: (\S+)\)$`, "versioning is not enabled on the bucket (status: ${1})"),
		enPat(`^kayıtlı dosya depoda yok; kilitli bir sürüm silinmiş olabilir$`, "the recorded file is not in the store; a locked version may have been removed"),
		enPat(`^kayıtlı sürüm (\S+) depoda yok; kilitli bir sürüm silinmiş olabilir$`, "the recorded version ${1} is not in the store; a locked version may have been removed"),
		enPat(`^kilit kipi beklenenden zayıf: (\S+) \(beklenen: (\S+)\); sürüm (\S+)$`, "the lock mode is weaker than expected: ${1} (expected: ${2}); version ${3}"),
		enPat(`^kilit bitişi kayıttan önce: kayıtlı (\S+), depoda (\S+); sürüm (\S+)$`, "the lock ends earlier than recorded: recorded ${1}, in the store ${2}; version ${3}"),
		enPat(`^ürünün yazmadığı silme işareti (\S+) var ve anahtarın veri sürümü kalmamış; kilitli bir sürüm fiziksel olarak silinmiş olabilir$`,
			"a delete marker ${1} that the product did not write is there and the key has no data version left; a locked version may have been physically removed"),
		enPat(`^ürünün yazmadığı silme işareti (\S+) var; dosya gizlenmiş olabilir \(bu önek bakım turunda temizlenmez\)$`,
			"a delete marker ${1} that the product did not write is there; the file may be hidden (this prefix is not cleaned by the maintenance round)"),
		enPat(`^(\d+) bulgu daha \(ilk (\d+) gösterildi\)$`, "${1} more findings (the first ${2} are shown)"),
	},
}

// coldTextEN is the English of a cold-tier detail/reason text; "" if unknown.
func coldTextEN(tr string) string { return coldTextTable.translate(tr) }

// tableProofReasonEN: the English of an unproven day reason (a neutral label for unknown text: no Turkish enters the English field).
func tableProofReasonEN(tr string) string {
	if en := coldTextEN(tr); en != "" {
		return en
	}
	if tr == "" {
		return ""
	}
	return "the day could not be proven against the table (details in the day check)"
}
