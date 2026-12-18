// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"strings"
	"testing"
)

// Rule tag: written to the additional_info.qs_tag field of the matching, written event (the scope of SIEM forwarding filters by it).
func TestIngestRuleTagIsWrittenToAdditionalInfo(t *testing.T) {
	withPolicy(t,
		IngestRule{Order: 1, Action: "LOG", Criteria: []IngestCriteria{{Field: "db_user", Operator: "eq", Value: "svc"}}, Params: IngestRuleParams{Tag: "garanti"}},
	)
	tagged := pgEvent("svc", "1", "select 1")
	other := pgEvent("bob", "2", "select 2")
	if act, _, _ := evaluateIngest(&tagged); act != ActionLog || !strings.Contains(tagged.AdditionalInfo, `"qs_tag":"garanti"`) {
		t.Fatalf("etiket yazılmalı: %v %s", act, tagged.AdditionalInfo)
	}
	if _, _, _ = evaluateIngest(&other); strings.Contains(other.AdditionalInfo, "qs_tag") {
		t.Fatalf("eşleşmeyen olaya etiket yazılmamalı: %s", other.AdditionalInfo)
	}
}
