// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"testing"
)

func TestHostCHClusterDecision(t *testing.T) {
	cases := []struct {
		name       string
		n          uint64
		err        error
		usable, ch bool
	}{
		{"küme tanımlı", 1, nil, true, true},
		{"birden çok kayıt (çok kopya)", 2, nil, true, true},
		{"küme tanımsız (laboratuvar düzeni)", 0, nil, false, true},
		{"sorgu hatası: yerel düşüş, önbelleğe alınmaz", 0, errors.New("boom"), false, false},
		{"hata varken sayı yok sayılır", 3, errors.New("boom"), false, false},
	}
	for _, c := range cases {
		u, cache := hostCHClusterDecision(c.n, c.err)
		if u != c.usable || cache != c.ch {
			t.Errorf("%s: usable=%v cache=%v, beklenen %v %v", c.name, u, cache, c.usable, c.ch)
		}
	}
}
