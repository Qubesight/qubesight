// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The reason and error of the data lifecycle status (Data and Backup -> Retention) are produced in Turkish; the state table the worker reads also
// holds Turkish. In the response reason_en / error_en are filled from here; the English summary of the disk full alarm uses the same translation.

var lifecycleTextTable = &enTable{
	split: "; ",
	exact: map[string]string{
		"disk ölçülemediği için önceki karar korunuyor":                              "the previous decision is kept because the disk could not be measured",
		"disk dolu ve veri bölümleri okunamadı: gelen olaylar kaynakta bekletiliyor": "disk full and the data partitions could not be read: incoming events are held at the source",
		"silinen verinin alanı bekleniyor: gelen olaylar kaynakta bekletiliyor":      "waiting for the space of deleted data to be released: incoming events are held at the source",
	},
	patterns: []enPattern{
		enPat(`^disk %([\d.]+) dolu \(eşik %(\d+)\): gelen olaylar yazılmıyor ve kaydedilmiyor \(yalnızca sayılıyor\)$`,
			"disk ${1}% full (threshold ${2}%): incoming events are not written or stored (only counted)"),
		enPat(`^disk %([\d.]+) dolu \(eşik %(\d+)\): gelen olaylar kaynakta bekletiliyor \(kayıp yok\); yer açılınca yazılır$`,
			"disk ${1}% full (threshold ${2}%): incoming events are held at the source (no loss); they are written once space is freed"),
		enPat(`^disk %([\d.]+) dolu ve dolu diskte silinebilecek eski ay kalmadı: gelen olaylar kaynakta bekletiliyor$`,
			"disk ${1}% full and no old month is left to delete on the full disk: incoming events are held at the source"),
		enPat(`^disk %([\d.]+) dolu: en eski (\d+) bölüm silindi \(([\d.]+) GB\); alan boşalana kadar gelen olaylar kaynakta bekletiliyor$`,
			"disk ${1}% full: the oldest ${2} partitions were deleted (${3} GB); incoming events are held at the source until the space is released"),
		enPat(`^disk %([\d.]+): koruma %([\d.]+) altına inene kadar sürer$`, "disk ${1}%: protection lasts until usage drops below ${2}%"),
		enPat(`^disk ölçülemedi: (?P<rest>.*)$`, "the disk could not be measured: ${rest}"),
		enPat(`^bölümler okunamadı: (?P<rest>.*)$`, "the partitions could not be read: ${rest}"),
		enPat(`^durum yazılamadı: (?P<rest>.*)$`, "the state could not be written: ${rest}"),
	},
}

// lifecycleTextEN is the English of a lifecycle reason/error text; "" if unknown.
func lifecycleTextEN(tr string) string { return lifecycleTextTable.translate(tr) }

// localizeLifecycleStatus fills the English fields of the status.
func localizeLifecycleStatus(st LifecycleStatus) LifecycleStatus {
	st.ReasonEN, st.ErrorEN = lifecycleTextEN(st.Reason), lifecycleTextEN(st.Error)
	return st
}
