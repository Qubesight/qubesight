// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// 2.0.133 (fork B): Turkish of the English-written user messages seen at the api package's own run-time gate (zz_loc_audit_test.go).
// Same mechanism as in loc_pkgs_tr.go: if "error"/"detail"/"message" is English and "<field>_en" is missing, pairWalk writes the Turkish counterpart.
var apiTextTR133 = [][2]string{
	{"your role is not allowed to use this tool: Auditor/Viewer role cannot perform mutations", "rolünüz bu aracı kullanamaz: denetçi/izleyici rolü değişiklik yapamaz"},
	{"your role is not allowed to use this tool: Action requires administrator privileges", "rolünüz bu aracı kullanamaz: bu işlem yönetici yetkisi gerektirir"},
	{"ldap: invalid credentials", "ldap: geçersiz kimlik bilgisi"},
}

func init() {
	pkgENtoTRPatterns = append(pkgENtoTRPatterns, pkgPatternsFrom(apiTextTR133, pkgENtoTR)...)
}
