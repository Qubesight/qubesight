// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The reason for a break in the audit chain verification (Audit and Integrity > Events > Verify chain) is produced in Turkish (internal/chain and
// AuditService.Verify); reason_en in the response is filled from here.

var auditChainTextTable = &enTable{
	exact: map[string]string{
		"önceki hash uyuşmuyor (kayıt araya eklenmiş ya da silinmiş)": "previous hash mismatch (a record was inserted or deleted)",
		"hash uyuşmuyor (kayıt içeriği değiştirilmiş)":                "hash mismatch (the record content was modified)",
		"imza geçersiz": "invalid signature",
		"imza eksik":    "signature missing",
		"başlangıç öncesi kayıt bulunamadı (silinmiş olabilir)": "the record before the start was not found (it may have been deleted)",
	},
	patterns: []enPattern{
		enPat(`^sıra boşluğu: (\d+) sonrası (\d+) \(silinmiş kayıt olabilir\)$`, "sequence gap: ${2} after ${1} (a record may have been deleted)"),
		enPat(`^sıra boşluğu: (\d+) bekleniyordu, (\d+) bulundu \(silinmiş kayıt olabilir\)$`, "sequence gap: expected ${1}, found ${2} (a record may have been deleted)"),
		enPat(`^imza anahtarı bilinmiyor: (.*)$`, "unknown signing key: ${1}"),
	},
}

// auditChainReasonEN is the English of the chain break reason; "" if unknown.
func auditChainReasonEN(tr string) string { return auditChainTextTable.translate(tr) }
