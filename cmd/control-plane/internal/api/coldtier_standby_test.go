// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

func TestColdStoreProbeTextHasEnglish(t *testing.T) {
	if en := coldTextEN("yerel kilitli depo bu düğümde yok ve depoyu barındıran düğümden son 30 dakikada yoklama sonucu gelmedi"); en == "" || strings.ContainsAny(en, "ığşüöç") {
		t.Fatalf("EN = %q", en)
	}
}
