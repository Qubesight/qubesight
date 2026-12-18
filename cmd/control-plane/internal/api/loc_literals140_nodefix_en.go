// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// 2.0.140 nodefix: English of the errors for the replacement toolkit, the installation directory and the tuned limit.
func init() {
	registerLiterals133(pkgLiterals140Nodefix)
}

var pkgLiterals140Nodefix = [][2]string{
	{"takımdaki küme tanımı okunamadı: %w", "could not read the cluster definition in the kit: %w"},
	{"bu sunucunun adresleri (%s) takımdaki %s düğümünün adresini (%s) içermiyor: takım yalnız o adresteki sunucuda kullanılır",
		"this server's addresses (%s) do not include the address of node %s (%s) in the kit: the kit is only usable on the server that has that address"},
	{"takım bu sunucu için bir geri katılım planı çıkarmıyor (%s): kümede %s dışında tam düğüm yok", "the kit does not give a rejoin plan for this server (%s): the cluster has no full node other than %s"},
	{"sunucunun bildirdiği kurulum dizini geçersiz: %q", "the install directory reported by the server is not valid: %q"},
	{"tuning anahtarı desteklenmiyor: %q", "tuning key is not supported: %q"},
	{"yerine dönme takımının süresi dolmuş: kümedeki yöneticiden yeni bir takım isteyin", "the rejoin kit has expired: ask the cluster administrator for a new kit"},
	{"yerine dönme takımı eksik", "the rejoin kit is incomplete"},
}
