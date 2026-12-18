// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"os"
	"path/filepath"
	"strings"
)

// InstallReadmeName is the marker file the installer and the updater keep in the live install directory (2.0.140 nodefix item 1).
// A lab node's install directory carried the name of the bundle it was unpacked from ("qubesight-2.0.107-offline"), looked like a
// leftover and was deleted by a cleanup while every container still used it. The file says, in Turkish and English, that the directory
// is live and how to remove an installation properly.
const InstallReadmeName = "README-DO-NOT-DELETE.txt"

// InstallReadmeTemplate is the exact text install.sh writes (it carries the same text between its QS_README markers; a test keeps them
// equal). {{DIR}} is replaced by the directory.
const InstallReadmeTemplate = `QubeSight - BU DİZİN SİLİNMEMELİ / DO NOT DELETE THIS DIRECTORY

[TR] Bu dizin ({{DIR}}) QubeSight kurulumunun CANLI kurulum dizinidir.
     Konteynerlerin tamamı derleme dosyalarını (docker-compose*.yml), .env ve secrets/ dizinini, küme sertifikalarını
     (cluster/), etcd ve Keeper verisini ve boru hattı yapılandırmasını (pipeline/) buradan bağlar.
     Dizinin adı bir kurulum paketine benzese de eski bir artık DEĞİLDİR. Silerseniz çalışan servisler bir süre sonra
     (yeniden başlatmada ya da ilk yapılandırma okumasında) durur ve sunucu yeniden kurulmak zorunda kalır.
     Doğru kaldırma:  cd {{DIR}} && ./uninstall.sh   (--keep-data: veriyi korur; --keep-config: .env ve secrets/ korunur)
     Sunucuyu taşımak ya da yeniden kurmak için önce Yedekleme ve Felaket Kurtarma bölümüne bakın (docs/INSTALL.md).

[EN] This directory ({{DIR}}) is the LIVE install directory of QubeSight.
     Every container mounts its compose files (docker-compose*.yml), .env and secrets/, the cluster certificates (cluster/),
     the etcd and Keeper data and the pipeline configuration (pipeline/) from here. Although the name may look like an
     install bundle, it is NOT an old leftover. If you delete it, the running services fail at the next restart or the
     first configuration read, and the server has to be reinstalled.
     To remove QubeSight properly:  cd {{DIR}} && ./uninstall.sh   (--keep-data keeps the data; --keep-config keeps .env and secrets/)
     To move or rebuild the server, read Backup and Disaster Recovery first (docs/INSTALL.md).
`

// InstallReadme renders the marker text for dir.
func InstallReadme(dir string) string {
	return strings.ReplaceAll(InstallReadmeTemplate, "{{DIR}}", dir)
}

// EnsureInstallReadme writes the marker file into the install directory when it is missing or differs. It is best effort: the updater
// calls it at start and after every committed apply/rollback, and a failure only gets logged by the caller (it must never fail an update).
// An install that has no docker-compose.yml in dir is not an install directory and gets nothing.
func EnsureInstallReadme(dir string) error {
	if dir == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, "docker-compose.yml")); err != nil {
		return nil
	}
	want := []byte(InstallReadme(dir))
	p := filepath.Join(dir, InstallReadmeName)
	if cur, err := os.ReadFile(p); err == nil && string(cur) == string(want) {
		return nil
	}
	return atomicWritePreserving(p, want, 0o644)
}
