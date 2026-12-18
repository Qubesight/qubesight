// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

func testArchiveUnreachable(days int) *archiveUnreachable {
	u := &archiveUnreachable{Since: time.Now().UTC(), Reason: coldtier.ReasonDNS, Node: "node-2", Endpoint: "minio:9000", Place: "minio:9000", PlaceEN: "minio:9000", DaysUnread: days}
	u.Text, u.TextEN = archiveUnreachableText(u.Place, u.PlaceEN, days)
	return u
}

func TestArchiveUnreachableTextIsExactAndBilingual(t *testing.T) {
	tr, en := archiveUnreachableText("tanık düğüm 192.0.2.5:9400", "witness node 192.0.2.5:9400", 3)
	if tr != "Arşive ulaşılamıyor (tanık düğüm 192.0.2.5:9400): 3 gün okunamadı. Canlı veriden gelen sonuçlar gösteriliyor." {
		t.Fatal(tr)
	}
	if en != "The archive is unreachable (witness node 192.0.2.5:9400): 3 days could not be read. Results from live data are shown." {
		t.Fatal(en)
	}
	if _, en1 := archiveUnreachableText("x", "x", 1); !strings.Contains(en1, "1 day could not") {
		t.Fatal(en1)
	}
}
