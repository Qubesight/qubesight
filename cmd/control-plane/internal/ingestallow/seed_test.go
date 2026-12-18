// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package ingestallow

import (
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// New installation: while there is no setting the installation's network starts the list as enabled; if there is a setting (even if saved as off), if the variable is empty or "off"
// it is left alone; an invalid value is not written.
func TestSeedFromEnvOnlyOnFreshInstall(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == EnvKey {
				return v
			}
			return ""
		}
	}
	for _, v := range []string{"", "off", "OFF"} {
		if seeded, err := SeedFromEnv(ctx, pg, env(v)); err != nil || seeded {
			t.Fatalf("%q yazmamalı: %v %v", v, seeded, err)
		}
	}
	if _, err := SeedFromEnv(ctx, pg, env("192.0.2.0/33")); err == nil {
		t.Fatal("geçersiz ağ reddedilmeli")
	}
	if s, _ := Load(ctx, pg); s.Enforcing() {
		t.Fatal("geçersiz değer listeyi açmamalı")
	}
	seeded, err := SeedFromEnv(ctx, pg, env("192.0.2.0/24, 10.20.0.5"))
	if err != nil || !seeded {
		t.Fatalf("ilk açılış: %v %v", seeded, err)
	}
	s, err := Load(ctx, pg)
	if err != nil || !s.Enforcing() || len(s.Entries) != 2 || s.Entries[0].CIDR != "192.0.2.0/24" || s.Entries[1].AddedBy != "install" {
		t.Fatalf("tohum: %+v %v", s, err)
	}
	// If the administrator turned it off later startups do not turn it on again.
	s.Mode = ModeOff
	if err := Save(ctx, pg, s); err != nil {
		t.Fatal(err)
	}
	if seeded, err := SeedFromEnv(ctx, pg, env("192.0.2.0/24")); err != nil || seeded {
		t.Fatalf("var olan ayar ezilmemeli: %v %v", seeded, err)
	}
	if s, _ := Load(ctx, pg); s.Enforcing() {
		t.Fatal("kapalı kaydedilen liste kapalı kalmalı")
	}
}
