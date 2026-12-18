// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// Select resolves the services a request asks for (every runnable one when it names none) into run order. refused are the requested services that cannot
// run (unknown, current, not automated, blocked).
func Select(ov Overview, services []string) (order, refused []ServiceID) {
	want := ov.Order
	if len(services) > 0 {
		want = nil
		for _, s := range services {
			want = append(want, ServiceID(strings.TrimSpace(s)))
		}
	}
	rows := map[ServiceID]Row{}
	for _, r := range ov.Rows {
		rows[r.ID] = r
	}
	var ok []ServiceID
	for _, id := range want {
		if r, found := rows[id]; found && r.Runnable {
			ok = append(ok, id)
		} else {
			refused = append(refused, id)
		}
	}
	return Order(ok), refused
}

// MissingConfirm lists the confirmations (wire form) the selection needs that the request did not carry.
func MissingConfirm(order []ServiceID, mode string, confirm []string) []string {
	given := map[string]bool{}
	for _, c := range confirm {
		given[c] = true
	}
	var miss []string
	for _, id := range order {
		for _, k := range Confirmations(id, mode) {
			if !given[k] {
				miss = append(miss, k)
			}
		}
	}
	return miss
}

// MissingConfirmFor is MissingConfirm for a probed overview: a row the probe found to need fewer confirmations than the catalogue lists (a step that only records
// an observed state, an image-only refresh) asks only for what its row says (Row.Confirm).
func MissingConfirmFor(ov Overview, order []ServiceID, confirm []string) []string {
	given := map[string]bool{}
	for _, c := range confirm {
		given[c] = true
	}
	rows := map[ServiceID]Row{}
	for _, r := range ov.Rows {
		rows[r.ID] = r
	}
	var miss []string
	for _, id := range order {
		r, ok := rows[id]
		if !ok {
			continue
		}
		for _, k := range r.Confirm {
			if !given[k] {
				miss = append(miss, k)
			}
		}
	}
	return miss
}

// SuiteHash is the digest of the confirmed preview of a selection: the order and what each service's own plan decided on.
func SuiteHash(order []ServiceID, hashes map[ServiceID]string) string {
	h := sha256.New()
	for _, id := range order {
		fmt.Fprintf(h, "%s=%s;", id, hashes[id])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
