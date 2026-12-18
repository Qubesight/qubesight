// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"strings"
)

// The status detail (status_detail) on the integration cards can be stored bilingually: "TR\x1fEN". The connection test (API) and the worker's
// licence pause rows write in this form; the list response splits it into two languages (status_detail / status_detail_en). Old rows and
// raw text (AWS/Kafka error) stay the same in both languages.

const locDetailSep = "\x1f"

// joinLocDetail brings the bilingual detail to the form to be written into a single column (only Turkish if the English is empty or the same).
func joinLocDetail(tr, en string) string {
	if en == "" || en == tr {
		return tr
	}
	return tr + locDetailSep + en
}

// locDetail is a bilingual step detail: the two templates are formatted with the same arguments and combined as "TR\x1fEN" (the job step
// stores the English, setJobStepDetail).
func locDetail(tr, en string, args ...any) string {
	return joinLocDetail(fmt.Sprintf(tr, args...), fmt.Sprintf(en, args...))
}

// splitLocDetail splits the stored detail into two languages.
func splitLocDetail(detail string) (string, string) {
	if tr, en, ok := strings.Cut(detail, locDetailSep); ok {
		return tr, en
	}
	return detail, detail
}
