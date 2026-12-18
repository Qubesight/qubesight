// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// 2.0.141 own-built images through the update channel: English of the error texts of own_images_channel.go and updatechannel/own_images.go.
func init() {
	registerLiterals133(pkgLiterals141OwnImages)
}

var pkgLiterals141OwnImages = [][2]string{
	{"indirme tamamlanmadı", "the download did not complete"},
	{"parça kaldığı yerden devam etmiyor", "the chunk does not resume where it stopped"},
	{"own_images: en çok %d imaj", "own_images: at most %d images"},
	{"sürüm kanalda yok: önce yaması eklenmeli", "the release is not in the channel: add its patch first"},
	{"%s %s: kayıt doğrulanmadı: %w", "%s %s: the record was not verified: %w"},
	{"%s %s: kayıt %s/%s için, beklenen %s/%s", "%s %s: the record is for %s/%s, expected %s/%s"},
	{"%s: imzalı kayıt %s (%s) imajını adlandırıyor ama kanalda arşivi yok", "%s: the signed record names the image %s (%s) but the channel has no archive for it"},
	{"%s %s: arşiv okunamadı: %w", "%s %s: the archive could not be read: %w"},
	{"%s %s: arşivdeki imaj imzalı kayıttaki imaj değil (kimlik %s, kayıtta %s)", "%s %s: the image in the archive is not the one in the signed record (id %s, record has %s)"},
	{"%s: bildirgedeki %s (%s) arşivini imzalı kayıt adlandırmıyor", "%s: the signed record does not name the archive %s (%s) of the manifest"},
}
